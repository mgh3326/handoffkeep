package store

import (
	"encoding/json"
	"fmt"
	"testing"
)

// MySQL has no backfill migration for deploy_record_projection: PutDocument
// writes it, and a record without a current row is read from its document. The
// PostgreSQL backfill and rebuild migrations have their own tests below.
func TestDeployProjectionPreviousWriter(t *testing.T) {
	s := mysqlSchemaStore(t)
	ctx := t.Context()
	key := "deploy/svc/20261105T010000Z"
	pr := testPR(9001)
	putDeploy(t, s, key, "svc", "success", []string{pr})
	var count int
	if err := s.db().QueryRow(ctx, "SELECT count(*) FROM deploy_record_projection WHERE `key`=?", key).Scan(&count); err != nil || count != 1 {
		t.Fatalf("projection count=%d err=%v", count, err)
	}
	x := changesFlowTask(t, s, "implement", StateReviewing, true)
	if res := send(t, s, mergeEvent(x.ID, pr)); res.State != StateDeployed {
		t.Fatalf("projected deploy: %+v", res)
	}

	// An old binary can update the document without updating the projection. A
	// hash mismatch must use the new document, not stale data.
	oldPR := testPR(9002)
	body, _ := json.Marshal(DeployRecord{Schema: DeployRecordSchema, Service: "svc", Result: "success", IncludedPRs: []string{oldPR}})
	mysqlSetupExec(t, s, "UPDATE documents SET body=?,sha256=? WHERE `key`=?", string(body), "old-writer-sha", key)
	records := deployRecordsOf(t, s, "deploy/svc/", 10)
	if len(records) != 1 {
		t.Fatalf("records=%+v", records)
	}
	rec, _, reasons := records[0].Classify("svc")
	if len(reasons) != 0 || len(rec.IncludedPRs) != 1 || rec.IncludedPRs[0] != oldPR {
		t.Fatalf("record=%+v reasons=%v", rec, reasons)
	}
	y := changesFlowTask(t, s, "implement", StateReviewing, true)
	if res := send(t, s, mergeEvent(y.ID, oldPR)); res.State != StateDeployed {
		t.Fatalf("old writer: %+v", res)
	}

	// A new key from the previous release has no projection at all.
	nextKey := "deploy/svc/20261105T020000Z"
	nextPR := testPR(9003)
	body, _ = json.Marshal(DeployRecord{Schema: DeployRecordSchema, Service: "svc", Result: "success", IncludedPRs: []string{nextPR}})
	mysqlSetupExec(t, s, "INSERT INTO documents(`key`,kind,session,job,body,sha256,created_by,created_at,updated_at) SELECT ?,kind,session,job,?,?,created_by,created_at,updated_at FROM documents WHERE `key`=?", nextKey, string(body), "previous-release", key)
	z := changesFlowTask(t, s, "implement", StateReviewing, true)
	if res := send(t, s, mergeEvent(z.ID, nextPR)); res.State != StateDeployed {
		t.Fatalf("new old-writer record: %+v", res)
	}
	records = deployRecordsOf(t, s, "deploy/svc/", 10)
	if len(records) != 2 || records[0].Key != nextKey {
		t.Fatalf("records=%+v", records)
	}
}

