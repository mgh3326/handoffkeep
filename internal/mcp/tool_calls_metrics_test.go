package mcp

import (
	"bytes"
	"context"
	"errors"
	"net/http/httptest"
	"slices"
	"strings"
	"sync"
	"testing"

	"github.com/golang-jwt/jwt/v5"
	"github.com/mgh3326/handoffkeep/internal/api"
	"github.com/mgh3326/handoffkeep/internal/cfaccess"
	"github.com/mgh3326/handoffkeep/internal/store"
	"github.com/mgh3326/handoffkeep/internal/telemetry"
	gmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

const toolCallSeriesPrefix = "handoffkeep_mcp_tool_calls_total{"

// toolCallServer serves HTTPHandler through a zero Monitor, the same chain
// main.go builds, and returns the registry that /metrics reads.
func toolCallServer(t *testing.T, service api.Service, tokens api.Tokens, access *cfaccess.Verifier, services map[string]string) (*httptest.Server, *telemetry.RequestMetrics) {
	t.Helper()
	monitor := &telemetry.Monitor{}
	srv := httptest.NewServer(monitor.Handler(HTTPHandler(service, tokens, access, services)))
	t.Cleanup(srv.Close)
	return srv, monitor.RequestMetrics()
}

func scrapeRequestMetrics(metrics *telemetry.RequestMetrics) string {
	var body bytes.Buffer
	metrics.WriteMetrics(&body)
	return body.String()
}

// toolCallSeries returns the tools/call series lines of one scrape.
func toolCallSeries(metrics *telemetry.RequestMetrics) []string {
	var lines []string
	for _, line := range strings.Split(scrapeRequestMetrics(metrics), "\n") {
		if strings.HasPrefix(line, toolCallSeriesPrefix) {
			lines = append(lines, line)
		}
	}
	return lines
}

func assertToolCallSeries(t *testing.T, metrics *telemetry.RequestMetrics, want ...string) {
	t.Helper()
	if got := toolCallSeries(metrics); !slices.Equal(got, want) {
		t.Fatalf("tool call series = %q, want %q", got, want)
	}
}

// Two calls to agent_inbox as duet and one to dots_inbox as dots: two series,
// counted apart although the two names share one handler (hk 11629).
func TestToolCallsCountInboxNamesApart(t *testing.T) {
	st := newOperatorStore(t)
	ctx := context.Background()
	if _, err := st.CreateDotsRequest(ctx, "requester", store.DotsRequestInput{Title: "Dots service request", Body: "For dots."}); err != nil {
		t.Fatal(err)
	}
	access := newAccessFixtureForServices(t, "operator@example.com", map[string]string{testDuetAUD: store.MCPServiceDuet})
	srv, metrics := toolCallServer(t, api.Service{Store: st}, nil, access.verifier, access.services)
	duet := connectMCP(t, srv.URL, map[string]string{
		"Cf-Access-Jwt-Assertion": access.token(t, jwt.MapClaims{"email": access.email, "aud": testDuetAUD}),
	})
	dots := connectMCP(t, srv.URL, map[string]string{
		"Cf-Access-Jwt-Assertion": access.token(t, jwt.MapClaims{"email": access.email}),
	})
	for i := 0; i < 2; i++ {
		if _, failed := toolText(t, duet, "agent_inbox", map[string]any{}); failed {
			t.Fatal("agent_inbox failed")
		}
	}
	if _, failed := toolText(t, dots, "dots_inbox", map[string]any{}); failed {
		t.Fatal("dots_inbox failed")
	}
	assertToolCallSeries(t, metrics,
		`handoffkeep_mcp_tool_calls_total{tool="agent_inbox",agent="duet",result="ok"} 2`,
		`handoffkeep_mcp_tool_calls_total{tool="dots_inbox",agent="dots",result="ok"} 1`,
	)
}

// The same check on the reply pair, which needs no database: the write is
// refused before the store is reached while HANDOFFKEEP_DOTS_REPLY_WRITES is off.
func TestToolCallsCountReplyNamesApart(t *testing.T) {
	t.Setenv("HANDOFFKEEP_DOTS_REPLY_WRITES", "off")
	access := newAccessFixtureForServices(t, "operator@example.com", map[string]string{testDuetAUD: store.MCPServiceDuet})
	srv, metrics := toolCallServer(t, api.Service{}, nil, access.verifier, access.services)
	duet := connectMCP(t, srv.URL, map[string]string{
		"Cf-Access-Jwt-Assertion": access.token(t, jwt.MapClaims{"email": access.email, "aud": testDuetAUD}),
	})
	dots := connectMCP(t, srv.URL, map[string]string{
		"Cf-Access-Jwt-Assertion": access.token(t, jwt.MapClaims{"email": access.email}),
	})
	reply := map[string]any{"task_id": 1, "kind": "START", "body": "Starting.", "idempotency_key": "start-1"}
	for i := 0; i < 2; i++ {
		if _, failed := toolText(t, duet, "agent_reply", reply); !failed {
			t.Fatal("agent_reply succeeded with writes off")
		}
	}
	if _, failed := toolText(t, dots, "dots_reply", reply); !failed {
		t.Fatal("dots_reply succeeded with writes off")
	}
	assertToolCallSeries(t, metrics,
		`handoffkeep_mcp_tool_calls_total{tool="agent_reply",agent="duet",result="error"} 2`,
		`handoffkeep_mcp_tool_calls_total{tool="dots_reply",agent="dots",result="error"} 1`,
	)
}

// An unknown name is "other", a bearer caller with no service is "none", a
// refused call is "error", and initialize and tools/list are not counted.
func TestToolCallsUnknownNoneAndRefusedAreLabelled(t *testing.T) {
	tokens := api.Tokens{"tester": "bearer-secret"}
	srv, metrics := toolCallServer(t, api.Service{}, tokens, nil, nil)
	session := connectMCP(t, srv.URL, map[string]string{"Authorization": "Bearer bearer-secret"})
	if _, failed := toolText(t, session, "agent_send", agentSendArgs()); !failed {
		t.Fatal("agent_send succeeded for a caller with no service")
	}
	if _, err := session.ListTools(context.Background(), nil); err != nil {
		t.Fatal(err)
	}
	// An unknown name is a protocol error, which ends the client session, so
	// it is the last call on this session.
	if _, err := session.CallTool(context.Background(), &gmcp.CallToolParams{Name: "no_such_tool", Arguments: map[string]any{}}); err == nil {
		t.Fatal("unknown tool succeeded")
	}
	assertToolCallSeries(t, metrics,
		`handoffkeep_mcp_tool_calls_total{tool="agent_send",agent="none",result="error"} 1`,
		`handoffkeep_mcp_tool_calls_total{tool="other",agent="none",result="error"} 1`,
	)
}

// Fifty concurrent calls count fifty, and the exposition carries the family's
// HELP and TYPE lines and the series once.
func TestToolCallsConcurrentCallsCountExactly(t *testing.T) {
	srv, metrics := toolCallServer(t, api.Service{}, api.Tokens{"tester": "bearer-secret"}, nil, nil)
	session := connectMCP(t, srv.URL, map[string]string{"Authorization": "Bearer bearer-secret"})
	const calls = 50
	var wg sync.WaitGroup
	failures := make(chan error, calls)
	for i := 0; i < calls; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			res, err := session.CallTool(context.Background(), &gmcp.CallToolParams{Name: "agent_send", Arguments: agentSendArgs()})
			switch {
			case err != nil:
				failures <- err
			case !res.IsError:
				failures <- errors.New("agent_send succeeded for a caller with no service")
			}
		}()
	}
	wg.Wait()
	close(failures)
	for err := range failures {
		t.Fatal(err)
	}
	assertToolCallSeries(t, metrics, `handoffkeep_mcp_tool_calls_total{tool="agent_send",agent="none",result="error"} 50`)
	out := scrapeRequestMetrics(metrics)
	for _, line := range []string{
		"# HELP handoffkeep_mcp_tool_calls_total ",
		"# TYPE handoffkeep_mcp_tool_calls_total counter\n",
	} {
		if n := strings.Count(out, line); n != 1 {
			t.Fatalf("%q appears %d times in:\n%s", line, n, out)
		}
	}
}

