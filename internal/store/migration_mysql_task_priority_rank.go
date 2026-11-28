package store

// 20261129-task-priority-rank is the MySQL side of the task list order
// priority 1, 2, 3, 4, ..., then 0 last (hk 7170); the PostgreSQL side is in
// migration_task_priority_rank.go and the column is described there. A
// functional key part on (priority = 0) was tried first and the MySQL plan did
// not use it for the unfiltered order (it filesorted, CI run 46189904689), so
// the order runs on a stored generated column that the indexes name directly.
// The column is added with a table copy (MySQL has no instant stored column);
// tasks is about 6k rows, so the copy is short. Each step runs only while its
// column or index is absent (mysqlIfNoColumn, mysqlIfNoIndex), so the migration
// is restartable. The DESC indexes from earlier migrations stay.
func init() {
	registerMySQLMigration(mysqlMigration{id: "20261129-task-priority-rank", after: []string{"20261118-mysql-tasks"}, steps: []string{
		mysqlIfNoColumn("tasks", "priority_rank", `ALTER TABLE tasks ADD COLUMN priority_rank BIGINT AS (CASE WHEN priority = 0 THEN 2147483648 ELSE priority END) STORED`),
		mysqlIfNoIndex("tasks", "tasks_priority_rank_order", `CREATE INDEX tasks_priority_rank_order ON tasks(priority_rank, created_at, id)`),
		mysqlIfNoIndex("tasks", "tasks_lane_state_priority_rank", `CREATE INDEX tasks_lane_state_priority_rank ON tasks(lane, state, priority_rank, created_at, id)`),
		mysqlIfNoIndex("tasks", "tasks_parent_lane_state_priority_rank", `CREATE INDEX tasks_parent_lane_state_priority_rank ON tasks(parent_lane, state, priority_rank, created_at, id)`),
	}})
}
