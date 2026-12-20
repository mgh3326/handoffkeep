package store

import (
	"strings"
	"testing"
	"time"
)

// TestResolveDecisionReturnsReviewingTaskAfterItsOnlyImplementsPRClosed
// verifies that the committed answer re-applies the closed-change return.
func TestResolveDecisionReturnsReviewingTaskAfterItsOnlyImplementsPRClosed(t *testing.T) {
	s := schemaStore(t, "decision_closed_pr_return")
	x := flowTask(t, s, s.pool, "implement", StateReviewing, true)
	prn := 95101
	linkPRToTask(t, s, x.ID, prn)
	in := decisionInput()
	in.Block = true
	request, err := s.RecordDecisionRequest(t.Context(), x.ID, "director-1", in)
	if err != nil {
		t.Fatal(err)
	}
	applyClosedState(t, s, prn, time.Now().UTC())
	if before := stateOf(t, s, x.ID); before.State != StateReviewing || !before.AwaitingDecision {
		t.Fatalf("task after PR close: state=%s awaiting=%t", before.State, before.AwaitingDecision)
	}

	out, err := s.ResolveDecision(t.Context(), answerA(request.Request, DecisionChannelCLI, "director-1"))
	if err != nil || out.Request.Status != DecisionRequestAnswered {
		t.Fatalf("resolve=%+v err=%v", out, err)
	}
	if out.Task.State != StateUnstarted || out.Task.ClaimedBy != "" {
		t.Fatalf("returned decision task snapshot: state=%s claim=%q", out.Task.State, out.Task.ClaimedBy)
	}
	got := stateOf(t, s, x.ID)
	if got.State != StateUnstarted || got.ClaimedBy != "" || got.AwaitingDecision {
		t.Fatalf("task after answer: state=%s claim=%q awaiting=%t", got.State, got.ClaimedBy, got.AwaitingDecision)
	}
	if len(returnTransitions(got)) != 1 {
		t.Fatalf("closed PR return transitions=%d, want 1", len(returnTransitions(got)))
	}
}

// TestResolveDecisionReturnRollsBackWithOuterDecisionTransaction proves the
// return is part of the decision transaction: a deferred return failure at
// outer commit rolls the answer back with it.
func TestResolveDecisionReturnRollsBackWithOuterDecisionTransaction(t *testing.T) {
	s := schemaStore(t, "decision_return_outer_rollback")
	x := flowTask(t, s, s.pool, "implement", StateReviewing, true)
	const prn = 95109
	linkPRToTask(t, s, x.ID, prn)
	in := decisionInput()
	in.Block = true
	request, err := s.RecordDecisionRequest(t.Context(), x.ID, "director-1", in)
	if err != nil {
		t.Fatal(err)
	}
	applyClosedState(t, s, prn, time.Now().UTC())
	if _, err := s.pool.Exec(t.Context(), `
		CREATE FUNCTION reject_test_closed_pr_return_at_commit() RETURNS trigger
		LANGUAGE plpgsql AS $$
		BEGIN
			IF OLD.state = 'reviewing' AND NEW.state = 'unstarted' THEN
				RAISE EXCEPTION 'test rejects closed PR return at outer commit';
			END IF;
			RETURN NEW;
		END;
		$$;
		CREATE CONSTRAINT TRIGGER reject_test_closed_pr_return_at_commit
		AFTER UPDATE ON tasks DEFERRABLE INITIALLY DEFERRED
		FOR EACH ROW EXECUTE FUNCTION reject_test_closed_pr_return_at_commit();
	`); err != nil {
		t.Fatal(err)
	}

	if _, err := s.ResolveDecision(t.Context(), answerA(request.Request, DecisionChannelCLI, "director-1")); err == nil {
		t.Fatal("ResolveDecision succeeded; want deferred closed-PR return failure at outer commit")
	}
	got := stateOf(t, s, x.ID)
	if got.State != StateReviewing || !got.AwaitingDecision {
		t.Fatalf("task after rolled-back answer: state=%s awaiting=%t", got.State, got.AwaitingDecision)
	}
	var resolutions int
	if err := s.pool.QueryRow(t.Context(), `SELECT count(*) FROM decision_resolutions WHERE task_id=$1`, x.ID).Scan(&resolutions); err != nil {
		t.Fatal(err)
	}
	if resolutions != 0 {
		t.Fatalf("decision resolutions after outer rollback=%d, want 0", resolutions)
	}
}

