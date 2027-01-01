package store

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

func TestSyncMutationJournal(t *testing.T) {
	s := mysqlSchemaStore(t)
	ctx := t.Context()
	task, err := s.CreateTask(ctx, Task{Lane: "sync-test", Title: "sync", Kind: "implement", CreatedBy: "test", Project: projectPtr(testProjectName)})
	if err != nil {
		t.Fatal(err)
	}
	_, err = s.CreateTaskComment(ctx, task.ID, "test", "comment")
	if err != nil {
		t.Fatal(err)
	}
	doc, _, err := s.PutDocument(ctx, Document{Key: "sync/doc", Kind: "note", Body: "one", CreatedBy: "test"})
	if err != nil {
		t.Fatal(err)
	}
	doc.Body = "two"
	if _, _, err = s.PutDocument(ctx, doc); err != nil {
		t.Fatal(err)
	}
	exec := func(q string, args ...any) {
		t.Helper()
		restWrite(t, s, q, args...)
	}
	exec(`UPDATE tasks SET refs='{"decision_request":{"id":"request-one","status":"open"}}' WHERE id=?`, task.ID)
	exec(`UPDATE tasks SET refs='{"decision_request":{"id":"request-one","status":"answered"}}' WHERE id=?`, task.ID)
	exec(`UPDATE tasks SET refs='{"decision_request":{"id":"request-two","status":"open"}}' WHERE id=?`, task.ID)
	exec(`DELETE FROM documents WHERE id=?`, doc.ID)
	changes, meta, err := s.SyncDelta(ctx, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"task:I", "task_comment:I", "document:I", "document:U", "decision:I", "task:U", "decision:U", "task:U", "decision:D", "decision:I", "task:U", "document:D"}
	if len(changes) != len(want) {
		t.Fatalf("changes=%+v want=%v", changes, want)
	}
	for i, c := range changes {
		if c.Model+":"+c.Action != want[i] || c.SyncID <= 0 || c.At.IsZero() {
			t.Fatalf("change[%d]=%+v", i, c)
		}
		if i > 0 && c.SyncID <= changes[i-1].SyncID {
			t.Fatal("unordered")
		}
	}
	if meta.LastSyncID != meta.MaxSyncID {
		t.Fatal(meta)
	}
	tx, release, err := s.begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	if _, err = tx.Exec(ctx, `UPDATE tasks SET title='rolled back' WHERE id=?`, task.ID); err != nil {
		t.Fatal(err)
	}
	// Another connection must see neither the data nor the feed watermark.
	visible, m, err := s.SyncDelta(ctx, meta.MaxSyncID, 100)
	if err != nil || len(visible) != 0 || m.MaxSyncID != meta.MaxSyncID {
		t.Fatalf("uncommitted visible: %v %+v %v", visible, m, err)
	}
	if err = tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	visible, _, err = s.SyncDelta(ctx, meta.MaxSyncID, 100)
	if err != nil || len(visible) != 0 {
		t.Fatalf("rollback leaked: %v %v", visible, err)
	}
	// The existing append-only comment rule remains effective.
	if _, err = s.db().Exec(ctx, `DELETE FROM task_comments WHERE task_id=?`, task.ID); err == nil {
		t.Fatal("comment delete accepted")
	}
}

