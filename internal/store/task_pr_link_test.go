package store

import (
	"testing"
)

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
