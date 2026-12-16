package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/mgh3326/handoffkeep/internal/guard"
)

// A decision request is the structured record of one question a lane puts to
// the operator (#618, hk:doc task/2026-09-24/console-req-1 수정 AC). It
// extends the existing decision model instead of adding a table: the current
// request lives in tasks.refs.decision_request next to the existing
// refs.decision_options (its choices), and every write appends a task_events
// row whose refs snapshot keeps the full request. History is read back from
// those snapshots, so the record is append-only without a new table.
//
// Invariants:
//   - one current request per task; a different request replaces an open one
//     only when the caller names it (supersedes), so nothing is silently
//     overwritten, and a new request starts with no resolution — a revision
//     never inherits an older answer;
//   - the recommendation, the no-response action and the response deadline
//     are separate fields: the default may differ from the recommendation;
//   - nothing here applies a default on its own. A passed deadline is only
//     "deadline passed, not applied" until a default_applied resolution
//     carrying a receipt is recorded;
//   - the request's status is independent of the task state: requests may be
//     open on backlog or started tasks, and an open request left on a
//     settled task stays open (shown as uncleaned) until resolved.

const (
	DecisionRequestOpen           = "open"
	DecisionRequestAnswered       = "answered"
	DecisionRequestDefaultApplied = "default_applied"
	DecisionRequestWithdrawn      = "withdrawn"
)

// Byte limits. Labels keep the existing 120-byte option limit (bytes, not
// characters: 40 Hangul syllables fill it); longer outcome text belongs in the
// request document (Doc).
const (
	DecisionRequestActionMaxBytes  = 300
	DecisionRequestReasonMaxBytes  = 500
	DecisionRequestReceiptMaxBytes = 512
	DecisionRequestTextMaxBytes    = 1000
	DecisionOptionLabelMaxBytes    = 120
	DecisionRequestMaxRefs         = 10
	DecisionRequestMaxGrounds      = 10
	DecisionRequestGroundMaxBytes  = 300
	// The operator's decision page compares options by their pictures and
	// videos (hk 4788): at most eight per option, each with a one-line caption.
	DecisionOptionMaxAttachments      = 8
	DecisionOptionCaptionMaxBytes     = 200
	DecisionRequestMaxUnverified      = 10
	DecisionRequestUnverifiedMaxBytes = 300
	// RecommendationReason and OneFix are free text (the requester's longer
	// account and its one suggested fix); Reason stays the single line shown
	// with the recommendation.
	DecisionRequestRecommendationReasonMaxBytes = 2000
	DecisionRequestOneFixMaxBytes               = 1000
)

// TaskEventDecision marks task_events rows that record a decision request or
// its resolution without changing state. Their from/to both carry the
// current state; readers that interpret "to" as a state change must filter
// kind='transition' (every existing reader already does).
const TaskEventDecision = "decision"

var (
	// ErrDecisionRequestOpen refuses a different request while one is open
	// and the caller did not name it in supersedes.
	ErrDecisionRequestOpen = errors.New("decision_request_open")
	// ErrDecisionRequestStale refuses a write addressed to a request that is
	// not the task's current one (superseded, or never existed).
	ErrDecisionRequestStale = errors.New("decision_request_stale")
	// ErrDecisionRequestResolved refuses a second, different resolution.
	ErrDecisionRequestResolved = errors.New("decision_request_resolved")
	// ErrDecisionAssistantKind refuses any resolution kind but answered on
	// the assistant path: default_applied needs a real application receipt
	// and withdrawn is the requester's own close, so neither may come back
	// through an assistant relay.
	ErrDecisionAssistantKind = errors.New("decision_assistant_kind")
	// ErrDecisionRequestHumanOnly refuses the assistant path on a request
	// its producer marked for a human answer only (merge, deploy, spend).
	ErrDecisionRequestHumanOnly = errors.New("decision_request_human_only")
	// ErrInvalidProvenance refuses a provenance value outside the
	// provenance vocabulary — absent means assistant_judgement, anything
	// else must name it or operator_decided exactly.
	ErrInvalidProvenance = errors.New("invalid_provenance")
	// ErrProvenanceRefMismatch refuses an operator_decided answer whose
	// decision_ref does not equal the request id being resolved — a quote
	// recorded for one decision or revision can never answer another.
	ErrProvenanceRefMismatch = errors.New("provenance_ref_mismatch")
	// ErrDecisionPendingConfirmation is what the one-call adapters return for
	// the pending_confirmation result: a human_only answer that no verified
	// operator path gave. The request stays open (ResolveDecision, R1).
	ErrDecisionPendingConfirmation = errors.New("decision_pending_confirmation")
	// ErrDecisionEventKeyConflict refuses an event key that an earlier
	// attempt on the same channel used with a different payload.
	ErrDecisionEventKeyConflict = errors.New("decision_event_key_conflict")
	// ErrDecisionAttemptNotFound refuses a deny naming no attempt.
	ErrDecisionAttemptNotFound = errors.New("decision_attempt_not_found")
	// ErrDecisionAttemptNotPending refuses a deny of an attempt that is not a
	// pending_confirmation of the task's current request revision.
	ErrDecisionAttemptNotPending = errors.New("decision_attempt_not_pending")
	// ErrDecisionAttemptDenied refuses a second deny of one attempt.
	ErrDecisionAttemptDenied = errors.New("decision_attempt_denied")
	// ErrDecisionAttachmentNotFound refuses an option naming a content
	// address no attachment row holds: the page would show an option the
	// operator cannot look at.
	ErrDecisionAttachmentNotFound = errors.New("decision_attachment_not_found")
)

// DecisionAssistantResponder is the resolution responder the server fixes on
// the assistant path for an operator_decided answer: the operator's own
// words arrived through the assistant relay. Callers never supply it.
const DecisionAssistantResponder = "operator-via-berry"

// DecisionAssistantJudgementResponder is the responder the server fixes on
// an assistant_judgement answer — the assistant's own judgement must not
// read as the operator's, so this responder never says operator.
const DecisionAssistantJudgementResponder = "assistant-via-berry"

// Answer provenance (design/2026-10-12/mgh36-pr4-provenance-contract): an
// assistant answer is either the operator's verbatim decision relayed by the
// assistant (operator_decided — accepted even for human_only, recorded
// decided_by=operator) or the assistant's own judgement (assistant_judgement
// — refused for human_only, recorded decided_by=assistant). A missing or
// invisible-only quote collapses every claim to assistant_judgement.
const (
	DecisionProvenanceOperatorDecided    = "operator_decided"
	DecisionProvenanceAssistantJudgement = "assistant_judgement"
	DecisionDecidedByOperator            = "operator"
	DecisionDecidedByAssistant           = "assistant"
)

// DecisionOperatorQuoteMaxBytes bounds the operator's verbatim words.
const DecisionOperatorQuoteMaxBytes = 2000

