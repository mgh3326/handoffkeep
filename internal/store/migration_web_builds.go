package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// The register of web builds (hk 12134): one row for each uploaded version,
// kept after its page is taken down. CREATE TABLE and its index take ACCESS
// EXCLUSIVE on the new table only. The task_id foreign key takes SHARE ROW
// EXCLUSIVE on tasks until the migration commits: task reads go on, task writes
// wait. No existing table or row changes.
const webBuildsMigration = "20261231-web-builds"

func init() {
	registerMigration(migration{ID: webBuildsMigration, Apply: func(ctx context.Context, tx pgx.Tx) error {
		return execAll(ctx, tx, []string{
			`CREATE TABLE IF NOT EXISTS web_builds (
 id BIGSERIAL PRIMARY KEY,
 game TEXT NOT NULL, name TEXT NOT NULL, version TEXT NOT NULL, kind TEXT NOT NULL,
 repo TEXT NOT NULL, commit_sha TEXT NOT NULL,
 task_id BIGINT NOT NULL REFERENCES tasks(id),
 host TEXT NOT NULL, address TEXT,
 sha256 TEXT, size_bytes BIGINT,
 created_at TIMESTAMPTZ NOT NULL, expires_at TIMESTAMPTZ,
 state TEXT NOT NULL, state_changed_at TIMESTAMPTZ NOT NULL,
 changes TEXT NOT NULL,
 previous_id BIGINT REFERENCES web_builds(id),
 created_by TEXT NOT NULL, updated_by TEXT NOT NULL,
 UNIQUE(game, version))`,
			`CREATE INDEX IF NOT EXISTS web_builds_game_newest ON web_builds(game, id DESC)`,
		})
	}})
}
