package store

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func linkPRToTask(t *testing.T, s *Store, taskID int64, prn int) {
	t.Helper()
	pr := testPR(prn)
	send(t, s, TaskSourceEvent{Source: SourceMergewakePR, SourceRef: pr, TaskID: taskID, PR: pr})
}

func applyClosedState(t *testing.T, s *Store, prn int, at time.Time) ChangeWriteResult {
	t.Helper()
	res, err := s.ApplyChangeState(t.Context(), ChangeRef{Repo: "example/app", PR: prn}, ChangeStateWrite{
		HeadSHA: testSHA1, State: ChangeClosed, ObservedAt: at, Source: "poll",
	})
	if err != nil {
		t.Fatalf("close PR %d: %v", prn, err)
	}
	return res
}

func returnTransitions(x Task) []TaskEvent {
	var out []TaskEvent
	for _, e := range x.Events {
		if e.Kind == TaskEventTransition && e.From == StateReviewing && e.To == StateUnstarted {
			out = append(out, e)
		}
	}
	return out
}

// TestImplementCompletesWithOnlyClosedChange (hk 9490 acceptance 1): a closed
// implements change that never merged does not keep an implement task from
// completing with closure evidence.
func TestImplementCompletesWithOnlyClosedChange(t *testing.T) {
	s := schemaStore(t, "closed_complete")
	ctx := t.Context()
	x := flowTask(t, s, s.pool, "implement", StateDeveloping, true)
	prn := 9101
	linkPRToTask(t, s, x.ID, prn)
	if _, err := s.pool.Exec(ctx, `UPDATE changes SET state='closed' WHERE repo='example/app' AND pr_number=$1`, prn); err != nil {
		t.Fatal(err)
	}
	got, err := s.TransitionTaskWith(ctx, x.ID, TransitionInput{To: StateCompleted, By: "tester", Evidence: "closed PR never merged"})
	if err != nil || got.State != StateCompleted {
		t.Fatalf("implement completed with only a closed change: state=%s err=%v", got.State, err)
	}
	if got.Refs.Closure == nil || got.CompletedAt == nil {
		t.Fatalf("completed without closure evidence: %+v", got)
	}
}

// TestImplementCompletionBlockedByOpenChange (hk 9490 acceptance 3): an open
// implements change still refuses completion and the refusal names the PR.
func TestImplementCompletionBlockedByOpenChange(t *testing.T) {
	s := schemaStore(t, "closed_open_block")
	ctx := t.Context()
	x := flowTask(t, s, s.pool, "implement", StateDeveloping, true)
	prn := 9102
	linkPRToTask(t, s, x.ID, prn)
	_, err := s.TransitionTaskWith(ctx, x.ID, TransitionInput{To: StateCompleted, By: "tester", Evidence: "done"})
	if !errors.Is(err, ErrTaskConflict) {
		t.Fatalf("completed with an open PR: err=%v, want ErrTaskConflict", err)
	}
	if !strings.Contains(err.Error(), fmt.Sprintf("example/app#%d", prn)) || !strings.Contains(err.Error(), "(open)") {
		t.Fatalf("refusal %q does not name the open PR", err.Error())
	}
	if got := stateOf(t, s, x.ID); got.State == StateCompleted {
		t.Fatalf("refused completion moved the task: %s", got.State)
	}
}

// TestClosedPRStateWriteReturnsReviewingTask (hk 9490 acceptance 2): a state
// write that moves a PR to closed returns its reviewing implementing task to
// unstarted, clearing the claim fields while keeping the change link.
func TestClosedPRStateWriteReturnsReviewingTask(t *testing.T) {
	s := schemaStore(t, "closed_pr_return")
	ctx := t.Context()
	x := flowTask(t, s, s.pool, "implement", StateReviewing, true)
	prn := 9103
	linkPRToTask(t, s, x.ID, prn)
	if _, err := s.pool.Exec(ctx, `UPDATE tasks SET refs=refs||'{"head_sha":"abc123","report_path":"report.md"}'::jsonb WHERE id=$1`, x.ID); err != nil {
		t.Fatal(err)
	}
	before := stateOf(t, s, x.ID)
	if before.ClaimedBy == "" || before.Refs.JobID == "" || before.Refs.PR != testPR(prn) {
		t.Fatalf("setup: task has no claim or PR link: %+v", before)
	}
	res := applyClosedState(t, s, prn, time.Now().UTC())
	if !res.Sections[SectionState].Applied {
		t.Fatalf("closed write not applied: %+v", res)
	}
	got := stateOf(t, s, x.ID)
	if got.State != StateUnstarted || got.ClaimedBy != "" || got.Refs.JobID != "" || got.Refs.PR != "" || got.Refs.HeadSHA != "" || got.Refs.ReportPath != "" {
		t.Fatalf("task after closed write: state=%s claim=%q refs=%+v", got.State, got.ClaimedBy, got.Refs)
	}
	changes, err := s.ListChangesByTask(ctx, x.ID, nil, 100)
	if err != nil {
		t.Fatal(err)
	}
	listed := false
	for _, c := range changes {
		if c.PR == testPR(prn) {
			listed = true
		}
	}
	if !listed {
		t.Fatalf("closed change is no longer listed for the task: %+v", changes)
	}
	last := lastEvent(t, s, x.ID)
	want := fmt.Sprintf("PR example/app#%d closed without merge; returned from reviewing (previous job seed-job)", prn)
	if last.Kind != TaskEventTransition || last.From != StateReviewing || last.To != StateUnstarted || last.By != "hk" || last.Note != want {
		t.Fatalf("last event = %+v, want by hk note %q", last, want)
	}
}

