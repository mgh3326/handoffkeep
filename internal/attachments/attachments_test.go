package attachments

import (
	"bytes"
	"context"
	"errors"
	"io"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mgh3326/handoffkeep/internal/guard"
	"github.com/mgh3326/handoffkeep/internal/store"
)

type fakeObjects struct {
	mu          sync.Mutex
	puts, stats int
	fail        bool
	objects     map[string][]byte
	headSizes   map[string]int64
	// modified overrides a key's last-modified time; unset keys count as now.
	modified map[string]time.Time
	// deleteErr makes Delete fail while it is set.
	deleteErr error
	// beforePut, when set, runs before each Put stores its object. A test uses
	// it to overwrite the staging object between verify and promote.
	beforePut func(key string)
}

func TestDefaultMaxBytesMatchesOCIPutObjectSingleObjectLimit(t *testing.T) {
	if DefaultMaxBytes != 50<<30 {
		t.Fatalf("DefaultMaxBytes=%d, want 50 GiB", DefaultMaxBytes)
	}
}

func (f *fakeObjects) Stat(_ context.Context, k string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.stats++
	if _, ok := f.objects[k]; ok {
		return nil
	}
	return ErrObjectNotFound
}
func (f *fakeObjects) Put(_ context.Context, k string, r io.Reader, _ int64, _ string) error {
	f.mu.Lock()
	f.puts++
	fail, hook := f.fail, f.beforePut
	f.mu.Unlock()
	if fail {
		return errors.New("down")
	}
	if hook != nil {
		hook(k)
	}
	b, _ := io.ReadAll(r)
	f.mu.Lock()
	defer f.mu.Unlock()
	f.objects[k] = b
	return nil
}
func (f *fakeObjects) Get(_ context.Context, k string) (io.ReadCloser, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b, ok := f.objects[k]
	if !ok {
		return nil, ErrObjectNotFound
	}
	return io.NopCloser(bytes.NewReader(b)), nil
}
func (f *fakeObjects) Presign(context.Context, string, time.Duration) (string, error) {
	return "https://fake.invalid", nil
}
func (f *fakeObjects) PresignPut(_ context.Context, k string, _ time.Duration, _ int64) (string, error) {
	return "https://fake.invalid/put/" + k + "?sig=test", nil
}
func (f *fakeObjects) Head(_ context.Context, k string) (ObjectInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	b, ok := f.objects[k]
	if !ok {
		return ObjectInfo{}, ErrObjectNotFound
	}
	size, overridden := f.headSizes[k]
	if !overridden {
		size = int64(len(b))
	}
	return ObjectInfo{Key: k, Size: size, Modified: f.modifiedAt(k)}, nil
}
func (f *fakeObjects) Delete(_ context.Context, k string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.deleteErr != nil {
		return f.deleteErr
	}
	delete(f.objects, k)
	return nil
}
func (f *fakeObjects) Copy(_ context.Context, src, dst string) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	b, ok := f.objects[src]
	if !ok {
		return ErrObjectNotFound
	}
	f.objects[dst] = b
	return nil
}
func (f *fakeObjects) List(_ context.Context, prefix string) ([]ObjectInfo, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	var out []ObjectInfo
	for k, b := range f.objects {
		if strings.HasPrefix(k, prefix) {
			out = append(out, ObjectInfo{Key: k, Size: int64(len(b)), Modified: f.modifiedAt(k)})
		}
	}
	return out, nil
}
func (f *fakeObjects) modifiedAt(k string) time.Time {
	if t, ok := f.modified[k]; ok {
		return t
	}
	return time.Now().UTC()
}

type fakeDB struct {
	mu       sync.Mutex
	rows     map[string]store.Attachment
	puts     int
	capErr   error
	hideGet  bool
	uploads  map[string]store.AttachmentUpload
	listKind string
	listID   string
}

