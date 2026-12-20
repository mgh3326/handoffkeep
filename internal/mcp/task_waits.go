package mcp

import (
	"context"
	"errors"
	"strings"
	"time"

	"github.com/mgh3326/handoffkeep/internal/store"
	gmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

// registerTaskWaitTools adds the waits tools (hk 5128): task_wait and
// task_unwait record and end a session's hand wait, and waits_list reads the
// five sections and the backlog. A repeated task_wait for an open wait of the
// same kind and ref updates its reason, so the writes need no idempotency key.
func registerTaskWaitTools(s *gmcp.Server, o operatorTools) {
	gmcp.AddTool(s, &gmcp.Tool{
		Name:        "waits_list",
		Description: "Read what hk tasks wait on, in five sections: needs_operator (open decision requests and operator waits, with a recorded answer awaiting confirmation shown as answered), failed_start (a spawn that stopped, recorded as an external:spawn wait), waiting_on (another task, lane, PR, CI or external dependency), idle_started (researching or developing with no recent activity) and settled_task (hand waits on settled tasks, with next_action clear_wait). section filters to one section. Each row has the task, whom and what it waits on, since and age_seconds, next_action and grounds_link. The ordinary backlog is listed apart. Counts cover every section. Read-only.",
		Annotations: readOnlyAnnotations(),
	}, o.waitsList)
	gmcp.AddTool(s, &gmcp.Tool{
		Name:        "task_wait",
		Description: "Record that one hk task waits on something the store cannot derive: on_kind operator (an operator step, with an empty on_ref), lane, task (on_ref is another task id), pr, ci or external (on_ref names it; external with spawn records a failed start). reason says what is wanted, in one line. Repeating an open wait of the same kind and ref updates its reason. Returns the wait.",
		Annotations: writeAnnotations(),
	}, o.taskWait)
	gmcp.AddTool(s, &gmcp.Tool{
		Name:        "task_unwait",
		Description: "End one hand wait of an hk task by its wait id, with an optional note on how it ended. Ending a wait that already ended changes nothing. Returns changed and the wait.",
		Annotations: writeAnnotations(),
	}, o.taskUnwait)
}

type taskWaitInput struct {
	ID     int64  `json:"id,omitempty" jsonschema:"Optional; one of id or task_id is required. hk task that waits; when both id and task_id are given they must be equal. Example: 9406."`
	TaskID int64  `json:"task_id,omitempty" jsonschema:"Optional alias for id; one of id or task_id is required. Same hk task id; both given must be equal or the call is refused with id and task_id differ."`
	OnKind string `json:"on_kind" jsonschema:"Required. What the task waits on; allowed values: operator, lane, task, pr, ci, external. Example: external."`
	OnRef  string `json:"on_ref,omitempty" jsonschema:"Optional. Reference for the wait: empty for operator, a lane name for lane, another task id for task, a PR, CI check or external dependency name otherwise, and spawn for a failed start; required unless on_kind is operator. Example: spawn."`
	Reason string `json:"reason" jsonschema:"Required. One line saying what is wanted, at most 1000 bytes. Example: waiting for CI."`
}

type taskUnwaitInput struct {
	ID     int64  `json:"id,omitempty" jsonschema:"Optional; one of id or task_id is required. hk task whose wait to end; when both id and task_id are given they must be equal. Example: 9406."`
	TaskID int64  `json:"task_id,omitempty" jsonschema:"Optional alias for id; one of id or task_id is required. Same hk task id; both given must be equal or the call is refused with id and task_id differ."`
	WaitID int64  `json:"wait_id" jsonschema:"Required. Wait id to end, as task_wait or waits_list reports it. Example: 12."`
	Note   string `json:"note,omitempty" jsonschema:"Optional. Note on how the wait ended; at most 1000 bytes."`
}

type waitsListInput struct {
	Section string `json:"section,omitempty" jsonschema:"Optional. Section filter; allowed values: needs_operator, failed_start, waiting_on, idle_started, settled_task; empty returns all five sections and the backlog. Example: waiting_on."`
}

func (o operatorTools) taskWait(ctx context.Context, _ *gmcp.CallToolRequest, in taskWaitInput) (*gmcp.CallToolResult, any, error) {
	taskID, err := taskIDArg(in.ID, in.TaskID)
	if err != nil {
		return nil, nil, err
	}
	if taskID < 1 {
		return nil, nil, errors.New("id must be positive")
	}
	wait, err := o.service.AddTaskWait(ctx, taskID, store.TaskWaitInput{OnKind: strings.TrimSpace(in.OnKind), OnRef: strings.TrimSpace(in.OnRef), Reason: strings.TrimSpace(in.Reason)}, writeAuthor(o.principal))
	if err != nil {
		return nil, nil, err
	}
	return jsonResult(map[string]any{"wait": wait})
}

func (o operatorTools) taskUnwait(ctx context.Context, _ *gmcp.CallToolRequest, in taskUnwaitInput) (*gmcp.CallToolResult, any, error) {
	taskID, err := taskIDArg(in.ID, in.TaskID)
	if err != nil {
		return nil, nil, err
	}
	if taskID < 1 || in.WaitID < 1 {
		return nil, nil, errors.New("id and wait_id must be positive")
	}
	wait, changed, err := o.service.ClearTaskWait(ctx, taskID, in.WaitID, writeAuthor(o.principal), strings.TrimSpace(in.Note))
	if err != nil {
		return nil, nil, err
	}
	return jsonResult(map[string]any{"changed": changed, "wait": wait})
}

func (o operatorTools) waitsList(ctx context.Context, _ *gmcp.CallToolRequest, in waitsListInput) (*gmcp.CallToolResult, any, error) {
	view, err := o.service.ListWaits(ctx, time.Now().UTC(), strings.TrimSpace(in.Section))
	if err != nil {
		return nil, nil, err
	}
	return jsonResult(view)
}
