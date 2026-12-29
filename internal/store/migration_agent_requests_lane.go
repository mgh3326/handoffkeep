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

// agentRequestsLaneMove moves the old requests that name their agent into the
// one lane. A request with no target is not written: the previous release
// compares a retry with its stored target, and reads it as dots' only in lane
// dots. updated_at is not written: an agent STARTs a request with the
// updated_at it read before. No task event is recorded. A second run matches no
// row.
const agentRequestsLaneMove = `UPDATE tasks SET lane='agent-requests'
	WHERE source='dots' AND source_ref LIKE 'hk-%' AND target_service IS NOT NULL
	AND lane IN ('dots','service-requests')`

// One lane holds every request that names its agent, and target_service says
// whose it is (hk 11631, operator decision 657). Requests with no target stay in
// lane dots until hk 11632. Expand-only: the CHECK only widens, so the previous
// release keeps writing lanes 'dots' and 'service-requests', and it reads the
// moved rows by their target (DotsInbox). It also reads the lane in
// queueDotsCommentNoteTx, which is quiet for lane 'dots': while the previous
// release serves (overlap or rollback), a service's comment on a moved request
// to dots sends its owner lane one dots_note that it did not send before.
//
// Locks: PostgreSQL takes ACCESS EXCLUSIVE on tasks, scans it (about 9k rows)
// to validate the CHECK and moves about 270 rows before the commit, so the
// previous release's reads and writes of tasks wait for that long (expected
// under a second). MySQL copies the table for the CHECK (about 7.5 MB, a few
// seconds of blocked writes), then moves the rows in one transaction. Each
// MySQL step is safe to run again: the ALTER is skipped once the CHECK lists
// 'agent-requests' and the UPDATE then matches no row.
func init() {
	registerMigration(migration{
		ID:    agentRequestsLaneMigrationID,
		After: []string{targetServiceGeminiMigrationID},
		Apply: func(ctx context.Context, tx pgx.Tx) error {
			return execAll(ctx, tx, []string{
				`ALTER TABLE tasks DROP CONSTRAINT tasks_target_service_check, ADD ` + tasksTargetServiceAgentRequestsCheck,
				agentRequestsLaneMove,
			})
		},
	})
}
