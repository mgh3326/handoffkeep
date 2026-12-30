package store

import (
	"context"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The Drive link cases (hk 11935) run on PostgreSQL and on MySQL.
func init() {
	registerTaskAreaCase("attachments/archive-link-record-and-clear", attachmentArchiveLinkCase)
	registerTaskAreaCase("attachments/archive-link-paging", attachmentArchiveLinkPagingCase)
	registerTaskAreaCase("attachments/archive-link-previous-release", attachmentArchiveLinkPreviousReleaseCase)
}

// The previous release's own statements on attachments name their columns, so
// they still write and read rows on the new schema (blue-green).
func attachmentArchiveLinkPreviousReleaseCase(t *testing.T, s *Store) {
	ctx := t.Context()
	sha, now := strings.Repeat("7", 64), time.Now().UTC().Truncate(time.Microsecond)
	exec := func(pg, mysql string, pgArgs, mysqlArgs []any) {
		t.Helper()
		if s.dialect == mysqlDialect {
			pgArgs = mysqlArgs
		}
		_, err := s.db().Exec(ctx, s.q(pg, mysql), pgArgs...)
		flowMust(t, err)
	}
	row := []any{sha, int64(10), "text/plain", "old.txt", "node", now, "store"}
	exec(`INSERT INTO attachments(sha256,size_bytes,mime,original_name,created_by,created_at,object_location) VALUES($1,$2,$3,$4,$5,$6,$7)`,
		`INSERT INTO attachments(sha256,size_bytes,mime,original_name,created_by,created_at,object_location) VALUES(?,?,?,?,?,?,?)`, row, row)
	exec(`UPDATE attachments SET archived_at=$2, archive_location=$3 WHERE sha256=$1`,
		`UPDATE attachments SET archived_at=?, archive_location=? WHERE sha256=?`, []any{sha, now, "archive/old.txt"}, []any{now, "archive/old.txt", sha})
	exec(`UPDATE attachments SET hot_deleted_at=$2 WHERE sha256=$1 AND hot_deleted_at IS NULL`,
		`UPDATE attachments SET hot_deleted_at=? WHERE sha256=? AND hot_deleted_at IS NULL`, []any{sha, now}, []any{now, sha})
	exec(`UPDATE attachments SET archived_at=NULL,archive_location='',hot_deleted_at=NULL,object_location=$2 WHERE sha256=$1`,
		`UPDATE attachments SET archived_at=NULL,archive_location='',hot_deleted_at=NULL,object_location=? WHERE sha256=?`, []any{sha, "store2"}, []any{"store2", sha})
	var x Attachment
	flowMust(t, s.db().QueryRow(ctx, s.q(`SELECT sha256,size_bytes,mime,original_name,created_by,created_at,COALESCE(object_location,''),archived_at,archive_location,hot_deleted_at FROM attachments WHERE sha256=$1`, `SELECT sha256,size_bytes,mime,original_name,created_by,created_at,COALESCE(object_location,''),archived_at,archive_location,hot_deleted_at FROM attachments WHERE sha256=?`), sha).Scan(&x.SHA256, &x.SizeBytes, &x.MIME, &x.OriginalName, &x.CreatedBy, &x.CreatedAt, &x.ObjectLocation, &x.ArchivedAt, &x.ArchiveLocation, &x.HotDeletedAt))
	if x.SHA256 != sha || x.ObjectLocation != "store2" || x.ArchivedAt != nil || x.HotDeletedAt != nil {
		t.Fatalf("previous-release row=%+v", x)
	}
	if got := storedFileID(t, s, sha); got != "" {
		t.Fatalf("new column=%q on a previous-release row", got)
	}
}

// linkBlobs puts one blob per letter on a completed task and answers their
// shas. archive records those the caller names.
func linkBlobs(t *testing.T, s *Store, letters string) []string {
	t.Helper()
	ctx := t.Context()
	task := flowCaseTask(t, s, "implement")
	shas := make([]string, 0, len(letters))
	for _, c := range letters {
		sha := strings.Repeat(string(c), 64)
		_, _, err := s.PutAttachment(ctx, Attachment{SHA256: sha, SizeBytes: 10, MIME: "text/plain", OriginalName: string(c) + ".txt", CreatedBy: "node", RefKind: "task", RefID: strconv.FormatInt(task.ID, 10)}, 1<<40, 1<<40)
		flowMust(t, err)
		shas = append(shas, sha)
	}
	_, err := s.CloseTaskCompleted(ctx, task.ID, "hk:doc research/archive-link", "tester", "done", "archive-link-"+letters)
	flowMust(t, err)
	return shas
}

func archiveBlob(t *testing.T, s *Store, sha, location string) AttachmentArchive {
	t.Helper()
	rec, err := s.RecordAttachmentArchive(t.Context(), sha, location, 10, time.Now().UTC().Add(30*24*time.Hour))
	flowMust(t, err)
	return rec
}

// linkURL reads the link every attachment read reports for sha.
func linkURL(t *testing.T, s *Store, sha string) string {
	t.Helper()
	ctx := t.Context()
	x, found, err := s.GetAttachment(ctx, sha)
	if err != nil || !found {
		t.Fatalf("get %s: found=%t err=%v", sha, found, err)
	}
	bySHA, err := s.AttachmentsBySHA(ctx, []string{sha})
	flowMust(t, err)
	rows, err := s.ListAttachments(ctx, "", "", 100)
	flowMust(t, err)
	i := slices.IndexFunc(rows, func(a Attachment) bool { return a.SHA256 == sha })
	cited, _, err := s.citedHolders(ctx, []string{sha})
	flowMust(t, err)
	if i < 0 || len(cited) != 1 || rows[i].ArchiveURL != x.ArchiveURL || bySHA[sha].ArchiveURL != x.ArchiveURL || cited[0].ArchiveURL != x.ArchiveURL {
		t.Fatalf("reads disagree: get=%q list=%+v bySHA=%q cited=%+v", x.ArchiveURL, rows, bySHA[sha].ArchiveURL, cited)
	}
	files, err := s.referencedTaskFiles(ctx, taskRefsOf(t, s, sha), nil, nil)
	flowMust(t, err)
	for _, list := range files {
		for _, a := range list {
			if a.SHA256 == sha && a.ArchiveURL != x.ArchiveURL {
				t.Fatalf("task files link=%q, want %q", a.ArchiveURL, x.ArchiveURL)
			}
		}
	}
	return x.ArchiveURL
}

func taskRefsOf(t *testing.T, s *Store, sha string) []int64 {
	t.Helper()
	_, holders, err := s.citedHolders(t.Context(), []string{sha})
	flowMust(t, err)
	if len(holders[sha]) == 0 {
		t.Fatalf("%s is on no task", sha)
	}
	return holders[sha]
}

func recordLinks(t *testing.T, s *Store, links ...ArchiveLink) ArchiveLinksResult {
	t.Helper()
	out, err := s.RecordAttachmentArchiveLinks(t.Context(), links)
	flowMust(t, err)
	return out
}

func missingLinks(t *testing.T, s *Store) []string {
	t.Helper()
	rows, err := s.ListAttachmentsMissingArchiveLink(t.Context(), "", ArchiveLinksLimit)
	flowMust(t, err)
	out := []string{}
	for _, x := range rows {
		out = append(out, x.SHA256)
	}
	return out
}

func attachmentArchiveLinkCase(t *testing.T, s *Store) {
	ctx := t.Context()
	shas := linkBlobs(t, s, "abc")
	archived, second, hot := shas[0], shas[1], shas[2]
	const location = "fleet-artifacts/archive/tasks/1/attachments/a.txt"
	rec := archiveBlob(t, s, archived, location)
	archiveBlob(t, s, second, "archive/b.txt")
	first, newer := strings.Repeat("A", 33), "1aB_-"+strings.Repeat("z", 28)

	if url := linkURL(t, s, archived); url != "" {
		t.Fatalf("link before record=%q", url)
	}
	if got := missingLinks(t, s); !slices.Equal(got, []string{archived, second}) {
		t.Fatalf("missing=%v", got)
	}
	link := ArchiveLink{SHA256: archived, Location: location, FileID: first}
	if out := recordLinks(t, s, link); out.Recorded != 1 || out.Unchanged != 0 || len(out.Refused) != 0 {
		t.Fatalf("record=%+v", out)
	}
	if url := linkURL(t, s, archived); url != "https://drive.google.com/file/d/"+first+"/view" {
		t.Fatalf("link=%q", url)
	}
	if out := recordLinks(t, s, link); out.Recorded != 0 || out.Unchanged != 1 || len(out.Refused) != 0 {
		t.Fatalf("same id again=%+v", out)
	}
	link.FileID = newer
	if out := recordLinks(t, s, link); out.Recorded != 1 || out.Unchanged != 0 || len(out.Refused) != 0 {
		t.Fatalf("new id=%+v", out)
	}
	if url := linkURL(t, s, archived); url != ArchiveDriveURL(newer) {
		t.Fatalf("link after new id=%q", url)
	}

	// Each refusal, and one good item after them: none stops the others.
	absent := strings.Repeat("9", 64)
	out := recordLinks(t, s,
		ArchiveLink{SHA256: absent, Location: location, FileID: first},
		ArchiveLink{SHA256: hot, Location: location, FileID: first},
		ArchiveLink{SHA256: archived, Location: location + "x", FileID: first},
		ArchiveLink{SHA256: archived, Location: location, FileID: "local-" + first},
		ArchiveLink{SHA256: second, Location: "archive/b.txt", FileID: first},
	)
	want := []ArchiveLinkRefusal{
		{absent, ArchiveLinkNotFound}, {hot, ArchiveLinkNotArchived},
		{archived, ArchiveLinkLocationMismatch}, {archived, ArchiveLinkInvalidFileID},
	}
	if out.Recorded != 1 || out.Unchanged != 0 || !slices.Equal(out.Refused, want) {
		t.Fatalf("refusals=%+v", out)
	}
	if url := linkURL(t, s, archived); url != ArchiveDriveURL(newer) {
		t.Fatalf("a refused item changed the link: %q", url)
	}
	if got := missingLinks(t, s); len(got) != 0 {
		t.Fatalf("missing after record=%v", got)
	}

	// Recording the same location again is the same record: the id stays.
	if again := archiveBlob(t, s, archived, location); !again.ArchivedAt.Equal(rec.ArchivedAt) || linkURL(t, s, archived) != ArchiveDriveURL(newer) {
		t.Fatalf("repeat record: %+v link=%q", again, linkURL(t, s, archived))
	}

	// A restore by upload clears the id.
	deleted, err := s.MarkAttachmentHotDeleted(ctx, archived, location, rec.ArchivedAt, time.Now().UTC(), func(context.Context) error { return nil })
	if err != nil || !deleted {
		t.Fatalf("hot delete=%v err=%v", deleted, err)
	}
	cold, _, err := s.GetAttachment(ctx, archived)
	flowMust(t, err)
	open := flowCaseTask(t, s, "implement")
	restored, _, err := s.PutAttachment(ctx, Attachment{SHA256: archived, SizeBytes: 10, MIME: "text/plain", OriginalName: "a.txt", CreatedBy: "node", RefKind: "task", RefID: strconv.FormatInt(open.ID, 10), ObjectLocation: "store", Restore: cold.RestoreGeneration(), ArchiveURL: cold.ArchiveURL}, 1<<40, 1<<40)
	flowMust(t, err)
	if restored.ArchiveURL != "" || linkURL(t, s, archived) != "" {
		t.Fatalf("link after restore: put=%q read=%q", restored.ArchiveURL, linkURL(t, s, archived))
	}
	if got := storedFileID(t, s, archived); got != "" {
		t.Fatalf("restore left the file id %q", got)
	}

	// The previous release's restore leaves the id behind. The row shows no
	// link while it is hot, and a new archive record clears the id.
	_, err = s.db().Exec(ctx, s.q(`UPDATE attachments SET archived_at=NULL,archive_location='' WHERE sha256=$1`, `UPDATE attachments SET archived_at=NULL,archive_location='' WHERE sha256=?`), second)
	flowMust(t, err)
	if url := linkURL(t, s, second); url != "" || storedFileID(t, s, second) != first {
		t.Fatalf("hot row link=%q id=%q", url, storedFileID(t, s, second))
	}
	archiveBlob(t, s, second, "archive/b2.txt")
	if url := linkURL(t, s, second); url != "" || storedFileID(t, s, second) != "" {
		t.Fatalf("new record link=%q id=%q", url, storedFileID(t, s, second))
	}
	if got := missingLinks(t, s); !slices.Equal(got, []string{second}) {
		t.Fatalf("missing after new record=%v", got)
	}
}

func storedFileID(t *testing.T, s *Store, sha string) string {
	t.Helper()
	var id string
	flowMust(t, s.db().QueryRow(t.Context(), s.q(`SELECT COALESCE(archive_file_id,'') FROM attachments WHERE sha256=$1`, `SELECT COALESCE(archive_file_id,'') FROM attachments WHERE sha256=?`), sha).Scan(&id))
	return id
}

func attachmentArchiveLinkPagingCase(t *testing.T, s *Store) {
	shas := linkBlobs(t, s, "54321")
	slices.Sort(shas)
	for _, sha := range shas {
		archiveBlob(t, s, sha, "archive/"+sha)
	}
	linkBlobs(t, s, "f") // hot: never listed

	var got []string
	pages, after := 0, ""
	for {
		page, err := s.ListAttachmentsMissingArchiveLink(t.Context(), after, 2)
		flowMust(t, err)
		if len(page) == 0 {
			break
		}
		pages++
		for _, x := range page {
			if x.Location != "archive/"+x.SHA256 {
				t.Fatalf("location=%q for %s", x.Location, x.SHA256)
			}
			got = append(got, x.SHA256)
		}
		after = page[len(page)-1].SHA256
		// Recording a listed row between pages takes it out of the set
		// without moving the cursor.
		recordLinks(t, s, ArchiveLink{SHA256: after, Location: "archive/" + after, FileID: strings.Repeat("q", 20)})
	}
	if pages != 3 || !slices.Equal(got, shas) {
		t.Fatalf("pages=%d got=%v want=%v", pages, got, shas)
	}
	if _, err := s.ListAttachmentsMissingArchiveLink(t.Context(), "not-a-sha", 2); err == nil {
		t.Fatal("bad cursor accepted")
	}
}
