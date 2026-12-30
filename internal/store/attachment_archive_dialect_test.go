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
	registerTaskAreaCase("attachments/restore-fetch", attachmentFetchCase)
	registerTaskAreaCase("attachments/restore-upload", attachmentRestoreUploadCase)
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
	rec, err := s.RecordAttachmentArchive(ctx, sha, location, 10, now.Add(789*time.Nanosecond))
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
	if deleted, err := s.MarkAttachmentHotDeleted(ctx, sha, location, rec.ArchivedAt, now, func(context.Context) error { return fail }); deleted || !errors.Is(err, fail) {
		t.Fatalf("delete failure: deleted=%v err=%v", deleted, err)
	}
	cold, _, err := s.GetAttachment(ctx, sha)
	if err != nil || cold.HotDeletedAt != nil || cold.ArchiveLocation != location {
		t.Fatalf("failed delete changed row: %+v err=%v", cold, err)
	}
	unexpected := func(context.Context) error {
		t.Fatal("stale archive deleted the restored object")
		return nil
	}
	if _, err := s.MarkAttachmentHotDeleted(ctx, sha, "other", rec.ArchivedAt, now, unexpected); err != nil {
		t.Fatal(err)
	}
	hotAt := now.Add(2 * time.Hour)
	if _, err := s.MarkAttachmentHotDeleted(ctx, sha, location, rec.ArchivedAt, hotAt, func(context.Context) error { return nil }); err != nil {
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
	if deleted, err := s.MarkAttachmentHotDeleted(ctx, sha, location, rec.ArchivedAt, now, unexpected); err != nil || deleted {
		t.Fatalf("stale delete=%v err=%v", deleted, err)
	}
	got, found, err = s.GetAttachment(ctx, sha)
	if err != nil || !found || got.ObjectLocation != x.ObjectLocation || got.ArchivedAt != nil || got.ArchiveLocation != "" || got.HotDeletedAt != nil {
		t.Fatalf("restored row=%+v found=%v err=%v", got, found, err)
	}
	if _, err := s.RecordAttachmentArchive(ctx, sha, location, 10, now); !errors.Is(err, ErrAttachmentNotArchivable) {
		t.Fatalf("archived with open ref: %v", err)
	}
	if _, err := s.CloseTaskCompleted(ctx, open.ID, "hk:doc research/archive-case", "tester", "done", "restore-close"); err != nil {
		t.Fatal(err)
	}
	// The second record reuses the same location. Even a completed mark
	// belongs only to the call that recorded that particular cycle.
	later := now.Add(24 * time.Hour)
	next, err := s.RecordAttachmentArchive(ctx, sha, location, 10, later.Add(789*time.Nanosecond))
	if err != nil || !next.ArchivedAt.Equal(later) {
		t.Fatalf("archive after grace: %+v err=%v", next, err)
	}
	stale := func() {
		t.Helper()
		if deleted, err := s.MarkAttachmentHotDeleted(ctx, sha, location, rec.ArchivedAt, later, unexpected); err != nil || deleted {
			t.Fatalf("older record matched reused location: deleted=%v err=%v", deleted, err)
		}
	}
	stale()
	calls := 0
	deleted, err := s.MarkAttachmentHotDeleted(ctx, sha, location, next.ArchivedAt, later, func(context.Context) error {
		calls++
		return nil
	})
	if err != nil || !deleted || calls != 1 {
		t.Fatalf("current record deleted=%v calls=%d err=%v", deleted, calls, err)
	}
	stale()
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
	rec, err := s.RecordAttachmentArchive(ctx, x.SHA256, "archive/first.txt", x.SizeBytes, now)
	flowMust(t, err)
	deleted, err := s.MarkAttachmentHotDeleted(ctx, x.SHA256, "archive/first.txt", rec.ArchivedAt, now, func(context.Context) error { return nil })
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
	now := time.Now().UTC()
	id := strings.Repeat("e", 32)
	u := AttachmentUpload{ID: id, StagingKey: "incoming/" + id, Name: x.OriginalName, MIME: x.MIME, SizeBytes: x.SizeBytes, SHA256: x.SHA256, RefKind: x.RefKind, RefID: x.RefID, CreatedBy: x.CreatedBy, CreatedAt: now, ExpiresAt: now.Add(time.Hour)}
	flowMust(t, s.ReserveAttachmentUpload(ctx, u, 10, 10, 10))
	if ok, err := s.ClaimAttachmentUpload(ctx, id, "claim", now); err != nil || !ok {
		t.Fatalf("claim=%v err=%v", ok, err)
	}
	flowMust(t, s.CheckAttachmentCapacity(ctx, 10, 10, 2, id))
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

func attachmentFetchCase(t *testing.T, s *Store) {
	ctx := t.Context()
	a := coldAttachment(t, s)
	sha := a.SHA256
	originalRef := a.RefID
	state := func(want string, attempts int) RestoreStatus {
		x, err := s.RestoreStatus(ctx, sha)
		if err != nil || x.State != want || x.Attempts != attempts {
			t.Fatalf("want %s/%d got %+v %v", want, attempts, x, err)
		}
		return x
	}
	ask := func(want string) {
		x, err := s.RequestRestore(ctx, sha, "node")
		if err != nil || x.State != want {
			t.Fatalf("request=%+v err=%v", x, err)
		}
	}
	claim := func() *RestoreClaim {
		x, err := s.ClaimRestore(ctx, "node")
		flowMust(t, err)
		return x
	}
	if _, err := s.RequestRestore(ctx, strings.Repeat("f", 64), "node"); !errors.Is(err, ErrAttachmentNotFound) {
		t.Fatal(err)
	}
	if _, err := s.RestoreStatus(ctx, sha); !errors.Is(err, ErrAttachmentNotFound) {
		t.Fatal(err)
	}
	ask("waiting")
	ask("waiting")
	state("waiting", 0)
	results := make(chan *RestoreClaim, 2)
	for range 2 {
		go func() {
			x, err := s.ClaimRestore(ctx, "node")
			if err != nil {
				t.Errorf("claim: %v", err)
			}
			results <- x
		}()
	}
	x, y := <-results, <-results
	if x == nil {
		x, y = y, x
	}
	if x == nil || y != nil || x.Location != "archive/first.txt" || x.SizeBytes != 10 || x.OriginalName != a.OriginalName || x.MIME != a.MIME {
		t.Fatalf("claims %+v %+v", x, y)
	}
	ask("copying")
	state("copying", 1)
	if err := s.FailRestore(ctx, sha, "wrong", "read_failed"); !errors.Is(err, ErrRestoreClaimLost) {
		t.Fatal(err)
	}
	flowMust(t, s.FailRestore(ctx, sha, x.Nonce, "read_failed"))
	if state("failed", 1).Reason != "read_failed" {
		t.Fatal("reason")
	}
	if err := s.FailRestore(ctx, sha, x.Nonce, "read_failed"); !errors.Is(err, ErrRestoreClaimLost) {
		t.Fatal(err)
	}
	ask("waiting")
	for i := 1; i <= 5; i++ {
		next := claim()
		if next == nil || next.Nonce == x.Nonce || next.Attempts != i {
			t.Fatalf("reclaim %+v", next)
		}
		x = next
		_, err := s.db().Exec(ctx, s.orderSQL(`UPDATE attachment_restores SET lease_until=$1 WHERE sha256=$2`), time.Now().UTC().Add(-time.Minute), sha)
		flowMust(t, err)
	}
	if claim() != nil || state("failed", 5).Reason != "attempts_exhausted" {
		t.Fatal("attempt limit")
	}
	a, _, err := s.GetAttachment(ctx, sha)
	flowMust(t, err)
	writes := 0
	w := RestoreWrite{Hold: 60 * 24 * time.Hour, Write: func(context.Context) error { writes++; return nil }}
	for _, capErr := range []error{ErrAttachmentStorageCap, ErrAttachmentPutCap} {
		ask("waiting")
		w.Nonce = claim().Nonce
		storage, puts := int64(100), int64(10)
		if capErr == ErrAttachmentStorageCap {
			storage = 0
		} else {
			puts = 1
		}
		if err = s.WriteRestore(ctx, a, storage, puts, w); !errors.Is(err, capErr) || state("failed", 1).Reason != capErr.Error() {
			t.Fatalf("cap: %v", err)
		}
	}
	ask("waiting")
	x = claim()
	if err = s.WriteRestore(ctx, a, 100, 10, w); !errors.Is(err, ErrRestoreClaimLost) || writes != 0 {
		t.Fatalf("stale: %v writes=%d", err, writes)
	}
	w.Nonce = x.Nonce
	old := a
	old.ArchivedAt = new(a.ArchivedAt.Add(-time.Hour))
	if err = s.WriteRestore(ctx, old, 100, 10, w); !errors.Is(err, ErrRestoreClaimLost) || writes != 0 {
		t.Fatalf("stale generation: %v", err)
	}
	state("copying", 1)
	flowMust(t, s.WriteRestore(ctx, a, 100, 10, w))
	if writes != 1 {
		t.Fatalf("writes=%d", writes)
	}
	state("done", 1)
	if err = s.WriteRestore(ctx, a, 100, 10, w); !errors.Is(err, ErrRestoreClaimLost) {
		t.Fatalf("repeated content: %v", err)
	}
	ask("hot")
	checkRestoreUsage(t, s, sha, originalRef)
	now := time.Now().UTC()
	for i, d := range []time.Duration{30 * 24 * time.Hour, 61 * 24 * time.Hour} {
		rows, _, err := s.ListAttachmentArchiveCandidates(ctx, 10, "", now.Add(d))
		if err != nil || len(rows) != i {
			t.Fatalf("after %v: %+v %v", d, rows, err)
		}
	}
	later := now.Add(62 * 24 * time.Hour)
	rec, err := s.RecordAttachmentArchive(ctx, sha, "archive/again", 10, later)
	flowMust(t, err)
	var hotUntil *time.Time
	flowMust(t, s.db().QueryRow(ctx, s.orderSQL(`SELECT hot_until FROM attachments WHERE sha256=$1`), sha).Scan(&hotUntil))
	if hotUntil != nil {
		t.Fatalf("archive kept hold: %v", hotUntil)
	}
	if _, err = s.RequestRestore(ctx, sha, "node"); !errors.Is(err, ErrAttachmentArchived) {
		t.Fatal(err)
	}
	_, err = s.MarkAttachmentHotDeleted(ctx, sha, rec.Location, rec.ArchivedAt, later, func(context.Context) error { return nil })
	flowMust(t, err)
	if err = s.WriteRestore(ctx, a, 100, 10, w); !errors.Is(err, ErrRestoreClaimLost) || writes != 1 {
		t.Fatalf("stale cycle: %v", err)
	}
	ask("waiting")
	state("waiting", 0)
	x = claim()
	a, _, err = s.GetAttachment(ctx, sha)
	flowMust(t, err)
	a.Restore = a.RestoreGeneration()
	a.RefKind, a.RefID = "task", originalRef
	_, _, err = s.PutAttachment(ctx, a, 100, 10)
	flowMust(t, err)
	w.Nonce = x.Nonce
	flowMust(t, s.WriteRestore(ctx, a, 100, 10, w))
	if writes != 1 || claim() != nil {
		t.Fatal("plain PUT was overwritten")
	}
	state("done", 1)
}
