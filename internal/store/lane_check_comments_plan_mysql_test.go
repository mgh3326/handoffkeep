//go:build mysql

package store

import (
	"fmt"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/handoffkeep/internal/testdb"
)

// TestMySQLCommentsBlockedPlanUsesIndexes pins the plan of the lane check's
// comments_blocked query on MySQL at production task scale: tasks are driven
// through tasks_state_id (the non-terminal state index), and every
// yt_task_bindings probe is the task_id primary key. Neither table may be
// scanned whole while an index serves the statement.
func TestMySQLCommentsBlockedPlanUsesIndexes(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, testdb.MySQLDatabase(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)

	now := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
	const terminal, open = 5500, 500
	seeds := make([]planTaskSeed, 0, terminal+open)
	for i := range terminal {
		seeds = append(seeds, planTaskSeed{lane: "plan-comments", title: fmt.Sprintf("terminal %d", i), state: "merged", created: now.Add(-48 * time.Hour)})
	}
	for i := range open {
		seeds = append(seeds, planTaskSeed{lane: "plan-comments", title: fmt.Sprintf("open %d", i), state: "backlog", created: now.Add(-time.Hour)})
	}
	ids := seedPlanTasks(t, ctx, s, seeds)

	// Map one YouTrack project so bindings naming it disagree with a task
	// whose hk project is empty. Seed production-like binding and intent counts.
	if err := s.PutYouTrackProject(ctx, YouTrackProject{HKProject: "other", ProjectID: "0-plan", ShortName: "PL"}); err != nil {
		t.Fatal(err)
	}
	const bindings = 2000
	const batch = 500
	const bindRow = `(?,?,?,?,'plan',?)`
	for start := 0; start < bindings; start += batch {
		end := min(start+batch, bindings)
		var args []any
		for i := start; i < end; i++ {
			taskID := ids[i]
			args = append(args, taskID, "plan-tenant", fmt.Sprintf("plan-issue-%d", taskID), "0-plan", now.Add(-time.Hour))
		}
		if _, err := s.db().Exec(ctx, `INSERT INTO yt_task_bindings(task_id,tenant,issue_id,project_id,bound_by,bound_at) VALUES `+
			strings.TrimSuffix(strings.Repeat(bindRow+",", end-start), ","), args...); err != nil {
			t.Fatal(err)
		}
	}
	const intents = 500
	for start := 0; start < intents; start += batch {
		end := min(start+batch, intents)
		var args []any
		for i := start; i < end; i++ {
			args = append(args, ids[terminal+i], "plan-tenant", now.Add(-20*time.Minute))
		}
		if _, err := s.db().Exec(ctx, `INSERT INTO yt_issue_intents(task_id,tenant,recorded_at) VALUES `+
			strings.TrimSuffix(strings.Repeat(`(?,?,?),`, end-start), ","), args...); err != nil {
			t.Fatal(err)
		}
	}
	analyze, err := s.db().Query(ctx, `ANALYZE TABLE tasks, yt_task_bindings, yt_issue_intents, youtrack_projects`)
	if err != nil {
		t.Fatal(err)
	}
	analyze.Close()

	query := mysqlPlaceholders(laneCheckCommentsBlockedSQL)
	allowed := map[string]map[string]bool{
		"t": {"tasks_state_id": true},
		"b": {"PRIMARY": true},
	}
	assertNoFullScan(t, ctx, s, "comments_blocked", query, allowed, 2, LaneDiscussion, now.Add(-laneCheckCommentsBlockedAge))
}