// ErrInvalidDecisionRequest wraps every validation failure so the API can
// return the specific reason while still classifying it as a bad request.
var ErrInvalidDecisionRequest = errors.New("invalid_decision_request")

func invalidDecisionRequest(reason string) error {
	return fmt.Errorf("%w: %s", ErrInvalidDecisionRequest, reason)
}

type DecisionRequest struct {
	ID         string `json:"id"`
	Revision   int    `json:"revision"`
	Supersedes string `json:"supersedes,omitempty"`
	// Root is the id of the first revision of this logical request: a request
	// that supersedes nothing is its own root, a superseding one inherits the
	// current root. A request recorded before Root existed has none; RootID
	// reads it as the request's own id.
	Root     string `json:"root,omitempty"`
	Status   string `json:"status"`
	Question string `json:"question"`
	// DotsQuestionCommentID names the dots QUESTION reply (its task comment)
	// this request was opened from. Closing the request closes that exact
	// row, even when another reply repeats the same text (hk 5000).
	DotsQuestionCommentID int64 `json:"dots_question_comment_id,omitempty"`
	// Reason explains the recommendation; the recommended key itself is the
	// existing DecisionOption.Recommended flag.
	Reason string `json:"reason,omitempty"`
	// RecommendationReason is the requester's longer account of why it
	// recommends an option (free text, may run over several lines).
	RecommendationReason string `json:"recommendation_reason,omitempty"`
	// Unverified lists what the requester could not check, so the operator
	// sees the limits of the material before choosing.
	Unverified []string `json:"unverified,omitempty"`
	// OneFix is the requester's one suggested fix (free text).
	OneFix         string     `json:"one_fix,omitempty"`
	DefaultAction  string     `json:"default_action"`
	DefaultOption  string     `json:"default_option,omitempty"`
	DefaultTrigger string     `json:"default_trigger,omitempty"`
	DueAt          *time.Time `json:"due_at,omitempty"`
	Doc            string     `json:"doc,omitempty"`
	// Refs are short pointers the question depends on. They count toward ver.
	Refs []string `json:"refs,omitempty"`
	// Grounds are the facts the recommendation rests on, one line each. The
	// request row keeps them in decision_requests.grounds (a JSON array, the
	// column decision records already use).
	Grounds []string `json:"grounds,omitempty"`
	// RequestLane is the lane that asked. The answer notice also goes there
	// when it differs from the task's lane (decision_answer_notify.go).
	RequestLane string    `json:"request_lane,omitempty"`
	RequestedBy string    `json:"requested_by"`
	RequestedAt time.Time `json:"requested_at"`
	// HumanOnly marks a request the assistant path must not answer — the
	// producer's structural "a human decides this" (merge, deploy, spend).
	HumanOnly bool `json:"human_only,omitempty"`
	// AnswerPolicy is the producer's answer policy (design v1.1 §10.3): empty
	// or operator_relay_allowed lets a relayed answer close the request,
	// operator_direct makes it wait for a verified path. Read it through
	// EffectivePolicy, which also folds in human_only and dispositions.
	AnswerPolicy string `json:"answer_policy,omitempty"`
	// WithdrawnReason names why a withdrawn request has no operator text: the
	// task settled before anyone answered it (DecisionWithdrawnTaskSettled, hk 6339).
	WithdrawnReason string              `json:"withdrawn_reason,omitempty"`
	Resolution      *DecisionResolution `json:"resolution,omitempty"`
}

// Answer policies (DecisionRequest.AnswerPolicy).
const (
	DecisionPolicyOperatorDirect = "operator_direct"
	DecisionPolicyRelayAllowed   = "operator_relay_allowed"
)

// normalAnswerPolicy reads an empty policy as operator_relay_allowed.
func normalAnswerPolicy(policy string) string {
	if policy == "" {
		return DecisionPolicyRelayAllowed
	}
	return policy
}

// EffectivePolicy is the policy ResolveDecision enforces: operator_direct
// when the request is human_only, belongs to a disposition item, or names
// operator_direct itself; operator_relay_allowed otherwise.
func (r DecisionRequest) EffectivePolicy(disposition bool) string {
	if r.HumanOnly || disposition || r.AnswerPolicy == DecisionPolicyOperatorDirect {
		return DecisionPolicyOperatorDirect
	}
	return DecisionPolicyRelayAllowed
}

// RootID is the logical request this revision belongs to: the Root field, or
// the request's own id when it predates Root.
func (r DecisionRequest) RootID() string {
	if r.Root != "" {
		return r.Root
	}
	return r.ID
}

// DecisionResolution closes a request. By is the authenticated recorder;
// Responder optionally names who actually answered (e.g. "operator") when a
// lane records an answer given elsewhere. The provenance fields record how
// an assistant-path answer was reached: Provenance names the claim,
// DecidedBy who actually decided (the operator's quote, or the assistant's
// judgement), and OperatorQuote/DecisionRef carry the verbatim words bound
// to this exact request id. Operator-path and pre-provenance resolutions
// leave all four empty.
type DecisionResolution struct {
	Kind      string    `json:"kind"`
	Option    string    `json:"option,omitempty"`
	Text      string    `json:"text,omitempty"`
	Receipt   string    `json:"receipt,omitempty"`
	Responder string    `json:"responder,omitempty"`
	By        string    `json:"by"`
	At        time.Time `json:"at"`

	Provenance    string `json:"provenance,omitempty"`
	OperatorQuote string `json:"operator_quote,omitempty"`
	DecisionRef   string `json:"decision_ref,omitempty"`
	DecidedBy     string `json:"decided_by,omitempty"`

	// Linear is the audit record of an answer given on the request's Linear
	// issue before the connector was retired (hk 4425). Nothing writes it
	// now; it is kept verbatim so a stored answer keeps its audit.
	Linear json.RawMessage `json:"linear,omitempty"`
}