// TestClosedPRStateWriteLeavesTaskWithOpenChangeReviewing (hk 9490 acceptance
// 4): one open implements change keeps the task in reviewing when another
// implements change closes.
func TestClosedPRStateWriteLeavesTaskWithOpenChangeReviewing(t *testing.T) {
	s := schemaStore(t, "closed_pr_two_changes")
	x := flowTask(t, s, s.pool, "implement", StateReviewing, true)
	closedPR, openPR := 9104, 9105
	linkPRToTask(t, s, x.ID, closedPR)
	linkPRToTask(t, s, x.ID, openPR)
	before := stateOf(t, s, x.ID)
	applyClosedState(t, s, closedPR, time.Now().UTC())
	got := stateOf(t, s, x.ID)
	if got.State != StateReviewing || got.ClaimedBy != before.ClaimedBy || got.Refs.JobID != before.Refs.JobID || len(got.Events) != len(before.Events) {
		t.Fatalf("task with an open implements change moved: state=%s claim=%q events %d -> %d", got.State, got.ClaimedBy, len(before.Events), len(got.Events))
	}
}

// TestClosedPRStateWriteReturnIsIdempotentAndStaleIgnored (hk 9490 acceptance
// 5): replaying the closed write leaves the returned task unchanged, and an
// older closed write changes nothing.
func TestClosedPRStateWriteReturnIsIdempotentAndStaleIgnored(t *testing.T) {
	s := schemaStore(t, "closed_pr_replay")
	base := time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)

	x := flowTask(t, s, s.pool, "implement", StateReviewing, true)
	prn := 9106
	linkPRToTask(t, s, x.ID, prn)
	applyClosedState(t, s, prn, base.Add(10*time.Minute))
	first := stateOf(t, s, x.ID)
	if first.State != StateUnstarted || len(returnTransitions(first)) != 1 {
		t.Fatalf("first closed write: state=%s returns=%d", first.State, len(returnTransitions(first)))
	}
	applyClosedState(t, s, prn, base.Add(10*time.Minute))
	replayed := stateOf(t, s, x.ID)
	if replayed.State != first.State || !replayed.UpdatedAt.Equal(first.UpdatedAt) || len(returnTransitions(replayed)) != 1 || len(replayed.Events) != len(first.Events) {
		t.Fatalf("same-observed_at replay changed the task: state=%s updated %v -> %v returns=%d", replayed.State, first.UpdatedAt, replayed.UpdatedAt, len(returnTransitions(replayed)))
	}
	applyClosedState(t, s, prn, base.Add(20*time.Minute))
	replayed = stateOf(t, s, x.ID)
	if replayed.State != first.State || !replayed.UpdatedAt.Equal(first.UpdatedAt) || len(returnTransitions(replayed)) != 1 || len(replayed.Events) != len(first.Events) {
		t.Fatalf("newer replay changed the task: state=%s updated %v -> %v returns=%d", replayed.State, first.UpdatedAt, replayed.UpdatedAt, len(returnTransitions(replayed)))
	}

	y := flowTask(t, s, s.pool, "implement", StateReviewing, true)
	prn2 := 9107
	linkPRToTask(t, s, y.ID, prn2)
	open, err := s.ApplyChangeState(t.Context(), ChangeRef{Repo: "example/app", PR: prn2}, ChangeStateWrite{
		HeadSHA: testSHA1, State: ChangeOpen, ObservedAt: base.Add(30 * time.Minute), Source: "poll",
	})
	if err != nil || !open.Sections[SectionState].Applied {
		t.Fatalf("newer open write: res=%+v err=%v", open, err)
	}
	before := stateOf(t, s, y.ID)
	stale := applyClosedState(t, s, prn2, base.Add(25*time.Minute))
	if stale.Sections[SectionState].Applied || stale.Sections[SectionState].Reason != staleReason {
		t.Fatalf("stale closed write: %+v", stale.Sections[SectionState])
	}
	got := stateOf(t, s, y.ID)
	if got.State != StateReviewing || got.ClaimedBy != before.ClaimedBy || len(got.Events) != len(before.Events) || len(returnTransitions(got)) != 0 {
		t.Fatalf("stale closed write moved the task: state=%s claim=%q events %d -> %d", got.State, got.ClaimedBy, len(before.Events), len(got.Events))
	}
}

