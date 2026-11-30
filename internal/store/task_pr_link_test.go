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

// hk 7634: every refs.pr write goes through setTaskPR, which stamps
// refs.pr_linked_at — the event's at for a mergewake link, the write's now
// otherwise — and canLinkPREventTx compares a delayed event against the
// stamp instead of reconstructing a set time from event rows (the hk 7631
// trailing-run queries are gone). The run-shape tests below are their
// pr_linked_at port: the link's stamp, not the rows that snapshot it,
// decides a delayed event.

// setRefsPRAt writes refs.pr and its pr_linked_at stamp the way setTaskPR
// leaves them, at a chosen time; "" clears both keys, as a reopen does.
func setRefsPRAt(t *testing.T, s *Store, id int64, pr string, at time.Time) {
	t.Helper()
	var err error
	if pr == "" {
		_, err = s.pool.Exec(t.Context(), `UPDATE tasks SET refs=refs-'pr'-'pr_linked_at' WHERE id=$1`, id)
	} else {
		_, err = s.pool.Exec(t.Context(), `UPDATE tasks SET refs=refs||jsonb_build_object('pr',$2::text,'pr_linked_at',$3::timestamptz) WHERE id=$1`, id, pr, at)
	}
	if err != nil {
		t.Fatal(err)
	}
}

// prRunRow records an event row at a chosen time whose refs snapshot names
// pr ("" for a snapshot without one), the way an unrelated event stores the
// task's refs. The snapshot is not the link: pr_linked_at alone decides
// whether a delayed event is newer than it.
func prRunRow(t *testing.T, s *Store, id int64, pr string, at time.Time) {
	t.Helper()
	ctx := t.Context()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	refs := TaskRefs{}
	if pr != "" {
		refs.PR = pr
	}
	if _, _, err = insertEvent(ctx, pgTransaction{tx}, taskEventInput{
		TaskID: id, Kind: "metadata", From: StateReviewing, To: StateReviewing,
		By: "tester", Refs: refs, At: at,
	}); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

// prNoRefsRow records an event row at a chosen time that stores no refs
// snapshot at all — the empty object relation rows and dots source events
// write.
func prNoRefsRow(t *testing.T, s *Store, id int64, kind, source, sourceRef string, at time.Time) {
	t.Helper()
	ctx := t.Context()
	tx, err := s.pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, _, err = insertEvent(ctx, pgTransaction{tx}, taskEventInput{
		TaskID: id, Kind: kind, From: StateReviewing, To: StateReviewing,
		By: "tester", Refs: TaskRefs{}, At: at, Source: source, SourceRef: sourceRef,
	}); err != nil {
		t.Fatal(err)
	}
	if err = tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

// (a) P2 linked at t5 and snapshotted again by an unrelated event at t8: a
// delayed mergewake.pr for P1 at t6 (t5<t6<t8) is newer than the stamp and
// replaces the link, restamping it at t6.
func TestDelayedPREventInsideLinkRunReplacesHandSetPR(t *testing.T) {
	s, pool := searchTestStore(t)
	x := flowTask(t, s, pool, "implement", StateReviewing, true)
	p1, p2 := testPR(7631), testPR(7632)
	base := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Second)
	setRefsPRAt(t, s, x.ID, p2, base.Add(5*time.Minute))
	prRunRow(t, s, x.ID, p1, base.Add(time.Minute))
	prRunRow(t, s, x.ID, p2, base.Add(8*time.Minute))

	res := send(t, s, prEventAt(x.ID, p1, base.Add(6*time.Minute)))
	got := stateOf(t, s, x.ID)
	rows := sourceRows(t, s, x.ID, SourceMergewakePR)
	if res.Applied || got.Refs.PR != p1 {
		t.Fatalf("applied=%t refs.pr=%q, want not applied and %s", res.Applied, got.Refs.PR, p1)
	}
	if len(rows) != 1 || rows[0].SourceRef != p1 || rows[0].Applied {
		t.Fatalf("pr event rows %+v, want the delayed event recorded but not applied", rows)
	}
}

// (b) The same stamped link keeps a delayed event older than the stamp.
func TestDelayedPREventBeforeLinkRunKeepsHandSetPR(t *testing.T) {
	s, pool := searchTestStore(t)
	x := flowTask(t, s, pool, "implement", StateReviewing, true)
	p1, p2 := testPR(7633), testPR(7646)
	base := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Second)
	setRefsPRAt(t, s, x.ID, p2, base.Add(5*time.Minute))
	prRunRow(t, s, x.ID, p1, base.Add(time.Minute))
	prRunRow(t, s, x.ID, p2, base.Add(8*time.Minute))

	res := send(t, s, prEventAt(x.ID, p1, base.Add(4*time.Minute)))
	got := stateOf(t, s, x.ID)
	if res.Applied || got.Refs.PR != p2 {
		t.Fatalf("applied=%t refs.pr=%q, want not applied and %s", res.Applied, got.Refs.PR, p2)
	}
}

