//go:build mysql

package store

import (
	"fmt"
	"testing"
	"time"

	"github.com/mgh3326/handoffkeep/internal/testdb"
)

// seedDeployDocumentMySQL writes one raw deploy-record document, as the
// PostgreSQL seed does: no deploy side effects, the body is what the reader sees.
// It runs in the store's write transaction so the document's sync_log row gets
// its sync_id at commit, as every store write does; a raw insert outside it
// leaves the row pending and the test database cleanup fails.
func seedDeployDocumentMySQL(t *testing.T, s *Store, key, body string, at time.Time) {
	t.Helper()
	err := s.mysqlWriteTransaction(t.Context(), func(tx transaction) error {
		_, err := tx.Exec(t.Context(), "INSERT INTO documents(`key`,kind,session,job,body,sha256,created_by,created_at,updated_at) VALUES(?,'report','','',?,?,'test',?,?)", key, body, "sha-"+key, at, at)
		return err
	})
	if err != nil {
		t.Fatal(err)
	}
}

// The MySQL enqueue writes the same notice as PostgreSQL: the boundary date in
// KST and the unreadable records after it, and the short text when none are.
func TestDeployLagNoticeReportsUnreadableRecordsMySQL(t *testing.T) {
	s, err := Open(t.Context(), testdb.MySQLDatabase(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	ctx := t.Context()
	now := time.Date(2026, 11, 13, 9, 0, 0, 0, time.UTC)
	success := time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC)
	for _, name := range []string{"hk-unread", "hk-valid"} {
		if _, err := s.PutDeployService(ctx, DeployService{Name: name, Repo: "mgh3326/" + name, RecordPrefixes: []string{"deploy/" + name + "/"}, Active: true}); err != nil {
			t.Fatal(err)
		}
		seedDeployDocumentMySQL(t, s, "deploy/"+name+"/20261101T000000Z", fmt.Sprintf(`{"schema":"deploy-record/v0","service":%q,"result":"success","deployed_at":"2026-11-01T00:00:00Z"}`, name), success)
		for i := 1; i <= 3; i++ {
			at := success.Add(time.Duration(i) * time.Hour)
			err := s.mysqlWriteTransaction(ctx, func(tx transaction) error {
				_, err := tx.Exec(ctx, "INSERT INTO changes(repo,pr_number,state,merged_at,opened_at,created_at,updated_at) VALUES(?,?,'merged',?,?,?,?)", "mgh3326/"+name, i, at, at, at, at)
				return err
			})
			if err != nil {
				t.Fatal(err)
			}
		}
	}
	seedDeployDocumentMySQL(t, s, "deploy/hk-unread/20261102T000000Z", `{"schema":"deploy-record/v0","service":"hk-unread","deployed_at":"2026-11-02T00:00:00Z"}`, success)
	seedDeployDocumentMySQL(t, s, "deploy/hk-unread/20261103T000000Z", `{"schema":"deploy-record/v0","service":"hk-unread","deployed_at":"2026-11-03T00:00:00Z"}`, success)
	seedDeployDocumentMySQL(t, s, "deploy/hk-valid/20261102T000000Z", `{"schema":"deploy-record/v0","service":"hk-valid","result":"failed","deployed_at":"2026-11-02T00:00:00Z"}`, success)

	n, err := s.EnqueueDeployLagNotices(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("enqueued = %d, want 2 (both services lag by 3)", n)
	}
	want := map[string]string{
		"hk-unread": "배포 지연 경고: hk-unread 서비스가 main보다 3개 변경사항 뒤처져 있습니다. 기준은 2026-11-01 09:00 KST 배포 기록입니다. 그 뒤 형식이 맞지 않아 읽지 못한 배포 기록이 2건 있어 실제 지연은 더 작을 수 있습니다.",
		"hk-valid":  "배포 지연 경고: hk-valid 서비스가 main보다 3개 변경사항 뒤처져 있습니다. 기준은 2026-11-01 09:00 KST 배포 기록입니다.",
	}
	for name, text := range want {
		var got string
		if err := s.db().QueryRow(ctx, "SELECT text FROM notification_outbox WHERE event_id=?", DeployLagNoticeEventID(name, now)).Scan(&got); err != nil {
			t.Fatalf("%s: query outbox: %v", name, err)
		}
		if got != text {
			t.Fatalf("%s notice = %q, want %q", name, got, text)
		}
	}
}
