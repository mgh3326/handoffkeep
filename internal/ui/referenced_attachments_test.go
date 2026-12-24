package ui

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/mgh3326/handoffkeep/internal/cfaccess"
	"github.com/mgh3326/handoffkeep/internal/store"
	"github.com/mgh3326/handoffkeep/internal/testdb"
)

func TestBoardReferencedAttachmentsRoute(t *testing.T) {
	ctx := context.Background()
	_, dbURL := testdb.Schema(t, "ui_referenced")
	st, err := store.Open(ctx, dbURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	h := &Handler{store: st}
	operator := cfaccess.Identity{Email: "operator@example.com"}
	call := func(identity cfaccess.Identity, id int64) *httptest.ResponseRecorder {
		r := httptest.NewRequest(http.MethodGet, "/ui/api/board/tasks/"+strconv.FormatInt(id, 10)+"/referenced-attachments", nil)
		w := httptest.NewRecorder()
		h.serveAPI(w, r, identity)
		return w
	}

	held := lifecycleSeed(t, st, "referenced", store.StateBacklog, "implement")
	cited := strings.Repeat("a", 64)
	for _, x := range []store.Attachment{
		{SHA256: cited, MIME: "video/mp4", OriginalName: "clip.mp4"},
		{SHA256: strings.Repeat("b", 64), MIME: "image/png", OriginalName: "shot.png"},
	} {
		x.SizeBytes, x.CreatedBy, x.RefKind, x.RefID = 4, "node", "task", strconv.FormatInt(held.ID, 10)
		if _, _, err := st.PutAttachment(ctx, x, 1<<40, 1<<40); err != nil {
			t.Fatal(err)
		}
	}
	conn, err := pgx.Connect(ctx, dbURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = conn.Close(context.Background()) })
	location := "fleet-artifacts/archive/tasks/1/attachments/shot.png"
	if _, err := conn.Exec(ctx, `UPDATE attachments SET archived_at=now(), archive_location=$2 WHERE sha256=$1`, strings.Repeat("b", 64), location); err != nil {
		t.Fatal(err)
	}
	request, err := st.CreateDotsRequest(ctx, "requester", store.DotsRequestInput{Title: "검수 hk " + strconv.FormatInt(held.ID, 10), Body: "영상 " + cited})
	if err != nil {
		t.Fatal(err)
	}

	w := call(operator, request.ID)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var got boardReferencedResponse
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Truncated || len(got.Groups) != 1 || got.Groups[0].TaskID != held.ID || got.Groups[0].Title != held.Title || got.Groups[0].Truncated || len(got.Groups[0].Attachments) != 2 {
		t.Fatalf("response = %s", w.Body.String())
	}
	clip, shot := got.Groups[0].Attachments[0], got.Groups[0].Attachments[1]
	if clip.Name != "clip.mp4" || !clip.Cited || clip.ArchivedAt != nil || clip.ArchiveLocation != "" || clip.Size != 4 || clip.CreatedBy != "node" {
		t.Fatalf("cited attachment = %+v", clip)
	}
	if shot.Name != "shot.png" || shot.Cited || shot.ArchivedAt == nil || shot.ArchiveLocation != location {
		t.Fatalf("archived attachment = %+v", shot)
	}
	for _, key := range []string{`"task_id":`, `"sha256":`, `"original_name":`, `"cited":true`, `"cited":false`, `"truncated":false`} {
		if !strings.Contains(w.Body.String(), key) {
			t.Fatalf("response lacks %s: %s", key, w.Body.String())
		}
	}

	// An ordinary task, whatever it names, has no group.
	if w := call(operator, held.ID); w.Code != http.StatusOK || strings.TrimSpace(w.Body.String()) != `{"groups":[],"truncated":false}` {
		t.Fatalf("ordinary task: status=%d body=%s", w.Code, w.Body.String())
	}
	if w := call(operator, request.ID+1000); w.Code != http.StatusNotFound || !strings.Contains(w.Body.String(), "not_found") {
		t.Fatalf("unknown task: status=%d body=%s", w.Code, w.Body.String())
	}
	if w := call(cfaccess.Identity{ServiceName: "svc"}, request.ID); w.Code != http.StatusForbidden {
		t.Fatalf("service principal: status=%d body=%s", w.Code, w.Body.String())
	}
}
