package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/mgh3326/handoffkeep/internal/guard"
)

// ResolveDecision is the one entry that closes a structured decision request
// (hk 3061; design hk:doc design/2026-11-05/hk-work-record-design-v1.1 §0-3,
// §10.2, §10.3, §13.1 R1/R2). The CLI, the assistant relay and the console
// all come through it, and in one transaction it:
//
//   - writes one append-only decision_answer_attempts row, whatever the
//     result;
//   - writes at most one decision_resolutions row per logical request and
//     question revision;
//   - keeps the source record (tasks.refs.decision_request), the task event,
//     the notification outbox, the mirror and the Discord close post;
//   - returns exactly one result of the R2 enum.
//
// Provenance is derived from the verified channel, never read from the body:
// operator_direct needs Verified (the console's Access email identity, or the
// bearer client "operator"); anything else an operator said arrives as
// operator_relay, and a human_only request does not close on a relay — the
// attempt waits as pending_confirmation until a verified path answers. On a
// verified path the operator may instead deny one pending attempt (Kind
// deny, hk 3163): a denied attempt of its own that leaves the request open.
//
// The dots and session channels are the places a claim closes an
// operator_direct request without Verified: an answer that names provenance
// operator_decided, carries the operator's verbatim quote and binds it to the
// exact request id is the operator's answer relayed through the chat or a
// design session, so it closes the request and keeps its channel (operator
// decisions 399 and 400, hk 5132 and hk 5136). Their own judgement — no claim,
// an assistant_judgement claim, or a quote with no visible rune — never closes
// it, and every such refusal is kept as a refused attempt. The assistant
// channel still waits as pending_confirmation.

// Answer channels. They are the values of decision_answer_attempts.channel
// that ResolveDecision accepts; linear, lane and default are reserved by the
// table for the routes that are not yet moved here. session is an operator
// session recording the operator's words; it carries the assistant claim and
// is never verified.
const (
	DecisionChannelCLI       = "cli"
	DecisionChannelAssistant = "assistant"
	DecisionChannelConsole   = "console"
	DecisionChannelSession   = "session"
	// DecisionChannelMCP is an MCP decision_answer from a bearer caller;
	// DecisionChannelDots is one from the chatgpt (dots) channel. They are the
	// route the answer came through (20261113-decision-mcp-channel).
	DecisionChannelMCP  = "mcp"
	DecisionChannelDots = "dots"
)

// ResolveDecision results (R2). A result is the classification of one answer
// attempt; every one of them commits its attempt row.
const (
	DecisionResultAnswered            = "answered"
	DecisionResultConflict            = "conflict"
	DecisionResultStaleRevision       = "stale_revision"
	DecisionResultPendingConfirmation = "pending_confirmation"
	DecisionResultExpired             = "expired"
	DecisionResultSuperseded          = "superseded"
	// DecisionResultDenied is the operator's refusal of one
	// pending_confirmation attempt; the request stays open.
	DecisionResultDenied = "denied"
)

// DecisionKindDeny is the ResolveDecisionInput.Kind that denies the attempt
// DeniesAttemptID names instead of answering.
const DecisionKindDeny = "deny"

// decisionAttemptRefused is the attempt-only result of an assistant judgement
// on a human_only request: ResolveDecision returns the error, not a result.
const decisionAttemptRefused = "refused"

// Resolution provenance (decision_resolutions.provenance). Stored refs keep
// their own vocabulary (operator_decided / assistant_judgement).
const (
	DecisionProvenanceOperatorDirect = "operator_direct"
	DecisionProvenanceOperatorRelay  = "operator_relay"
)

// DecisionEventKeyMaxBytes bounds an event key.
const DecisionEventKeyMaxBytes = 128

var eventKeyRE = regexp.MustCompile(`^[A-Za-z0-9._:-]+$`)

func validEventKey(key string) bool {
	return len(key) <= DecisionEventKeyMaxBytes && eventKeyRE.MatchString(key)
}

// ResolveDecisionInput is one attempt to close a request. Channel, Actor and
// Verified are set by the calling handler from the authenticated request,
// never from a request body.
type ResolveDecisionInput struct {
	Service string `json:"-"`
	ViaMCP  bool   `json:"-"`
	// TaskID is optional: the task whose request is addressed. Absent, it is
	// the task named by RequestID. A RequestID that belongs to another task is
	// superseded for this one, as a stale id always was.
	TaskID int64
	// RequestID is the dr- id the caller saw; it fixes the question revision.
	RequestID string
	// Kind is answered, default_applied, withdrawn or DecisionKindDeny.
	Kind    string
	Option  string
	Text    string
	Receipt string
	// DeniesAttemptID is the pending_confirmation attempt a deny refuses;
	// set with Kind deny only. Receipt is then the operator's reason.
	DeniesAttemptID int64
	Responder       string
	// EventKey identifies the delivery: the same key with the same payload
	// replays the first result and writes nothing, with another payload it is
	// ErrDecisionEventKeyConflict. Absent, it is "auto:" + the payload hash.
	EventKey string

	Channel  string
	Actor    string
	Verified bool

	// RecordingLane is the lane whose session recorded a session-channel
	// answer, self-reported by the CLI. A session answer recorded by the
	// request's asker lane sends that lane no answer notice, and a session
	// answer recorded by the task lane sends the task lane none either
	// (decisionSelfRecordedAnswer, hk 5527 and hk 6481). Other channels
	// ignore it.
	RecordingLane string

	// Audit, when set, is the MCP write this answer is: its audit row is written
	// in the same transaction as the attempt, so the answer and its record
	// commit together (mcp_write_audit, hk 3465).
	Audit *MCPWrite

	// The provenance claim — the channels assistant and session always carry
	// one, and dots carries one when it relays the operator: the provenance it
	// names, the operator's verbatim words and the request id they are bound
	// to. A dots answer to an operator_direct request closes it only as this
	// claim with both the quote and the ref (operator decision 399, hk 5132).
	Provenance    string
	OperatorQuote string
	DecisionRef   string
}