func (f *fakeDB) ReserveAttachmentUpload(_ context.Context, u store.AttachmentUpload, stagingCap, clientCap, storageCap int64) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.uploads == nil {
		f.uploads = map[string]store.AttachmentUpload{}
	}
	return reserveFake(f.uploads, committedFake(f.rows), u, stagingCap, clientCap, storageCap)
}
func (f *fakeDB) ListUnreleasedAttachmentUploads(_ context.Context, createdBefore time.Time, limit int) ([]store.AttachmentUpload, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return unreleasedFake(f.uploads, createdBefore, limit), nil
}
func (f *fakeDB) MarkAttachmentUploadStagingDeleted(_ context.Context, id string, now time.Time) error {
	f.mu.Lock()
	defer f.mu.Unlock()
	markReleasedFake(f.uploads, id, now)
	return nil
}

func (f *fakeDB) GetAttachmentUpload(_ context.Context, id string) (store.AttachmentUpload, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	u, ok := f.uploads[id]
	return u, ok, nil
}
func (f *fakeDB) TransitionAttachmentUpload(_ context.Context, id, from, to, reason string, now time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	u, ok := f.uploads[id]
	if !ok || u.Status != from {
		return false, nil
	}
	u.Status, u.Reason, u.UpdatedAt = to, reason, now
	f.uploads[id] = u
	return true, nil
}
func (f *fakeDB) ClaimAttachmentUpload(_ context.Context, id, nonce string, now time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	u, ok := f.uploads[id]
	if !ok || u.Status != store.AttachmentUploadPending {
		return false, nil
	}
	u.Status, u.Reason, u.UpdatedAt, u.ClaimNonce = store.AttachmentUploadCompleting, "", now, nonce
	f.uploads[id] = u
	return true, nil
}
func (f *fakeDB) TransitionAttachmentUploadClaim(_ context.Context, id, nonce, to, reason string, now time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	u, ok := f.uploads[id]
	if !ok || u.Status != store.AttachmentUploadCompleting || u.ClaimNonce != nonce {
		return false, nil
	}
	u.Status, u.Reason, u.UpdatedAt, u.ClaimNonce = to, reason, now, ""
	f.uploads[id] = u
	return true, nil
}
func (f *fakeDB) TouchAttachmentUploadClaim(_ context.Context, id, nonce string, now time.Time) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	u, ok := f.uploads[id]
	if !ok || u.Status != store.AttachmentUploadCompleting || u.ClaimNonce != nonce {
		return false, nil
	}
	u.UpdatedAt = now
	f.uploads[id] = u
	return true, nil
}

func (f *fakeDB) GetAttachment(_ context.Context, sha string) (store.Attachment, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.hideGet {
		return store.Attachment{}, false, nil
	}
	x, ok := f.rows[sha]
	return x, ok, nil
}
func (f *fakeDB) PutAttachment(_ context.Context, x store.Attachment, _, _ int64) (store.Attachment, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.putLocked(x)
}

func (f *fakeDB) putLocked(x store.Attachment) (store.Attachment, bool, error) {
	f.puts++
	old, ok := f.rows[x.SHA256]
	if ok {
		if old.ArchivedAt != nil {
			if !x.Restore.Matches(old.ArchivedAt, old.HotDeletedAt, old.ObjectGeneration) {
				return old, false, store.ErrAttachmentArchived
			}
			old.ArchivedAt, old.ArchiveLocation, old.HotDeletedAt = nil, "", nil
			old.ObjectLocation = x.ObjectLocation
			old.ObjectGeneration = x.Restore.ObjectGeneration()
		}
		old.RefKind, old.RefID = x.RefKind, x.RefID
		x = old
	}
	f.rows[x.SHA256] = x
	return x, !ok, nil
}
func (f *fakeDB) CheckAttachmentCapacity(context.Context, int64, int64, int64, string) error {
	return f.capErr
}

