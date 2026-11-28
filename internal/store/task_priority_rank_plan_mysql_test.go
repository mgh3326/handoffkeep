//go:build mysql

package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"

	"github.com/mgh3326/handoffkeep/internal/testdb"
)

// This test pins the plan of the two task list shapes that order by the
// priority rank (hk 7170): the unfiltered page and the lane list. Each must read
// tasks through its rank key with no "Using filesort", so the page is read in
// order and stops at its limit. The statements repeat the shape
// ListTasksFiltered runs (the row read selects non-key columns too); if the
// store's text changes, these must change with it.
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
	const cols = "id,lane,state,title,priority,created_at"
	assertRankPlan(t, ctx, s, "unfiltered rank page",
		"SELECT "+cols+" FROM tasks WHERE 1=1 ORDER BY priority_rank,created_at,id LIMIT 20",
		"tasks_priority_rank_order")
	assertRankPlan(t, ctx, s, "lane rank page",
		"SELECT "+cols+" FROM tasks WHERE lane=? AND state='backlog' ORDER BY priority_rank,created_at,id LIMIT 20",
		"tasks_lane_state_priority_rank", lane)
}

// assertRankPlan EXPLAINs query and requires that its tasks row is read
// through key, with no filesort. assertNoFullScan does not check the sort, so
// the Extra column is checked here.
func assertRankPlan(t *testing.T, ctx context.Context, s *Store, name, query, key string, args ...any) {
	t.Helper()
	rows, err := s.db().Query(ctx, "EXPLAIN FORMAT=TRADITIONAL "+query, args...)
	if err != nil {
		t.Fatalf("%s: EXPLAIN: %v", name, err)
	}
	defer rows.Close()
	checked := 0
	for rows.Next() {
		var id, selectType, table, partitions, typ, possible, usedKey, keyLen, ref, est, filtered, extra sql.NullString
		if err := rows.Scan(&id, &selectType, &table, &partitions, &typ, &possible, &usedKey, &keyLen, &ref, &est, &filtered, &extra); err != nil {
			t.Fatalf("%s: scan plan: %v", name, err)
		}
		if table.String != "tasks" {
			continue
		}
		checked++
		t.Logf("%s: type=%s key=%s rows=%s extra=%q", name, typ.String, usedKey.String, est.String, extra.String)
		if usedKey.String != key {
			t.Errorf("%s: tasks read uses %q, want %q", name, usedKey.String, key)
		}
		if strings.Contains(extra.String, "filesort") {
			t.Errorf("%s: tasks read sorts (extra %q); want the rank key to order it", name, extra.String)
		}
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("%s: plan rows: %v", name, err)
	}
	if checked != 1 {
		t.Errorf("%s: plan holds %d tasks reads, want 1", name, checked)
	}
}
