package attachments

import (
	"bytes"
	"context"
	"crypto/sha256"
	"errors"
	"fmt"
	"io"
	"log"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/handoffkeep/internal/store"
)

// archiveManager builds a manager over one stored blob whose hot object is
// present, in the given mode.
func archiveManager(t *testing.T, mode ArchiveMode) (*Manager, *fakeDB, *fakeObjects, string) {
	t.Helper()
	db := &fakeDB{rows: map[string]store.Attachment{}}
	objs := &fakeObjects{objects: map[string][]byte{}}
	sha := strings.Repeat("a", 64)
	db.rows[sha] = store.Attachment{SHA256: sha, SizeBytes: 5, MIME: "text/plain", OriginalName: "a.txt"}
	objs.objects[key(sha)] = []byte("hello")
	m := &Manager{Store: db, Objects: objs, Enabled: true, ArchiveMode: mode}
	return m, db, objs, sha
}

func TestArchiveModeOffRefuses(t *testing.T) {
	m, db, objs, sha := archiveManager(t, ArchiveModeOff)
	_, err := m.Archive(t.Context(), sha, "fleet-artifacts/archive/tasks/1/attachments/x-a.txt", 5)
	if !errors.Is(err, ErrArchiveOff) {
		t.Fatalf("err=%v, want ErrArchiveOff", err)
	}
	if db.rows[sha].ArchivedAt != nil || db.rows[sha].ArchiveLocation != "" {
		t.Fatalf("mode off recorded %+v", db.rows[sha])
	}
	if _, ok := objs.objects[key(sha)]; !ok {
		t.Fatal("mode off deleted the hot object")
	}
}

func TestArchiveModeRecordKeepsHotCopy(t *testing.T) {
	m, db, objs, sha := archiveManager(t, ArchiveModeRecord)
	const location = "fleet-artifacts/archive/tasks/1/attachments/x-a.txt"
	rec, err := m.Archive(t.Context(), sha, location, 5)
	if err != nil {
		t.Fatal(err)
	}
	if rec.ArchivedAt.IsZero() || rec.Location != location || rec.HotDeleted {
		t.Fatalf("record mode result %+v", rec)
	}
	row := db.rows[sha]
	if row.ArchivedAt == nil || row.ArchiveLocation != location || row.HotDeletedAt != nil {
		t.Fatalf("stored row %+v", row)
	}
	if _, ok := objs.objects[key(sha)]; !ok {
		t.Fatal("record mode deleted the hot object")
	}
	// A repeat with the same location answers the recorded result.
	again, err := m.Archive(t.Context(), sha, location, 5)
	if err != nil {
		t.Fatal(err)
	}
	if !again.ArchivedAt.Equal(rec.ArchivedAt) || again.Location != location || again.HotDeleted {
		t.Fatalf("repeat %+v, first %+v", again, rec)
	}
}

func TestArchiveModeOnDeletesHotCopy(t *testing.T) {
	m, db, objs, sha := archiveManager(t, ArchiveModeOn)
	const location = "fleet-artifacts/archive/tasks/1/attachments/x-a.txt"
	rec, err := m.Archive(t.Context(), sha, location, 5)
	if err != nil {
		t.Fatal(err)
	}
	if !rec.HotDeleted {
		t.Fatalf("mode on did not delete: %+v", rec)
	}
	if _, ok := objs.objects[key(sha)]; ok {
		t.Fatal("hot object still present")
	}
	if db.rows[sha].HotDeletedAt == nil {
		t.Fatal("hot delete not recorded")
	}
	again, err := m.Archive(t.Context(), sha, location, 5)
	if err != nil {
		t.Fatal(err)
	}
	if !again.HotDeleted || !again.ArchivedAt.Equal(rec.ArchivedAt) {
		t.Fatalf("repeat %+v, first %+v", again, rec)
	}
}

