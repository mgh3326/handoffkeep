//go:build mysql

package store

import (
	"testing"
	"time"

	"github.com/mgh3326/handoffkeep/internal/testdb"
)

// A waiting note and one that was commented late survive store-copy in both
// directions (hk 12195).
func TestCopyPlayroomNotesWaitingAndLateRows(t *testing.T) {
	_, pgURL := schemaStoreAt(t, "copy_playroom")
	myURL := testdb.MySQLDatabase(t)
	my, err := Open(t.Context(), myURL)
	if err != nil {
		t.Fatal(err)
	}
	defer my.Close()
	pg, err := Open(t.Context(), pgURL)
	if err != nil {
		t.Fatal(err)
	}
	defer pg.Close()
	when := time.Date(2026, 12, 1, 4, 5, 6, 123456000, time.UTC)
	const pending = `{"page":"page","item":2,"text":"copy me"}`
	if _, err := pg.pool.Exec(t.Context(), `INSERT INTO playroom_notes(note_id,task_id,page_sha256,comment_id,outcome,noted_at,fetched_at,pending_note,tried_at,commented_at)
		VALUES('copy-waiting',1,'digest',NULL,'waiting',$1,$1,$2,$1,NULL),('copy-late',1,'digest',7,'commented',$1,$1,NULL,$1,$1)`, when, pending); err != nil {
		t.Fatal(err)
	}
	tables := []string{"playroom_notes"}
	forward, err := CopyStore(t.Context(), pgURL, myURL, tables, false)
	if err != nil {
		t.Fatal(err)
	}
	if !forward.Match {
		t.Fatalf("PostgreSQL to MySQL parity mismatch: %+v", forward)
	}
	var n int
	if err := my.mysqlPool.QueryRowContext(t.Context(), `SELECT count(*) FROM playroom_notes WHERE
		(note_id='copy-waiting' AND pending_note=? AND tried_at=? AND commented_at IS NULL) OR
		(note_id='copy-late' AND pending_note IS NULL AND tried_at=? AND commented_at=?)`, pending, when, when, when).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("rows copied to MySQL with their values=%d, want 2", n)
	}

	_, backURL := schemaStoreAt(t, "copy_playroom_back")
	back, err := Open(t.Context(), backURL)
	if err != nil {
		t.Fatal(err)
	}
	defer back.Close()
	reverse, err := CopyStore(t.Context(), myURL, backURL, tables, false)
	if err != nil {
		t.Fatal(err)
	}
	if !reverse.Match {
		t.Fatalf("MySQL to PostgreSQL parity mismatch: %+v", reverse)
	}
	if err := back.pool.QueryRow(t.Context(), `SELECT count(*) FROM playroom_notes WHERE
		(note_id='copy-waiting' AND pending_note=$1 AND tried_at=$2 AND commented_at IS NULL) OR
		(note_id='copy-late' AND pending_note IS NULL AND tried_at=$2 AND commented_at=$2)`, pending, when).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 2 {
		t.Fatalf("rows copied back with their values=%d, want 2", n)
	}
}
