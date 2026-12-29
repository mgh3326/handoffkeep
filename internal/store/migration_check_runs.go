package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// Project check history and its optional reminder rule. CREATE takes ACCESS
// EXCLUSIVE on the new tables only. The project FKs take SHARE ROW EXCLUSIVE
// on task_projects while the empty tables are created.
const checkRunsMigration = "20261230-check-runs"

func init() {
	registerMigration(migration{ID: checkRunsMigration, Apply: func(ctx context.Context, tx pgx.Tx) error {
		return execAll(ctx, tx, []string{
			`CREATE TABLE IF NOT EXISTS check_runs (
 project TEXT NOT NULL REFERENCES task_projects(name),
 run_number BIGINT NOT NULL, started_at TEXT NOT NULL,
 content JSONB NOT NULL, updated_by TEXT NOT NULL, updated_at TIMESTAMPTZ NOT NULL,
 PRIMARY KEY(project,run_number), UNIQUE(project,started_at))`,
			`CREATE TABLE IF NOT EXISTS check_run_due (
 project TEXT PRIMARY KEY REFERENCES task_projects(name),
 due_merges BIGINT NOT NULL, due_hours BIGINT NOT NULL,
 notified_run BIGINT NOT NULL DEFAULT 0, updated_by TEXT NOT NULL)`,
		})
	}})
}
