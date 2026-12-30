package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"io"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mgh3326/handoffkeep/client"
	"github.com/mgh3326/handoffkeep/internal/attachments"
	"github.com/mgh3326/handoffkeep/internal/store"
	"github.com/mgh3326/handoffkeep/internal/testdb"
)

type fetchDB struct {
	*uploadDB
	writes int
}

func (d *fetchDB) WriteRestore(ctx context.Context, a store.Attachment, _, _ int64, w store.RestoreWrite) error {
	if w.Nonce != "mine" {
		return store.ErrRestoreClaimLost
	}
	if w.Hold != 168*time.Hour || a.RestoreGeneration() == nil {
		return errors.New("hold or generation missing")
	}
	if err := w.Write(ctx); err != nil {
		return err
	}
	d.writes++
	a.ArchivedAt, a.HotDeletedAt, a.ArchiveLocation = nil, nil, ""
	d.rows[a.SHA256] = a
	return nil
}

func TestRestoreContentHTTP(t *testing.T) {
	ctx := t.Context()
	sum := sha256.Sum256([]byte("abc"))
	sha := hex.EncodeToString(sum[:])
	now := time.Now().UTC()
	db := &fetchDB{uploadDB: &uploadDB{rows: map[string]store.Attachment{sha: {SHA256: sha, SizeBytes: 3, MIME: "application/old", OriginalName: "first.bin", ArchivedAt: &now, HotDeletedAt: &now, ArchiveLocation: "archive/first"}}}}
	k := "hk/" + sha[:2] + "/" + sha
	objs := &uploadObjects{objects: map[string][]byte{k: []byte("orphan")}}
	m := &attachments.Manager{Store: db, Objects: objs, Enabled: true}
	h := httptest.NewServer(Server{Service: Service{Attachments: m}, Tokens: Tokens{"node": "node-token"}}.Handler())
	defer h.Close()
	c := client.Client{URL: h.URL, Token: "node-token"}
	_, _, err := c.GetAttachment(ctx, sha)
	var archived *client.AttachmentArchivedError
	if !errors.As(err, &archived) || archived.Restore != "/v1/attachments/"+sha+"/restore" || archived.Location != "archive/first" || archived.SHA256 != sha {
		t.Fatalf("410 %+v %v", archived, err)
	}
	for _, tt := range []struct{ body, nonce, code string }{
		{"xyz", "mine", "attachment_archive_mismatch"}, {"ab", "mine", "attachment_archive_mismatch"}, {"abcd", "mine", "attachment_archive_mismatch"}, {"abc", "stale", "restore_claim_lost"},
	} {
		err = c.PutRestoreContent(ctx, sha, tt.nonce, strings.NewReader(tt.body))
		var he *client.HTTPError
		if !errors.As(err, &he) || he.Status != 409 || he.Code != tt.code || db.writes != 0 || string(objs.objects[k]) != "orphan" || db.rows[sha].ArchiveLocation != "archive/first" {
			t.Fatalf("input %+v: %v writes=%d", tt, err, db.writes)
		}
	}
	if err = c.PutRestoreContent(ctx, sha, "mine", strings.NewReader("abc")); err != nil {
		t.Fatal(err)
	}
	a, body, err := c.GetAttachment(ctx, sha)
	if err != nil {
		t.Fatal(err)
	}
	defer body.Close()
	b, err := io.ReadAll(body)
	if err != nil || string(b) != "abc" || a.MIME != "application/old" || db.writes != 1 {
		t.Fatalf("get %+v %q %v", a, b, err)
	}
}

