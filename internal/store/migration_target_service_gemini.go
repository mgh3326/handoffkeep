package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

const targetServiceGeminiMigrationID = "20261217-target-service-gemini"

// The two CHECKs of 20261216-target-service with 'gemini' added to the labels;
// every other term is unchanged.
const (
	tasksTargetServiceGeminiCheck = `CONSTRAINT tasks_target_service_check CHECK (
		target_service IS NULL OR (
			target_service IN ('dots','duet','muse','pickle','gemini')
			AND source IS NOT NULL AND source = 'dots'
			AND source_ref IS NOT NULL AND source_ref LIKE 'hk-%'
			AND lane = CASE WHEN target_service = 'dots' THEN 'dots' ELSE 'service-requests' END
		)
	)`
	taskOrdersTargetServiceGeminiCheck = `CONSTRAINT task_orders_target_service_check CHECK (
		target_service IS NULL OR target_service IN ('dots','duet','muse','pickle','gemini')
	)`
)

// A new MCP service needs its label in both target_service CHECKs. Expand-only:
// the checks only widen, and the previous release never writes 'gemini'.
//
// Locks: PostgreSQL takes ACCESS EXCLUSIVE on tasks and task_orders and scans
// tasks (about 9k rows) to validate the new CHECK. MySQL copies the table
// (tasks is about 7.5 MB, a few seconds of blocked writes). A MySQL ALTER swaps
// one table's CHECK atomically and commits by itself, so each step is skipped
// once its CHECK already lists 'gemini'.
func init() {
	registerMigration(migration{
		ID:    targetServiceGeminiMigrationID,
		After: []string{targetServiceMigrationID},
		Apply: func(ctx context.Context, tx pgx.Tx) error {
			return execAll(ctx, tx, []string{
				`ALTER TABLE tasks DROP CONSTRAINT tasks_target_service_check, ADD ` + tasksTargetServiceGeminiCheck,
				`ALTER TABLE task_orders DROP CONSTRAINT task_orders_target_service_check, ADD ` + taskOrdersTargetServiceGeminiCheck,
			})
		},
	})
	registerMySQLMigration(mysqlMigration{
		id:    targetServiceGeminiMigrationID,
		after: []string{targetServiceMigrationID},
		steps: []string{
			mysqlUnlessCheckLists("tasks_target_service_check", "gemini",
				`ALTER TABLE tasks DROP CHECK tasks_target_service_check, ADD `+tasksTargetServiceGeminiCheck),
			mysqlUnlessCheckLists("task_orders_target_service_check", "gemini",
				`ALTER TABLE task_orders DROP CHECK task_orders_target_service_check, ADD `+taskOrdersTargetServiceGeminiCheck),
		},
	})
}