// TestResolveDecisionReplayDoesNotReturnANewerWorkCycle verifies a replay of
// an answered event key cannot apply the closed-change return to later work.
func TestResolveDecisionReplayDoesNotReturnANewerWorkCycle(t *testing.T) {
	s := schemaStore(t, "decision_closed_pr_replay")
	x := flowTask(t, s, s.pool, "implement", StateReviewing, true)
	prn := 95104
	linkPRToTask(t, s, x.ID, prn)
	in := decisionInput()
	in.Block = true
	request, err := s.RecordDecisionRequest(t.Context(), x.ID, "director-1", in)
	if err != nil {
		t.Fatal(err)
	}
	applyClosedState(t, s, prn, time.Now().UTC())
	answer := answerA(request.Request, DecisionChannelCLI, "director-1")
	if _, err := s.ResolveDecision(t.Context(), answer); err != nil {
		t.Fatal(err)
	}
	if _, err := s.pool.Exec(t.Context(), `UPDATE tasks SET state=$2,claimed_by='new-worker',refs=refs||'{"job_id":"new-job"}'::jsonb WHERE id=$1`, x.ID, StateReviewing); err != nil {
		t.Fatal(err)
	}

	out, err := s.ResolveDecision(t.Context(), answer)
	if err != nil || !out.Duplicate {
		t.Fatalf("replay=%+v err=%v", out, err)
	}
	got := stateOf(t, s, x.ID)
	if got.State != StateReviewing || got.ClaimedBy != "new-worker" || got.Refs.JobID != "new-job" {
		t.Fatalf("replay changed the newer work cycle: state=%s claim=%q job=%q", got.State, got.ClaimedBy, got.Refs.JobID)
	}
}

// TestResolveDecisionLeavesReviewingTaskWithAnotherOpenImplementsPR verifies
// the existing return rule still keeps a task with an open change in reviewing.
func TestResolveDecisionLeavesReviewingTaskWithAnotherOpenImplementsPR(t *testing.T) {
	s := schemaStore(t, "decision_open_pr_remains")
	x := flowTask(t, s, s.pool, "implement", StateReviewing, true)
	closedPR, openPR := 95102, 95103
	linkPRToTask(t, s, x.ID, closedPR)
	linkPRToTask(t, s, x.ID, openPR)
	in := decisionInput()
	in.Block = true
	request, err := s.RecordDecisionRequest(t.Context(), x.ID, "director-1", in)
	if err != nil {
		t.Fatal(err)
	}
	applyClosedState(t, s, closedPR, time.Now().UTC())

	out, err := s.ResolveDecision(t.Context(), answerA(request.Request, DecisionChannelCLI, "director-1"))
	if err != nil || out.Request.Status != DecisionRequestAnswered {
		t.Fatalf("resolve=%+v err=%v", out, err)
	}
	got := stateOf(t, s, x.ID)
	if got.State != StateReviewing || got.ClaimedBy != "seed-worker" || got.AwaitingDecision {
		t.Fatalf("task after answer: state=%s claim=%q awaiting=%t", got.State, got.ClaimedBy, got.AwaitingDecision)
	}
}

