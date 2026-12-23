package store

import (
	"sort"
	"testing"
)

// hk 10088: the board's set=open/set=closed partition. closed keeps a task in
// a settled state that does not await a decision; open keeps every other
// task, so a merged task still awaiting a decision is open. The cases run on
// PostgreSQL in TestTasksAreaPostgres and on MySQL in TestMySQLTasksArea.

func init() {
	registerTaskAreaCase("tasks/set-filter", caseTaskSetFilter)
}

func caseTaskSetFilter(t *testing.T, s *Store) {
	ctx := t.Context()
	project := coreProject(t, s, "set-filter")
	// place creates a backlog task and moves it to state with the awaiting
	// flag set, through a store write transaction so both dialects' sync
	// triggers see a consistent row.
	place := func(title, state string, awaiting bool) Task {
		t.Helper()
		x := coreTask(t, s, project, "set-lane", title)
		srcEvExecTx(t, s, s.q(
			`UPDATE tasks SET state=$1,awaiting_decision=$2 WHERE id=$3`,
			`UPDATE tasks SET state=?,awaiting_decision=? WHERE id=?`), state, awaiting, x.ID)
		return x
	}
	byState := map[string]Task{}
	for _, state := range TaskStates() {
		byState[state] = place("set "+state, state, false)
	}
	awaitingMerged := place("set merged awaiting", StateMerged, true)

	idSet := func(xs []Task) map[int64]bool {
		out := map[int64]bool{}
		for _, x := range xs {
			out[x.ID] = true
		}
		return out
	}
	all, err := s.ListTasksFiltered(ctx, TaskQuery{Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	open, err := s.ListTasksFiltered(ctx, TaskQuery{Set: "open", Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	closed, err := s.ListTasksFiltered(ctx, TaskQuery{Set: "closed", Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if len(all) != len(TaskStates())+1 {
		t.Fatalf("unfiltered = %d tasks, want %d", len(all), len(TaskStates())+1)
	}
	openIDs, closedIDs := idSet(open), idSet(closed)
	for id := range openIDs {
		if closedIDs[id] {
			t.Fatalf("task %d is in both sets", id)
		}
	}
	if len(openIDs)+len(closedIDs) != len(all) {
		t.Fatalf("open %d + closed %d != unfiltered %d", len(openIDs), len(closedIDs), len(all))
	}
	for _, x := range all {
		if !openIDs[x.ID] && !closedIDs[x.ID] {
			t.Fatalf("task %d in no set", x.ID)
		}
	}
	if !openIDs[awaitingMerged.ID] {
		t.Fatalf("merged task awaiting a decision %d is not in open", awaitingMerged.ID)
	}
	for _, state := range TaskStates() {
		wantClosed := IsSettledState(state)
		if closedIDs[byState[state].ID] != wantClosed || openIDs[byState[state].ID] == wantClosed {
			t.Fatalf("state %s: closed=%v open=%v, want closed=%v", state, closedIDs[byState[state].ID], openIDs[byState[state].ID], wantClosed)
		}
	}

	// Paging open with a limit below the set size returns each open task
	// once, in id order.
	want := make([]int64, 0, len(openIDs))
	for id := range openIDs {
		want = append(want, id)
	}
	sort.Slice(want, func(i, j int) bool { return want[i] < want[j] })
	var seen []int64
	after := int64(0)
	for {
		page, err := s.ListTasksFiltered(ctx, TaskQuery{Set: "open", AfterID: &after, Limit: 2})
		if err != nil {
			t.Fatal(err)
		}
		if len(page) == 0 {
			break
		}
		for _, x := range page {
			seen = append(seen, x.ID)
			after = x.ID
		}
		if len(page) < 2 {
			break
		}
	}
	if len(seen) != len(want) {
		t.Fatalf("paged open = %v, want %v", seen, want)
	}
	for i := range seen {
		if seen[i] != want[i] {
			t.Fatalf("paged open = %v, want %v", seen, want)
		}
	}

	// "" is no filter, exactly like an unset Set.
	explicit, err := s.ListTasksFiltered(ctx, TaskQuery{Set: "", Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if len(explicit) != len(all) {
		t.Fatalf("Set empty = %d tasks, want %d", len(explicit), len(all))
	}
	for i := range explicit {
		if explicit[i].ID != all[i].ID {
			t.Fatalf("Set empty order differs from unfiltered at %d", i)
		}
	}

	// Any other Set value is an invalid task query.
	for _, bad := range []string{"done", "Open", "open "} {
		if _, err := s.ListTasksFiltered(ctx, TaskQuery{Set: bad}); err == nil {
			t.Fatalf("Set %q accepted", bad)
		}
	}
}
