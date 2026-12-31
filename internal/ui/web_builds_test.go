package ui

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
	"testing"
	"time"

	"github.com/mgh3326/handoffkeep/internal/cfaccess"
	"github.com/mgh3326/handoffkeep/internal/store"
	"github.com/mgh3326/handoffkeep/internal/testdb"
)

// The made-up address every web build test uses. No answer, page or log line
// may carry its secret part.
const webBuildTestAddress = "https://made-up-game.example.com/play/marker-7f3a9c"

func TestWebBuildRoutesRefuseServicePrincipals(t *testing.T) {
	h := &Handler{}
	svc := cfaccess.Identity{ServiceName: "svc"}
	for _, path := range []string{"/ui/api/web-builds", "/ui/api/web-builds?game=made-up-game"} {
		rec := httptest.NewRecorder()
		h.serveAPI(rec, httptest.NewRequest(http.MethodGet, path, nil), svc)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s for a service identity: status=%d, want 403", path, rec.Code)
		}
	}
	rec := httptest.NewRecorder()
	h.webBuildOpen(rec, httptest.NewRequest(http.MethodGet, "/ui/web-builds/1/open", nil), svc, "1/open")
	if rec.Code != http.StatusForbidden {
		t.Fatalf("open for a service identity: status=%d, want 403", rec.Code)
	}
}

func TestWebBuildOpenNotFoundForMalformedIDs(t *testing.T) {
	h := &Handler{}
	for _, raw := range []string{"x/open", "0/open", "1234567890123456/open", "1", "1/open/extra", "/open", "1/close"} {
		rec := httptest.NewRecorder()
		h.webBuildOpen(rec, httptest.NewRequest(http.MethodGet, "/ui/web-builds/"+raw, nil), operator, raw)
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%q: status=%d, want 404", raw, rec.Code)
		}
	}
}

func TestWebBuildOpenOutcomeChecksDownThenNoAddressThenExpired(t *testing.T) {
	past := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		b    store.WebBuild
		want webBuildOpenOutcome
	}{
		{"open with an expiry ahead", store.WebBuild{HasAddress: true, Address: webBuildTestAddress, State: store.WebBuildStateFirst}, webBuildOpenRedirect},
		{"open with no expiry", store.WebBuild{HasAddress: true, Address: webBuildTestAddress, State: "done"}, webBuildOpenRedirect},
		{"expired", store.WebBuild{HasAddress: true, Address: webBuildTestAddress, Expired: true, ExpiresAt: &past, State: "your_turn"}, webBuildOpenGoneExpired},
		{"down", store.WebBuild{HasAddress: true, Address: webBuildTestAddress, State: store.WebBuildStateDown}, webBuildOpenGoneDown},
		{"down with no address", store.WebBuild{HasAddress: false, State: store.WebBuildStateDown}, webBuildOpenGoneDown},
		{"no address", store.WebBuild{HasAddress: false, State: "done"}, webBuildOpenGoneNoAddress},
		{"no address and expired", store.WebBuild{HasAddress: false, Expired: true, ExpiresAt: &past, State: "done"}, webBuildOpenGoneNoAddress},
		{"down and expired", store.WebBuild{HasAddress: true, Address: webBuildTestAddress, Expired: true, ExpiresAt: &past, State: store.WebBuildStateDown}, webBuildOpenGoneDown},
	}
	for _, c := range cases {
		if got := webBuildOpenDecision(c.b); got != c.want {
			t.Fatalf("%s: outcome=%d, want %d", c.name, got, c.want)
		}
	}
}

func TestWebBuildOpenAnswers303WithTheAddressAndNoBody(t *testing.T) {
	rec := httptest.NewRecorder()
	writeWebBuildOpen(rec, store.WebBuild{HasAddress: true, Address: webBuildTestAddress, State: "done"})
	if rec.Code != http.StatusSeeOther {
		t.Fatalf("status=%d, want 303", rec.Code)
	}
	if got := rec.Header().Get("Location"); got != webBuildTestAddress {
		t.Fatalf("Location=%q, want the exact address", got)
	}
	if got := rec.Header().Get("Referrer-Policy"); got != "no-referrer" {
		t.Fatalf("Referrer-Policy=%q, want no-referrer", got)
	}
	if got := rec.Header().Get("Cache-Control"); got != "no-store" {
		t.Fatalf("Cache-Control=%q, want no-store", got)
	}
	if rec.Body.Len() != 0 {
		t.Fatalf("303 carries a body: %q", rec.Body.String())
	}
}