// TestArchiveHotDeleteRetriedAfterFailure is the design's never-silent rule: a
// failed delete answers hot_deleted=false, logs the failure and leaves the row
// unmarked, so the next archive call for that sha deletes it.
func TestArchiveHotDeleteRetriedAfterFailure(t *testing.T) {
	m, db, objs, sha := archiveManager(t, ArchiveModeOn)
	objs.deleteErr = errors.New("object store down")
	const location = "fleet-artifacts/archive/tasks/1/attachments/x-a.txt"
	var logged bytes.Buffer
	log.SetOutput(&logged)
	defer log.SetOutput(os.Stderr)

	rec, err := m.Archive(t.Context(), sha, location, 5)
	if err != nil {
		t.Fatalf("a failed delete is not an archive failure: %v", err)
	}
	if rec.HotDeleted {
		t.Fatal("failed delete reported hot_deleted")
	}
	if db.rows[sha].HotDeletedAt != nil {
		t.Fatal("failed delete marked the row")
	}
	if !strings.Contains(logged.String(), "attach.archive.hot_delete_failed") {
		t.Fatalf("failure not logged: %q", logged.String())
	}
	if _, ok := objs.objects[key(sha)]; !ok {
		t.Fatal("failed delete removed the object")
	}

	objs.deleteErr = nil
	rec, err = m.Archive(t.Context(), sha, location, 5)
	if err != nil {
		t.Fatal(err)
	}
	if !rec.HotDeleted {
		t.Fatal("retry did not delete")
	}
	if _, ok := objs.objects[key(sha)]; ok {
		t.Fatal("object still present after retry")
	}
	if db.rows[sha].HotDeletedAt == nil {
		t.Fatal("retry did not record the delete")
	}
}

func TestArchivedReadsReportLocation(t *testing.T) {
	m, db, _, sha := archiveManager(t, ArchiveModeRecord)
	const location = "fleet-artifacts/archive/tasks/1/attachments/x-a.txt"
	if rec, err := m.Archive(t.Context(), sha, location, 5); err != nil || rec.Location != location {
		t.Fatalf("archive %+v err=%v", rec, err)
	}
	// The archived record is checked before the object store is touched.
	ctx := context.Background()
	var archived *ArchivedError
	if _, _, err := m.Get(ctx, sha); !errors.As(err, &archived) || archived.Location != location || archived.SHA256 != sha {
		t.Fatalf("Get err=%v", err)
	}
	if _, err := m.Presign(ctx, sha); !errors.As(err, &archived) || archived.Location != location {
		t.Fatalf("Presign err=%v", err)
	}
	if _, err := m.PresignDownload(ctx, sha, "attachment"); !errors.As(err, &archived) || archived.Location != location {
		t.Fatalf("PresignDownload err=%v", err)
	}
	if row := db.rows[sha]; row.ArchivedAt == nil {
		t.Fatal("row lost its archive record")
	}
}

// TestUploadRefusalReasonNamesAttachmentArchived: a completion whose sha is
// recorded but still awaiting deletion is refused for this upload.
func TestUploadRefusalReasonNamesAttachmentArchived(t *testing.T) {
	reason, refusable := uploadRefusalReason(store.ErrAttachmentArchived)
	if !refusable || reason != "attachment_archived" {
		t.Fatalf("reason=%q refusable=%t", reason, refusable)
	}
}

// TestPutToAnArchivedBlobIsRefused: a record awaiting deletion
// cannot gain a new ref.
func TestPutToAnArchivedBlobIsRefused(t *testing.T) {
	m, db, _, _ := archiveManager(t, ArchiveModeRecord)
	m.Config = Config{MaxBytes: 1000, StorageCap: 1 << 20, PutCap: 100, GetCap: 100, Allow: map[string]bool{"text/plain": true}}
	body := []byte("hello")
	sha := fmt.Sprintf("%x", sha256.Sum256(body))
	at := time.Now().UTC()
	db.rows[sha] = store.Attachment{SHA256: sha, SizeBytes: int64(len(body)), MIME: "text/plain", OriginalName: "a.txt",
		ArchivedAt: &at, ArchiveLocation: "fleet-artifacts/archive/tasks/1/attachments/a.txt"}
	if _, _, err := m.Put(t.Context(), "node", "a.txt", "text/plain", "task:1", body); !errors.Is(err, store.ErrAttachmentArchived) {
		t.Fatalf("put on an archived blob err=%v, want store.ErrAttachmentArchived", err)
	}
}

