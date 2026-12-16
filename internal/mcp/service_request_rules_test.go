package mcp

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/mgh3326/handoffkeep/internal/api"
	"github.com/mgh3326/handoffkeep/internal/store"
	gmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestServiceRequestMCP(t *testing.T) {
	t.Setenv("HANDOFFKEEP_DOTS_REPLY_WRITES", "on")
	st, pool := newOperatorStoreWithPool(t)
	ctx := t.Context()
	duetTask, err := st.CreateDotsRequest(ctx, "requester", store.DotsRequestInput{
		Title: "Duet review", Body: "Review the work", TargetService: store.MCPServiceDuet,
	})
	if err != nil {
		t.Fatal(err)
	}
	openChoice := func() store.Task {
		t.Helper()
		task, err := st.CreateDotsRequest(ctx, "requester", store.DotsRequestInput{
			Title: "Dots review", Body: fmt.Sprintf("Choose an option for hk %d", duetTask.ID),
			Options: []store.DecisionOption{{Key: "A", Label: "First"}, {Key: "B", Label: "Second"}},
		})
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	dotsTask := openChoice()
	dotsAttachment(t, pool, 1, duetTask.ID, time.Now().UTC(), "other-service.png")

	access := newAccessFixtureForServices(t, "operator", map[string]string{testDuetAUD: store.MCPServiceDuet})
	service := api.Service{Store: st}
	tokens := api.Tokens{"operator": t.Name()}
	srv := httptest.NewServer(HTTPHandler(service, tokens, access.verifier, access.services))
	t.Cleanup(srv.Close)
	connect := func(aud string) *gmcp.ClientSession {
		return connectMCP(t, srv.URL, map[string]string{
			"Cf-Access-Jwt-Assertion": access.token(t, jwt.MapClaims{"email": access.email, "aud": aud}),
		})
	}
	dots, duet := connect(testAccessAUD), connect(testDuetAUD)
	bearer := connectMCP(t, srv.URL, map[string]string{"Authorization": "Bearer " + t.Name()})
	refuse := func(session *gmcp.ClientSession, tool string, args map[string]any, code string) {
		t.Helper()
		text, failed := toolText(t, session, tool, args)
		if !failed || !strings.Contains(text, code) {
			t.Fatalf("%s failed=%v text=%q, want %q", tool, failed, text, code)
		}
	}
	refuse(bearer, "dots_inbox", map[string]any{}, "service_required")
	for session, id := range map[*gmcp.ClientSession]int64{dots: dotsTask.ID, duet: duetTask.ID} {
		inbox := callTool[dotsInboxOut](t, session, "dots_inbox", map[string]any{})
		if len(inbox.Requests) != 1 || inbox.Requests[0].Task.ID != id || len(inbox.Requests[0].ReferencedAttachments) != 0 {
			t.Fatalf("inbox for task %d = %+v", id, inbox)
		}
	}

	startArgs := func(task store.Task) map[string]any {
		return map[string]any{"task_id": task.ID, "kind": "START", "body": "Starting", "idempotency_key": "start", "expected_updated_at": task.UpdatedAt}
	}
	start := startArgs(dotsTask)
	refuse(duet, "dots_reply", start, "invalid dots request task")
	run := callTool[store.DotsReplyResult](t, dots, "dots_reply", start)
	refuse(duet, "dots_reply", start, "invalid dots request task")
	current, found, err := st.GetTask(ctx, dotsTask.ID)
	if err != nil || !found {
		t.Fatalf("task found=%v err=%v", found, err)
	}
	takeover := startArgs(current)
	takeover["takeover"], takeover["idempotency_key"] = true, "takeover"
	refuse(duet, "dots_reply", takeover, "invalid dots request task")
	for _, kind := range []string{"QUESTION", "RESULT"} {
		refuse(duet, "dots_reply", map[string]any{
			"task_id": dotsTask.ID, "kind": kind, "body": "Reply", "idempotency_key": kind, "run_token": run.RunToken,
		}, "invalid dots request task")
	}
	complete := func(task store.Task, token string) string {
		t.Helper()
		callTool[store.DotsReplyResult](t, dots, "dots_reply", map[string]any{
			"task_id": task.ID, "kind": "RESULT", "body": "Finished", "idempotency_key": "result", "run_token": token, "recommended": "A",
		})
		current, found, err := st.GetTask(ctx, task.ID)
		if err != nil || !found || current.Refs.DecisionRequest == nil {
			t.Fatalf("decision task=%+v found=%v err=%v", current, found, err)
		}
		return current.Refs.DecisionRequest.ID
	}
	request := complete(dotsTask, run.RunToken)
	answer := map[string]any{"request_id": request, "option": "A", "idempotency_key": "answer"}
	refuse(duet, "decision_answer", answer, "service_required")
	refuse(bearer, "decision_answer", answer, "service_required")
	if out := callTool[answerOut](t, dots, "decision_answer", answer); out.Result != store.DecisionResultAnswered {
		t.Fatalf("decision answer: %+v", out)
	}
	// Same Access email, channel, request, key and payload as the recorded answer.
	refuse(duet, "decision_answer", answer, "service_required")
	if out := callTool[answerOut](t, dots, "decision_answer", answer); out.Result != store.DecisionResultAnswered {
		t.Fatalf("decision replay: %+v", out)
	}
	attempts, err := st.ListDecisionAttempts(ctx, dotsTask.ID, 10)
	if err != nil || len(attempts) != 1 {
		t.Fatalf("decision attempts=%+v err=%v", attempts, err)
	}

	t.Run("ordinary decisions citing a relaned legacy result", func(t *testing.T) {
		for _, session := range []*gmcp.ClientSession{bearer, duet} {
			task := openChoice()
			run := callTool[store.DotsReplyResult](t, dots, "dots_reply", startArgs(task))
			request := complete(task, run.RunToken)
			callTool[answerOut](t, dots, "decision_answer", map[string]any{"request_id": request, "option": "A"})
			completed, found, err := st.GetTask(ctx, task.ID)
			if err != nil || !found || completed.Refs.DecisionRequest == nil || completed.Refs.DecisionRequest.Doc == "" {
				t.Fatalf("result decision missing: task=%+v found=%v err=%v", completed, found, err)
			}
			if _, err := st.ReopenTask(ctx, task.ID, "operator", "new work"); err != nil {
				t.Fatal(err)
			}
			if _, changed, err := st.RelaneTask(ctx, task.ID, "other", "operator", "move", true); err != nil || !changed {
				t.Fatalf("relane changed=%v err=%v", changed, err)
			}
			next, err := st.RecordDecisionRequest(ctx, task.ID, "operator", store.DecisionRequestInput{
				Question: "Continue?", DefaultAction: "hold", Doc: completed.Refs.DecisionRequest.Doc,
				Options: store.DecisionOptions{Options: []store.DecisionOption{{Key: "A", Label: "Continue"}}},
			})
			if err != nil {
				t.Fatal(err)
			}
			out := callTool[answerOut](t, session, "decision_answer", map[string]any{"request_id": next.Request.ID, "option": "A"})
			if out.Result != store.DecisionResultAnswered {
				t.Fatalf("ordinary decision answer=%+v", out)
			}
		}
	})

	operatorTask := openChoice()
	operatorRun := callTool[store.DotsReplyResult](t, dots, "dots_reply", startArgs(operatorTask))
	request = complete(operatorTask, operatorRun.RunToken)
	resolve := httptest.NewRequest(http.MethodPost, fmt.Sprintf("/v1/tasks/%d/decision-request/resolve", operatorTask.ID),
		strings.NewReader(fmt.Sprintf(`{"request_id":%q,"kind":"answered","option":"A"}`, request)))
	resolve.Header.Set("Authorization", "Bearer "+t.Name())
	response := httptest.NewRecorder()
	(api.Server{Service: service, Tokens: tokens}).Handler().ServeHTTP(response, resolve)
	if response.Code != http.StatusOK {
		t.Fatalf("operator resolve status=%d body=%s", response.Code, response.Body)
	}
}

// A bearer can discover the tool, but the refusal needs no inbox store.
func TestServiceRequiredForBearerMCPInbox(t *testing.T) {
	srv := httptest.NewServer(HTTPHandler(api.Service{}, api.Tokens{"operator": t.Name()}, nil, nil))
	t.Cleanup(srv.Close)
	session := connectMCP(t, srv.URL, map[string]string{"Authorization": "Bearer " + t.Name()})
	text, failed := toolText(t, session, "dots_inbox", map[string]any{})
	if !failed || !strings.Contains(text, "service_required") {
		t.Fatalf("dots_inbox failed=%v text=%q", failed, text)
	}
}
