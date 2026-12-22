package main

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"net"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mgh3326/handoffkeep/internal/api"
	"github.com/mgh3326/handoffkeep/internal/telemetry"
)

type syncLogBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncLogBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncLogBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func testMetricsMonitor(t *testing.T) *telemetry.Monitor {
	t.Helper()
	t.Setenv("HANDOFFKEEP_SENTRY_DSN", "")
	t.Setenv("HANDOFFKEEP_OTLP_ENDPOINT", "")
	monitor, err := telemetry.FromEnv("test-revision")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(monitor.Close)
	return monitor
}

func TestMetricsListenAddress(t *testing.T) {
	cases := []struct {
		name       string
		listen     string
		configured string
		wantAddr   string
		wantOn     bool
		wantErr    bool
	}{
		{name: "derived", listen: "127.0.0.1:8800", wantAddr: "127.0.0.1:9800", wantOn: true},
		{name: "derived ipv6", listen: "[::1]:8800", wantAddr: "[::1]:9800", wantOn: true},
		{name: "derived named port", listen: "127.0.0.1:http", wantAddr: "127.0.0.1:1080", wantOn: true},
		{name: "explicit", listen: "127.0.0.1:8800", configured: "127.0.0.1:9911", wantAddr: "127.0.0.1:9911", wantOn: true},
		{name: "off", listen: "127.0.0.1:8800", configured: "off"},
		{name: "non-loopback refused", listen: "127.0.0.1:8800", configured: "0.0.0.0:9800", wantErr: true},
		{name: "public address refused", listen: "127.0.0.1:8800", configured: "8.8.8.8:9800", wantErr: true},
		{name: "hostname refused", listen: "127.0.0.1:8800", configured: "localhost:9800", wantErr: true},
		{name: "listen port zero", listen: "127.0.0.1:0"},
		{name: "derived overflow", listen: "127.0.0.1:64536"},
		{name: "derived max port", listen: "127.0.0.1:64535", wantAddr: "127.0.0.1:65535", wantOn: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			addr, enabled, err := metricsListenAddress(tc.listen, tc.configured)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("address accepted: %q", addr)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if addr != tc.wantAddr || enabled != tc.wantOn {
				t.Fatalf("address=%q enabled=%v, want %q %v", addr, enabled, tc.wantAddr, tc.wantOn)
			}
		})
	}
}

func TestServeRefusesNonLoopbackMetricsAddress(t *testing.T) {
	t.Setenv("HANDOFFKEEP_METRICS_LISTEN", "0.0.0.0:9800")
	var out bytes.Buffer
	err := serve([]string{"--listen", "127.0.0.1:8800"}, &out)
	if err == nil || !strings.Contains(err.Error(), "HANDOFFKEEP_METRICS_LISTEN") {
		t.Fatalf("serve error = %v, want metrics listen refusal", err)
	}
}

func TestMetricsHandlerAnswersOnlyGetMetricsWithoutToken(t *testing.T) {
	monitor := testMetricsMonitor(t)
	server := api.Server{Tokens: api.Tokens{"client": "secret"}, RequestMetrics: monitor.RequestMetrics()}

	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/ping", func(w http.ResponseWriter, _ *http.Request) {
		w.WriteHeader(http.StatusOK)
	})
	monitor.Handler(mux).ServeHTTP(httptest.NewRecorder(), httptest.NewRequest(http.MethodGet, "/v1/ping", nil))

	h := metricsHandler(server)
	for _, tc := range []struct {
		method, path string
		status       int
	}{
		{http.MethodGet, "/metrics", http.StatusOK},
		{http.MethodGet, "/other", http.StatusNotFound},
		{http.MethodGet, "/metrics/", http.StatusNotFound},
		{http.MethodPost, "/metrics", http.StatusNotFound},
	} {
		rec := httptest.NewRecorder()
		h.ServeHTTP(rec, httptest.NewRequest(tc.method, tc.path, nil))
		if rec.Code != tc.status {
			t.Fatalf("%s %s status=%d, want %d", tc.method, tc.path, rec.Code, tc.status)
		}
		if tc.status != http.StatusOK {
			continue
		}
		if got := rec.Header().Get("Content-Type"); got != "text/plain; version=0.0.4" {
			t.Fatalf("Content-Type=%q", got)
		}
		body := rec.Body.String()
		existing := strings.Index(body, "handoffkeep_attach_enabled 0\n")
		newSeries := strings.Index(body, `handoffkeep_http_requests_total{method="GET",route="/v1/ping",status="200"} 1`)
		if existing < 0 || newSeries < 0 || newSeries <= existing {
			t.Fatalf("request series missing or not after existing series:\n%s", body)
		}
	}
}

func TestNormalMetricsRouteStillRequiresToken(t *testing.T) {
	monitor := testMetricsMonitor(t)
	h := serverHandler(api.Server{Tokens: api.Tokens{"client": "secret"}}, monitor, nil, nil)

	rec := httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/v1/tasks/123", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("/v1/tasks/123 status=%d, want 401", rec.Code)
	}

	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, httptest.NewRequest(http.MethodGet, "/metrics", nil))
	if rec.Code != http.StatusUnauthorized {
		t.Fatalf("/metrics without token status=%d, want 401", rec.Code)
	}
	var before bytes.Buffer
	monitor.RequestMetrics().WriteMetrics(&before)
	if strings.Contains(before.String(), `route="/metrics"`) {
		t.Fatalf("/metrics was recorded:\n%s", before.String())
	}

	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	req.Header.Set("Authorization", "Bearer secret")
	rec = httptest.NewRecorder()
	h.ServeHTTP(rec, req)
	if rec.Code != http.StatusOK {
		t.Fatalf("/metrics with token status=%d, want 200", rec.Code)
	}
	body := rec.Body.String()
	existing := strings.Index(body, "handoffkeep_attach_enabled 0\n")
	newSeries := strings.Index(body, `handoffkeep_http_requests_total{method="GET",route="/v1/tasks/{id}",status="401"} 1`)
	if existing < 0 || newSeries < 0 || newSeries <= existing {
		t.Fatalf("request series missing or not after existing series:\n%s", body)
	}
}