func TestRestoreVerifiedAttachment(t *testing.T) {
	for _, path := range []string{"put", "buffered", "streamed"} {
		t.Run(path, func(t *testing.T) {
			ctx := t.Context()
			m, db, objs := newUploadManager(t)
			m.ArchiveMode = ArchiveModeOn
			body := []byte("\x89PNG\r\n\x1a\nhello")
			sha := shaOf(body)
			if _, _, err := m.Put(ctx, "node", "first.png", "image/png", "task:1", body); err != nil {
				t.Fatal(err)
			}
			if _, err := m.Archive(ctx, sha, "archive/first.png", int64(len(body))); err != nil {
				t.Fatal(err)
			}
			// A failed commit may have left an object. It must be overwritten.
			objs.objects[hotKey(sha, db.rows[sha].RestoreGeneration().ObjectGeneration())] = []byte("stale")
			var x store.Attachment
			var created bool
			var err error
			if path == "put" {
				x, created, err = m.Put(ctx, "other", "second.png", "image/png", "task:2", body)
			} else {
				tk := begin(t, m, "other", "second.png", "image/png", body, "task:2")
				clientPUT(objs, tk, body)
				if path == "streamed" {
					row := db.uploads[tk.UploadID]
					row.Status, row.ClaimNonce = store.AttachmentUploadCompleting, "claim"
					db.uploads[row.ID] = row
					x, created, err = m.completeStreamed(ctx, row, func(e error) (store.Attachment, bool, error) {
						t.Fatal(e)
						return store.Attachment{}, false, e
					}, func(reason string) (store.Attachment, bool, error) {
						t.Fatal(reason)
						return store.Attachment{}, false, nil
					})
				} else {
					x, created, err = m.CompleteUpload(ctx, "other", tk.UploadID)
				}
			}
			if err != nil || created || x.ArchivedAt != nil || x.HotDeletedAt != nil || x.ArchiveLocation != "" || x.OriginalName != "first.png" || x.RefID != "2" {
				t.Fatalf("restore=%+v created=%v err=%v", x, created, err)
			}
			_, r, err := m.Get(ctx, sha)
			if err != nil {
				t.Fatal(err)
			}
			defer r.Close()
			got, err := io.ReadAll(r)
			if err != nil || !bytes.Equal(got, body) {
				t.Fatalf("read back %q err=%v", got, err)
			}
		})
	}
}

// Resume the first call immediately before it asks the store to delete.
type pausedArchive struct {
	*fakeDB
	beforeDelete func()
}

func (p pausedArchive) RecordAttachmentArchive(ctx context.Context, sha, location string, size int64, now time.Time) (store.AttachmentArchive, error) {
	rec, err := p.fakeDB.RecordAttachmentArchive(ctx, sha, location, size, now)
	if err == nil {
		p.beforeDelete()
	}
	return rec, err
}

func TestStaleArchiveCannotDeleteRestoredObject(t *testing.T) {
	ctx := t.Context()
	m, db, objs := newUploadManager(t)
	m.ArchiveMode = ArchiveModeOn
	body := []byte("hello")
	sha := shaOf(body)
	const location = "archive/first.txt"
	if _, _, err := m.Put(ctx, "node", "first.txt", "text/plain", "task:1", body); err != nil {
		t.Fatal(err)
	}
	stale := *m
	stale.Store = pausedArchive{db, func() {
		if rec, err := m.Archive(ctx, sha, location, 5); err != nil || !rec.HotDeleted {
			t.Fatalf("second archive=%+v err=%v", rec, err)
		}
		if _, _, err := m.Put(ctx, "node", "first.txt", "text/plain", "task:2", body); err != nil {
			t.Fatal(err)
		}
	}}
	if _, err := stale.Archive(ctx, sha, location, 5); err != nil {
		t.Fatal(err)
	}
	if _, ok := objs.objects[hotKey(sha, db.rows[sha].ObjectGeneration)]; !ok {
		t.Fatal("stale archive deleted the restored object")
	}
	_, r, err := m.Get(ctx, sha)
	if err != nil {
		t.Fatal(err)
	}
	defer r.Close()
	got, err := io.ReadAll(r)
	if err != nil || !bytes.Equal(got, body) {
		t.Fatalf("read back %q err=%v", got, err)
	}
}

func TestRestorePreflightRefusesBeforeObjectWrite(t *testing.T) {
	for _, capErr := range []error{store.ErrAttachmentStorageCap, store.ErrAttachmentPutCap} {
		t.Run(capErr.Error(), func(t *testing.T) {
			m, db, objs := newUploadManager(t)
			body := []byte("hello")
			sha := shaOf(body)
			at := m.now()
			db.rows[sha] = store.Attachment{SHA256: sha, SizeBytes: 5, ArchivedAt: &at, HotDeletedAt: &at, ArchiveLocation: "archive/first.txt"}
			db.capErr = capErr
			if _, _, err := m.Put(t.Context(), "node", "first.txt", "text/plain", "task:1", body); !errors.Is(err, capErr) {
				t.Fatalf("put err=%v, want %v", err, capErr)
			}
			if objs.puts != 0 || db.puts != 0 || db.rows[sha].HotDeletedAt == nil {
				t.Fatal("capacity refusal wrote bytes or changed the cold row")
			}
		})
	}
}

