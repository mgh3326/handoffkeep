package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mgh3326/handoffkeep/internal/store"
)

type fakePlayroomStore struct {
	mu          sync.Mutex
	cursor      string
	cursorErr   error
	setErr      error
	ingestErrID string
	outcomes    map[string]string
	ingests     int
	setCalls    []string
	notifyCalls int
	notices     []store.PlayroomNoteNotice
	notifyErr   error
	readCalls   int
	retry       store.PlayroomRetry
	retryErr    error
	retryCalls  int
}

func (f *fakePlayroomStore) PlayroomCursor(_ context.Context, origin string) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.readCalls++
	if f.cursorErr != nil {
		return "", f.cursorErr
	}
	return f.cursor, nil
}

func (f *fakePlayroomStore) SetPlayroomCursor(_ context.Context, origin, cursor string, now time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.setErr != nil {
		return f.setErr
	}
	f.setCalls = append(f.setCalls, cursor)
	f.cursor = cursor
	return nil
}

func (f *fakePlayroomStore) IngestPlayroomNote(_ context.Context, raw []byte, now time.Time) (string, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.ingests++
	var fields map[string]json.RawMessage
	_ = json.Unmarshal(raw, &fields)
	var id string
	if r, ok := fields["id"]; ok {
		_ = json.Unmarshal(r, &id)
	}
	if id != "" && id == f.ingestErrID {
		return "", errors.New("simulated database failure")
	}
	if outcome, ok := f.outcomes[id]; ok {
		return outcome, nil
	}
	return store.PlayroomOutcomeCommented, nil
}

func (f *fakePlayroomStore) NotifyPlayroomNotes(_ context.Context, now time.Time) ([]store.PlayroomNoteNotice, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.notifyCalls++
	if f.notifyErr != nil {
		return nil, f.notifyErr
	}
	return f.notices, nil
}

func (f *fakePlayroomStore) RetryPlayroomNotes(_ context.Context, _ time.Time, now func() time.Time) (store.PlayroomRetry, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.retryCalls++
	_ = now()
	return f.retry, f.retryErr
}

func (f *fakePlayroomStore) state() (cursor string, setCalls []string, ingests int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.cursor, append([]string(nil), f.setCalls...), f.ingests
}

func captureLogs(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	old := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(old) })
	return &buf
}

func playroomTestNote(t *testing.T, id string, task any, page, text string, at time.Time) json.RawMessage {
	t.Helper()
	m := map[string]any{
		"id": id, "task": task, "page": page, "item": 1,
		"where": nil, "text": text, "choice": "fix",
		"at": at.UTC().Format(time.RFC3339Nano),
	}
	b, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	return b
}

func playroomTestServer(t *testing.T, handler http.HandlerFunc) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(handler)
	t.Cleanup(srv.Close)
	return srv
}

