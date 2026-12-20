//go:build mysql

package store

import (
	"fmt"
	"testing"
	"time"

	"github.com/mgh3326/handoffkeep/internal/testdb"
)

// TestMySQLClosedPRStateWriteReturnsReviewingTask (hk 9490): the closed PR
// return runs through the same entry point on MySQL as on PostgreSQL.
func TestMySQLClosedPRStateWriteReturnsReviewingTask(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, testdb.MySQLDatabase(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	x, err := s.CreateTask(ctx, Task{Lane: "closed-pr-mysql", Title: "closed pr return", Kind: "implement", Priority: 5, CreatedBy: "tester", Project: projectPtr(testProjectName)})
	if err != nil {
		t.Fatal(err)
	}
	if x, err = s.ClaimTask(ctx, x.ID, "seed-worker", "seed-job", ""); err != nil {
		t.Fatal(err)
	}
	if _, err = s.TransitionTaskWith(ctx, x.ID, TransitionInput{To: StateReviewing, By: "tester", Note: "ready for review"}); err != nil {
		t.Fatal(err)
	}
	prn := 9301
	pr := testPR(prn)
	if _, err := s.ApplyTaskSourceEvent(ctx, TaskSourceEvent{Source: SourceMergewakePR, SourceRef: pr, TaskID: x.ID, PR: pr}); err != nil {
		t.Fatal(err)
	}
	before, found, err := s.GetTask(ctx, x.ID)
	if err != nil || !found || before.State != StateReviewing || before.ClaimedBy == "" || before.Refs.JobID == "" || before.Refs.PR != pr {
		t.Fatalf("setup: found=%t state=%s claim=%q refs=%+v err=%v", found, before.State, before.ClaimedBy, before.Refs, err)
	}
	res, err := s.ApplyChangeState(ctx, ChangeRef{Repo: "example/app", PR: prn}, ChangeStateWrite{
		HeadSHA: testSHA1, State: ChangeClosed, ObservedAt: time.Now().UTC(), Source: "poll",
	})
	if err != nil || !res.Sections[SectionState].Applied {
		t.Fatalf("closed write: res=%+v err=%v", res, err)
	}
	got, found, err := s.GetTask(ctx, x.ID)
	if err != nil || !found {
		t.Fatalf("GetTask: found=%t err=%v", found, err)
	}
	if got.State != StateUnstarted || got.ClaimedBy != "" || got.Refs.JobID != "" || got.Refs.PR != "" {
		t.Fatalf("task after closed write: state=%s claim=%q refs=%+v", got.State, got.ClaimedBy, got.Refs)
	}
	changes, err := s.ListChangesByTask(ctx, x.ID, nil, 100)
	if err != nil {
		t.Fatal(err)
	}
	listed := false
	for _, c := range changes {
		if c.PR == pr {
			listed = true
		}
	}
	if !listed {
		t.Fatalf("closed change is no longer listed for the task: %+v", changes)
	}
	if len(got.Events) == 0 {
		t.Fatal("returned task has no transition event")
	}
	last := got.Events[len(got.Events)-1]
	want := fmt.Sprintf("PR example/app#%d closed without merge; returned from reviewing (previous job seed-job)", prn)
	if last.Kind != TaskEventTransition || last.From != StateReviewing || last.To != StateUnstarted || last.By != "hk" || last.Note != want {
		t.Fatalf("last event = %+v, want by hk note %q", last, want)
	}
}

// TestMySQLClosedPRStateWriteLeavesAwaitingDecisionReviewing (hk 9499): a
// reviewing task awaiting a decision stays in reviewing with its flag and
// open request when its only implements change closes on MySQL.
func TestMySQLClosedPRStateWriteLeavesAwaitingDecisionReviewing(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, testdb.MySQLDatabase(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	x, err := s.CreateTask(ctx, Task{Lane: "closed-pr-mysql-decision", Title: "closed pr decision", Kind: "implement", Priority: 5, CreatedBy: "tester", Project: projectPtr(testProjectName)})
	if err != nil {
		t.Fatal(err)
	}
	if x, err = s.ClaimTask(ctx, x.ID, "seed-worker", "seed-job", ""); err != nil {
		t.Fatal(err)
	}
	if _, err = s.TransitionTaskWith(ctx, x.ID, TransitionInput{To: StateReviewing, By: "tester", Note: "ready for review"}); err != nil {
		t.Fatal(err)
	}
	prn := 9302
	pr := testPR(prn)
	if _, err := s.ApplyTaskSourceEvent(ctx, TaskSourceEvent{Source: SourceMergewakePR, SourceRef: pr, TaskID: x.ID, PR: pr}); err != nil {
		t.Fatal(err)
	}
	in := decisionInput()
	in.Block = true
	req, err := s.RecordDecisionRequest(ctx, x.ID, "director-1", in)
	if err != nil {
		t.Fatal(err)
	}
	before, found, err := s.GetTask(ctx, x.ID)
	if err != nil || !found || before.State != StateReviewing || !before.AwaitingDecision || before.Refs.DecisionRequest == nil || before.Refs.DecisionRequest.ID != req.Request.ID || before.Refs.DecisionRequest.Status != DecisionRequestOpen {
		t.Fatalf("setup: found=%t state=%s awaiting=%t request=%+v err=%v", found, before.State, before.AwaitingDecision, before.Refs.DecisionRequest, err)
	}
	res, err := s.ApplyChangeState(ctx, ChangeRef{Repo: "example/app", PR: prn}, ChangeStateWrite{
		HeadSHA: testSHA1, State: ChangeClosed, ObservedAt: time.Now().UTC(), Source: "poll",
	})
	if err != nil || !res.Sections[SectionState].Applied {
		t.Fatalf("closed write: res=%+v err=%v", res, err)
	}
	got, found, err := s.GetTask(ctx, x.ID)
	if err != nil || !found {
		t.Fatalf("GetTask: found=%t err=%v", found, err)
	}
	if got.State != StateReviewing || !got.AwaitingDecision || got.Refs.DecisionRequest == nil || got.Refs.DecisionRequest.ID != req.Request.ID || got.Refs.DecisionRequest.Status != DecisionRequestOpen || len(got.Events) != len(before.Events) {
		t.Fatalf("task after closed write: state=%s awaiting=%t request=%+v events %d -> %d", got.State, got.AwaitingDecision, got.Refs.DecisionRequest, len(before.Events), len(got.Events))
	}
	again, changed, err := s.ReturnTaskFromClosedChanges(ctx, x.ID, "operator", "")
	if err != nil || changed || again.State != StateReviewing || !again.AwaitingDecision {
		t.Fatalf("manual return while awaiting: state=%s changed=%t awaiting=%t err=%v", again.State, changed, again.AwaitingDecision, err)
	}
}