func TestWebBuildGonePagesSayWhichAndHoldNoAddress(t *testing.T) {
	past := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	cases := []struct {
		name string
		b    store.WebBuild
		text string
	}{
		{"down", store.WebBuild{State: store.WebBuildStateDown}, "내려간 웹 빌드입니다"},
		{"no address", store.WebBuild{HasAddress: false, State: "done"}, "주소가 없는 웹 빌드입니다"},
		{"expired", store.WebBuild{HasAddress: true, Address: webBuildTestAddress, Expired: true, ExpiresAt: &past, State: "done"}, "기한이 지난 웹 빌드입니다"},
	}
	others := []string{"내려간 웹 빌드입니다", "주소가 없는 웹 빌드입니다", "기한이 지난 웹 빌드입니다"}
	for _, c := range cases {
		rec := httptest.NewRecorder()
		writeWebBuildOpen(rec, c.b)
		if rec.Code != http.StatusGone {
			t.Fatalf("%s: status=%d, want 410", c.name, rec.Code)
		}
		body := rec.Body.String()
		if !strings.Contains(body, c.text) {
			t.Fatalf("%s: body lacks %q", c.name, c.text)
		}
		for _, other := range others {
			if other != c.text && strings.Contains(body, other) {
				t.Fatalf("%s: body carries the words of another page: %q", c.name, other)
			}
		}
		if strings.Contains(body, "https://") || strings.Contains(body, "marker-7f3a9c") {
			t.Fatalf("%s: 410 page carries an address", c.name)
		}
		if rec.Header().Get("Location") != "" || rec.Header().Get("Cache-Control") != "no-store" {
			t.Fatalf("%s: headers Location=%q Cache-Control=%q", c.name, rec.Header().Get("Location"), rec.Header().Get("Cache-Control"))
		}
	}
}

func TestWebBuildRoutePatternsHoldNoID(t *testing.T) {
	cases := map[string]string{
		"/ui/web-builds":           "/ui/web-builds",
		"/ui/api/web-builds":       "/ui/api/web-builds",
		"/ui/web-builds/12/open":   "/ui/web-builds/{id}/open",
		"/ui/web-builds/made/open": "/ui/web-builds/{id}/open",
	}
	for path, want := range cases {
		if got := routePattern(path); got != want {
			t.Fatalf("routePattern(%q)=%q, want %q", path, got, want)
		}
	}
}