func TestSyncPruneReset(t *testing.T) {
	s := mysqlSchemaStore(t)
	ctx := t.Context()
	for i := 0; i < 2; i++ {
		if _, _, err := s.PutDocument(ctx, Document{Key: fmt.Sprintf("sync/%d", i), Kind: "note", Body: "body", CreatedBy: "test"}); err != nil {
			t.Fatal(err)
		}
	}
	_, before, err := s.SyncDelta(ctx, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.db().Exec(ctx, `UPDATE sync_log SET at=DATE_SUB(UTC_TIMESTAMP(6), INTERVAL 31 DAY)`); err != nil {
		t.Fatal(err)
	}
	n, err := s.PruneSync(ctx, 30*24*time.Hour)
	if err != nil || n != 2 {
		t.Fatalf("prune=%d %v", n, err)
	}
	_, _, err = s.SyncDelta(ctx, 0, 100)
	var reset *SyncReset
	if !errors.As(err, &reset) || reset.MinSyncID != before.MaxSyncID+1 {
		t.Fatalf("reset=%+v err=%v", reset, err)
	}
	// An up-to-date client stays valid even when every log row was pruned.
	_, meta, err := s.SyncDelta(ctx, before.MaxSyncID, 100)
	if err != nil || meta.MaxSyncID != before.MaxSyncID {
		t.Fatalf("meta=%+v err=%v", meta, err)
	}
	if _, _, err = s.PutDocument(ctx, Document{Key: "sync/next", Kind: "note", Body: "new", CreatedBy: "test"}); err != nil {
		t.Fatal(err)
	}
	changes, _, err := s.SyncDelta(ctx, before.MaxSyncID, 100)
	if err != nil || len(changes) != 1 {
		t.Fatalf("next=%v %v", changes, err)
	}
}

func TestSyncCommitOrder(t *testing.T) {
	s := mysqlSchemaStore(t)
	ctx := t.Context()
	long, release, err := s.begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	defer long.Rollback(ctx)
	insert := "INSERT INTO documents(`key`,kind,body,sha256,created_by,created_at,updated_at) VALUES(?,'note','body','hash','test',UTC_TIMESTAMP(6),UTC_TIMESTAMP(6))"
	var firstID, secondID, lastID int64
	if firstID, err = long.InsertID(ctx, insert, "sync/long-first"); err != nil {
		t.Fatal(err)
	}
	var pending int
	if err = long.QueryRow(ctx, `SELECT count(*) FROM sync_log WHERE txn=@hk_txn AND sync_id IS NULL`).Scan(&pending); err != nil || pending != 1 {
		t.Fatalf("pending=%d err=%v", pending, err)
	}
	// The older transaction has already written a source row and its journal.
	// A second writer must finish, including commit-time allocation, while it
	// remains open. A deadline makes an accidental early global lock fail fast.
	shortCtx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	if err = s.mysqlWriteTransaction(shortCtx, func(tx transaction) error {
		var insertErr error
		secondID, insertErr = tx.InsertID(shortCtx, insert, "sync/short")
		return insertErr
	}); err != nil {
		t.Fatalf("long transaction blocked unrelated commit: %v", err)
	}
	changes, meta, err := s.SyncDelta(ctx, 0, 100)
	if err != nil || len(changes) != 1 || changes[0].ModelID != fmt.Sprint(secondID) || meta.LastSyncID != meta.MaxSyncID {
		t.Fatalf("before long commit: %v %+v %v", changes, meta, err)
	}
	if lastID, err = long.InsertID(ctx, insert, "sync/long-last"); err != nil {
		t.Fatal(err)
	}
	if err = long.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	// Resume from the earlier trailer: neither pending row may be skipped.
	changes, final, err := s.SyncDelta(ctx, meta.LastSyncID, 100)
	if err != nil || len(changes) != 2 || changes[0].ModelID != fmt.Sprint(firstID) || changes[1].ModelID != fmt.Sprint(lastID) || changes[0].SyncID <= meta.MaxSyncID || changes[1].SyncID <= changes[0].SyncID || final.LastSyncID != final.MaxSyncID {
		t.Fatalf("after long commit: %v %+v %v", changes, final, err)
	}
	var nullCount int
	if err = s.db().QueryRow(ctx, `SELECT count(*) FROM sync_log WHERE sync_id IS NULL`).Scan(&nullCount); err != nil || nullCount != 0 {
		t.Fatalf("committed pending rows=%d err=%v", nullCount, err)
	}
}

func TestSyncPrunePendingRows(t *testing.T) {
	s := mysqlSchemaStore(t)
	ctx := t.Context()
	tx, release, err := s.begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, "INSERT INTO documents(`key`,kind,body,sha256,created_by,created_at,updated_at) VALUES('sync/pending','note','body','hash','test',UTC_TIMESTAMP(6),UTC_TIMESTAMP(6))"); err != nil {
		t.Fatal(err)
	}
	if _, err = tx.Exec(ctx, `UPDATE sync_log SET at=DATE_SUB(UTC_TIMESTAMP(6), INTERVAL 31 DAY) WHERE txn=@hk_txn`); err != nil {
		t.Fatal(err)
	}
	if n, err := s.PruneSync(ctx, time.Nanosecond); err != nil || n != 0 {
		t.Fatalf("prune pending=%d err=%v", n, err)
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	changes, meta, err := s.SyncDelta(ctx, 0, 100)
	if err != nil || len(changes) != 1 || meta.LastSyncID != meta.MaxSyncID {
		t.Fatalf("pending lost: %v %+v %v", changes, meta, err)
	}
}

func TestSyncDecisionDeleteAndTaskRetention(t *testing.T) {
	s := mysqlSchemaStore(t)
	ctx := t.Context()
	task, err := s.CreateTask(ctx, Task{Lane: "sync-delete", Title: "retained task", Kind: "implement", CreatedBy: "test", Project: projectPtr(testProjectName)})
	if err != nil {
		t.Fatal(err)
	}
	id := task.ID
	restWrite(t, s, `UPDATE tasks SET refs='{"decision_request":{"id":"delete-request","status":"open"}}' WHERE id=?`, id)
	restWrite(t, s, "INSERT INTO task_events(task_id,`from`,`to`,`by`,at) VALUES(?,'backlog','backlog','test',UTC_TIMESTAMP(6))", id)
	_, before, err := s.SyncDelta(ctx, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	tx, release, err := s.begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `UPDATE tasks SET refs='{}' WHERE id=?`, id); err != nil {
		t.Fatal(err)
	}
	if err = tx.Rollback(ctx); err != nil {
		t.Fatal(err)
	}
	// Task history is append-only: deleting a task that has history must fail
	// and roll back both source and journal changes. MySQL refuses it with a
	// RESTRICT foreign key (a cascade would skip the append-only trigger), so
	// the task needs a history row; PostgreSQL's per-statement trigger also
	// refused a task without one. Production closes tasks with terminal
	// transitions rather than hard deletion.
	if _, err = s.db().Exec(ctx, `DELETE FROM tasks WHERE id=?`, id); !errors.Is(mapDriverError(err), errForeignKeyViolation) {
		t.Fatalf("task delete err=%v, want a foreign key refusal", err)
	}
	changes, _, err := s.SyncDelta(ctx, before.MaxSyncID, 100)
	if err != nil || len(changes) != 0 {
		t.Fatalf("refused delete leaked journal rows: %v %v", changes, err)
	}
	// Removing the current request deletes only its decision projection.
	restWrite(t, s, `UPDATE tasks SET refs='{}' WHERE id=?`, id)
	changes, afterDelete, err := s.SyncDelta(ctx, before.MaxSyncID, 100)
	if err != nil || len(changes) != 2 {
		t.Fatalf("decision deletion changes=%v err=%v", changes, err)
	}
	seen := map[string]string{}
	for _, c := range changes {
		if seen[c.Model] != "" {
			t.Fatalf("duplicate change %+v", c)
		}
		seen[c.Model] = c.Action
	}
	if seen["task"] != "U" || seen["decision"] != "D" {
		t.Fatalf("changes=%v", changes)
	}
	dropped, err := s.TransitionTask(ctx, id, "dropped", "test", "no longer needed", nil, "")
	if err != nil || dropped.State != "dropped" {
		t.Fatalf("terminal task=%+v err=%v", dropped, err)
	}
	changes, _, err = s.SyncDelta(ctx, afterDelete.MaxSyncID, 100)
	// The state update and subsequent activity-clock update each emit a task row.
	if err != nil || len(changes) != 2 {
		t.Fatalf("terminal changes=%v err=%v", changes, err)
	}
	for _, change := range changes {
		if change.Model != "task" || change.Action != "U" || change.ModelID != fmt.Sprint(id) {
			t.Fatalf("terminal change=%+v", change)
		}
	}
}

func TestSyncAllocationFollowsEntryOrder(t *testing.T) {
	s := mysqlSchemaStore(t)
	ctx := t.Context()
	tx, release, err := s.begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, "INSERT INTO documents(`key`,kind,body,sha256,created_by,created_at,updated_at) WITH RECURSIVE g(n) AS (SELECT 1 UNION ALL SELECT n+1 FROM g WHERE n<32) SELECT CONCAT('sync/order/',n),'note','body','hash','test',UTC_TIMESTAMP(6),UTC_TIMESTAMP(6) FROM g"); err != nil {
		t.Fatal(err)
	}
	// Reverse the journal times before allocation so time order and entry_id
	// order disagree. (InnoDB keeps rows in entry_id order, so there is no
	// physical order to reverse.) All entries remain in this transaction.
	if _, err = tx.Exec(ctx, `UPDATE sync_log SET at=DATE_SUB(at, INTERVAL entry_id SECOND) WHERE txn=@hk_txn ORDER BY entry_id DESC`); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	rows, err := s.db().Query(ctx, `SELECT entry_id,sync_id FROM sync_log ORDER BY entry_id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var previous int64
	count := 0
	for rows.Next() {
		var entryID, syncID int64
		if err = rows.Scan(&entryID, &syncID); err != nil {
			t.Fatal(err)
		}
		if syncID <= previous {
			t.Fatalf("entry_id=%d sync_id=%d follows sync_id=%d", entryID, syncID, previous)
		}
		previous = syncID
		count++
	}
	if err = rows.Err(); err != nil {
		t.Fatal(err)
	}
	if count != 32 {
		t.Fatalf("journal rows=%d want=32", count)
	}
	changes, meta, err := s.SyncDelta(ctx, 0, 100)
	if err != nil || len(changes) != count || meta.LastSyncID != previous {
		t.Fatalf("delta=%v metadata=%+v err=%v", changes, meta, err)
	}
}

// PostgreSQL only, removed with slice 8 of hk 12353: it replays the
// PostgreSQL version 30 backfill; MySQL has no such step.
func TestSyncBackfillDuplicateDecisionIDs(t *testing.T) {
	s, pool := searchTestStore(t)
	ctx := t.Context()
	// Recreate the pre-sync database state in this isolated schema so the
	// real migration sees duplicate legacy IDs before any sync triggers exist.
	for _, query := range []string{
		`DROP FUNCTION handoffkeep_sync_emit(),handoffkeep_sync_allocate(),handoffkeep_sync_decision() CASCADE`,
		`DROP TABLE sync_log,sync_state,sync_decisions`,
		`DROP SEQUENCE sync_log_sync_id_seq`,
		`DELETE FROM schema_version WHERE version=30`,
	} {
		if _, err := pool.Exec(ctx, query); err != nil {
			t.Fatal(err)
		}
	}
	at := time.Now().UTC().Add(-time.Hour)
	var newest int64
	for i := 0; i < 3; i++ {
		id := seedTaskRow(t, pool, fmt.Sprintf("sync-legacy-%d", i), "legacy decision", "backlog")
		updated := at
		if i == 0 {
			updated = at.Add(-time.Hour)
		}
		if _, err := pool.Exec(ctx, `UPDATE tasks SET refs='{"decision_request":{"id":"shared/request","question":"legacy question"}}',updated_at=$2 WHERE id=$1`, id, updated); err != nil {
			t.Fatal(err)
		}
		newest = id
	}
	if err := s.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	var chosen int64
	if err := pool.QueryRow(ctx, `SELECT task_id FROM sync_decisions WHERE id='shared/request'`).Scan(&chosen); err != nil || chosen != newest {
		t.Fatalf("chosen task=%d want=%d err=%v", chosen, newest, err)
	}
	if err := s.migrate(ctx); err != nil {
		t.Fatalf("repeat migration: %v", err)
	}
}

func TestSyncDecisionOwnershipMovesBetweenTasks(t *testing.T) {
	s := mysqlSchemaStore(t)
	ctx := t.Context()
	first, err := s.CreateTask(ctx, Task{Lane: "sync-owner-first", Title: "first owner", Kind: "implement", CreatedBy: "test", Project: projectPtr(testProjectName)})
	if err != nil {
		t.Fatal(err)
	}
	second, err := s.CreateTask(ctx, Task{Lane: "sync-owner-second", Title: "second owner", Kind: "implement", CreatedBy: "test", Project: projectPtr(testProjectName)})
	if err != nil {
		t.Fatal(err)
	}
	claim := func(taskID int64, requestID, question string) {
		t.Helper()
		restWrite(t, s, `UPDATE tasks SET refs=JSON_OBJECT('decision_request',JSON_OBJECT('id',?,'question',?)),updated_at=? WHERE id=?`, requestID, question, time.Now().UTC(), taskID)
	}
	claim(first.ID, "shared/request", "first question")
	// The second task already owns a different projection. Replacing it must
	// clear that row before transferring the shared ID's unique task_id.
	claim(second.ID, "second/request", "previous second question")
	claim(second.ID, "shared/request", "second question")
	_, before, err := s.SyncDelta(ctx, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	restWrite(t, s, `UPDATE tasks SET refs='{}' WHERE id=?`, first.ID)
	changes, after, err := s.SyncDelta(ctx, before.LastSyncID, 100)
	if err != nil || len(changes) != 1 || changes[0].Model != "task" || changes[0].Action != "U" {
		t.Fatalf("old owner removal affected shared decision: %v err=%v", changes, err)
	}
	restWrite(t, s, `UPDATE tasks SET refs='{}' WHERE id=?`, second.ID)
	changes, _, err = s.SyncDelta(ctx, after.LastSyncID, 100)
	if err != nil || len(changes) != 2 || changes[0].Model != "decision" || changes[0].ModelID != "shared/request" || changes[0].Action != "D" || changes[1].Model != "task" || changes[1].Action != "U" {
		t.Fatalf("new owner removal changes=%v err=%v", changes, err)
	}
}
