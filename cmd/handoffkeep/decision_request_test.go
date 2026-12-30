package main

import (
	"bytes"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
)

const decisionRequestOKBody = `{"task":{"id":618,"state":"in_progress"},"request":{"id":"dr-618-1","revision":1,"status":"open","question":"q","default_action":"보류하고 다음 태스크","requested_by":"director-1","requested_at":"2026-09-24T01:00:00Z"},"duplicate":false}`

// A6: the request is recorded first and the output hands back the
// request_id for the pane message.
func TestTasksDecisionRequestCLIRecordsThenPrintsRequestID(t *testing.T) {
	h, seen := relaneServer(t, 201, decisionRequestOKBody)
	var out bytes.Buffer
	args := []string{"tasks", "decision-request", "618",
		"--question", "578 방향?", "--option", "A|자문 먼저", "--option", "B|#79 먼저", "--option", "C|중단",
		"--recommended", "A", "--reason", "싸고 가역적", "--default-action", "보류하고 다음 태스크",
		"--default-trigger", "기한 경과 후 director 가 적용", "--due", "2026-09-25T18:00:00+09:00", "--doc", "task/2026-09-24/console-req-1",
		"--block", "--url", h.URL, "--token", "tok"}
	if err := run(args, &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	var printed map[string]any
	if err := json.Unmarshal(out.Bytes(), &printed); err != nil {
		t.Fatalf("out=%s", out.String())
	}
	if printed["recorded"] != true || printed["request_id"] != "dr-618-1" || !strings.Contains(printed["notify"].(string), "dr-618-1") {
		t.Fatalf("printed=%v", printed)
	}
	req := (*seen)[0]
	if req.Method != "POST" || req.Path != "/v1/tasks/618/decision-request" || req.Auth != "Bearer tok" {
		t.Fatalf("request=%+v", req)
	}
	body := req.Body
	options := body["options"].(map[string]any)["options"].([]any)
	if len(options) != 3 || options[0].(map[string]any)["recommended"] != true || body["default_action"] != "보류하고 다음 태스크" ||
		body["due_at"] != "2026-09-25T18:00:00+09:00" || body["block"] != true || body["doc"] != "task/2026-09-24/console-req-1" || body["reason"] != "싸고 가역적" {
		t.Fatalf("body=%v", body)
	}
	if _, present := body["requested_by"]; present {
		t.Fatalf("client must not claim the requester: %v", body)
	}
}

// Every refusal says NOT recorded and never that the request is visible;
// local validation refuses before any request leaves the process.
func TestTasksDecisionRequestCLIRefusals(t *testing.T) {
	h, seen := relaneServer(t, 409, `{"error":"decision_request_open"}`)
	base := []string{"tasks", "decision-request", "618", "--question", "q", "--default-action", "보류", "--url", h.URL, "--token", "tok"}
	cases := map[string]struct {
		extra []string
		want  string
	}{
		"zero options":   {nil, "at least one --option"},
		"101 hangul":     {[]string{"--option", "A|" + strings.Repeat("가", 101)}, "303 bytes; the limit is 300 bytes (not characters)"},
		"no default":     {[]string{"--option", "A|x", "--default-action", ""}, "default action is required"},
		"bad due":        {[]string{"--option", "A|x", "--due", "2026-09-25 18:00"}, "RFC3339"},
		"bad recommend":  {[]string{"--option", "A|x", "--recommended", "B"}, "--recommended must name"},
		"server refusal": {[]string{"--option", "A|x"}, "decision_request_open"},
	}
	for name, c := range cases {
		err := run(append(append([]string{}, base...), c.extra...), io.Discard, io.Discard)
		if err == nil || !strings.Contains(err.Error(), c.want) || !strings.Contains(err.Error(), "NOT recorded") || !strings.Contains(err.Error(), "do not notify") {
			t.Errorf("%s: err=%v", name, err)
		}
	}
	if len(*seen) != 1 {
		t.Fatalf("only the valid request may reach the server, got %d", len(*seen))
	}
	// Exactly 300 bytes of Hangul passes local validation and reaches the server.
	before := len(*seen)
	if err := run(append(append([]string{}, base...), "--option", "A|"+strings.Repeat("가", 100)), io.Discard, io.Discard); err == nil || strings.Contains(err.Error(), "bytes") {
		t.Fatalf("100-syllable label: %v", err)
	}
	if len(*seen) != before+1 {
		t.Fatalf("100-syllable label did not reach server: requests=%d", len(*seen))
	}
	// Argument errors are refusals too: every one says NOT recorded.
	for name, args := range map[string][]string{
		"bad id":         {"tasks", "decision-request", "abc", "--question", "q"},
		"no id":          {"tasks", "decision-request", "--question", "q"},
		"unknown flag":   {"tasks", "decision-request", "618", "--nope"},
		"missing value":  {"tasks", "decision-request", "618", "--question"},
		"resolve bad id": {"tasks", "decision-resolve", "abc", "--request", "dr-1-1", "--kind", "withdrawn", "--text", "x"},
	} {
		err := run(args, io.Discard, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "NOT recorded") {
			t.Errorf("%s: err=%v", name, err)
		}
	}
	if err := run([]string{"tasks", "decision-request", "abc", "--question", "q"}, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), "task id must be positive") || !strings.Contains(err.Error(), "do not notify") {
		t.Fatalf("bad id: %v", err)
	}
}

