package mcp

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"strings"
	"time"

	"github.com/mgh3326/handoffkeep/internal/store"
	gmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

// The MCP write contract for dots (hk 3465). Every write records an audit row
// with the actor, the channel and the author label. Access writes use the
// service label as author. A
// keyed write replays its first result when the same key comes back.

const (
	toolTaskUpdate     = "task_update"
	toolDecisionAsk    = "decision_ask"
	toolDecisionAnswer = "decision_answer"
	toolDecisionRecord = "decision_record"
	toolTaskComment    = "task_comment"
	toolTaskIntake     = "task_intake"
)

// writeAuthor records the service label when present and the actor otherwise.
// The audit row also records the actor.
func writeAuthor(p principal) string {
	if p.Service != "" {
		return p.Service
	}
	return p.Actor
}

// clientSourceText marks the client label as what it is: the request's own
// User-Agent, not an authenticated identity. Nothing branches on the label.
const clientSourceText = "self-reported user-agent, not authenticated"

// write names one write of this principal for the audit row. key may be empty
// for a write that takes no idempotency key. A key the audit row cannot hold is
// refused here, before the tool writes anything.
func (o operatorTools) write(tool, key string) (store.MCPWrite, error) {
	if err := store.CheckIdempotencyKey(key); err != nil {
		return store.MCPWrite{}, err
	}
	return store.MCPWrite{
		Tool: tool, Actor: o.principal.Actor, Channel: o.principal.Channel,
		Author: writeAuthor(o.principal), Service: o.principal.Service,
		Key: key, Client: o.principal.Client,
	}, nil
}

// intakeSourceRef keys an intake by the caller's idempotency key. It is scoped
// to the actor so one caller's key cannot return another caller's task.
func intakeSourceRef(actor, key string) string {
	sum := sha256.Sum256([]byte(actor + "\x00" + key))
	return "chatgpt-key-" + hex.EncodeToString(sum[:])
}

type taskUpdateInput struct {
	ID                int64  `json:"id,omitempty" jsonschema:"Optional; one of id or task_id is required. hk task id to change; when both id and task_id are given they must be equal. Example: 9406."`
	TaskID            int64  `json:"task_id,omitempty" jsonschema:"Optional alias for id; one of id or task_id is required. Same hk task id; both given must be equal or the call is refused with id and task_id differ."`
	ExpectedUpdatedAt string `json:"expected_updated_at" jsonschema:"Required. RFC3339 timestamp with a timezone offset copied from updated_at read by task_show or task_get; a task changed since answers revision_conflict. Example: 2026-12-20T09:30:00Z."`
	IdempotencyKey    string `json:"idempotency_key" jsonschema:"Required. Client-chosen idempotency key of at most 128 bytes with no NUL byte; the same key returns the first call result. Example: update-1."`
	State             string `json:"state,omitempty" jsonschema:"Optional; at least one of state, lane, priority or close_rule is required. New task state; allowed values: triage, backlog, unstarted, researching, developing, reviewing, merged, deployed, completed, dropped, duplicate, icebox. Example: developing."`
	Lane              string `json:"lane,omitempty" jsonschema:"Optional; at least one of state, lane, priority or close_rule is required. New lane name. Example: handoffkeep-design."`
	Priority          *int   `json:"priority,omitempty" jsonschema:"Optional; at least one of state, lane, priority or close_rule is required. New priority integer from 0 to 2147483647. Example: 2."`
	CloseRule         string `json:"close_rule,omitempty" jsonschema:"Optional; at least one of state, lane, priority or close_rule is required. How the task closes; allowed values: auto or explicit. Example: auto."`
	Note              string `json:"note,omitempty" jsonschema:"Optional. Note recorded on each state, lane, priority or close_rule event; secret-like text is refused."`
}

