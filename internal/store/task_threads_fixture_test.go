package store

import (
	"testing"
	"time"
)

// Raw statements the porter-A5 cases need that no public method offers, for
// either dialect.

// a5ForceClaim marks an active, unclaimed thread row as claimed under key, as the
// claim of a change, deploy or decision line would (those line sources belong
// to other areas).
func a5ForceClaim(t *testing.T, s *Store, taskID int64, key string, claimedAt time.Time) {
	t.Helper()
	n, err := s.db().Exec(t.Context(), s.q(
		`UPDATE task_thread_deliveries SET claim_key=$1,claimed_at=$2 WHERE task_id=$3 AND state='active' AND claim_key=''`,
		`UPDATE task_thread_deliveries SET claim_key=?,claimed_at=? WHERE task_id=? AND state='active' AND claim_key=''`),
		key, claimedAt.UTC(), taskID)
	if err != nil || n != 1 {
		t.Fatalf("force claim %q on task %d: rows=%d err=%v", key, taskID, n, err)
	}
}

// a5SetDue sets a task's due date; no public method does. tasks is a synced
// table: on MySQL its writes go through the store's transaction so the sync_log
// rows the trigger writes are numbered at commit.
func a5SetDue(t *testing.T, s *Store, taskID int64, at time.Time) {
	t.Helper()
	ctx := t.Context()
	tx, release, err := s.begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	defer tx.Rollback(ctx)
	n, err := tx.Exec(ctx, s.q(`UPDATE tasks SET due_at=$1 WHERE id=$2`, `UPDATE tasks SET due_at=? WHERE id=?`), at.UTC(), taskID)
	if err != nil || n != 1 {
		t.Fatalf("set due on task %d: rows=%d err=%v", taskID, n, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}