func TestTasksDecisionResolveCLI(t *testing.T) {
	h, seen := relaneServer(t, 200, `{"task":{"id":618,"state":"merged"},"request":{"id":"dr-618-1","status":"default_applied"},"duplicate":false}`)
	var out bytes.Buffer
	if err := run([]string{"tasks", "decision-resolve", "618", "--request", "dr-618-1", "--kind", "default_applied", "--receipt", "hk:doc receipt/x", "--event-key", "cli-1", "--url", h.URL, "--token", "tok"}, &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	if req := (*seen)[0]; req.Path != "/v1/tasks/618/decision-request/resolve" || req.Body["receipt"] != "hk:doc receipt/x" || req.Body["kind"] != "default_applied" || req.Body["event_key"] != "cli-1" {
		t.Fatalf("request=%+v", req)
	}
	if err := run([]string{"tasks", "decision-resolve", "618", "--request", "dr-618-1", "--kind", "default_applied", "--url", h.URL, "--token", "tok"}, io.Discard, io.Discard); err == nil || !strings.Contains(err.Error(), "requires a receipt") {
		t.Fatalf("no receipt: %v", err)
	}
	if len(*seen) != 1 {
		t.Fatalf("receipt-less application reached the server")
	}
}

// A human_only answer from a session waits for the operator: the server
// answers 202 pending_confirmation, and the command prints it and exits 0.
func TestTasksDecisionResolveCLIPendingConfirmation(t *testing.T) {
	h, seen := relaneServer(t, 202, `{"task":{"id":618,"state":"in_progress"},"request":{"id":"dr-618-1","status":"open"},"duplicate":false,"result":"pending_confirmation"}`)
	var out bytes.Buffer
	if err := run([]string{"tasks", "decision-resolve", "618", "--request", "dr-618-1", "--kind", "answered", "--option", "A", "--url", h.URL, "--token", "tok"}, &out, io.Discard); err != nil {
		t.Fatalf("a pending_confirmation answer must exit 0: %v", err)
	}
	var printed map[string]any
	if err := json.Unmarshal(out.Bytes(), &printed); err != nil {
		t.Fatalf("output %q: %v", out.String(), err)
	}
	if printed["result"] != "pending_confirmation" || printed["recorded"] != false || printed["status"] != "open" {
		t.Fatalf("printed=%v", printed)
	}
	if len(*seen) != 1 {
		t.Fatalf("requests=%d", len(*seen))
	}
}

// staleResolveServer answers the resolve POST with decision_request_stale
// and serves GET /v1/tasks/618 with the canned task body (or status).
func staleResolveServer(t *testing.T, taskStatus int, taskBody string) *httptest.Server {
	t.Helper()
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch {
		case r.Method == "POST" && r.URL.Path == "/v1/tasks/618/decision-request/resolve":
			w.WriteHeader(409)
			_, _ = w.Write([]byte(`{"error":"decision_request_stale"}`))
		case r.Method == "GET" && r.URL.Path == "/v1/tasks/618":
			w.WriteHeader(taskStatus)
			_, _ = w.Write([]byte(taskBody))
		default:
			w.WriteHeader(404)
			_, _ = w.Write([]byte(`{"error":"not_found"}`))
		}
	}))
	t.Cleanup(h.Close)
	return h
}

