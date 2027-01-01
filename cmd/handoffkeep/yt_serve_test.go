package main

import (
	"bytes"
	"context"
	"log"
	"os"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/mgh3326/handoffkeep/internal/store"
	"github.com/mgh3326/handoffkeep/internal/testdb"
)

// Fake credentials: nothing here reaches a network, and the tests assert that
// neither value appears in a log line.
const (
	serveTestURL = "https://serve-tenant.example.test"
	serveTestKey = "fake-serve-bot-key"
)

// serveEnv clears every variable serve's YouTrack wiring reads, then sets the
// credentials and the search selector.
func serveEnv(t *testing.T, url, key, search string) {
	t.Helper()
	for _, name := range []string{"HANDOFFKEEP_YT_COMMENTS_MODE", "HANDOFFKEEP_SEARCH_BACKEND", "HANDOFFKEEP_SEARCH_YOUTRACK_TIMEOUT"} {
		t.Setenv(name, "")
	}
	t.Setenv("YOUTRACK_URL", url)
	t.Setenv("YOUTRACK_BOT_API_KEY", key)
	t.Setenv("HANDOFFKEEP_SEARCH_BACKEND", search)
}

// captureStdLog sends the standard logger to a buffer for the rest of t.
func captureStdLog(t *testing.T) *bytes.Buffer {
	t.Helper()
	var buf bytes.Buffer
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(os.Stderr) })
	return &buf
}

// The YouTrack search half needs HANDOFFKEEP_SEARCH_BACKEND=youtrack and both
// credentials; without them the selector is ignored with one log line.
func TestSearchBackendYouTrackNeedsCredentials(t *testing.T) {
	const ignored = "search.backend youtrack ignored reason=youtrack_credentials_unset"
	serveEnv(t, serveTestURL, serveTestKey, "youtrack")
	buf := captureStdLog(t)
	yt, err := serveYouTrackFromEnv(nil)
	if err != nil {
		t.Fatal(err)
	}
	if yt.search == nil || yt.searchBackend != "youtrack" {
		t.Errorf("configured: search service %v backend %q, want a service and youtrack", yt.search != nil, yt.searchBackend)
	}
	if strings.Contains(buf.String(), "search.backend") {
		t.Errorf("configured search logged %q", buf.String())
	}

	serveEnv(t, "", "", "youtrack")
	buf = captureStdLog(t)
	yt, err = serveYouTrackFromEnv(nil)
	if err != nil {
		t.Fatal(err)
	}
	if yt.search != nil || yt.searchBackend != "" {
		t.Errorf("no credentials: search service %v backend %q, want nil and empty", yt.search != nil, yt.searchBackend)
	}
	if n := strings.Count(buf.String(), ignored); n != 1 {
		t.Errorf("%d %q lines, want 1: %q", n, ignored, buf.String())
	}
	if strings.Contains(buf.String(), serveTestKey) {
		t.Errorf("log carries the key: %q", buf.String())
	}
}

// The postgres selector builds no YouTrack service and logs nothing.
func TestSearchBackendPostgresBuildsNoService(t *testing.T) {
	serveEnv(t, serveTestURL, serveTestKey, "")
	buf := captureStdLog(t)
	yt, err := serveYouTrackFromEnv(nil)
	if err != nil {
		t.Fatal(err)
	}
	if yt.search != nil || yt.searchBackend != "" {
		t.Errorf("postgres selector: search service %v backend %q", yt.search != nil, yt.searchBackend)
	}
	if strings.Contains(buf.String(), "search.backend") {
		t.Errorf("postgres selector logged %q", buf.String())
	}
}

// The b1a comment worker reads its own credentials: serve starts it without a
// YouTrack search service.
// The zero store is enough: building the worker touches no database.
func TestYTCommentsCanaryStartsWithoutYouTrackSearch(t *testing.T) {
	serveEnv(t, serveTestURL, serveTestKey, "")
	t.Setenv("HANDOFFKEEP_YT_COMMENTS_MODE", "canary")
	if w, err := ytCommentsWorkerFromEnv(&store.Store{}); err != nil || w == nil {
		t.Fatalf("comment worker: %v err %v, want a worker", w, err)
	}
	yt, err := serveYouTrackFromEnv(&store.Store{})
	if err != nil {
		t.Fatal(err)
	}
	if yt.search != nil {
		t.Error("serve built a search service without the youtrack selector")
	}
	if yt.comments == nil {
		t.Error("serve dropped the comment worker")
	}
}