func TestMetricsBindFailureLogsAndMainServerServes(t *testing.T) {
	monitor := testMetricsMonitor(t)
	taken, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer taken.Close()
	takenAddr := taken.Addr().String()

	var logs syncLogBuffer
	previous := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(previous) })

	if binding := newMetricsBinding(takenAddr, metricsHandler(api.Server{RequestMetrics: monitor.RequestMetrics()})); binding != nil {
		_ = binding.listener.Close()
		t.Fatal("bind unexpectedly succeeded on a taken port")
	}
	if got := logs.String(); strings.Count(got, "metrics.listen_failed") != 1 ||
		!strings.Contains(got, fmt.Sprintf("metrics.listen_failed addr=%q err=", takenAddr)) {
		t.Fatalf("bind failure log = %q", got)
	}

	mainListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	mainServer := &http.Server{Handler: serverHandler(api.Server{}, monitor, nil, nil)}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- runServer(ctx, serveOptions{bindings: []serverBinding{{server: mainServer, listener: mainListener}}})
	}()
	client := &http.Client{Timeout: time.Second}
	resp, err := client.Get("http://" + mainListener.Addr().String() + "/healthz")
	if err != nil {
		t.Fatalf("main server after metrics bind failure: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/healthz status=%d, want 200", resp.StatusCode)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("runServer did not stop")
	}
}

func waitForStatus(t *testing.T, url string, want int) {
	t.Helper()
	client := &http.Client{Timeout: 200 * time.Millisecond}
	deadline := time.Now().Add(2 * time.Second)
	var lastErr error
	for time.Now().Before(deadline) {
		resp, err := client.Get(url)
		if err == nil {
			_ = resp.Body.Close()
			if resp.StatusCode == want {
				return
			}
			lastErr = fmt.Errorf("status=%d", resp.StatusCode)
		} else {
			lastErr = err
		}
		time.Sleep(10 * time.Millisecond)
	}
	t.Fatalf("GET %s: %v", url, lastErr)
}

func TestMetricsServerStoppingLaterLogsAndMainServerServes(t *testing.T) {
	monitor := testMetricsMonitor(t)
	metrics := newMetricsBinding("127.0.0.1:0", metricsHandler(api.Server{RequestMetrics: monitor.RequestMetrics()}))
	if metrics == nil {
		t.Fatal("metrics bind failed")
	}
	if metrics.server.ReadHeaderTimeout != metricsReadHeaderTimeout {
		t.Fatalf("ReadHeaderTimeout=%s, want %s", metrics.server.ReadHeaderTimeout, metricsReadHeaderTimeout)
	}
	configuredAddr := metrics.server.Addr
	metricsAddr := metrics.listener.Addr().String()
	mainListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	mainServer := &http.Server{Handler: serverHandler(api.Server{}, monitor, nil, nil)}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- runServer(ctx, serveOptions{
			bindings:        []serverBinding{{server: mainServer, listener: mainListener}},
			metricsBindings: []serverBinding{*metrics},
		})
	}()

	waitForStatus(t, "http://"+metricsAddr+"/metrics", http.StatusOK)

	var logs syncLogBuffer
	previous := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(previous) })
	if err := metrics.listener.Close(); err != nil {
		t.Fatal(err)
	}
	deadline := time.Now().Add(2 * time.Second)
	for !strings.Contains(logs.String(), fmt.Sprintf("metrics.listen_failed addr=%q err=", configuredAddr)) && time.Now().Before(deadline) {
		time.Sleep(10 * time.Millisecond)
	}
	if got := logs.String(); strings.Count(got, "metrics.listen_failed") != 1 ||
		!strings.Contains(got, fmt.Sprintf("metrics.listen_failed addr=%q err=", configuredAddr)) {
		t.Fatalf("metrics stop log = %q", got)
	}

	client := &http.Client{Timeout: time.Second}
	resp, err := client.Get("http://" + mainListener.Addr().String() + "/healthz")
	if err != nil {
		t.Fatalf("main server after metrics stop: %v", err)
	}
	_ = resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("/healthz status=%d, want 200", resp.StatusCode)
	}
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("runServer did not stop")
	}
}

func TestMetricsListenerShutsDownWithServer(t *testing.T) {
	monitor := testMetricsMonitor(t)
	metrics := newMetricsBinding("127.0.0.1:0", metricsHandler(api.Server{RequestMetrics: monitor.RequestMetrics()}))
	if metrics == nil {
		t.Fatal("metrics bind failed")
	}
	metricsAddr := metrics.listener.Addr().String()
	mainListener, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	mainServer := &http.Server{Handler: serverHandler(api.Server{}, monitor, nil, nil)}
	ctx, cancel := context.WithCancel(t.Context())
	done := make(chan error, 1)
	go func() {
		done <- runServer(ctx, serveOptions{
			bindings:        []serverBinding{{server: mainServer, listener: mainListener}},
			metricsBindings: []serverBinding{*metrics},
		})
	}()
	waitForStatus(t, "http://"+metricsAddr+"/metrics", http.StatusOK)
	cancel()
	select {
	case err := <-done:
		if err != nil {
			t.Fatal(err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("runServer did not stop")
	}
	if conn, err := net.DialTimeout("tcp", metricsAddr, 50*time.Millisecond); err == nil {
		_ = conn.Close()
		t.Fatal("metrics listener still accepts after shutdown")
	}
}
