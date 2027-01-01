package filelink

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/handoffkeep/internal/attachments"
	"github.com/mgh3326/handoffkeep/internal/store"
)

type fakeLinkBackend struct {
	attachment    store.Attachment
	archived      bool
	signURL       string
	attachmentErr error
	signErr       error

	attachmentCalls int
	signCalls       int
	signedSHA       string
	disposition     string
	ttl             time.Duration
}

func (f *fakeLinkBackend) Attachment(_ context.Context, sha string) (store.Attachment, error) {
	f.attachmentCalls++
	if f.attachmentErr != nil {
		return store.Attachment{}, f.attachmentErr
	}
	if sha != f.attachment.SHA256 {
		return store.Attachment{}, store.ErrAttachmentNotFound
	}
	if f.archived {
		return f.attachment, &attachments.ArchivedError{SHA256: sha, Location: "archive/example"}
	}
	return f.attachment, nil
}

func (f *fakeLinkBackend) PresignDownload(_ context.Context, sha, disposition string, ttl time.Duration) (string, error) {
	f.signCalls++
	if f.signErr != nil {
		return "", f.signErr
	}
	f.signedSHA = sha
	f.disposition = disposition
	f.ttl = ttl
	if f.archived {
		return "", &attachments.ArchivedError{SHA256: sha, Location: "archive/example"}
	}
	return f.signURL, nil
}

func testAttachment() store.Attachment {
	return store.Attachment{
		SHA256:       "0123456789abcdef0123456789abcdef0123456789abcdef0123456789abcdef",
		SizeBytes:    12345,
		MIME:         "text/plain",
		OriginalName: "report final.txt",
	}
}

func newTestLinkHandler(t *testing.T, now time.Time) (*Links, *fakeLinkBackend, http.Handler, string) {
	t.Helper()
	links := New("https://files.example.com", func() time.Time { return now })
	backend := &fakeLinkBackend{attachment: testAttachment(), signURL: "https://objects.example.test/signed/report?signature=secret-query"}
	short, ok, err := links.Create(backend.attachment.SHA256)
	if err != nil || !ok {
		t.Fatalf("create: ok=%v err=%v", ok, err)
	}
	mux := http.NewServeMux()
	mux.Handle("/f/{token}", links.Handler(backend))
	return links, backend, mux, tokenFromURL(t, short)
}

func requestLink(t *testing.T, h http.Handler, method, token string) *httptest.ResponseRecorder {
	t.Helper()
	recorder := httptest.NewRecorder()
	h.ServeHTTP(recorder, httptest.NewRequest(method, "/f/"+token, nil))
	return recorder
}

func assertLinkHeaders(t *testing.T, rec *httptest.ResponseRecorder) {
	t.Helper()
	for name, want := range map[string]string{
		"Cache-Control":   "no-store",
		"Referrer-Policy": "no-referrer",
		"X-Robots-Tag":    "noindex",
	} {
		if got := rec.Header().Get(name); got != want {
			t.Fatalf("%s=%q, want %q", name, got, want)
		}
	}
}

func TestMadeLinkWorksThroughTheRealHandler(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	_, backend, handler, token := newTestLinkHandler(t, now)

	get := requestLink(t, handler, http.MethodGet, token)
	if get.Code != http.StatusFound {
		t.Fatalf("GET status=%d body=%q, want 302", get.Code, get.Body.String())
	}
	if got := get.Header().Get("Location"); got != backend.signURL {
		t.Fatalf("GET Location=%q, want the fake store URL", got)
	}
	if backend.signedSHA != backend.attachment.SHA256 {
		t.Fatalf("signed sha=%q", backend.signedSHA)
	}
	if want := attachments.FormatDisposition("attachment", backend.attachment.OriginalName); backend.disposition != want {
		t.Fatalf("disposition=%q, want %q", backend.disposition, want)
	}
	if backend.ttl != 10*time.Minute {
		t.Fatalf("first GET signed ttl=%s, want the full ten minutes", backend.ttl)
	}
	assertLinkHeaders(t, get)

	beforeRowReads := backend.attachmentCalls
	head := requestLink(t, handler, http.MethodHead, token)
	if head.Code != http.StatusOK {
		t.Fatalf("HEAD status=%d body=%q, want 200", head.Code, head.Body.String())
	}
	if got := head.Header().Get("Content-Type"); got != backend.attachment.MIME {
		t.Fatalf("HEAD Content-Type=%q, want %q", got, backend.attachment.MIME)
	}
	if got := head.Header().Get("Content-Length"); got != "12345" {
		t.Fatalf("HEAD Content-Length=%q, want the row size", got)
	}
	if head.Header().Get("Location") != "" {
		t.Fatalf("HEAD carried a redirect location %q", head.Header().Get("Location"))
	}
	if backend.attachmentCalls != beforeRowReads+1 {
		t.Fatalf("HEAD row reads=%d, want exactly one more", backend.attachmentCalls-beforeRowReads)
	}
	if backend.signCalls != 1 {
		t.Fatalf("HEAD signed the object store: signCalls=%d", backend.signCalls)
	}
	assertLinkHeaders(t, head)

	post := requestLink(t, handler, http.MethodPost, token)
	if post.Code != http.StatusMethodNotAllowed {
		t.Fatalf("POST status=%d, want 405", post.Code)
	}
	assertLinkHeaders(t, post)
}

