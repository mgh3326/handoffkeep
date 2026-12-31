package ui

import (
	"errors"
	"log"
	"net/http"
	"strconv"
	"time"

	"github.com/mgh3326/handoffkeep/internal/cfaccess"
	"github.com/mgh3326/handoffkeep/internal/store"
)

// The web build page (hk 12135). The JSON answers carry has_address, never the
// address: store.WebBuild does not write one. The open route is the only place
// a browser receives an address, as a 303 with no body.

// webBuildLatestLimit is how many games the page lists at most.
const webBuildLatestLimit = 100

// webBuildsResponse is one page of the register. NextAfter is set only by the
// per-game list, the newest-row list is not paged.
type webBuildsResponse struct {
	AsOf      time.Time     `json:"as_of"`
	Builds    []webBuildRow `json:"builds"`
	NextAfter *int64        `json:"next_after"`
}

// webBuildRow is a register row with its commit's page on GitHub. The URL is
// built here, from fields the store checks (repo as owner/name, a git SHA), so
// the console bundle carries no absolute URL of its own.
type webBuildRow struct {
	store.WebBuild
	CommitURL string `json:"commit_url"`
}

func webBuildRows(builds []store.WebBuild) []webBuildRow {
	out := make([]webBuildRow, len(builds))
	for i, b := range builds {
		out[i] = webBuildRow{WebBuild: b, CommitURL: "https://github.com/" + b.Repo + "/commit/" + b.CommitSHA}
	}
	return out
}

// webBuildsList answers GET /ui/api/web-builds: each game's newest row, newest
// first. With ?game=<game> it answers that game's rows, newest first, paged by
// ?after=<id> as the store pages them.
func (h *Handler) webBuildsList(w http.ResponseWriter, r *http.Request, identity cfaccess.Identity) {
	if identity.ServiceName != "" {
		writeJSONError(w, http.StatusForbidden, "forbidden")
		return
	}
	now := time.Now().UTC()
	q := r.URL.Query()
	filter := store.WebBuildFilter{Latest: true, Limit: webBuildLatestLimit}
	if q.Has("game") {
		game := q.Get("game")
		after, err := parseWebBuildAfter(q.Get("after"))
		if game == "" || err != nil {
			writeJSONError(w, http.StatusBadRequest, "invalid_context")
			return
		}
		filter = store.WebBuildFilter{Game: game, After: after}
	}
	page, err := h.store.ListWebBuilds(r.Context(), filter, now)
	if err != nil {
		readFailed(w, r, err)
		return
	}
	writeBoardJSON(w, webBuildsResponse{AsOf: now, Builds: webBuildRows(page.Builds), NextAfter: page.NextAfter})
}

// parseWebBuildAfter reads the ?after= cursor: empty is the first page.
func parseWebBuildAfter(raw string) (int64, error) {
	if raw == "" {
		return 0, nil
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || id < 0 {
		return 0, errors.New("after")
	}
	return id, nil
}

// webBuildOpenOutcome says what the open route answers for a row. It reads
// only the row's flags, never its address. A row with no address is down, as
// the store drops the address when a row goes down.
type webBuildOpenOutcome int

const (
	webBuildOpenRedirect webBuildOpenOutcome = iota
	webBuildOpenGoneDown
	webBuildOpenGoneExpired
)

func webBuildOpenDecision(b store.WebBuild) webBuildOpenOutcome {
	switch {
	case !b.HasAddress || b.State == store.WebBuildStateDown:
		return webBuildOpenGoneDown
	case b.Expired:
		return webBuildOpenGoneExpired
	}
	return webBuildOpenRedirect
}

// webBuildGonePages are the two small 410 pages. They hold no address and no
// id, only the words that say which of the two it is.
var webBuildGonePages = map[webBuildOpenOutcome]string{
	webBuildOpenGoneDown: `<!DOCTYPE html>
<html lang="ko"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>내림 · 웹 빌드</title></head>
<body><main><h1>내려간 웹 빌드입니다</h1><p>이 웹 빌드는 내림 상태이거나 열 주소가 없어 열 수 없습니다.</p><p><a href="/ui/web-builds">웹 빌드 목록으로 돌아가기</a></p></main></body></html>`,
	webBuildOpenGoneExpired: `<!DOCTYPE html>
<html lang="ko"><head><meta charset="utf-8"><meta name="viewport" content="width=device-width, initial-scale=1"><title>기한 지남 · 웹 빌드</title></head>
<body><main><h1>기한이 지난 웹 빌드입니다</h1><p>이 웹 빌드는 올려 둔 기한이 지나 열 수 없습니다.</p><p><a href="/ui/web-builds">웹 빌드 목록으로 돌아가기</a></p></main></body></html>`,
}

// webBuildOpen answers GET /ui/web-builds/{id}/open for a signed-in person: a
// 303 to the row's address, or a 410 page when the row is down, has no address
// or is past its expiry. Nothing here logs the address or puts the route's id
// into a log label.
func (h *Handler) webBuildOpen(w http.ResponseWriter, r *http.Request, identity cfaccess.Identity, raw string) {
	if identity.ServiceName != "" {
		http.Error(w, "forbidden", http.StatusForbidden)
		return
	}
	idText, ok := cutWebBuildOpenSuffix(raw)
	if !ok || !taskIDPattern.MatchString(idText) {
		http.NotFound(w, r)
		return
	}
	id, err := strconv.ParseInt(idText, 10, 64)
	if err != nil {
		http.NotFound(w, r)
		return
	}
	build, err := h.store.WebBuildWithAddress(r.Context(), id, time.Now().UTC())
	if errors.Is(err, store.ErrWebBuildNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		log.Printf("ui.web_build_open_failed web_build_id=%d err=%q", id, err)
		http.Error(w, "웹 빌드를 열지 못했습니다.", http.StatusInternalServerError)
		return
	}
	writeWebBuildOpen(w, build)
}

// writeWebBuildOpen writes the open route's answer for a row that was read
// with its address: the 303 or one of the 410 pages.
func writeWebBuildOpen(w http.ResponseWriter, build store.WebBuild) {
	w.Header().Set("Cache-Control", "no-store")
	outcome := webBuildOpenDecision(build)
	if outcome != webBuildOpenRedirect {
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		w.WriteHeader(http.StatusGone)
		_, _ = w.Write([]byte(webBuildGonePages[outcome]))
		return
	}
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("Location", build.Address)
	w.WriteHeader(http.StatusSeeOther)
}

// cutWebBuildOpenSuffix returns the id of "{id}/open", the part before the
// fixed suffix.
func cutWebBuildOpenSuffix(raw string) (string, bool) {
	const suffix = "/open"
	if len(raw) <= len(suffix) || raw[len(raw)-len(suffix):] != suffix {
		return "", false
	}
	return raw[:len(raw)-len(suffix)], true
}
