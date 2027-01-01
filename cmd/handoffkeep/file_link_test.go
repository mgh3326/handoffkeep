package main

import (
	"bytes"
	"context"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strings"
	"sync"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mgh3326/handoffkeep/internal/api"
	"github.com/mgh3326/handoffkeep/internal/attachments"
	"github.com/mgh3326/handoffkeep/internal/filelink"
	"github.com/mgh3326/handoffkeep/internal/store"
	"github.com/mgh3326/handoffkeep/internal/telemetry"
)

func TestServeRefusesBadFileLinkOriginAtStartup(t *testing.T) {
	t.Setenv("HANDOFFKEEP_FILE_LINK_ORIGIN", "http://files.example.com")
	t.Setenv("HANDOFFKEEP_METRICS_LISTEN", "")
	err := serve([]string{"--listen", "127.0.0.1:8800"}, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "HANDOFFKEEP_FILE_LINK_ORIGIN") {
		t.Fatalf("serve error=%v, want one naming HANDOFFKEEP_FILE_LINK_ORIGIN", err)
	}
}

type fileLinkOKProber struct{}

func (fileLinkOKProber) ProbeNewConnection(context.Context) error { return nil }

func fileLinkUnauthenticatedService(withLinks bool) api.Service {
	service := api.Service{Probe: fileLinkOKProber{}}
	if withLinks {
		service.FileLinks = filelink.New("https://files.example.com", nil)
	}
	return service
}

func TestShortFileLinkIsTheOnlyNewUnauthenticatedRoute(t *testing.T) {
	monitor := testMetricsMonitor(t)
	tokens := api.Tokens{"client": "secret"}
	before := serverHandler(api.Server{Service: fileLinkUnauthenticatedService(false), Tokens: tokens}, monitor, nil, nil)
	after := serverHandler(api.Server{Service: fileLinkUnauthenticatedService(true), Tokens: tokens}, monitor, nil, nil)

	for _, tc := range []struct {
		method, path string
		status       int
	}{
		{http.MethodGet, "/healthz", http.StatusOK},
		{http.MethodGet, "/readyz", http.StatusOK},
		{http.MethodGet, "/metrics", http.StatusUnauthorized},
		{http.MethodGet, "/mcp", http.StatusUnauthorized},
		{http.MethodGet, "/v1/tasks/1", http.StatusUnauthorized},
		{http.MethodGet, "/", http.StatusNotFound},
	} {
		beforeRec := httptest.NewRecorder()
		before.ServeHTTP(beforeRec, httptest.NewRequest(tc.method, tc.path, nil))
		afterRec := httptest.NewRecorder()
		after.ServeHTTP(afterRec, httptest.NewRequest(tc.method, tc.path, nil))
		if beforeRec.Code != tc.status {
			t.Fatalf("%s %s before status=%d, want the pre-change %d", tc.method, tc.path, beforeRec.Code, tc.status)
		}
		if afterRec.Code != beforeRec.Code || afterRec.Body.String() != beforeRec.Body.String() {
			t.Fatalf("%s %s changed: before %d %q, after %d %q", tc.method, tc.path, beforeRec.Code, beforeRec.Body.String(), afterRec.Code, afterRec.Body.String())
		}
	}

	// Sixteen zeroes is a well-formed token: every weighted value is zero, so
	// its check character is the alphabet's zero. Off it is not a route; on it
	// reaches the link table and is simply unknown.
	const wellFormedUnknown = "0000000000000000"
	off := httptest.NewRecorder()
	before.ServeHTTP(off, httptest.NewRequest(http.MethodGet, "/f/"+wellFormedUnknown, nil))
	if off.Code != http.StatusNotFound || strings.Contains(off.Body.String(), "file_link_") {
		t.Fatalf("off /f answer=%d %q, want the ordinary unregistered 404", off.Code, off.Body.String())
	}
	on := httptest.NewRecorder()
	after.ServeHTTP(on, httptest.NewRequest(http.MethodGet, "/f/"+wellFormedUnknown, nil))
	if on.Code != http.StatusNotFound || !strings.Contains(on.Body.String(), `"error":"file_link_expired"`) {
		t.Fatalf("on /f answer=%d %q, want file_link_expired", on.Code, on.Body.String())
	}
}

type fileLinkAttachmentDB struct {
	attachments.AttachmentDB
	row store.Attachment
}

func (db *fileLinkAttachmentDB) GetAttachment(_ context.Context, sha string) (store.Attachment, bool, error) {
	if sha != db.row.SHA256 {
		return store.Attachment{}, false, nil
	}
	return db.row, true, nil
}

type fileLinkObjectStore struct {
	attachments.ObjectStore
	url       string
	signCalls atomic.Int64
}

func (objects *fileLinkObjectStore) PresignDownload(_ context.Context, key string, _ time.Duration, disposition string) (string, error) {
	objects.signCalls.Add(1)
	return objects.url, nil
}

func TestFileLinkObjectStoreConcurrentPresignDownload(t *testing.T) {
	objects := &fileLinkObjectStore{url: "https://objects.example.test/signed"}
	var wg sync.WaitGroup
	for range 8 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			for range 50 {
				if _, err := objects.PresignDownload(context.Background(), "key", time.Second, "attachment"); err != nil {
					t.Errorf("PresignDownload: %v", err)
					return
				}
			}
		}()
	}
	wg.Wait()
}

