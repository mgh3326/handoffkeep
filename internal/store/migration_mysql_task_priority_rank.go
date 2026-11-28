package store

// 20261129-task-priority-rank is the MySQL side of the task list order
// priority 1, 2, 3, 4, ..., then 0 last (hk 7170); the PostgreSQL side is in
// migration_task_priority_rank.go. The keys are functional key parts, so no
// column is added and no table is rewritten. Each index is named for the list
// it serves, and each step runs only while its index is absent (mysqlIfNoIndex),
// so the migration is restartable. The tasks table is about 6k rows, so each
// build is short. The DESC indexes from earlier migrations stay.
func init() {
	registerMySQLMigration(mysqlMigration{id: "20261129-task-priority-rank", after: []string{"20261118-mysql-tasks"}, steps: []string{
		mysqlIfNoIndex("tasks", "tasks_priority_rank_order", `CREATE INDEX tasks_priority_rank_order ON tasks(((priority = 0)), priority, created_at, id)`),
		mysqlIfNoIndex("tasks", "tasks_lane_state_priority_rank", `CREATE INDEX tasks_lane_state_priority_rank ON tasks(lane, state, ((priority = 0)), priority, created_at, id)`),
		mysqlIfNoIndex("tasks", "tasks_parent_lane_state_priority_rank", `CREATE INDEX tasks_parent_lane_state_priority_rank ON tasks(parent_lane, state, ((priority = 0)), priority, created_at, id)`),
	}})
}
