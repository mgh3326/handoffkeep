package mcp

import (
	"context"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/mgh3326/handoffkeep/internal/api"
	"github.com/mgh3326/handoffkeep/internal/store"
)

func TestTaskIDArg(t *testing.T) {
	for _, tc := range []struct {
		name   string
		id     int64
		taskID int64
		want   int64
		err    string
	}{
		{name: "id only", id: 7, want: 7},
		{name: "task_id only", taskID: 7, want: 7},
		{name: "both equal", id: 9, taskID: 9, want: 9},
		{name: "both different", id: 7, taskID: 8, err: "id and task_id differ"},
		{name: "neither", want: 0},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, err := taskIDArg(tc.id, tc.taskID)
			if tc.err != "" {
				if err == nil || err.Error() != tc.err {
					t.Fatalf("taskIDArg(%d, %d) err=%v, want %q", tc.id, tc.taskID, err, tc.err)
				}
				return
			}
			if err != nil || got != tc.want {
				t.Fatalf("taskIDArg(%d, %d) = %d, %v; want %d", tc.id, tc.taskID, got, err, tc.want)
			}
		})
	}
}

// TestTaskIDAliasMissingID checks that a task tool given neither id nor
// task_id still answers with its existing missing-id error.
func TestTaskIDAliasMissingID(t *testing.T) {
	t.Setenv("HANDOFFKEEP_DOTS_REPLY_WRITES", "on")
	ctx := context.Background()
	o := operatorTools{
		service:   api.Service{Store: &store.Store{}},
		principal: principal{Actor: "operator:test@example.com", Channel: "chatgpt"},
	}
	oOperator := operatorTools{
		service:   api.Service{Store: &store.Store{}},
		principal: principal{Actor: "operator"},
	}
	for _, tc := range []struct {
		name string
		want string
		run  func() error
	}{
		{name: "task_show", want: "id must be positive", run: func() error {
			_, _, err := o.taskShow(ctx, nil, taskShowInput{})
			return err
		}},
		{name: "task_get", want: "id must be positive", run: func() error {
			_, _, err := o.taskGet(ctx, nil, taskGetInput{})
			return err
		}},
		{name: "task_comments", want: "id must be positive", run: func() error {
			_, _, err := o.taskComments(ctx, nil, taskCommentsInput{})
			return err
		}},
		{name: "task_events", want: "id must be positive", run: func() error {
			_, _, err := o.taskEvents(ctx, nil, taskEventsInput{})
			return err
		}},
		{name: "task_comment", want: "id must be positive", run: func() error {
			_, _, err := o.taskComment(ctx, nil, taskCommentInput{Body: "body"})
			return err
		}},
		{name: "task_update", want: "id must be positive", run: func() error {
			_, _, err := o.taskUpdate(ctx, nil, taskUpdateInput{})
			return err
		}},
		{name: "task_context", want: "id must be positive", run: func() error {
			_, _, err := o.taskContext(ctx, nil, taskContextInput{})
			return err
		}},
		{name: "task_wait", want: "id must be positive", run: func() error {
			_, _, err := o.taskWait(ctx, nil, taskWaitInput{OnKind: store.WaitOnOperator, Reason: "waiting"})
			return err
		}},
		{name: "task_unwait", want: "id and wait_id must be positive", run: func() error {
			_, _, err := o.taskUnwait(ctx, nil, taskUnwaitInput{WaitID: 1})
			return err
		}},
		{name: "decision_ask", want: "task_id must be positive", run: func() error {
			_, _, err := o.decisionAsk(ctx, nil, decisionAskInput{IdempotencyKey: "key"})
			return err
		}},
		{name: "task_order", want: "order_invalid", run: func() error {
			_, _, err := oOperator.taskOrder(ctx, nil, taskOrderInput{Words: "go", IdempotencyKey: "key"})
			return err
		}},
		{name: "dots_reply", want: "invalid dots reply", run: func() error {
			_, _, err := o.dotsReply(ctx, nil, dotsReplyInput{Kind: "START", Body: "Starting", IdempotencyKey: "start"})
			return err
		}},
		{name: "agent_reply", want: "invalid dots reply", run: func() error {
			_, _, err := o.dotsReply(ctx, nil, dotsReplyInput{Kind: "START", Body: "Starting", IdempotencyKey: "start"})
			return err
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			err := tc.run()
			if err == nil || !strings.Contains(err.Error(), tc.want) {
				t.Fatalf("err=%v, want %q", err, tc.want)
			}
		})
	}
}

