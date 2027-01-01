package store

import (
	"errors"
	"testing"
	"time"
)

func retentionChange(t *testing.T, s *Store, repo string, pr int, state string, mergedAt *time.Time) int64 {
	t.Helper()
	opened := time.Now().UTC()
	if mergedAt != nil && mergedAt.After(opened) {
		opened = mergedAt.Add(-time.Hour)
	}
	return mysqlSetupInsert(t, s, `INSERT INTO changes(repo, pr_number, state, head_sha, base_sha, merge_sha, opened_at, merged_at, created_at, updated_at)
VALUES(?,?,?,'aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa','bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb',NULL,?,?,NOW(6),NOW(6))`, repo, pr, state, opened, mergedAt)
}

func retentionReview(t *testing.T, s *Store, changeID int64, head, job string) {
	t.Helper()
	mysqlSetupExec(t, s, `INSERT INTO reviews(change_id, reviewed_head, round, pass, lens, reviewer_job_id, recorded_at)
VALUES(?,?,1,1,'correctness',?,NOW(6))`, changeID, head, job)
}

func retentionJob(t *testing.T, s *Store, jobID, state string, endedAt *time.Time) {
	t.Helper()
	mysqlSetupExec(t, s, `INSERT INTO jobs(job_id, task_id, host, state, created_by, created_at, updated_at, ended_at)
VALUES(?,0,'test-host',?,'tester',NOW(6),NOW(6),?)`, jobID, state, endedAt)
}

