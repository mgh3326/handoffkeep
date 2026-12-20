package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"time"
)

// agent_send (hk 9409) lets a verified MCP service file a request addressed
// to another service. The sending service is recorded as the requester in the
// immutable tasks.created_by column as agent:<service> (decision 339: the
// previous release keeps tasks.created_by on every transition, so blue-green
// cannot drop it and no migration is needed); the project's owner lane is the
// requester lane (parent_lane) and hears the notices; the target service
// starts the request itself through the ordinary service-request path.

const (
	// agentSendOpenLimit is how many open requests one sending service may
	// hold.
	agentSendOpenLimit = 10
	// agentSendRateLimit is how many agent_send requests one sending service
	// may file in one rolling window.
	agentSendRateLimit = 20
	// agentSendRateWindow is the rolling period the rate limit counts.
	agentSendRateWindow = 24 * time.Hour
)

const (
	agentSendCreatorPrefix        = "agent:"
	agentSendSelfReason           = "agent_send_self: target service must differ from the sending service"
	agentSendUnknownProjectReason = "agent_send_unknown_project: project does not exist"
	agentSendLimitReason          = "agent_send_limit: the sending service already holds 10 open requests"
	agentSendHopLimitReason       = "agent_send_hop_limit: the calling service holds a started open request sent by another agent"
	agentSendRateLimitReason      = "agent_send_rate_limit: the sending service already sent 20 requests in the last 24 hours"
)

// agentSendCreator is the tasks.created_by value that records service as the
// sending service of an agent_send request.
func agentSendCreator(service string) string {
	return agentSendCreatorPrefix + service
}

// checkDotsRequestCreator refuses a creator carrying the agent_send prefix on
// every path but CreateAgentRequest (hk 9458). The cap, hop and rate queries
// count tasks.created_by LIKE 'agent:%', so only agent_send may record it.
func checkDotsRequestCreator(by string) error {
	if strings.HasPrefix(by, agentSendCreatorPrefix) {
		return dotsRequestInvalid("the agent: creator prefix is reserved for agent_send")
	}
	return nil
}

// AgentSendService returns the sending service recorded in a task's
// created_by when it carries the agent_send prefix, else the empty string.
func AgentSendService(createdBy string) string {
	service, ok := strings.CutPrefix(createdBy, agentSendCreatorPrefix)
	if !ok {
		return ""
	}
	return service
}

// agentSendRecord marks a prepared request as sent by a verified MCP service:
// the sending service is in tasks.created_by (agent:<service>), the
// second-hop, rate and open-request limits are enforced in the writing
// transaction, and the owner-lane notice and write audit row commit with the
// task.
type agentSendRecord struct {
	service string
	audit   MCPWrite
}

// CreateAgentRequest files a request one verified MCP service sends to another
// service (hk 9409). The request is created through prepareDotsRequest and
// createDotsRequestTx under the task-mutation lock, so its validation, digest
// and idempotency rules are the ordinary ones. The sending service is recorded
// in tasks.created_by as agent:<service> (passed as by to both helpers), must
// be a registered MCP service and must differ from the target; the project
// must exist and names the owner lane (its design lane, else operator-desk)
// that becomes the request's requester lane. The same idempotency key with the
// same input returns the first task with replayed true; a changed input is
// refused by the existing rule. The second-hop, rate and open-request checks
// and the audit row run only when a new task is created, after the replay
// check in the same locked transaction.
func (s *Store) CreateAgentRequest(ctx context.Context, service string, in DotsRequestInput, audit MCPWrite) (Task, bool, error) {
	if service == "" {
		return Task{}, false, ErrServiceRequired
	}
	if audit.Tool == "" || audit.Author != service || audit.Service != service {
		return Task{}, false, ErrInvalidMCPWrite
	}
	if err := audit.validate(); err != nil {
		return Task{}, false, err
	}
	if in.IdempotencyKey == "" || audit.Key != in.IdempotencyKey {
		return Task{}, false, ErrInvalidMCPWrite
	}
	// The audit table is unique on (tool, actor, idempotency_key), and one
	// Access operator email is shared by every service audience. Store a
	// deterministic service-scoped key so the same raw key used with two
	// sending services neither collides nor refuses the second request.
	audit.Key = agentSendAuditKey(service, in.IdempotencyKey)
	if !ValidMCPService(in.TargetService) {
		return Task{}, false, dotsRequestInvalid("invalid target service")
	}
	if in.TargetService == service {
		return Task{}, false, dotsRequestInvalid(agentSendSelfReason)
	}
	if in.Project == "" || !validName(in.Project) {
		return Task{}, false, dotsRequestInvalid(agentSendUnknownProjectReason)
	}
	// agent_send has no options, requester_lane or type input: the requester
	// lane is the project's owner lane, and Type stays empty so the body is
	// stored as given. The owner lane is server-derived and excluded from the
	// replay digest, so a retry replays even after the project's owner lane
	// changes; the pre-insert probe uses a placeholder lane only to satisfy
	// prepareDotsRequest's lane validation.
	in.Type = ""
	in.Options = nil
	input := in
	input.RequesterLane = OperatorDeskLane
	creator := agentSendCreator(service)

	var out Task
	var replayed bool
	err := s.retryTx(ctx, func() error {
		out, replayed = Task{}, false
		tx, release, err := s.begin(ctx)
		if err != nil {
			return err
		}
		defer release()
		defer tx.Rollback(ctx)
		if err := s.lockTx(ctx, tx, flowTaskMutationLockID); err != nil {
			return err
		}
		request, err := prepareDotsRequest(creator, "agent:"+service, input, false)
		if err != nil {
			return err
		}
		// A replay of the same key and caller input answers the first task
		// before the project/owner lookup, so a removed or renamed project row
		// does not turn a replay into agent_send_unknown_project.
		existing, found, err := taskBySourceTx(ctx, tx, "dots", request.sourceRef)
		if err != nil {
			return err
		}
		if found {
			if err := s.checkDotsRequestReplayTx(ctx, tx, existing, request); err != nil {
				return err
			}
			out, replayed = existing, true
			return nil
		}
		var designLane string
		err = tx.QueryRow(ctx, sqlFor(tx,
			`SELECT design_lane FROM task_projects WHERE name=$1`,
			`SELECT design_lane FROM task_projects WHERE name=?`), in.Project).Scan(&designLane)
		if errors.Is(err, ErrNoRows) {
			return dotsRequestInvalid(agentSendUnknownProjectReason)
		}
		if err != nil {
			return err
		}
		ownerLane := effectiveProjectOwner(designLane)
		request.requesterLane = ownerLane
		request.input.RequesterLane = ownerLane
		request.agentSend = &agentSendRecord{service: service, audit: audit}
		x, wasReplay, err := s.createDotsRequestTx(ctx, tx, creator, request)
		if err != nil {
			return err
		}
		out, replayed = x, wasReplay
		if wasReplay {
			return nil
		}
		return tx.Commit(ctx)
	})
	if err != nil {
		return Task{}, false, err
	}
	return out, replayed, nil
}