func TestPlayroomNotesWorkerPagingAndHeader(t *testing.T) {
	logs := captureLogs(t)
	const key = "key-PAGING-" + "0123456789"
	at := time.Date(2026, 12, 31, 1, 0, 0, 0, time.UTC)
	var requests int
	var mu sync.Mutex
	var afterValues []string
	srv := playroomTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		mu.Lock()
		requests++
		mu.Unlock()
		if r.Method != http.MethodGet || r.URL.Path != "/notes" {
			t.Errorf("request %s %s", r.Method, r.URL.Path)
		}
		if got := r.Header.Get("Authorization"); got != "Bearer "+key {
			t.Errorf("Authorization=%q", got)
		}
		after := r.URL.Query().Get("after")
		hasAfter := r.URL.Query().Has("after")
		mu.Lock()
		afterValues = append(afterValues, after)
		mu.Unlock()
		var lo, hi int
		var next string
		switch {
		case !hasAfter:
			lo, hi, next = 1, 100, "100"
		case after == "100":
			lo, hi, next = 101, 200, "200"
		case after == "200":
			lo, hi, next = 201, 250, "250"
		case after == "250":
			lo, hi, next = 0, 0, "250"
		default:
			t.Errorf("unexpected after=%q", after)
			w.WriteHeader(http.StatusBadRequest)
			return
		}
		notes := make([]json.RawMessage, 0, hi-lo+1)
		for i := lo; hi > 0 && i <= hi; i++ {
			notes = append(notes, playroomTestNote(t, "note-"+strconv.Itoa(i), int64(i), "pagePAGING0123456789ab", "text", at))
		}
		body, _ := json.Marshal(map[string]any{"notes": notes, "next": next, "unknown": true})
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write(body)
	})
	fake := &fakePlayroomStore{}
	w := &playroomNotesWorker{store: fake, origin: srv.URL, key: key}
	w.pass(t.Context())
	if fake.ingests != 250 {
		t.Fatalf("ingests=%d, want 250", fake.ingests)
	}
	cursor, setCalls, _ := fake.state()
	if cursor != "250" || len(setCalls) != 4 || setCalls[0] != "100" || setCalls[1] != "200" || setCalls[2] != "250" || setCalls[3] != "250" {
		t.Fatalf("cursor=%q setCalls=%v", cursor, setCalls)
	}
	if requests != 4 {
		t.Fatalf("requests=%d want 4", requests)
	}
	mu.Lock()
	firstAfter := afterValues[0]
	mu.Unlock()
	if firstAfter != "" {
		t.Fatalf("first request sent after=%q, want none", firstAfter)
	}
	line := logs.String()
	for _, want := range []string{"playroom_notes.pass received=250 pages=4 commented=250", "notices=0"} {
		if !strings.Contains(line, want) {
			t.Fatalf("log %q lacks %q", line, want)
		}
	}
}