func TestFileLinkDoesNotLeakTokenOrStoreURL(t *testing.T) {
	envelopes := make(chan []byte, 20)
	capture := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, err := io.ReadAll(r.Body)
		if err != nil {
			t.Error(err)
		}
		envelopes <- raw
		w.WriteHeader(http.StatusOK)
	}))
	defer capture.Close()
	dsn, err := url.Parse(capture.URL)
	if err != nil {
		t.Fatal(err)
	}
	dsn.User, dsn.Path = url.User("test"), "/1"
	t.Setenv("HANDOFFKEEP_SENTRY_DSN", dsn.String())
	t.Setenv("HANDOFFKEEP_SENTRY_ENV", "test")
	t.Setenv("HANDOFFKEEP_SENTRY_TRACES_SAMPLE_RATE", "1")
	t.Setenv("HANDOFFKEEP_OTLP_ENDPOINT", "")
	monitor, err := telemetry.FromEnv("test-revision")
	if err != nil {
		t.Fatal(err)
	}

	sha := "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef"
	storeURL := "https://objects.example.test/private/hk/01/" + sha + "?response-content-disposition=secret-disposition&X-Amz-Signature=secret-signing-query"
	row := store.Attachment{SHA256: sha, SizeBytes: 123, MIME: "text/plain", OriginalName: "report.txt"}
	objects := &fileLinkObjectStore{url: storeURL}
	manager := &attachments.Manager{Store: &fileLinkAttachmentDB{row: row}, Objects: objects, Enabled: true}
	var nowUnixNano atomic.Int64
	nowUnixNano.Store(time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC).UnixNano())
	links := filelink.New("https://files.example.com", func() time.Time { return time.Unix(0, nowUnixNano.Load()).UTC() })
	service := api.Service{Probe: fileLinkOKProber{}, Attachments: manager, FileLinks: links}
	handler := serverHandler(api.Server{Service: service, Tokens: api.Tokens{"client": "secret"}}, monitor, nil, nil)
	server := httptest.NewServer(handler)
	defer server.Close()

	var logs bytes.Buffer
	previousLog := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(previousLog) })

	short, ok, err := links.Create(sha)
	if err != nil || !ok {
		t.Fatalf("create: ok=%v err=%v", ok, err)
	}
	token := strings.TrimPrefix(short, "https://files.example.com/f/")
	if len(token) != 16 || token == short {
		t.Fatalf("short link %q did not produce a 16-character token", short)
	}
	client := &http.Client{CheckRedirect: func(*http.Request, []*http.Request) error { return http.ErrUseLastResponse }}
	var bodies strings.Builder
	request := func(method, tokenPath string) *http.Response {
		t.Helper()
		resp, err := client.Do(mustRequest(t, method, server.URL+"/f/"+tokenPath))
		if err != nil {
			t.Fatalf("%s /f/%s: %v", method, tokenPath, err)
		}
		body, err := io.ReadAll(resp.Body)
		_ = resp.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		bodies.Write(body)
		return resp
	}

	good := request(http.MethodGet, token)
	if good.StatusCode != http.StatusFound || good.Header.Get("Location") != storeURL {
		t.Fatalf("good GET status=%d location=%q", good.StatusCode, good.Header.Get("Location"))
	}
	signsAfterGET := objects.signCalls.Load()
	head := request(http.MethodHead, token)
	if head.StatusCode != http.StatusOK || objects.signCalls.Load() != signsAfterGET {
		t.Fatalf("good HEAD status=%d signCalls=%d want %d", head.StatusCode, objects.signCalls.Load(), signsAfterGET)
	}
	changedToken := "0" + token[1:]
	if token[0] == '0' {
		changedToken = "1" + token[1:]
	}
	changed := request(http.MethodGet, changedToken)
	if changed.StatusCode != http.StatusNotFound {
		t.Fatalf("changed GET status=%d", changed.StatusCode)
	}
	nowUnixNano.Add(int64(filelink.TTL))
	expired := request(http.MethodGet, token)
	if expired.StatusCode != http.StatusNotFound {
		t.Fatalf("expired GET status=%d", expired.StatusCode)
	}

	server.Close()
	monitor.Close()
	log.SetOutput(previousLog)

	var metrics bytes.Buffer
	monitor.RequestMetrics().WriteMetrics(&metrics)
	if !strings.Contains(metrics.String(), `route="/f/{token}"`) {
		t.Fatalf("metrics do not use the /f/{token} template:\n%s", metrics.String())
	}
	if len(envelopes) == 0 {
		t.Fatal("Sentry captured no transaction envelopes")
	}
	var traces strings.Builder
	for len(envelopes) > 0 {
		traces.Write(<-envelopes)
	}
	if !strings.Contains(traces.String(), "/f/{token}") {
		t.Fatalf("traces do not use the /f/{token} template")
	}
	for _, leak := range []string{token, storeURL, "secret-signing-query", "secret-disposition"} {
		for name, text := range map[string]string{
			"logs":         logs.String(),
			"error bodies": bodies.String(),
			"traces":       traces.String(),
			"metrics":      metrics.String(),
		} {
			if strings.Contains(text, leak) {
				t.Fatalf("%s leak %q:\n%s", name, leak, text)
			}
		}
	}
}

func mustRequest(t *testing.T, method, target string) *http.Request {
	t.Helper()
	req, err := http.NewRequest(method, target, nil)
	if err != nil {
		t.Fatal(err)
	}
	return req
}