// The counted and the uncounted server give the same answer to the same calls.
func TestToolCallsLeaveAnswersUnchanged(t *testing.T) {
	tokens := api.Tokens{"tester": "bearer-secret"}
	counted, _ := toolCallServer(t, api.Service{}, tokens, nil, nil)
	plain := httptest.NewServer(HTTPHandler(api.Service{}, tokens, nil, nil))
	t.Cleanup(plain.Close)
	headers := map[string]string{"Authorization": "Bearer bearer-secret"}
	countedSession := connectMCP(t, counted.URL, headers)
	plainSession := connectMCP(t, plain.URL, headers)

	countedText, countedFailed := toolText(t, countedSession, "agent_send", agentSendArgs())
	plainText, plainFailed := toolText(t, plainSession, "agent_send", agentSendArgs())
	if countedText != plainText || countedFailed != plainFailed {
		t.Fatalf("agent_send counted = (%v, %q), plain = (%v, %q)", countedFailed, countedText, plainFailed, plainText)
	}
	_, countedErr := countedSession.CallTool(context.Background(), &gmcp.CallToolParams{Name: "no_such_tool", Arguments: map[string]any{}})
	_, plainErr := plainSession.CallTool(context.Background(), &gmcp.CallToolParams{Name: "no_such_tool", Arguments: map[string]any{}})
	if countedErr == nil || plainErr == nil || countedErr.Error() != plainErr.Error() {
		t.Fatalf("unknown tool counted = %v, plain = %v", countedErr, plainErr)
	}
}

func agentSendArgs() map[string]any {
	return map[string]any{
		"target_service":  "duet",
		"project":         "handoffkeep",
		"title":           "Review the MCP tool surface.",
		"body":            "Please review the tool descriptions.",
		"idempotency_key": "send-1",
	}
}
