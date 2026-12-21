package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"reflect"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/mgh3326/handoffkeep/internal/guard"
	"github.com/mgh3326/handoffkeep/internal/store"
	"github.com/mgh3326/handoffkeep/internal/telemetry"
	"github.com/mgh3326/handoffkeep/internal/ytwrite"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
)

func TestAppErrMapping(t *testing.T) {
	for _, tc := range []struct {
		name   string
		err    error
		status int
		body   map[string]string
	}{
		{"sentinel", store.ErrTaskNotFound, http.StatusNotFound, map[string]string{"error": "not_found"}},
		{"unsupported dialect", store.ErrDialectUnsupported, http.StatusNotImplemented, map[string]string{"error": "dialect_unsupported"}},
		{"sentinel with reason", fmt.Errorf("%w: claimed by another job", store.ErrTaskConflict), http.StatusConflict, map[string]string{"error": "task_conflict", "reason": "claimed by another job"}},
		{"YouTrack result conflict", ytwrite.ErrConflictingResult, http.StatusConflict, map[string]string{"error": "ytwrite_conflicting_result"}},
		{"store validation", errors.New("invalid bench rep"), http.StatusBadRequest, map[string]string{"error": "invalid_context"}},
		{"dots request refusal", fmt.Errorf("%w: requester lane must match [A-Za-z0-9._-]{1,128}", store.ErrDotsRequestInvalid), http.StatusBadRequest, map[string]string{"error": "invalid_context", "reason": "requester lane must match [A-Za-z0-9._-]{1,128}"}},
		{"reserved discussion lane", fmt.Errorf("%w: lane discussion is reserved; set discussion: true", store.ErrDiscussionLaneReserved), http.StatusBadRequest, map[string]string{"error": "invalid_context", "reason": "lane discussion is reserved; set discussion: true"}},
		{"secret pattern", guard.Reject("AKIA" + "ABCDEFGHIJKLMNOP"), http.StatusBadRequest, map[string]string{"error": "secret_like_content", "pattern": "aws_access_key"}},
		{"integrity violation", &pgconn.PgError{Code: "23505"}, http.StatusBadRequest, map[string]string{"error": "invalid_context"}},
		{"data exception", &pgconn.PgError{Code: "22P02"}, http.StatusBadRequest, map[string]string{"error": "invalid_context"}},
		{"decode unknown field", &DecodeFieldError{Field: "finding_facts", Err: errors.New("json: unknown field \"finding_facts\"")}, http.StatusBadRequest, map[string]string{"error": "invalid_context", "field": "finding_facts"}},
		{"decode empty field", &DecodeFieldError{Field: "", Err: errors.New("something")}, http.StatusBadRequest, map[string]string{"error": "invalid_context"}},
		{"undefined column", &pgconn.PgError{Code: "42703"}, http.StatusInternalServerError, map[string]string{"error": "internal_error"}},
		{"deadline", fmt.Errorf("query: %w", context.DeadlineExceeded), http.StatusInternalServerError, map[string]string{"error": "internal_error"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			w := httptest.NewRecorder()
			r := httptest.NewRequest(http.MethodGet, "/v1/tasks/1", nil)
			appErr(w, r, tc.err)
			if w.Code != tc.status {
				t.Fatalf("status=%d want %d", w.Code, tc.status)
			}
			var got map[string]string
			if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
				t.Fatal(err)
			}
			if !reflect.DeepEqual(got, tc.body) {
				t.Fatalf("body=%v want %v", got, tc.body)
			}
		})
	}
}

// A 500 carries the request's id in the body and in the one log line, next
// to the route pattern and the authenticated client, so an operator can go
// from a client's error to the server log and the Sentry event.
func TestInternalErrorCarriesRequestID(t *testing.T) {
	t.Setenv("HANDOFFKEEP_SENTRY_DSN", "")
	monitor, err := telemetry.FromEnv("test-revision")
	if err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/tasks/{id}", func(w http.ResponseWriter, r *http.Request) {
		*r = *r.WithContext(withClient(r.Context(), "node-a"))
		appErr(w, r, fmt.Errorf("query: %w", context.DeadlineExceeded))
	})
	w := httptest.NewRecorder()
	monitor.Handler(mux).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/tasks/7", nil))
	id := w.Header().Get("X-Request-ID")
	var body map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if w.Code != http.StatusInternalServerError || id == "" || !reflect.DeepEqual(body, map[string]string{"error": "internal_error", "request_id": id}) {
		t.Fatalf("status=%d header=%q body=%v", w.Code, id, body)
	}
	line := logs.String()
	for _, want := range []string{"api.internal_error ", "request_id=" + id + " ", `route="GET /v1/tasks/{id}"`, `client="node-a"`, `err="query: context deadline exceeded"`} {
		if !strings.Contains(line, want) {
			t.Fatalf("log line %q lacks %q", line, want)
		}
	}
}

