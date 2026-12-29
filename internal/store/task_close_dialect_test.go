package store

import (
	"context"
	"errors"
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func init() {
	registerTaskAreaCase("task-close/completes-and-tells-the-lane", caseTaskCloseCompletes)
	registerTaskAreaCase("task-close/without-a-lane-tells-the-project-owner", caseTaskCloseWithoutLane)
	registerTaskAreaCase("task-close/each-row-holds-the-task", caseTaskCloseRows)
	registerTaskAreaCase("task-close/a-reopened-task-stays-open", caseTaskCloseReopened)
	registerTaskAreaCase("task-close/two-passes-close-once", caseTaskCloseTwoPasses)
	registerTaskAreaCase("task-close/a-claim-keeps-the-task-open", caseTaskCloseClaim)
	registerTaskAreaCase("task-close/a-failure-does-not-stop-the-pass", caseTaskCloseFailure)
	registerTaskAreaCase("task-close/a-pass-closes-at-most-the-limit", caseTaskCloseLimit)
}

// taskClosePass is the instant of a pass two hours on, when everything a
// fixture just wrote is more than an hour old.
func taskClosePass() time.Time { return time.Now().UTC().Add(2 * time.Hour) }

var taskCloseDigest = strings.Repeat("0123456789abcdef", 4)

func taskCloseReport(job string) string {
	return "reports/" + job + "/sha256/" + taskCloseDigest + ".md"
}

// taskCloseSQL writes a fixture state no public call writes. It commits through
// the store's transaction, which numbers the MySQL sync rows.
func taskCloseSQL(t *testing.T, s *Store, query string, args ...any) {
	t.Helper()
	ctx := t.Context()
	tx, release, err := s.begin(ctx)
	flowMust(t, err)
	defer release()
	defer tx.Rollback(ctx)
	_, err = tx.Exec(ctx, s.q(query, mysqlPlaceholders(query)), args...)
	flowMust(t, err)
	flowMust(t, tx.Commit(ctx))
}

// taskCloseClaimJob claims a job of task id and moves it to state spawned.
func taskCloseClaimJob(t *testing.T, s *Store, id int64, job string) {
	t.Helper()
	_, _, err := s.ClaimJob(t.Context(), Job{JobID: job, TaskID: &id, Host: "example-host", CreatedBy: "tester"})
	flowMust(t, err)
}

// taskCloseEndJob ends a claimed job with a report, as a worker's done does.
func taskCloseEndJob(t *testing.T, s *Store, job string) {
	t.Helper()
	spawned, completed, at := "spawned", "completed", time.Now().UTC()
	_, err := s.UpdateJob(t.Context(), job, JobUpdate{State: &spawned, At: &at})
	flowMust(t, err)
	report, digest := taskCloseReport(job), taskCloseDigest
	_, err = s.UpdateJob(t.Context(), job, JobUpdate{State: &completed, At: &at, ReportDoc: &report, ReportSHA256: &digest})
	flowMust(t, err)
}

// taskCloseFixture is a research task that meets every row once an hour has
// passed: claimed for a job that ended with a report.
func taskCloseFixture(t *testing.T, s *Store) (Task, string) {
	t.Helper()
	x := flowCaseTask(t, s, "research")
	job := flowCaseName("job")
	taskCloseClaimJob(t, s, x.ID, job)
	_, err := s.ClaimTask(t.Context(), x.ID, "tester", job, "")
	flowMust(t, err)
	taskCloseEndJob(t, s, job)
	x = flowCaseGet(t, s, x.ID)
	if x.State != StateResearching || x.Refs.JobID != job {
		t.Fatalf("fixture state=%q job=%q, want researching with %q", x.State, x.Refs.JobID, job)
	}
	return x, job
}

// taskCloseNotices lists the queued close notices of task id.
func taskCloseNotices(t *testing.T, s *Store, id int64) []NotificationOutbox {
	t.Helper()
	all, err := s.ListUnsentNotifications(t.Context(), 1000, time.Now().UTC().Add(-time.Hour))
	flowMust(t, err)
	var out []NotificationOutbox
	for _, n := range all {
		if strings.HasPrefix(n.EventID, fmt.Sprintf("task-close:%d:", id)) {
			out = append(out, n)
		}
	}
	return out
}

func taskClosed(closed []TaskClose, id int64) bool {
	return slices.ContainsFunc(closed, func(c TaskClose) bool { return c.TaskID == id })
}

// taskCloseStaysOpen runs a pass and also decides the task directly, past the
// candidate list: neither may change it, write the event or queue a notice.
func taskCloseStaysOpen(t *testing.T, s *Store, id int64, job string, at time.Time) {
	t.Helper()
	before := flowCaseGet(t, s, id)
	closed, err := s.CloseFinishedResearch(t.Context(), at)
	flowMust(t, err)
	if taskClosed(closed, id) {
		t.Fatalf("pass closed task %d", id)
	}
	direct, err := s.closeFinishedTask(t.Context(), id, at)
	flowMust(t, err)
	if direct != "" {
		t.Fatalf("task %d closed for job %q", id, direct)
	}
	after := flowCaseGet(t, s, id)
	if after.State != before.State {
		t.Fatalf("state %q -> %q, want unchanged", before.State, after.State)
	}
	if events := flowCaseEvents(after, SourceTaskClose, "job_ended/"+job); len(events) != 0 {
		t.Fatalf("events=%+v, want none", events)
	}
	if notices := taskCloseNotices(t, s, id); len(notices) != 0 {
		t.Fatalf("notices=%+v, want none", notices)
	}
}

// taskCloseWantClosed checks the close of x for job: the state, the evidence,
// the one event and the one notice, sent to lane.
func taskCloseWantClosed(t *testing.T, s *Store, x Task, job, lane string) {
	t.Helper()
	got := flowCaseGet(t, s, x.ID)
	report := taskCloseReport(job)
	if got.State != StateCompleted || got.Refs.Closure == nil || got.Refs.Closure.Evidence != "hk:doc "+report {
		t.Fatalf("task state=%q closure=%+v, want completed with the report", got.State, got.Refs.Closure)
	}
	events := flowCaseEvents(got, SourceTaskClose, "job_ended/"+job)
	if len(events) != 1 || events[0].To != StateCompleted || !events[0].Auto || !events[0].Applied || !strings.Contains(events[0].Note, job) {
		t.Fatalf("events=%+v, want one completion naming %s", events, job)
	}
	var notices []NotificationOutbox
	for _, n := range taskCloseNotices(t, s, x.ID) {
		if n.EventID == fmt.Sprintf("task-close:%d:%s", x.ID, job) {
			notices = append(notices, n)
		}
	}
	if len(notices) != 1 || notices[0].Kind != OutboxKindTaskDrift || notices[0].TargetLane != lane {
		t.Fatalf("notices=%+v, want one task_drift row for %q", notices, lane)
	}
	for _, want := range []string{fmt.Sprintf("#%d", x.ID), x.Title, "hk:doc " + report, fmt.Sprintf("handoffkeep tasks reopen %d --reason", x.ID)} {
		if !strings.Contains(notices[0].Text, want) {
			t.Fatalf("notice %q misses %q", notices[0].Text, want)
		}
	}
}

func caseTaskCloseCompletes(t *testing.T, s *Store) {
	x, job := taskCloseFixture(t, s)
	lastActivityAt := x.LastActivityAt
	at := taskClosePass()
	closed, err := s.CloseFinishedResearch(t.Context(), at)
	flowMust(t, err)
	if len(closed) != 1 || closed[0] != (TaskClose{TaskID: x.ID, JobID: job}) {
		t.Fatalf("closed=%+v, want task %d for %s", closed, x.ID, job)
	}
	taskCloseWantClosed(t, s, x, job, x.Lane)
	if got := flowCaseGet(t, s, x.ID); !got.LastActivityAt.Equal(lastActivityAt) {
		t.Fatalf("last_activity_at=%s, want unchanged %s", got.LastActivityAt, lastActivityAt)
	}
	closed, err = s.CloseFinishedResearch(t.Context(), at)
	flowMust(t, err)
	if len(closed) != 0 || len(taskCloseNotices(t, s, x.ID)) != 1 {
		t.Fatalf("second pass closed=%+v, want nothing new", closed)
	}
}

func caseTaskCloseWithoutLane(t *testing.T, s *Store) {
	closeWithoutLane := func(owner string) {
		t.Helper()
		x, job := taskCloseFixture(t, s)
		taskCloseSQL(t, s, `UPDATE tasks SET lane='' WHERE id=$1`, x.ID)
		closed, err := s.CloseFinishedResearch(t.Context(), taskClosePass())
		flowMust(t, err)
		if !taskClosed(closed, x.ID) {
			t.Fatalf("closed=%+v, want task %d", closed, x.ID)
		}
		taskCloseWantClosed(t, s, x, job, owner)
	}
	closeWithoutLane(effectiveProjectOwner(""))
	owner := flowCaseName("design")
	_, err := s.SetProjectDesignLane(t.Context(), flowCaseProject, owner, "tester", "test")
	flowMust(t, err)
	closeWithoutLane(owner)
}

func caseTaskCloseRows(t *testing.T, s *Store) {
	ctx := t.Context()
	at := taskClosePass()
	recent := at.Add(-30 * time.Minute)
	transition := func(t *testing.T, id int64, in TransitionInput) {
		t.Helper()
		in.By = "tester"
		_, err := s.TransitionTaskWith(ctx, id, in)
		flowMust(t, err)
	}
	for name, breakRow := range map[string]func(t *testing.T, x Task, job string){
		"1 kind is not research": func(t *testing.T, x Task, _ string) {
			taskCloseSQL(t, s, `UPDATE tasks SET kind='ops' WHERE id=$1`, x.ID)
		},
		"1 state is not started": func(t *testing.T, x Task, _ string) {
			transition(t, x.ID, TransitionInput{To: StateUnstarted})
		},
		"1 source is dots": func(t *testing.T, x Task, job string) {
			taskCloseSQL(t, s, `UPDATE tasks SET source='dots', source_ref=$1 WHERE id=$2`, job, x.ID)
		},
		"1 close rule is explicit": func(t *testing.T, x Task, _ string) {
			_, _, err := s.SetTaskCloseRule(ctx, x.ID, CloseRuleExplicit, "tester", "test")
			flowMust(t, err)
		},
		"2 job is not completed": func(t *testing.T, _ Task, job string) {
			taskCloseSQL(t, s, `UPDATE jobs SET state='escalated' WHERE job_id=$1`, job)
		},
		"2 job is a consult": func(t *testing.T, _ Task, job string) {
			taskCloseSQL(t, s, `UPDATE jobs SET role='consult' WHERE job_id=$1`, job)
		},
		"2 job has no end": func(t *testing.T, _ Task, job string) {
			taskCloseSQL(t, s, `UPDATE jobs SET ended_at=NULL WHERE job_id=$1`, job)
		},
		"2 job has no report document": func(t *testing.T, _ Task, job string) {
			taskCloseSQL(t, s, `UPDATE jobs SET report_doc='' WHERE job_id=$1`, job)
		},
		"2 job has no report digest": func(t *testing.T, _ Task, job string) {
			taskCloseSQL(t, s, `UPDATE jobs SET report_sha256=NULL WHERE job_id=$1`, job)
		},
		"2 job belongs to another task": func(t *testing.T, _ Task, job string) {
			other := flowCaseTask(t, s, "research")
			taskCloseSQL(t, s, `UPDATE jobs SET task_id=$1 WHERE job_id=$2`, other.ID, job)
		},
		"3 another job is claimed": func(t *testing.T, x Task, _ string) {
			taskCloseClaimJob(t, s, x.ID, flowCaseName("next"))
		},
		"3 another job is spawned": func(t *testing.T, x Task, _ string) {
			next := flowCaseName("next")
			taskCloseClaimJob(t, s, x.ID, next)
			taskCloseSQL(t, s, `UPDATE jobs SET state='spawned' WHERE job_id=$1`, next)
		},
		"4 a change references the task": func(t *testing.T, x Task, _ string) {
			_, err := s.ApplyChangeState(ctx, ChangeRef{Repo: "example/app", PR: 7}, ChangeStateWrite{
				HeadSHA: strings.Repeat("a", 40), State: ChangeOpen, Title: "a change", Author: "octo", ObservedAt: time.Now().UTC(), Source: "webhook",
			})
			flowMust(t, err)
			changes, err := s.ListChangesByPR(ctx, "https://github.com/example/app/pull/7", nil, 1)
			flowMust(t, err)
			if len(changes) != 1 {
				t.Fatalf("changes=%+v, want one", changes)
			}
			tx, release, err := s.begin(ctx)
			flowMust(t, err)
			defer release()
			defer tx.Rollback(ctx)
			flowMust(t, linkChangeTask(ctx, tx, changes[0].ID, x.ID, ChangeReferences, false, time.Now().UTC()))
			flowMust(t, tx.Commit(ctx))
		},
		"4 refs.pr is set": func(t *testing.T, x Task, _ string) {
			transition(t, x.ID, TransitionInput{To: "claimed", Refs: &TaskRefs{PR: "https://github.com/example/app/pull/8"}})
		},
		"5 awaiting a decision": func(t *testing.T, x Task, _ string) {
			taskCloseSQL(t, s, `UPDATE tasks SET awaiting_decision=true WHERE id=$1`, x.ID)
		},
		"5 open decision request": func(t *testing.T, x Task, _ string) {
			transition(t, x.ID, TransitionInput{To: "needs_decision", Note: "which way?"})
			taskCloseSQL(t, s, `UPDATE tasks SET awaiting_decision=false WHERE id=$1`, x.ID)
		},
		"5 open hand wait": func(t *testing.T, x Task, _ string) {
			_, err := s.AddTaskWait(ctx, x.ID, TaskWaitInput{OnKind: WaitOnOperator, Reason: "a step by hand"}, "tester")
			flowMust(t, err)
		},
		"5 blocked by an open task": func(t *testing.T, x Task, _ string) {
			blocker := flowCaseTask(t, s, "ops")
			_, err := s.AddTaskRelation(ctx, blocker.ID, RelationBlocks, x.ID, "tester")
			flowMust(t, err)
		},
		"5 a failed spawn": func(t *testing.T, x Task, _ string) {
			_, err := s.CreateTaskComment(ctx, x.ID, "tester", spawnFailedPrefix+"example rc=1")
			flowMust(t, err)
		},
		"6 an open sub-task": func(t *testing.T, x Task, _ string) {
			child := flowCaseTask(t, s, "research")
			_, _, err := s.SetTaskParent(ctx, child.ID, &x.ID, "tester")
			flowMust(t, err)
		},
		"7 the job ended within the hour": func(t *testing.T, _ Task, job string) {
			taskCloseSQL(t, s, `UPDATE jobs SET ended_at=$1 WHERE job_id=$2`, recent, job)
		},
		// Comments and events are append-only, so these two write a new row
		// with the recent time.
		"7 a comment within the hour": func(t *testing.T, x Task, _ string) {
			taskCloseSQL(t, s, `INSERT INTO task_comments(task_id,body,author,created_at) VALUES($1,$2,$3,$4)`, x.ID, "still on it", "tester", recent)
		},
		"7 a task event within the hour": func(t *testing.T, x Task, _ string) {
			tx, release, err := s.begin(ctx)
			flowMust(t, err)
			defer release()
			defer tx.Rollback(ctx)
			_, _, err = insertEvent(ctx, tx, taskEventInput{TaskID: x.ID, From: x.State, To: x.State, By: "tester", Note: "worked on by hand", Refs: x.Refs, At: recent})
			flowMust(t, err)
			flowMust(t, tx.Commit(ctx))
		},
	} {
		t.Run(name, func(t *testing.T) {
			x, job := taskCloseFixture(t, s)
			breakRow(t, x, job)
			taskCloseStaysOpen(t, s, x.ID, job, at)
		})
	}
	// Row 8 is task-close/a-reopened-task-stays-open. An unbroken fixture
	// still closes at the same instant, so no case above held by the clock.
	x, job := taskCloseFixture(t, s)
	closed, err := s.CloseFinishedResearch(ctx, at)
	flowMust(t, err)
	if !taskClosed(closed, x.ID) {
		t.Fatalf("closed=%+v, want the unbroken task %d", closed, x.ID)
	}
	taskCloseWantClosed(t, s, x, job, x.Lane)
}

func caseTaskCloseReopened(t *testing.T, s *Store) {
	ctx := t.Context()
	x, job := taskCloseFixture(t, s)
	_, err := s.CloseFinishedResearch(ctx, taskClosePass())
	flowMust(t, err)
	taskCloseWantClosed(t, s, x, job, x.Lane)

	_, err = s.ReopenTask(ctx, x.ID, "tester", "not finished")
	flowMust(t, err)
	_, err = s.TransitionTaskWith(ctx, x.ID, TransitionInput{To: StateResearching, By: "tester", NoJob: "resumed by hand", Refs: &TaskRefs{JobID: job}})
	flowMust(t, err)
	at := taskClosePass()
	closed, err := s.CloseFinishedResearch(ctx, at)
	flowMust(t, err)
	direct, err := s.closeFinishedTask(ctx, x.ID, at)
	flowMust(t, err)
	got := flowCaseGet(t, s, x.ID)
	if len(closed) != 0 || direct != "" || got.State != StateResearching {
		t.Fatalf("closed=%+v direct=%q state=%q, want the task left open", closed, direct, got.State)
	}
	if events, notices := flowCaseEvents(got, SourceTaskClose, "job_ended/"+job), taskCloseNotices(t, s, x.ID); len(events) != 1 || len(notices) != 1 {
		t.Fatalf("events=%d notices=%d, want the first close's one of each", len(events), len(notices))
	}

	next := flowCaseName("job")
	taskCloseClaimJob(t, s, x.ID, next)
	taskCloseEndJob(t, s, next)
	_, err = s.TransitionTaskWith(ctx, x.ID, TransitionInput{To: "claimed", By: "tester", Refs: &TaskRefs{JobID: next}})
	flowMust(t, err)
	closed, err = s.CloseFinishedResearch(ctx, taskClosePass())
	flowMust(t, err)
	if len(closed) != 1 || closed[0] != (TaskClose{TaskID: x.ID, JobID: next}) {
		t.Fatalf("closed=%+v, want task %d for %s", closed, x.ID, next)
	}
	taskCloseWantClosed(t, s, x, next, x.Lane)
}

func caseTaskCloseTwoPasses(t *testing.T, s *Store) {
	x, job := taskCloseFixture(t, s)
	at := taskClosePass()
	type pass struct {
		closed []TaskClose
		err    error
	}
	start := make(chan struct{})
	results := make(chan pass, 2)
	for range 2 {
		go func() {
			<-start
			closed, err := s.CloseFinishedResearch(context.Background(), at)
			results <- pass{closed, err}
		}()
	}
	close(start)
	total := 0
	for range 2 {
		got := <-results
		flowMust(t, got.err)
		total += len(got.closed)
	}
	if total != 1 {
		t.Fatalf("closes=%d, want 1", total)
	}
	taskCloseWantClosed(t, s, x, job, x.Lane)
	if notices := taskCloseNotices(t, s, x.ID); len(notices) != 1 {
		t.Fatalf("notices=%+v, want one", notices)
	}
}

func caseTaskCloseClaim(t *testing.T, s *Store) {
	ctx := t.Context()
	x, job := taskCloseFixture(t, s)
	at := taskClosePass()
	ids, err := s.taskCloseCandidates(ctx, at)
	flowMust(t, err)
	if !slices.Contains(ids, x.ID) {
		t.Fatalf("candidates=%v, want %d", ids, x.ID)
	}
	taskCloseClaimJob(t, s, x.ID, flowCaseName("next"))
	closed, err := s.closeTaskCandidates(ctx, ids, at)
	flowMust(t, err)
	if len(closed) != 0 {
		t.Fatalf("closed=%+v, want the claimed task left open", closed)
	}
	taskCloseStaysOpen(t, s, x.ID, job, at)

	// A claim waits for the lock a close decides under, so none lands between
	// the decision and its commit.
	tx, release, err := s.begin(ctx)
	flowMust(t, err)
	defer release()
	defer tx.Rollback(ctx)
	flowMust(t, s.lockTx(ctx, tx, flowTaskMutationLockID))
	claimed := make(chan error, 1)
	late := Job{JobID: flowCaseName("late"), TaskID: &x.ID, Host: "example-host", CreatedBy: "tester"}
	go func() {
		_, _, err := s.ClaimJob(context.Background(), late)
		claimed <- err
	}()
	select {
	case err := <-claimed:
		t.Fatalf("claim returned %v while the task-mutation lock was held", err)
	case <-time.After(300 * time.Millisecond):
	}
	flowMust(t, tx.Rollback(ctx))
	select {
	case err := <-claimed:
		flowMust(t, err)
	case <-time.After(30 * time.Second):
		t.Fatal("claim did not return once the lock was free")
	}
}

func caseTaskCloseFailure(t *testing.T, s *Store) {
	bad, badJob := taskCloseFixture(t, s)
	good, goodJob := taskCloseFixture(t, s)
	// A report key too long to be closure evidence fails the first candidate.
	taskCloseSQL(t, s, `UPDATE jobs SET report_doc=$1 WHERE job_id=$2`, strings.Repeat("r", 2000), badJob)
	closed, err := s.CloseFinishedResearch(t.Context(), taskClosePass())
	if !errors.Is(err, ErrClosureInvalid) || !strings.Contains(err.Error(), fmt.Sprintf("task %d:", bad.ID)) {
		t.Fatalf("err=%v, want the closure refusal of task %d", err, bad.ID)
	}
	if len(closed) != 1 || closed[0].TaskID != good.ID {
		t.Fatalf("closed=%+v, want only task %d", closed, good.ID)
	}
	taskCloseWantClosed(t, s, good, goodJob, good.Lane)
	if got := flowCaseGet(t, s, bad.ID); got.State != StateResearching || len(taskCloseNotices(t, s, bad.ID)) != 0 {
		t.Fatalf("failed task state=%q, want researching without a notice", got.State)
	}
}

func caseTaskCloseLimit(t *testing.T, s *Store) {
	for range TaskCloseLimit + 1 {
		taskCloseFixture(t, s)
	}
	at := taskClosePass()
	for _, want := range []int{TaskCloseLimit, 1, 0} {
		closed, err := s.CloseFinishedResearch(t.Context(), at)
		flowMust(t, err)
		if len(closed) != want {
			t.Fatalf("closed %d, want %d", len(closed), want)
		}
	}
}
