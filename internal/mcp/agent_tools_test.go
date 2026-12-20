package mcp

import (
	"context"
	"encoding/json"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/golang-jwt/jwt/v5"
	"github.com/mgh3326/handoffkeep/internal/api"
	"github.com/mgh3326/handoffkeep/internal/store"
	gmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

func TestAgentInboxMatchesDotsInbox(t *testing.T) {
	st := newOperatorStore(t)
	ctx := context.Background()
	dotsTask, err := st.CreateDotsRequest(ctx, "requester", store.DotsRequestInput{Title: "Dots service request", Body: "For dots."})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.CreateDotsRequest(ctx, "requester", store.DotsRequestInput{
		Title: "Duet service request", Body: "For duet.", TargetService: store.MCPServiceDuet,
	}); err != nil {
		t.Fatal(err)
	}
	access := newAccessFixture(t)
	srv := httptest.NewServer(HTTPHandler(api.Service{Store: st}, nil, access.verifier, access.services))
	t.Cleanup(srv.Close)
	session := connectMCP(t, srv.URL, map[string]string{
		"Cf-Access-Jwt-Assertion": access.token(t, jwt.MapClaims{"email": access.email}),
	})

	listed, err := session.ListTools(context.Background(), nil)
	if err != nil {
		t.Fatal(err)
	}
	byName := map[string]*gmcp.Tool{}
	for _, tool := range listed.Tools {
		byName[tool.Name] = tool
	}
	for _, name := range []string{"dots_inbox", "dots_reply", "agent_inbox", "agent_reply"} {
		if byName[name] == nil {
			t.Fatalf("tools/list lacks %s", name)
		}
	}
	if !strings.Contains(byName["dots_inbox"].Description, "agent_inbox is the service-neutral name") {
		t.Fatalf("dots_inbox description does not name agent_inbox: %s", byName["dots_inbox"].Description)
	}
	if !strings.Contains(byName["dots_reply"].Description, "agent_reply is the service-neutral name") {
		t.Fatalf("dots_reply description does not name agent_reply: %s", byName["dots_reply"].Description)
	}
	for _, name := range []string{"agent_inbox", "agent_reply"} {
		description := byName[name].Description
		for _, want := range []string{
			"calling verified service",
			"dots, duet, muse, pickle, gemini",
			"same tool kept for existing clients",
		} {
			if !strings.Contains(description, want) {
				t.Fatalf("%s description omits %q: %s", name, want, description)
			}
		}
	}

	agentText, failed := toolText(t, session, "agent_inbox", map[string]any{})
	if failed {
		t.Fatalf("agent_inbox failed: %s", agentText)
	}
	dotsText, failed := toolText(t, session, "dots_inbox", map[string]any{})
	if failed {
		t.Fatalf("dots_inbox failed: %s", dotsText)
	}
	if agentText != dotsText {
		t.Fatalf("agent_inbox and dots_inbox differ for the same service:\nagent: %s\ndots:  %s", agentText, dotsText)
	}
	out := decodeDotsInbox(t, agentText)
	if len(out.Requests) != 1 || out.Requests[0].Task.ID != dotsTask.ID {
		t.Fatalf("requests = %+v, want only dots request %d", out.Requests, dotsTask.ID)
	}
}

func TestAgentReplyMatchesDotsReply(t *testing.T) {
	t.Setenv("HANDOFFKEEP_DOTS_REPLY_WRITES", "on")
	st := newOperatorStore(t)
	ctx := context.Background()
	task, err := st.CreateDotsRequest(ctx, "requester", store.DotsRequestInput{Title: "Agent reply", Body: "Agent reply body."})
	if err != nil {
		t.Fatal(err)
	}
	access := newAccessFixture(t)
	srv := httptest.NewServer(HTTPHandler(api.Service{Store: st}, nil, access.verifier, access.services))
	t.Cleanup(srv.Close)
	session := connectMCP(t, srv.URL, map[string]string{
		"Cf-Access-Jwt-Assertion": access.token(t, jwt.MapClaims{"email": access.email}),
	})

	invalid := map[string]any{
		"task_id": task.ID, "kind": "START", "body": "Starting", "idempotency_key": "missing-expected",
	}
	agentRefusal, failedAgent := toolText(t, session, "agent_reply", invalid)
	dotsRefusal, failedDots := toolText(t, session, "dots_reply", invalid)
	if !failedAgent || !failedDots || !strings.Contains(agentRefusal, "START requires expected_updated_at") {
		t.Fatalf("refusal agent failed=%v text=%q; dots failed=%v text=%q", failedAgent, agentRefusal, failedDots, dotsRefusal)
	}
	if agentRefusal != dotsRefusal {
		t.Fatalf("refusal text differs: agent=%q dots=%q", agentRefusal, dotsRefusal)
	}

	start := map[string]any{
		"task_id": task.ID, "kind": "START", "body": "Starting", "idempotency_key": "agent-start",
		"expected_updated_at": task.UpdatedAt,
	}
	agentText, failed := toolText(t, session, "agent_reply", start)
	if failed {
		t.Fatalf("agent_reply START failed: %s", agentText)
	}
	var agentResult store.DotsReplyResult
	if err := json.Unmarshal([]byte(agentText), &agentResult); err != nil {
		t.Fatalf("agent_reply result is not JSON: %v: %s", err, agentText)
	}
	if agentResult.TaskID != task.ID || agentResult.Duplicate || agentResult.RunToken == "" {
		t.Fatalf("agent_reply START result = %+v", agentResult)
	}
	// The same START input through dots_reply is the same write: a replay
	// returning the same run token, state and document.
	dotsText, failed := toolText(t, session, "dots_reply", start)
	if failed {
		t.Fatalf("dots_reply START replay failed: %s", dotsText)
	}
	var dotsResult store.DotsReplyResult
	if err := json.Unmarshal([]byte(dotsText), &dotsResult); err != nil {
		t.Fatalf("dots_reply result is not JSON: %v: %s", err, dotsText)
	}
	if !dotsResult.Duplicate || dotsResult.TaskID != agentResult.TaskID || dotsResult.State != agentResult.State ||
		dotsResult.DocumentKey != agentResult.DocumentKey || dotsResult.RunToken != agentResult.RunToken {
		t.Fatalf("dots_reply replay = %+v, want agent result %+v with duplicate=true", dotsResult, agentResult)
	}
}
