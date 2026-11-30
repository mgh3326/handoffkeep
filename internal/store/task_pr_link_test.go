package store

import (
	"testing"
	"time"
)

func prEventAt(taskID int64, pr string, at time.Time) TaskSourceEvent {
	return TaskSourceEvent{Source: SourceMergewakePR, SourceRef: pr, TaskID: taskID, At: &at}
}

// hk 7588: a mergewake.pr event sets refs.pr on an unsettled task, on the
// applied path and on the not-applied path, so the PR a task waits on is
// named even when the task already sits in reviewing.

// (a) a backlog-side task that the PR-opened event moves to reviewing names
// the PR.
func TestPREventLinksPRWhenItMoves(t *testing.T) {
	s, pool := searchTestStore(t)
	x := flowTask(t, s, pool, "implement", StateDeveloping, true)
	pr := testPR(7588)
	res := send(t, s, TaskSourceEvent{Source: SourceMergewakePR, SourceRef: pr, TaskID: x.ID})
	got := stateOf(t, s, x.ID)
	if !res.Applied || got.State != StateReviewing || got.Refs.PR != pr {
		t.Fatalf("applied=%t state=%s refs.pr=%q, want applied, reviewing naming %s", res.Applied, got.State, got.Refs.PR, pr)
	}
}

// (b) a reviewing task with no PR named: the move does not apply, but the
// task names the PR and the recorded row is not applied.
func TestPREventNamesPRWhenMoveDoesNotApply(t *testing.T) {
	s, pool := searchTestStore(t)
	x := flowTask(t, s, pool, "implement", StateReviewing, true)
	pr := testPR(7589)
	res := send(t, s, TaskSourceEvent{Source: SourceMergewakePR, SourceRef: pr, TaskID: x.ID})
	got := stateOf(t, s, x.ID)
	if res.Applied || got.State != StateReviewing || got.Refs.PR != pr {
		t.Fatalf("applied=%t state=%s refs.pr=%q, want not applied, reviewing naming %s", res.Applied, got.State, got.Refs.PR, pr)
	}
	rows := sourceRows(t, s, x.ID, SourceMergewakePR)
	if len(rows) != 1 || rows[0].Applied {
		t.Fatalf("pr event rows %+v, want one row not applied", rows)
	}
}

// (c) a later PR replaces the one a reviewing task names (hk 7494: #81
// replaces #75).
func TestLaterPREventReplacesNamedPR(t *testing.T) {
	s, pool := searchTestStore(t)
	x := flowTask(t, s, pool, "implement", StateReviewing, true)
	setRefsPR(t, s, x.ID, testPR(7575))
	later := testPR(7581)
	res := send(t, s, TaskSourceEvent{Source: SourceMergewakePR, SourceRef: later, TaskID: x.ID})
	got := stateOf(t, s, x.ID)
	if res.Applied || got.State != StateReviewing || got.Refs.PR != later {
		t.Fatalf("applied=%t state=%s refs.pr=%q, want not applied, reviewing naming %s", res.Applied, got.State, got.Refs.PR, later)
	}
}

// A delayed PR-opened event is recorded, but cannot replace a link established
// by a later event.
func TestOlderPREventDoesNotReplaceNewerLink(t *testing.T) {
	s, pool := searchTestStore(t)
	x := flowTask(t, s, pool, "implement", StateReviewing, true)
	base := time.Date(2026, 11, 30, 1, 0, 0, 0, time.UTC)
	a, b := testPR(7597), testPR(7598)
	send(t, s, prEventAt(x.ID, b, base.Add(2*time.Minute)))

	res := send(t, s, prEventAt(x.ID, a, base.Add(time.Minute)))
	got := stateOf(t, s, x.ID)
	rows := sourceRows(t, s, x.ID, SourceMergewakePR)
	if res.Applied || got.Refs.PR != b {
		t.Fatalf("applied=%t refs.pr=%q, want not applied and %s", res.Applied, got.Refs.PR, b)
	}
	if len(rows) != 2 || rows[0].SourceRef != a || rows[1].SourceRef != b || rows[0].Applied {
		t.Fatalf("pr event rows %+v, want both events recorded and older event not applied", rows)
	}
}