// hk 1118: a legacy needs_decision task (decision_options, no dr- request)
// returns decision_request_stale on resolve, but nothing went stale — the
// CLI names the working route on stderr and still exits non-zero.
func TestTasksDecisionResolveLegacyNeedsDecisionHint(t *testing.T) {
	legacy := `{"id":618,"lane":"l","kind":"implement","title":"t","state":"needs_decision","created_by":"x","created_at":"2026-10-23T00:00:00Z","updated_at":"2026-10-23T00:00:00Z","project":null,"refs":{"decision_options":{"options":[{"key":"A","label":"x"}],"allow_free":true}}}`
	h := staleResolveServer(t, 200, legacy)
	var errout bytes.Buffer
	err := run([]string{"tasks", "decision-resolve", "618", "--request", "dr-618-1", "--kind", "withdrawn", "--text", "x", "--url", h.URL, "--token", "tok"}, io.Discard, &errout)
	if err == nil || !strings.Contains(err.Error(), "NOT recorded") {
		t.Fatalf("err=%v", err)
	}
	if hint := errout.String(); !strings.Contains(hint, "waiting on a decision") || !strings.Contains(hint, "no structured decision request") ||
		!strings.Contains(hint, "decisions resolve task 618") || !strings.Contains(hint, "--no-inject") {
		t.Fatalf("stderr hint=%q", hint)
	}
}

// hk 1871: a disposition item also sits in needs_decision with no dr-
// request, but decisions resolve is refused for it with
// disposition_operator_only — the legacy hint would name a dead route, so
// the CLI prints the operator-only line instead.
func TestTasksDecisionResolveDispositionNoLegacyHint(t *testing.T) {
	disposition := `{"id":618,"lane":"l","kind":"implement","title":"t","state":"needs_decision","created_by":"x","created_at":"2026-10-23T00:00:00Z","updated_at":"2026-10-23T00:00:00Z","project":null,"refs":{"disposition":{"schema":"disposition/v1","facts":{"facts_source":"x","facts_as_of":"2026-10-23T00:00:00Z","install":{"state":"unknown"},"residual_n":0},"recommended":"D"}}}`
	h := staleResolveServer(t, 200, disposition)
	var errout bytes.Buffer
	err := run([]string{"tasks", "decision-resolve", "618", "--request", "dr-618-1", "--kind", "withdrawn", "--text", "x", "--url", h.URL, "--token", "tok"}, io.Discard, &errout)
	if err == nil || !strings.Contains(err.Error(), "NOT recorded") {
		t.Fatalf("err=%v", err)
	}
	stderr := errout.String()
	if strings.Contains(stderr, "decisions resolve task") {
		t.Fatalf("legacy hint named a refused route: %q", stderr)
	}
	if !strings.Contains(stderr, "disposition item") || !strings.Contains(stderr, "disposition_operator_only") {
		t.Fatalf("missing disposition line: %q", stderr)
	}
	if lines := strings.Count(strings.TrimRight(stderr, "\n"), "\n") + 1; lines != 1 || stderr == "" {
		t.Fatalf("want exactly one stderr line, got %q", stderr)
	}
}

// A real stale request keeps today's message: a structured request exists
// but was superseded, so no hint is printed.
func TestTasksDecisionResolveRealStaleNoHint(t *testing.T) {
	structured := `{"id":618,"lane":"l","kind":"implement","title":"t","state":"needs_decision","created_by":"x","created_at":"2026-10-23T00:00:00Z","updated_at":"2026-10-23T00:00:00Z","project":null,"refs":{"decision_request":{"id":"dr-618-2","revision":2,"status":"open","question":"q","default_action":"x","requested_by":"d","requested_at":"2026-10-23T00:00:00Z"}}}`
	h := staleResolveServer(t, 200, structured)
	var errout bytes.Buffer
	err := run([]string{"tasks", "decision-resolve", "618", "--request", "dr-618-1", "--kind", "withdrawn", "--text", "x", "--url", h.URL, "--token", "tok"}, io.Discard, &errout)
	if err == nil || !strings.Contains(err.Error(), "NOT recorded") || !strings.Contains(err.Error(), "decision_request_stale") {
		t.Fatalf("err=%v", err)
	}
	if errout.String() != "" {
		t.Fatalf("unexpected stderr: %q", errout.String())
	}
}

