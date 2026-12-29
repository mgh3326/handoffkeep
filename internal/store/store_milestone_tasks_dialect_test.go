package store

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"testing"
	"time"
)

// The milestone detail read: task order, blocked_by, the shared blocked rule
// and the row cap, on both dialects. The counts come from ListMilestones.

func init() {
	registerTaskAreaCase("core/milestone-tasks", caseCoreMilestoneTasks)
	registerTaskAreaCase("core/milestone-task-cap", caseCoreMilestoneTaskCap)
	registerTaskAreaCase("core/milestone-read-snapshot", caseCoreMilestoneReadSnapshot)
}

func caseCoreMilestoneTasks(t *testing.T, s *Store) {
	ctx := t.Context()
	project := coreProject(t, s, "mt-proj")
	m, err := s.CreateMilestone(ctx, ProjectMilestone{Project: "mt-proj", Name: "one"})
	if err != nil {
		t.Fatal(err)
	}
	inMilestone := func(title, state string) Task {
		t.Helper()
		x, err := s.CreateTask(ctx, Task{Lane: "mt-lane", Title: title, Kind: "implement", CreatedBy: "tester", Project: project, MilestoneID: &m.ID})
		if err != nil {
			t.Fatalf("create %q: %v", title, err)
		}
		setCoreState(t, s, x.ID, state)
		return x
	}
	// Created out of list order, so the order shown is the state's rank and
	// not the id.
	dropped := inMilestone("dropped", StateDropped)
	triage := inMilestone("triage", StateTriage)
	backlog := inMilestone("backlog", StateBacklog)
	unstarted := inMilestone("unstarted", StateUnstarted)
	developing := inMilestone("developing", StateDeveloping)
	icebox := inMilestone("icebox", StateIcebox)
	merged := inMilestone("merged", StateMerged)
	outside := coreTask(t, s, project, "mt-lane", "open blocker outside the milestone")

	relate := func(src, dst Task) {
		t.Helper()
		if _, err := s.AddTaskRelation(ctx, src.ID, RelationBlocks, dst.ID, "tester"); err != nil {
			t.Fatal(err)
		}
	}
	relate(backlog, developing)   // open blocker: developing is blocked
	relate(triage, icebox)        // two open blockers on one task
	relate(unstarted, icebox)     // ... both listed
	relate(outside, unstarted)    // an open blocker outside the milestone still blocks
	relate(merged, backlog)       // merged blocker: backlog is not blocked
	relate(dropped, triage)       // dropped blocker: triage is not blocked
	relate(unstarted, merged)     // open blocker of a merged task: merged lists no blockers
	relate(outside, dropped)      // open blocker of a dropped task: dropped lists no blockers
	relate(unstarted, developing) // archived below: does not block
	if _, err := s.RemoveTaskRelation(ctx, unstarted.ID, RelationBlocks, developing.ID, "tester"); err != nil {
		t.Fatal(err)
	}

	counts := MilestoneCounts{Open: 5, Blocked: 3, Merged: 1, Dropped: 1}
	list, err := s.ListMilestones(ctx, "mt-proj")
	if err != nil || len(list) != 1 || list[0].Tasks != counts {
		t.Fatalf("ListMilestones = %+v, %v; want counts %+v", list, err, counts)
	}

	now := time.Now().UTC()
	got, err := s.MilestoneWithTasks(ctx, m.ID, 500, now)
	if err != nil {
		t.Fatal(err)
	}
	if got.Milestone.Tasks != counts || got.Truncated {
		t.Fatalf("detail counts = %+v truncated=%v; want %+v, false", got.Milestone.Tasks, got.Truncated, counts)
	}
	wantOrder := []int64{triage.ID, backlog.ID, unstarted.ID, developing.ID, icebox.ID, merged.ID, dropped.ID}
	wantBlocked := map[int64][]int64{
		unstarted.ID:  {outside.ID},
		developing.ID: {backlog.ID},
		icebox.ID:     {triage.ID, unstarted.ID},
	}
	gotOrder := make([]int64, 0, len(got.Tasks))
	withBlockers := 0
	for _, x := range got.Tasks {
		gotOrder = append(gotOrder, x.ID)
		if x.BlockedBy == nil {
			t.Fatalf("task %d: blocked_by is nil, want an empty list", x.ID)
		}
		if !reflect.DeepEqual(x.BlockedBy, firstNonNil(wantBlocked[x.ID])) {
			t.Fatalf("task %d blocked_by = %v, want %v", x.ID, x.BlockedBy, wantBlocked[x.ID])
		}
		if len(x.BlockedBy) > 0 {
			withBlockers++
		}
	}
	if !reflect.DeepEqual(gotOrder, wantOrder) {
		t.Fatalf("task order = %v, want %v", gotOrder, wantOrder)
	}
	if withBlockers != got.Milestone.Tasks.Blocked {
		t.Fatalf("tasks with blocked_by = %d, Blocked count = %d", withBlockers, got.Milestone.Tasks.Blocked)
	}

	// A limit below the milestone's size keeps the first tasks in list order
	// and says so.
	cut, err := s.MilestoneWithTasks(ctx, m.ID, 3, now)
	if err != nil {
		t.Fatal(err)
	}
	if !cut.Truncated || len(cut.Tasks) != 3 || cut.Tasks[0].ID != triage.ID || cut.Tasks[2].ID != unstarted.ID {
		t.Fatalf("limit 3: truncated=%v tasks=%d, want the first three in list order", cut.Truncated, len(cut.Tasks))
	}

	if _, err := s.MilestoneWithTasks(ctx, m.ID+1000000, 500, now); !errors.Is(err, ErrMilestoneNotFound) {
		t.Fatalf("unknown milestone = %v, want ErrMilestoneNotFound", err)
	}
}

