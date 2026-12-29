package telemetry

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"testing"

	"github.com/getsentry/sentry-go"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

func metricsMonitor(t *testing.T) *Monitor {
	t.Helper()
	t.Setenv("HANDOFFKEEP_SENTRY_DSN", "")
	t.Setenv("HANDOFFKEEP_OTLP_ENDPOINT", "")
	monitor, err := FromEnv("test-revision")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(monitor.Close)
	return monitor
}

func serveRequest(h http.Handler, method, target string) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(method, target, nil))
	return rec
}

func servePanic(h http.Handler, method, target string) (any, *httptest.ResponseRecorder) {
	rec := httptest.NewRecorder()
	var panicked any
	func() {
		defer func() { panicked = recover() }()
		h.ServeHTTP(rec, httptest.NewRequest(method, target, nil))
	}()
	return panicked, rec
}

func metricsText(monitor *Monitor) string {
	var body bytes.Buffer
	monitor.RequestMetrics().WriteMetrics(&body)
	return body.String()
}

func TestRequestMetricsSeries(t *testing.T) {
	monitor := metricsMonitor(t)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/things/{id}", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("ok"))
	})
	mux.HandleFunc("GET /v1/fail", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"bad_thing"}`))
	})
	mux.HandleFunc("GET /v1/panic", func(http.ResponseWriter, *http.Request) {
		panic("boom")
	})
	h := monitor.Handler(mux)

	// Letters, not digits: a duration sum such as 2.3123e-05 can contain any
	// short digit id by chance.
	const pathID = "leak-canary"
	serveRequest(h, http.MethodGet, "/v1/things/"+pathID)
	serveRequest(h, http.MethodGet, "/v1/fail")
	serveRequest(h, http.MethodGet, "/v1/unknown")
	if panicked, _ := servePanic(h, http.MethodGet, "/v1/panic"); panicked != "boom" {
		t.Fatalf("panic propagated as %v, want boom", panicked)
	}

	body := metricsText(monitor)
	for _, want := range []string{
		`handoffkeep_http_requests_total{method="GET",route="/v1/things/{id}",status="200"} 1`,
		`handoffkeep_http_requests_total{method="GET",route="/v1/fail",status="400"} 1`,
		`handoffkeep_http_requests_total{method="GET",route="unmatched",status="404"} 1`,
		`handoffkeep_http_requests_total{method="GET",route="/v1/panic",status="500"} 1`,
		`handoffkeep_http_errors_total{route="/v1/fail",status="400",code="bad_thing"} 1`,
		`handoffkeep_http_errors_total{route="/v1/panic",status="500",code="none"} 1`,
		`handoffkeep_http_errors_total{route="unmatched",status="404",code="none"} 1`,
		`handoffkeep_http_request_duration_seconds_count{route="/v1/things/{id}"} 1`,
		`handoffkeep_http_request_duration_seconds_count{route="/v1/fail"} 1`,
		`handoffkeep_http_request_duration_seconds_count{route="/v1/panic"} 1`,
		`handoffkeep_http_request_duration_seconds_count{route="unmatched"} 1`,
		`handoffkeep_http_request_duration_seconds_bucket{route="/v1/things/{id}",le="+Inf"} 1`,
	} {
		if !strings.Contains(body, want+"\n") {
			t.Errorf("metrics lack %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, pathID) {
		t.Fatalf("metrics leaked a path id:\n%s", body)
	}
	for _, bucket := range requestMetricBuckets {
		if !strings.Contains(body, `handoffkeep_http_request_duration_seconds_bucket{route="/v1/things/{id}",le="`+bucket.label+`"} `) {
			t.Errorf("metrics lack bucket %s:\n%s", bucket.label, body)
		}
	}
	if !strings.Contains(body, `handoffkeep_http_request_duration_seconds_sum{route="/v1/things/{id}"} `) {
		t.Errorf("metrics lack duration sum:\n%s", body)
	}
}

func TestRequestMetricsRecordedWithBackendsOff(t *testing.T) {
	monitor := metricsMonitor(t)
	if monitor.client != nil || monitor.otlp != nil {
		t.Fatal("test requires Sentry and OTLP off")
	}
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/things/{id}", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	serveRequest(monitor.Handler(mux), http.MethodGet, "/v1/things/42")
	body := metricsText(monitor)
	if !strings.Contains(body, `handoffkeep_http_requests_total{method="GET",route="/v1/things/{id}",status="200"} 1`) ||
		!strings.Contains(body, `handoffkeep_http_request_duration_seconds_count{route="/v1/things/{id}"} 1`) {
		t.Fatalf("metrics with backends off:\n%s", body)
	}
}

func TestRequestMetricsCodeLabelsBounded(t *testing.T) {
	monitor := metricsMonitor(t)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/error", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		fmt.Fprintf(w, `{"error":%q}`, r.URL.Query().Get("code"))
	})
	h := monitor.Handler(mux)
	send := func(code string) {
		t.Helper()
		w := httptest.NewRecorder()
		h.ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/error?code="+code, nil))
	}

	send("Bad-Code")
	send(strings.Repeat("a", 65))
	for i := range 201 {
		send(fmt.Sprintf("code_%03d", i))
	}

	body := metricsText(monitor)
	if !strings.Contains(body, `handoffkeep_http_errors_total{route="/v1/error",status="400",code="code_000"} 1`) ||
		!strings.Contains(body, `handoffkeep_http_errors_total{route="/v1/error",status="400",code="code_199"} 1`) {
		t.Fatalf("valid codes outside the first 200 missing:\n%s", body)
	}
	if strings.Contains(body, `code="code_200"`) {
		t.Fatalf("201st code was not mapped to other:\n%s", body)
	}
	if !strings.Contains(body, `handoffkeep_http_errors_total{route="/v1/error",status="400",code="other"} 3`) {
		t.Fatalf("malformed and 201st codes should total 3 under other:\n%s", body)
	}
}

func TestRequestMetricsSkipPathsAndFlush(t *testing.T) {
	monitor := metricsMonitor(t)
	mux := http.NewServeMux()
	for _, path := range []string{"/healthz", "/readyz", "/metrics", "/v1/ping"} {
		mux.HandleFunc("GET "+path, func(w http.ResponseWriter, _ *http.Request) {
			w.WriteHeader(http.StatusOK)
		})
	}
	mux.HandleFunc("GET /v1/stream", func(w http.ResponseWriter, _ *http.Request) {
		flusher, ok := w.(http.Flusher)
		if !ok {
			t.Error("response writer lost Flush")
			return
		}
		w.WriteHeader(http.StatusOK)
		_, _ = w.Write([]byte("a"))
		flusher.Flush()
		_, _ = w.Write([]byte("b"))
		flusher.Flush()
	})
	h := monitor.Handler(mux)
	for _, path := range []string{"/healthz", "/readyz", "/metrics"} {
		serveRequest(h, http.MethodGet, path)
	}
	rec := serveRequest(h, http.MethodGet, "/v1/stream")
	if !rec.Flushed || rec.Body.String() != "ab" {
		t.Fatalf("stream flushed=%v body=%q", rec.Flushed, rec.Body.String())
	}
	body := metricsText(monitor)
	for _, skipped := range []string{"healthz", "readyz", "/metrics"} {
		if strings.Contains(body, skipped) {
			t.Fatalf("skipped route %q was recorded:\n%s", skipped, body)
		}
	}
	if !strings.Contains(body, `handoffkeep_http_requests_total{method="GET",route="/v1/stream",status="200"} 1`) ||
		!strings.Contains(body, `handoffkeep_http_request_duration_seconds_count{route="/v1/stream"} 1`) {
		t.Fatalf("streaming response not recorded once:\n%s", body)
	}
}

// plainReader hides strings.Reader's WriteTo so io.Copy reaches the
// ResponseWriter's ReadFrom path instead of copying through Write.
type plainReader struct{ io.Reader }

func TestRequestMetricsReadFromCapturesErrorCode(t *testing.T) {
	monitor := metricsMonitor(t)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/copy", func(w http.ResponseWriter, _ *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = io.Copy(w, plainReader{strings.NewReader(`{"error":"copied_code"}`)})
	})
	server := httptest.NewServer(monitor.Handler(mux))
	defer server.Close()
	resp, err := http.Get(server.URL + "/v1/copy")
	if err != nil {
		t.Fatal(err)
	}
	_, _ = io.Copy(io.Discard, resp.Body)
	_ = resp.Body.Close()
	body := metricsText(monitor)
	if !strings.Contains(body, `handoffkeep_http_errors_total{route="/v1/copy",status="400",code="copied_code"} 1`) {
		t.Fatalf("ReadFrom error code lost:\n%s", body)
	}
}

func TestRequestMetricsAbortHandlerIsNot500(t *testing.T) {
	monitor := metricsMonitor(t)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/abort", func(http.ResponseWriter, *http.Request) {
		panic(http.ErrAbortHandler)
	})
	panicked, _ := servePanic(monitor.Handler(mux), http.MethodGet, "/v1/abort")
	if panicked != http.ErrAbortHandler {
		t.Fatalf("abort panic propagated as %v", panicked)
	}
	body := metricsText(monitor)
	if !strings.Contains(body, `handoffkeep_http_requests_total{method="GET",route="/v1/abort",status="200"} 1`) {
		t.Fatalf("deliberate abort not recorded at status 200:\n%s", body)
	}
	if strings.Contains(body, `route="/v1/abort",status="500"`) {
		t.Fatalf("deliberate abort counted as 500:\n%s", body)
	}
}

// routeMetricsMonitor builds a monitor with the chosen tracers on. The Sentry
// transport and OTLP exporter are in-memory or inert, so no network is used.
func routeMetricsMonitor(t *testing.T, sentryOn, otlpOn bool) *Monitor {
	t.Helper()
	var transport sentry.Transport
	var spans sdktrace.SpanExporter
	if sentryOn {
		dsn := (&url.URL{Scheme: "https", Host: strings.ToLower(strings.ReplaceAll(t.Name(), "/", "-")), User: url.User("test"), Path: "/1"}).String()
		t.Setenv("HANDOFFKEEP_SENTRY_DSN", dsn)
		t.Setenv("HANDOFFKEEP_SENTRY_ENV", "test")
		t.Setenv("HANDOFFKEEP_SENTRY_TRACES_SAMPLE_RATE", "1")
		transport = &testTransport{}
	} else {
		t.Setenv("HANDOFFKEEP_SENTRY_DSN", "")
	}
	if otlpOn {
		t.Setenv("HANDOFFKEEP_OTLP_ENDPOINT", "https://otlp.example.test/otlp")
		t.Setenv("HANDOFFKEEP_OTLP_INSTANCE_ID", "123")
		t.Setenv("HANDOFFKEEP_OTLP_TOKEN", "test-token")
		t.Setenv("HANDOFFKEEP_OTLP_SAMPLE_RATE", "1")
		t.Setenv("HANDOFFKEEP_OTLP_ROUTES", "")
		spans = tracetest.NewInMemoryExporter()
	} else {
		t.Setenv("HANDOFFKEEP_OTLP_ENDPOINT", "")
	}
	monitor, err := monitorFromEnv("test-revision", transport, spans)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(monitor.Close)
	return monitor
}

func TestRequestMetricsUsesServedRoutePattern(t *testing.T) {
	for _, tc := range []struct {
		name     string
		sentryOn bool
		otlpOn   bool
	}{
		{"no tracer", false, false},
		{"sentry", true, false},
		{"otlp", false, true},
		{"both", true, true},
	} {
		for _, panicCase := range []struct {
			name   string
			panics bool
		}{
			{"ok", false},
			{"panic", true},
		} {
			t.Run(tc.name+"/"+panicCase.name, func(t *testing.T) {
				monitor := routeMetricsMonitor(t, tc.sentryOn, tc.otlpOn)
				mux := http.NewServeMux()
				mux.HandleFunc("/ui/", func(w http.ResponseWriter, r *http.Request) {
					r.Pattern = "/ui/tasks/{id}"
					if panicCase.panics {
						panic("boom")
					}
					w.WriteHeader(http.StatusOK)
				})
				h := monitor.Handler(mux)
				if panicCase.panics {
					panicked, _ := servePanic(h, http.MethodGet, "/ui/tasks/123")
					if panicked != "boom" {
						t.Fatalf("panic propagated as %v, want boom", panicked)
					}
				} else {
					serveRequest(h, http.MethodGet, "/ui/tasks/123")
				}
				body := metricsText(monitor)
				status := "200"
				if panicCase.panics {
					status = "500"
				}
				if !strings.Contains(body, `handoffkeep_http_requests_total{method="GET",route="/ui/tasks/{id}",status="`+status+`"} 1`) {
					t.Fatalf("served UI route template not recorded:\n%s", body)
				}
				if strings.Contains(body, `route="/ui/"`) || strings.Contains(body, "/ui/tasks/123") {
					t.Fatalf("coarse or raw UI route recorded:\n%s", body)
				}
			})
		}
	}
}

func TestRequestMetricsMethodLabel(t *testing.T) {
	monitor := metricsMonitor(t)
	mux := http.NewServeMux()
	mux.HandleFunc("/", func(w http.ResponseWriter, _ *http.Request) { w.WriteHeader(http.StatusOK) })
	serveRequest(monitor.Handler(mux), "BREW", "/v1/things/9")
	body := metricsText(monitor)
	if !strings.Contains(body, `handoffkeep_http_requests_total{method="OTHER",route="unmatched",status="200"} 1`) {
		t.Fatalf("unknown method not bounded to OTHER:\n%s", body)
	}
}

func TestRequestMetricsConcurrentRecordAndScrape(t *testing.T) {
	monitor := metricsMonitor(t)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/things/{id}", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	h := monitor.Handler(mux)
	const workers, perWorker = 8, 50
	var wg sync.WaitGroup
	stop := make(chan struct{})
	var scrapers sync.WaitGroup
	for range 2 {
		scrapers.Add(1)
		go func() {
			defer scrapers.Done()
			for {
				select {
				case <-stop:
					return
				default:
					monitor.RequestMetrics().WriteMetrics(io.Discard)
				}
			}
		}()
	}
	for range workers {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for j := 0; j < perWorker; j++ {
				serveRequest(h, http.MethodGet, "/v1/things/7")
			}
		}()
	}
	wg.Wait()
	close(stop)
	scrapers.Wait()
	body := metricsText(monitor)
	if !strings.Contains(body, `handoffkeep_http_requests_total{method="GET",route="/v1/things/{id}",status="200"} 400`) ||
		!strings.Contains(body, `handoffkeep_http_request_duration_seconds_count{route="/v1/things/{id}"} 400`) {
		t.Fatalf("concurrent records lost counts:\n%s", body)
	}
}

// Tool calls are one counter family: HELP and TYPE once, one series per
// (tool, agent, result), sorted, and a nil registry records nothing.
func TestRequestMetricsToolCallSeries(t *testing.T) {
	var nilMetrics *RequestMetrics
	nilMetrics.RecordToolCall("agent_inbox", "duet", "ok")

	m := newRequestMetrics()
	m.RecordToolCall("dots_inbox", "dots", "ok")
	m.RecordToolCall("agent_inbox", "duet", "ok")
	m.RecordToolCall("agent_inbox", "duet", "ok")
	m.RecordToolCall("other", "none", "error")
	out := metricsText(&Monitor{metrics: m})
	want := []string{
		"# HELP handoffkeep_mcp_tool_calls_total MCP tools/call requests by tool name, caller service and result.",
		"# TYPE handoffkeep_mcp_tool_calls_total counter",
		`handoffkeep_mcp_tool_calls_total{tool="agent_inbox",agent="duet",result="ok"} 2`,
		`handoffkeep_mcp_tool_calls_total{tool="dots_inbox",agent="dots",result="ok"} 1`,
		`handoffkeep_mcp_tool_calls_total{tool="other",agent="none",result="error"} 1`,
	}
	last := -1
	for _, line := range want {
		i := strings.Index(out, line+"\n")
		if i < 0 {
			t.Fatalf("missing %q in:\n%s", line, out)
		}
		if i < last {
			t.Fatalf("%q out of order in:\n%s", line, out)
		}
		last = i
	}
	if n := strings.Count(out, "# TYPE handoffkeep_mcp_tool_calls_total"); n != 1 {
		t.Fatalf("TYPE lines = %d", n)
	}
}

func TestRequestMetricsFromContext(t *testing.T) {
	if RequestMetricsFrom(context.Background()) != nil {
		t.Fatal("empty context carries a registry")
	}
	m := newRequestMetrics()
	ctx := WithRequestMetrics(context.Background(), m)
	if RequestMetricsFrom(ctx) != m {
		t.Fatal("context lost the registry")
	}
	if RequestMetricsFrom(WithRequestMetrics(context.Background(), nil)) != nil {
		t.Fatal("nil registry was attached")
	}
}