// FinalizeAttachmentUpload mirrors the store contract the tests exercise:
// claim-scoped, atomic with the done transition.
func (f *fakeDB) FinalizeAttachmentUpload(_ context.Context, id, nonce string, x store.Attachment, _, _ int64) (store.Attachment, bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	u, ok := f.uploads[id]
	if !ok || u.Status != store.AttachmentUploadCompleting || u.ClaimNonce != nonce || u.SHA256 != x.SHA256 || u.SizeBytes != x.SizeBytes {
		return store.Attachment{}, false, store.ErrUploadClaimLost
	}
	x, created, err := f.putLocked(x)
	if err != nil {
		return x, false, err
	}
	u.Status, u.Reason, u.ClaimNonce = store.AttachmentUploadDone, "", ""
	f.uploads[id] = u
	return x, created, nil
}
func (*fakeDB) RecordAttachmentGet(context.Context, string, int64) error { return nil }

func (f *fakeDB) RecordAttachmentArchive(_ context.Context, sha, location string, size int64, now time.Time) (store.AttachmentArchive, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	x, ok := f.rows[sha]
	if !ok {
		return store.AttachmentArchive{}, store.ErrAttachmentNotFound
	}
	if x.SizeBytes != size {
		return store.AttachmentArchive{}, store.ErrAttachmentArchiveMismatch
	}
	if x.ArchivedAt != nil {
		if x.ArchiveLocation != location {
			return store.AttachmentArchive{}, store.ErrAttachmentArchiveMismatch
		}
		return store.AttachmentArchive{ArchivedAt: x.ArchivedAt.UTC(), Location: x.ArchiveLocation, HotDeleted: x.HotDeletedAt != nil}, nil
	}
	at := now.UTC()
	x.ArchivedAt, x.ArchiveLocation = &at, location
	f.rows[sha] = x
	return store.AttachmentArchive{ArchivedAt: at, Location: location}, nil
}

func (*fakeDB) ListAttachmentArchiveCandidates(context.Context, int, string, time.Time) ([]store.AttachmentArchiveCandidate, string, error) {
	return nil, "", nil
}

func (f *fakeDB) MarkAttachmentHotDeleted(ctx context.Context, sha, location string, now time.Time, deleteObject func(context.Context, string) error) (bool, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	x, ok := f.rows[sha]
	if !ok {
		return false, store.ErrAttachmentNotFound
	}
	if !x.PendingHotDelete(location) {
		return x.HotDeletedAt != nil && x.ArchiveLocation == location, nil
	}
	if err := deleteObject(ctx, x.ObjectGeneration); err != nil {
		return false, err
	}
	at := now.UTC()
	x.HotDeletedAt = &at
	f.rows[sha] = x
	return true, nil
}
func (f *fakeDB) ListAttachments(_ context.Context, kind, id string, _ int) ([]store.Attachment, error) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.listKind, f.listID = kind, id
	return nil, nil
}
func (*fakeDB) AttachmentUsage(context.Context) (store.AttachmentUsage, error) {
	return store.AttachmentUsage{}, nil
}

func TestDisabledWhenS3SettingsAbsentOrPartial(t *testing.T) {
	t.Setenv("HK_S3_ENDPOINT", "")
	t.Setenv("HK_S3_BUCKET", "")
	t.Setenv("HK_S3_ACCESS_KEY_ID", "")
	t.Setenv("HK_S3_SECRET_ACCESS_KEY", "")
	_, enabled, err := ConfigFromEnv()
	if err != nil || enabled {
		t.Fatalf("absent enabled=%v err=%v", enabled, err)
	}
	t.Setenv("HK_S3_ENDPOINT", "fake.local")
	_, enabled, err = ConfigFromEnv()
	if err != nil || enabled {
		t.Fatalf("partial enabled=%v err=%v", enabled, err)
	}
}