// taskUpdate changes a task's state, lane, priority or close rule. expected_updated_at is
// the updated_at the caller last read (task_show or task_get); a task that
// moved since answers revision_conflict and nothing is written. The same
// idempotency key returns the first call's result.
func (o operatorTools) taskUpdate(ctx context.Context, _ *gmcp.CallToolRequest, in taskUpdateInput) (*gmcp.CallToolResult, any, error) {
	taskID, err := taskIDArg(in.ID, in.TaskID)
	if err != nil {
		return nil, nil, err
	}
	if taskID < 1 {
		return nil, nil, errors.New("id must be positive")
	}
	expected, err := parseRFC3339("expected_updated_at", strings.TrimSpace(in.ExpectedUpdatedAt))
	if err != nil {
		return nil, nil, err
	}
	key := strings.TrimSpace(in.IdempotencyKey)
	if key == "" {
		return nil, nil, errors.New("idempotency_key is required")
	}
	write, err := o.write(toolTaskUpdate, key)
	if err != nil {
		return nil, nil, err
	}
	result, err := o.service.Store.UpdateTask(ctx, taskID, store.TaskUpdateInput{
		ExpectedUpdatedAt: expected, State: strings.TrimSpace(in.State), Lane: strings.TrimSpace(in.Lane),
		Priority:  in.Priority,
		CloseRule: strings.TrimSpace(in.CloseRule),
		Note:      in.Note,
	}, write)
	if err != nil {
		return nil, nil, err
	}
	mirrors, err := o.service.Store.ListYouTrackMirrors(ctx, []int64{taskID})
	if err != nil {
		return nil, nil, err
	}
	mirror, mirrored := mirrors[taskID]
	carried, err := o.service.Store.YTTaskFieldsCarried(ctx, taskID)
	if err != nil {
		return nil, nil, err
	}
	out := map[string]any{
		"task":          taskSummaryOf(result.Task, mirror, mirrored),
		"changed":       result.Changed,
		"revision":      result.Revision,
		"replayed":      result.Replayed,
		"console_url":   taskURL(taskID),
		"actor":         o.principal.Actor,
		"channel":       o.principal.Channel,
		"author":        writeAuthor(o.principal),
		"client":        o.principal.Client,
		"client_source": clientSourceText,
		// The hk write is committed. sync_pending means the YouTrack copy is
		// queued, not confirmed.
		"youtrack_sync": youTrackSyncStatus(carried, len(result.Changed)),
	}
	return jsonResult(out)
}

// youTrackSyncStatus names the YouTrack state of a write: applied when there is
// nothing to push, sync_pending when a change is queued for YouTrack. carried
// says the change reaches YouTrack in this server: the task-fields mode is on
// and the task is bound to its issue (store.YTTaskFieldsCarried). sync_failed
// is not reported here yet: this path does not read the outbox's per-task
// outcome.
func youTrackSyncStatus(carried bool, changed int) string {
	if !carried || changed == 0 {
		return "applied"
	}
	return "sync_pending"
}

type decisionAskInput struct {
	ID             int64               `json:"id,omitempty" jsonschema:"Optional alias for task_id; one of id or task_id is required unless new_task is true. hk task id to record the request on; when both id and task_id are given they must be equal."`
	TaskID         int64               `json:"task_id,omitempty" jsonschema:"Optional; one of id or task_id is required unless new_task is true. hk task id to record the request on; both given must be equal or the call is refused with id and task_id differ. Example: 9406."`
	IdempotencyKey string              `json:"idempotency_key" jsonschema:"Required. Client-chosen idempotency key of at most 128 bytes with no NUL byte; the same key returns the first result. Example: ask-1."`
	Question       string              `json:"question" jsonschema:"Required. Decision question shown to the operator; nonblank valid text of at most 65536 bytes."`
	Options        []decisionOptionArg `json:"options" jsonschema:"Required. One to six answer options the operator chooses among; keys are single letters A through F."`
	NoFreeAnswer   bool                `json:"no_free_answer,omitempty" jsonschema:"Optional. When true only declared option keys are accepted (allow_free false); defaults to false, which also accepts free text."`
	Reason         string              `json:"reason,omitempty" jsonschema:"Optional. One-line reason or recommendation rationale shown with the question; at most 500 bytes."`
	DefaultAction  string              `json:"default_action" jsonschema:"Required. One line of at most 300 bytes naming what happens if the operator does not answer; write 자동 적용 없음 when nothing is applied on silence. Example: hold."`
	DefaultOption  string              `json:"default_option,omitempty" jsonschema:"Optional. Option key used by the default action; must name a supplied option. Example: A."`
	DefaultTrigger string              `json:"default_trigger,omitempty" jsonschema:"Optional. One line of at most 300 bytes naming when the default action triggers."`
	DueAt          string              `json:"due_at,omitempty" jsonschema:"Optional. RFC3339 timestamp with a timezone offset when the decision is due. Example: 2026-12-21T09:30:00Z."`
	Doc            string              `json:"doc,omitempty" jsonschema:"Optional. Document key or key#section attached to the request as its evidence. Example: design/2026-11-07/youtrack-first-operator-ui."`
	Refs           []string            `json:"refs,omitempty" jsonschema:"Optional. At most 10 supporting reference lines of at most 300 bytes each. Example: hk:doc reports/hk9406-mcp-tool-surface/report."`
	Grounds        []string            `json:"grounds,omitempty" jsonschema:"Optional. One-line facts the recommendation rests on; each at most 300 bytes."`
	Lane           string              `json:"lane,omitempty" jsonschema:"Optional. Asking lane name; the answer notice goes there when it differs from the task lane. Example: handoffkeep-design."`
	// NewTask files a kind=decide task in Project on Lane and records the
	// request on it; TaskID is then not used.
	NewTask      bool   `json:"new_task,omitempty" jsonschema:"Optional. When true files a new kind=decide task in project on lane, titled with the question, and records the request on it; id and task_id are not used."`
	Project      string `json:"project,omitempty" jsonschema:"Optional. Existing project name for the new task when new_task is true. Example: handoffkeep."`
	Supersedes   string `json:"supersedes,omitempty" jsonschema:"Optional. Earlier decision request id this request supersedes, in the form dr-<task>-<revision>. Example: dr-9406-1."`
	Block        bool   `json:"block,omitempty" jsonschema:"Optional. When true the decision blocks its task."`
	HumanOnly    bool   `json:"human_only,omitempty" jsonschema:"Optional. When true only the operator_direct answer policy is allowed; requires answer_policy operator_direct or empty."`
	AnswerPolicy string `json:"answer_policy,omitempty" jsonschema:"Optional. Who may answer; allowed values: operator_direct, operator_relay_allowed; empty means operator_relay_allowed. Example: operator_relay_allowed."`
}

