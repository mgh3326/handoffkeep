package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
)

// agent_send (hk 9409) lets a verified MCP service file a request addressed
// to another service. The sending service is the requester (refs.requester_service),
// the project's owner lane is the requester lane (parent_lane) and hears the
// notices, and the target service starts the request itself through the
// ordinary service-request path.

// agentSendOpenLimit is how many open requests one sending service may hold.
const agentSendOpenLimit = 10

const (
	agentSendSelfReason           = "agent_send_self: target service must differ from the sending service"
	agentSendUnknownProjectReason = "agent_send_unknown_project: project does not exist"
	agentSendLimitReason          = "agent_send_limit: the sending service already holds 10 open requests"
)

// agentSendRecord marks a prepared request as sent by a verified MCP service:
// the sending service goes to refs.requester_service, the open-request cap and
// the owner-lane notice, and the write audit row commits with the task.
type agentSendRecord struct {
	service string
	audit   MCPWrite
}

// CreateAgentRequest files a request one verified MCP service sends to another
// service (hk 9409). The request is created through prepareDotsRequest and
// createDotsRequestTx under the task-mutation lock, so its validation, digest
// and idempotency rules are the ordinary ones. The sending service must be a
// registered MCP service and must differ from the target; the project must
// exist and names the owner lane (its design lane, else operator-desk) that
// becomes the request's requester lane. The same idempotency key with the same
// input returns the first task with replayed true; a changed input is refused
// by the existing rule. The cap and the audit row are checked only when a new
// task is created.
func (s *Store) CreateAgentRequest(ctx context.Context, by, service string, in DotsRequestInput, audit MCPWrite) (Task, bool, error) {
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
		request, err := prepareDotsRequest(by, "agent:"+service, input, false)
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
		x, wasReplay, err := s.createDotsRequestTx(ctx, tx, by, request)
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

// checkAgentSendLimitTx refuses an insertion once the sending service already
// holds agentSendOpenLimit open requests. The predicate is the DotsInbox one
// plus the requester_service refs test, read inside the locked transaction
// after a replay has already been answered. It returns
// ErrDotsRequestInvalid carrying agent_send_limit at the cap.
func (s *Store) checkAgentSendLimitTx(ctx context.Context, tx transaction, service string) error {
	var count int
	err := tx.QueryRow(ctx, sqlFor(tx,
		`SELECT COUNT(*) FROM tasks WHERE source='dots' AND source_ref LIKE 'hk-%' AND state NOT IN (`+settledStatesSQL+`) AND refs->>'requester_service'=$1`,
		`SELECT COUNT(*) FROM tasks WHERE source='dots' AND source_ref LIKE 'hk-%' AND state NOT IN (`+settledStatesSQL+`) AND JSON_TYPE(JSON_EXTRACT(refs,'$.requester_service')) COLLATE utf8mb4_0900_bin='STRING' AND JSON_UNQUOTE(JSON_EXTRACT(refs,'$.requester_service')) COLLATE utf8mb4_0900_bin=?`), service).Scan(&count)
	if err != nil {
		return err
	}
	if count >= agentSendOpenLimit {
		return dotsRequestInvalid(agentSendLimitReason)
	}
	return nil
}
