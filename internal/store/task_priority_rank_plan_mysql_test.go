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
// ListTasksFiltered runs and selects the store's full taskColumns list, so the
// read is not covered by the rank key; if the store's text changes, these must
// change with it.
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
	// About the production task count (roughly 6k rows): at a few hundred rows
	// MySQL reads the whole table, so the plan would not show the rank key.
	// Rows are inserted in batches and the statistics refreshed before EXPLAIN.
	const rows, batch = 6000, 500
	for start := 0; start < rows; start += batch {
		var sb strings.Builder
		args := make([]any, 0, batch*5)
		for i := start; i < start+batch; i++ {
			if i > start {
				sb.WriteString(",")
			}
			sb.WriteString("(?,?,'implement','backlog',?,'tester',NOW(6),NOW(6),NOW(6))")
			args = append(args, lane, fmt.Sprintf("plan rank %d", i), i%5)
		}
		if _, err := s.db().Exec(ctx, "INSERT INTO tasks(lane,title,kind,state,priority,created_by,created_at,updated_at,last_activity_at) VALUES "+sb.String(), args...); err != nil {
			t.Fatal(err)
		}
	}
	// The tasks trigger writes a sync_log row per insert with no sync_id, which
	// only the store's own sync path assigns. This database is this test's
	// alone, so the rows the raw inserts left behind are removed.
	if _, err := s.db().Exec(ctx, "DELETE FROM sync_log WHERE sync_id IS NULL"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.db().Exec(ctx, "ANALYZE TABLE tasks"); err != nil {
		t.Fatal(err)
	}
	assertRankPlan(t, ctx, s, "unfiltered rank page",
		"SELECT "+taskColumns+" FROM tasks WHERE 1=1 ORDER BY priority_rank,created_at,id LIMIT 20",
		"tasks_priority_rank_order")
	assertRankPlan(t, ctx, s, "lane rank page",
		"SELECT "+taskColumns+" FROM tasks WHERE lane=? AND state='backlog' ORDER BY priority_rank,created_at,id LIMIT 20",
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