// decisionOptionArg is the input shape of one decision option, mirroring
// store.DecisionOption so its properties carry schema descriptions.
type decisionOptionArg struct {
	Key         string                        `json:"key" jsonschema:"Required. Option key, a single letter A through F; unique among the options. Example: A."`
	Label       string                        `json:"label" jsonschema:"Required. One trimmed line of at most 300 bytes without | or ;; the label shown for this option. Example: First option."`
	Recommended bool                          `json:"recommended,omitempty" jsonschema:"Optional. When true marks this option as recommended; at most one option is recommended. Example: false."`
	Attachments []decisionOptionAttachmentArg `json:"attachments,omitempty" jsonschema:"Optional. At most eight pictures or videos that show this option."`
}

type decisionOptionAttachmentArg struct {
	SHA256  string `json:"sha256" jsonschema:"Required. Lowercase hex SHA-256 of an attachment hk already holds, 64 characters. Example: e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855."`
	Caption string `json:"caption,omitempty" jsonschema:"Optional. One-line caption shown under the attachment."`
}

func decisionOptionArgsToStore(in []decisionOptionArg) []store.DecisionOption {
	out := make([]store.DecisionOption, 0, len(in))
	for _, option := range in {
		converted := store.DecisionOption{Key: option.Key, Label: option.Label, Recommended: option.Recommended}
		for _, attachment := range option.Attachments {
			converted.Attachments = append(converted.Attachments, store.DecisionOptionAttachment{SHA256: attachment.SHA256, Caption: attachment.Caption})
		}
		out = append(out, converted)
	}
	return out
}

type decisionRecordInput struct {
	Key       string    `json:"key" jsonschema:"Required. Stable decision key, at most 128 bytes with no NUL byte; reusing it with the same values replays, changed values are refused. Example: session-2026-12-20-hk9406."`
	Lane      string    `json:"lane" jsonschema:"Required. Lane name that settled the decision. Example: handoffkeep-design."`
	Reading   string    `json:"reading" jsonschema:"Required. Summary of the decision reading; nonblank, at most 2000 bytes. Example: Keep the current tool surface."`
	Quote     string    `json:"quote" jsonschema:"Required. The operator's exact quote; nonblank, at most the server decision text limit. Example: Keep the current tool surface."`
	DecidedAt time.Time `json:"decided_at" jsonschema:"Required. RFC3339 timestamp with a timezone offset when the decision was made. Example: 2026-12-20T09:30:00Z."`
	Grounds   []string  `json:"grounds" jsonschema:"Required. One to 10 ground links or one-line facts, each nonblank, at most 512 bytes, with no control characters. Example: hk:doc reports/hk9406-mcp-tool-surface/report."`
}

