package store

import (
	"testing"
	"time"
)

// MySQL versions of fixtures that live in other areas' files, for the store
// tests of area "rest" (hk 12489). The originals stay for the tests that still
// run on PostgreSQL.

// restWrite runs one setup statement that writes tables by hand, as the
// original fixtures do on PostgreSQL: the sync triggers fire and the commit
// numbers their rows. mysqlSetupExec skips those triggers.
func restWrite(t *testing.T, s *Store, query string, args ...any) {
	t.Helper()
	if err := s.mysqlWriteTransaction(t.Context(), func(tx transaction) error {
		_, err := tx.Exec(t.Context(), query, args...)
		return err
	}); err != nil {
		t.Fatal(err)
	}
}

// restInsert is restWrite for an insert, answering the new row's id.
func restInsert(t *testing.T, s *Store, query string, args ...any) int64 {
	t.Helper()
	var id int64
	if err := s.mysqlWriteTransaction(t.Context(), func(tx transaction) error {
		var err error
		id, err = tx.InsertID(t.Context(), query, args...)
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return id
}

// restFlowTask is flowTask.
func restFlowTask(t *testing.T, s *Store, kind, state string, withLinkage bool) Task {
	t.Helper()
	x, err := s.CreateTask(t.Context(), Task{Lane: relaneLane(t, "flow"), Title: "flow " + state, Kind: kind, Priority: 5, CreatedBy: "tester", Project: projectPtr(testProjectName)})
	if err != nil {
		t.Fatal(err)
	}
	if withLinkage {
		restWrite(t, s, `UPDATE tasks SET state=?, claimed_by='seed-worker', refs=JSON_SET(refs,'$.job_id','seed-job') WHERE id=?`, state, x.ID)
	} else {
		restWrite(t, s, `UPDATE tasks SET state=? WHERE id=?`, state, x.ID)
	}
	return stateOf(t, s, x.ID)
}

// restAgeTask is ageTask.
func restAgeTask(t *testing.T, s *Store, id int64, at time.Time) {
	t.Helper()
	var events, comments int
	if err := s.db().QueryRow(t.Context(), `SELECT (SELECT count(*) FROM task_events WHERE task_id=?),(SELECT count(*) FROM task_comments WHERE task_id=?)`, id, id).Scan(&events, &comments); err != nil {
		t.Fatal(err)
	}
	if events != 0 || comments != 0 {
		t.Fatalf("restAgeTask: task %d already has %d events and %d comments", id, events, comments)
	}
	restWrite(t, s, `UPDATE tasks SET created_at=? WHERE id=?`, at, id)
	restWrite(t, s, `UPDATE jobs SET updated_at=? WHERE task_id=?`, at, id)
}

// restSeedTaskRow is seedTaskRow.
func restSeedTaskRow(t *testing.T, s *Store, lane, title, state string) int64 {
	t.Helper()
	return restInsert(t, s, `INSERT INTO tasks(lane,title,kind,state,created_by,created_at,updated_at,last_activity_at) VALUES(?,?,'implement',?,'search-test',UTC_TIMESTAMP(6),UTC_TIMESTAMP(6),UTC_TIMESTAMP(6))`, lane, title, state)
}

// restApplyEvent is applyEvent.
func restApplyEvent(t *testing.T, s *Store, id int64, ev sourceEvent) TaskEventResult {
	t.Helper()
	ctx := t.Context()
	var res TaskEventResult
	if err := s.mysqlWriteTransaction(ctx, func(tx transaction) error {
		var x Task
		if err := scanTask(tx.QueryRow(ctx, `SELECT `+taskColumns+` FROM tasks WHERE id=? FOR UPDATE`, id), &x); err != nil {
			return err
		}
		var err error
		res, err = s.applySourceEventTx(ctx, tx, x, ev, time.Now().UTC())
		return err
	}); err != nil {
		t.Fatal(err)
	}
	return res
}

// restDecisionRowsWhere is decisionRowsWhere; where uses ? placeholders.
func restDecisionRowsWhere(t *testing.T, s *Store, where string, args ...any) []DecisionRecord {
	t.Helper()
	rows, err := s.db().Query(t.Context(), `SELECT `+decisionRecordColumns+` FROM decision_requests WHERE `+where+` ORDER BY id`, args...)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	out := []DecisionRecord{}
	for rows.Next() {
		var x DecisionRecord
		if err := scanDecisionRecord(rows, &x, time.Now().UTC()); err != nil {
			t.Fatal(err)
		}
		out = append(out, x)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// restMustChange is mustChange.
func restMustChange(t *testing.T, s *Store, repo string, n int) changeRow {
	t.Helper()
	var c changeRow
	if err := s.db().QueryRow(t.Context(), `SELECT id,state,head_sha,base_sha,merge_sha,merged_at,reverted_by_change_id,priority,depends_on_change_id,depends_on_state FROM changes WHERE repo=? AND pr_number=?`, repo, n).
		Scan(&c.ID, &c.State, &c.Head, &c.Base, &c.Merge, &c.MergedAt, &c.RevertedBy, &c.Priority, &c.DependsOn, &c.DependsOnState); err != nil {
		t.Fatalf("no change for %s#%d: %v", repo, n, err)
	}
	return c
}