// A sampled trace adds its id to the log line and the 500 body, so the error
// opens in the trace. An unsampled trace adds nothing: its id names no export.
func TestInternalErrorCarriesTraceID(t *testing.T) {
	for _, tc := range []struct {
		name    string
		sampler sdktrace.Sampler
	}{
		{"sampled", sdktrace.AlwaysSample()},
		{"unsampled", sdktrace.NeverSample()},
	} {
		t.Run(tc.name, func(t *testing.T) {
			provider := sdktrace.NewTracerProvider(sdktrace.WithSampler(tc.sampler))
			t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })
			ctx, span := provider.Tracer("api-test").Start(context.Background(), "request")
			defer span.End()
			wantBody := map[string]string{"error": "internal_error"}
			wantLog := "trace_id= "
			if tc.name == "sampled" {
				wantBody["trace_id"] = span.SpanContext().TraceID().String()
				wantLog = "trace_id=" + wantBody["trace_id"] + " "
			}
			var logs bytes.Buffer
			log.SetOutput(&logs)
			t.Cleanup(func() { log.SetOutput(os.Stderr) })
			r := httptest.NewRequest(http.MethodGet, "/v1/tasks/7", nil)
			r = r.WithContext(withClient(ctx, "node-a"))
			w := httptest.NewRecorder()
			appErr(w, r, fmt.Errorf("query: %w", context.DeadlineExceeded))
			var body map[string]string
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if w.Code != http.StatusInternalServerError || !reflect.DeepEqual(body, wantBody) {
				t.Fatalf("status=%d body=%v, want %v", w.Code, body, wantBody)
			}
			if !strings.Contains(logs.String(), wantLog) {
				t.Fatalf("log line %q lacks %q", logs.String(), wantLog)
			}
		})
	}
}

// The quota routes keep quota_store_unavailable, but a database or network
// failure is now logged as api.internal_error with its request_id. A
// non-infrastructure error keeps today's silent 500.
func TestQuotaErrorLogsInternalFailures(t *testing.T) {
	t.Setenv("HANDOFFKEEP_SENTRY_DSN", "")
	monitor, err := telemetry.FromEnv("test-revision")
	if err != nil {
		t.Fatal(err)
	}
	var logs bytes.Buffer
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	var fail error
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/quota/accounts/{key}/latest", func(w http.ResponseWriter, r *http.Request) { quotaError(w, r, fail) })
	for _, tc := range []struct {
		name   string
		err    error
		logged bool
	}{
		{"internal", fmt.Errorf("latest quota: %w", context.DeadlineExceeded), true},
		{"unmapped", errors.New("unexpected quota row"), false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs.Reset()
			fail = tc.err
			w := httptest.NewRecorder()
			monitor.Handler(mux).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/quota/accounts/pool:a/latest", nil))
			id := w.Header().Get("X-Request-ID")
			var body map[string]string
			if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			want := map[string]string{"error": "quota_store_unavailable"}
			if tc.logged {
				want["request_id"] = id
			}
			if w.Code != http.StatusInternalServerError || !reflect.DeepEqual(body, want) {
				t.Fatalf("status=%d body=%v want %v", w.Code, body, want)
			}
			line := logs.String()
			if !tc.logged {
				if line != "" {
					t.Fatalf("unexpected log %q", line)
				}
				return
			}
			for _, part := range []string{"api.internal_error ", "request_id=" + id + " ", `route="GET /v1/quota/accounts/{key}/latest"`, "code=quota_store_unavailable", `err="latest quota: context deadline exceeded"`} {
				if !strings.Contains(line, part) {
					t.Fatalf("log line %q lacks %q", line, part)
				}
			}
		})
	}
}

// Every rule must name a distinct sentinel: a duplicate would make the second
// row dead and hide which status is meant.
func TestErrorRulesDistinct(t *testing.T) {
	seen := map[error]string{}
	for _, rule := range errorRules {
		if prev, ok := seen[rule.err]; ok {
			t.Errorf("%v mapped twice (%s, %s)", rule.err, prev, rule.code)
		}
		seen[rule.err] = rule.code
	}
}