// (c) refs.pr changed P1->P2->P1: the stamp is the second P1 link's time, so
// a delayed event between the two P1 links is refused and one after the
// second replaces it. The refused event's own not-applied row snapshots the
// stamped refs at its backdated at; it does not move the stamp, so the next
// delayed event cannot slip inside the real link.
func TestHandSetPRLinkRunStartsAtLatestLink(t *testing.T) {
	s, pool := searchTestStore(t)
	x := flowTask(t, s, pool, "implement", StateReviewing, true)
	p1, p2, p3, p4, p5 := testPR(7635), testPR(7636), testPR(7637), testPR(7638), testPR(7639)
	base := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Second)
	setRefsPRAt(t, s, x.ID, p1, base.Add(time.Minute))
	setRefsPRAt(t, s, x.ID, p2, base.Add(3*time.Minute))
	setRefsPRAt(t, s, x.ID, p1, base.Add(5*time.Minute))
	prRunRow(t, s, x.ID, p1, base.Add(7*time.Minute))

	res := send(t, s, prEventAt(x.ID, p3, base.Add(4*time.Minute)))
	got := stateOf(t, s, x.ID)
	if res.Applied || got.Refs.PR != p1 {
		t.Fatalf("applied=%t refs.pr=%q, want not applied and %s", res.Applied, got.Refs.PR, p1)
	}
	res = send(t, s, prEventAt(x.ID, p5, base.Add(4*time.Minute+30*time.Second)))
	got = stateOf(t, s, x.ID)
	if res.Applied || got.Refs.PR != p1 {
		t.Fatalf("applied=%t refs.pr=%q, want the refused row's snapshot not to move the stamp: not applied and %s", res.Applied, got.Refs.PR, p1)
	}
	res = send(t, s, prEventAt(x.ID, p4, base.Add(6*time.Minute)))
	got = stateOf(t, s, x.ID)
	if res.Applied || got.Refs.PR != p4 {
		t.Fatalf("applied=%t refs.pr=%q, want not applied and %s", res.Applied, got.Refs.PR, p4)
	}
}

// (d) A relation row stores no refs snapshot: it does not move the link's
// stamp, so an event older than the stamp is still refused even with the
// task's created_at backdated.
func TestNoSnapshotRowAfterLinkRunKeepsSetTime(t *testing.T) {
	s, pool := searchTestStore(t)
	x := flowTask(t, s, pool, "implement", StateReviewing, true)
	p1, p2 := testPR(7640), testPR(7641)
	base := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Second)
	setRefsPRAt(t, s, x.ID, p2, base.Add(5*time.Minute))
	if _, err := pool.Exec(t.Context(), `UPDATE tasks SET created_at=$1 WHERE id=$2`, base, x.ID); err != nil {
		t.Fatal(err)
	}
	prRunRow(t, s, x.ID, p2, base.Add(7*time.Minute))
	prNoRefsRow(t, s, x.ID, TaskEventRelation, "", "", base.Add(9*time.Minute))

	res := send(t, s, prEventAt(x.ID, p1, base.Add(4*time.Minute)))
	got := stateOf(t, s, x.ID)
	if res.Applied || got.Refs.PR != p2 {
		t.Fatalf("applied=%t refs.pr=%q, want not applied and %s", res.Applied, got.Refs.PR, p2)
	}
}

// (e) A dots source event stores no refs snapshot either: an event newer
// than the stamp replaces the link whatever rows sit between.
func TestNoSnapshotRowInsideLinkRunKeepsFirstRow(t *testing.T) {
	s, pool := searchTestStore(t)
	x := flowTask(t, s, pool, "implement", StateReviewing, true)
	p1, p2 := testPR(7642), testPR(7643)
	base := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Second)
	setRefsPRAt(t, s, x.ID, p2, base.Add(5*time.Minute))
	prNoRefsRow(t, s, x.ID, TaskEventSource, "dots-request", "dots-req-1", base.Add(6*time.Minute))
	prRunRow(t, s, x.ID, p2, base.Add(7*time.Minute))

	res := send(t, s, prEventAt(x.ID, p1, base.Add(6*time.Minute+30*time.Second)))
	got := stateOf(t, s, x.ID)
	if res.Applied || got.Refs.PR != p1 {
		t.Fatalf("applied=%t refs.pr=%q, want not applied and %s", res.Applied, got.Refs.PR, p1)
	}
}