// The database suite exercises all five client calls over an authenticated
// server with the real store and a memory object store.
func TestRestoreRoutesDatabase(t *testing.T) {
	ctx := t.Context()
	_, dsn := testdb.Schema(t, "fetch_routes")
	st, err := store.Open(ctx, dsn)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	must := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	project := "fetch-test"
	_, err = st.AddTaskProject(ctx, project, "node")
	must(err)
	task, err := st.CreateTask(ctx, store.Task{Lane: "test-fetch", Title: "fetch bytes", Kind: "implement", Priority: 5, CreatedBy: "node", Project: &project})
	must(err)
	_, err = st.CloseTaskCompleted(ctx, task.ID, "hk:doc research/archive-case", "tester", "done", "fetch-close")
	must(err)
	sum := sha256.Sum256([]byte("abc"))
	sha := hex.EncodeToString(sum[:])
	ref := strconv.FormatInt(task.ID, 10)
	_, _, err = st.PutAttachment(ctx, store.Attachment{SHA256: sha, SizeBytes: 3, MIME: "text/plain", OriginalName: "first.txt", CreatedBy: "node", RefKind: "task", RefID: ref}, 100, 10)
	must(err)
	a, _, err := st.GetAttachment(ctx, sha)
	must(err)
	now := time.Now().UTC().Add(30 * 24 * time.Hour)
	rec, err := st.RecordAttachmentArchive(ctx, sha, "archive/first", 3, now)
	must(err)
	_, err = st.MarkAttachmentHotDeleted(ctx, sha, rec.Location, rec.ArchivedAt, now, func(context.Context) error { return nil })
	must(err)
	objs := &uploadObjects{objects: map[string][]byte{}}
	m := &attachments.Manager{Store: st, Objects: objs, Enabled: true, Config: attachments.Config{StorageCap: 100, PutCap: 10, GetCap: 10}}
	srv := httptest.NewServer(Server{Service: Service{Store: st, Attachments: m}, Tokens: Tokens{"node": "node-token"}}.Handler())
	defer srv.Close()
	c := client.Client{URL: srv.URL, Token: "node-token"}
	if _, err = c.RestoreStatus(ctx, sha); client.ErrorCode(err) != "not_found" {
		t.Fatalf("never asked: %v", err)
	}
	if x, err := c.ClaimRestore(ctx, "node", 0); err != nil || x != nil {
		t.Fatalf("empty claim %+v %v", x, err)
	}
	for _, which := range []string{"worker", "storage", "puts", "success"} {
		x, err := c.RequestRestore(ctx, sha)
		must(err)
		if x.State != "waiting" || x.Attempts != 0 {
			t.Fatalf("ask: %+v", x)
		}
		claim, err := c.ClaimRestore(ctx, "node", 0)
		must(err)
		if claim == nil || claim.SHA256 != sha || claim.Location != rec.Location || claim.Nonce == "" {
			t.Fatalf("claim: %+v", claim)
		}
		if which == "worker" {
			if err = c.PutRestoreContent(ctx, sha, "stale", strings.NewReader("abc")); client.ErrorCode(err) != "restore_claim_lost" {
				t.Fatalf("stale nonce: %v", err)
			}
			if err = c.PutRestoreContent(ctx, sha, claim.Nonce, strings.NewReader("xyz")); client.ErrorCode(err) != "attachment_archive_mismatch" {
				t.Fatalf("wrong bytes: %v", err)
			}
			row, _, err := st.GetAttachment(ctx, sha)
			must(err)
			current, err := c.RestoreStatus(ctx, sha)
			must(err)
			if row.ArchivedAt == nil || row.ArchiveLocation != rec.Location || current.State != "copying" || len(objs.objects) != 0 {
				t.Fatalf("bad content changed row: %+v %+v", row, current)
			}

			if err = c.FailRestore(ctx, sha, claim.Nonce, "unlisted"); client.ErrorCode(err) != "invalid_context" {
				t.Fatalf("unknown reason: %v", err)
			}
			must(c.FailRestore(ctx, sha, claim.Nonce, "read_failed"))
			continue
		}
		m.Config.StorageCap, m.Config.PutCap = 100, 10
		var want string
		switch which {
		case "storage":
			m.Config.StorageCap = 1
			want = "attachment_storage_cap"
		case "puts":
			m.Config.PutCap = 1
			want = "attachment_put_cap"
		}
		err = c.PutRestoreContent(ctx, sha, claim.Nonce, strings.NewReader("abc"))
		if want != "" {
			x, e := c.RestoreStatus(ctx, sha)
			must(e)
			row, _, e := st.GetAttachment(ctx, sha)
			must(e)
			if client.ErrorCode(err) != want || x.State != "failed" || x.Reason != want || row.ArchivedAt == nil || row.ArchiveLocation != rec.Location || len(objs.objects) != 0 {
				t.Fatalf("%s: %+v %+v %v", which, x, row, err)
			}
			continue
		}
		must(err)
	}
	_, body, err := c.GetAttachment(ctx, sha)
	must(err)
	defer body.Close()
	data, err := io.ReadAll(body)
	must(err)
	row, _, err := st.GetAttachment(ctx, sha)
	must(err)
	usage, err := st.AttachmentUsage(ctx)
	must(err)
	refs, err := st.ListAttachments(ctx, "task", ref, 5)
	must(err)
	if string(data) != "abc" || row.ArchivedAt != nil || row.OriginalName != a.OriginalName || row.MIME != a.MIME || row.CreatedBy != a.CreatedBy || !row.CreatedAt.Equal(a.CreatedAt) || len(refs) != 1 || refs[0].SHA256 != sha || usage.Puts != 2 || usage.BytesAdded != 6 {
		t.Fatalf("get=%q row=%+v refs=%+v usage=%+v", data, row, refs, usage)
	}
}

type idleRestoreQueue struct {
	wake  chan struct{}
	looks int
}

func (q *idleRestoreQueue) RestoreWake() <-chan struct{} { return q.wake }
func (q *idleRestoreQueue) ClaimRestore(context.Context, string) (*store.RestoreClaim, error) {
	q.looks++
	select {
	case <-q.wake:
		return &store.RestoreClaim{Nonce: "worker"}, nil
	default:
		return nil, nil
	}
}

func TestRestoreWait(t *testing.T) {
	synctest.Test(t, func(t *testing.T) {
		q := &idleRestoreQueue{wake: make(chan struct{})}
		start := time.Now()
		x, err := waitRestore(t.Context(), nil, q, "node", 25*time.Second)
		if err != nil || x != nil || q.looks > 6 || q.looks < 5 || time.Since(start) != 25*time.Second {
			t.Fatalf("idle %+v %v looks=%d", x, err, q.looks)
		}
		go func() { time.Sleep(time.Second); close(q.wake) }()
		start = time.Now()
		x, err = waitRestore(t.Context(), nil, q, "node", 25*time.Second)
		if err != nil || x == nil || time.Since(start) > 2*time.Second {
			t.Fatalf("wake %+v %v", x, err)
		}
		stop := make(chan struct{})
		q.wake = make(chan struct{})
		go func() { time.Sleep(time.Second); close(stop) }()
		_, err = waitRestore(t.Context(), stop, q, "node", 25*time.Second)
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("shutdown: %v", err)
		}
	})
}