// DecisionRequestInput is the producer's request. Options carries the
// existing decision option model (keys A–F, one optional recommendation).
type DecisionRequestInput struct {
	Question string          `json:"question"`
	Options  DecisionOptions `json:"options"`
	Reason   string          `json:"reason,omitempty"`
	// RecommendationReason, Unverified and OneFix carry the requester's
	// account of its recommendation, the limits of what it checked, and its
	// one suggested fix (hk 4788). All optional; a producer that sends none
	// records the same request it did before they existed.
	RecommendationReason string     `json:"recommendation_reason,omitempty"`
	Unverified           []string   `json:"unverified,omitempty"`
	OneFix               string     `json:"one_fix,omitempty"`
	DefaultAction        string     `json:"default_action"`
	DefaultOption        string     `json:"default_option,omitempty"`
	DefaultTrigger       string     `json:"default_trigger,omitempty"`
	DueAt                *time.Time `json:"due_at,omitempty"`
	Doc                  string     `json:"doc,omitempty"`
	Refs                 []string   `json:"refs,omitempty"`
	// Grounds and RequestLane: see DecisionRequest.
	Grounds     []string `json:"grounds,omitempty"`
	RequestLane string   `json:"request_lane,omitempty"`
	Supersedes  string   `json:"supersedes,omitempty"`
	// Block also sets the task's awaiting_decision flag in the same
	// transaction (a request that stops the work). Without it the state is unchanged.
	Block bool `json:"block,omitempty"`
	// HumanOnly marks the request as answerable only by the human operator's
	// own paths; the assistant resolve path refuses it. Producers asking
	// about merge, deploy or spend mark this.
	HumanOnly bool `json:"human_only,omitempty"`
	// AnswerPolicy is operator_direct or operator_relay_allowed; empty means
	// operator_relay_allowed. human_only allows only operator_direct.
	AnswerPolicy string `json:"answer_policy,omitempty"`
	// DotsQuestionCommentID links the request to the dots QUESTION it came
	// from. hk writes it only from ReplyDots; it is never decoded from a
	// request body.
	DotsQuestionCommentID int64 `json:"-"`
}

type DecisionResolveInput struct {
	RequestID string `json:"request_id"`
	Kind      string `json:"kind"`
	Option    string `json:"option,omitempty"`
	Text      string `json:"text,omitempty"`
	Receipt   string `json:"receipt,omitempty"`
	Responder string `json:"responder,omitempty"`
	// EventKey makes a re-sent answer replay the first delivery's result (see
	// ResolveDecisionInput.EventKey). Optional.
	EventKey string `json:"event_key,omitempty"`
	// RecordingLane is the lane whose session records a session-channel
	// answer (the CLI sends PANEWIRE_LANE). It is self-reported: it only
	// decides whether a lane is told about its own answer
	// (decisionSelfRecordedAnswer, hk 5527 and hk 6481). Optional.
	RecordingLane string `json:"recording_lane,omitempty"`
}

// DecisionAssistantResolveInput is what the assistant path accepts: the
// request to answer and the answer. Kind is optional and may only be
// "answered". Responder and By are not fields at all — the server fixes
// Responder by provenance and By is the authenticated client.
// Provenance names the answer's origin: "operator_decided" passes the
// operator's verbatim words in OperatorQuote bound to this request id by
// DecisionRef (which must equal RequestID exactly); absent or
// "assistant_judgement" is the assistant's own answer. An operator_decided
// claim with a blank or invisible-only quote is treated as
// assistant_judgement — no quote, no operator decision.
type DecisionAssistantResolveInput struct {
	RequestID     string `json:"request_id"`
	Kind          string `json:"kind,omitempty"`
	Option        string `json:"option,omitempty"`
	Text          string `json:"text,omitempty"`
	Provenance    string `json:"provenance,omitempty"`
	OperatorQuote string `json:"operator_quote,omitempty"`
	DecisionRef   string `json:"decision_ref,omitempty"`
	EventKey      string `json:"event_key,omitempty"`
}

// assistantProvenance normalizes one assistant resolve's provenance claim.
// claimed is the caller's value (absent folds to assistant_judgement); quote
// and ref are the raw fields. effective() is what the record and every gate
// use: only a quote with a visible rune under an operator_decided claim
// counts as the operator's decision (see quoteVisible).
type assistantProvenance struct {
	claimed string
	quote   string
	ref     string
}

func normalizeAssistantProvenance(in ResolveDecisionInput) assistantProvenance {
	p := assistantProvenance{claimed: in.Provenance, quote: in.OperatorQuote, ref: in.DecisionRef}
	if p.claimed == "" {
		p.claimed = DecisionProvenanceAssistantJudgement
	}
	return p
}

func (p assistantProvenance) valid() bool {
	return p.claimed == DecisionProvenanceOperatorDecided || p.claimed == DecisionProvenanceAssistantJudgement
}

// quoteVisible reports whether the quote carries any rune a reader can
// see. Amendment 1 (A1): "non-empty" is judged after removing
// whitespace, Unicode Cc and Cf, default-ignorable code points and
// variation selectors — the same normalization as taskReasonText — so a
// quote made only of invisible runes is no quote at all and folds to
// assistant_judgement. The recorded quote keeps the caller's original
// text; this test only gates the claim.
func quoteVisible(q string) bool {
	return strings.IndexFunc(q, func(r rune) bool {
		return !(unicode.IsSpace(r) || unicode.Is(unicode.Cf, r) || unicode.Is(unicode.Cc, r) ||
			unicode.Is(unicode.Variation_Selector, r) || unicode.Is(unicode.Other_Default_Ignorable_Code_Point, r))
	}) >= 0
}

func (p assistantProvenance) effective() string {
	if p.claimed == DecisionProvenanceOperatorDecided && quoteVisible(p.quote) {
		return DecisionProvenanceOperatorDecided
	}
	return DecisionProvenanceAssistantJudgement
}

func (p assistantProvenance) decidedBy() string {
	if p.effective() == DecisionProvenanceOperatorDecided {
		return DecisionDecidedByOperator
	}
	return DecisionDecidedByAssistant
}

func (p assistantProvenance) responder() string {
	if p.effective() == DecisionProvenanceOperatorDecided {
		return DecisionAssistantResponder
	}
	return DecisionAssistantJudgementResponder
}

// recordedQuote and recordedRef are what the resolution keeps: the verbatim
// words and their binding exist only for an operator_decided answer — a
// judgement never stores a claim it did not act on.
func (p assistantProvenance) recordedQuote() string {
	if p.effective() == DecisionProvenanceOperatorDecided {
		return p.quote
	}
	return ""
}

func (p assistantProvenance) recordedRef() string {
	if p.effective() == DecisionProvenanceOperatorDecided {
		return p.ref
	}
	return ""
}

func (p assistantProvenance) marker() string {
	if p.effective() == DecisionProvenanceOperatorDecided {
		return "(operator quote)"
	}
	return "(assistant judgement)"
}

// DecisionRequestResult is what a producer needs to notify: the recorded
// request (its id is what pane notifications carry) and whether this call
// was a retry of an already recorded request.
type DecisionRequestResult struct {
	Task      Task            `json:"task"`
	Request   DecisionRequest `json:"request"`
	Duplicate bool            `json:"duplicate"`
	// Result, ResolutionID and AttemptID are set by an answer (ResolveDecision);
	// a recorded request leaves them empty.
	Result       string `json:"result,omitempty"`
	ResolutionID int64  `json:"resolution_id,omitempty"`
	AttemptID    int64  `json:"attempt_id,omitempty"`
}

func decisionRequestID(taskID int64, revision int) string {
	return "dr-" + strconv.FormatInt(taskID, 10) + "-" + strconv.Itoa(revision)
}