// A failed task read must not crash or hide the original refusal: the CLI
// falls back to today's message with no hint.
func TestTasksDecisionResolveStaleReadFailureFallback(t *testing.T) {
	h := staleResolveServer(t, 500, `{"error":"invalid_context"}`)
	var errout bytes.Buffer
	err := run([]string{"tasks", "decision-resolve", "618", "--request", "dr-618-1", "--kind", "withdrawn", "--text", "x", "--url", h.URL, "--token", "tok"}, io.Discard, &errout)
	if err == nil || !strings.Contains(err.Error(), "NOT recorded") || !strings.Contains(err.Error(), "decision_request_stale") {
		t.Fatalf("err=%v", err)
	}
	if errout.String() != "" {
		t.Fatalf("unexpected stderr: %q", errout.String())
	}
}

// M1 (CodeRabbit, #48): a value flag never swallows the next flag. With
// "--reason --block" the old parser recorded reason="--block" and never set
// Block, so the request was written without blocking the task. Text that
// starts with "-" still passes in the "--reason=-text" form.
func TestTasksDecisionRequestCLIFlagIsNotAValue(t *testing.T) {
	h, seen := relaneServer(t, 201, decisionRequestOKBody)
	base := []string{"tasks", "decision-request", "618", "--question", "q", "--option", "A|x", "--default-action", "보류", "--url", h.URL, "--token", "tok"}
	err := run(append(append([]string{}, base...), "--reason", "--block"), io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "--reason requires a value") || !strings.Contains(err.Error(), "NOT recorded") {
		t.Fatalf("flag taken as value: err=%v", err)
	}
	if len(*seen) != 0 {
		t.Fatalf("a request was sent: %+v", (*seen)[0].Body)
	}
	if err := run(append(append([]string{}, base...), "--reason=--not-a-flag", "--block"), io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	if body := (*seen)[0].Body; body["reason"] != "--not-a-flag" || body["block"] != true {
		t.Fatalf("explicit = form: body=%v", body)
	}
}

// M2 (CodeRabbit, #48): once the POST has left the process, only a refusal
// the server actually sent proves nothing was written. A dropped connection
// after the server committed, an undecodable reply, a 5xx or the API's
// catch-all 400 are UNKNOWN (exit 4) — never "NOT recorded", never success.
func TestTasksDecisionWriteOutcomeUnknown(t *testing.T) {
	var committed atomic.Int32
	drop := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		committed.Add(1) // the server records the request, then the reply is lost
		conn, _, err := w.(http.Hijacker).Hijack()
		if err == nil {
			conn.Close()
		}
	}))
	t.Cleanup(drop.Close)
	garbage, _ := relaneServer(t, 201, `{"task":`)
	gateway, _ := relaneServer(t, 502, `<html>bad gateway</html>`)
	catchAll, _ := relaneServer(t, 400, `{"error":"invalid_context"}`)
	refused, _ := relaneServer(t, 409, `{"error":"decision_request_open"}`)
	request := func(url string) []string {
		return []string{"tasks", "decision-request", "618", "--question", "q", "--option", "A|x", "--default-action", "보류", "--url", url, "--token", "tok"}
	}
	resolve := func(url string) []string {
		return []string{"tasks", "decision-resolve", "618", "--request", "dr-618-1", "--kind", "withdrawn", "--text", "x", "--url", url, "--token", "tok"}
	}
	for name, args := range map[string][]string{
		"request dropped after commit":    request(drop.URL),
		"resolution dropped after commit": resolve(drop.URL),
		"undecodable 201":                 request(garbage.URL),
		"502":                             request(gateway.URL),
		"400 invalid_context":             resolve(catchAll.URL),
	} {
		err := run(args, io.Discard, io.Discard)
		var exit exitCodeError
		if err == nil || !errors.As(err, &exit) || exit.code != exitWriteUnknown || !strings.Contains(err.Error(), "UNKNOWN") ||
			!strings.Contains(err.Error(), "tasks show 618") || strings.Contains(err.Error(), "NOT recorded") {
			t.Errorf("%s: err=%v", name, err)
		}
	}
	if n := committed.Load(); n != 2 {
		t.Fatalf("drop server saw %d writes, want 2", n)
	}
	// A refusal the server sent is still NOT recorded (exit 1, not 4).
	err := run(request(refused.URL), io.Discard, io.Discard)
	var exit exitCodeError
	if err == nil || errors.As(err, &exit) || !strings.Contains(err.Error(), "NOT recorded") {
		t.Fatalf("409 refusal: err=%v", err)
	}
}