// (f) A clear between the two P1 links — an unset link or a reopen — does
// not move the second link's stamp either: a delayed event between them is
// still refused.
func TestEmptyRefsRowStillBoundsLinkRun(t *testing.T) {
	s, pool := searchTestStore(t)
	x := flowTask(t, s, pool, "implement", StateReviewing, true)
	p1, p2 := testPR(7644), testPR(7645)
	base := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Second)
	setRefsPRAt(t, s, x.ID, p1, base.Add(time.Minute))
	setRefsPRAt(t, s, x.ID, "", base.Add(3*time.Minute))
	setRefsPRAt(t, s, x.ID, p1, base.Add(5*time.Minute))
	prRunRow(t, s, x.ID, p1, base.Add(7*time.Minute))

	res := send(t, s, prEventAt(x.ID, p2, base.Add(4*time.Minute)))
	got := stateOf(t, s, x.ID)
	if res.Applied || got.Refs.PR != p1 {
		t.Fatalf("applied=%t refs.pr=%q, want not applied and %s", res.Applied, got.Refs.PR, p1)
	}
}

// hk 7634 pr_linked_at tests.

// (a) A mergewake.pr link stamps pr_linked_at with the event's at.
func TestPREventLinkStampsLinkedAt(t *testing.T) {
	s, pool := searchTestStore(t)
	x := flowTask(t, s, pool, "implement", StateReviewing, true)
	pr := testPR(7650)
	at := time.Now().UTC().Add(-time.Hour).Truncate(time.Second)
	send(t, s, prEventAt(x.ID, pr, at))
	got := stateOf(t, s, x.ID)
	if got.Refs.PR != pr || got.Refs.PRLinkedAt == nil || !got.Refs.PRLinkedAt.Equal(at) {
		t.Fatalf("refs %+v, want pr %s stamped at %s", got.Refs, pr, at)
	}
}

// (b) A hand-set link — a transition naming pr — stamps pr_linked_at with
// the write's now, the at of its own transition row.
func TestTransitionPRLinkStampsLinkedAt(t *testing.T) {
	s, pool := searchTestStore(t)
	x := flowTask(t, s, pool, "implement", StateDeveloping, true)
	pr := testPR(7651)
	if _, err := s.TransitionTaskWith(t.Context(), x.ID, TransitionInput{To: StateReviewing, By: "tester", Refs: &TaskRefs{PR: pr}}); err != nil {
		t.Fatal(err)
	}
	got := stateOf(t, s, x.ID)
	if len(got.Events) != 1 {
		t.Fatalf("events %+v, want the one transition row", got.Events)
	}
	at := got.Events[0].At
	// The stamp is the write's now marshalled into refs JSON at nanosecond
	// precision; the transition row's at went through timestamptz, so the two
	// agree to the microsecond.
	if got.Refs.PR != pr || got.Refs.PRLinkedAt == nil || got.Refs.PRLinkedAt.Sub(at).Abs() > time.Microsecond {
		t.Fatalf("refs %+v, want pr %s stamped at the transition's %s", got.Refs, pr, at)
	}
}

// (c) A delayed mergewake.pr older than pr_linked_at leaves the link and its
// stamp alone; the event is still recorded.
func TestOlderPREventKeepsStampedLink(t *testing.T) {
	s, pool := searchTestStore(t)
	x := flowTask(t, s, pool, "implement", StateReviewing, true)
	p1, p2 := testPR(7652), testPR(7653)
	base := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Second)
	setRefsPRAt(t, s, x.ID, p2, base.Add(2*time.Minute))

	res := send(t, s, prEventAt(x.ID, p1, base.Add(time.Minute)))
	got := stateOf(t, s, x.ID)
	if res.Applied || got.Refs.PR != p2 || got.Refs.PRLinkedAt == nil || !got.Refs.PRLinkedAt.Equal(base.Add(2*time.Minute)) {
		t.Fatalf("applied=%t refs %+v, want not applied, %s stamped at %s", res.Applied, got.Refs, p2, base.Add(2*time.Minute))
	}
	rows := sourceRows(t, s, x.ID, SourceMergewakePR)
	if len(rows) != 1 || rows[0].SourceRef != p1 || rows[0].Applied {
		t.Fatalf("pr event rows %+v, want the delayed event recorded but not applied", rows)
	}
}