// firstNonNil turns a nil id list into an empty one, the shape blocked_by has.
func firstNonNil(ids []int64) []int64 {
	if ids == nil {
		return []int64{}
	}
	return ids
}

func caseCoreMilestoneTaskCap(t *testing.T, s *Store) {
	ctx := t.Context()
	coreProject(t, s, "mt-cap")
	project := "mt-cap"
	m, err := s.CreateMilestone(ctx, ProjectMilestone{Project: project, Name: "many"})
	if err != nil {
		t.Fatal(err)
	}
	for i := range 501 {
		if _, err := s.CreateTask(ctx, Task{Lane: "mt-cap-lane", Title: fmt.Sprintf("task %d", i), Kind: "implement", CreatedBy: "tester", Project: &project, MilestoneID: &m.ID}); err != nil {
			t.Fatalf("create task %d: %v", i, err)
		}
	}
	now := time.Now().UTC()
	capped, err := s.MilestoneWithTasks(ctx, m.ID, 500, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(capped.Tasks) != 500 || !capped.Truncated || capped.Milestone.Tasks.Open != 501 {
		t.Fatalf("501 tasks at limit 500: %d tasks, truncated=%v, open=%d", len(capped.Tasks), capped.Truncated, capped.Milestone.Tasks.Open)
	}
	whole, err := s.MilestoneWithTasks(ctx, m.ID, 501, now)
	if err != nil {
		t.Fatal(err)
	}
	if len(whole.Tasks) != 501 || whole.Truncated {
		t.Fatalf("501 tasks at limit 501: %d tasks, truncated=%v", len(whole.Tasks), whole.Truncated)
	}
}

// caseCoreMilestoneReadSnapshot: a blocker merged by another write between the
// counts read and the task reads does not split the detail. The read is one
// snapshot, so the Blocked count and the blocked_by lists both still see the
// blocker open; a read after the write sees it merged.
func caseCoreMilestoneReadSnapshot(t *testing.T, s *Store) {
	ctx := t.Context()
	project := coreProject(t, s, "mt-snap")
	m, err := s.CreateMilestone(ctx, ProjectMilestone{Project: "mt-snap", Name: "snap"})
	if err != nil {
		t.Fatal(err)
	}
	inMilestone := func(title, state string) Task {
		t.Helper()
		x, err := s.CreateTask(ctx, Task{Lane: "mt-snap-lane", Title: title, Kind: "implement", CreatedBy: "tester", Project: project, MilestoneID: &m.ID})
		if err != nil {
			t.Fatalf("create %q: %v", title, err)
		}
		setCoreState(t, s, x.ID, state)
		return x
	}
	blocker := inMilestone("blocker", StateDeveloping)
	blocked := inMilestone("blocked", StateBacklog)
	if _, err := s.AddTaskRelation(ctx, blocker.ID, RelationBlocks, blocked.ID, "tester"); err != nil {
		t.Fatal(err)
	}

	// The hook is the test's own: it merges the blocker through the store's raw
	// write path between the counts read and the task reads.
	merged := false
	milestoneReadSeam = func(context.Context) {
		if !merged {
			merged = true
			setCoreState(t, s, blocker.ID, StateMerged)
		}
	}
	got, err := s.MilestoneWithTasks(ctx, m.ID, 500, time.Now().UTC())
	milestoneReadSeam = nil
	if err != nil {
		t.Fatal(err)
	}
	if !merged {
		t.Fatal("the read hook did not run between the counts and the task reads")
	}
	withBlockers := 0
	for _, x := range got.Tasks {
		if len(x.BlockedBy) > 0 {
			withBlockers++
		}
	}
	if got.Milestone.Tasks.Blocked != 1 || withBlockers != got.Milestone.Tasks.Blocked {
		t.Fatalf("one snapshot split: Blocked count = %d, tasks with blocked_by = %d; both want 1", got.Milestone.Tasks.Blocked, withBlockers)
	}

	after, err := s.MilestoneWithTasks(ctx, m.ID, 500, time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if after.Milestone.Tasks.Blocked != 0 {
		t.Fatalf("read after the merge: Blocked = %d, want 0", after.Milestone.Tasks.Blocked)
	}
}