// ParseDecisionRequestID splits a dr-<task>-<revision> request id into its
// parts; anything else reports not-ok.
func ParseDecisionRequestID(id string) (taskID int64, revision int, ok bool) {
	rest, found := strings.CutPrefix(id, "dr-")
	if !found {
		return 0, 0, false
	}
	cut := strings.LastIndexByte(rest, '-')
	if cut < 0 {
		return 0, 0, false
	}
	task, err := strconv.ParseInt(rest[:cut], 10, 64)
	if err != nil || task < 1 {
		return 0, 0, false
	}
	rev, err := strconv.Atoi(rest[cut+1:])
	if err != nil || rev < 1 {
		return 0, 0, false
	}
	return task, rev, true
}

// validDecisionLine accepts one non-empty line of printable text.
func validDecisionLine(value string, max int) bool {
	if value != strings.TrimSpace(value) || value == "" || len(value) > max || !utf8.ValidString(value) {
		return false
	}
	for _, r := range value {
		if r < 0x20 || (r >= 0x7f && r <= 0x9f) {
			return false
		}
	}
	return true
}

func optionKeys(options DecisionOptions) map[string]bool {
	keys := map[string]bool{}
	for _, option := range options.Options {
		keys[option.Key] = true
	}
	return keys
}

// CheckDecisionOptionsDetailed names the first reason options are
// refused. It applies the same rules as validDecisionOptions.
func CheckDecisionOptionsDetailed(x DecisionOptions) error {
	if len(x.Options) == 0 {
		return invalidDecisionRequest("at least one option is required")
	}
	if len(x.Options) > 6 {
		return invalidDecisionRequest("at most six options are allowed")
	}
	seen := map[string]bool{}
	recommended := 0
	for _, option := range x.Options {
		if !validDecisionOptionKey(option.Key) {
			return invalidDecisionRequest("option keys are single letters A-F")
		}
		if seen[option.Key] {
			return invalidDecisionRequest("duplicate option key " + option.Key)
		}
		seen[option.Key] = true
		if len(option.Label) > DecisionOptionLabelMaxBytes {
			return invalidDecisionRequest(fmt.Sprintf("option %s label is %d bytes; the limit is %d bytes (not characters) — put longer outcome text in the request document", option.Key, len(option.Label), DecisionOptionLabelMaxBytes))
		}
		if !validDecisionOptionLabel(option.Label) {
			return invalidDecisionRequest("option " + option.Key + " label must be one trimmed line without | or ;")
		}
		if err := checkDecisionOptionAttachments(option); err != nil {
			return err
		}
		if option.Recommended {
			recommended++
		}
	}
	if recommended > 1 {
		return invalidDecisionRequest("at most one option may be recommended")
	}
	return nil
}

// checkDecisionOptionAttachments names the first reason an option's pictures
// and videos are refused. It checks shape only; whether each address exists
// is decided against the attachments table when the request is written.
func checkDecisionOptionAttachments(option DecisionOption) error {
	if len(option.Attachments) > DecisionOptionMaxAttachments {
		return invalidDecisionRequest(fmt.Sprintf("option %s has %d attachments; at most %d are allowed", option.Key, len(option.Attachments), DecisionOptionMaxAttachments))
	}
	seen := map[string]bool{}
	for _, attachment := range option.Attachments {
		if !attachmentSHARE.MatchString(attachment.SHA256) {
			return invalidDecisionRequest("option " + option.Key + " attachment sha256 must be 64 lower-case hex characters")
		}
		if seen[attachment.SHA256] {
			return invalidDecisionRequest("option " + option.Key + " lists attachment " + attachment.SHA256 + " twice")
		}
		seen[attachment.SHA256] = true
		if attachment.Caption != "" && (!validText(attachment.Caption, DecisionOptionCaptionMaxBytes) || !utf8.ValidString(attachment.Caption)) {
			return invalidDecisionRequest(fmt.Sprintf("option %s attachment caption is %d bytes; the limit is %d bytes", option.Key, len(attachment.Caption), DecisionOptionCaptionMaxBytes))
		}
		if !validDecisionAttachmentCaption(attachment.Caption) {
			return invalidDecisionRequest("option " + option.Key + " attachment caption must be one trimmed line")
		}
	}
	return nil
}

// CheckDecisionRequestInput checks a request before anything is written.
// It is exported so the CLI can report the exact reason locally.
func CheckDecisionRequestInput(in DecisionRequestInput) error {
	if strings.TrimSpace(in.Question) == "" {
		return invalidDecisionRequest("question is required")
	}
	if !validText(in.Question, MaxBytes) || !utf8.ValidString(in.Question) {
		return invalidDecisionRequest("question is not valid text")
	}
	if err := CheckDecisionOptionsDetailed(in.Options); err != nil {
		return err
	}
	if !validDecisionLine(in.DefaultAction, DecisionRequestActionMaxBytes) {
		return invalidDecisionRequest(fmt.Sprintf("default action is required: one line of at most %d bytes (write \"자동 적용 없음\" when nothing is applied on silence)", DecisionRequestActionMaxBytes))
	}
	if in.DefaultOption != "" && !optionKeys(in.Options)[in.DefaultOption] {
		return invalidDecisionRequest("default option must name a supplied option key")
	}
	if in.DefaultTrigger != "" && !validDecisionLine(in.DefaultTrigger, DecisionRequestActionMaxBytes) {
		return invalidDecisionRequest(fmt.Sprintf("default trigger must be one line of at most %d bytes", DecisionRequestActionMaxBytes))
	}
	if in.Reason != "" && !validDecisionLine(in.Reason, DecisionRequestReasonMaxBytes) {
		return invalidDecisionRequest(fmt.Sprintf("recommendation reason must be one line of at most %d bytes", DecisionRequestReasonMaxBytes))
	}
	if in.RecommendationReason != "" && (!validText(in.RecommendationReason, DecisionRequestRecommendationReasonMaxBytes) || !utf8.ValidString(in.RecommendationReason) || strings.TrimSpace(in.RecommendationReason) == "") {
		return invalidDecisionRequest(fmt.Sprintf("recommendation_reason must be at most %d bytes", DecisionRequestRecommendationReasonMaxBytes))
	}
	if in.OneFix != "" && (!validText(in.OneFix, DecisionRequestOneFixMaxBytes) || !utf8.ValidString(in.OneFix) || strings.TrimSpace(in.OneFix) == "") {
		return invalidDecisionRequest(fmt.Sprintf("one_fix must be at most %d bytes", DecisionRequestOneFixMaxBytes))
	}
	if len(in.Unverified) > DecisionRequestMaxUnverified {
		return invalidDecisionRequest(fmt.Sprintf("at most %d unverified items are allowed", DecisionRequestMaxUnverified))
	}
	for _, item := range in.Unverified {
		if !validDecisionLine(item, DecisionRequestUnverifiedMaxBytes) {
			return invalidDecisionRequest(fmt.Sprintf("each unverified item must be one line of at most %d bytes", DecisionRequestUnverifiedMaxBytes))
		}
	}
	if in.Doc != "" && !ValidBodyDoc(in.Doc) {
		return invalidDecisionRequest("doc must be a document key or key#section")
	}
	if len(in.Refs) > DecisionRequestMaxRefs {
		return invalidDecisionRequest(fmt.Sprintf("at most %d refs are allowed", DecisionRequestMaxRefs))
	}
	for _, ref := range in.Refs {
		if !validDecisionLine(ref, DecisionRequestActionMaxBytes) {
			return invalidDecisionRequest(fmt.Sprintf("each ref must be one line of at most %d bytes", DecisionRequestActionMaxBytes))
		}
	}
	if len(in.Grounds) > DecisionRequestMaxGrounds {
		return invalidDecisionRequest(fmt.Sprintf("at most %d grounds are allowed", DecisionRequestMaxGrounds))
	}
	for _, ground := range in.Grounds {
		if !validDecisionLine(ground, DecisionRequestGroundMaxBytes) {
			return invalidDecisionRequest(fmt.Sprintf("each ground must be one line of at most %d bytes", DecisionRequestGroundMaxBytes))
		}
	}
	if in.RequestLane != "" && !validName(in.RequestLane) {
		return invalidDecisionRequest("request_lane must be a lane name")
	}
	if in.Supersedes != "" && !strings.HasPrefix(in.Supersedes, "dr-") {
		return invalidDecisionRequest("supersedes must be a request id (dr-<task>-<revision>)")
	}
	switch in.AnswerPolicy {
	case "", DecisionPolicyOperatorDirect, DecisionPolicyRelayAllowed:
	default:
		return invalidDecisionRequest("answer_policy must be operator_direct or operator_relay_allowed")
	}
	if in.HumanOnly && in.AnswerPolicy == DecisionPolicyRelayAllowed {
		return invalidDecisionRequest("a human_only request takes answer_policy operator_direct")
	}
	return nil
}