// (d) A delayed mergewake.pr newer than pr_linked_at replaces the link and
// restamps it at the event's at.
func TestNewerPREventRestampsLink(t *testing.T) {
	s, pool := searchTestStore(t)
	x := flowTask(t, s, pool, "implement", StateReviewing, true)
	p1, p2 := testPR(7654), testPR(7655)
	base := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Second)
	setRefsPRAt(t, s, x.ID, p1, base.Add(time.Minute))

	res := send(t, s, prEventAt(x.ID, p2, base.Add(2*time.Minute)))
	got := stateOf(t, s, x.ID)
	if res.Applied || got.Refs.PR != p2 || got.Refs.PRLinkedAt == nil || !got.Refs.PRLinkedAt.Equal(base.Add(2*time.Minute)) {
		t.Fatalf("applied=%t refs %+v, want not applied, %s stamped at %s", res.Applied, got.Refs, p2, base.Add(2*time.Minute))
	}
}

// (e) hk 7633's scenario: a mergewake.pr event links OTHER while the move
// does not apply (the task already sits in reviewing), a hand re-link to P1
// follows, and a mergewake.pr for P2 delayed to between the two keeps P1.
// Reviewing has no same-state transition edge, so the hand re-link lands the
// way a stamped hand link sits in refs: written directly at t3.
func TestDelayedPREventBetweenLinksKeepsHandSetPR(t *testing.T) {
	s, pool := searchTestStore(t)
	x := flowTask(t, s, pool, "implement", StateReviewing, true)
	other, p1, p2 := testPR(7656), testPR(7657), testPR(7658)
	base := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Second)
	t0, t3 := base, base.Add(5*time.Minute)
	send(t, s, prEventAt(x.ID, other, t0))
	if got := stateOf(t, s, x.ID); got.Refs.PR != other {
		t.Fatalf("refs.pr=%q, want the refused-move link %s", got.Refs.PR, other)
	}
	setRefsPRAt(t, s, x.ID, p1, t3)

	res := send(t, s, prEventAt(x.ID, p2, base.Add(2*time.Minute)))
	got := stateOf(t, s, x.ID)
	if res.Applied || got.Refs.PR != p1 || got.Refs.PRLinkedAt == nil || !got.Refs.PRLinkedAt.Equal(t3) {
		t.Fatalf("applied=%t refs %+v, want not applied, %s stamped at %s", res.Applied, got.Refs, p1, t3)
	}
}

// (f) Refs stored before pr_linked_at — or rewritten by a previous release
// that drops the key — keep the old comparisons: a link a mergewake.pr row
// names is dated by that row's at, and a link no such row names is dated by
// its applied rows' snapshots, then created_at.
func TestLegacyRefsKeepEventRowComparison(t *testing.T) {
	s, pool := searchTestStore(t)
	x := flowTask(t, s, pool, "implement", StateReviewing, true)
	p1, p2, p3 := testPR(7659), testPR(7660), testPR(7661)
	base := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Second)
	// A mergewake.pr row names p1 at t1; stripping the stamp leaves refs as
	// they were stored before pr_linked_at existed.
	send(t, s, prEventAt(x.ID, p1, base.Add(time.Minute)))
	if _, err := pool.Exec(t.Context(), `UPDATE tasks SET refs=refs-'pr_linked_at' WHERE id=$1`, x.ID); err != nil {
		t.Fatal(err)
	}
	res := send(t, s, prEventAt(x.ID, p2, base))
	got := stateOf(t, s, x.ID)
	if res.Applied || got.Refs.PR != p1 {
		t.Fatalf("applied=%t refs.pr=%q, want not applied and %s", res.Applied, got.Refs.PR, p1)
	}
	res = send(t, s, prEventAt(x.ID, p3, base.Add(2*time.Minute)))
	got = stateOf(t, s, x.ID)
	if res.Applied || got.Refs.PR != p3 {
		t.Fatalf("applied=%t refs.pr=%q, want not applied and %s", res.Applied, got.Refs.PR, p3)
	}
}

