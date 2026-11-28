package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// 20261129-task-priority-rank adds tasks.priority_rank, a stored generated
// column that orders the task lists priority 1, 2, 3, 4, ..., then 0 last
// (hk 7170; operator decision A472), and indexes it for each list shape.
// priority_rank is 2147483648 for priority 0, which no int priority reaches,
// and priority otherwise. Lists order by priority_rank, created_at, id. The
// DESC indexes from 20261121-task-priority-order and the lane/state indexes in
// store.go stay: an earlier release still runs its DESC queries on them.
//
// The column is an additive, expand-only change. Earlier releases write tasks
// with explicit column lists, so they never write priority_rank, and reads of
// their own columns are unchanged. ADD COLUMN ... STORED rewrites tasks under
// ACCESS EXCLUSIVE for the rewrite, which is brief on a table of about 6k rows;
// each index build takes SHARE on tasks for its scan.
func init() {
	registerMigration(migration{ID: "20261129-task-priority-rank", Apply: func(ctx context.Context, tx pgx.Tx) error {
		return execAll(ctx, tx, []string{
			`ALTER TABLE tasks ADD COLUMN IF NOT EXISTS priority_rank BIGINT GENERATED ALWAYS AS (CASE WHEN priority = 0 THEN 2147483648 ELSE priority END) STORED`,
			`CREATE INDEX IF NOT EXISTS tasks_priority_rank_order ON tasks(priority_rank, created_at, id)`,
			`CREATE INDEX IF NOT EXISTS tasks_lane_state_priority_rank ON tasks(lane, state, priority_rank, created_at, id)`,
			`CREATE INDEX IF NOT EXISTS tasks_parent_lane_state_priority_rank ON tasks(parent_lane, state, priority_rank, created_at, id)`,
		})
	}})
}
