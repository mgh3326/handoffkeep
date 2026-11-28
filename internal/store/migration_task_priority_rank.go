package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// 20261129-task-priority-rank indexes the task list order priority 1, 2, 3, 4,
// ..., then 0 last (hk 7170; operator decision A472). The lists order by
// (priority = 0), priority, created_at, id, which the DESC indexes from
// 20261121-task-priority-order and the lane/state indexes in store.go cannot
// serve, so the new order needs its own keys. The old indexes stay: an
// earlier release still runs its DESC queries on them.
//
// The keys are expression indexes on tasks, not a generated column, so no
// table is rewritten and no column is added. Each is built by one CREATE INDEX
// that takes SHARE on tasks for its scan (about 6k rows), the same lock as
// 20261121-task-priority-order. Nothing is dropped and no data changes.
func init() {
	registerMigration(migration{ID: "20261129-task-priority-rank", Apply: func(ctx context.Context, tx pgx.Tx) error {
		return execAll(ctx, tx, []string{
			`CREATE INDEX IF NOT EXISTS tasks_priority_rank_order ON tasks((priority = 0), priority, created_at, id)`,
			`CREATE INDEX IF NOT EXISTS tasks_lane_state_priority_rank ON tasks(lane, state, (priority = 0), priority, created_at, id)`,
			`CREATE INDEX IF NOT EXISTS tasks_parent_lane_state_priority_rank ON tasks(parent_lane, state, (priority = 0), priority, created_at, id)`,
		})
	}})
}