// docsFlowTask is the tasks area's flowTask on MySQL.
func docsFlowTask(t *testing.T, s *Store, kind, state string, withLinkage bool) Task {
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

func retentionDoc(t *testing.T, s *Store, key, kind, job string, taskID *int64) Document {
	t.Helper()
	d, _, err := s.PutDocument(t.Context(), Document{Key: key, Kind: kind, Body: "body of " + key, CreatedBy: "tester", Job: job, TaskID: taskID})
	if err != nil {
		t.Fatal(err)
	}
	return d
}

// TestPruneRetentionDeletesOnlyMergedEndedOld covers the retention contract:
// a screens/* document is deleted only when its job ended at least 30 days
// ago, other prefixes are never touched, deletions are audited, and a second
// run deletes nothing.
func TestPruneRetentionDeletesOnlyMergedEndedOld(t *testing.T) {
	s := mysqlSchemaStore(t)
	ctx := t.Context()
	const day = 24 * time.Hour
	now := time.Now().UTC()
	old := now.Add(-40 * day)
	fresh := now.Add(-5 * day)
	cutoff := now.Add(-30 * day)

	mergedOld := retentionChange(t, s, "example/app", 101, "merged", &old)
	mergedFresh := retentionChange(t, s, "example/app", 102, "merged", &fresh)
	openOld := retentionChange(t, s, "example/app", 103, "open", nil)
	retentionReview(t, s, mergedOld, "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa", "mwr-101-aaa-p1-1")
	retentionReview(t, s, mergedFresh, "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb", "mwr-102-bbb-p1-2")
	retentionReview(t, s, openOld, "cccccccccccccccccccccccccccccccccccccccc", "mwr-103-ccc-p1-3")
	retentionJob(t, s, "job-old", "completed", &old)
	retentionJob(t, s, "job-fresh", "completed", &fresh)
	retentionJob(t, s, "job-running", "spawned", nil)

	reviewOld := retentionDoc(t, s, "review/mwr-101-aaa-p1-1", "brief", "mwr-101-aaa-p1-1", nil)
	retentionDoc(t, s, "review/mwr-102-bbb-p1-2", "brief", "mwr-102-bbb-p1-2", nil)
	retentionDoc(t, s, "review/mwr-103-ccc-p1-3", "brief", "mwr-103-ccc-p1-3", nil)
	retentionDoc(t, s, "review/mwr-999-zzz-p1-9", "brief", "mwr-999-zzz-p1-9", nil)
	bound := retentionDoc(t, s, "review/mwr-101-second-p1-5", "brief", "mwr-101-aaa-p1-1", nil)
	mysqlSetupExec(t, s, `INSERT INTO yt_article_bindings(document_id,tenant,article_id,project_id,origin,bound_by,bound_at) VALUES(?,'tenant','article-1','PROJ','import_verified','test',NOW(6))`, bound.ID)
	task := docsFlowTask(t, s, "implement", "backlog", false)
	mysqlSetupExec(t, s, `INSERT INTO change_tasks(change_id, task_id, relation, created_at) VALUES(?,?,'implements',NOW(6))`, mergedOld, task.ID)
	// The same task also implements the still-open change: its open prompt
	// must survive even though the task has a merged change.
	mysqlSetupExec(t, s, `INSERT INTO change_tasks(change_id, task_id, relation, created_at) VALUES(?,?,'implements',NOW(6))`, openOld, task.ID)
	// Its job is the open change's reviewer and its task also has the old
	// merged change: kept.
	openTask := retentionDoc(t, s, "review/mwr-103-ontask-p1-6", "brief", "mwr-103-ccc-p1-3", &task.ID)
	// No job at all: kept.
	emptyJobTask := retentionDoc(t, s, "review/mwr-101-nojob-p1-7", "brief", "", &task.ID)
	screensOld := retentionDoc(t, s, "screens/job-old/pane.txt", "evidence", "job-old", nil)
	retentionDoc(t, s, "screens/job-fresh/pane.txt", "evidence", "job-fresh", nil)
	retentionDoc(t, s, "screens/job-running/pane.txt", "evidence", "job-running", nil)
	screensFallback := retentionDoc(t, s, "screens/job-old/other.txt", "evidence", "", nil)
	retentionDoc(t, s, "briefs/2026-01-01/keep.md", "brief", "", nil)

	dry, err := s.PruneRetention(ctx, cutoff, 100, false, "test")
	if err != nil {
		t.Fatal(err)
	}
	if dry.Applied || dry.Deleted != 0 {
		t.Fatalf("dry run = %+v, want no deletes", dry)
	}
	// Eligible: screensOld, screensFallback.
	if dry.Matched != 2 || dry.SkippedBound != 0 || dry.Bytes == 0 {
		t.Fatalf("dry run counts = %+v, want matched 2 skipped_bound 0 bytes > 0", dry)
	}
	// Prefix totals: 7 review + 4 screens = 11, minus 2 eligible = 9 kept.
	if dry.KeptActive != 9 {
		t.Fatalf("dry run kept_active = %d, want 9", dry.KeptActive)
	}
	for _, d := range []Document{reviewOld, screensOld, screensFallback, bound, openTask, emptyJobTask} {
		if !docExists(t, s, d.Key) {
			t.Fatalf("dry run deleted %s", d.Key)
		}
	}

	applied, err := s.PruneRetention(ctx, cutoff, 100, true, "tester")
	if err != nil {
		t.Fatal(err)
	}
	if !applied.Applied || applied.Deleted != 2 || applied.SkippedBound != 0 {
		t.Fatalf("apply = %+v, want deleted 2 skipped_bound 0", applied)
	}
	if applied.ReviewDeleted != 0 || applied.ScreensDeleted != 2 {
		t.Fatalf("apply per-prefix = %+v, want review 0 screens 2", applied)
	}
	for _, key := range []string{screensOld.Key, screensFallback.Key} {
		if docExists(t, s, key) {
			t.Fatalf("apply left eligible %s", key)
		}
	}
	for _, key := range []string{"review/mwr-102-bbb-p1-2", "review/mwr-103-ccc-p1-3", "review/mwr-999-zzz-p1-9", openTask.Key, emptyJobTask.Key, bound.Key, "screens/job-fresh/pane.txt", "screens/job-running/pane.txt", "briefs/2026-01-01/keep.md"} {
		if !docExists(t, s, key) {
			t.Fatalf("apply deleted kept %s", key)
		}
	}
	var logs int
	if err := s.db().QueryRow(ctx, `SELECT count(*) FROM doc_prune_log WHERE pruned_by='tester'`).Scan(&logs); err != nil {
		t.Fatal(err)
	}
	if logs != 2 {
		t.Fatalf("audit log rows = %d, want 2", logs)
	}
	var loggedSHA string
	if err := s.db().QueryRow(ctx, `SELECT sha256 FROM doc_prune_log WHERE document_key=?`, screensOld.Key).Scan(&loggedSHA); err != nil {
		t.Fatal(err)
	}
	if loggedSHA != screensOld.SHA256 {
		t.Fatalf("audit sha = %s, want %s", loggedSHA, screensOld.SHA256)
	}

	again, err := s.PruneRetention(ctx, cutoff, 100, true, "tester")
	if err != nil {
		t.Fatal(err)
	}
	if again.Deleted != 0 || again.Matched != 0 || again.SkippedBound != 0 {
		t.Fatalf("second run = %+v, want deleted 0 matched 0 skipped_bound 0", again)
	}
}

// TestPruneRetentionRefusesBadInput keeps the retention pruner bounded and
// identified: no zero or future cutoff, no out-of-range limit, no anonymous
// run.
func TestPruneRetentionRefusesBadInput(t *testing.T) {
	s := mysqlSchemaStore(t)
	ctx := t.Context()
	cutoff := time.Now().UTC().Add(-30 * 24 * time.Hour)
	for _, tc := range []struct {
		name     string
		cutoff   time.Time
		limit    int
		prunedBy string
	}{
		{"zero cutoff", time.Time{}, 10, "test"},
		{"future cutoff", time.Now().UTC().Add(time.Hour), 10, "test"},
		{"zero limit", cutoff, 0, "test"},
		{"over limit", cutoff, DocRetentionMaxLimit + 1, "test"},
		{"no who", cutoff, 10, ""},
	} {
		if _, err := s.PruneRetention(ctx, tc.cutoff, tc.limit, true, tc.prunedBy); !errors.Is(err, ErrDocPruneInvalid) {
			t.Fatalf("%s: err = %v, want ErrDocPruneInvalid", tc.name, err)
		}
	}
}

// TestPruneRetentionRespectsLimit deletes at most limit documents per run.
func TestPruneRetentionRespectsLimit(t *testing.T) {
	s := mysqlSchemaStore(t)
	ctx := t.Context()
	old := time.Now().UTC().Add(-40 * 24 * time.Hour)
	cutoff := time.Now().UTC().Add(-30 * 24 * time.Hour)
	for i, job := range []string{"job-l1", "job-l2", "job-l3"} {
		retentionJob(t, s, job, "completed", &old)
		retentionDoc(t, s, "screens/"+job+"/pane.txt", "evidence", job, nil)
		_ = i
	}
	res, err := s.PruneRetention(ctx, cutoff, 2, true, "test")
	if err != nil {
		t.Fatal(err)
	}
	if res.Deleted != 2 || res.Matched != 3 {
		t.Fatalf("limit 2 apply = %+v, want deleted 2 of matched 3", res)
	}
}

// TestPruneRetentionKeepsReviewDocWithReviewerJob (hk 12350): a review/mwr-*
// document whose reviewer job id is set on a change merged long ago is not
// deleted with the merge link off. The two screens/* documents of an ended job
// pin what stays: the unbound one is deleted, the bound one is counted and kept.
func TestPruneRetentionKeepsReviewDocWithReviewerJob(t *testing.T) {
	s := mysqlSchemaStore(t)
	w := newMLWorld(t, s)
	s.setRetentionMergeLinkApply(false)
	task := w.task("reviewer-job")
	cid := w.change("example/app", 801, "merged", w.daysAgo(40), sha40('1'), task)
	job := "mwr-801-1111111-p1-1"
	w.exec(`INSERT INTO reviews(change_id, reviewed_head, round, pass, lens, recorded_at, reviewer_job_id) VALUES(?,?,2,1,'correctness',?,?)`, cid, sha40('1'), w.now, job)
	review := w.doc("review/"+job, job, &task)
	w.endJob("job-reviewer-job", 40)
	screen := w.doc("screens/job-reviewer-job/pane.txt", "job-reviewer-job", nil)
	bound := w.doc("screens/job-reviewer-job/bound.txt", "job-reviewer-job", nil)
	w.bind(bound)

	dry := w.run(false)
	if dry.Matched != 2 || dry.SkippedBound != 1 || dry.KeptActive != 1 || dry.Bytes != int64(len("body of "+screen.Key)) {
		t.Fatalf("dry run = %+v, want matched 2 skipped_bound 1 kept_active 1 and the unbound screen's bytes", dry)
	}
	applied := w.run(true)
	if applied.Deleted != 1 || applied.ScreensDeleted != 1 || applied.ReviewDeleted != 0 || applied.MergeLinkDeleted != 0 {
		t.Fatalf("apply = %+v, want the unbound screen only", applied)
	}
	w.assertKeys([]string{screen.Key}, []string{review.Key, bound.Key})
}