func TestPositiveCapsRequired(t *testing.T) {
	for _, k := range []string{"HK_S3_ENDPOINT", "HK_S3_BUCKET", "HK_S3_ACCESS_KEY_ID", "HK_S3_SECRET_ACCESS_KEY"} {
		t.Setenv(k, "fake")
	}
	t.Setenv("HK_ATTACH_STORAGE_CAP_BYTES", "0")
	_, _, err := ConfigFromEnv()
	if err == nil {
		t.Fatal("zero storage cap accepted")
	}
}

func TestContentGuards(t *testing.T) {
	c := Config{MaxBytes: 3, Allow: map[string]bool{"text/plain": true, "image/png": true}}
	if _, err := validate(c, "large.txt", "text/plain", []byte("four")); !errors.Is(err, ErrTooLarge) {
		t.Fatalf("max guard=%v", err)
	}
	c.MaxBytes = 100
	if _, err := validate(c, "backup.sql", "text/plain", []byte("ok")); !errors.Is(err, ErrExtension) {
		t.Fatalf("extension guard=%v", err)
	}
	if _, err := validate(c, "x.txt", "image/png", []byte("plain text")); !errors.Is(err, ErrMIME) {
		t.Fatalf("mime guard=%v", err)
	}
	secret := "sk-" + strings.Repeat("a", 48)
	if _, err := validate(c, "x.txt", "text/plain", []byte(secret)); err == nil || guard.Match(secret) == "" {
		t.Fatalf("secret guard=%v", err)
	}
}

func TestDefaultAllowlistAcceptsAllDeclaredTypesAndRejectsDisguises(t *testing.T) {
	allow := map[string]bool{}
	for _, x := range strings.Split("image/png,image/jpeg,image/gif,image/webp,text/html,text/plain,text/markdown,application/json,application/pdf,text/csv,application/x-ndjson,text/x-log", ",") {
		allow[x] = true
	}
	m := &Manager{Store: &fakeDB{rows: map[string]store.Attachment{}}, Objects: &fakeObjects{objects: map[string][]byte{}}, Enabled: true, Config: Config{MaxBytes: 1000, StorageCap: 10000, PutCap: 100, GetCap: 100, Allow: allow}}
	png := []byte{0x89, 'P', 'N', 'G', 0x0d, 0x0a, 0x1a, 0x0a}
	for _, x := range []struct {
		name, mime string
		body       []byte
	}{
		{"x.png", "image/png", png}, {"x.jpg", "image/jpeg", []byte{0xff, 0xd8, 0xff, 0xe0, 0, 0, 0, 0, "J"[0], "F"[0], "I"[0], "F"[0]}}, {"x.gif", "image/gif", []byte("GIF89a")},
		{"x.webp", "image/webp", []byte("RIFF\x24\x00\x00\x00WEBPVP8 ")},
		{"x.html", "text/html", []byte("<html>ok</html>")}, {"x.txt", "text/plain", []byte("plain")}, {"x.md", "text/markdown", []byte("# heading")}, {"x.json", "application/json", []byte(`{"ok":true}`)}, {"x.pdf", "application/pdf", []byte("%PDF-1.4")}, {"x.csv", "text/csv", []byte("a,b\n1,2")}, {"x.ndjson", "application/x-ndjson", []byte("{\"a\":1}\n")}, {"x.log", "text/x-log", []byte("INFO ready")},
	} {
		if _, created, err := m.Put(t.Context(), "node", x.name, x.mime, "", x.body); err != nil || !created {
			t.Fatalf("%s: created=%v err=%v", x.mime, created, err)
		}
	}
	if _, _, err := m.Put(t.Context(), "node", "fake.png", "image/png", "", []byte("not an image")); !errors.Is(err, ErrMIME) {
		t.Fatalf("png disguise=%v", err)
	}
	if _, _, err := m.Put(t.Context(), "node", "fake.json", "application/json", "", png); !errors.Is(err, ErrMIME) {
		t.Fatalf("json disguise=%v", err)
	}
	if _, _, err := m.Put(t.Context(), "node", "fake.webp", "image/webp", "", png); !errors.Is(err, ErrMIME) {
		t.Fatalf("webp disguise=%v", err)
	}
}

