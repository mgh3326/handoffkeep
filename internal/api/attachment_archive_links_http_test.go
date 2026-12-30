package api

import (
	"context"
	"net/http"
	"net/http/httptest"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/handoffkeep/internal/attachments"
	"github.com/mgh3326/handoffkeep/internal/store"
)

type linkDB struct {
	after string
	limit int
	links []store.ArchiveLink
}

func (d *linkDB) ListAttachmentsMissingArchiveLink(_ context.Context, after string, limit int) ([]store.ArchivedLocation, error) {
	d.after, d.limit = after, limit
	return []store.ArchivedLocation{{SHA256: strings.Repeat("b", 64), Location: "archive/b.txt"}}, nil
}

func (d *linkDB) RecordAttachmentArchiveLinks(_ context.Context, links []store.ArchiveLink) (store.ArchiveLinksResult, error) {
	d.links = links
	return store.ArchiveLinksResult{Recorded: len(links), Refused: []store.ArchiveLinkRefusal{}}, nil
}

func TestAttachmentArchiveLinkRoutes(t *testing.T) {
	db := &linkDB{}
	h := httptest.NewServer(Server{Service: Service{ArchiveLinks: db}, Tokens: Tokens{"node": "node-token"}}.Handler())
	t.Cleanup(h.Close)
	const path = "/v1/attachments/archive-links"
	after := strings.Repeat("a", 64)

	link := store.ArchiveLink{SHA256: after, Location: "archive/a.txt", FileID: strings.Repeat("f", 33)}
	body := map[string]any{"links": []store.ArchiveLink{link}}
	if status, _ := uploadCall(t, h, http.MethodGet, path+"?missing=1", "", nil); status != http.StatusUnauthorized {
		t.Fatalf("list without a token status=%d", status)
	}
	if status, _ := uploadCall(t, h, http.MethodPost, path, "", body); status != http.StatusUnauthorized || db.links != nil {
		t.Fatalf("record without a token status=%d links=%v", status, db.links)
	}

	for _, query := range []string{"", "?missing=0", "?missing=1&after=nothex", "?missing=1&limit=0", "?missing=1&limit=501", "?missing=1&limit=x"} {
		if status, out := uploadCall(t, h, http.MethodGet, path+query, "node-token", nil); status != http.StatusBadRequest || out["error"] != "invalid_context" {
			t.Fatalf("GET %q status=%d body=%v", query, status, out)
		}
	}
	status, out := uploadCall(t, h, http.MethodGet, path+"?missing=1", "node-token", nil)
	rows, _ := out["attachments"].([]any)
	if status != http.StatusOK || db.after != "" || db.limit != 500 || len(rows) != 1 {
		t.Fatalf("list status=%d after=%q limit=%d body=%v", status, db.after, db.limit, out)
	}
	if row, _ := rows[0].(map[string]any); row["sha256"] != strings.Repeat("b", 64) || row["location"] != "archive/b.txt" || len(row) != 2 {
		t.Fatalf("row=%v", row)
	}
	if status, _ := uploadCall(t, h, http.MethodGet, path+"?missing=1&limit=7&after="+after, "node-token", nil); status != http.StatusOK || db.after != after || db.limit != 7 {
		t.Fatalf("page status=%d after=%q limit=%d", status, db.after, db.limit)
	}

	many := make([]store.ArchiveLink, store.ArchiveLinksLimit+1)
	for name, bad := range map[string]any{
		"empty":   map[string]any{"links": []store.ArchiveLink{}},
		"absent":  map[string]any{},
		"501":     map[string]any{"links": many},
		"unknown": map[string]any{"links": []store.ArchiveLink{link}, "force": true},
	} {
		if status, _ := uploadCall(t, h, http.MethodPost, path, "node-token", bad); status != http.StatusBadRequest || db.links != nil {
			t.Fatalf("%s status=%d links=%v", name, status, db.links)
		}
	}
	// A full batch with long locations fits the body cap.
	full := make([]store.ArchiveLink, store.ArchiveLinksLimit)
	for i := range full {
		full[i] = store.ArchiveLink{SHA256: after, Location: strings.Repeat("p", 2048), FileID: strings.Repeat("f", 100)}
	}
	if status, out := uploadCall(t, h, http.MethodPost, path, "node-token", map[string]any{"links": full}); status != http.StatusOK || out["recorded"] != float64(500) {
		t.Fatalf("full batch status=%d body=%v", status, out)
	}
	status, out = uploadCall(t, h, http.MethodPost, path, "node-token", body)
	if refused, ok := out["refused"].([]any); status != http.StatusOK || out["recorded"] != float64(1) || out["unchanged"] != float64(0) || !ok || len(refused) != 0 || !slices.Equal(db.links, []store.ArchiveLink{link}) {
		t.Fatalf("record status=%d body=%v links=%v", status, out, db.links)
	}
}

// An archived file's 410 keeps its fields and adds drive_url only when the
// link is known; the metadata list carries archive_url either way.
func TestAttachmentArchivedAnswerCarriesTheDriveLink(t *testing.T) {
	const url = "https://drive.google.com/file/d/1AbCdEfGhIjKlMnOpQrStUv/view"
	linked, bare := strings.Repeat("a", 64), strings.Repeat("b", 64)
	h, db, _ := archiveTestServer(t, attachments.ArchiveModeRecord)
	at := time.Now().UTC()
	db.rows[linked] = store.Attachment{SHA256: linked, SizeBytes: 3, MIME: "text/plain", OriginalName: "a.txt", ArchivedAt: &at, ArchiveLocation: "archive/a.txt", ArchiveURL: url}
	db.rows[bare] = store.Attachment{SHA256: bare, SizeBytes: 3, MIME: "text/plain", OriginalName: "b.txt", ArchivedAt: &at, ArchiveLocation: "archive/b.txt"}

	for _, suffix := range []string{"", "?presign=1"} {
		status, body := uploadCall(t, h, http.MethodGet, "/v1/attachments/"+linked+suffix, "node-token", nil)
		if status != http.StatusGone || len(body) != 4 || body["error"] != "attachment_archived" || body["sha256"] != linked || body["location"] != "archive/a.txt" || body["drive_url"] != url {
			t.Fatalf("linked%s status=%d body=%v", suffix, status, body)
		}
		status, body = uploadCall(t, h, http.MethodGet, "/v1/attachments/"+bare+suffix, "node-token", nil)
		if status != http.StatusGone || len(body) != 3 || body["error"] != "attachment_archived" || body["sha256"] != bare || body["location"] != "archive/b.txt" {
			t.Fatalf("bare%s status=%d body=%v", suffix, status, body)
		}
	}
	_, page := uploadCall(t, h, http.MethodGet, "/v1/attachments", "node-token", nil)
	got := map[any]any{}
	for _, x := range page["attachments"].([]any) {
		row := x.(map[string]any)
		got[row["sha256"]] = row["archive_url"]
	}
	if len(got) != 2 || got[linked] != url || got[bare] != "" {
		t.Fatalf("list archive_url=%v", got)
	}
}