// Run the other writer after returning a cold snapshot, before preflight.
type delayedRestore struct {
	*fakeDB
	afterLookup  func()
	beforeCommit func()
}

func (d delayedRestore) GetAttachment(ctx context.Context, sha string) (store.Attachment, bool, error) {
	x, ok, err := d.fakeDB.GetAttachment(ctx, sha)
	if d.afterLookup != nil {
		d.afterLookup()
	}
	return x, ok, err
}

// This fixture has a single sha. Only hot rows consume storage, and
// before the late commit each prior metadata write was a charged put.
func (d delayedRestore) CheckAttachmentCapacity(_ context.Context, size, storageCap, putCap int64, sha string) error {
	d.mu.Lock()
	defer d.mu.Unlock()
	var used int64
	for _, x := range d.rows {
		if x.HotDeletedAt == nil {
			used += x.SizeBytes
		}
	}
	for _, u := range d.uploads {
		if u.Status == store.AttachmentUploadCompleting && u.SHA256 != sha {
			used += u.SizeBytes
		}
	}
	if used+size > storageCap {
		return store.ErrAttachmentStorageCap
	}
	if int64(d.puts)+1 > putCap {
		return store.ErrAttachmentPutCap
	}
	return nil
}

func (d delayedRestore) PutAttachment(ctx context.Context, x store.Attachment, storageCap, putCap int64) (store.Attachment, bool, error) {
	if d.beforeCommit != nil {
		d.beforeCommit()
	}
	return d.fakeDB.PutAttachment(ctx, x, storageCap, putCap)
}

func restoreSetup(t *testing.T) (*Manager, *fakeDB, *fakeObjects, []byte) {
	t.Helper()
	m, db, objs := newUploadManager(t)
	m.ArchiveMode = ArchiveModeOn
	body := []byte("hello")
	if _, _, err := m.Put(t.Context(), "node", "first.txt", "text/plain", "task:1", body); err != nil {
		t.Fatal(err)
	}
	if _, err := m.Archive(t.Context(), shaOf(body), "archive/first.txt", 5); err != nil {
		t.Fatal(err)
	}
	return m, db, objs, body
}

func TestRestoreAfterLastCapacitySlot(t *testing.T) {
	for _, tc := range []struct {
		err    error
		upload bool
	}{{store.ErrAttachmentPutCap, false}, {store.ErrAttachmentStorageCap, true}} {
		t.Run(tc.err.Error(), func(t *testing.T) {
			ctx := t.Context()
			m, db, objs, body := restoreSetup(t)
			var id string
			if tc.upload {
				tk := begin(t, m, "node", "second.txt", "text/plain", body, "task:2")
				clientPUT(objs, tk, body)
				id = tk.UploadID
			}
			m.Config.PutCap = 2 // original put and a single restore
			if tc.upload {
				m.Config.StorageCap = int64(len(body))
			}
			late := *m
			m.Store = delayedRestore{fakeDB: db}
			won := false
			late.Store = delayedRestore{fakeDB: db, afterLookup: func() {
				if won {
					return
				}
				if u, _, _ := db.GetAttachmentUpload(ctx, id); tc.upload && u.Status != store.AttachmentUploadCompleting {
					t.Fatal("the reservation must still be completing")
				}
				if _, _, err := m.Put(ctx, "node", "first.txt", "text/plain", "task:1", body); err != nil {
					t.Fatal(err)
				}
				won = true
			}}
			var x store.Attachment
			var err error
			if tc.upload {
				x, _, err = late.CompleteUpload(ctx, "node", id)
			} else {
				x, _, err = late.Put(ctx, "node", "second.txt", "text/plain", "task:2", body)
			}
			if err != nil || x.RefID != "2" || objs.puts != 2 {
				t.Fatalf("late ref=%s writes=%d err=%v", x.RefID, objs.puts, err)
			}
			if u, _, _ := db.GetAttachmentUpload(ctx, id); tc.upload && u.Status != store.AttachmentUploadDone {
				t.Fatal("dedup did not consume the upload claim")
			}
		})
	}
}