func linkErrorCode(t *testing.T, rec *httptest.ResponseRecorder) string {
	t.Helper()
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("error body is not JSON: %q: %v", rec.Body.String(), err)
	}
	code, _ := body["error"].(string)
	return code
}

func TestEverySingleCharacterChangeIsFileLinkChanged(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	_, _, handler, token := newTestLinkHandler(t, now)
	changes := 0
	for position := range len(token) {
		for _, replacement := range alphabet {
			if byte(replacement) == token[position] {
				continue
			}
			changed := []byte(token)
			changed[position] = byte(replacement)
			rec := requestLink(t, handler, http.MethodGet, string(changed))
			if rec.Code != http.StatusNotFound || linkErrorCode(t, rec) != "file_link_changed" {
				t.Fatalf("position %d replacement %q: status=%d error=%q body=%q", position, replacement, rec.Code, linkErrorCode(t, rec), rec.Body.String())
			}
			if !strings.Contains(rec.Body.String(), "Copy the link again exactly.") {
				t.Fatalf("changed body lacks its sentence: %q", rec.Body.String())
			}
			changes++
		}
	}
	if changes != 496 {
		t.Fatalf("checked %d mutations, want 496", changes)
	}
}

func TestLinkExpiryBoundaryUsesTheInjectedClock(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	links := New("https://files.example.com", func() time.Time { return now })
	backend := &fakeLinkBackend{attachment: testAttachment(), signURL: "https://objects.example.test/signed/report?signature=secret-query"}
	short, ok, err := links.Create(backend.attachment.SHA256)
	if err != nil || !ok {
		t.Fatalf("create: ok=%v err=%v", ok, err)
	}
	token := tokenFromURL(t, short)
	mux := http.NewServeMux()
	mux.Handle("/f/{token}", links.Handler(backend))

	now = now.Add(TTL - time.Second)
	if rec := requestLink(t, mux, http.MethodGet, token); rec.Code != http.StatusFound {
		t.Fatalf("one second before expiry status=%d body=%q, want 302", rec.Code, rec.Body.String())
	}
	now = now.Add(time.Second)
	rec := requestLink(t, mux, http.MethodGet, token)
	if rec.Code != http.StatusNotFound || linkErrorCode(t, rec) != "file_link_expired" {
		t.Fatalf("at expiry status=%d error=%q body=%q", rec.Code, linkErrorCode(t, rec), rec.Body.String())
	}
	if !strings.Contains(rec.Body.String(), "Call attachment_get_url again.") {
		t.Fatalf("expired body lacks its sentence: %q", rec.Body.String())
	}
}

