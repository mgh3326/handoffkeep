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