func TestTextDeclarationsRejectBinarySniffsAndNUL(t *testing.T) {
	allow := map[string]bool{}
	for _, x := range strings.Split("image/png,image/jpeg,image/gif,image/webp,text/html,text/plain,text/markdown,application/json,application/pdf,text/csv,application/x-ndjson,text/x-log", ",") {
		allow[x] = true
	}
	m := &Manager{Store: &fakeDB{rows: map[string]store.Attachment{}}, Objects: &fakeObjects{objects: map[string][]byte{}}, Enabled: true, Config: Config{MaxBytes: 1000, StorageCap: 10000, PutCap: 100, GetCap: 100, Allow: allow}}
	binaries := []struct {
		name string
		body []byte
	}{
		{"zip", []byte("PK\x03\x04\x14\x00")}, {"wasm", []byte("\x00asm\x01\x00\x00\x00")}, {"ogg", []byte("OggS\x00\x02")}, {"postscript", []byte("%!PS-Adobe-3.0")}, {"wave", []byte("RIFF\x24\x00\x00\x00WAVEfmt ")}, {"mpeg", []byte("ID3\x04\x00\x00")}, {"mp4", []byte("\x00\x00\x00\x18ftypmp42")}, {"avi", []byte("RIFF\x24\x00\x00\x00AVI ")}, {"ttf", []byte("\x00\x01\x00\x00\x00\x10")}, {"woff", []byte("wOFF\x00\x01\x00\x00")},
	}
	for _, binary := range binaries {
		for _, declared := range []struct{ name, mime string }{{"x.txt", "text/plain"}, {"x.md", "text/markdown"}, {"x.json", "application/json"}} {
			if _, _, err := m.Put(t.Context(), "node", binary.name+declared.name, declared.mime, "", binary.body); !errors.Is(err, ErrMIME) {
				t.Fatalf("%s as %s: %v", binary.name, declared.mime, err)
			}
		}
	}
	if _, _, err := m.Put(t.Context(), "node", "nul.txt", "text/plain", "", []byte("safe\x00binary")); !errors.Is(err, ErrMIME) {
		t.Fatalf("NUL text=%v", err)
	}
}

func TestParseRef(t *testing.T) {
	for _, ref := range []string{"document:jobs/a.md", "memory:agent/name", "task:12", ""} {
		if _, _, err := ParseRef(ref); err != nil {
			t.Fatalf("%s: %v", ref, err)
		}
	}
	if kind, id, err := ParseRef("task:12"); err != nil || kind != "task" || id != "12" {
		t.Fatalf("task ref kind=%q id=%q err=%v", kind, id, err)
	}
	for _, bad := range []string{"bad:x", "task:", "task:0", "task:-3", "task:012", "task:12x", "task:1 2"} {
		if _, _, err := ParseRef(bad); err == nil {
			t.Fatalf("%q accepted", bad)
		}
	}
}

// A checkpoint ref is no longer written, but attachment_refs rows the previous
// release writes during the blue-green overlap stay readable through the List
// filter. The upload paths keep ParseRef, so no new checkpoint ref is stored.
func TestListReadsCheckpointRefsWhileUploadPathsRefuseThem(t *testing.T) {
	db := &fakeDB{rows: map[string]store.Attachment{}}
	obj := &fakeObjects{objects: map[string][]byte{}}
	m := &Manager{Store: db, Objects: obj, Enabled: true, Config: Config{MaxBytes: 100, StorageCap: 100, PutCap: 10, GetCap: 10, Allow: map[string]bool{"text/plain": true}}}
	if _, e := m.List(t.Context(), "checkpoint:42", 10); e != nil {
		t.Fatalf("list checkpoint:42: %v", e)
	}
	if db.listKind != "checkpoint" || db.listID != "42" {
		t.Fatalf("list asked for kind=%q id=%q, want checkpoint/42", db.listKind, db.listID)
	}
	if _, _, e := ParseRef("checkpoint:42"); e == nil {
		t.Fatal("ParseRef accepted a checkpoint ref; upload paths would store it")
	}
	if _, _, e := m.Put(t.Context(), "node", "note.txt", "text/plain", "checkpoint:42", []byte("safe")); e == nil {
		t.Fatal("Put accepted a checkpoint ref")
	}
	if obj.puts != 0 || db.puts != 0 {
		t.Fatalf("refused checkpoint put had effects: object puts=%d metadata puts=%d", obj.puts, db.puts)
	}
}