func TestDecodeRejectsTrailingDataAndOversize(t *testing.T) {
	var v struct{ A int }
	r := httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"A":1} {"A":2}`))
	if err := decode(r, &v, 64); err == nil {
		t.Fatal("trailing value accepted")
	}
	r = httptest.NewRequest(http.MethodPost, "/", strings.NewReader("{\"A\":1}\n"))
	if err := decode(r, &v, 64); err != nil || v.A != 1 {
		t.Fatalf("v=%+v err=%v", v, err)
	}
	r = httptest.NewRequest(http.MethodPost, "/", strings.NewReader(`{"A":`+strings.Repeat(" ", 8192)+`1}`))
	var tooLarge *http.MaxBytesError
	if err := decode(r, &v, 64); !errors.As(err, &tooLarge) {
		t.Fatalf("oversized body err=%v, want *http.MaxBytesError", err)
	}
}

// A rule's wire code is its sentinel's own text, so the store and the API
// name a failure the same way. Not-found sentinels ("x_not_found") may answer
// the shared "not_found". The two other differences predate the rule and are
// kept for existing clients; do not add to them.
func TestErrorRuleCodesMatchSentinels(t *testing.T) {
	legacy := map[string]string{
		"invalid_sync":             "invalid_context",
		"decision_record_not_open": "decision_request_not_open",
	}
	for _, rule := range errorRules {
		text := rule.err.Error()
		switch {
		case rule.code == text:
		case rule.code == "not_found" && strings.HasSuffix(text, "_not_found"):
		case legacy[text] == rule.code:
		default:
			t.Errorf("sentinel %q answers %q; make the wire code the sentinel's text", text, rule.code)
		}
	}
}

func TestDecodeRefusalNamesUnknownField(t *testing.T) {
	s := Server{Tokens: Tokens{"tester": "tok"}}
	h := httptest.NewServer(s.Handler())
	t.Cleanup(h.Close)

	post := func(path, body string) (int, map[string]any) {
		t.Helper()
		req, err := http.NewRequest(http.MethodPost, h.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer tok")
		req.Header.Set("Content-Type", "application/json")
		resp, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer resp.Body.Close()
		out := map[string]any{}
		_ = json.NewDecoder(resp.Body).Decode(&out)
		return resp.StatusCode, out
	}

	// 1. POST /v1/task-events with a review carrying an unknown key answers 400 with field.
	reviewPayload := `{"source":"mergewake.review","source_ref":"https://github.com/org/repo/pull/1","task_id":1,"reviews":[{"round":1,"pass":1,"lens":"correctness","finding_facts":[]}]}`
	status, body := post("/v1/task-events", reviewPayload)
	if status != http.StatusBadRequest || body["error"] != "invalid_context" || body["field"] != "finding_facts" {
		t.Fatalf("task-events with unknown key: %d %v, want 400 invalid_context field=finding_facts", status, body)
	}

	// 2. Key that fails the filter answers 400 without field.
	badFilterPayload := `{"source":"mergewake.review","source_ref":"https://github.com/org/repo/pull/1","task_id":1,"reviews":[{"round":1,"pass":1,"lens":"correctness","bad-key!":1}]}`
	status, body = post("/v1/task-events", badFilterPayload)
	if status != http.StatusBadRequest || body["error"] != "invalid_context" || body["field"] != nil {
		t.Fatalf("task-events with bad filter key: %d %v, want 400 invalid_context without field", status, body)
	}

	longKey := strings.Repeat("a", 65)
	longKeyPayload := `{"source":"mergewake.review","source_ref":"https://github.com/org/repo/pull/1","task_id":1,"reviews":[{"round":1,"pass":1,"lens":"correctness","` + longKey + `":1}]}`
	status, body = post("/v1/task-events", longKeyPayload)
	if status != http.StatusBadRequest || body["error"] != "invalid_context" || body["field"] != nil {
		t.Fatalf("task-events with 65-char key: %d %v, want 400 invalid_context without field", status, body)
	}

	// 3. One other route (POST /v1/tasks) names the field too.
	status, body = post("/v1/tasks", `{"title":"test task","extra_field":1}`)
	if status != http.StatusBadRequest || body["error"] != "invalid_context" || body["field"] != "extra_field" {
		t.Fatalf("tasks with unknown field: %d %v, want 400 invalid_context field=extra_field", status, body)
	}

	// 4. JSON type mismatch names its field when it passes the filter.
	status, body = post("/v1/tasks", `{"priority":"not_an_int"}`)
	if status != http.StatusBadRequest || body["error"] != "invalid_context" || body["field"] != "priority" {
		t.Fatalf("tasks with type mismatch: %d %v, want 400 invalid_context field=priority", status, body)
	}

	// 5. Nested JSON type mismatch names its leaf field.
	nestedTypePayload := `{"source":"mergewake.review","source_ref":"https://github.com/org/repo/pull/1","task_id":1,"reviews":[{"round":"not_an_int"}]}`
	status, body = post("/v1/task-events", nestedTypePayload)
	if status != http.StatusBadRequest || body["error"] != "invalid_context" || body["field"] != "round" {
		t.Fatalf("task-events with nested type mismatch: %d %v, want 400 invalid_context field=round", status, body)
	}
}