func TestRestoreLosesPublicationToAnotherArchive(t *testing.T) {
	ctx := t.Context()
	m, db, objs, body := restoreSetup(t)
	sha := shaOf(body)
	late := *m
	// The same location can be reused. Only the deletion generation changes.
	next := db.rows[sha].HotDeletedAt.Add(time.Hour)
	m.Now = func() time.Time { return next }
	ran := false
	late.Store = delayedRestore{fakeDB: db, beforeCommit: func() {
		if ran {
			t.Fatal("unexpected second publication attempt")
		}
		ran = true
		if _, _, err := m.Put(ctx, "node", "first.txt", "text/plain", "task:1", body); err != nil {
			t.Fatal(err)
		}
		if rec, err := m.Archive(ctx, sha, "archive/first.txt", 5); err != nil || !rec.HotDeleted {
			t.Fatalf("re-archive=%+v err=%v", rec, err)
		}
	}}
	if _, _, err := late.Put(ctx, "node", "second.txt", "text/plain", "task:2", body); !errors.Is(err, store.ErrAttachmentArchived) {
		t.Fatalf("stale publication err=%v, want attachment_archived", err)
	}
	row := db.rows[sha]
	if !ran || row.ArchivedAt == nil || row.HotDeletedAt == nil || !row.HotDeletedAt.Equal(next) || row.ArchiveLocation != "archive/first.txt" || row.RefID != "1" {
		t.Fatalf("stale commit changed the second archive: %+v", row)
	}
	if _, exists := objs.objects[hotKey(sha, row.ObjectGeneration)]; exists {
		t.Fatal("re-archive did not delete the shared key")
	}
	var archived *ArchivedError
	if _, _, err := m.Get(ctx, sha); !errors.As(err, &archived) {
		t.Fatalf("get after stale publication: %v", err)
	}
}

// The backend accepted the first delete but did not apply it before timeout.
type queuedDeleteObjects struct {
	*fakeObjects
	queued string
	signed string
}

func (q *queuedDeleteObjects) Presign(ctx context.Context, k string, ttl time.Duration) (string, error) {
	q.signed = k
	return q.fakeObjects.Presign(ctx, k, ttl)
}

func (q *queuedDeleteObjects) PresignDownload(ctx context.Context, k string, ttl time.Duration, _ string) (string, error) {
	return q.Presign(ctx, k, ttl)
}

func (q *queuedDeleteObjects) Delete(ctx context.Context, k string) error {
	if q.queued == "" {
		q.queued = k
		return context.DeadlineExceeded
	}
	return q.fakeObjects.Delete(ctx, k)
}

func TestRestoreSurvivesLateBackendDelete(t *testing.T) {
	ctx := t.Context()
	m, db, objects := newUploadManager(t)
	m.ArchiveMode = ArchiveModeOn
	// Exercise two restores even if the stored timestamps repeat.
	at := m.now()
	m.Now = func() time.Time { return at }
	queue := &queuedDeleteObjects{fakeObjects: objects}
	m.Objects = queue
	body := []byte("hello")
	sha := shaOf(body)
	put := func() {
		t.Helper()
		if _, _, err := m.Put(ctx, "node", "first.txt", "text/plain", "task:1", body); err != nil {
			t.Fatal(err)
		}
	}
	put()
	for cycle := range 2 {
		queue.queued = ""
		rec, err := m.Archive(ctx, sha, "archive/first.txt", 5)
		if err != nil || rec.HotDeleted || queue.queued == "" {
			t.Fatalf("timeout record=%+v err=%v", rec, err)
		}
		rec, err = m.Archive(ctx, sha, "archive/first.txt", 5)
		if err != nil || !rec.HotDeleted {
			t.Fatalf("retry record=%+v err=%v", rec, err)
		}
		if _, ok := objects.objects[queue.queued]; ok {
			t.Fatalf("retry left the old generation in cycle %d", cycle)
		}
		put()
		if err := objects.Delete(ctx, queue.queued); err != nil {
			t.Fatal(err)
		}
		if _, err := m.Presign(ctx, sha); err != nil || !bytes.Equal(objects.objects[queue.signed], body) {
			t.Fatalf("signed stale key after cycle %d: %v", cycle, err)
		}
		queue.signed = ""
		if _, err := m.PresignDownload(ctx, sha, "attachment"); err != nil || !bytes.Equal(objects.objects[queue.signed], body) {
			t.Fatalf("signed stale download after cycle %d: %v", cycle, err)
		}
		_, r, err := m.Get(ctx, sha)
		if err != nil {
			t.Fatalf("late delete removed restored bytes on cycle %d: %v", cycle, err)
		}
		got, err := io.ReadAll(r)
		r.Close()
		if err != nil || !bytes.Equal(got, body) || db.rows[sha].HotDeletedAt != nil {
			t.Fatalf("cycle %d got=%q err=%v", cycle, got, err)
		}
	}
}