// PostgreSQL only, removed with slice 8 of hk 12353: it re-runs the PostgreSQL
// backfill migration.
func TestDeployProjectionBackfill(t *testing.T) {
	s := schemaStore(t, "deploy_projection")
	ctx := t.Context()
	key := "deploy/svc/20261105T010000Z"
	pr := testPR(9001)
	putDeploy(t, s, key, "svc", "success", []string{pr})
	// Re-run the registered migration over a document written before it.
	for _, q := range []string{`DROP TABLE deploy_record_projection`, `DELETE FROM schema_migrations WHERE id='20261109-deploy-record-projection'`} {
		if _, err := s.pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	var count int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM deploy_record_projection WHERE key=$1`, key).Scan(&count); err != nil || count != 1 {
		t.Fatalf("backfill count=%d err=%v", count, err)
	}
	x := flowTask(t, s, s.pool, "implement", StateReviewing, true)
	if res := send(t, s, mergeEvent(x.ID, pr)); res.State != StateDeployed {
		t.Fatalf("backfilled deploy: %+v", res)
	}
}

func TestDeployProjectionNonSuccessBeforeMerge(t *testing.T) {
	s := mysqlSchemaStore(t)
	for i, result := range []string{"failed", "rolled_back"} {
		pr := testPR(9100 + i)
		key := fmt.Sprintf("deploy/svc/20261105T%02d0000Z", i+3)
		putDeploy(t, s, key, "svc", result, []string{pr})
		task := changesFlowTask(t, s, "implement", StateReviewing, true)
		if res := send(t, s, mergeEvent(task.ID, pr)); res.State != StateMerged {
			t.Fatalf("%s: %+v", result, res)
		}
	}
}

// putNULDeploy writes a deploy record whose target escapes a NUL, and answers a
// check that the record reads back with it.
func putNULDeploy(t *testing.T, s *Store, key string) func() {
	t.Helper()
	body := `{"schema":"deploy-record/v0","service":"svc","target":"a\u0000b","result":"success","included_prs":[]}`
	if _, _, err := s.PutDocument(t.Context(), Document{Key: key, Kind: "report", Session: "test", Body: body, CreatedBy: "tester"}); err != nil {
		t.Fatal(err)
	}
	return func() {
		t.Helper()
		records := deployRecordsOf(t, s, "deploy/svc/", 10)
		if len(records) != 1 {
			t.Fatalf("records=%+v", records)
		}
		rec, _, reasons := records[0].Classify("svc")
		if len(reasons) != 0 || rec.Target != "a\x00b" {
			t.Fatalf("record=%+v reasons=%v", rec, reasons)
		}
	}
}

func TestDeployProjectionEscapedNULWrite(t *testing.T) {
	s := mysqlSchemaStore(t)
	key := "deploy/svc/20261105T090000Z"
	check := putNULDeploy(t, s, key)
	check()
	// Without a projection row the record is read from its document.
	if n, err := s.db().Exec(t.Context(), "DELETE FROM deploy_record_projection WHERE `key`=?", key); err != nil || n != 1 {
		t.Fatalf("drop projection row: n=%d err=%v", n, err)
	}
	check()
}

// PostgreSQL only, removed with slice 8 of hk 12353: it re-runs the PostgreSQL
// backfill migration.
func TestDeployProjectionEscapedNULBackfill(t *testing.T) {
	s := schemaStore(t, "deploy_projection_nul")
	ctx := t.Context()
	check := putNULDeploy(t, s, "deploy/svc/20261105T090000Z")
	for _, q := range []string{`DROP TABLE deploy_record_projection`, `DELETE FROM schema_migrations WHERE id='20261109-deploy-record-projection'`} {
		if _, err := s.pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if err := s.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	check()
}

const (
	failedStepKey  = "deploy/svc/20261105T100000Z"
	failedStepBody = `{"schema":"deploy-record/v0","service":"svc","target":"ncp","head_sha":"1111111111111111111111111111111111111111","result":"failed","failed_step":6,"failed_step_name":"interrupted","included_prs":[]}`
	// The previous binary's projection: the same record marshalled without the
	// new field. Its job_id carries the key's name as a plain string value, so
	// the serialized bytes contain the substring an earlier reader searched for
	// and only a reader that looks at the top-level key falls back to the body.
	failedStepOld = `{"schema":"deploy-record/v0","service":"svc","target":"ncp","head_sha":"1111111111111111111111111111111111111111","result":"failed","failed_step":6,"job_id":"failed_step_name","included_prs":[]}`
)

// A projection written before FailedStepName existed stores the marshalled
// record without the key. The reader must use the document body for it.
func TestDeployProjectionRecoversFailedStepName(t *testing.T) {
	s := mysqlSchemaStore(t)
	ctx := t.Context()
	if _, _, err := s.PutDocument(ctx, Document{Key: failedStepKey, Kind: "report", Session: "test", Body: failedStepBody, CreatedBy: "tester"}); err != nil {
		t.Fatal(err)
	}
	n, err := s.db().Exec(ctx, "UPDATE deploy_record_projection SET record=? WHERE `key`=?", failedStepOld, failedStepKey)
	if err != nil {
		t.Fatal(err)
	}
	if n != 1 {
		t.Fatal("projection row missing")
	}
	records := deployRecordsOf(t, s, "deploy/svc/", 10)
	if len(records) != 1 {
		t.Fatalf("records=%+v", records)
	}
	rec, _, reasons := records[0].Classify("svc")
	if len(reasons) != 0 || rec.FailedStepName == nil || *rec.FailedStepName != "interrupted" {
		t.Fatalf("record=%+v reasons=%v, want failed_step_name from the body", rec, reasons)
	}
}

// PostgreSQL only, removed with slice 8 of hk 12353: it re-runs the PostgreSQL
// rebuild migration, which fills a projection written without FailedStepName so
// that the body fallback is not needed forever.
func TestDeployProjectionFailedStepRebuild(t *testing.T) {
	s := schemaStore(t, "deploy_projection_failed_step")
	ctx := t.Context()
	if _, _, err := s.PutDocument(ctx, Document{Key: failedStepKey, Kind: "report", Session: "test", Body: failedStepBody, CreatedBy: "tester"}); err != nil {
		t.Fatal(err)
	}
	tag, err := s.pool.Exec(ctx, `UPDATE deploy_record_projection SET record=$2 WHERE key=$1`, failedStepKey, []byte(failedStepOld))
	if err != nil {
		t.Fatal(err)
	}
	if tag.RowsAffected() != 1 {
		t.Fatal("projection row missing")
	}
	// Re-run the registered rebuild over the old row.
	if _, err := s.pool.Exec(ctx, `DELETE FROM schema_migrations WHERE id='20261114-deploy-record-projection-failed-step'`); err != nil {
		t.Fatal(err)
	}
	if err := s.migrate(ctx); err != nil {
		t.Fatal(err)
	}
	var has bool
	if err := s.pool.QueryRow(ctx, `SELECT strpos(convert_from(record,'UTF8'), '"failed_step_name"') > 0 FROM deploy_record_projection WHERE key=$1`, failedStepKey).Scan(&has); err != nil {
		t.Fatal(err)
	}
	if !has {
		t.Fatal("rebuild did not add failed_step_name to the projection")
	}
}
