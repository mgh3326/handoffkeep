package store

import (
	"testing"
	"time"
)

// MySQL forms of setup helpers whose PostgreSQL forms live in files of other
// areas (flowTask, setRefsPR, attemptsOf). The tests of the changes area use
// these; the others stay on the PostgreSQL forms.

// changesFlowTask is flowTask on MySQL: it files a task through CreateTask and
// forces its state in SQL. withLinkage also gives it a claimant and job link.
func changesFlowTask(t *testing.T, s *Store, kind, state string, withLinkage bool) Task {
	t.Helper()
	ctx := t.Context()
	x, err := s.CreateTask(ctx, Task{Lane: relaneLane(t, "flow"), Title: "flow " + state, Kind: kind, Priority: 5, CreatedBy: "tester", Project: projectPtr(testProjectName)})
	if err != nil {
		t.Fatal(err)
	}
	if withLinkage {
		mysqlSetupExec(t, s, `UPDATE tasks SET state=?, claimed_by='seed-worker', refs=JSON_SET(refs,'$.job_id','seed-job') WHERE id=?`, state, x.ID)
	} else {
		mysqlSetupExec(t, s, `UPDATE tasks SET state=? WHERE id=?`, state, x.ID)
	}
	got, found, err := s.GetTask(ctx, x.ID)
	if err != nil || !found {
		t.Fatalf("seed found=%t err=%v", found, err)
	}
	return got
}

// changesSetRefsPR is setRefsPR on MySQL.
func changesSetRefsPR(t *testing.T, s *Store, id int64, pr string) {
	t.Helper()
	mysqlSetupExec(t, s, `UPDATE tasks SET refs=JSON_SET(refs,'$.pr',?) WHERE id=?`, pr, id)
}

// changesAttemptsOf is attemptsOf on MySQL.
func changesAttemptsOf(t *testing.T, s *Store, taskID int64) []attemptRow {
	t.Helper()
	rows, err := s.db().Query(t.Context(), `SELECT id,channel,event_key,COALESCE(request_id,''),COALESCE(question_revision,0),COALESCE(provenance,''),actor,result FROM decision_answer_attempts WHERE task_id=? ORDER BY id`, taskID)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []attemptRow
	for rows.Next() {
		var a attemptRow
		if err := rows.Scan(&a.ID, &a.Channel, &a.EventKey, &a.Root, &a.Revision, &a.Provenance, &a.Actor, &a.Result); err != nil {
			t.Fatal(err)
		}
		out = append(out, a)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// changesMySQLTable says whether the test's database has the table.
func changesMySQLTable(t *testing.T, s *Store, table string) bool {
	t.Helper()
	var found bool
	if err := s.db().QueryRow(t.Context(), `SELECT EXISTS(SELECT 1 FROM information_schema.tables WHERE table_schema=DATABASE() AND table_name=?)`, table).Scan(&found); err != nil {
		t.Fatal(err)
	}
	return found
}

// changesMySQLMigrated fails unless the ledger records every MySQL migration.
// MySQL has no schema_version table: this is its form of max(version).
func changesMySQLMigrated(t *testing.T, s *Store) {
	t.Helper()
	current, err := mysqlMigrationsCurrent(t.Context(), s.mysqlPool, mysqlMigrations)
	if err != nil || !current {
		t.Fatalf("mysql migrations current=%v err=%v", current, err)
	}
}

// changesInsertReview records one task-event review pass in its own committed
// transaction.
func changesInsertReview(t *testing.T, s *Store, changeID int64, rv TaskEventReview) {
	t.Helper()
	ctx := t.Context()
	tx, release, err := s.begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	defer tx.Rollback(ctx)
	if err = insertReviewTxMySQL(ctx, tx, changeID, rv, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}