// A PR-opened event cannot relink a task to a PR with a held merge row.
func TestMergedPREventDoesNotReplaceCurrentLink(t *testing.T) {
	s, pool := searchTestStore(t)
	x := flowTask(t, s, pool, "implement", StateDeveloping, true)
	base := time.Date(2026, 11, 30, 2, 0, 0, 0, time.UTC)
	a, b := testPR(7599), testPR(7600)
	send(t, s, prEventAt(x.ID, b, base.Add(2*time.Minute)))
	merge := mergeEvent(x.ID, a)
	mergeAt := base.Add(3 * time.Minute)
	merge.At = &mergeAt
	if res := send(t, s, merge); res.Applied {
		t.Fatalf("merge result %+v, want a held merge", res)
	}
	merges := sourceRows(t, s, x.ID, SourceMergewakeMerge)
	if len(merges) != 1 || merges[0].Applied || merges[0].SourceRef != a {
		t.Fatalf("merge rows %+v, want one recorded held merge for %s", merges, a)
	}

	res := send(t, s, prEventAt(x.ID, a, base.Add(4*time.Minute)))
	got := stateOf(t, s, x.ID)
	prs := sourceRows(t, s, x.ID, SourceMergewakePR)
	if res.Applied || got.Refs.PR != b {
		t.Fatalf("applied=%t refs.pr=%q, want not applied and %s", res.Applied, got.Refs.PR, b)
	}
	if len(prs) != 2 || prs[1].SourceRef != a || prs[1].Applied {
		t.Fatalf("pr event rows %+v, want the event for merged PR recorded but not applied", prs)
	}
}

// A later PR-opened event may still replace a current link when its event
// timestamp is newer.
func TestNewerPREventReplacesCurrentLink(t *testing.T) {
	s, pool := searchTestStore(t)
	x := flowTask(t, s, pool, "implement", StateReviewing, true)
	base := time.Date(2026, 11, 30, 3, 0, 0, 0, time.UTC)
	a, b := testPR(7601), testPR(7602)
	send(t, s, prEventAt(x.ID, a, base.Add(time.Minute)))
	res := send(t, s, prEventAt(x.ID, b, base.Add(2*time.Minute)))
	got := stateOf(t, s, x.ID)
	if res.Applied || got.Refs.PR != b {
		t.Fatalf("applied=%t refs.pr=%q, want not applied and replacement %s", res.Applied, got.Refs.PR, b)
	}
}

// (d) a settled task keeps its refs.pr when a PR-opened event names another PR.
func TestPREventLeavesSettledTaskPRAlone(t *testing.T) {
	s, pool := searchTestStore(t)
	x := flowTask(t, s, pool, "implement", StateMerged, true)
	kept := testPR(7590)
	setRefsPR(t, s, x.ID, kept)
	before := stateOf(t, s, x.ID)
	res := send(t, s, TaskSourceEvent{Source: SourceMergewakePR, SourceRef: testPR(7591), TaskID: x.ID})
	got := stateOf(t, s, x.ID)
	if res.Applied || got.State != StateMerged || got.Refs.PR != kept {
		t.Fatalf("applied=%t state=%s refs.pr=%q, want not applied, merged naming %s", res.Applied, got.State, got.Refs.PR, kept)
	}
	if !got.UpdatedAt.Equal(before.UpdatedAt) {
		t.Fatalf("settled task updated_at moved: %s -> %s", before.UpdatedAt, got.UpdatedAt)
	}
}

// (e) the same PR-opened event delivered twice is a redelivery and changes
// nothing the second time.
func TestPREventRedeliveryChangesNothing(t *testing.T) {
	s, pool := searchTestStore(t)
	x := flowTask(t, s, pool, "implement", StateDeveloping, true)
	ev := TaskSourceEvent{Source: SourceMergewakePR, SourceRef: testPR(7592), TaskID: x.ID}
	first := send(t, s, ev)
	before := stateOf(t, s, x.ID)
	second := send(t, s, ev)
	after := stateOf(t, s, x.ID)
	if !first.Applied || second.Applied || !second.Redelivered {
		t.Fatalf("first=%+v second=%+v", first, second)
	}
	if after.State != before.State || after.Refs.PR != before.Refs.PR || !after.UpdatedAt.Equal(before.UpdatedAt) || len(after.Events) != len(before.Events) {
		t.Fatalf("redelivery changed the task: %+v -> %+v", before, after)
	}
}