func TestReadLogEventByOutcome(t *testing.T) {
	start := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name        string
		method      string
		outcome     string
		event       string
		arrange     func(*fakeLinkBackend)
		changeToken bool
		expire      bool
	}{
		{name: "method not allowed", method: http.MethodPost, outcome: "method_not_allowed", event: "file_link.read"},
		{name: "changed", method: http.MethodGet, outcome: "changed", event: "file_link.read", changeToken: true},
		{name: "expired", method: http.MethodGet, outcome: "expired", event: "file_link.read", expire: true},
		{name: "not found", method: http.MethodGet, outcome: "not_found", event: "file_link.read", arrange: func(f *fakeLinkBackend) { f.attachmentErr = store.ErrAttachmentNotFound }},
		{name: "archived", method: http.MethodGet, outcome: "archived", event: "file_link.read", arrange: func(f *fakeLinkBackend) { f.archived = true }},
		{name: "attachments disabled", method: http.MethodGet, outcome: "attachments_disabled", event: "file_link.read_failed", arrange: func(f *fakeLinkBackend) { f.attachmentErr = attachments.ErrDisabled }},
		{name: "object store unavailable", method: http.MethodGet, outcome: "object_store_unavailable", event: "file_link.read_failed", arrange: func(f *fakeLinkBackend) { f.attachmentErr = attachments.ErrObjectStore }},
		{name: "internal error", method: http.MethodGet, outcome: "internal_error", event: "file_link.read_failed", arrange: func(f *fakeLinkBackend) { f.signErr = errors.New("signing failed") }},
		{name: "head", method: http.MethodHead, outcome: "head", event: "file_link.read"},
		{name: "redirect", method: http.MethodGet, outcome: "redirect", event: "file_link.read"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			now := start
			links := New("https://files.example.com", func() time.Time { return now })
			backend := &fakeLinkBackend{attachment: testAttachment(), signURL: "https://objects.example.test/signed/report?signature=secret-query"}
			short, ok, err := links.Create(backend.attachment.SHA256)
			if err != nil || !ok {
				t.Fatalf("create: ok=%v err=%v", ok, err)
			}
			token := tokenFromURL(t, short)
			mux := http.NewServeMux()
			mux.Handle("/f/{token}", links.Handler(backend))
			if tc.arrange != nil {
				tc.arrange(backend)
			}
			if tc.expire {
				now = start.Add(TTL)
			}
			presented := token
			if tc.changeToken {
				replacement := "0"
				if strings.HasPrefix(presented, "0") {
					replacement = "1"
				}
				presented = replacement + presented[1:]
			}

			var logs bytes.Buffer
			previous := log.Writer()
			log.SetOutput(&logs)
			rec := requestLink(t, mux, tc.method, presented)
			log.SetOutput(previous)

			line := logs.String()
			if strings.Count(line, "\n") != 1 {
				t.Fatalf("status=%d log has %d lines, want one: %q", rec.Code, strings.Count(line, "\n"), line)
			}
			for _, want := range []string{tc.event, "method=" + tc.method, "outcome=" + tc.outcome} {
				if !strings.Contains(line, want) {
					t.Errorf("status=%d log line %q omits %q", rec.Code, line, want)
				}
			}
			if tc.outcome != "method_not_allowed" && tc.outcome != "changed" && tc.outcome != "expired" && !strings.Contains(line, "sha256=0123456789ab") {
				t.Errorf("status=%d log line %q does not keep the twelve-character sha prefix", rec.Code, line)
			}
			for _, secret := range []string{token, presented, backend.signURL} {
				if strings.Contains(line, secret) {
					t.Errorf("log line leaks %q: %q", secret, line)
				}
			}
		})
	}
}

func TestArchivedAfterLinkIsRefusedWithoutSigning(t *testing.T) {
	now := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	_, backend, handler, token := newTestLinkHandler(t, now)
	backend.archived = true
	signsBefore := backend.signCalls
	rec := requestLink(t, handler, http.MethodGet, token)
	if rec.Code != http.StatusGone || linkErrorCode(t, rec) != "attachment_archived" {
		t.Fatalf("archived GET status=%d error=%q body=%q", rec.Code, linkErrorCode(t, rec), rec.Body.String())
	}
	if backend.signCalls != signsBefore {
		t.Fatalf("archived attachment was signed: signCalls=%d", backend.signCalls)
	}
	var body map[string]any
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatalf("archived body is not JSON: %v", err)
	}
	if len(body) != 1 || body["error"] != "attachment_archived" {
		t.Fatalf("archived /f body=%q, want only the error code", rec.Body.String())
	}
}

func TestGetSignsOnlyForTheSecondsLeftOnTheShortLink(t *testing.T) {
	start := time.Date(2027, 1, 1, 12, 0, 0, 0, time.UTC)
	now := start
	links := New("https://files.example.com", func() time.Time { return now })
	backend := &fakeLinkBackend{attachment: testAttachment(), signURL: "https://objects.example.test/signed/report?signature=secret-query"}
	short, ok, err := links.Create(backend.attachment.SHA256)
	if err != nil || !ok {
		t.Fatalf("create: ok=%v err=%v", ok, err)
	}
	token := tokenFromURL(t, short)
	mux := http.NewServeMux()
	mux.Handle("/f/{token}", links.Handler(backend))

	for _, tc := range []struct {
		after time.Duration
		want  time.Duration
	}{
		{after: time.Second, want: 599 * time.Second},
		{after: 5 * time.Minute, want: 300 * time.Second},
		{after: 9*time.Minute + 59*time.Second, want: time.Second},
	} {
		now = start.Add(tc.after)
		before := backend.signCalls
		rec := requestLink(t, mux, http.MethodGet, token)
		if rec.Code != http.StatusFound {
			t.Fatalf("GET after %s status=%d body=%q, want 302", tc.after, rec.Code, rec.Body.String())
		}
		if backend.signCalls != before+1 || backend.ttl != tc.want {
			t.Fatalf("GET after %s signed calls=%d ttl=%s, want one call for %s", tc.after, backend.signCalls, backend.ttl, tc.want)
		}
	}

	now = start.Add(9*time.Minute + 59*time.Second + 500*time.Millisecond)
	before := backend.signCalls
	rec := requestLink(t, mux, http.MethodGet, token)
	if rec.Code != http.StatusNotFound || linkErrorCode(t, rec) != "file_link_expired" {
		t.Fatalf("under one second left status=%d error=%q body=%q, want file_link_expired", rec.Code, linkErrorCode(t, rec), rec.Body.String())
	}
	if backend.signCalls != before {
		t.Fatalf("under one second left signed the object store: signCalls=%d", backend.signCalls)
	}
}