func (o operatorTools) decisionRecord(ctx context.Context, _ *gmcp.CallToolRequest, in decisionRecordInput) (*gmcp.CallToolResult, any, error) {
	if !o.principal.Access {
		return nil, nil, errors.New("operator_required")
	}
	write, err := o.write(toolDecisionRecord, in.Key)
	if err != nil {
		return nil, nil, err
	}
	result, err := o.service.Store.RecordSessionDecision(ctx, store.SessionDecisionInput{
		Key: in.Key, Lane: in.Lane, By: o.principal.Actor, Reading: in.Reading,
		Quote: in.Quote, DecidedAt: in.DecidedAt, Grounds: in.Grounds,
	}, time.Now().UTC(), &write)
	if err != nil {
		return nil, nil, err
	}
	return jsonResult(result)
}

// decisionAsk records a structured decision request on a task, through the same
// store path as `tasks decision-request`. Korean display comes from the decision
// templates when the request is read, so nothing is translated here. A request
// id is the store's own (dr-<task>-<revision>). A repeat of the same idempotency
// key returns the first call's request with replayed set; the request and its
// audit row commit together.
func (o operatorTools) decisionAsk(ctx context.Context, _ *gmcp.CallToolRequest, in decisionAskInput) (*gmcp.CallToolResult, any, error) {
	taskID, err := taskIDArg(in.ID, in.TaskID)
	if err != nil {
		return nil, nil, err
	}
	if !in.NewTask && taskID < 1 {
		return nil, nil, errors.New("task_id must be positive")
	}
	key := strings.TrimSpace(in.IdempotencyKey)
	if key == "" {
		return nil, nil, errors.New("idempotency_key is required")
	}
	write, err := o.write(toolDecisionAsk, key)
	if err != nil {
		return nil, nil, err
	}
	input := store.DecisionRequestInput{
		Question: strings.TrimSpace(in.Question), Reason: strings.TrimSpace(in.Reason),
		DefaultAction: strings.TrimSpace(in.DefaultAction), DefaultOption: strings.TrimSpace(in.DefaultOption),
		DefaultTrigger: strings.TrimSpace(in.DefaultTrigger), Doc: strings.TrimSpace(in.Doc),
		Refs: in.Refs, Grounds: in.Grounds, RequestLane: strings.TrimSpace(in.Lane), Supersedes: strings.TrimSpace(in.Supersedes), Block: in.Block,
		HumanOnly: in.HumanOnly, AnswerPolicy: strings.TrimSpace(in.AnswerPolicy),
		Options: store.DecisionOptions{Options: decisionOptionArgsToStore(in.Options), AllowFree: !in.NoFreeAnswer},
	}
	if strings.TrimSpace(in.DueAt) != "" {
		at, err := time.Parse(time.RFC3339, strings.TrimSpace(in.DueAt))
		if err != nil {
			return nil, nil, errors.New("due_at must be RFC3339 with a timezone offset")
		}
		input.DueAt = &at
	}
	var recorded store.DecisionRequestResult
	var replayed bool
	if in.NewTask {
		// A new task has no id yet to key the audit row on, so this path is not
		// replayed: a retry is refused as a similar open task (see the store).
		recorded, err = o.service.Store.RecordDecisionRequestNewTask(ctx, write.Author, store.NewTaskDecisionInput{
			Project: strings.TrimSpace(in.Project), Lane: strings.TrimSpace(in.Lane), Request: input,
		})
	} else {
		recorded, replayed, err = o.service.Store.RecordMCPDecisionRequest(ctx, taskID, input, write)
	}
	if err != nil {
		return nil, nil, err
	}
	return jsonResult(map[string]any{
		"request_id":    recorded.Request.ID,
		"request":       recorded.Request,
		"duplicate":     recorded.Duplicate,
		"replayed":      replayed,
		"task":          map[string]any{"id": recorded.Task.ID, "state": recorded.Task.State, "console_url": taskURL(recorded.Task.ID)},
		"console_url":   taskURL(recorded.Task.ID),
		"actor":         o.principal.Actor,
		"channel":       o.principal.Channel,
		"author":        write.Author,
		"client":        o.principal.Client,
		"client_source": clientSourceText,
	})
}
