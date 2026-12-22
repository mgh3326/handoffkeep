package ui

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/mgh3326/handoffkeep/internal/store"
	"github.com/mgh3326/handoffkeep/internal/testdb"
)

// TestConsoleCommentRefusalKeepsReason asserts the console's comment route
// answers yt_comment_unsendable with the store-authored reason beside it
// (hk 9828).
func TestConsoleCommentRefusalKeepsReason(t *testing.T) {
	ctx := context.Background()
	_, dbURL := testdb.Schema(t, "ui_comment_refusal")
	st, err := store.Open(ctx, dbURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	project := "ui-comment-refusal"
	if _, err := st.AddTaskProject(ctx, project, "test"); err != nil {
		t.Fatal(err)
	}
	if err := st.PutYouTrackProject(ctx, store.YouTrackProject{HKProject: project, ProjectID: "0-2", ShortName: "HK"}); err != nil {
		t.Fatal(err)
	}
	task, err := st.CreateTask(ctx, store.Task{Lane: "ui-comment-lane", Title: "comment refusal", Kind: "implement", CreatedBy: "test", Project: &project})
	if err != nil {
		t.Fatal(err)
	}
	st.SetYTCommentsMode(store.YTCommentsOn)
	if _, _, err := st.SetYTAuthority(ctx, []store.YTAuthorityKind{store.YTAuthorityComments}, store.YTAuthorityYouTrack, "operator", "console refusal test"); err != nil {
		t.Fatal(err)
	}

	h := &Handler{store: st, csrfKey: []byte("console-comment-key")}
	email := "operator@example.com"
	token, err := h.newCSRFToken(email)
	if err != nil {
		t.Fatal(err)
	}
	form := url.Values{"csrf": {token}, "body": {"refused console body"}}.Encode()
	r := httptest.NewRequest(http.MethodPost, "http://example.com/ui/tasks/"+strconv.FormatInt(task.ID, 10)+"/comments", strings.NewReader(form))
	r.Header.Set("Content-Type", "application/x-www-form-urlencoded")
	r.Header.Set("Origin", "http://example.com")
	r.AddCookie(&http.Cookie{Name: csrfCookie, Value: token})
	w := httptest.NewRecorder()
	h.createTaskComment(w, r, email, task.ID)

	if w.Code != http.StatusBadRequest {
		t.Fatalf("status = %d, body = %s", w.Code, w.Body.String())
	}
	const wantReason = `it has no YouTrack issue and none is being created; a retry does not help`
	var body map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatalf("body %q: %v", w.Body.String(), err)
	}
	if body["error"] != "yt_comment_unsendable" || body["reason"] != wantReason || len(body) != 2 {
		t.Fatalf("body = %v, want error yt_comment_unsendable and reason %q", body, wantReason)
	}
}
