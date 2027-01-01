package api

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"net/http"
	"net/http/httptest"
	"path"
	"strconv"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mgh3326/handoffkeep/internal/attachments"
	"github.com/mgh3326/handoffkeep/internal/store"
)

// headStore answers HEAD only, which is all the material check may ask of the
// object store: any other call panics on the nil interface.
type headStore struct {
	attachments.ObjectStore
	sizes map[string]int64 // by sha
	delay time.Duration
	hang  atomic.Bool
	heads atomic.Int64
}

func (h *headStore) Head(ctx context.Context, key string) (attachments.ObjectInfo, error) {
	h.heads.Add(1)
	if h.hang.Load() {
		<-ctx.Done()
		return attachments.ObjectInfo{}, ctx.Err()
	}
	time.Sleep(h.delay)
	size, ok := h.sizes[path.Base(key)]
	if !ok {
		return attachments.ObjectInfo{}, attachments.ErrObjectNotFound
	}
	return attachments.ObjectInfo{Key: key, Size: size}, nil
}

type materialServer struct {
	st      *store.Store
	objects *headStore
	manager *attachments.Manager
	url     string
	db      func(t *testing.T, query string, args ...any) int
	exec    func(t *testing.T, query string, args ...any)
	// baseline is counts before any request.
	baseline [5]int
}