// CheckDecisionResolveInput checks the shape of a resolution; option
// membership is checked against the stored request.
func CheckDecisionResolveInput(in DecisionResolveInput) error {
	if !strings.HasPrefix(in.RequestID, "dr-") || !validDecisionLine(in.RequestID, 64) {
		return invalidDecisionRequest("request_id is required (dr-<task>-<revision>)")
	}
	if in.Option != "" && !validDecisionOptionKey(in.Option) {
		return invalidDecisionRequest("option must be a single letter A-F")
	}
	if in.Text != "" && (!validText(in.Text, DecisionRequestTextMaxBytes) || !utf8.ValidString(in.Text) || strings.TrimSpace(in.Text) == "") {
		return invalidDecisionRequest(fmt.Sprintf("text must be at most %d bytes", DecisionRequestTextMaxBytes))
	}
	if in.Responder != "" && !validDecisionLine(in.Responder, 128) {
		return invalidDecisionRequest("responder must be one line of at most 128 bytes")
	}
	if in.Receipt != "" && !validDecisionLine(in.Receipt, DecisionRequestReceiptMaxBytes) {
		return invalidDecisionRequest(fmt.Sprintf("receipt must be one line of at most %d bytes", DecisionRequestReceiptMaxBytes))
	}
	switch in.Kind {
	case DecisionRequestAnswered:
		if in.Option == "" && in.Text == "" {
			return invalidDecisionRequest("an answer needs an option or answer text")
		}
		if in.Receipt != "" {
			return invalidDecisionRequest("receipt belongs to default_applied only")
		}
	case DecisionRequestDefaultApplied:
		// "Applied" is shown only with evidence of the application.
		if in.Receipt == "" {
			return invalidDecisionRequest("default_applied requires a receipt (the application event, PR, or document)")
		}
	case DecisionRequestWithdrawn:
		if in.Text == "" {
			return invalidDecisionRequest("withdrawn requires a reason text")
		}
		if in.Option != "" || in.Receipt != "" {
			return invalidDecisionRequest("withdrawn takes a reason text only")
		}
	default:
		return invalidDecisionRequest("kind must be answered, default_applied or withdrawn")
	}
	return nil
}

func sameDecisionOptions(a, b *DecisionOptions) bool {
	if a == nil || b == nil {
		return a == b
	}
	if a.AllowFree != b.AllowFree || len(a.Options) != len(b.Options) {
		return false
	}
	for i := range a.Options {
		if a.Options[i].Key != b.Options[i].Key || a.Options[i].Label != b.Options[i].Label ||
			a.Options[i].Recommended != b.Options[i].Recommended ||
			!slices.Equal(a.Options[i].Attachments, b.Options[i].Attachments) {
			return false
		}
	}
	return true
}

func sameDue(a, b *time.Time) bool {
	if a == nil || b == nil {
		return a == b
	}
	return a.Equal(*b)
}

// sameDecisionRequest reports whether in re-sends the current request — the
// retry case that must return the same request_id instead of a new one.
func sameDecisionRequest(current DecisionRequest, currentOptions *DecisionOptions, in DecisionRequestInput) bool {
	return current.Question == in.Question && sameDecisionOptions(currentOptions, &in.Options) && current.Reason == in.Reason &&
		current.RecommendationReason == in.RecommendationReason && slices.Equal(current.Unverified, in.Unverified) &&
		current.OneFix == in.OneFix &&
		current.DefaultAction == in.DefaultAction && current.DefaultOption == in.DefaultOption &&
		current.DefaultTrigger == in.DefaultTrigger && sameDue(current.DueAt, in.DueAt) && current.Doc == in.Doc &&
		slices.Equal(current.Refs, in.Refs) && slices.Equal(current.Grounds, in.Grounds) && current.RequestLane == in.RequestLane && current.HumanOnly == in.HumanOnly &&
		normalAnswerPolicy(current.AnswerPolicy) == normalAnswerPolicy(in.AnswerPolicy)
}

func rejectDecisionRequestSecrets(in DecisionRequestInput) error {
	values := []string{in.Question, in.Reason, in.RecommendationReason, in.OneFix, in.DefaultAction, in.DefaultTrigger, in.Doc}
	values = append(values, in.Refs...)
	values = append(values, in.Unverified...)
	values = append(values, in.Grounds...)
	for _, option := range in.Options.Options {
		values = append(values, option.Label)
		for _, attachment := range option.Attachments {
			values = append(values, attachment.Caption)
		}
	}
	return guard.Reject(strings.Join(values, "\n"))
}

// checkDecisionAttachmentsExist refuses the first content address no
// attachments row holds. The sentinel's text is the wire code; the address is
// the caller's own input, so it is not echoed into the reason.
func checkDecisionAttachmentsExist(ctx context.Context, tx pgx.Tx, options DecisionOptions) error {
	return checkDecisionAttachmentsExistTx(ctx, pgTransaction{tx}, options)
}