// ResolveDecisionOutcome is the result of one attempt. Result is one of the
// DecisionResult* values; for a conflict, stale or superseded result, Refusal
// is the sentinel the legacy callers answer with (ErrDecisionRequestStale or
// ErrDecisionRequestResolved). Duplicate marks an identical re-send, or a
// replay of an earlier delivery.
type ResolveDecisionOutcome struct {
	Result       string
	Refusal      error
	Duplicate    bool
	ResolutionID int64
	AttemptID    int64
	Task         Task
	Request      DecisionRequest
}

// legacyResult maps an outcome back to the shape and sentinels the two
// adapters have always returned.
func (o ResolveDecisionOutcome) legacyResult(err error) (DecisionRequestResult, error) {
	switch {
	case err != nil:
		return DecisionRequestResult{}, err
	case o.Refusal != nil:
		return DecisionRequestResult{}, o.Refusal
	case o.Result == DecisionResultPendingConfirmation:
		return DecisionRequestResult{}, ErrDecisionPendingConfirmation
	}
	return DecisionRequestResult{Task: o.Task, Request: o.Request, Duplicate: o.Duplicate, Result: o.Result, ResolutionID: o.ResolutionID, AttemptID: o.AttemptID}, nil
}

// decisionPayload is what the payload hash covers: everything that makes two
// deliveries the same answer.
type decisionPayload struct {
	TaskID            int64  `json:"task_id"`
	RevisionRequestID string `json:"revision_request_id"`
	Kind              string `json:"kind"`
	Option            string `json:"option"`
	Text              string `json:"text"`
	Receipt           string `json:"receipt"`
	Responder         string `json:"responder"`
	Provenance        string `json:"provenance"`
	Quote             string `json:"quote"`
	DecisionRef       string `json:"decision_ref"`
	Actor             string `json:"actor"`
	DeniesAttemptID   int64  `json:"denies_attempt_id,omitempty"`
}

func (in ResolveDecisionInput) payloadHash(taskID int64) (string, error) {
	raw, err := json.Marshal(decisionPayload{
		TaskID: taskID, RevisionRequestID: in.RequestID, Kind: in.Kind, Option: in.Option, Text: in.Text,
		Receipt: in.Receipt, Responder: in.Responder, Provenance: in.Provenance, Quote: in.OperatorQuote,
		DecisionRef: in.DecisionRef, Actor: in.Actor, DeniesAttemptID: in.DeniesAttemptID,
	})
	if err != nil {
		return "", err
	}
	sum := sha256.Sum256(raw)
	return hex.EncodeToString(sum[:]), nil
}

// decisionAttempt is one decision_answer_attempts row to insert.
type decisionAttempt struct {
	channel, eventKey, hash string
	taskID                  int64
	root                    string
	revisionRequestID       string
	revision                int
	provenance              string
	actor, result           string
	deniesAttemptID         int64
	receipt                 string
	at                      time.Time
	// The proposed answer, kept whatever the result so a pending or refused
	// attempt can still be shown.
	option, text, quote string
	// audit is the MCP write behind the attempt, if any; its row is written
	// with the attempt.
	audit *MCPWrite
}

func insertDecisionAttempt(ctx context.Context, tx pgx.Tx, a decisionAttempt) (int64, error) {
	return insertDecisionAttemptTx(ctx, pgTransaction{tx}, a)
}

// insertDecisionAttemptTx is insertDecisionAttempt on either dialect's
// transaction.
func insertDecisionAttemptTx(ctx context.Context, tx transaction, a decisionAttempt) (int64, error) {
	id, err := tx.InsertID(ctx, sqlFor(tx, `INSERT INTO decision_answer_attempts(channel,event_key,payload_hash,task_id,request_id,revision_request_id,question_revision,provenance,actor,result,received_at,denies_attempt_id,receipt,option_id,text,operator_quote)
		VALUES($1,$2,$3,$4,NULLIF($5,''),$6,NULLIF($7,0),NULLIF($8,''),$9,$10,$11,NULLIF($12,0),NULLIF($13,''),NULLIF($14,''),NULLIF($15,''),NULLIF($16,'')) RETURNING id`,
		`INSERT INTO decision_answer_attempts(channel,event_key,payload_hash,task_id,request_id,revision_request_id,question_revision,provenance,actor,result,received_at,denies_attempt_id,receipt,option_id,text,operator_quote)
		VALUES(?,?,?,?,NULLIF(?,''),?,NULLIF(?,0),NULLIF(?,''),?,?,?,NULLIF(?,0),NULLIF(?,''),NULLIF(?,''),NULLIF(?,''),NULLIF(?,''))`),
		a.channel, a.eventKey, a.hash, a.taskID, a.root, a.revisionRequestID, a.revision, a.provenance, a.actor, a.result, a.at, a.deniesAttemptID, a.receipt,
		a.option, a.text, a.quote)
	if err != nil {
		return 0, mysqlDenyViolation(err)
	}
	if a.audit != nil {
		result := map[string]any{"result": a.result, "attempt_id": id, "request_id": a.revisionRequestID}
		if err := insertMCPWriteAudit(ctx, tx, *a.audit, a.taskID, result, a.at); err != nil {
			return 0, err
		}
	}
	return id, nil
}

// derivedProvenance is the provenance of an answer, from the verified channel
// and never from the body: an operator_decided claim is operator_relay (the
// operator's words arrived through a relay, on the dots channel too, which
// authenticates through Access but still records channel dots); a Verified
// channel is operator_direct; a judgement claim is assistant_judgement; any
// other unverified answer is operator_relay. It is empty when the claim is not
// a known value.
func derivedProvenance(in ResolveDecisionInput, prov *assistantProvenance) string {
	switch {
	case prov != nil:
		if !prov.valid() {
			return ""
		}
		if prov.effective() == DecisionProvenanceOperatorDecided {
			return DecisionProvenanceOperatorRelay
		}
		return DecisionProvenanceAssistantJudgement
	case in.Verified:
		return DecisionProvenanceOperatorDirect
	}
	return DecisionProvenanceOperatorRelay
}

