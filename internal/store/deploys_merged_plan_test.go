package store

import (
	"database/sql"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"
)

// The console's deploys read asks for 1,001 merged events. On MySQL,
// listMergedTaskEventsMySQL drives from currently merged tasks (tasks_state_id)
// and probes one newest merge per task, so its work follows the merged tasks,
// not the number of merge transitions (hk 6397, hk 5584 digest f9a5f28d, about
// 6,165 rows examined per call every ~86 s before the rewrite). The plan
// statement below is the store's own text; rows are read through
// ListMergedTaskEvents, on a fixture with one merge per old task and one with
// four, both with more merged tasks than the console's limit.
func TestMergedTaskEventsReadsOnlyRecent(t *testing.T) {
	for _, tc := range []struct {
		name   string
		merges int
	}{
		{name: "single merge", merges: 1},
		{name: "re-merge", merges: 4},
	} {
		t.Run(tc.name, func(t *testing.T) { checkMergedTaskEventsReadsOnlyRecent(t, tc.merges) })
	}
}

func checkMergedTaskEventsReadsOnlyRecent(t *testing.T, merges int) {
	t.Helper()
	const limit = 1001 // the console's
	const old = 1500   // more merged tasks than the limit
	ctx := t.Context()
	s := mysqlSchemaStore(t)

	now := time.Date(2026, 11, 25, 0, 0, 0, 0, time.UTC)
	h := func(hours int) time.Time { return now.Add(time.Duration(hours) * time.Hour) }
	base := now.Add(-90 * 24 * time.Hour)

	otherIDs := changesSeedPlanTasks(t, s, "merged", old, base)
	events := make([]changesPlanEvent, 0, old*merges)
	for i, id := range otherIDs {
		for merge := range merges {
			events = append(events, changesPlanEvent{id, "join", "merged", base.Add(time.Duration(i*merges+merge) * time.Second)})
		}
	}
	changesSeedPlanEvents(t, s, events)

	t1 := changesSeedPlanTasks(t, s, "merged", 1, base)[0]
	t2 := changesSeedPlanTasks(t, s, "merged", 1, base)[0]
	t3 := changesSeedPlanTasks(t, s, "dropped", 1, base)[0]
	t4 := changesSeedPlanTasks(t, s, "developing", 1, base)[0]
	t5 := changesSeedPlanTasks(t, s, "merged", 1, base)[0]
	changesSeedPlanEvents(t, s, []changesPlanEvent{
		{t1, "developing", "merged", h(-19)},
		{t2, "developing", "merged", h(-22)},
		{t2, "merged", "reopened", h(-21)},
		{t2, "reopened", "merged", h(-18)},
		{t3, "developing", "merged", h(-23)},
		{t3, "merged", "dropped", h(-20)},
		{t5, "developing", "merged", h(-17)},
		// Same timestamp as t5; this later id must sort first.
		{t1, "join", "merged", h(-17)},
	})

	// Open work next to the merged rows, so merged is a selective state. With
	// only merged rows the optimizer reads tasks whole (type=ALL) instead of
	// probing tasks_state_id, and the plan check below would reject that read.
	changesSeedPlanTasks(t, s, "developing", 8000, base)

	ar, err := s.db().Query(ctx, `ANALYZE TABLE tasks, task_events`)
	if err != nil {
		t.Fatal(err)
	}
	ar.Close()

	// The newest merges first: t1, t5 (same at, larger id), t2's re-merge,
	// then the newest old merges. t3 merged and dropped, t4 never merged.
	newestOld := slices.Clone(otherIDs)
	slices.Reverse(newestOld)
	want := append([]int64{t1, t5, t2}, newestOld[:7]...)
	got, err := s.ListMergedTaskEvents(ctx, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(got) != len(want) {
		t.Fatalf("merged events = %d rows, want %d", len(got), len(want))
	}
	for i, id := range want {
		if got[i].TaskID != id {
			t.Fatalf("event %d = task %d, want %d", i, got[i].TaskID, id)
		}
		if got[i].Refs != nil {
			t.Fatalf("event %d (task %d) refs = %+v, want nil", i, id, got[i].Refs)
		}
	}
	if !got[0].At.Equal(h(-17)) || !got[1].At.Equal(h(-17)) || !got[2].At.Equal(h(-18)) {
		t.Fatalf("first merges at %v, %v, %v, want -17h, -17h, -18h", got[0].At, got[1].At, got[2].At)
	}
	for _, x := range got {
		if x.TaskID == t3 || x.TaskID == t4 {
			t.Fatalf("merged events list task %d, which is not merged", x.TaskID)
		}
	}

	capped, err := s.ListMergedTaskEvents(ctx, 2)
	if err != nil {
		t.Fatal(err)
	}
	if len(capped) != 2 || capped[0].TaskID != t1 || capped[1].TaskID != t5 {
		t.Fatalf("limit 2 = %v, want [t1 t5]", capped)
	}

	// At the console's limit: exactly the limit, one row per task, newest
	// merge first.
	page, err := s.ListMergedTaskEvents(ctx, limit)
	if err != nil {
		t.Fatal(err)
	}
	if len(page) != limit {
		t.Fatalf("merged events = %d rows, want %d", len(page), limit)
	}
	if page[0].TaskID != t1 {
		t.Fatalf("first event = task %d, want task %d (the newest merge)", page[0].TaskID, t1)
	}
	seen := make(map[int64]bool, len(page))
	for _, x := range page {
		if seen[x.TaskID] {
			t.Fatalf("task %d listed twice", x.TaskID)
		}
		seen[x.TaskID] = true
	}

	// The plan at the console's limit: merged tasks range over tasks_state_id
	// (the driving read is monitored under its alias t), with one keyed event
	// lookup per task. Estimated rows therefore track merged tasks, not the
	// number of merge transitions. No read scans a table.
	changesAssertNoFullScan(t, s, "merged task events", listMergedTaskEventsMySQL, map[string]string{
		"t":           "tasks_state_id",
		"task_events": "task_events_task_kind_to_at",
	}, limit)
}

// changesSeedPlanTasks inserts n tasks of one state through the store's
// transaction (a synced table: its trigger's sync_log rows are numbered at
// commit) and returns their ids in order. A multi-row INSERT takes consecutive
// AUTO_INCREMENT values, so each batch is numbered from LAST_INSERT_ID.
func changesSeedPlanTasks(t *testing.T, s *Store, state string, n int, created time.Time) []int64 {
	t.Helper()
	ctx := t.Context()
	tx, release, err := s.begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	defer tx.Rollback(ctx)
	ids := make([]int64, 0, n)
	for start := 0; start < n; start += 500 {
		size := min(500, n-start)
		var args []any
		for range size {
			args = append(args, state, created, created)
		}
		if _, err := tx.Exec(ctx, `INSERT INTO tasks(lane,title,kind,state,refs,created_by,created_at,updated_at) VALUES `+
			strings.TrimSuffix(strings.Repeat(`('plan','plan','implement',?,JSON_OBJECT(),'test',?,?),`, size), ","), args...); err != nil {
			t.Fatalf("insert tasks: %v", err)
		}
		var first int64
		if err := tx.QueryRow(ctx, `SELECT LAST_INSERT_ID()`).Scan(&first); err != nil {
			t.Fatalf("last insert id: %v", err)
		}
		for i := range size {
			ids = append(ids, first+int64(i))
		}
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return ids
}

// changesPlanEvent is one transition row for a plan fixture.
type changesPlanEvent struct {
	taskID   int64
	from, to string
	at       time.Time
}

// changesSeedPlanEvents inserts transition events in batches. task_events is
// append-only (its guard triggers reject UPDATE and DELETE), but INSERT is a
// plain write.
func changesSeedPlanEvents(t *testing.T, s *Store, events []changesPlanEvent) {
	t.Helper()
	for batch := range slices.Chunk(events, 500) {
		var args []any
		for _, x := range batch {
			args = append(args, x.taskID, x.from, x.to, x.at)
		}
		if _, err := s.db().Exec(t.Context(), "INSERT INTO task_events(task_id, `from`, `to`, `by`, at) VALUES "+
			strings.TrimSuffix(strings.Repeat(`(?,?,?,'tester',?),`, len(batch)), ","), args...); err != nil {
			t.Fatal(err)
		}
	}
}

// changesAssertNoFullScan EXPLAINs the query and requires that both monitored
// reads use their index: neither scans its table (type ALL) nor uses no key.
// It also bounds the estimates: the driving read tracks the merged tasks of the
// fixture, and the event lookup is a small keyed one. Each monitored row is
// logged, so the CI log carries the plan next to the pass.
func changesAssertNoFullScan(t *testing.T, s *Store, name, query string, want map[string]string, args ...any) {
	t.Helper()
	rows, err := s.db().Query(t.Context(), "EXPLAIN FORMAT=TRADITIONAL "+query, args...)
	if err != nil {
		t.Fatalf("%s: EXPLAIN: %v", name, err)
	}
	defer rows.Close()
	estimates := map[string]int64{}
	checked := 0
	for rows.Next() {
		var id, selectType, table, partitions, typ, possible, key, keyLen, ref, est, filtered, extra sql.NullString
		if err := rows.Scan(&id, &selectType, &table, &partitions, &typ, &possible, &key, &keyLen, &ref, &est, &filtered, &extra); err != nil {
			t.Fatalf("%s: scan plan: %v", name, err)
		}
		index, ok := want[table.String]
		if !ok {
			continue
		}
		checked++
		t.Logf("%s: table=%s select=%s type=%s key=%s rows=%s extra=%q", name, table.String, selectType.String, typ.String, key.String, est.String, extra.String)
		if typ.String == "ALL" {
			t.Errorf("%s: read of %s scans the whole table (extra %q); want an index", name, table.String, extra.String)
		}
		if key.String != index {
			t.Errorf("%s: read of %s uses %q (type %s, extra %q), want %s", name, table.String, key.String, typ.String, extra.String, index)
		}
		estimates[table.String], _ = strconv.ParseInt(est.String, 10, 64)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("%s: plan rows: %v", name, err)
	}
	if checked < len(want) {
		t.Errorf("%s: plan holds %d monitored reads, want at least %d", name, checked, len(want))
	}
	if n := estimates["t"]; n < 100 || n > 3000 {
		t.Errorf("merged-task estimate=%d, want fixture-scale estimate 100..3000", n)
	}
	if n, ok := estimates["task_events"]; !ok || n < 0 || n > 10 {
		t.Errorf("per-task merge estimate=%d, want a small keyed lookup (<=10)", n)
	}
}

// mergedEventsPlanProblems lists why plan is not the events-driven plan that
// listMergedTaskEventsSQL is written for; no problems means it is. EXPLAIN
// prints rows per loop, so the event node's work is rows times loops. The node
// must be read through task_events_kind_to_at_id once (loops=1), must read at
// most maxScan rows in total, and no Sort may sit under the Limit. The loops
// check is the one a tasks-driven plan fails: it probes the events once per
// merged task, so its per-loop rows look like one or two.
//
// A full sorted scan can fail all three checks at once; each still names a
// different defect, and the loops check is the only one that holds when the
// bound is loosened for the re-merge fixture.
func mergedEventsPlanProblems(plan string, maxScan int) []string {
	if !strings.Contains(plan, "Limit") {
		return []string{"plan has no Limit node"}
	}
	e, err := findPlanNode(plan, "on task_events e")
	if err != nil {
		return []string{err.Error()}
	}
	var problems []string
	if !strings.Contains(e.line, "task_events_kind_to_at_id") {
		problems = append(problems, "the event scan does not read task_events_kind_to_at_id; the statement cannot stop at the limit")
	}
	if e.loops != 1 {
		problems = append(problems, fmt.Sprintf("the event scan runs %d times, want once: it is probed per outer row, so the statement is not driven from the merge events", e.loops))
	}
	if read := e.rows * e.loops; read > maxScan {
		problems = append(problems, fmt.Sprintf("event scan read %d rows, want at most %d: the read must stop at the limit", read, maxScan))
	}
	if planSortNode.MatchString(plan) {
		problems = append(problems, "the plan sorts under the Limit: the read does not come out of the index in order")
	}
	return problems
}

// planNode is the one plan node a check reads: its header line and the actual
// row count and loop count EXPLAIN ANALYZE printed on it.
type planNode struct {
	line        string
	rows, loops int
}

var (
	planActualRows = regexp.MustCompile(`\(actual time=[^)]*rows=(\d+) loops=(\d+)\)`)
	planSortNode   = regexp.MustCompile(`(?m)^\s*(?:->\s+)?(?:Incremental\s+)?Sort\s+\(`)
)

// findPlanNode returns the single plan line that contains scan, with its
// actual rows and loops. A missing or repeated node is an error, so a check
// never reads a different node than the one it names.
func findPlanNode(plan, scan string) (planNode, error) {
	var found []string
	for _, line := range strings.Split(plan, "\n") {
		if strings.Contains(line, scan) {
			found = append(found, line)
		}
	}
	if len(found) != 1 {
		return planNode{}, fmt.Errorf("want one plan node over %q, found %d", scan, len(found))
	}
	m := planActualRows.FindStringSubmatch(found[0])
	if m == nil {
		return planNode{}, fmt.Errorf("the %q node has no actual rows and loops (EXPLAIN ANALYZE output expected)", scan)
	}
	rows, err := strconv.Atoi(m[1])
	if err != nil {
		return planNode{}, fmt.Errorf("plan rows %q: %v", m[1], err)
	}
	loops, err := strconv.Atoi(m[2])
	if err != nil {
		return planNode{}, fmt.Errorf("plan loops %q: %v", m[2], err)
	}
	return planNode{line: found[0], rows: rows, loops: loops}, nil
}

// The two plans below are EXPLAIN (ANALYZE, BUFFERS) text in PostgreSQL's
// layout, written from the statement's shape and the fixture's row counts,
// not copied from a live run. They exercise the parser and the check. The live
// PostgreSQL plan test that used them was joined into
// TestMergedTaskEventsReadsOnlyRecent; this check goes with slice 8 of hk 12353.

// tasksDrivenMergedPlan is the plan a tasks-driven statement gets: the merged
// tasks drive a nested loop, and each task probes task_events once. Its event
// node reports rows=1 per loop over 1200 loops and sorts under the Limit.
const tasksDrivenMergedPlan = `Limit  (cost=2950.10..2952.60 rows=1001 width=52) (actual time=18.410..18.702 rows=1001 loops=1)
  ->  Sort  (cost=2950.10..2953.10 rows=1200 width=52) (actual time=18.408..18.520 rows=1001 loops=1)
        Sort Key: e.at DESC, e.id DESC
        Sort Method: top-N heapsort  Memory: 160kB
        ->  Nested Loop  (cost=0.85..2700.00 rows=1200 width=52) (actual time=0.060..16.900 rows=1 loops=1)
              ->  Seq Scan on tasks t  (cost=0.00..30.00 rows=1200 width=40) (actual time=0.010..0.300 rows=1200 loops=1)
                    Filter: ((state)::text = 'merged'::text)
              ->  Index Scan using task_events_kind_to_at_id on task_events e  (cost=0.42..2.00 rows=1 width=24) (actual time=0.007..0.012 rows=1 loops=1200)
                    Index Cond: (task_id = t.id)
                    Filter: (((kind)::text = 'transition'::text) AND (("to")::text = 'merged'::text))
Planning Time: 0.410 ms
Execution Time: 18.900 ms
`

// eventsDrivenMergedPlan is the plan the statement is written for: the merge
// events drive, read newest first from the index, and the anti-join probes the
// task's newer merges once per event.
const eventsDrivenMergedPlan = `Limit  (cost=0.85..410.20 rows=1001 width=52) (actual time=0.090..2.410 rows=1001 loops=1)
  ->  Nested Loop Anti Join  (cost=0.85..1000.00 rows=1001 width=52) (actual time=0.089..2.300 rows=1001 loops=1)
        ->  Nested Loop  (cost=0.85..500.00 rows=1001 width=52) (actual time=0.080..1.900 rows=1001 loops=1)
              ->  Index Scan using task_events_kind_to_at_id on task_events e  (cost=0.42..200.00 rows=1001 width=24) (actual time=0.040..0.800 rows=1001 loops=1)
                    Index Cond: (((kind)::text = 'transition'::text) AND (("to")::text = 'merged'::text))
              ->  Index Scan using tasks_pkey on tasks t  (cost=0.42..0.30 rows=1 width=40) (actual time=0.001..0.001 rows=1 loops=1001)
                    Index Cond: (id = e.task_id)
                    Filter: ((state)::text = 'merged'::text)
        ->  Index Scan using task_events_task_at on task_events n  (cost=0.42..0.50 rows=1 width=8) (actual time=0.001..0.001 rows=0 loops=1001)
              Index Cond: (task_id = e.task_id)
Planning Time: 0.390 ms
Execution Time: 2.600 ms
`

func TestMergedEventsPlanCheck(t *testing.T) {
	const limit = 1001
	for _, tc := range []struct {
		name    string
		plan    string
		maxScan int
		// want lists a substring each reported problem must contain; nil means
		// the plan passes.
		want []string
	}{
		{name: "events-driven plan passes", plan: eventsDrivenMergedPlan, maxScan: limit},
		{
			name: "tasks-driven plan fails on loops, sort and rows", plan: tasksDrivenMergedPlan, maxScan: limit,
			want: []string{"runs 1200 times", "sorts under the Limit", "read 1200 rows"},
		},
		{
			// The loops check is what fails it when the bound is the loose
			// re-merge bound: 1200 rows is under 2*limit.
			name: "tasks-driven plan fails on loops under the re-merge bound", plan: tasksDrivenMergedPlan, maxScan: 2 * limit,
			want: []string{"runs 1200 times", "sorts under the Limit"},
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			problems := mergedEventsPlanProblems(tc.plan, tc.maxScan)
			if len(tc.want) == 0 {
				if len(problems) != 0 {
					t.Fatalf("problems = %q, want none", problems)
				}
				return
			}
			for _, w := range tc.want {
				if !containsProblem(problems, w) {
					t.Errorf("problems = %q, want one containing %q", problems, w)
				}
			}
		})
	}
}

func containsProblem(problems []string, sub string) bool {
	for _, p := range problems {
		if strings.Contains(p, sub) {
			return true
		}
	}
	return false
}