// checkDecisionAttachmentsExistTx is checkDecisionAttachmentsExist on either
// dialect's transaction.
func checkDecisionAttachmentsExistTx(ctx context.Context, tx transaction, options DecisionOptions) error {
	shas := []string{}
	seen := map[string]bool{}
	for _, option := range options.Options {
		for _, attachment := range option.Attachments {
			if !seen[attachment.SHA256] {
				seen[attachment.SHA256] = true
				shas = append(shas, attachment.SHA256)
			}
		}
	}
	if len(shas) == 0 {
		return nil
	}
	query, args := `SELECT sha256 FROM attachments WHERE sha256 = ANY($1)`, []any{shas}
	if dialectFor(tx) == mysqlDialect {
		args = make([]any, len(shas))
		for i, sha := range shas {
			args[i] = sha
		}
		query = `SELECT sha256 FROM attachments WHERE sha256 IN (` + placeholders(len(shas)) + `)`
	}
	rows, err := tx.Query(ctx, query, args...)
	if err != nil {
		return err
	}
	defer rows.Close()
	found := map[string]bool{}
	for rows.Next() {
		var sha string
		if err := rows.Scan(&sha); err != nil {
			return err
		}
		found[sha] = true
	}
	if err := rows.Err(); err != nil {
		return err
	}
	for _, sha := range shas {
		if !found[sha] {
			return fmt.Errorf("%w: %s", ErrDecisionAttachmentNotFound, sha)
		}
	}
	return nil
}

func insertDecisionEvent(ctx context.Context, tx pgx.Tx, x *Task, by, note string, at time.Time) error {
	return insertDecisionEventTx(ctx, pgTransaction{tx}, x, by, note, at)
}

// insertDecisionEventTx is insertDecisionEvent on either dialect's transaction.
func insertDecisionEventTx(ctx context.Context, tx transaction, x *Task, by, note string, at time.Time) error {
	_, _, err := insertEvent(ctx, tx, taskEventInput{TaskID: x.ID, Kind: "decision", From: x.State, To: x.State, By: by, Note: note, Refs: x.Refs, Into: x, At: at})
	return err
}

func isTerminalTaskState(state string) bool {
	return IsSettledState(state)
}

// RecordDecisionRequest records a request on a task. A byte-identical
// re-send of the task's latest request (with no supersedes, or the same
// supersedes it was recorded with) returns it with Duplicate set and writes
// nothing. A different request while one is open is refused unless
// Supersedes names the open request; the new one gets the next revision and
// no resolution. New requests are refused on merged/dropped tasks.
func (s *Store) RecordDecisionRequest(ctx context.Context, taskID int64, by string, in DecisionRequestInput) (DecisionRequestResult, error) {
	if err := checkDecisionRequestWrite(taskID, by, &in); err != nil {
		return DecisionRequestResult{}, err
	}
	if s != nil && s.dialect == mysqlDialect {
		return s.recordDecisionRequestMySQL(ctx, taskID, by, in)
	}
	var out DecisionRequestResult
	rerr := s.retryTx(ctx, func() error {
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback(ctx)
		result, err := s.recordDecisionRequestTx(ctx, tx, taskID, by, in)
		if err != nil {
			return err
		}
		out = result
		if result.Duplicate {
			return nil
		}
		return tx.Commit(ctx)
	})
	return out, rerr
}

func checkDecisionRequestWrite(taskID int64, by string, in *DecisionRequestInput) error {
	if taskID < 1 {
		return invalidDecisionRequest("task id must be positive")
	}
	if by == "" || !validText(by, 128) {
		return invalidDecisionRequest("requester is required")
	}
	if in.DueAt != nil {
		due := in.DueAt.UTC()
		in.DueAt = &due
	}
	if err := CheckDecisionRequestInput(*in); err != nil {
		return err
	}
	if err := rejectDecisionRequestSecrets(*in); err != nil {
		return err
	}
	return nil
}

func (s *Store) recordDecisionRequestTx(ctx context.Context, tx pgx.Tx, taskID int64, by string, in DecisionRequestInput) (DecisionRequestResult, error) {
	return s.recordDecisionRequestFlowTx(ctx, pgTransaction{tx}, taskID, by, in)
}