// The refusal line appears for authority youtrack with the comments mode off,
// and for no other pair of authority and mode.
func TestYTCommentsRefusedLine(t *testing.T) {
	cases := []struct {
		name      string
		authority store.YTAuthoritySide
		mode      store.YTCommentsMode
		want      bool
	}{
		{"youtrack with mode off", store.YTAuthorityYouTrack, store.YTCommentsOff, true},
		{"hk with mode off", store.YTAuthorityHK, store.YTCommentsOff, false},
		{"youtrack with mode on", store.YTAuthorityYouTrack, store.YTCommentsOn, false},
	}
	for _, c := range cases {
		line := ytCommentsRefusedLine(c.authority, c.mode)
		if got := line != ""; got != c.want {
			t.Errorf("%s: line %q, want a line %v", c.name, line, c.want)
		}
		if c.want && (!strings.HasPrefix(line, "yt.comments_refused ") || !strings.Contains(line, "HANDOFFKEEP_YT_COMMENTS_MODE") || !strings.Contains(line, "comments authority is youtrack")) {
			t.Errorf("%s: line %q does not name the two settings", c.name, line)
		}
	}
}

// Without a store (serve's tests start with none) the check reads nothing and
// logs nothing.
func TestLogYTCommentsRefusedWithoutStore(t *testing.T) {
	serveEnv(t, "", "", "")
	buf := captureStdLog(t)
	logYTCommentsRefused(nil)
	if buf.Len() != 0 {
		t.Errorf("logged %q with no store", buf.String())
	}
}

// The authority read: with the comments mode off, the line is logged when the
// comments authority is youtrack and not when it is hk. Needs PostgreSQL (CI).
func TestLogYTCommentsRefusedReadsAuthority(t *testing.T) {
	ctx := context.Background()
	_, dbURL := testdb.Schema(t, "yt_comments_refused")
	st, err := store.Open(ctx, dbURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	pool, err := pgxpool.New(ctx, dbURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	serveEnv(t, "", "", "")
	setAuthority := func(side string) {
		t.Helper()
		if _, err := pool.Exec(ctx, `INSERT INTO yt_authority(kind, authority) VALUES ('comments', $1)
			ON CONFLICT (kind) DO UPDATE SET authority = $1`, side); err != nil {
			t.Fatal(err)
		}
	}
	const line = "yt.comments_refused authority=youtrack comments_mode=off"

	setAuthority("youtrack")
	buf := captureStdLog(t)
	logYTCommentsRefused(st)
	if n := strings.Count(buf.String(), line); n != 1 {
		t.Errorf("youtrack authority: %d refusal lines, want 1: %q", n, buf.String())
	}

	setAuthority("hk")
	buf = captureStdLog(t)
	logYTCommentsRefused(st)
	if buf.Len() != 0 {
		t.Errorf("hk authority logged %q", buf.String())
	}
}

// A failed authority read never stops serve: with the store closed the read
// fails, and the line logged is yt.comments_refused_failed. Needs PostgreSQL (CI).
func TestLogYTCommentsRefusedFailureDoesNotStopServe(t *testing.T) {
	_, dbURL := testdb.Schema(t, "yt_comments_refused_failed")
	st, err := store.Open(context.Background(), dbURL)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	serveEnv(t, "", "", "")
	buf := captureStdLog(t)
	logYTCommentsRefused(st)
	if !strings.Contains(buf.String(), "yt.comments_refused_failed") {
		t.Errorf("closed store: log %q, want yt.comments_refused_failed", buf.String())
	}
	if strings.Contains(buf.String(), "yt.comments_refused authority=") {
		t.Errorf("closed store logged the refusal line: %q", buf.String())
	}
}