func TestPlayroomNotesEmptyAnswerWithSameCursor(t *testing.T) {
	logs := captureLogs(t)
	at := time.Date(2026, 12, 31, 1, 0, 0, 0, time.UTC)
	_ = at
	srv := playroomTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{"notes":[],"next":"0"}`))
	})
	fake := &fakePlayroomStore{}
	w := &playroomNotesWorker{store: fake, origin: srv.URL, key: "k"}
	w.pass(t.Context())
	cursor, _, ingests := fake.state()
	if cursor != "0" || ingests != 0 {
		t.Fatalf("cursor=%q ingests=%d", cursor, ingests)
	}
	if logs.Len() != 0 {
		t.Fatalf("empty pass logged %q", logs.String())
	}
}

func TestPlayroomNotesFetchFailuresKeepCursor(t *testing.T) {
	at := time.Date(2026, 12, 31, 1, 0, 0, 0, time.UTC)
	note := playroomTestNote(t, "n1", int64(1), "page0123456789abcdef", "text", at)
	one := string(note)
	cases := []struct {
		name   string
		cursor string
		status int
		body   string
		reason string
	}{
		{"status", "10", http.StatusInternalServerError, `{"notes":[],"next":"10"}`, "status"},
		{"invalid json", "10", http.StatusOK, `{`, "invalid_json"},
		{"missing notes", "10", http.StatusOK, `{"next":"10"}`, "invalid_json"},
		{"next not digits", "10", http.StatusOK, `{"notes":[],"next":"12a"}`, "invalid_next"},
		{"next empty", "10", http.StatusOK, `{"notes":[],"next":""}`, "invalid_next"},
		{"next lower", "10", http.StatusOK, `{"notes":[],"next":"9"}`, "next_regressed"},
		{"next stuck with notes", "10", http.StatusOK, `{"notes":[` + one + `],"next":"10"}`, "next_stuck"},
		{"next stuck from start", "", http.StatusOK, `{"notes":[` + one + `],"next":"0"}`, "next_stuck"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureLogs(t)
			srv := playroomTestServer(t, func(w http.ResponseWriter, r *http.Request) {
				w.WriteHeader(tc.status)
				_, _ = w.Write([]byte(tc.body))
			})
			fake := &fakePlayroomStore{cursor: tc.cursor}
			w := &playroomNotesWorker{store: fake, origin: srv.URL, key: "key-FAILURE"}
			w.pass(t.Context())
			cursor, setCalls, ingests := fake.state()
			if cursor != tc.cursor || len(setCalls) != 0 {
				t.Fatalf("cursor=%q setCalls=%v, want unchanged %q", cursor, setCalls, tc.cursor)
			}
			if tc.reason == "next_stuck" && ingests != 0 {
				t.Fatalf("stuck page ingested %d notes", ingests)
			}
			if !strings.Contains(logs.String(), "playroom_notes.pass_failed reason="+tc.reason) {
				t.Fatalf("log=%q lacks reason %q", logs.String(), tc.reason)
			}
		})
	}
}

func TestPlayroomNotesNoRedirectFollowed(t *testing.T) {
	logs := captureLogs(t)
	var targetHits int
	target := playroomTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		targetHits++
		_, _ = w.Write([]byte(`{"notes":[],"next":"7"}`))
	})
	first := playroomTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		http.Redirect(w, r, target.URL+"/notes", http.StatusFound)
	})
	fake := &fakePlayroomStore{cursor: "7"}
	w := &playroomNotesWorker{store: fake, origin: first.URL, key: "key-REDIRECT"}
	w.pass(t.Context())
	cursor, setCalls, _ := fake.state()
	if targetHits != 0 || cursor != "7" || len(setCalls) != 0 {
		t.Fatalf("redirect target hits=%d cursor=%q setCalls=%v", targetHits, cursor, setCalls)
	}
	if !strings.Contains(logs.String(), "playroom_notes.pass_failed reason=status") {
		t.Fatalf("log=%q", logs.String())
	}
}

func TestPlayroomNotesBodyCap(t *testing.T) {
	logs := captureLogs(t)
	big := `{"notes":[],"next":"3","pad":"` + strings.Repeat("x", playroomNotesBodyMax) + `"}`
	srv := playroomTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(big))
	})
	fake := &fakePlayroomStore{cursor: "3"}
	w := &playroomNotesWorker{store: fake, origin: srv.URL, key: "key-CAP"}
	w.pass(t.Context())
	cursor, setCalls, _ := fake.state()
	if cursor != "3" || len(setCalls) != 0 {
		t.Fatalf("cursor=%q setCalls=%v", cursor, setCalls)
	}
	if !strings.Contains(logs.String(), "playroom_notes.pass_failed reason=body_too_large") {
		t.Fatalf("log=%q", logs.String())
	}
}

func TestPlayroomNotesIngestAndCursorFailuresKeepCursor(t *testing.T) {
	at := time.Date(2026, 12, 31, 1, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name   string
		setup  func(*fakePlayroomStore)
		reason string
	}{
		{"ingest failure", func(f *fakePlayroomStore) { f.ingestErrID = "n2" }, "db"},
		{"cursor write failure", func(f *fakePlayroomStore) { f.setErr = errors.New("no cursor") }, "cursor_write"},
		{"cursor read failure", func(f *fakePlayroomStore) { f.cursorErr = errors.New("no cursor") }, "cursor_read"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureLogs(t)
			notes := []json.RawMessage{
				playroomTestNote(t, "n1", int64(1), "page0123456789abcdef", "first", at),
				playroomTestNote(t, "n2", int64(1), "page0123456789abcdef", "second", at),
			}
			srv := playroomTestServer(t, func(w http.ResponseWriter, r *http.Request) {
				body, _ := json.Marshal(map[string]any{"notes": notes, "next": "2"})
				_, _ = w.Write(body)
			})
			fake := &fakePlayroomStore{cursor: "1"}
			tc.setup(fake)
			w := &playroomNotesWorker{store: fake, origin: srv.URL, key: "key-DB"}
			w.pass(t.Context())
			cursor, setCalls, _ := fake.state()
			if cursor != "1" || (tc.reason != "cursor_write" && len(setCalls) != 0) || (tc.reason == "cursor_write" && len(setCalls) != 0) {
				t.Fatalf("cursor=%q setCalls=%v", cursor, setCalls)
			}
			if !strings.Contains(logs.String(), "playroom_notes.pass_failed reason="+tc.reason) {
				t.Fatalf("log=%q lacks %q", logs.String(), tc.reason)
			}
		})
	}
}

func TestPlayroomNotesConfig(t *testing.T) {
	t.Setenv("HANDOFFKEEP_PLAYROOM_ORIGIN", "")
	t.Setenv("HANDOFFKEEP_PLAYROOM_NOTES_KEY", "")
	fake := &fakePlayroomStore{}
	// Both unset: no worker, no store call, so no lock is started.
	w, err := playroomNotesFromEnv(fake)
	if w != nil || err != nil {
		t.Fatalf("both unset: worker=%+v err=%v", w, err)
	}
	if fake.readCalls != 0 {
		t.Fatalf("disabled worker touched the store")
	}
	const key = "playroom-SECRET-key-marker-xyz"
	t.Setenv("HANDOFFKEEP_PLAYROOM_NOTES_KEY", key)
	if w, err := playroomNotesFromEnv(fake); w != nil || err == nil || !strings.Contains(err.Error(), "HANDOFFKEEP_PLAYROOM_ORIGIN") || strings.Contains(err.Error(), key) {
		t.Fatalf("key only: worker=%+v err=%v", w, err)
	}
	t.Setenv("HANDOFFKEEP_PLAYROOM_NOTES_KEY", "")
	t.Setenv("HANDOFFKEEP_PLAYROOM_ORIGIN", "https://playroom.example")
	if w, err := playroomNotesFromEnv(fake); w != nil || err == nil || !strings.Contains(err.Error(), "HANDOFFKEEP_PLAYROOM_NOTES_KEY") {
		t.Fatalf("origin only: worker=%+v err=%v", w, err)
	}
	t.Setenv("HANDOFFKEEP_PLAYROOM_NOTES_KEY", key)
	for _, bad := range []string{
		"http://playroom.example",
		"playroom.example",
		"https://playroom.example/",
		"https://playroom.example/notes",
		"https://playroom.example?after=1",
		"https://playroom.example#fragment",
		"https://user:pw@playroom.example",
		"https:playroom.example",
		"https://",
	} {
		t.Setenv("HANDOFFKEEP_PLAYROOM_ORIGIN", bad)
		w, err := playroomNotesFromEnv(fake)
		if w != nil || err == nil || !strings.Contains(err.Error(), "HANDOFFKEEP_PLAYROOM_ORIGIN") || strings.Contains(err.Error(), key) || strings.Contains(err.Error(), bad) {
			t.Fatalf("bad origin %q: worker=%+v err=%v", bad, w, err)
		}
	}
	for _, good := range []string{"https://playroom.example", " https://playroom.example:8443 "} {
		t.Setenv("HANDOFFKEEP_PLAYROOM_ORIGIN", good)
		w, err := playroomNotesFromEnv(fake)
		if w == nil || err != nil || w.origin != strings.TrimSpace(good) || w.key != key {
			t.Fatalf("good origin %q: worker=%+v err=%v", good, w, err)
		}
	}
}

func TestPlayroomNotesLeakInLogsAndErrors(t *testing.T) {
	logs := captureLogs(t)
	const keyMarker = "KEYMARKER" + "0123456789" + "abcdef"
	const pageMarker = "PAGEMARKER0123456789abcd"
	const textMarker = "TEXTMARKER0123456789abcd"
	at := time.Date(2026, 12, 31, 1, 0, 0, 0, time.UTC)
	srv := playroomTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		note := playroomTestNote(t, "leak-1", int64(1), pageMarker, textMarker, at)
		body, _ := json.Marshal(map[string]any{"notes": []json.RawMessage{note}, "next": "1"})
		_, _ = w.Write(body)
	})
	fake := &fakePlayroomStore{outcomes: map[string]string{"leak-1": store.PlayroomOutcomeSecret}}
	w := &playroomNotesWorker{store: fake, origin: srv.URL, key: "Bearer " + keyMarker}
	w.pass(t.Context())
	if !strings.Contains(logs.String(), "playroom_notes.pass") {
		t.Fatalf("pass did not log: %q", logs.String())
	}
	for _, marker := range []string{keyMarker, pageMarker, textMarker} {
		if strings.Contains(logs.String(), marker) {
			t.Fatalf("log holds marker %q: %q", marker, logs.String())
		}
	}
	// Config errors hold neither the key nor the origin value.
	t.Setenv("HANDOFFKEEP_PLAYROOM_ORIGIN", "not an origin "+pageMarker)
	t.Setenv("HANDOFFKEEP_PLAYROOM_NOTES_KEY", keyMarker)
	_, err := playroomNotesFromEnv(fake)
	if err == nil || strings.Contains(err.Error(), keyMarker) || strings.Contains(err.Error(), pageMarker) {
		t.Fatalf("config error=%v", err)
	}
	// A fetch failure carrying markers in a body logs only its fixed reason.
	fail := playroomTestServer(t, func(w http.ResponseWriter, r *http.Request) {
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte("bad " + keyMarker + pageMarker + textMarker))
	})
	logs.Reset()
	w2 := &playroomNotesWorker{store: &fakePlayroomStore{}, origin: fail.URL, key: keyMarker}
	w2.pass(t.Context())
	for _, marker := range []string{keyMarker, pageMarker, textMarker} {
		if strings.Contains(logs.String(), marker) {
			t.Fatalf("failure log holds marker %q: %q", marker, logs.String())
		}
	}
}

func TestPlayroomNotesRetryBeforeFetchNeverStopsThePass(t *testing.T) {
	at := time.Date(2026, 12, 31, 1, 0, 0, 0, time.UTC)
	for _, tc := range []struct {
		name string
		fake *fakePlayroomStore
		line string
	}{
		{"nothing failed", &fakePlayroomStore{retry: store.PlayroomRetry{Waiting: 3}}, ""},
		{"tries failed", &fakePlayroomStore{retry: store.PlayroomRetry{Waiting: 3, Failed: 2}},
			"playroom_notes.retry_failed reason=try commented=0 waiting=3 unsendable=0 secret=0 task_not_found=0 failed=2"},
		{"retry failed", &fakePlayroomStore{retryErr: errors.New("RETRY-ERROR-TEXT")},
			"playroom_notes.retry_failed reason=db commented=0 waiting=0 unsendable=0 secret=0 task_not_found=0 failed=0"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			logs := captureLogs(t)
			var retriedBeforeFetch []int
			srv := playroomTestServer(t, func(w http.ResponseWriter, r *http.Request) {
				tc.fake.mu.Lock()
				retriedBeforeFetch = append(retriedBeforeFetch, tc.fake.retryCalls)
				tc.fake.mu.Unlock()
				if r.URL.Query().Get("after") == "2" {
					_, _ = w.Write([]byte(`{"notes":[],"next":"2"}`))
					return
				}
				note := playroomTestNote(t, "fresh", int64(1), "page0123456789abcdef", "text", at)
				body, _ := json.Marshal(map[string]any{"notes": []json.RawMessage{note}, "next": "2"})
				_, _ = w.Write(body)
			})
			tc.fake.cursor = "1"
			tc.fake.outcomes = map[string]string{"fresh": store.PlayroomOutcomeWaiting}
			w := &playroomNotesWorker{store: tc.fake, origin: srv.URL, key: "key-RETRY"}
			w.pass(t.Context())
			cursor, _, ingests := tc.fake.state()
			if cursor != "2" || ingests != 1 || len(retriedBeforeFetch) != 2 || retriedBeforeFetch[0] != 1 {
				t.Fatalf("cursor=%q ingests=%d retries before fetch=%v", cursor, ingests, retriedBeforeFetch)
			}
			out := logs.String()
			if !strings.Contains(out, "playroom_notes.pass received=1 pages=2 commented=0 waiting=1") {
				t.Fatalf("log=%q", out)
			}
			want := 0
			if tc.line != "" {
				want = 1
			}
			if strings.Count(out, "playroom_notes.retry_failed") != want || !strings.Contains(out, tc.line) || strings.Contains(out, "RETRY-ERROR-TEXT") {
				t.Fatalf("log=%q, want %d retry line %q", out, want, tc.line)
			}
		})
	}
}