// recordDecisionRequestFlowTx is recordDecisionRequestTx on either dialect's
// transaction.
func (s *Store) recordDecisionRequestFlowTx(ctx context.Context, tx transaction, taskID int64, by string, in DecisionRequestInput) (DecisionRequestResult, error) {
	if err := checkDecisionRequestWrite(taskID, by, &in); err != nil {
		return DecisionRequestResult{}, err
	}
	var err error
	if err = s.lockTx(ctx, tx, 8241873001); err != nil {
		return DecisionRequestResult{}, err
	}
	var x Task
	if err = scanTask(tx.QueryRow(ctx, s.q(`SELECT `+taskColumns+` FROM tasks WHERE id=$1 FOR UPDATE`, `SELECT `+taskColumns+` FROM tasks WHERE id=? FOR UPDATE`), taskID), &x); err != nil {
		if errors.Is(err, ErrNoRows) {
			return DecisionRequestResult{}, ErrTaskNotFound
		}
		return DecisionRequestResult{}, err
	}

	decisionBefore := decisionBeforeOf(x)
	// Disposition items have their own closed options and operator route.
	if x.Refs.Disposition != nil {
		return DecisionRequestResult{}, invalidDecisionRequest("disposition items take no decision requests")
	}
	current := x.Refs.DecisionRequest
	// A re-send of the latest request is a duplicate — including a retried
	// supersede, which names the request the recorded one already replaced.
	// Naming the current request itself is an explicit new revision.
	if current != nil && (in.Supersedes == "" || in.Supersedes == current.Supersedes) && sameDecisionRequest(*current, x.Refs.DecisionOptions, in) {
		return DecisionRequestResult{Task: x, Request: *current, Duplicate: true}, nil
	}
	if isTerminalTaskState(x.State) {
		return DecisionRequestResult{}, ErrTaskTerminal
	}
	switch {
	case current == nil && in.Supersedes != "":
		return DecisionRequestResult{}, ErrDecisionRequestStale
	case current != nil && in.Supersedes != "" && in.Supersedes != current.ID:
		return DecisionRequestResult{}, ErrDecisionRequestStale
	case current != nil && current.Status == DecisionRequestOpen && in.Supersedes == "":
		return DecisionRequestResult{}, ErrDecisionRequestOpen
	}
	revision := 1
	if current != nil {
		revision = current.Revision + 1
	}
	now := time.Now().UTC()
	// A superseding request replaces the open one. Its ask_operator QUESTION
	// rows must not stay open, or a targeted answer could resolve the new
	// request with text meant for the old question (hk 5000).
	if _, request := serviceRequestTarget(x); current != nil && in.Supersedes != "" && request {
		if err = s.closeDotsAskOperatorQuestionsFlowTx(ctx, tx, taskID, by, "", 0, now); err != nil {
			return DecisionRequestResult{}, err
		}
	}
	options := in.Options
	// An option's pictures and videos must name attachments this database
	// holds: the operator's page would otherwise show a choice it cannot look
	// at. Checked here, in the writing transaction, so a re-send of a
	// duplicate never reaches it.
	if err = checkDecisionAttachmentsExistTx(ctx, tx, options); err != nil {
		return DecisionRequestResult{}, err
	}
	request := DecisionRequest{
		ID:                    decisionRequestID(taskID, revision),
		Revision:              revision,
		Supersedes:            in.Supersedes,
		Root:                  decisionRequestID(taskID, revision),
		Status:                DecisionRequestOpen,
		Question:              in.Question,
		Reason:                in.Reason,
		RecommendationReason:  in.RecommendationReason,
		Unverified:            in.Unverified,
		OneFix:                in.OneFix,
		DefaultAction:         in.DefaultAction,
		DefaultOption:         in.DefaultOption,
		DefaultTrigger:        in.DefaultTrigger,
		DueAt:                 in.DueAt,
		Doc:                   in.Doc,
		Refs:                  in.Refs,
		Grounds:               in.Grounds,
		RequestLane:           in.RequestLane,
		HumanOnly:             in.HumanOnly,
		AnswerPolicy:          in.AnswerPolicy,
		RequestedBy:           by,
		RequestedAt:           now,
		DotsQuestionCommentID: in.DotsQuestionCommentID,
	}
	if current != nil && in.Supersedes != "" {
		request.Root = current.RootID()
	}
	x.Refs.DecisionRequest = &request
	x.Refs.DecisionOptions = &options
	// A blocking request is also the task's old needs_decision transition: it
	// sets the awaiting_decision flag, and the task keeps its work state.
	setFlag := in.Block && !x.AwaitingDecision
	if setFlag {
		x.AwaitingDecision = true
	}
	x.UpdatedAt = now
	if x, err = writeTaskTx(ctx, tx, x); err != nil {
		return DecisionRequestResult{}, err
	}
	note := "decision-request " + request.ID
	if request.Supersedes != "" {
		note += " (supersedes " + request.Supersedes + ")"
	}
	note += ": " + request.Question
	if setFlag {
		// The event's note keeps the question readers of the flag expect.
		if _, _, err = insertEvent(ctx, tx, taskEventInput{TaskID: taskID, Kind: TaskEventAwaiting, From: x.State, To: x.State, By: by, Note: request.Question, Refs: x.Refs, Into: &x, At: now, Field: "awaiting_decision", FromValue: "false", ToValue: "true"}); err != nil {
			return DecisionRequestResult{}, err
		}
	} else if err = insertDecisionEventTx(ctx, tx, &x, by, note, now); err != nil {
		return DecisionRequestResult{}, err
	}
	if err = s.mirrorTaskDecisionsFlowTx(ctx, tx, decisionBefore, x, by, request.Question, 0, now); err != nil {
		return DecisionRequestResult{}, err
	}
	return DecisionRequestResult{Task: x, Request: request}, nil
}

// sameResolution compares a recorded resolution to a re-sent input. On the
// assistant path it also compares provenance — a re-send that changes the
// claim or the quote is a different answer, never a duplicate. A resolution
// recorded before the provenance fields existed normalizes to
// assistant_judgement decided_by the assistant with the (a) responder, so an
// identical re-send of a pre-upgrade answer is still a duplicate.
func sameResolution(r DecisionResolution, in DecisionResolveInput, prov *assistantProvenance) bool {
	if r.Kind != in.Kind || r.Option != in.Option || r.Text != in.Text || r.Receipt != in.Receipt {
		return false
	}
	if prov == nil {
		return r.Responder == in.Responder
	}
	rec := r
	if rec.Provenance == "" {
		rec.Provenance = DecisionProvenanceAssistantJudgement
	}
	if rec.Provenance == DecisionProvenanceAssistantJudgement {
		if rec.DecidedBy == "" {
			rec.DecidedBy = DecisionDecidedByAssistant
		}
		if rec.Responder == DecisionAssistantResponder {
			rec.Responder = DecisionAssistantJudgementResponder
		}
	}
	return rec.Responder == in.Responder && rec.Provenance == prov.effective() &&
		rec.OperatorQuote == prov.recordedQuote() && rec.DecisionRef == prov.recordedRef() &&
		rec.DecidedBy == prov.decidedBy()
}

// ResolveDecisionRequest closes the task's current request as answered,
// default_applied (receipt required) or withdrawn. It is a one-call adapter
// over ResolveDecision for the cli channel: it maps the input and the outcome
// and decides nothing. Its caller is not a verified operator path, so a
// human_only answer waits for confirmation (ErrDecisionPendingConfirmation).
func (s *Store) ResolveDecisionRequest(ctx context.Context, taskID int64, by string, in DecisionResolveInput) (DecisionRequestResult, error) {
	if taskID < 1 {
		return DecisionRequestResult{}, invalidDecisionRequest("task id must be positive")
	}
	out, err := s.ResolveDecision(ctx, ResolveDecisionInput{
		TaskID: taskID, RequestID: in.RequestID, Kind: in.Kind, Option: in.Option, Text: in.Text,
		Receipt: in.Receipt, Responder: in.Responder, EventKey: in.EventKey,
		Channel: DecisionChannelCLI, Actor: by,
	})
	return out.legacyResult(err)
}

// ResolveDecisionRequestAssistant is the assistant channel's one-call adapter
// over ResolveDecision: the kind is fixed to answered, and Responder and
// DecidedBy are fixed by the answer's provenance inside ResolveDecision.
func (s *Store) ResolveDecisionRequestAssistant(ctx context.Context, taskID int64, by string, in DecisionAssistantResolveInput) (DecisionRequestResult, error) {
	if taskID < 1 {
		return DecisionRequestResult{}, invalidDecisionRequest("task id must be positive")
	}
	out, err := s.ResolveDecision(ctx, ResolveDecisionInput{
		TaskID: taskID, RequestID: in.RequestID, Kind: in.Kind, Option: in.Option, Text: in.Text,
		EventKey: in.EventKey, Channel: DecisionChannelAssistant, Actor: by,
		Provenance: in.Provenance, OperatorQuote: in.OperatorQuote, DecisionRef: in.DecisionRef,
	})
	return out.legacyResult(err)
}

// Display states. They are derived for reading only and never stored:
// "overdue" is a passed deadline with no default recorded as applied, and
// "uncleaned" is an open request on a merged/dropped task.
const (
	DecisionViewOpen           = "open"
	DecisionViewOverdue        = "overdue"
	DecisionViewUncleaned      = "uncleaned"
	DecisionViewAnswered       = "answered"
	DecisionViewDefaultApplied = "default_applied"
	DecisionViewWithdrawn      = "withdrawn"
	DecisionViewSuperseded     = "superseded"
)