// webBuildFixture is a register in a throwaway schema. Tests that read or write
// it need PostgreSQL (CI); without a database they skip.
func webBuildFixture(t *testing.T) (*Handler, *store.Store) {
	t.Helper()
	_, dbURL := testdb.Schema(t, "ui_web_builds")
	st, err := store.Open(context.Background(), dbURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	if _, err := st.AddTaskProject(context.Background(), webBuildTestProject, "tester"); err != nil {
		t.Fatal(err)
	}
	return &Handler{store: st}, st
}

const webBuildTestProject = "web-build-register"

func TestWebBuildRowsCarryTheCommitPage(t *testing.T) {
	rows := webBuildRows([]store.WebBuild{{Repo: "example/made-up-game", CommitSHA: strings.Repeat("a", 40)}})
	if got, want := rows[0].CommitURL, "https://github.com/example/made-up-game/commit/"+strings.Repeat("a", 40); got != want {
		t.Fatalf("commit_url=%q, want %q", got, want)
	}
	if empty := webBuildRows(nil); empty == nil || len(empty) != 0 {
		t.Fatalf("no rows answer %v, want an empty non-nil list", empty)
	}
}

func madeUpWebBuildInput(t *testing.T, st *store.Store, game, version, address string) store.WebBuildInput {
	t.Helper()
	project := webBuildTestProject
	task, err := st.CreateTask(context.Background(), store.Task{Lane: "made-up-lane", Title: "made-up web build task", Kind: "implement", CreatedBy: "tester", Project: &project})
	if err != nil {
		t.Fatal(err)
	}
	return store.WebBuildInput{Game: game, Name: "Made-up game", Version: version, Kind: "trial", Repo: "example/made-up-game",
		CommitSHA: strings.Repeat("a", 40), TaskID: task.ID, Host: "vercel", Address: address, Changes: "made-up change"}
}

func TestWebBuildListsAnswerOrderedWithNoAddress(t *testing.T) {
	h, st := webBuildFixture(t)
	ctx := context.Background()
	now := time.Now().UTC()
	alpha1, err := st.AddWebBuild(ctx, madeUpWebBuildInput(t, st, "alpha", "1.0", webBuildTestAddress), "tester", now)
	if err != nil {
		t.Fatal(err)
	}
	alpha2, err := st.AddWebBuild(ctx, madeUpWebBuildInput(t, st, "alpha", "2.0", ""), "tester", now)
	if err != nil {
		t.Fatal(err)
	}
	beta1, err := st.AddWebBuild(ctx, madeUpWebBuildInput(t, st, "beta", "1.0", webBuildTestAddress+"/b"), "tester", now)
	if err != nil {
		t.Fatal(err)
	}

	latest := httptest.NewRecorder()
	h.webBuildsList(latest, httptest.NewRequest(http.MethodGet, "/ui/api/web-builds", nil), operator)
	if latest.Code != http.StatusOK {
		t.Fatalf("latest status=%d body=%s", latest.Code, latest.Body.String())
	}
	var got webBuildsResponse
	if err := json.Unmarshal(latest.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Builds) != 2 || got.Builds[0].ID != beta1.Build.ID || got.Builds[1].ID != alpha2.Build.ID {
		t.Fatalf("latest rows = %+v, want beta then alpha's newest", got.Builds)
	}
	if !got.Builds[0].HasAddress || got.Builds[1].HasAddress {
		t.Fatalf("has_address flags = %v, %v", got.Builds[0].HasAddress, got.Builds[1].HasAddress)
	}

	game := httptest.NewRecorder()
	h.webBuildsList(game, httptest.NewRequest(http.MethodGet, "/ui/api/web-builds?game=alpha", nil), operator)
	var rows webBuildsResponse
	if err := json.Unmarshal(game.Body.Bytes(), &rows); err != nil {
		t.Fatal(err)
	}
	if game.Code != http.StatusOK || len(rows.Builds) != 2 || rows.Builds[0].ID != alpha2.Build.ID || rows.Builds[1].ID != alpha1.Build.ID || rows.NextAfter != nil {
		t.Fatalf("game rows = %+v (status %d), want alpha 2.0 then 1.0", rows, game.Code)
	}
	for _, body := range []string{latest.Body.String(), game.Body.String()} {
		if strings.Contains(body, "marker-7f3a9c") || strings.Contains(body, "made-up-game.example.com") {
			t.Fatalf("list answer carries an address: %s", body)
		}
	}
}

func TestWebBuildOpenRoutesUseTheRegister(t *testing.T) {
	h, st := webBuildFixture(t)
	ctx := context.Background()
	now := time.Now().UTC()
	live, err := st.AddWebBuild(ctx, madeUpWebBuildInput(t, st, "gamma", "1.0", webBuildTestAddress), "tester", now)
	if err != nil {
		t.Fatal(err)
	}
	down, err := st.AddWebBuild(ctx, madeUpWebBuildInput(t, st, "gamma", "0.9", webBuildTestAddress+"/down"), "tester", now)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetWebBuildState(ctx, down.Build.ID, store.WebBuildStateDown, "tester", now); err != nil {
		t.Fatal(err)
	}

	rec := httptest.NewRecorder()
	h.webBuildOpen(rec, httptest.NewRequest(http.MethodGet, "/ui/web-builds/x/open", nil), operator, "x/open")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("malformed id status=%d", rec.Code)
	}
	rec = httptest.NewRecorder()
	h.webBuildOpen(rec, httptest.NewRequest(http.MethodGet, "/ui/web-builds/999999/open", nil), operator, "999999/open")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("unknown id status=%d", rec.Code)
	}
	rec = httptest.NewRecorder()
	h.webBuildOpen(rec, httptest.NewRequest(http.MethodGet, "/ui/web-builds/"+strconv.FormatInt(live.Build.ID, 10)+"/open", nil), operator, strconv.FormatInt(live.Build.ID, 10)+"/open")
	if rec.Code != http.StatusSeeOther || rec.Header().Get("Location") != webBuildTestAddress {
		t.Fatalf("live row: status=%d Location=%q, want 303 with the exact address", rec.Code, rec.Header().Get("Location"))
	}
	rec = httptest.NewRecorder()
	h.webBuildOpen(rec, httptest.NewRequest(http.MethodGet, "/ui/web-builds/"+strconv.FormatInt(down.Build.ID, 10)+"/open", nil), operator, strconv.FormatInt(down.Build.ID, 10)+"/open")
	if rec.Code != http.StatusGone || strings.Contains(rec.Body.String(), "example.com") {
		t.Fatalf("down row: status=%d body=%s, want 410 without the address", rec.Code, rec.Body.String())
	}
}