// (f cont.) An unstamped link no mergewake.pr row names — a hand-set or
// merge-linked pr from before the stamp — is still dated: the first applied
// row naming it after the latest differing row. An event older than that is
// refused, a newer one applies.
func TestLegacyUnstampedLinkDatesByRows(t *testing.T) {
	s, pool := searchTestStore(t)
	x := flowTask(t, s, pool, "implement", StateReviewing, true)
	p1, p2, p3, p4 := testPR(7662), testPR(7663), testPR(7665), testPR(7666)
	setRefsPR(t, s, x.ID, p2)
	base := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Second)
	prRunRow(t, s, x.ID, p1, base.Add(time.Minute))
	prRunRow(t, s, x.ID, p2, base.Add(5*time.Minute))

	res := send(t, s, prEventAt(x.ID, p3, base.Add(4*time.Minute)))
	got := stateOf(t, s, x.ID)
	if res.Applied || got.Refs.PR != p2 {
		t.Fatalf("applied=%t refs.pr=%q, want not applied and %s", res.Applied, got.Refs.PR, p2)
	}
	res = send(t, s, prEventAt(x.ID, p4, base.Add(6*time.Minute)))
	got = stateOf(t, s, x.ID)
	if res.Applied || got.Refs.PR != p4 {
		t.Fatalf("applied=%t refs.pr=%q, want not applied and %s", res.Applied, got.Refs.PR, p4)
	}
}

// (f cont.) An unstamped link no row names at all — a task created with
// refs.pr before the stamp — falls back to created_at: a delayed event older
// than the task's creation is refused, a newer one applies.
func TestLegacyUnstampedLinkFallsBackToCreatedAt(t *testing.T) {
	s, pool := searchTestStore(t)
	x := flowTask(t, s, pool, "implement", StateReviewing, true)
	p1, p2, p3 := testPR(7667), testPR(7668), testPR(7669)
	setRefsPR(t, s, x.ID, p2)
	base := time.Now().UTC().Add(-2 * time.Hour).Truncate(time.Second)
	if _, err := pool.Exec(t.Context(), `UPDATE tasks SET created_at=$1 WHERE id=$2`, base.Add(5*time.Minute), x.ID); err != nil {
		t.Fatal(err)
	}

	res := send(t, s, prEventAt(x.ID, p1, base.Add(4*time.Minute)))
	got := stateOf(t, s, x.ID)
	if res.Applied || got.Refs.PR != p2 {
		t.Fatalf("applied=%t refs.pr=%q, want not applied and %s", res.Applied, got.Refs.PR, p2)
	}
	res = send(t, s, prEventAt(x.ID, p3, base.Add(6*time.Minute)))
	got = stateOf(t, s, x.ID)
	if res.Applied || got.Refs.PR != p3 {
		t.Fatalf("applied=%t refs.pr=%q, want not applied and %s", res.Applied, got.Refs.PR, p3)
	}
}

// (g) A refs patch cannot set pr_linked_at: one carrying pr is stamped at
// the transition's now instead, and one carrying pr_linked_at alone leaves
// the link untouched.
func TestRefsPatchCannotSetPRLinkedAt(t *testing.T) {
	s, pool := searchTestStore(t)
	x := flowTask(t, s, pool, "implement", StateDeveloping, true)
	p1 := testPR(7664)
	past := time.Now().UTC().Add(-24 * time.Hour).Truncate(time.Second)
	if _, err := s.TransitionTaskWith(t.Context(), x.ID, TransitionInput{To: StateReviewing, By: "tester", Refs: &TaskRefs{PR: p1, PRLinkedAt: &past}}); err != nil {
		t.Fatal(err)
	}
	got := stateOf(t, s, x.ID)
	if got.Refs.PR != p1 || got.Refs.PRLinkedAt == nil || got.Refs.PRLinkedAt.Equal(past) {
		t.Fatalf("refs %+v, want pr %s stamped by the write, not %s", got.Refs, p1, past)
	}
	if at := got.Events[len(got.Events)-1].At; got.Refs.PRLinkedAt.Sub(at).Abs() > time.Microsecond {
		t.Fatalf("pr_linked_at %s, want the transition row's %s", got.Refs.PRLinkedAt, at)
	}

	y := flowTask(t, s, pool, "implement", StateDeveloping, true)
	if _, err := s.TransitionTaskWith(t.Context(), y.ID, TransitionInput{To: StateReviewing, By: "tester", Refs: &TaskRefs{PRLinkedAt: &past}}); err != nil {
		t.Fatal(err)
	}
	got = stateOf(t, s, y.ID)
	if got.Refs.PR != "" || got.Refs.PRLinkedAt != nil {
		t.Fatalf("refs %+v, want no link and no stamp", got.Refs)
	}
}
