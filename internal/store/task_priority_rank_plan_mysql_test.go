//go:build mysql

package store

import (
	"fmt"
	"testing"

	"github.com/mgh3326/handoffkeep/internal/testdb"
)

// This test pins the plan of the two task list shapes that order by the
// priority 1..4, then 0 rank (hk 7170): the unfiltered page and the lane list.
// Each must read tasks through a rank key (20261129-task-priority-rank), with
// no filesort, so the page is read in order and stops at its limit. The
// statements repeat the shape ListTasksFiltered runs; if the store's text
// changes, these must change with it.
func TestTaskPriorityRankPlansUseRankKeys(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, testdb.MySQLDatabase(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	project := "core-rank-plan"
	if _, err := s.AddTaskProject(ctx, project, "tester"); err != nil {
		t.Fatal(err)
	}
	const lane = "plan-rank-lane"
	for i := 0; i < 300; i++ {
		if _, err := s.CreateTask(ctx, Task{Lane: lane, Title: fmt.Sprintf("plan rank %d", i), Kind: "implement", Priority: i % 5, CreatedBy: "tester", Project: &project}); err != nil {
			t.Fatal(err)
		}
	}
	assertNoFullScan(t, ctx, s, "unfiltered rank page",
		"SELECT id FROM tasks WHERE 1=1 ORDER BY (priority = 0),priority,created_at,id LIMIT 20",
		map[string]map[string]bool{"tasks": {"tasks_priority_rank_order": true}}, 1)
	assertNoFullScan(t, ctx, s, "lane rank page",
		"SELECT id FROM tasks WHERE lane=? AND state='backlog' ORDER BY (priority = 0),priority,created_at,id LIMIT 20",
		map[string]map[string]bool{"tasks": {"tasks_lane_state_priority_rank": true}}, 1, lane)
}