// TestTaskIDAliasEveryTask exercises every MCP tool whose input names one task
// over the four cases: id only, task_id only, both equal, both different. The
// same handler backs both agent_reply and dots_reply, and both names are
// checked.
func TestTaskIDAliasEveryTask(t *testing.T) {
	t.Setenv("HANDOFFKEEP_DOTS_REPLY_WRITES", "on")
	st := newOperatorStore(t)
	ctx := context.Background()
	access := newAccessFixture(t)
	srv := httptest.NewServer(HTTPHandler(api.Service{Store: st}, nil, access.verifier, access.services))
	t.Cleanup(srv.Close)
	session := connectMCP(t, srv.URL, map[string]string{
		"Cf-Access-Jwt-Assertion": access.token(t, jwt.MapClaims{"email": access.email}),
	})

	sequence := 0
	nextKey := func(tool string) string {
		sequence++
		return fmt.Sprintf("alias-%s-%d", tool, sequence)
	}
	baseFor := func(t *testing.T, tool string, st *store.Store, key string) (int64, map[string]any) {
		t.Helper()
		title := fmt.Sprintf("%s %s", tool, key)
		switch tool {
		case "task_show", "task_get", "task_comments", "task_events", "task_context":
			task := newOperatorTask(t, st, title)
			return task.ID, map[string]any{}
		case "task_update":
			task := newOperatorTask(t, st, title)
			return task.ID, map[string]any{
				"expected_updated_at": task.UpdatedAt.UTC().Format(time.RFC3339Nano),
				"idempotency_key":     key,
				"priority":            2,
			}
		case "task_comment":
			task := newOperatorTask(t, st, title)
			return task.ID, map[string]any{"body": "alias comment", "idempotency_key": key}
		case "decision_ask":
			task := newOperatorTask(t, st, title)
			return task.ID, map[string]any{
				"idempotency_key": key,
				"question":        "Alias question?",
				"options":         []map[string]any{{"key": "A", "label": "First"}},
				"default_action":  "hold",
			}
		case "task_order":
			task := newOperatorTask(t, st, title)
			return task.ID, map[string]any{"words": "go", "idempotency_key": key}
		case "task_wait":
			task := newOperatorTask(t, st, title)
			return task.ID, map[string]any{"on_kind": store.WaitOnOperator, "reason": "alias wait"}
		case "task_unwait":
			task := newOperatorTask(t, st, title)
			wait, err := st.AddTaskWait(ctx, task.ID, store.TaskWaitInput{OnKind: store.WaitOnOperator, Reason: "alias wait"}, "tester")
			if err != nil {
				t.Fatal(err)
			}
			return task.ID, map[string]any{"wait_id": wait.ID}
		case "dots_reply", "agent_reply":
			request, err := st.CreateDotsRequest(ctx, "requester", store.DotsRequestInput{Title: title, Body: title})
			if err != nil {
				t.Fatal(err)
			}
			return request.ID, map[string]any{
				"kind":                "START",
				"body":                "Starting",
				"idempotency_key":     key,
				"expected_updated_at": request.UpdatedAt,
			}
		}
		t.Fatalf("no fixture for tool %s", tool)
		return 0, nil
	}

	toolNames := []string{
		"task_show", "task_get", "task_comments", "task_events", "task_update", "task_comment",
		"task_context", "task_wait", "task_unwait", "decision_ask", "task_order",
		"dots_reply", "agent_reply",
	}
	cases := []string{"id", "task_id", "both equal", "both different"}
	for _, tool := range toolNames {
		for _, aliasCase := range cases {
			t.Run(tool+"/"+aliasCase, func(t *testing.T) {
				key := nextKey(tool)
				id, args := baseFor(t, tool, st, key)
				switch aliasCase {
				case "id":
					args["id"] = id
				case "task_id":
					args["task_id"] = id
				case "both equal":
					args["id"] = id
					args["task_id"] = id
				case "both different":
					args["id"] = id
					args["task_id"] = id + 1
				}
				text, failed := toolText(t, session, tool, args)
				if aliasCase == "both different" {
					if !failed || !strings.Contains(text, "id and task_id differ") {
						t.Fatalf("%s with %s: failed=%v text=%q, want id and task_id differ", tool, aliasCase, failed, text)
					}
					return
				}
				if failed {
					t.Fatalf("%s with %s failed: %s", tool, aliasCase, text)
				}
			})
		}
	}
}