// DecisionRequestState derives the display state. Only a recorded
// default_applied resolution (which always carries a receipt) reads as
// applied; time alone never does.
func DecisionRequestState(request DecisionRequest, taskState string, superseded bool, now time.Time) string {
	if superseded {
		return DecisionViewSuperseded
	}
	switch request.Status {
	case DecisionRequestAnswered:
		return DecisionViewAnswered
	case DecisionRequestDefaultApplied:
		if request.Resolution != nil && request.Resolution.Receipt != "" {
			return DecisionViewDefaultApplied
		}
	case DecisionRequestWithdrawn:
		return DecisionViewWithdrawn
	}
	if isTerminalTaskState(taskState) {
		return DecisionViewUncleaned
	}
	if request.DueAt != nil && now.After(*request.DueAt) {
		return DecisionViewOverdue
	}
	return DecisionViewOpen
}

// DecisionRequestEntry is one request as read back from a task: the latest
// recorded snapshot of that request with the options it was asked with.
type DecisionRequestEntry struct {
	Request      DecisionRequest
	Options      *DecisionOptions
	Current      bool
	SupersededBy string
}

// DecisionRequestHistory returns the task's requests, newest revision first.
// The current request comes from the task row; earlier ones from the latest
// task_events snapshot carrying their id. An earlier request whose last
// snapshot is still open was replaced by a later revision: it is superseded,
// and its options and resolution are its own — never the newer request's.
func DecisionRequestHistory(task Task) []DecisionRequestEntry {
	latest := map[string]DecisionRequestEntry{}
	order := []string{}
	for _, event := range task.Events {
		if event.Refs == nil || event.Refs.DecisionRequest == nil {
			continue
		}
		request := *event.Refs.DecisionRequest
		if _, ok := latest[request.ID]; !ok {
			order = append(order, request.ID)
		}
		latest[request.ID] = DecisionRequestEntry{Request: request, Options: event.Refs.DecisionOptions}
	}
	if task.Refs.DecisionRequest != nil {
		request := *task.Refs.DecisionRequest
		if _, ok := latest[request.ID]; !ok {
			order = append(order, request.ID)
		}
		latest[request.ID] = DecisionRequestEntry{Request: request, Options: task.Refs.DecisionOptions, Current: true}
	}
	supersededBy := map[string]string{}
	for _, id := range order {
		if s := latest[id].Request.Supersedes; s != "" {
			supersededBy[s] = id
		}
	}
	out := make([]DecisionRequestEntry, 0, len(order))
	for _, id := range order {
		entry := latest[id]
		if !entry.Current && entry.Request.Status == DecisionRequestOpen {
			entry.SupersededBy = supersededBy[id]
			if entry.SupersededBy == "" {
				// Replaced without a recorded link (never produced by this
				// package); still not the current request, so not open.
				entry.SupersededBy = "?"
			}
		}
		out = append(out, entry)
	}
	for i, j := 0, len(out)-1; i < j; i, j = i+1, j-1 {
		out[i], out[j] = out[j], out[i]
	}
	return out
}

// ListOpenDecisionRequests returns every task whose current request is open,
// whatever the task state: backlog and in_progress requests are listed, and
// merged/dropped ones are listed so the reader can show them as uncleaned.
func (s *Store) ListOpenDecisionRequests(ctx context.Context, limit int) ([]Task, error) {
	if limit < 1 || limit > 1000 {
		limit = 1000
	}
	rows, err := s.db().Query(ctx, s.q(`SELECT `+taskColumns+` FROM tasks WHERE refs->'decision_request'->>'status'='open' ORDER BY updated_at DESC,id DESC LIMIT $1`,
		`SELECT `+taskColumns+` FROM tasks WHERE `+reportJSONText("refs", "$.decision_request.status")+`='open' ORDER BY updated_at DESC,id DESC LIMIT ?`), limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []Task{}
	for rows.Next() {
		var x Task
		if err := scanTask(rows, &x); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// DecisionListPosition is the (updated_at,id) keyset a closed-request page
// resumes after. A task updated after a page was read moves ahead of it.
type DecisionListPosition struct {
	UpdatedAt time.Time
	ID        int64
}

// ListClosedDecisionRequests pages tasks whose current structured request is
// closed (answered, default_applied or withdrawn), newest task update first.
// before, when set, reads strictly after that position in that order; the
// MCP decisions_history tool is its reader.
func (s *Store) ListClosedDecisionRequests(ctx context.Context, before *DecisionListPosition, limit int) ([]Task, error) {
	if limit < 1 || limit > 1000 {
		limit = 1000
	}
	closed := []string{DecisionRequestAnswered, DecisionRequestDefaultApplied, DecisionRequestWithdrawn}
	var rs rows
	var err error
	if s.dialect == mysqlDialect {
		query := `SELECT ` + taskColumns + ` FROM tasks WHERE ` + reportJSONText("refs", "$.decision_request.status") + ` IN (?,?,?)`
		args := []any{closed[0], closed[1], closed[2]}
		if before != nil {
			query += ` AND (updated_at,id) < (?,?)`
			args = append(args, before.UpdatedAt.UTC(), before.ID)
		}
		rs, err = s.db().Query(ctx, query+` ORDER BY updated_at DESC,id DESC LIMIT ?`, append(args, limit)...)
	} else if before == nil {
		rs, err = s.db().Query(ctx, `SELECT `+taskColumns+` FROM tasks WHERE refs->'decision_request'->>'status' = ANY($1) ORDER BY updated_at DESC,id DESC LIMIT $2`, closed, limit)
	} else {
		rs, err = s.db().Query(ctx, `SELECT `+taskColumns+` FROM tasks WHERE refs->'decision_request'->>'status' = ANY($1) AND (updated_at,id) < ($2,$3) ORDER BY updated_at DESC,id DESC LIMIT $4`, closed, before.UpdatedAt.UTC(), before.ID, limit)
	}
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	out := []Task{}
	for rs.Next() {
		var x Task
		if err := scanTask(rs, &x); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rs.Err()
}

// DecisionRequestCounts splits open requests the way every console surface
// shows them: pending (task not terminal) and uncleaned (task merged or
// dropped). It is the count the queue, the drawer and Decisions agree on.
func DecisionRequestCounts(tasks []Task) (pending, uncleaned int) {
	for _, task := range tasks {
		if task.Refs.DecisionRequest == nil || task.Refs.DecisionRequest.Status != DecisionRequestOpen {
			continue
		}
		if isTerminalTaskState(task.State) {
			uncleaned++
		} else {
			pending++
		}
	}
	return pending, uncleaned
}