// hk 7618: a refs.pr with no mergewake.pr row was set by hand, by a
// transition or at creation; its set time is the at of the latest event row
// whose refs.pr names it, else the task's created_at. A delayed PR event
// older than that does not replace the link.

// (a) refs.pr set by a manual transition: a PR event dated before the
// transition's event row keeps the manual link.
func TestOlderPREventKeepsManualPRLink(t *testing.T) {
	s, pool := searchTestStore(t)
	x := flowTask(t, s, pool, "implement", StateDeveloping, true)
	p1, p2 := testPR(7618), testPR(7619)
	if _, err := s.TransitionTaskWith(t.Context(), x.ID, TransitionInput{To: StateReviewing, By: "tester", Refs: &TaskRefs{PR: p2}}); err != nil {
		t.Fatal(err)
	}
	got := stateOf(t, s, x.ID)
	if len(got.Events) != 1 || got.Events[0].Refs == nil || got.Events[0].Refs.PR != p2 {
		t.Fatalf("transition events %+v, want one recording refs.pr %s", got.Events, p2)
	}
	setAt := got.Events[0].At

	res := send(t, s, prEventAt(x.ID, p1, setAt.Add(-time.Minute)))
	got = stateOf(t, s, x.ID)
	rows := sourceRows(t, s, x.ID, SourceMergewakePR)
	if res.Applied || got.Refs.PR != p2 {
		t.Fatalf("applied=%t refs.pr=%q, want not applied and %s", res.Applied, got.Refs.PR, p2)
	}
	if len(rows) != 1 || rows[0].SourceRef != p1 || rows[0].Applied {
		t.Fatalf("pr event rows %+v, want the delayed event recorded but not applied", rows)
	}
}

// (b) the same manual link yields to a PR event dated after its set time.
func TestNewerPREventReplacesManualPRLink(t *testing.T) {
	s, pool := searchTestStore(t)
	x := flowTask(t, s, pool, "implement", StateDeveloping, true)
	p1, p2 := testPR(7620), testPR(7621)
	if _, err := s.TransitionTaskWith(t.Context(), x.ID, TransitionInput{To: StateReviewing, By: "tester", Refs: &TaskRefs{PR: p2}}); err != nil {
		t.Fatal(err)
	}
	setAt := stateOf(t, s, x.ID).Events[0].At
	// A future At is taken as the receipt time, still after the link's set time.
	res := send(t, s, prEventAt(x.ID, p1, setAt.Add(time.Minute)))
	got := stateOf(t, s, x.ID)
	if res.Applied || got.Refs.PR != p1 {
		t.Fatalf("applied=%t refs.pr=%q, want not applied and %s", res.Applied, got.Refs.PR, p1)
	}
}

// (c) refs.pr set at creation has no event row: the link's set time is the
// task's created_at, so a PR event older than that keeps it. The event's
// state move still applies.
func TestOlderPREventKeepsCreatedPRLink(t *testing.T) {
	s := schemaStore(t, "pr_created_link")
	p1, p2 := testPR(7622), testPR(7623)
	x, err := s.CreateTask(t.Context(), Task{Lane: relaneLane(t, "flow"), Title: "created with pr", Kind: "implement", Priority: 5, CreatedBy: "tester", Project: projectPtr(testProjectName), Refs: TaskRefs{PR: p2}})
	if err != nil {
		t.Fatal(err)
	}
	res := send(t, s, prEventAt(x.ID, p1, x.CreatedAt.Add(-time.Minute)))
	got := stateOf(t, s, x.ID)
	if !res.Applied || got.State != StateReviewing || got.Refs.PR != p2 {
		t.Fatalf("applied=%t state=%s refs.pr=%q, want applied to reviewing keeping %s", res.Applied, got.State, got.Refs.PR, p2)
	}
}