func TestDedupeSkipsSecondObjectPut(t *testing.T) {
	db := &fakeDB{rows: map[string]store.Attachment{}}
	obj := &fakeObjects{objects: map[string][]byte{}}
	m := &Manager{Store: db, Objects: obj, Enabled: true, Config: Config{MaxBytes: 100, StorageCap: 100, PutCap: 10, GetCap: 10, Allow: map[string]bool{"text/plain": true}}}
	for range 2 {
		if _, _, err := m.Put(t.Context(), "node", "note.txt", "text/plain", "", []byte("same")); err != nil {
			t.Fatal(err)
		}
	}
	if obj.puts != 1 || db.puts != 2 {
		t.Fatalf("puts object=%d db=%d", obj.puts, db.puts)
	}
}

func TestInvalidActorRefusedBeforeObjectPut(t *testing.T) {
	for _, actor := range []string{"bad\x00actor", strings.Repeat("a", 129)} {
		t.Run(actor, func(t *testing.T) {
			db := &fakeDB{rows: map[string]store.Attachment{}}
			obj := &fakeObjects{objects: map[string][]byte{}}
			m := &Manager{Store: db, Objects: obj, Enabled: true, Config: Config{MaxBytes: 100, StorageCap: 100, PutCap: 10, Allow: map[string]bool{"text/plain": true}}}
			if _, _, err := m.Put(t.Context(), actor, "note.txt", "text/plain", "", []byte("safe")); err == nil || !strings.Contains(err.Error(), "created_by") {
				t.Fatalf("Put error=%v, want created_by refusal", err)
			}
			if obj.puts != 0 || obj.stats != 0 || db.puts != 0 {
				t.Fatalf("invalid actor caused effects: object puts=%d stats=%d metadata puts=%d", obj.puts, obj.stats, db.puts)
			}
		})
	}
}