// decidedBy names who decided, for decision_resolutions.decided_by.
func decidedBy(in ResolveDecisionInput, prov *assistantProvenance) string {
	switch {
	case prov != nil:
		return prov.decidedBy()
	case in.Verified:
		return DecisionDecidedByOperator
	case in.Responder != "":
		return in.Responder
	}
	return in.Actor
}

// ResolveDecision classifies one answer to a dr- request and records it; see
// the file comment. Validation failures return an error and write nothing. An
// assistant judgement, or a dots answer without the operator's words, to a
// request whose effective policy is operator_direct is refused: the attempt is
// recorded and the error returned.
func (s *Store) ResolveDecision(ctx context.Context, in ResolveDecisionInput) (ResolveDecisionOutcome, error) {
	var out ResolveDecisionOutcome
	err := s.retryTx(ctx, func() error {
		var err error
		out, err = s.resolveDecisionOnce(ctx, in)
		return err
	})
	return out, err
}

// resolveDecisionOnce is one attempt of ResolveDecision: one transaction, which
// retryTx runs once more on MySQL after a deadlock.
func (s *Store) resolveDecisionOnce(ctx context.Context, in ResolveDecisionInput) (ResolveDecisionOutcome, error) {
	assistant := in.Channel == DecisionChannelAssistant
	session := in.Channel == DecisionChannelSession
	// relayed is a channel that always carries the assistant claim: the
	// assistant and an operator session. Only the [via berry] note is
	// assistant-only.
	relayed := assistant || session
	dots := in.Channel == DecisionChannelDots
	// claimed is an input that carries a provenance claim. The assistant and
	// session always do; the dots channel does when it names one, because a
	// dots judgement has no claim and never closes an operator_direct request
	// (operator decision 399, hk 5132).
	claimed := relayed || (dots && (in.Provenance != "" || in.OperatorQuote != "" || in.DecisionRef != ""))
	switch in.Channel {
	case DecisionChannelCLI, DecisionChannelAssistant, DecisionChannelConsole, DecisionChannelSession,
		DecisionChannelMCP, DecisionChannelDots:
	default:
		return ResolveDecisionOutcome{}, invalidDecisionRequest("channel must be cli, assistant, console, session, mcp or dots")
	}
	if in.Audit != nil {
		if err := in.Audit.validate(); err != nil {
			return ResolveDecisionOutcome{}, err
		}
	}
	if in.RecordingLane != "" && !validName(in.RecordingLane) {
		return ResolveDecisionOutcome{}, invalidDecisionRequest("recording_lane is not a lane name")
	}
	if in.Verified && relayed {
		return ResolveDecisionOutcome{}, invalidDecisionRequest("the " + in.Channel + " channel is never verified")
	}
	if in.Actor == "" || !validText(in.Actor, 128) {
		return ResolveDecisionOutcome{}, invalidDecisionRequest("recorder is required")
	}
	if in.EventKey != "" && !validEventKey(in.EventKey) {
		return ResolveDecisionOutcome{}, invalidDecisionRequest(fmt.Sprintf("event_key must be at most %d bytes of letters, digits, . _ : -", DecisionEventKeyMaxBytes))
	}
	effective := DecisionResolveInput{RequestID: in.RequestID, Kind: in.Kind, Option: in.Option, Text: in.Text, Receipt: in.Receipt, Responder: in.Responder}
	var prov *assistantProvenance
	if claimed {
		if in.Kind != "" && in.Kind != DecisionRequestAnswered {
			return ResolveDecisionOutcome{}, ErrDecisionAssistantKind
		}
		p := normalizeAssistantProvenance(in)
		prov = &p
		effective.Kind = DecisionRequestAnswered
		effective.Responder = p.responder()
	} else if in.Provenance != "" || in.OperatorQuote != "" || in.DecisionRef != "" {
		// Only the assistant or a session relays a claim; a body that names
		// operator_direct (or any provenance) on another channel is refused.
		return ResolveDecisionOutcome{}, ErrInvalidProvenance
	}
	switch {
	case in.Kind == DecisionKindDeny:
		if err := checkDecisionDenyInput(in); err != nil {
			return ResolveDecisionOutcome{}, err
		}
	case in.DeniesAttemptID != 0:
		return ResolveDecisionOutcome{}, invalidDecisionRequest("attempt_id belongs to a deny only")
	default:
		if err := CheckDecisionResolveInput(effective); err != nil {
			return ResolveDecisionOutcome{}, err
		}
	}
	if err := guard.Reject(strings.Join([]string{in.Text, in.Receipt, effective.Responder}, "\n")); err != nil {
		return ResolveDecisionOutcome{}, err
	}
	parsedTask, revision, parsed := ParseDecisionRequestID(in.RequestID)
	taskID := in.TaskID
	if taskID == 0 {
		if !parsed {
			return ResolveDecisionOutcome{}, invalidDecisionRequest("request_id is required (dr-<task>-<revision>)")
		}
		taskID = parsedTask
	}
	if taskID < 1 {
		return ResolveDecisionOutcome{}, invalidDecisionRequest("task id must be positive")
	}
	hash, err := in.payloadHash(taskID)
	if err != nil {
		return ResolveDecisionOutcome{}, err
	}
	eventKey := in.EventKey
	if eventKey == "" {
		eventKey = "auto:" + hash
	}

	tx, release, err := s.begin(ctx)
	if err != nil {
		return ResolveDecisionOutcome{}, err
	}
	defer release()
	defer tx.Rollback(ctx)
	if err = s.lockTx(ctx, tx, 8241873001); err != nil {
		return ResolveDecisionOutcome{}, err
	}
	var x Task
	if err = scanTask(tx.QueryRow(ctx, s.q(`SELECT `+taskColumns+` FROM tasks WHERE id=$1 FOR UPDATE`, `SELECT `+taskColumns+` FROM tasks WHERE id=? FOR UPDATE`), taskID), &x); err != nil {
		if errors.Is(err, ErrNoRows) {
			return ResolveDecisionOutcome{}, ErrTaskNotFound
		}
		return ResolveDecisionOutcome{}, err
	}

	target, request := serviceRequestTarget(x)
	if in.ViaMCP {
		if request && target != in.Service {
			return ResolveDecisionOutcome{}, ErrServiceRequired
		}
		// A relane can remove a legacy task from the inbox without changing
		// the origin of its decision, including older replayable revisions.
		if !request && IsHKDotsRequest(x) && in.Service != "dots" {
			fromDots, err := decisionFromDotsReply(ctx, tx, x, in.RequestID)
			if err != nil {
				return ResolveDecisionOutcome{}, err
			}
			if fromDots {
				return ResolveDecisionOutcome{}, ErrServiceRequired
			}
		}
	}

	// A replay answers what the first delivery got, even after a newer
	// revision exists, so the key is looked up before any classification.
	replay, found, err := replayDecisionAttempt(ctx, tx, in, eventKey, hash, x)
	if err != nil {
		return ResolveDecisionOutcome{}, err
	}
	if found {
		return replay.out, replay.err
	}
	// A previous release may write a QUESTION row during blue-green with no
	// owner column; classify this task's rows before closing its request
	// (hk 5000). MySQL has no previous release, so its rows always have one.
	if s.dialect != mysqlDialect && request {
		if err = classifyDotsQuestionsTx(ctx, pgxTx(tx), x.ID); err != nil {
			return ResolveDecisionOutcome{}, err
		}
	}

	decisionBefore := decisionBeforeOf(x)
	current := x.Refs.DecisionRequest
	provenance := derivedProvenance(in, prov)
	now := time.Now().UTC()
	attempt := decisionAttempt{
		channel: in.Channel, eventKey: eventKey, hash: hash, taskID: x.ID, revisionRequestID: in.RequestID,
		provenance: provenance, actor: in.Actor, at: now, option: in.Option, text: in.Text, audit: in.Audit,
	}
	if prov != nil {
		// The attempt keeps the quote whatever the result, so it is checked
		// here, before any attempt row (append-only) can be written.
		attempt.quote = prov.recordedQuote()
		if attempt.quote != "" {
			if !validText(attempt.quote, DecisionOperatorQuoteMaxBytes) || !utf8.ValidString(attempt.quote) {
				return ResolveDecisionOutcome{}, invalidDecisionRequest(fmt.Sprintf("operator_quote must be at most %d bytes of valid text", DecisionOperatorQuoteMaxBytes))
			}
			if err := guard.Reject(attempt.quote); err != nil {
				return ResolveDecisionOutcome{}, err
			}
		}
	}
	if parsed {
		attempt.revision = revision
	}
	var currentCopy DecisionRequest
	if current != nil {
		currentCopy = *current
	}
	// record commits the attempt alone, the outcome of every result that
	// changes no request.
	record := func(result string, refusal error) (ResolveDecisionOutcome, error) {
		attempt.result = result
		id, err := insertDecisionAttemptTx(ctx, tx, attempt)
		if err != nil {
			return ResolveDecisionOutcome{}, err
		}
		if err = tx.Commit(ctx); err != nil {
			return ResolveDecisionOutcome{}, err
		}
		return ResolveDecisionOutcome{Result: result, Refusal: refusal, AttemptID: id, Task: x, Request: currentCopy}, nil
	}

	inChain := current != nil && parsed && parsedTask == x.ID
	if !inChain {
		return record(DecisionResultSuperseded, ErrDecisionRequestStale)
	}
	root := current.RootID()
	attempt.root = root
	if in.RequestID != current.ID {
		// A revision of the current logical request that a later revision
		// replaced is stale_revision; any other id is not in the chain.
		if _, rootRevision, ok := ParseDecisionRequestID(root); ok && revision >= rootRevision && revision < current.Revision {
			return record(DecisionResultStaleRevision, ErrDecisionRequestStale)
		}
		return record(DecisionResultSuperseded, ErrDecisionRequestStale)
	}

	if current.Status != DecisionRequestOpen {
		if relayed {
			// Amendment 1 (A2): provenance validity and the operator_decided
			// ref binding are judged before the duplicate comparison — an
			// invalid claim or a quote bound to another request id on an
			// already-resolved request is a 400/409, never a duplicate.
			if !prov.valid() {
				return ResolveDecisionOutcome{}, ErrInvalidProvenance
			}
			if prov.effective() == DecisionProvenanceOperatorDecided && prov.ref != in.RequestID {
				return ResolveDecisionOutcome{}, ErrProvenanceRefMismatch
			}
		}
		if current.Resolution != nil && sameResolution(*current.Resolution, effective, prov) {
			attempt.result = DecisionResultAnswered
			id, err := insertDecisionAttemptTx(ctx, tx, attempt)
			if err != nil {
				return ResolveDecisionOutcome{}, err
			}
			resolutionID, err := decisionResolutionID(ctx, tx, root, current.Revision)
			if err != nil {
				return ResolveDecisionOutcome{}, err
			}
			if err = tx.Commit(ctx); err != nil {
				return ResolveDecisionOutcome{}, err
			}
			return ResolveDecisionOutcome{Result: DecisionResultAnswered, Duplicate: true, ResolutionID: resolutionID, AttemptID: id, Task: x, Request: currentCopy}, nil
		}
		switch current.Status {
		case DecisionRequestDefaultApplied:
			return record(DecisionResultExpired, ErrDecisionRequestResolved)
		case DecisionRequestWithdrawn:
			// Withdrawn because its task settled (hk 6339) and still settled:
			// the refusal stays task_terminal, as it was while the request was
			// open. A task reopened since keeps the answer path of a withdrawn
			// request.
			if current.WithdrawnReason == DecisionWithdrawnTaskSettled && isTerminalTaskState(x.State) {
				return ResolveDecisionOutcome{}, ErrTaskTerminal
			}
			return record(DecisionResultSuperseded, ErrDecisionRequestResolved)
		}
		return record(DecisionResultConflict, ErrDecisionRequestResolved)
	}
	if in.Kind == DecisionKindDeny {
		return s.denyDecisionAttempt(ctx, tx, in, attempt, x, currentCopy)
	}

	if claimed {
		// An open request left on a merged or dropped task is uncleaned
		// state, not answerable work — the pending list already excludes it.
		// Only the operator path closes it, as request cleanup.
		if isTerminalTaskState(x.State) {
			return ResolveDecisionOutcome{}, ErrTaskTerminal
		}
		// A disposition item is answered only on the operator's
		// Access-authenticated web route. Provenance never widens that: no
		// quote closes it here.
		if x.Refs.Disposition != nil {
			return ResolveDecisionOutcome{}, ErrDispositionOperatorOnly
		}
		// Provenance validation: the claim must name a known value, a
		// supplied quote obeys the answer-text rules, and an operator_decided
		// answer's ref must bind this exact request id — a quote for one
		// decision or revision never answers another.
		if !prov.valid() {
			return ResolveDecisionOutcome{}, ErrInvalidProvenance
		}
		if quoteVisible(prov.quote) {
			if !validText(prov.quote, DecisionOperatorQuoteMaxBytes) || !utf8.ValidString(prov.quote) {
				return ResolveDecisionOutcome{}, invalidDecisionRequest(fmt.Sprintf("operator_quote must be at most %d bytes of valid text", DecisionOperatorQuoteMaxBytes))
			}
			if err := guard.Reject(prov.quote); err != nil {
				return ResolveDecisionOutcome{}, err
			}
		}
		if prov.effective() == DecisionProvenanceOperatorDecided && prov.ref != in.RequestID {
			// A dots or session claim carries the operator's words; a ref
			// that binds another request or revision is a refused attempt the
			// record keeps, so the asking lane can see what was proposed
			// (hk 5132, hk 5136).
			if dots || session {
				out, err := record(decisionAttemptRefused, nil)
				if err != nil {
					return ResolveDecisionOutcome{}, err
				}
				out.Result = ""
				return out, ErrProvenanceRefMismatch
			}
			return ResolveDecisionOutcome{}, ErrProvenanceRefMismatch
		}
		// The effective policy names the boundary in the request itself: on
		// operator_direct (human_only, a disposition, or the producer's own
		// policy) a judgement never closes it, and neither does a claim
		// without the operator's quote. The refusal is recorded as an attempt.
		if current.EffectivePolicy(x.Refs.Disposition != nil) == DecisionPolicyOperatorDirect && prov.effective() != DecisionProvenanceOperatorDecided {
			var refused error = ErrDecisionRequestHumanOnly
			if dots {
				refused = ErrOperatorOnlyDecision
			}
			if prov.claimed == DecisionProvenanceOperatorDecided && !dots {
				refused = fmt.Errorf("%w: no_operator_quote", ErrDecisionRequestHumanOnly)
			}
			out, err := record(decisionAttemptRefused, nil)
			if err != nil {
				return ResolveDecisionOutcome{}, err
			}
			out.Result = ""
			return out, refused
		}
	} else if dots && current.EffectivePolicy(x.Refs.Disposition != nil) == DecisionPolicyOperatorDirect {
		// A dots answer with no provenance claim is dots' own judgement, and
		// its own judgement never closes an operator_direct request, whatever
		// the caller's Verified says (operator decision 399, hk 5132). The
		// refusal is kept as an attempt, as for a judgement claim.
		out, err := record(decisionAttemptRefused, nil)
		if err != nil {
			return ResolveDecisionOutcome{}, err
		}
		out.Result = ""
		return out, ErrOperatorOnlyDecision
	}
	if in.Option != "" {
		if x.Refs.DecisionOptions == nil || !optionKeys(*x.Refs.DecisionOptions)[in.Option] {
			return ResolveDecisionOutcome{}, invalidDecisionRequest("option " + in.Option + " is not one of the request's options")
		}
	}
	if effective.Kind == DecisionRequestAnswered && in.Option == "" && (x.Refs.DecisionOptions == nil || !x.Refs.DecisionOptions.AllowFree) {
		return ResolveDecisionOutcome{}, invalidDecisionRequest("this request does not allow a free answer; name an option")
	}
	// "R1: a human_only request closes only on a verified path. An answer
	// relayed by an assistant or a session waits for the operator." The same
	// holds for every request whose effective policy is operator_direct, with
	// one exception: a dots or session answer that carries the operator's
	// words bound to this request is the operator's answer, relayed through
	// the chat or a design session (operator decisions 399 and 400, hk 5132
	// and hk 5136). The claim checks above already refused every other one.
	operatorWords := (dots || session) && prov != nil && prov.effective() == DecisionProvenanceOperatorDecided
	if effective.Kind == DecisionRequestAnswered && current.EffectivePolicy(x.Refs.Disposition != nil) == DecisionPolicyOperatorDirect &&
		provenance != DecisionProvenanceOperatorDirect && !operatorWords {
		return record(DecisionResultPendingConfirmation, nil)
	}

	attempt.result = DecisionResultAnswered
	attemptID, err := insertDecisionAttemptTx(ctx, tx, attempt)
	if err != nil {
		return ResolveDecisionOutcome{}, err
	}
	resolved := *current
	resolved.Status = effective.Kind
	resolved.Resolution = &DecisionResolution{Kind: effective.Kind, Option: in.Option, Text: in.Text, Receipt: in.Receipt, Responder: effective.Responder, By: in.Actor, At: now}
	if claimed {
		resolved.Resolution.Provenance = prov.effective()
		resolved.Resolution.OperatorQuote = prov.recordedQuote()
		resolved.Resolution.DecisionRef = prov.recordedRef()
		resolved.Resolution.DecidedBy = prov.decidedBy()
	}
	x.Refs.DecisionRequest = &resolved
	// Closing a request ends the block it set: the flag clears unless another
	// open request on the task still blocks it. The work state stays.
	flagWas := x.AwaitingDecision
	if flagWas {
		var others int
		if others, err = otherBlockingDecisionsFlowTx(ctx, tx, x.ID, resolved.ID); err != nil {
			return ResolveDecisionOutcome{}, err
		}
		x.AwaitingDecision = others > 0
	}
	encoded, err := json.Marshal(x.Refs)
	if err != nil {
		return ResolveDecisionOutcome{}, err
	}
	if s.dialect == mysqlDialect {
		// No RETURNING: the row is read back under the same task row lock.
		if _, err = tx.Exec(ctx, `UPDATE tasks SET refs=?,awaiting_decision=?,updated_at=? WHERE id=?`, string(encoded), x.AwaitingDecision, now, x.ID); err != nil {
			return ResolveDecisionOutcome{}, err
		}
		err = scanTask(tx.QueryRow(ctx, `SELECT `+taskColumns+` FROM tasks WHERE id=?`, x.ID), &x)
	} else {
		err = scanTask(tx.QueryRow(ctx, `UPDATE tasks SET refs=$2::jsonb,awaiting_decision=$4,updated_at=$3 WHERE id=$1 RETURNING `+taskColumns, x.ID, string(encoded), now, x.AwaitingDecision), &x)
	}
	if err != nil {
		return ResolveDecisionOutcome{}, err
	}
	resolutionID, err := tx.InsertID(ctx, s.q(`INSERT INTO decision_resolutions(request_id,question_revision,revision_request_id,task_id,kind,option_id,text,receipt,provenance,channel,decided_by,recorded_by,attempt_id,committed_at)
		VALUES($1,$2,$3,$4,$5,NULLIF($6,''),NULLIF($7,''),NULLIF($8,''),$9,$10,$11,$12,$13,$14) RETURNING resolution_id`,
		`INSERT INTO decision_resolutions(request_id,question_revision,revision_request_id,task_id,kind,option_id,text,receipt,provenance,channel,decided_by,recorded_by,attempt_id,committed_at)
		VALUES(?,?,?,?,?,NULLIF(?,''),NULLIF(?,''),NULLIF(?,''),?,?,?,?,?,?)`),
		root, current.Revision, resolved.ID, x.ID, effective.Kind, in.Option, in.Text, in.Receipt, provenance, in.Channel,
		decidedBy(in, prov), in.Actor, attemptID, now)
	if err != nil {
		return ResolveDecisionOutcome{}, err
	}
	// A dots QUESTION that asked for the operator belongs to this request;
	// closing the request (answered, default_applied or withdrawn) closes those
	// rows for display, while the plain path never selects them (hk 5000).
	if _, request := serviceRequestTarget(x); request {
		if err = s.closeDotsAskOperatorQuestionsFlowTx(ctx, tx, x.ID, decidedBy(in, prov), in.Text, 0, now); err != nil {
			return ResolveDecisionOutcome{}, err
		}
	}
	note := "decision-" + effective.Kind + " " + resolved.ID
	if in.Option != "" {
		note += " " + in.Option
	}
	if in.Receipt != "" {
		note += " receipt " + in.Receipt
	}
	if relayed {
		note += " " + prov.marker()
	}
	if in.Text != "" {
		note += ": " + in.Text
	}
	if relayed && prov.effective() == DecisionProvenanceOperatorDecided {
		note += " — " + prov.quote
	}
	// One answered notice per resolution, on every channel. It is written
	// before the decision event so a failure later in the transaction still
	// rolls both back together.
	if err = s.queueDecisionAnswerNoticeFlow(ctx, tx, x, resolved, in, decidedBy(in, prov), resolutionID, now); err != nil {
		return ResolveDecisionOutcome{}, err
	}
	if flagWas && !x.AwaitingDecision {
		// The flag's own event: true to false, naming the request and who answered.
		if _, _, err = insertEvent(ctx, tx, taskEventInput{TaskID: x.ID, Kind: TaskEventAwaiting, From: x.State, To: x.State, By: in.Actor, Note: "decision-clear " + resolved.ID + " by " + decidedBy(in, prov), Refs: x.Refs, Into: &x, At: now, Field: "awaiting_decision", FromValue: "true", ToValue: "false"}); err != nil {
			return ResolveDecisionOutcome{}, err
		}
	}
	if err = insertDecisionEventTx(ctx, tx, &x, in.Actor, note, now); err != nil {
		return ResolveDecisionOutcome{}, err
	}
	if err = s.mirrorTaskDecisionsFlowTx(ctx, tx, decisionBefore, x, in.Actor, note, 0, now); err != nil {
		return ResolveDecisionOutcome{}, err
	}
	// A declaring dots request reconciles its result on every resolution: the
	// answer completes it, and an answer recorded while another decision still
	// blocks completes later, when that decision closes (hk 4789).
	if x, err = s.reconcileDotsChoiceTx(ctx, tx, x, now); err != nil {
		return ResolveDecisionOutcome{}, err
	}
	// A kind=decide task filed only to carry this request closes with it
	// (operator decision 417, hk 5201).
	if err = s.closeQuestionTaskTx(ctx, tx, &x, resolved.ID, in.Actor, now); err != nil {
		return ResolveDecisionOutcome{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return ResolveDecisionOutcome{}, err
	}
	return ResolveDecisionOutcome{Result: DecisionResultAnswered, ResolutionID: resolutionID, AttemptID: attemptID, Task: x, Request: resolved}, nil
}

// checkDecisionDenyInput checks the shape of a deny: only a verified
// operator path denies, it names one attempt, and its receipt is the one
// free-text field.
func checkDecisionDenyInput(in ResolveDecisionInput) error {
	if !in.Verified {
		return invalidDecisionRequest("deny needs a verified operator path")
	}
	if in.DeniesAttemptID < 1 {
		return invalidDecisionRequest("attempt_id must be positive")
	}
	if !strings.HasPrefix(in.RequestID, "dr-") || !validDecisionLine(in.RequestID, 64) {
		return invalidDecisionRequest("request_id is required (dr-<task>-<revision>)")
	}
	if in.Option != "" || in.Text != "" || in.Responder != "" {
		return invalidDecisionRequest("deny takes a receipt only")
	}
	if in.Receipt != "" && !validDecisionLine(in.Receipt, DecisionRequestReceiptMaxBytes) {
		return invalidDecisionRequest(fmt.Sprintf("receipt must be one line of at most %d bytes", DecisionRequestReceiptMaxBytes))
	}
	return nil
}

// denyDecisionAttempt records the operator's deny of one pending_confirmation
// attempt of the open request revision. The denied row is never updated: the
// deny is its own attempt pointing at it, the request stays open and no
// resolution is written. The caller holds the task row lock.
func (s *Store) denyDecisionAttempt(ctx context.Context, tx transaction, in ResolveDecisionInput, attempt decisionAttempt, x Task, request DecisionRequest) (ResolveDecisionOutcome, error) {
	var taskID int64
	var result, revisionRequestID string
	err := tx.QueryRow(ctx, sqlFor(tx, `SELECT task_id,result,revision_request_id FROM decision_answer_attempts WHERE id=$1 FOR SHARE`, `SELECT task_id,result,revision_request_id FROM decision_answer_attempts WHERE id=? FOR SHARE`), in.DeniesAttemptID).Scan(&taskID, &result, &revisionRequestID)
	if errors.Is(err, ErrNoRows) {
		return ResolveDecisionOutcome{}, ErrDecisionAttemptNotFound
	}
	if err != nil {
		return ResolveDecisionOutcome{}, err
	}
	if taskID != x.ID || result != DecisionResultPendingConfirmation || revisionRequestID != request.ID {
		return ResolveDecisionOutcome{}, ErrDecisionAttemptNotPending
	}
	var denied bool
	if err = tx.QueryRow(ctx, sqlFor(tx, `SELECT EXISTS(SELECT 1 FROM decision_answer_attempts WHERE denies_attempt_id=$1)`, `SELECT EXISTS(SELECT 1 FROM decision_answer_attempts WHERE denies_attempt_id=?)`), in.DeniesAttemptID).Scan(&denied); err != nil {
		return ResolveDecisionOutcome{}, err
	}
	if denied {
		return ResolveDecisionOutcome{}, ErrDecisionAttemptDenied
	}
	attempt.result = DecisionResultDenied
	attempt.deniesAttemptID = in.DeniesAttemptID
	attempt.receipt = in.Receipt
	id, err := insertDecisionAttemptTx(ctx, tx, attempt)
	if errors.Is(mapDriverError(err), ErrDecisionAttemptDenied) {
		return ResolveDecisionOutcome{}, ErrDecisionAttemptDenied
	}
	if err != nil {
		return ResolveDecisionOutcome{}, err
	}
	note := fmt.Sprintf("decision-denied %s attempt %d", request.ID, in.DeniesAttemptID)
	if in.Receipt != "" {
		note += " receipt " + in.Receipt
	}
	if err = s.queueDecisionDenyNoticeFlow(ctx, tx, x, request, in, id, attempt.at); err != nil {
		return ResolveDecisionOutcome{}, err
	}
	if err = insertDecisionEventTx(ctx, tx, &x, in.Actor, note, attempt.at); err != nil {
		return ResolveDecisionOutcome{}, err
	}
	if err = tx.Commit(ctx); err != nil {
		return ResolveDecisionOutcome{}, err
	}
	return ResolveDecisionOutcome{Result: DecisionResultDenied, AttemptID: id, Task: x, Request: request}, nil
}

// decisionResolutionID is the id of the resolution row of one logical request
// and revision, 0 when none exists (a request answered before version 43).
func decisionResolutionID(ctx context.Context, q rowQuerier, root string, revision int) (int64, error) {
	var id int64
	err := q.QueryRow(ctx, sqlFor(q, `SELECT resolution_id FROM decision_resolutions WHERE request_id=$1 AND question_revision=$2`, `SELECT resolution_id FROM decision_resolutions WHERE request_id=? AND question_revision=?`), root, revision).Scan(&id)
	if errors.Is(err, ErrNoRows) {
		return 0, nil
	}
	return id, err
}

// decisionReplay is a stored attempt returned for a re-sent delivery: the
// outcome and, for a refused one, the error the first delivery got.
type decisionReplay struct {
	out ResolveDecisionOutcome
	err error
}

// decisionFromDotsReply checks the recorded origin of a decision on a
// relaned legacy request, including a revision that is no longer current.
func decisionFromDotsReply(ctx context.Context, tx transaction, x Task, requestID string) (bool, error) {
	var request DecisionRequest
	if current := x.Refs.DecisionRequest; current != nil && current.ID == requestID {
		request = *current
	} else {
		var snapshot []byte
		err := tx.QueryRow(ctx, sqlFor(tx,
			`SELECT refs->'decision_request' FROM task_events WHERE task_id=$1 AND kind IN ('decision','awaiting_decision')
			 AND refs->'decision_request'->>'id'=$2 ORDER BY id DESC LIMIT 1`,
			`SELECT JSON_EXTRACT(refs,'$.decision_request') FROM task_events WHERE task_id=? AND kind IN ('decision','awaiting_decision')
			 AND `+reportJSONText("refs", "$.decision_request.id")+`=? ORDER BY id DESC LIMIT 1`), x.ID, requestID).Scan(&snapshot)
		if errors.Is(err, ErrNoRows) {
			return false, nil
		}
		if err != nil {
			return false, err
		}
		if _, err := scanJSONB(snapshot, &request); err != nil {
			return false, err
		}
	}
	if request.DotsQuestionCommentID != 0 {
		return true, nil
	}
	if request.Doc == "" || x.Refs.DotsChoice == nil {
		return false, nil
	}
	var linked bool
	err := tx.QueryRow(ctx, sqlFor(tx,
		`SELECT EXISTS (SELECT 1 FROM dots_results d JOIN task_events e ON e.task_id=d.task_id AND e.source_ref=d.comment_id
		 WHERE d.task_id=$1 AND d.document_key=$2 AND d.kind='RESULT' AND e.source='dots-hk-chatgpt')`,
		`SELECT EXISTS (SELECT 1 FROM dots_results d JOIN task_events e ON e.task_id=d.task_id AND e.source_ref=d.comment_id
		 WHERE d.task_id=? AND d.document_key=? AND d.kind='RESULT' AND e.source='dots-hk-chatgpt')`), x.ID, request.Doc).Scan(&linked)
	return linked, err
}

// replayDecisionAttempt looks up (channel, event_key). With the same payload
// hash it rebuilds the first delivery's outcome and writes nothing; with
// another it is ErrDecisionEventKeyConflict. The rebuilt outcome carries the
// first delivery's result, sentinel, attempt id, resolution id and request;
// only Duplicate is set, and Task is the live task. A later confirmation of a
// pending_confirmation attempt is a new attempt under its own key: it never
// rewrites the pending one, so the pending replay still reports the open
// request the first delivery saw (R2).
func replayDecisionAttempt(ctx context.Context, tx transaction, in ResolveDecisionInput, eventKey, hash string, x Task) (decisionReplay, bool, error) {
	var attemptID int64
	var revision int
	var storedHash, result, revisionRequestID, root string
	err := tx.QueryRow(ctx, sqlFor(tx, `SELECT id,payload_hash,result,revision_request_id,COALESCE(request_id,''),COALESCE(question_revision,0) FROM decision_answer_attempts WHERE channel=$1 AND event_key=$2`, `SELECT id,payload_hash,result,revision_request_id,COALESCE(request_id,''),COALESCE(question_revision,0) FROM decision_answer_attempts WHERE channel=? AND event_key=?`), in.Channel, eventKey).
		Scan(&attemptID, &storedHash, &result, &revisionRequestID, &root, &revision)
	if errors.Is(err, ErrNoRows) {
		return decisionReplay{}, false, nil
	}
	if err != nil {
		return decisionReplay{}, false, err
	}
	if storedHash != hash {
		return decisionReplay{}, false, ErrDecisionEventKeyConflict
	}
	out := ResolveDecisionOutcome{Result: result, Duplicate: true, AttemptID: attemptID, Task: x}
	if x.Refs.DecisionRequest != nil {
		out.Request = *x.Refs.DecisionRequest
	}
	// A pending attempt saw the request open; a later confirmation closed it.
	// Any other attempt reports the request it addressed, as it stands.
	wantStatus := ""
	if result == DecisionResultPendingConfirmation {
		wantStatus = DecisionRequestOpen
	}
	if out.Request.ID != revisionRequestID || (wantStatus != "" && out.Request.Status != wantStatus) {
		// The revision moved on or was closed; report the request as it was.
		var snapshot []byte
		snapshotSQL, snapshotArgs := `SELECT refs->'decision_request' FROM task_events WHERE task_id=$1 AND kind='decision' AND refs->'decision_request'->>'id'=$2 AND ($3::text='' OR refs->'decision_request'->>'status'=$3::text) ORDER BY id DESC LIMIT 1`, []any{x.ID, revisionRequestID, wantStatus}
		if dialectFor(tx) == mysqlDialect {
			snapshotSQL = `SELECT JSON_EXTRACT(refs,'$.decision_request') FROM task_events WHERE task_id=? AND kind='decision' AND ` + reportJSONText("refs", "$.decision_request.id") + `=? AND (?='' OR ` + reportJSONText("refs", "$.decision_request.status") + `=?) ORDER BY id DESC LIMIT 1`
			snapshotArgs = []any{x.ID, revisionRequestID, wantStatus, wantStatus}
		}
		err = tx.QueryRow(ctx, snapshotSQL, snapshotArgs...).Scan(&snapshot)
		if err != nil && !errors.Is(err, ErrNoRows) {
			return decisionReplay{}, false, err
		}
		var request DecisionRequest
		if ok, err := scanJSONB(snapshot, &request); err != nil {
			return decisionReplay{}, false, err
		} else if ok {
			out.Request = request
		}
	}
	err = tx.QueryRow(ctx, sqlFor(tx, `SELECT resolution_id FROM decision_resolutions WHERE attempt_id=$1`, `SELECT resolution_id FROM decision_resolutions WHERE attempt_id=?`), attemptID).Scan(&out.ResolutionID)
	if err != nil && !errors.Is(err, ErrNoRows) {
		return decisionReplay{}, false, err
	}
	if out.ResolutionID == 0 && result == DecisionResultAnswered && root != "" && revision > 0 {
		// An identical answer to a closed request is its own attempt without
		// a resolution row; it reports the one resolution of that revision.
		if out.ResolutionID, err = decisionResolutionID(ctx, tx, root, revision); err != nil {
			return decisionReplay{}, false, err
		}
	}
	switch result {
	case decisionAttemptRefused:
		out.Result = ""
		out.Duplicate = false
		return decisionReplay{out: out, err: refusedAttemptError(in)}, true, nil
	case DecisionResultStaleRevision:
		out.Refusal = ErrDecisionRequestStale
	case DecisionResultConflict, DecisionResultExpired:
		out.Refusal = ErrDecisionRequestResolved
	case DecisionResultSuperseded:
		// A superseded result answers 409 stale for an id outside the chain,
		// and 409 resolved for a request that was withdrawn.
		out.Refusal = ErrDecisionRequestStale
		if out.Request.ID == revisionRequestID && out.Request.Status == DecisionRequestWithdrawn {
			out.Refusal = ErrDecisionRequestResolved
		}
	}
	return decisionReplay{out: out}, true, nil
}

// refusedAttemptError rebuilds the refusal a stored refused attempt returned.
// The assistant refuses with the assistant sentinel. A session refusal is that
// or a ref mismatch; a dots refusal is the operator_only gate or a ref
// mismatch. Both are decidable from the claim and the request id, which a
// replay repeats (the same event key with the same payload hash): a claim whose
// ref binds another request or revision, else the channel's own gate.
func refusedAttemptError(in ResolveDecisionInput) error {
	if in.Channel != DecisionChannelDots && in.Channel != DecisionChannelSession {
		return ErrDecisionRequestHumanOnly
	}
	if p := normalizeAssistantProvenance(in); p.effective() == DecisionProvenanceOperatorDecided && p.ref != in.RequestID {
		return ErrProvenanceRefMismatch
	}
	if in.Channel == DecisionChannelSession {
		return ErrDecisionRequestHumanOnly
	}
	return ErrOperatorOnlyDecision
}