// agentSendAuditKey is the service-scoped idempotency key stored in
// mcp_write_audit for an agent_send request: one raw key used by the same
// Access actor under two service audiences maps to two distinct audit keys.
func agentSendAuditKey(service, key string) string {
	sum := sha256.Sum256([]byte(service + "\x00" + key))
	return hex.EncodeToString(sum[:])
}

// checkAgentSendGuardsTx runs every agent_send guardrail inside the locked
// transaction, after a replay has already been answered: the second-hop
// refusal, the rolling 24-hour rate limit and the open-request cap. A replay
// returns the first task before this runs and is never refused or counted.
func (s *Store) checkAgentSendGuardsTx(ctx context.Context, tx transaction, service string) error {
	if err := s.checkAgentSendHopLimitTx(ctx, tx, service); err != nil {
		return err
	}
	if err := s.checkAgentSendRateLimitTx(ctx, tx, service); err != nil {
		return err
	}
	return s.checkAgentSendLimitTx(ctx, tx, service)
}

// checkAgentSendHopLimitTx refuses a second hop: when the calling service
// holds a started open request that another agent sent it, it must not send
// one of its own. The request counts whether or not this service's state is
// started beyond claimed_by, matching the DotsInbox open predicate.
func (s *Store) checkAgentSendHopLimitTx(ctx context.Context, tx transaction, service string) error {
	var count int
	err := tx.QueryRow(ctx, sqlFor(tx,
		`SELECT COUNT(*) FROM tasks WHERE source='dots' AND source_ref LIKE 'hk-%' AND state NOT IN (`+settledStatesSQL+`) AND target_service=$1 AND created_by LIKE $2 AND claimed_by<>''`,
		`SELECT COUNT(*) FROM tasks WHERE source='dots' AND source_ref LIKE 'hk-%' AND state NOT IN (`+settledStatesSQL+`) AND target_service=? AND created_by LIKE ? AND claimed_by<>''`),
		service, agentSendCreatorPrefix+"%").Scan(&count)
	if err != nil {
		return err
	}
	if count > 0 {
		return dotsRequestInvalid(agentSendHopLimitReason)
	}
	return nil
}

// checkAgentSendRateLimitTx refuses an insertion once the sending service has
// filed agentSendRateLimit requests in the last agentSendRateWindow, compared
// against the store's Go-side UTC clock that wrote the request rows' created_at.
func (s *Store) checkAgentSendRateLimitTx(ctx context.Context, tx transaction, service string) error {
	var count int
	cutoff := time.Now().UTC().Add(-agentSendRateWindow)
	err := tx.QueryRow(ctx, sqlFor(tx,
		`SELECT COUNT(*) FROM tasks WHERE source='dots' AND source_ref LIKE 'hk-%' AND created_by=$1 AND created_at>$2`,
		`SELECT COUNT(*) FROM tasks WHERE source='dots' AND source_ref LIKE 'hk-%' AND created_by=? AND created_at>?`),
		agentSendCreator(service), cutoff).Scan(&count)
	if err != nil {
		return err
	}
	if count >= agentSendRateLimit {
		return dotsRequestInvalid(agentSendRateLimitReason)
	}
	return nil
}

// checkAgentSendLimitTx refuses an insertion once the sending service already
// holds agentSendOpenLimit open requests. The predicate is the DotsInbox one
// plus created_by = agent:<service>, read inside the locked transaction after
// a replay has already been answered. It returns ErrDotsRequestInvalid
// carrying agent_send_limit at the cap.
func (s *Store) checkAgentSendLimitTx(ctx context.Context, tx transaction, service string) error {
	var count int
	err := tx.QueryRow(ctx, sqlFor(tx,
		`SELECT COUNT(*) FROM tasks WHERE source='dots' AND source_ref LIKE 'hk-%' AND state NOT IN (`+settledStatesSQL+`) AND created_by=$1`,
		`SELECT COUNT(*) FROM tasks WHERE source='dots' AND source_ref LIKE 'hk-%' AND state NOT IN (`+settledStatesSQL+`) AND created_by=?`), agentSendCreator(service)).Scan(&count)
	if err != nil {
		return err
	}
	if count >= agentSendOpenLimit {
		return dotsRequestInvalid(agentSendLimitReason)
	}
	return nil
}
