package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

const agentRequestsLaneMigrationID = "20261229-agent-requests-lane"

// The tasks CHECK of 20261217-target-service-gemini with lane 'agent-requests'
// allowed beside the lane it already demands; every other term is unchanged.
const tasksTargetServiceAgentRequestsCheck = `CONSTRAINT tasks_target_service_check CHECK (
	target_service IS NULL OR (
		target_service IN ('dots','duet','muse','pickle','gemini')
		AND source IS NOT NULL AND source = 'dots'
		AND source_ref IS NOT NULL AND source_ref LIKE 'hk-%'
		AND (lane = 'agent-requests' OR lane = CASE WHEN target_service = 'dots' THEN 'dots' ELSE 'service-requests' END)
	)
)`

// agentRequestsLaneBackfill moves the old requests into the one lane and names
// dots on those that relied on their lane for it. A request with no target in
// any other lane was moved by hand and is left as it is. updated_at is not
// written: an agent STARTs a request with the updated_at it read before. No
// task event is recorded. A second run matches no row.
const agentRequestsLaneBackfill = `UPDATE tasks SET lane='agent-requests', target_service=COALESCE(target_service,'dots')
	WHERE source='dots' AND source_ref LIKE 'hk-%'
	AND (lane='dots' OR (lane='service-requests' AND target_service IS NOT NULL))`

// One lane holds every request and target_service alone says whose it is
// (hk 11631, operator decision 657). Expand-only: the CHECK only widens, so the
// previous release keeps writing lanes 'dots' and 'service-requests', and it
// reads the moved rows by their target.
//
// Locks: PostgreSQL takes ACCESS EXCLUSIVE on tasks, scans it (about 9k rows)
// to validate the CHECK and updates about 600 rows before the commit, so the
// previous release's reads and writes of tasks wait for that long (expected
// under a second). MySQL copies the table for the CHECK (about 7.5 MB, a few
// seconds of blocked writes), then updates the rows in one transaction. Each
// MySQL step is safe to run again: the ALTER is skipped once the CHECK lists
// 'agent-requests' and the UPDATE then matches no row.
func init() {
	registerMigration(migration{
		ID:    agentRequestsLaneMigrationID,
		After: []string{targetServiceGeminiMigrationID},
		Apply: func(ctx context.Context, tx pgx.Tx) error {
			return execAll(ctx, tx, []string{
				`ALTER TABLE tasks DROP CONSTRAINT tasks_target_service_check, ADD ` + tasksTargetServiceAgentRequestsCheck,
				agentRequestsLaneBackfill,
			})
		},
	})
}