// The answer path writes no log line, so nothing it answers can leak the
// address through the log.
func TestWebBuildOpenAnswersLogNoAddress(t *testing.T) {
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(prev)
	writeWebBuildOpen(httptest.NewRecorder(), store.WebBuild{HasAddress: true, Address: webBuildTestAddress, State: "done"})
	writeWebBuildOpen(httptest.NewRecorder(), store.WebBuild{State: store.WebBuildStateDown})
	if strings.Contains(buf.String(), "marker-7f3a9c") || strings.Contains(buf.String(), "https://") {
		t.Fatalf("log carries an address: %q", buf.String())
	}
}

// The open route's own log line for a failed read: a store error is forced
// through webBuildOpenRead, even though that read returned an address. The line
// must name the failure and the id's label, and never the address.
func TestWebBuildOpenLogsTheFailureWithoutTheAddress(t *testing.T) {
	var buf bytes.Buffer
	prev := log.Writer()
	log.SetOutput(&buf)
	defer log.SetOutput(prev)
	h := &Handler{webBuildOpenRead: func(context.Context, int64, time.Time) (store.WebBuild, error) {
		return store.WebBuild{HasAddress: true, Address: webBuildTestAddress}, errors.New("made-up store failure")
	}}
	rec := httptest.NewRecorder()
	h.webBuildOpen(rec, httptest.NewRequest(http.MethodGet, "/ui/web-builds/42/open", nil), operator, "42/open")
	if rec.Code != http.StatusInternalServerError {
		t.Fatalf("status=%d, want 500", rec.Code)
	}
	line := buf.String()
	if !strings.Contains(line, "ui.web_build_open_failed") {
		t.Fatalf("no failure line: %q", line)
	}
	if strings.Contains(line, "marker-7f3a9c") || strings.Contains(line, "https://") {
		t.Fatalf("failure line carries an address: %q", line)
	}
	if strings.Contains(rec.Body.String(), "marker-7f3a9c") || rec.Header().Get("Location") != "" {
		t.Fatalf("failure answer carries an address or a Location")
	}
}

// With more games than the newest-row list shows, the answer still has no
// cursor: the list is not paged.
func TestWebBuildLatestListAnswersNoCursorPastTheGameLimit(t *testing.T) {
	h, st := webBuildFixture(t)
	now := time.Now().UTC()
	for i := 0; i <= webBuildLatestLimit; i++ {
		game := "game-" + strconv.Itoa(100+i)
		if _, err := st.AddWebBuild(context.Background(), madeUpWebBuildInput(t, st, game, "1.0", ""), "tester", now); err != nil {
			t.Fatal(err)
		}
	}
	rec := httptest.NewRecorder()
	h.webBuildsList(rec, httptest.NewRequest(http.MethodGet, "/ui/api/web-builds", nil), operator)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var got webBuildsResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if len(got.Builds) != webBuildLatestLimit || got.NextAfter != nil {
		t.Fatalf("latest answer: %d rows, next_after=%v; want %d rows and next_after null", len(got.Builds), got.NextAfter, webBuildLatestLimit)
	}
	if !strings.Contains(rec.Body.String(), `"next_after":null`) {
		t.Fatalf("next_after is not the JSON null: %s", rec.Body.String())
	}
}
