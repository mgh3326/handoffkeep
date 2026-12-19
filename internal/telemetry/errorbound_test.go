package telemetry

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/getsentry/sentry-go"
)

func countLines(text, substring string) int {
	n := 0
	for _, line := range strings.Split(text, "\n") {
		if strings.Contains(line, substring) {
			n++
		}
	}
	return n
}

func errorEvents(events []*sentry.Event) []*sentry.Event {
	var out []*sentry.Event
	for _, event := range events {
		if event.Type != "transaction" {
			out = append(out, event)
		}
	}
	return out
}

// boundMux fails with the status named in X-Status (500 by default) on two
// routes, and panics on a third. None is a polling route, so transactions are
// sampled at the test rate.
func boundMux() *http.ServeMux {
	failing := func(w http.ResponseWriter, r *http.Request) {
		status := http.StatusInternalServerError
		if raw := r.Header.Get("X-Status"); raw != "" {
			status, _ = strconv.Atoi(raw)
		}
		w.WriteHeader(status)
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/errs/{id}", failing)
	mux.HandleFunc("GET /v1/other/{id}", failing)
	mux.HandleFunc("GET /v1/panics/{id}", func(http.ResponseWriter, *http.Request) { panic("boom") })
	return mux
}

func TestErrorBoundStartupLine(t *testing.T) {
	logs := captureLog(t)
	testMonitor(t)
	if got := countLines(logs.String(), "telemetry.sentry_error_bound"); got != 1 {
		t.Fatalf("startup lines=%d, want 1; log=%q", got, logs.String())
	}
}

func TestErrorBoundBoundsRepeatedFailures(t *testing.T) {
	logs := captureLog(t)
	monitor, transport := testMonitor(t)
	clock := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	monitor.bound.now = func() time.Time { return clock }
	handler := monitor.Handler(boundMux())

	var first string
	for i := range 100 {
		response := httptest.NewRecorder()
		handler.ServeHTTP(response, httptest.NewRequest(http.MethodGet, "/v1/errs/1", nil))
		if i == 0 {
			first = response.Header().Get("X-Request-ID")
		}
	}
	errs := errorEvents(transport.events)
	if len(errs) != 4 {
		t.Fatalf("error events=%d within one window, want 4", len(errs))
	}
	if errs[0].Tags["request_id"] != first {
		t.Fatalf("first failure's event was not sent: first request %q", first)
	}

	clock = clock.Add(time.Hour + time.Minute)
	handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/v1/errs/1", nil))
	errs = errorEvents(transport.events)
	if len(errs) != 5 {
		t.Fatalf("error events=%d after the window ended, want 5", len(errs))
	}
	if held := errs[4].Extra["sentry.held_back"]; held != 96 {
		t.Fatalf("sentry.held_back=%v, want 96", held)
	}
	if _, ok := errs[0].Extra["sentry.held_back"]; ok {
		t.Fatal("first window must not carry sentry.held_back")
	}

	text := logs.String()
	if got := countLines(text, "telemetry.sentry_events_bounded"); got != 1 {
		t.Fatalf("bounded lines=%d, want 1; log=%q", got, text)
	}
	if got := countLines(text, "telemetry.sentry_events_held"); got != 1 || !strings.Contains(text, "held=96") {
		t.Fatalf("held lines=%d, want one with held=96; log=%q", got, text)
	}
}

func TestErrorBoundKeysAreIndependent(t *testing.T) {
	monitor, transport := testMonitor(t)
	clock := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	monitor.bound.now = func() time.Time { return clock }
	handler := monitor.Handler(boundMux())

	type failure struct{ path, status string }
	failures := []failure{
		{"/v1/errs/1", ""},
		{"/v1/other/1", ""},
		{"/v1/errs/1", "503"},
	}
	for range 100 {
		for _, f := range failures {
			request := httptest.NewRequest(http.MethodGet, f.path, nil)
			if f.status != "" {
				request.Header.Set("X-Status", f.status)
			}
			handler.ServeHTTP(httptest.NewRecorder(), request)
		}
	}
	got := map[string]int{}
	for _, event := range errorEvents(transport.events) {
		got[strings.Join(event.Fingerprint, "|")]++
	}
	want := map[string]int{
		"http-5xx|GET /v1/errs/{id}|500":  4,
		"http-5xx|GET /v1/other/{id}|500": 4,
		"http-5xx|GET /v1/errs/{id}|503":  4,
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("error events per key=%v, want %v", got, want)
	}
}

func TestErrorBoundPanicKeyAndReraise(t *testing.T) {
	monitor, transport := testMonitor(t)
	clock := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	monitor.bound.now = func() time.Time { return clock }
	handler := monitor.Handler(boundMux())

	for range 100 {
		func() {
			defer func() {
				if got := recover(); got != "boom" {
					t.Fatalf("panic not re-raised: %v", got)
				}
			}()
			handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/v1/panics/1", nil))
		}()
	}
	errs := errorEvents(transport.events)
	if len(errs) != 4 {
		t.Fatalf("panic error events=%d, want 4", len(errs))
	}
	for _, event := range errs {
		if event.Transaction != "GET /v1/panics/{id}" || len(event.Exception) != 1 || event.Exception[0].Type != "panic" {
			t.Fatalf("unexpected panic event: transaction=%q exception=%+v", event.Transaction, event.Exception)
		}
	}
}

func TestErrorBoundLeavesTransactionsUnchanged(t *testing.T) {
	monitor, transport := testMonitor(t)
	clock := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	monitor.bound.now = func() time.Time { return clock }
	handler := monitor.Handler(boundMux())

	for range 100 {
		handler.ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/v1/errs/1", nil))
	}
	transactions := 0
	for _, event := range transport.events {
		if event.Type == "transaction" {
			transactions++
			if event.Extra["http.response.status_code"] != http.StatusInternalServerError {
				t.Fatalf("transaction status=%v", event.Extra["http.response.status_code"])
			}
		}
	}
	if transactions != 100 {
		t.Fatalf("transactions=%d, want 100 at rate 1", transactions)
	}
}

func TestErrorLimiterKeyCap(t *testing.T) {
	clock := time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)
	var limiter errorLimiter
	limiter.now = func() time.Time { return clock }
	for i := range errorBoundMaxKeys {
		if send, _ := limiter.admit(fmt.Sprintf("live-%d", i)); !send {
			t.Fatalf("key %d held back", i)
		}
	}
	if send, held := limiter.admit("overflow"); !send || held != 0 {
		t.Fatalf("overflow key: send=%v held=%d, want sent", send, held)
	}
	if _, stored := limiter.buckets["overflow"]; stored || len(limiter.buckets) != errorBoundMaxKeys {
		t.Fatalf("overflow key stored=%v, tracked keys=%d", stored, len(limiter.buckets))
	}

	clock = clock.Add(time.Hour + time.Minute)
	if send, _ := limiter.admit("after-window"); !send {
		t.Fatal("new key after the windows ended was held back")
	}
	if _, stored := limiter.buckets["after-window"]; !stored || len(limiter.buckets) != 1 {
		t.Fatalf("ended windows were not dropped: tracked keys=%d", len(limiter.buckets))
	}
}