// TestClosedPRStateWriteLeavesNonReviewingTasks (hk 9490 acceptance 6): a task
// in developing or merged is not moved when its implements change closes.
func TestClosedPRStateWriteLeavesNonReviewingTasks(t *testing.T) {
	s := schemaStore(t, "closed_pr_other_states")
	ctx := t.Context()

	merged := flowTask(t, s, s.pool, "implement", StateMerged, true)
	mergedPR := 9108
	linkPRToTask(t, s, merged.ID, mergedPR)
	if got := stateOf(t, s, merged.ID); got.State != StateMerged {
		t.Fatalf("PR event moved merged task: %s", got.State)
	}
	mergedEvents := len(stateOf(t, s, merged.ID).Events)
	applyClosedState(t, s, mergedPR, time.Now().UTC())
	got := stateOf(t, s, merged.ID)
	if got.State != StateMerged || len(got.Events) != mergedEvents {
		t.Fatalf("closed write moved merged task: state=%s events %d -> %d", got.State, mergedEvents, len(got.Events))
	}

	developing := flowTask(t, s, s.pool, "implement", StateDeveloping, true)
	devPR := 9109
	linkPRToTask(t, s, developing.ID, devPR)
	if _, err := s.pool.Exec(ctx, `UPDATE tasks SET state='developing' WHERE id=$1`, developing.ID); err != nil {
		t.Fatal(err)
	}
	before := stateOf(t, s, developing.ID)
	if before.State != StateDeveloping || before.Refs.PR != testPR(devPR) {
		t.Fatalf("setup: developing task state=%s pr=%q", before.State, before.Refs.PR)
	}
	applyClosedState(t, s, devPR, time.Now().UTC())
	got = stateOf(t, s, developing.ID)
	if got.State != StateDeveloping || len(got.Events) != len(before.Events) {
		t.Fatalf("closed write moved developing task: state=%s events %d -> %d", got.State, len(before.Events), len(got.Events))
	}
}

// TestReturnTaskFromClosedChangesRule (hk 9490): the exported per-task rule
// returns changed=true once for a reviewing task with only closed implements
// changes, changed=false when it still has an open implements change, and
// changed=false when called again.
func TestReturnTaskFromClosedChangesRule(t *testing.T) {
	s := schemaStore(t, "closed_pr_manual")
	ctx := t.Context()

	x := flowTask(t, s, s.pool, "implement", StateReviewing, true)
	prn := 9110
	linkPRToTask(t, s, x.ID, prn)
	if _, err := s.pool.Exec(ctx, `UPDATE changes SET state='closed' WHERE repo='example/app' AND pr_number=$1`, prn); err != nil {
		t.Fatal(err)
	}
	got, changed, err := s.ReturnTaskFromClosedChanges(ctx, x.ID, "operator", "")
	if err != nil || !changed || got.State != StateUnstarted {
		t.Fatalf("manual return: state=%s changed=%t err=%v", got.State, changed, err)
	}
	last := lastEvent(t, s, x.ID)
	want := fmt.Sprintf("PR example/app#%d closed without merge; returned from reviewing (previous job seed-job)", prn)
	if last.By != "operator" || last.Note != want {
		t.Fatalf("manual return event: by=%q note=%q, want %q", last.By, last.Note, want)
	}
	again, changed, err := s.ReturnTaskFromClosedChanges(ctx, x.ID, "operator", "")
	if err != nil || changed || again.State != StateUnstarted || len(returnTransitions(stateOf(t, s, x.ID))) != 1 {
		t.Fatalf("second manual return: state=%s changed=%t err=%v returns=%d", again.State, changed, err, len(returnTransitions(stateOf(t, s, x.ID))))
	}

	y := flowTask(t, s, s.pool, "implement", StateReviewing, true)
	openPR := 9111
	linkPRToTask(t, s, y.ID, openPR)
	before := stateOf(t, s, y.ID)
	kept, changed, err := s.ReturnTaskFromClosedChanges(ctx, y.ID, "operator", "")
	if err != nil || changed || kept.State != StateReviewing {
		t.Fatalf("return with an open change: state=%s changed=%t err=%v", kept.State, changed, err)
	}
	if after := stateOf(t, s, y.ID); after.State != StateReviewing || len(after.Events) != len(before.Events) {
		t.Fatalf("return with an open change changed the task: state=%s events %d -> %d", after.State, len(before.Events), len(after.Events))
	}
}
