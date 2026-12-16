package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

const targetServiceMigrationID = "20261216-target-service"

const (
	tasksTargetServiceCheck = `CONSTRAINT tasks_target_service_check CHECK (
		target_service IS NULL OR (
			target_service IN ('dots','duet','muse','pickle')
			AND source IS NOT NULL AND source = 'dots'
			AND source_ref IS NOT NULL AND source_ref LIKE 'hk-%'
			AND lane = CASE WHEN target_service = 'dots' THEN 'dots' ELSE 'service-requests' END
		)
	)`
	taskOrdersTargetServiceCheck = `CONSTRAINT task_orders_target_service_check CHECK (
		target_service IS NULL OR target_service IN ('dots','duet','muse','pickle')
	)`
)

// Nullable targets preserve previous-release writes. PostgreSQL ADD COLUMN is
// metadata-only; ADD CHECK scans tasks under ACCESS EXCLUSIVE (about 9k rows,
// expected sub-second). MySQL's ADD CHECK copies the table (about 7.5 MB,
// expected a few seconds of blocked writes).
func init() {
	registerMigration(migration{
		ID:    targetServiceMigrationID,
		After: []string{taskOrdersMigrationID},
		Apply: func(ctx context.Context, tx pgx.Tx) error {
			return execAll(ctx, tx, []string{
				`ALTER TABLE tasks ADD COLUMN target_service TEXT, ADD ` + tasksTargetServiceCheck,
				`ALTER TABLE task_orders ADD COLUMN target_service TEXT, ADD ` + taskOrdersTargetServiceCheck,
			})
		},
	})
	registerMySQLMigration(mysqlMigration{
		id:    targetServiceMigrationID,
		after: []string{taskOrdersMigrationID},
		steps: []string{
			mysqlIfNoColumn("tasks", "target_service", `ALTER TABLE tasks
				ADD COLUMN target_service VARCHAR(16) COLLATE utf8mb4_0900_bin, ADD `+tasksTargetServiceCheck),
			mysqlIfNoColumn("task_orders", "target_service", `ALTER TABLE task_orders
				ADD COLUMN target_service VARCHAR(16) COLLATE utf8mb4_0900_bin, ADD `+taskOrdersTargetServiceCheck),
		},
	})
}