func newMaterialServer(t *testing.T) materialServer {
	t.Helper()
	url := databases.Database(t)
	st, err := store.Open(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	objects := &headStore{sizes: map[string]int64{}}
	manager := &attachments.Manager{Store: st, Objects: objects, Enabled: true}
	h := httptest.NewServer(Server{Tokens: Tokens{"caller": "test-token"}, Service: Service{Store: st, Attachments: manager}}.Handler())
	t.Cleanup(h.Close)
	conn := apiSQL(t, url)
	m := materialServer{
		st: st, objects: objects, manager: manager, url: h.URL,
		db: func(t *testing.T, query string, args ...any) int {
			t.Helper()
			var n int
			if err := conn.QueryRowContext(t.Context(), query, args...).Scan(&n); err != nil {
				t.Fatal(err)
			}
			return n
		},
		exec: func(t *testing.T, query string, args ...any) {
			t.Helper()
			if _, err := conn.ExecContext(t.Context(), query, args...); err != nil {
				t.Fatal(err)
			}
		},
	}
	m.baseline = m.counts(t)
	return m
}

// counts is the rows a request could leave behind.
func (m materialServer) counts(t *testing.T) [5]int {
	t.Helper()
	return [5]int{
		m.db(t, "SELECT COUNT(*) FROM tasks"),
		m.db(t, "SELECT COUNT(*) FROM task_comments"),
		m.db(t, "SELECT COUNT(*) FROM task_doc_refs"),
		m.db(t, "SELECT COUNT(*) FROM documents"),
		m.db(t, "SELECT COUNT(*) FROM attachment_refs WHERE ref_kind='task'"),
	}
}

func testSHA(name string) string {
	sum := sha256.Sum256([]byte(name))
	return hex.EncodeToString(sum[:])
}

// file records a finished attachment of 4 bytes and puts it in the object store.
func (m materialServer) file(t *testing.T, name string) string {
	t.Helper()
	sha := testSHA(name)
	if _, _, err := m.st.PutAttachment(t.Context(), store.Attachment{SHA256: sha, SizeBytes: 4, MIME: "text/plain", OriginalName: name, CreatedBy: "caller", RefKind: "none", ObjectLocation: "test"}, 1<<40, 1<<40); err != nil {
		t.Fatal(err)
	}
	m.objects.sizes[sha] = 4
	return sha
}

func (m materialServer) send(t *testing.T, in map[string]any) (int, map[string]any) {
	t.Helper()
	return projectRequest(t, m.url, http.MethodPost, "/v1/dots/requests", "test-token", in)
}

func (m materialServer) assertNothingWritten(t *testing.T) {
	t.Helper()
	if got := m.counts(t); got != m.baseline {
		t.Fatalf("the refused request left rows: tasks, comments, doc refs, documents, attachment links = %v, before %v", got, m.baseline)
	}
}

// addUpload records an upload of sha in the given state with its ticket's
// expiry. A pending row is created as it is; the other states are set after.
func (m materialServer) addUpload(t *testing.T, id, sha, status, reason string, expiresAt time.Time) {
	t.Helper()
	now := time.Now().UTC()
	if err := m.st.CreateAttachmentUpload(t.Context(), store.AttachmentUpload{ID: id, StagingKey: "staging/" + id, Name: "x", MIME: "text/plain", SizeBytes: 4, SHA256: sha, RefKind: "none", CreatedBy: "caller", CreatedAt: now, ExpiresAt: expiresAt, UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	if status != store.AttachmentUploadPending {
		m.exec(t, "UPDATE attachment_uploads SET status=?, reason=? WHERE id=?", status, reason, id)
	}
}

func research(shas ...string) map[string]any {
	return map[string]any{"title": "Research", "body": "Investigate", "work": "research", "needs": []string{"none"}, "attachments": shas}
}

// Acceptance 2 and 3 of hk 12437: each way a file cannot be opened is refused
// with its reason, a silent store with its own code, and nothing is written.
func TestDotsRequestMaterialRefusals(t *testing.T) {
	m := newMaterialServer(t)
	good := m.file(t, "good")

	unknown := testSHA("unknown")
	unfinished := testSHA("unfinished")
	now := time.Now().UTC()
	if err := m.st.CreateAttachmentUpload(t.Context(), store.AttachmentUpload{ID: strings.Repeat("1", 32), StagingKey: "staging/x", Name: "x", MIME: "text/plain", SizeBytes: 4, SHA256: unfinished, RefKind: "none", CreatedBy: "caller", CreatedAt: now, ExpiresAt: now.Add(time.Hour), UpdatedAt: now}); err != nil {
		t.Fatal(err)
	}
	// One upload per state, each sha its own reason; the ids are distinct.
	refused := testSHA("refused")
	m.addUpload(t, strings.Repeat("2", 32), refused, store.AttachmentUploadRefused, "content_mismatch", now.Add(time.Hour))
	expired := testSHA("expired")
	m.addUpload(t, strings.Repeat("3", 32), expired, store.AttachmentUploadPending, "", now.Add(-time.Hour))
	expiredRefused := testSHA("expired and refused")
	m.addUpload(t, strings.Repeat("4", 32), expiredRefused, store.AttachmentUploadRefused, store.AttachmentUploadReasonExpired, now.Add(-time.Hour))
	completing := testSHA("completing")
	m.addUpload(t, strings.Repeat("5", 32), completing, store.AttachmentUploadCompleting, "", now.Add(time.Hour))
	beside := testSHA("valid beside a refused one")
	m.addUpload(t, strings.Repeat("6", 32), beside, store.AttachmentUploadRefused, "content_mismatch", now.Add(time.Hour))
	m.addUpload(t, strings.Repeat("7", 32), beside, store.AttachmentUploadPending, "", now.Add(time.Hour))
	archived := m.file(t, "archived")
	m.exec(t, "UPDATE attachments SET archived_at=?, archive_location='drive:archived' WHERE sha256=?", now, archived)
	cold := m.file(t, "cold")
	m.exec(t, "UPDATE attachments SET archived_at=?, archive_location='drive:cold', hot_deleted_at=? WHERE sha256=?", now, now, cold)
	delete(m.objects.sizes, cold)
	absent := m.file(t, "absent")
	delete(m.objects.sizes, absent)
	short := m.file(t, "short")
	m.objects.sizes[short] = 3

	bodyUnknown := research()
	bodyUnknown["body"] = "see " + unknown
	missingDoc := research()
	missingDoc["docs"] = []string{"design/none"}

	for _, tc := range []struct {
		name string
		in   map[string]any
		want []string
	}{
		{"unknown", research(good, unknown), []string{"--attachment " + unknown + ": hk에 없는"}},
		{"unknown in the body", bodyUnknown, []string{"본문의 sha256 " + unknown + ": hk에 없는"}},
		{"unfinished", research(unfinished), []string{unfinished + ": 업로드가 끝나지 않았습니다"}},
		{"refused", research(refused), []string{refused + ": 업로드가 거절되어 hk에 없는 첨부입니다"}},
		{"expired pending", research(expired), []string{expired + ": 업로드 기한이 지나 hk에 없는 첨부입니다"}},
		{"expired and refused", research(expiredRefused), []string{expiredRefused + ": 업로드 기한이 지나 hk에 없는 첨부입니다"}},
		{"completing", research(completing), []string{completing + ": 업로드가 끝나지 않았습니다"}},
		{"valid beside a refused one", research(beside), []string{beside + ": 업로드가 끝나지 않았습니다"}},
		{"archived", research(archived), []string{archived + ": Drive 보관"}},
		{"only in the archive", research(cold), []string{cold + ": Drive 보관"}},
		{"absent from the store", research(good, absent), []string{absent + ": 파일 저장소에 파일이 없습니다"}},
		{"wrong size", research(short), []string{short + ": 저장소의 크기 3바이트가 기록 4바이트와 다릅니다"}},
		{"missing document", missingDoc, []string{"--doc design/none: hk에 없는 문서"}},
		{"two files at once", research(unknown, absent), []string{unknown + ": hk에 없는", absent + ": 파일 저장소에"}},
		{"three things missing", map[string]any{"title": "Draw", "body": "Draw it", "work": "draw", "attachments": []string{good}, "screen_commit": "9f14c82", "screen_date": "2027-01-01"}, []string{"--keep", "--may-change", "--needs"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			code, out := m.send(t, tc.in)
			if code != http.StatusBadRequest || out["error"] != "request_material_missing" {
				t.Fatalf("status=%d body=%v", code, out)
			}
			reason, _ := out["reason"].(string)
			for _, want := range tc.want {
				if !strings.Contains(reason, want) {
					t.Errorf("reason lacks %q: %s", want, reason)
				}
			}
			if lines := strings.Count(reason, "\n- "); lines != len(tc.want) {
				t.Errorf("reason names %d items, want %d: %s", lines, len(tc.want), reason)
			}
			m.assertNothingWritten(t)
		})
	}

	t.Run("silent store", func(t *testing.T) {
		m.objects.hang.Store(true)
		m.manager.SizeCheckTimeout = 200 * time.Millisecond
		defer func() { m.objects.hang.Store(false); m.manager.SizeCheckTimeout = 0 }()
		in := research(good)
		delete(in, "needs")
		code, out := m.send(t, in)
		reason, _ := out["reason"].(string)
		if code != http.StatusServiceUnavailable || out["error"] != "request_material_unchecked" ||
			!strings.Contains(reason, "파일 저장소가 답하지 않아") || !strings.Contains(reason, "--needs") {
			t.Fatalf("status=%d body=%v", code, out)
		}
		m.assertNothingWritten(t)
	})
}

// Acceptance 5 and 6: twenty files are asked about at once and linked; a replay
// answers the first request without asking again, also after an archive; and a
// request that names no work is stored as before.
func TestDotsRequestMaterialAcceptedAndReplayed(t *testing.T) {
	m := newMaterialServer(t)
	var shas []string
	for i := range 20 {
		shas = append(shas, m.file(t, "file-"+string(rune('a'+i))))
	}
	// One at a time the twenty would take ten seconds.
	m.objects.delay = 500 * time.Millisecond
	m.manager.SizeCheckTimeout = 5 * time.Second
	in := research(shas...)
	in["idempotency_key"] = "twenty"
	code, out := m.send(t, in)
	if code != http.StatusCreated {
		t.Fatalf("status=%d body=%v", code, out)
	}
	task := out["task"].(map[string]any)
	id := int64(task["id"].(float64))
	if n := m.objects.heads.Load(); n != 20 {
		t.Fatalf("heads=%d, want 20", n)
	}
	if n := m.db(t, "SELECT COUNT(*) FROM attachment_refs WHERE ref_kind='task' AND ref_id=?", strconv.FormatInt(id, 10)); n != 20 {
		t.Fatalf("linked=%d, want 20", n)
	}
	work, _ := task["refs"].(map[string]any)["work"].(map[string]any)
	if work["kind"] != "research" || len(work["attachments"].([]any)) != 20 {
		t.Fatalf("refs.work=%v", work)
	}

	replay := func(t *testing.T) {
		t.Helper()
		code, out := m.send(t, in)
		if code != http.StatusCreated || int64(out["task"].(map[string]any)["id"].(float64)) != id {
			t.Fatalf("replay status=%d body=%v", code, out)
		}
		if n := m.objects.heads.Load(); n != 20 {
			t.Fatalf("a replay asked the object store: heads=%d", n)
		}
	}
	replay(t)
	now := time.Now().UTC()
	m.exec(t, "UPDATE attachments SET archived_at=?, archive_location='drive:x', hot_deleted_at=? WHERE sha256=?", now, now, shas[0])
	delete(m.objects.sizes, shas[0])
	replay(t)
	in["body"] = "Investigate more"
	if code, out := m.send(t, in); code != http.StatusBadRequest || out["error"] != "invalid_context" || !strings.Contains(out["reason"].(string), "idempotency key") {
		t.Fatalf("changed input status=%d body=%v", code, out)
	}

	body := "Investigate " + testSHA("not held") + "\n[알릴 레인] other\n"
	code, out = m.send(t, map[string]any{"title": "Plain", "body": body})
	if code != http.StatusCreated {
		t.Fatalf("plain status=%d body=%v", code, out)
	}
	plain := out["task"].(map[string]any)
	if _, ok := plain["refs"].(map[string]any)["work"]; ok {
		t.Fatalf("plain request carries work: %v", plain["refs"])
	}
	key, _, _ := strings.Cut(plain["body_doc"].(string), "#")
	doc, found, err := m.st.GetDocument(t.Context(), key)
	if err != nil || !found || doc.Body != body {
		t.Fatalf("plain body found=%v err=%v body=%q", found, err, doc.Body)
	}
}
