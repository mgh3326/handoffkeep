package mcp

import (
	"testing"
	"time"
)

// TestAttachmentArchivedAnswers: an archived blob answers where it is, for
// both reads, instead of content or a URL.
func TestAttachmentArchivedAnswers(t *testing.T) {
	cs, db, objs, _ := newAttachmentTestServer(t)
	sha := storeRow(db, objs, "a.txt", "text/plain", []byte("hello"))
	const location = "fleet-artifacts/archive/tasks/7/attachments/x-a.txt"
	at := time.Now().UTC()
	row := db.rows[sha]
	row.ArchivedAt, row.ArchiveLocation = &at, location
	db.rows[sha] = row

	read, err := attachmentCall(t, cs, "attachment_read", map[string]any{"sha256": sha})
	if err != nil {
		t.Fatalf("attachment_read refused an archived blob: %v", err)
	}
	if read["archived"] != true || read["location"] != location || read["sha256"] != sha {
		t.Fatalf("attachment_read answer %v", read)
	}
	if note, _ := read["note"].(string); note == "" {
		t.Fatalf("attachment_read note missing: %v", read)
	}

	url, err := attachmentCall(t, cs, "attachment_get_url", map[string]any{"sha256": sha})
	if err != nil {
		t.Fatalf("attachment_get_url refused an archived blob: %v", err)
	}
	if url["archived"] != true || url["location"] != location {
		t.Fatalf("attachment_get_url answer %v", url)
	}
	if _, signed := url["url"]; signed {
		t.Fatalf("archived blob was signed: %v", url)
	}
}

// TestAttachmentArchivedDriveLink: with a known Drive file the reads give
// drive_url and say where to open it, and the list carries archive_url; without
// one the answer is the earlier one.
func TestAttachmentArchivedDriveLink(t *testing.T) {
	const url = "https://drive.google.com/file/d/1AbCdEfGhIjKlMnOpQrStUv/view"
	const location = "fleet-artifacts/archive/tasks/7/attachments/x-a.txt"
	cs, db, objs, _ := newAttachmentTestServer(t)
	at := time.Now().UTC()
	linked := storeRow(db, objs, "a.txt", "text/plain", []byte("linked"))
	bare := storeRow(db, objs, "b.txt", "text/plain", []byte("bare"))
	for _, sha := range []string{linked, bare} {
		row := db.rows[sha]
		row.ArchivedAt, row.ArchiveLocation = &at, location
		if sha == linked {
			row.ArchiveURL = url
		}
		db.rows[sha] = row
	}
	for _, tool := range []string{"attachment_read", "attachment_get_url"} {
		got, err := attachmentCall(t, cs, tool, map[string]any{"sha256": linked})
		if err != nil {
			t.Fatal(err)
		}
		want := "attachment " + linked + " is archived at " + location + "; hk cannot read or sign it. Open or download it at " + url + " with the operator's Google account. Once the hot copy is deleted, uploading the same bytes restores it."
		if got["drive_url"] != url || got["note"] != want || got["location"] != location {
			t.Fatalf("%s linked answer %v", tool, got)
		}
		got, err = attachmentCall(t, cs, tool, map[string]any{"sha256": bare})
		if err != nil {
			t.Fatal(err)
		}
		want = "attachment " + bare + " is archived at " + location + "; hk cannot read or sign it. Once the hot copy is deleted, uploading the same bytes restores it."
		if _, has := got["drive_url"]; has || got["note"] != want || len(got) != 4 {
			t.Fatalf("%s bare answer %v", tool, got)
		}
	}
	list, err := attachmentCall(t, cs, "attachment_list", map[string]any{})
	if err != nil {
		t.Fatal(err)
	}
	urls := map[any]any{}
	for _, x := range list["attachments"].([]any) {
		row := x.(map[string]any)
		urls[row["sha256"]] = row["archive_url"]
	}
	if urls[linked] != url || urls[bare] != "" {
		t.Fatalf("attachment_list archive_url=%v", urls)
	}
}
