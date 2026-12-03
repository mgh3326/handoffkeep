package api

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"
)

// fakeProber stands in for the store's connection probe. With a gate set,
// each probe waits until the gate closes, so a test can hold one in flight.
type fakeProber struct {
	calls atomic.Int32

	mu   sync.Mutex
	err  error
	gate chan struct{}
}

func (f *fakeProber) ProbeNewConnection(ctx context.Context) error {
	f.calls.Add(1)
	f.mu.Lock()
	gate, err := f.gate, f.err
	f.mu.Unlock()
	if gate != nil {
		<-gate
	}
	return err
}

func (f *fakeProber) set(err error, gate chan struct{}) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.err, f.gate = err, gate
}

// syncBuffer is a log sink the test can read while a probe may still log.
type syncBuffer struct {
	mu  sync.Mutex
	buf bytes.Buffer
}

func (b *syncBuffer) Write(p []byte) (int, error) {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.Write(p)
}

func (b *syncBuffer) String() string {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.buf.String()
}

func getReadyz(t *testing.T, h http.Handler) (int, string) {
	t.Helper()
	recorder := httptest.NewRecorder()
	h.ServeHTTP(recorder, httptest.NewRequest(http.MethodGet, "/readyz", nil))
	return recorder.Code, recorder.Body.String()
}

func TestReadyzAnswers200WhenTheProbeConnects(t *testing.T) {
	probe := &fakeProber{}
	// No token: readyz is unauthenticated, like /healthz.
	code, body := getReadyz(t, Server{Service: Service{Probe: probe}}.Handler())
	if code != http.StatusOK {
		t.Fatalf("readyz status=%d body=%q", code, body)
	}
	var got map[string]string
	if err := json.Unmarshal([]byte(body), &got); err != nil || len(got) != 1 || got["status"] != "ok" {
		t.Fatalf("readyz body=%q err=%v, want exactly {\"status\":\"ok\"}", body, err)
	}
}

func TestReadyzAnswers503WithoutTheErrorText(t *testing.T) {
	const secret = "dial tcp 10.9.8.7:3306: x509: certificate signed by unknown authority"
	probe := &fakeProber{}
	probe.set(errors.New(secret), nil)
	code, body := getReadyz(t, Server{Service: Service{Probe: probe}}.Handler())
	if code != http.StatusServiceUnavailable {
		t.Fatalf("readyz status=%d, want 503", code)
	}
	if body != `{"status":"store_unavailable"}`+"\n" {
		t.Fatalf("readyz body=%q, want the store_unavailable status only", body)
	}
	for _, leak := range []string{"10.9.8.7", "x509", "certificate"} {
		if strings.Contains(body, leak) {
			t.Fatalf("readyz body leaks %q: %q", leak, body)
		}
	}
}

func TestReadyzWithoutAStoreAnswers503(t *testing.T) {
	code, body := getReadyz(t, Server{}.Handler())
	if code != http.StatusServiceUnavailable || !strings.Contains(body, "store_unavailable") {
		t.Fatalf("readyz without a store: status=%d body=%q, want 503 store_unavailable", code, body)
	}
}

// Concurrent callers within the TTL share one probe: while the first probe is
// held in flight, the others wait for it, and afterwards the cache answers.
func TestReadyzSharesOneProbeAndCachesForTTL(t *testing.T) {
	now := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	probe := &fakeProber{}
	gate := make(chan struct{})
	probe.set(nil, gate)
	c := newReadyzCheck(Service{Probe: probe})
	c.now = func() time.Time { return now }

	const callers = 20
	errs := make(chan error, callers)
	go func() { errs <- c.check(context.Background()) }()
	for probe.calls.Load() != 1 {
		time.Sleep(time.Millisecond)
	}
	for i := 1; i < callers; i++ {
		go func() { errs <- c.check(context.Background()) }()
	}
	close(gate)
	for i := 0; i < callers; i++ {
		if err := <-errs; err != nil {
			t.Fatalf("caller %d: %v", i, err)
		}
	}
	if got := probe.calls.Load(); got != 1 {
		t.Fatalf("%d callers ran %d probes, want 1", callers, got)
	}

	probe.set(nil, nil)
	now = now.Add(4 * time.Second)
	if err := c.check(context.Background()); err != nil || probe.calls.Load() != 1 {
		t.Fatalf("within the TTL: err=%v probes=%d, want the cached answer with 1 probe", err, probe.calls.Load())
	}
	now = now.Add(2 * time.Second)
	if err := c.check(context.Background()); err != nil || probe.calls.Load() != 2 {
		t.Fatalf("after the TTL: err=%v probes=%d, want a second probe", err, probe.calls.Load())
	}
}

// A failure is logged once when the store goes down, repeated at most once a
// minute while it stays down, and the recovery names how long it was down.
func TestReadyzLogsTransitionsAndThrottlesFailures(t *testing.T) {
	var logs syncBuffer
	prev := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(prev) })

	now := time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC)
	probe := &fakeProber{}
	c := newReadyzCheck(Service{Probe: probe})
	c.now = func() time.Time { return now }
	at := func(offset time.Duration, err error) {
		t.Helper()
		now = time.Date(2026, 12, 3, 0, 0, 0, 0, time.UTC).Add(offset)
		probe.set(err, nil)
		_ = c.check(context.Background())
	}
	boom := errors.New("boom")
	at(0, boom)              // ok->failed: logged
	at(10*time.Second, boom) // still failing, under a minute since the last log
	at(70*time.Second, boom) // a minute since the last log: logged again
	at(80*time.Second, nil)  // recovered after 80s

	out := logs.String()
	if n := strings.Count(out, "api.readyz_failed err=\"boom\""); n != 2 {
		t.Fatalf("api.readyz_failed logged %d times, want 2:\n%s", n, out)
	}
	if !strings.Contains(out, "api.readyz_recovered failed_for=1m20s") {
		t.Fatalf("missing recovery line:\n%s", out)
	}
	if strings.Count(out, "api.readyz_recovered") != 1 {
		t.Fatalf("want one recovery line:\n%s", out)
	}
}