func TestDedupeDBHitSkipsObjectLookup(t *testing.T) {
	db := &fakeDB{rows: map[string]store.Attachment{}}
	obj := &fakeObjects{objects: map[string][]byte{}}
	m := &Manager{Store: db, Objects: obj, Enabled: true, Config: Config{MaxBytes: 100, StorageCap: 100, PutCap: 10, GetCap: 10, Allow: map[string]bool{"text/plain": true}}}
	if _, _, e := m.Put(t.Context(), "node", "note.txt", "text/plain", "", []byte("same")); e != nil {
		t.Fatal(e)
	}
	obj.stats = 0
	if _, _, e := m.Put(t.Context(), "node", "note.txt", "text/plain", "", []byte("same")); e != nil {
		t.Fatal(e)
	}
	if obj.stats != 0 {
		t.Fatalf("DB dedupe still consulted object store: stats=%d", obj.stats)
	}
}
func TestDedupeObjectHitSkipsSecondObjectPut(t *testing.T) {
	db := &fakeDB{rows: map[string]store.Attachment{}}
	obj := &fakeObjects{objects: map[string][]byte{}}
	m := &Manager{Store: db, Objects: obj, Enabled: true, Config: Config{MaxBytes: 100, StorageCap: 100, PutCap: 10, GetCap: 10, Allow: map[string]bool{"text/plain": true}}}
	if _, _, e := m.Put(t.Context(), "node", "note.txt", "text/plain", "", []byte("same")); e != nil {
		t.Fatal(e)
	}
	db.hideGet = true
	if _, _, e := m.Put(t.Context(), "node", "other.txt", "text/plain", "", []byte("same")); e != nil {
		t.Fatal(e)
	}
	if obj.puts != 1 {
		t.Fatalf("object-exists dedupe failed: puts=%d", obj.puts)
	}
}
func TestObjectFailureWritesNoMetadata(t *testing.T) {
	db := &fakeDB{rows: map[string]store.Attachment{}}
	obj := &fakeObjects{objects: map[string][]byte{}, fail: true}
	m := &Manager{Store: db, Objects: obj, Enabled: true, Config: Config{MaxBytes: 100, StorageCap: 100, PutCap: 10, GetCap: 10, Allow: map[string]bool{"text/plain": true}}}
	if _, _, err := m.Put(t.Context(), "node", "note.txt", "text/plain", "", []byte("safe")); !errors.Is(err, ErrObjectStore) {
		t.Fatalf("err=%v", err)
	}
	if db.puts != 0 {
		t.Fatalf("metadata writes=%d", db.puts)
	}
}
func TestStorageFuseBlocksObjectPut(t *testing.T) {
	db := &fakeDB{rows: map[string]store.Attachment{}, capErr: store.ErrAttachmentStorageCap}
	obj := &fakeObjects{objects: map[string][]byte{}}
	m := &Manager{Store: db, Objects: obj, Enabled: true, Config: Config{MaxBytes: 100, StorageCap: 100, PutCap: 10, GetCap: 10, Allow: map[string]bool{"text/plain": true}}}
	if _, _, err := m.Put(t.Context(), "node", "note.txt", "text/plain", "", []byte("safe")); !errors.Is(err, store.ErrAttachmentStorageCap) {
		t.Fatalf("err=%v", err)
	}
	if obj.puts != 0 {
		t.Fatalf("R2 puts=%d", obj.puts)
	}
}

// committedFake sums the stored attachments' bytes, the store's committed side
// of the storage fuse.
func committedFake(rows map[string]store.Attachment) int64 {
	var n int64
	for _, x := range rows {
		n += x.SizeBytes
	}
	return n
}

// reserveFake applies the store's budget: committed attachments plus rows
// whose staging object may still exist count against the storage fuse, and
// the charged rows against the global and the per-creator cap.
func reserveFake(uploads map[string]store.AttachmentUpload, committed int64, u store.AttachmentUpload, stagingCap, clientCap, storageCap int64) error {
	var used, usedByClient int64
	for _, o := range uploads {
		if !o.StagingDeletedAt.IsZero() {
			continue
		}
		used += o.SizeBytes
		if o.CreatedBy == u.CreatedBy {
			usedByClient += o.SizeBytes
		}
	}
	if committed+used+u.SizeBytes > storageCap {
		return store.ErrAttachmentStorageCap
	}
	if used+u.SizeBytes > stagingCap || usedByClient+u.SizeBytes > clientCap {
		return store.ErrAttachmentStagingCap
	}
	uploads[u.ID] = u
	return nil
}

func unreleasedFake(uploads map[string]store.AttachmentUpload, createdBefore time.Time, limit int) []store.AttachmentUpload {
	var out []store.AttachmentUpload
	for _, o := range uploads {
		if o.StagingDeletedAt.IsZero() && o.CreatedAt.Before(createdBefore) && len(out) < limit {
			out = append(out, o)
		}
	}
	return out
}

func markReleasedFake(uploads map[string]store.AttachmentUpload, id string, now time.Time) {
	if u, ok := uploads[id]; ok && u.StagingDeletedAt.IsZero() {
		u.StagingDeletedAt = now
		uploads[id] = u
	}
}
