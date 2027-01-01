package mcp

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/golang-jwt/jwt/v5"
	"github.com/mgh3326/handoffkeep/internal/api"
	"github.com/mgh3326/handoffkeep/internal/store"
)

type agentSendOut struct {
	TaskID           int64  `json:"task_id"`
	TargetService    string `json:"target_service"`
	RequesterService string `json:"requester_service"`
	RequesterLane    string `json:"requester_lane"`
	Lane             string `json:"lane"`
	Replayed         bool   `json:"replayed"`
}

func TestAgentSendRequiresService(t *testing.T) {
	st, pool := newOperatorStoreWithPool(t)
	ctx := context.Background()
	project := "agent-send-noservice"
	if _, err := st.AddTaskProject(ctx, project, "tester"); err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(HTTPHandler(api.Service{Store: st}, api.Tokens{"tester": "bearer-secret"}, nil, nil))
	t.Cleanup(srv.Close)
	session := connectMCP(t, srv.URL, map[string]string{"Authorization": "Bearer bearer-secret"})
	text, failed := toolText(t, session, "agent_send", map[string]any{
		"target_service": store.MCPServiceDuet, "project": project,
		"title": "No service caller", "body": "Must be refused.", "idempotency_key": "agent-send-noservice-1",
	})
	if !failed || !strings.Contains(text, "service_required") {
		t.Fatalf("agent_send failed=%v text=%q, want service_required", failed, text)
	}
	var tasks int
	if err := pool.QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks WHERE project=?`, project).Scan(&tasks); err != nil {
		t.Fatal(err)
	}
	if tasks != 0 {
		t.Fatalf("refused agent_send left %d tasks", tasks)
	}
	if rows := auditRows(t, pool, "agent_send"); len(rows) != 0 {
		t.Fatalf("refused agent_send left audit rows: %+v", rows)
	}
}

func TestAgentSendRefusesLongKeyBeforeWrite(t *testing.T) {
	st, pool := newOperatorStoreWithPool(t)
	ctx := context.Background()
	project := "agent-send-longkey"
	if _, err := st.AddTaskProject(ctx, project, "tester"); err != nil {
		t.Fatal(err)
	}
	access := newAccessFixture(t)
	srv := httptest.NewServer(HTTPHandler(api.Service{Store: st}, nil, access.verifier, access.services))
	t.Cleanup(srv.Close)
	session := connectMCP(t, srv.URL, map[string]string{
		"Cf-Access-Jwt-Assertion": access.token(t, jwt.MapClaims{"email": access.email}),
	})
	text, failed := toolText(t, session, "agent_send", map[string]any{
		"target_service": store.MCPServiceDuet, "project": project,
		"title": "Long key", "body": "Must be refused before writing.", "idempotency_key": strings.Repeat("k", 129),
	})
	if !failed || !strings.Contains(text, "invalid_mcp_write") {
		t.Fatalf("agent_send failed=%v text=%q, want invalid_mcp_write", failed, text)
	}
	var tasks int
	if err := pool.QueryRowContext(ctx, `SELECT COUNT(*) FROM tasks WHERE project=?`, project).Scan(&tasks); err != nil {
		t.Fatal(err)
	}
	if tasks != 0 {
		t.Fatalf("long key refusal left %d tasks", tasks)
	}
	if rows := auditRows(t, pool, "agent_send"); len(rows) != 0 {
		t.Fatalf("long key refusal left audit rows: %+v", rows)
	}
}

func TestAgentSendSameKeyAcrossServices(t *testing.T) {
	st, pool := newOperatorStoreWithPool(t)
	ctx := context.Background()
	project, design := "agent-send-sharedkey", "agent-send-sharedkey-design"
	if _, err := st.AddTaskProject(ctx, project, "tester"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetProjectDesignLane(ctx, project, design, "tester", "agent send shared key test"); err != nil {
		t.Fatal(err)
	}
	access := newAccessFixtureForServices(t, "operator@example.com", map[string]string{testDuetAUD: store.MCPServiceDuet})
	srv := httptest.NewServer(HTTPHandler(api.Service{Store: st}, nil, access.verifier, access.services))
	t.Cleanup(srv.Close)
	dots := connectMCP(t, srv.URL, map[string]string{
		"Cf-Access-Jwt-Assertion": access.token(t, jwt.MapClaims{"email": access.email}),
	})
	duet := connectMCP(t, srv.URL, map[string]string{
		"Cf-Access-Jwt-Assertion": access.token(t, jwt.MapClaims{"email": access.email, "aud": testDuetAUD}),
	})
	args := func(target string) map[string]any {
		return map[string]any{
			"target_service": target, "project": project,
			"title": "Shared key request", "body": "One raw key used by two services.",
			"idempotency_key": "shared-key",
		}
	}
	fromDots := callTool[agentSendOut](t, dots, "agent_send", args(store.MCPServiceDuet))
	fromDuet := callTool[agentSendOut](t, duet, "agent_send", args(store.MCPServiceDots))
	if fromDots.TaskID == fromDuet.TaskID || fromDots.RequesterService != store.MCPServiceDots || fromDuet.RequesterService != store.MCPServiceDuet {
		t.Fatalf("same raw key across services: dots=%+v duet=%+v, want two tasks with their own requester service", fromDots, fromDuet)
	}
	rows, err := pool.QueryContext(ctx, `SELECT author, idempotency_key FROM mcp_write_audit WHERE tool='agent_send' AND actor='operator:operator@example.com' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	type keyRow struct{ author, key string }
	var got []keyRow
	for rows.Next() {
		var row keyRow
		if err := rows.Scan(&row.author, &row.key); err != nil {
			t.Fatal(err)
		}
		got = append(got, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 || got[0].author != store.MCPServiceDots || got[1].author != store.MCPServiceDuet || got[0].key == got[1].key {
		t.Fatalf("audit rows = %+v, want two service-scoped audit keys", got)
	}
}

func TestAgentSendFilesRequestForTargetService(t *testing.T) {
	st, pool := newOperatorStoreWithPool(t)
	ctx := context.Background()
	project, design := "agent-send-proj", "agent-send-design"
	if _, err := st.AddTaskProject(ctx, project, "tester"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetProjectDesignLane(ctx, project, design, "tester", "agent send test"); err != nil {
		t.Fatal(err)
	}
	access := newAccessFixtureForServices(t, "operator@example.com", map[string]string{testDuetAUD: store.MCPServiceDuet})
	srv := httptest.NewServer(HTTPHandler(api.Service{Store: st}, nil, access.verifier, access.services))
	t.Cleanup(srv.Close)
	sender := connectMCP(t, srv.URL, map[string]string{
		"Cf-Access-Jwt-Assertion": access.token(t, jwt.MapClaims{"email": access.email}),
	})
	target := connectMCP(t, srv.URL, map[string]string{
		"Cf-Access-Jwt-Assertion": access.token(t, jwt.MapClaims{"email": access.email, "aud": testDuetAUD}),
	})
	args := map[string]any{
		"target_service": store.MCPServiceDuet, "project": project,
		"title": "Review the tool surface", "body": "Please review the tool descriptions.",
		"idempotency_key": "agent-send-1",
	}
	out := callTool[agentSendOut](t, sender, "agent_send", args)
	if out.TaskID < 1 || out.TargetService != store.MCPServiceDuet || out.RequesterService != store.MCPServiceDots ||
		out.RequesterLane != design || out.Lane != store.LaneAgentRequests || out.Replayed {
		t.Fatalf("agent_send result = %+v", out)
	}

	targetInbox := callTool[dotsInboxOut](t, target, "agent_inbox", map[string]any{})
	if len(targetInbox.Requests) != 1 || targetInbox.Requests[0].Task.ID != out.TaskID {
		t.Fatalf("target agent_inbox = %+v, want only task %d", targetInbox.Requests, out.TaskID)
	}
	if got := targetInbox.Requests[0]; got.Origin != "agent" || got.RequestedBy != "agent:dots" {
		t.Fatalf("agent request origin=%q requested_by=%q, want agent/agent:dots", got.Origin, got.RequestedBy)
	}
	senderInbox := callTool[dotsInboxOut](t, sender, "agent_inbox", map[string]any{})
	if len(senderInbox.Requests) != 0 {
		t.Fatalf("sender agent_inbox = %+v, want empty", senderInbox.Requests)
	}

	rows := auditRows(t, pool, "agent_send")
	if len(rows) != 1 || rows[0].Author != store.MCPServiceDots || rows[0].TaskID == nil || *rows[0].TaskID != out.TaskID {
		t.Fatalf("audit rows = %+v, want one agent_send row with author dots for task %d", rows, out.TaskID)
	}

	again := callTool[agentSendOut](t, sender, "agent_send", args)
	if !again.Replayed || again.TaskID != out.TaskID || again.RequesterService != store.MCPServiceDots {
		t.Fatalf("agent_send replay = %+v, want task %d replayed", again, out.TaskID)
	}
	if rows := auditRows(t, pool, "agent_send"); len(rows) != 1 {
		t.Fatalf("replay wrote audit rows: %+v", rows)
	}
}