// TestResolveDecisionWithoutLinkedChangeLeavesReviewingTaskUnchanged verifies
// a decision answer alone does not alter the work state or claim.
func TestResolveDecisionWithoutLinkedChangeLeavesReviewingTaskUnchanged(t *testing.T) {
	s := schemaStore(t, "decision_no_pr_unchanged")
	x := flowTask(t, s, s.pool, "implement", StateReviewing, true)
	request, err := s.RecordDecisionRequest(t.Context(), x.ID, "director-1", decisionInput())
	if err != nil {
		t.Fatal(err)
	}
	out, err := s.ResolveDecision(t.Context(), answerA(request.Request, DecisionChannelCLI, "director-1"))
	if err != nil || out.Request.Status != DecisionRequestAnswered {
		t.Fatalf("resolve=%+v err=%v", out, err)
	}
	got := stateOf(t, s, x.ID)
	if got.State != StateReviewing || got.ClaimedBy != "seed-worker" || got.AwaitingDecision {
		t.Fatalf("task after answer: state=%s claim=%q awaiting=%t", got.State, got.ClaimedBy, got.AwaitingDecision)
	}
}

// TestLegacyClaimedWithoutFlagDoesNotReturnReviewingWork verifies an idempotent
// legacy claimed write does not mistake an unflagged task for a flag clear.
func TestLegacyClaimedWithoutFlagDoesNotReturnReviewingWork(t *testing.T) {
	s := schemaStore(t, "decision_legacy_claimed_no_flag")
	x := flowTask(t, s, s.pool, "implement", StateReviewing, true)
	prn := 95105
	linkPRToTask(t, s, x.ID, prn)
	applyClosedState(t, s, prn, time.Now().UTC())
	if _, err := s.pool.Exec(t.Context(), `UPDATE tasks SET state=$2,claimed_by='new-worker',refs=refs||'{"job_id":"new-job"}'::jsonb WHERE id=$1`, x.ID, StateReviewing); err != nil {
		t.Fatal(err)
	}

	got, err := s.TransitionTaskWith(t.Context(), x.ID, TransitionInput{To: legacyClaimed, By: "new-worker", Refs: &TaskRefs{HeadSHA: "fresh-head"}})
	if err != nil {
		t.Fatal(err)
	}
	if got.State != StateReviewing || got.ClaimedBy != "new-worker" || got.Refs.JobID != "new-job" || got.Refs.HeadSHA != "fresh-head" {
		t.Fatalf("legacy claimed changed the work cycle: state=%s claim=%q refs=%+v", got.State, got.ClaimedBy, got.Refs)
	}
}

// TestResolveDecisionCommitsWhenClosedPRReturnSavepointFails verifies a
// rejected follow-up rolls back to its savepoint while the answer commits.
func TestResolveDecisionCommitsWhenClosedPRReturnSavepointFails(t *testing.T) {
	s := schemaStore(t, "decision_return_savepoint_failure")
	x := flowTask(t, s, s.pool, "implement", StateReviewing, true)
	prn := 95108
	linkPRToTask(t, s, x.ID, prn)
	job := "ghp_" + strings.Repeat("a", 36)
	if _, err := s.pool.Exec(t.Context(), `UPDATE tasks SET refs=refs||jsonb_build_object('job_id',$2::text) WHERE id=$1`, x.ID, job); err != nil {
		t.Fatal(err)
	}
	in := decisionInput()
	in.Block = true
	request, err := s.RecordDecisionRequest(t.Context(), x.ID, "director-1", in)
	if err != nil {
		t.Fatal(err)
	}
	applyClosedState(t, s, prn, time.Now().UTC())

	out, err := s.ResolveDecision(t.Context(), answerA(request.Request, DecisionChannelCLI, "director-1"))
	if err != nil || out.Request.Status != DecisionRequestAnswered {
		t.Fatalf("resolve=%+v err=%v", out, err)
	}
	got := stateOf(t, s, x.ID)
	if got.State != StateReviewing || got.AwaitingDecision || got.ClaimedBy != "seed-worker" || got.Refs.JobID != job {
		t.Fatalf("task after follow-up refusal: state=%s awaiting=%t claim=%q job=%q", got.State, got.AwaitingDecision, got.ClaimedBy, got.Refs.JobID)
	}
}
