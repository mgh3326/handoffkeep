package store

import (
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
	request, err := s.RecordDecisionRequest(t.Context(), x.ID, "director-1", decisionInput())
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
	got := stateOf(t, s, x.ID)
	if got.State != StateUnstarted || got.ClaimedBy != "" || got.AwaitingDecision {
		t.Fatalf("task after answer: state=%s claim=%q awaiting=%t", got.State, got.ClaimedBy, got.AwaitingDecision)
	}
	if len(returnTransitions(got)) != 1 {
		t.Fatalf("closed PR return transitions=%d, want 1", len(returnTransitions(got)))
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
	request, err := s.RecordDecisionRequest(t.Context(), x.ID, "director-1", decisionInput())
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
