package store

import (
	"context"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"
)

// Dialect-neutral archive case (hk 5088): a blob of a completed task is
// archived and hot-deleted through the public calls, and the stored columns are
// read back. It runs on PostgreSQL and on MySQL. On MySQL the archive and the
// hot-delete updates bind their values in statement order, so a regression that
// swaps them fails here (archived_at would receive the sha, and the WHERE would
// match nothing).
func init() {
	registerTaskAreaCase("attachments/archive-record-hot-delete", attachmentArchiveRecordCase)
	registerTaskAreaCase("attachments/restore-upload", attachmentRestoreUploadCase)
	registerTaskAreaCase("attachments/restore-reservation", attachmentRestoreReservationCase)
	registerTaskAreaCase("attachments/restore-race", attachmentRestoreRaceCase)
}

func attachmentArchiveRecordCase(t *testing.T, s *Store) {
	ctx := t.Context()
	task := flowCaseTask(t, s, "implement")
	if _, err := s.CloseTaskCompleted(ctx, task.ID, "hk:doc research/archive-case", "tester", "done", "archive-case-close"); err != nil {
		t.Fatalf("close task: %v", err)
	}
	sha := strings.Repeat("c", 64)
	if _, _, err := s.PutAttachment(ctx, Attachment{SHA256: sha, SizeBytes: 10, MIME: "text/plain", OriginalName: "archive.txt", CreatedBy: "node", RefKind: "task", RefID: strconv.FormatInt(task.ID, 10)}, 1<<40, 1<<40); err != nil {
		t.Fatalf("put attachment: %v", err)
	}
	// The grace period is measured from now, so a time past it makes the close
	// old enough to archive.
	now := time.Now().UTC().Add(30 * 24 * time.Hour).Truncate(time.Microsecond)
	location := "fleet-artifacts/archive/tasks/" + strconv.FormatInt(task.ID, 10) + "/" + sha + ".txt"
	rec, err := s.RecordAttachmentArchive(ctx, sha, location, 10, now)
	if err != nil {
		t.Fatalf("record archive: %v", err)
	}
	if !rec.ArchivedAt.Equal(now) || rec.Location != location {
		t.Fatalf("record = %+v, want archived at %v in %s", rec, now, location)
	}
	row, found, err := s.GetAttachment(ctx, sha)
	if err != nil || !found {
		t.Fatalf("get after archive: found=%t err=%v", found, err)
	}
	if row.ArchivedAt == nil || !row.ArchivedAt.Equal(now) || row.ArchiveLocation != location {
		t.Fatalf("stored archive columns = archived_at %v location %q, want %v %q", row.ArchivedAt, row.ArchiveLocation, now, location)
	}
	x := Attachment{SHA256: sha, SizeBytes: 10, MIME: "text/plain", OriginalName: "new.txt", CreatedBy: "other", RefKind: "task", ObjectLocation: "new-store", Restore: &AttachmentRestore{}}
	open := flowCaseTask(t, s, "implement")
	x.RefID = strconv.FormatInt(open.ID, 10)
	if _, _, err := s.PutAttachment(ctx, x, 100, 10); !errors.Is(err, ErrAttachmentArchived) {
		t.Fatalf("restore before delete: %v", err)
	}
	fail := errors.New("object unavailable")
	if deleted, err := s.MarkAttachmentHotDeleted(ctx, sha, location, now, func(context.Context, string) error { return fail }); deleted || !errors.Is(err, fail) {
		t.Fatalf("delete failure: deleted=%v err=%v", deleted, err)
	}
	cold, _, err := s.GetAttachment(ctx, sha)
	if err != nil || cold.HotDeletedAt != nil || cold.ArchiveLocation != location {
		t.Fatalf("failed delete changed row: %+v err=%v", cold, err)
	}
	unexpected := func(context.Context, string) error {
		t.Fatal("stale archive deleted the restored object")
		return nil
	}
	if _, err := s.MarkAttachmentHotDeleted(ctx, sha, "other", now, unexpected); err != nil {
		t.Fatal(err)
	}
	hotAt := now.Add(2 * time.Hour)
	if _, err := s.MarkAttachmentHotDeleted(ctx, sha, location, hotAt, func(context.Context, string) error { return nil }); err != nil {
		t.Fatalf("mark hot deleted: %v", err)
	}
	row, _, err = s.GetAttachment(ctx, sha)
	if err != nil {
		t.Fatalf("get after hot delete: %v", err)
	}
	if row.HotDeletedAt == nil || !row.HotDeletedAt.Equal(hotAt) {
		t.Fatalf("hot_deleted_at = %v, want %v", row.HotDeletedAt, hotAt)
	}
	x.Restore = row.RestoreGeneration()
	ordinary := x
	ordinary.Restore = nil
	if _, _, err := s.PutAttachment(ctx, ordinary, 100, 10); !errors.Is(err, ErrAttachmentArchived) {
		t.Fatalf("ordinary cold put: %v", err)
	}
	for _, stale := range []AttachmentRestore{
		{ArchivedAt: now.Add(-time.Hour), HotDeletedAt: hotAt},
		{ArchivedAt: now, HotDeletedAt: hotAt.Add(-time.Hour)},
	} {
		late := x
		late.Restore = &stale
		if _, _, err := s.PutAttachment(ctx, late, 100, 10); !errors.Is(err, ErrAttachmentArchived) {
			t.Fatalf("stale generation %+v err=%v", stale, err)
		}
	}
	for _, tc := range []struct {
		storage, puts int64
		want          error
	}{{9, 10, ErrAttachmentStorageCap}, {10, 1, ErrAttachmentPutCap}} {
		if _, _, err := s.PutAttachment(ctx, x, tc.storage, tc.puts); !errors.Is(err, tc.want) {
			t.Fatalf("restore err=%v, want %v", err, tc.want)
		}
		cold, _, err := s.GetAttachment(ctx, sha)
		if err != nil || cold.HotDeletedAt == nil || cold.ArchiveLocation != location {
			t.Fatalf("cap refusal changed row: %+v err=%v", cold, err)
		}
	}
	got, created, err := s.PutAttachment(ctx, x, 10, 2)
	if err != nil || created || got.OriginalName != row.OriginalName || got.CreatedBy != row.CreatedBy || !got.CreatedAt.Equal(row.CreatedAt) {
		t.Fatalf("restore=%+v created=%v err=%v", got, created, err)
	}
	if deleted, err := s.MarkAttachmentHotDeleted(ctx, sha, location, now, unexpected); err != nil || deleted {
		t.Fatalf("stale delete=%v err=%v", deleted, err)
	}
	got, found, err = s.GetAttachment(ctx, sha)
	if err != nil || !found || got.ObjectLocation != x.ObjectLocation || got.ObjectGeneration != x.Restore.ObjectGeneration() || got.ArchivedAt != nil || got.ArchiveLocation != "" || got.HotDeletedAt != nil {
		t.Fatalf("restored row=%+v found=%v err=%v", got, found, err)
	}
	if _, err := s.RecordAttachmentArchive(ctx, sha, location, 10, now); !errors.Is(err, ErrAttachmentNotArchivable) {
		t.Fatalf("archived with open ref: %v", err)
	}
	if _, err := s.CloseTaskCompleted(ctx, open.ID, "hk:doc research/archive-case", "tester", "done", "restore-close"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.RecordAttachmentArchive(ctx, sha, location, 10, now); err != nil {
		t.Fatalf("archive after grace: %v", err)
	}
	var selected string
	deleted, err := s.MarkAttachmentHotDeleted(ctx, sha, location, hotAt, func(_ context.Context, generation string) error {
		selected = generation
		return nil
	})
	if err != nil || !deleted || selected != got.ObjectGeneration || selected == "" {
		t.Fatalf("next delete selected %q want %q, deleted=%v err=%v", selected, got.ObjectGeneration, deleted, err)
	}
	if _, _, err := s.PutAttachment(ctx, x, 100, 10); !errors.Is(err, ErrAttachmentArchived) {
		t.Fatalf("previous key won with repeated timestamps: %v", err)
	}
}

func coldAttachment(t *testing.T, s *Store) Attachment {
	t.Helper()
	ctx := t.Context()
	task := flowCaseTask(t, s, "implement")
	_, err := s.CloseTaskCompleted(ctx, task.ID, "hk:doc research/archive-case", "tester", "done", "restore-original")
	flowMust(t, err)
	x := Attachment{SHA256: strings.Repeat("d", 64), SizeBytes: 10, MIME: "text/plain", OriginalName: "first.txt", CreatedBy: "node", RefKind: "task", RefID: strconv.FormatInt(task.ID, 10)}
	_, _, err = s.PutAttachment(ctx, x, 10, 1)
	flowMust(t, err)
	now := time.Now().UTC().Add(30 * 24 * time.Hour)
	_, err = s.RecordAttachmentArchive(ctx, x.SHA256, "archive/first.txt", x.SizeBytes, now)
	flowMust(t, err)
	deleted, err := s.MarkAttachmentHotDeleted(ctx, x.SHA256, "archive/first.txt", now, func(context.Context, string) error { return nil })
	if err != nil || !deleted {
		t.Fatalf("hot delete=%v err=%v", deleted, err)
	}
	cold, ok, err := s.GetAttachment(ctx, x.SHA256)
	if err != nil || !ok || cold.HotDeletedAt == nil || cold.ArchivedAt == nil {
		t.Fatalf("cold snapshot=%+v err=%v", cold, err)
	}
	x.Restore = cold.RestoreGeneration()
	return x
}

func checkRestoreUsage(t *testing.T, s *Store, sha string, refs ...string) {
	t.Helper()
	u, err := s.AttachmentUsage(t.Context())
	if err != nil || u.Puts != 2 || u.BytesAdded != 20 || u.TotalBytes != 10 || u.ArchivedBytes != 0 {
		t.Fatalf("usage after initial put and restore=%+v err=%v", u, err)
	}
	for _, id := range refs {
		rows, err := s.ListAttachments(t.Context(), "task", id, 2)
		if err != nil || len(rows) != 1 || rows[0].SHA256 != sha || rows[0].ArchivedAt != nil || rows[0].HotDeletedAt != nil || rows[0].ArchiveLocation != "" {
			t.Fatalf("task %s refs=%+v err=%v", id, rows, err)
		}
	}
}

func attachmentRestoreRaceCase(t *testing.T, s *Store) {
	ctx := t.Context()
	x := coldAttachment(t, s)
	refs := []string{x.RefID}
	start := make(chan struct{})
	results := make(chan error, 2)
	for range 2 {
		task := flowCaseTask(t, s, "implement")
		ref := strconv.FormatInt(task.ID, 10)
		refs = append(refs, ref)
		go func(a Attachment) {
			<-start
			a.RefID = ref
			_, created, err := s.PutAttachment(ctx, a, 10, 2)
			if created {
				t.Error("restore inserted a row")
			}
			results <- err
		}(x)
	}
	close(start)
	for range 2 {
		if err := <-results; err != nil {
			t.Error(err)
		}
	}
	checkRestoreUsage(t, s, x.SHA256, refs...)
}

func attachmentRestoreUploadCase(t *testing.T, s *Store) {
	ctx := t.Context()
	x := coldAttachment(t, s)
	originalRef := x.RefID
	task := flowCaseTask(t, s, "implement")
	x.RefID = strconv.FormatInt(task.ID, 10)
	id := claimRestoreUpload(t, s, x)
	flowMust(t, s.CheckAttachmentCapacity(ctx, 10, 10, 2, x.SHA256))
	if _, _, err := s.FinalizeAttachmentUpload(ctx, id, "stale", x, 10, 2); !errors.Is(err, ErrUploadClaimLost) {
		t.Fatalf("stale claim: %v", err)
	}
	if _, _, err := s.FinalizeAttachmentUpload(ctx, id, "claim", x, 9, 2); !errors.Is(err, ErrAttachmentStorageCap) {
		t.Fatalf("storage cap: %v", err)
	}
	if _, _, err := s.FinalizeAttachmentUpload(ctx, id, "claim", x, 10, 1); !errors.Is(err, ErrAttachmentPutCap) {
		t.Fatalf("put cap: %v", err)
	}
	if _, created, err := s.FinalizeAttachmentUpload(ctx, id, "claim", x, 10, 2); err != nil || created {
		t.Fatalf("finalize restore created=%v err=%v", created, err)
	}
	if row, ok, err := s.GetAttachmentUpload(ctx, id); err != nil || !ok || row.Status != AttachmentUploadDone {
		t.Fatalf("upload=%+v err=%v", row, err)
	}
	checkRestoreUsage(t, s, x.SHA256, originalRef, x.RefID)
}

func claimRestoreUpload(t *testing.T, s *Store, x Attachment) string {
	t.Helper()
	ctx := t.Context()
	now := time.Now().UTC()
	id := strings.Repeat("e", 32)
	u := AttachmentUpload{ID: id, StagingKey: "incoming/" + id, Name: x.OriginalName, MIME: x.MIME, SizeBytes: x.SizeBytes, SHA256: x.SHA256, RefKind: x.RefKind, RefID: x.RefID, CreatedBy: x.CreatedBy, CreatedAt: now, ExpiresAt: now.Add(time.Hour)}
	flowMust(t, s.ReserveAttachmentUpload(ctx, u, 10, 10, 10))
	if ok, err := s.ClaimAttachmentUpload(ctx, id, "claim", now); err != nil || !ok {
		t.Fatalf("claim=%v err=%v", ok, err)
	}
	return id
}

// A completion paused after lookup still owns a reservation. A buffered
// restore of the same sha can consume the last slot while the claim is live.
func attachmentRestoreReservationCase(t *testing.T, s *Store) {
	ctx := t.Context()
	x := coldAttachment(t, s)
	original := x.RefID
	direct := flowCaseTask(t, s, "implement")
	x.RefID = strconv.FormatInt(direct.ID, 10)
	id := claimRestoreUpload(t, s, x)
	buffered := x
	task := flowCaseTask(t, s, "implement")
	buffered.RefID = strconv.FormatInt(task.ID, 10)
	if err := s.CheckAttachmentCapacity(ctx, 1, 10, 2, strings.Repeat("b", 64)); !errors.Is(err, ErrAttachmentStorageCap) {
		t.Fatalf("unrelated sha spent the reservation: %v", err)
	}
	other := AttachmentUpload{ID: strings.Repeat("a", 32), SHA256: x.SHA256, SizeBytes: 10, CreatedBy: x.CreatedBy}
	if err := s.ReserveAttachmentUpload(ctx, other, 10, 10, 10); !errors.Is(err, ErrAttachmentStagingCap) {
		t.Fatalf("second physical staging object bypassed its limit: %v", err)
	}
	flowMust(t, s.CheckAttachmentCapacity(ctx, 10, 10, 2, x.SHA256))
	if _, created, err := s.PutAttachment(ctx, buffered, 10, 2); err != nil || created {
		t.Fatalf("buffered restore created=%v err=%v", created, err)
	}
	if err := s.CheckAttachmentCapacity(ctx, 1, 11, 3, strings.Repeat("b", 64)); err != nil {
		t.Fatalf("hot bytes double charged while completing: %v", err)
	}
	if _, created, err := s.FinalizeAttachmentUpload(ctx, id, "claim", x, 10, 2); err != nil || created {
		t.Fatalf("late completion created=%v err=%v", created, err)
	}
	checkRestoreUsage(t, s, x.SHA256, original, buffered.RefID, x.RefID)
}