// hk 4788: an option carries its pictures and videos, and the request carries
// the recommendation's reason, what was not verified and one fix.
func TestTasksDecisionRequestCLIOptionMedia(t *testing.T) {
	h, seen := relaneServer(t, 201, decisionRequestOKBody)
	first, second := strings.Repeat("a", 64), strings.Repeat("b", 64)
	args := []string{"tasks", "decision-request", "618",
		"--question", "어느 카드?", "--option", "A|2A", "--option", "B|2B",
		"--option-attachment", "A|" + first + "|approach",
		"--option-attachment", "B|" + second,
		"--recommendation-reason", "2B keeps the left line", "--unverified", "head relation",
		"--unverified", "checker figures", "--one-fix", "move the sign",
		"--default-action", "보류", "--url", h.URL, "--token", "tok"}
	if err := run(args, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	body := (*seen)[0].Body
	options := body["options"].(map[string]any)["options"].([]any)
	a := options[0].(map[string]any)["attachments"].([]any)
	if len(a) != 1 || a[0].(map[string]any)["sha256"] != first || a[0].(map[string]any)["caption"] != "approach" {
		t.Fatalf("option A attachments=%v", a)
	}
	b := options[1].(map[string]any)["attachments"].([]any)
	if len(b) != 1 || b[0].(map[string]any)["sha256"] != second {
		t.Fatalf("option B attachments=%v", b)
	}
	if _, has := b[0].(map[string]any)["caption"]; has {
		t.Fatalf("an empty caption was sent: %v", b[0])
	}
	if body["recommendation_reason"] != "2B keeps the left line" || body["one_fix"] != "move the sign" ||
		fmt.Sprint(body["unverified"]) != "[head relation checker figures]" {
		t.Fatalf("body=%v", body)
	}
	// A value naming no supplied option is refused before anything is sent.
	h, seen = relaneServer(t, 201, decisionRequestOKBody)
	err := run([]string{"tasks", "decision-request", "618", "--question", "q", "--option", "A|x",
		"--option-attachment", "C|" + first, "--default-action", "보류", "--url", h.URL, "--token", "tok"}, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "names no supplied --option key") || len(*seen) != 0 {
		t.Fatalf("err=%v seen=%d", err, len(*seen))
	}
}

// decisions ask is the record-only route; a request missing its options is
// refused before anything is sent.
func TestDecisionsAskCLIRecordOnly(t *testing.T) {
	h, seen := relaneServer(t, 201, decisionRequestOKBody)
	var out bytes.Buffer
	args := []string{"decisions", "ask", "618", "--question", "ship?", "--option", "A|ship", "--option", "B|hold", "--default-action", "보류",
		"--answer-policy", "operator_direct", "--url", h.URL, "--token", "tok"}
	if err := run(args, &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	var printed map[string]any
	if err := json.Unmarshal(out.Bytes(), &printed); err != nil {
		t.Fatalf("out=%s", out.String())
	}
	if _, has := printed["issue"]; has || printed["recorded"] != true || printed["request_id"] != "dr-618-1" || printed["decision_ref"] != "D-618-1" || printed["ver"] == "" {
		t.Fatalf("printed=%v", printed)
	}
	req := (*seen)[0]
	if req.Path != "/v1/tasks/618/decision-request" || req.Body["answer_policy"] != "operator_direct" {
		t.Fatalf("request=%+v", req)
	}
	h, seen = relaneServer(t, 201, decisionRequestOKBody)
	err := run([]string{"decisions", "ask", "618", "--question", "q", "--default-action", "보류", "--url", h.URL, "--token", "tok"}, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "NOT recorded") || len(*seen) != 0 {
		t.Fatalf("err=%v seen=%d", err, len(*seen))
	}
	if err := run([]string{"decisions", "ask", "618", "--question", "q", "--option", "A|x", "--default-action", "보류", "--url", h.URL, "--token", "tok", "--linear"}, io.Discard, io.Discard); err == nil || len(*seen) != 0 {
		t.Fatalf("--linear accepted: err=%v seen=%d", err, len(*seen))
	}
}

func TestTasksDecisionRequestCLIAnswerPolicy(t *testing.T) {
	h, seen := relaneServer(t, 201, decisionRequestOKBody)
	base := []string{"tasks", "decision-request", "618", "--question", "q", "--option", "A|x", "--default-action", "보류", "--url", h.URL, "--token", "tok"}
	if err := run(append(append([]string{}, base...), "--answer-policy", "operator_relay_allowed"), io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	if got := (*seen)[0].Body["answer_policy"]; got != "operator_relay_allowed" {
		t.Fatalf("answer_policy=%v", got)
	}
	for _, extra := range [][]string{{"--answer-policy", "anyone"}, {"--human-only", "--answer-policy", "operator_relay_allowed"}} {
		err := run(append(append([]string{}, base...), extra...), io.Discard, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "NOT recorded") || !strings.Contains(err.Error(), "answer_policy") {
			t.Fatalf("%v: err=%v", extra, err)
		}
	}
	if len(*seen) != 1 {
		t.Fatalf("refusals reached the server: %d", len(*seen))
	}
}

const decisionResolveOKBody = `{"task":{"id":5,"state":"in_progress"},"request":{"id":"dr-5-1","revision":1,"status":"answered","question":"q","default_action":"보류","requested_by":"desk","requested_at":"2026-09-24T01:00:00Z"},"duplicate":false,"result":"answered","resolution_id":7}`

func TestDecisionsResolveRequestCLI(t *testing.T) {
	h, seen := relaneServer(t, 200, decisionResolveOKBody)
	resolveRequests := func() []relaneRequest {
		var requests []relaneRequest
		for _, request := range *seen {
			if request.Path == "/v1/tasks/5/decision-request/resolve" {
				requests = append(requests, request)
			}
		}
		return requests
	}
	var out bytes.Buffer
	if err := run([]string{"decisions", "resolve", "request", "dr-5-1", "--channel", "session", "--quote", "A로 가자", "--option", "A", "--url", h.URL, "--token", "tok"}, &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	requests := resolveRequests()
	req := requests[0]
	if req.Path != "/v1/tasks/5/decision-request/resolve" {
		t.Fatalf("request=%+v", req)
	}
	want := map[string]any{"request_id": "dr-5-1", "kind": "answered", "option": "A", "channel": "session",
		"provenance": "operator_decided", "operator_quote": "A로 가자", "decision_ref": "dr-5-1"}
	for k, v := range want {
		if req.Body[k] != v {
			t.Fatalf("body[%s]=%v want %v (body=%v)", k, req.Body[k], v, req.Body)
		}
	}
	var printed map[string]any
	if err := json.Unmarshal(out.Bytes(), &printed); err != nil || printed["result"] != "answered" || printed["resolution_id"] != float64(7) {
		t.Fatalf("printed=%s err=%v", out.String(), err)
	}

	if err := run([]string{"decisions", "resolve", "request", "dr-5-1", "--channel", "session", "--option", "A", "--url", h.URL, "--token", "tok"}, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	requests = resolveRequests()
	if body := requests[1].Body; body["provenance"] != "assistant_judgement" || body["operator_quote"] != nil {
		t.Fatalf("no-quote body=%v", body)
	}
	if err := run([]string{"decisions", "resolve", "request", "dr-5-1", "--channel", "cli", "--option", "A", "--url", h.URL, "--token", "tok"}, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	requests = resolveRequests()
	if body := requests[2].Body; body["channel"] != "cli" || body["provenance"] != nil {
		t.Fatalf("cli body=%v", body)
	}
}

func TestDecisionsResolveRequestCLIUsage(t *testing.T) {
	h, seen := relaneServer(t, 200, decisionResolveOKBody)
	for name, args := range map[string][]string{
		"quote on cli":    {"dr-5-1", "--channel", "cli", "--quote", "x", "--option", "A"},
		"no channel":      {"dr-5-1", "--option", "A"},
		"unknown channel": {"dr-5-1", "--channel", "x", "--option", "A"},
		"not a dr- id":    {"5", "--channel", "session", "--option", "A"},
	} {
		err := run(append([]string{"decisions", "resolve", "request", "--url", h.URL, "--token", "tok"}, args...), io.Discard, io.Discard)
		if err == nil || !strings.Contains(err.Error(), "usage: decisions resolve request") {
			t.Fatalf("%s: err=%v", name, err)
		}
	}
	if len(*seen) != 0 {
		t.Fatalf("usage errors reached the server: %d", len(*seen))
	}
}

// The legacy relay form still posts to /v1/decisions/resolve.
func TestDecisionsResolveLegacyFormUnchanged(t *testing.T) {
	h, seen := relaneServer(t, 200, `{"id":1}`)
	if err := run([]string{"decisions", "resolve", "task", "5", "--by", "l", "--answer", "a", "--url", h.URL, "--token", "tok"}, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	req := (*seen)[0]
	if req.Path != "/v1/decisions/resolve" || req.Body["type"] != "task" || req.Body["by"] != "l" || req.Body["answer"] != "a" {
		t.Fatalf("request=%+v", req)
	}
}

// Grounds are repeatable, one string each, and --lane names the asker; both
// reach the request body as a list and a string.
func TestDecisionAskGroundsAndLaneCLI(t *testing.T) {
	h, seen := relaneServer(t, 201, decisionRequestOKBody)
	args := []string{"decisions", "ask", "618", "--question", "ship?", "--option", "A|ship", "--default-action", "보류",
		"--grounds", "CI green on head abc", "--grounds", "reviewer approved", "--lane", "mac-lane", "--url", h.URL, "--token", "tok"}
	if err := run(args, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	body := (*seen)[0].Body
	if fmt.Sprint(body["grounds"]) != "[CI green on head abc reviewer approved]" || body["request_lane"] != "mac-lane" {
		t.Fatalf("body=%v", body)
	}
}

// decisions ask --new-task posts to the new-task route with the project, the
// asking lane and the request; a missing --lane sends nothing.
func TestDecisionAskNewTaskCLI(t *testing.T) {
	h, seen := relaneServer(t, 201, decisionRequestOKBody)
	args := []string{"decisions", "ask", "--new-task", "--project", "handoffkeep", "--lane", "mac-lane", "--question", "ship?",
		"--option", "A|ship", "--default-action", "보류", "--grounds", "CI green", "--url", h.URL, "--token", "tok"}
	if err := run(args, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	req := (*seen)[0]
	request, _ := req.Body["request"].(map[string]any)
	if req.Path != "/v1/decision-requests/new-task" || req.Body["project"] != "handoffkeep" || req.Body["lane"] != "mac-lane" ||
		request["question"] != "ship?" || request["request_lane"] != "mac-lane" || fmt.Sprint(request["grounds"]) != "[CI green]" {
		t.Fatalf("request=%+v", req)
	}
	h, seen = relaneServer(t, 201, decisionRequestOKBody)
	err := run([]string{"decisions", "ask", "--new-task", "--project", "handoffkeep", "--question", "q", "--option", "A|x",
		"--default-action", "보류", "--url", h.URL, "--token", "tok"}, io.Discard, io.Discard)
	if err == nil || len(*seen) != 0 {
		t.Fatalf("err=%v seen=%d", err, len(*seen))
	}
}
