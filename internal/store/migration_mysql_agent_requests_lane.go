package store

// 20261229-agent-requests-lane on MySQL, the twin of the PostgreSQL migration
// of the same ID; its comment states the rule and the locks. The UPDATE runs
// through mysqlSynced, so the moved rows reach the change feed.
func init() {
	registerMySQLMigration(mysqlMigration{
		id:    agentRequestsLaneMigrationID,
		after: []string{targetServiceGeminiMigrationID},
		steps: []string{
			mysqlUnlessCheckLists("tasks_target_service_check", LaneAgentRequests,
				`ALTER TABLE tasks DROP CHECK tasks_target_service_check, ADD `+tasksTargetServiceAgentRequestsCheck),
			mysqlSynced("tasks", agentRequestsLaneBackfill),
		},
	})
}
