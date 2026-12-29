package store

// InnoDB takes metadata locks on the new tables and their project parent.
// Each CREATE is restartable after a partial upgrade.
func init() {
	registerMySQLMigration(mysqlMigration{id: checkRunsMigration, after: []string{"20261118-mysql-tasks"}, steps: []string{
		`CREATE TABLE IF NOT EXISTS check_runs (
 project VARCHAR(128) NOT NULL, run_number BIGINT NOT NULL, started_at VARCHAR(40) NOT NULL,
 content JSON NOT NULL, updated_by LONGTEXT NOT NULL, updated_at DATETIME(6) NOT NULL,
 PRIMARY KEY(project,run_number), UNIQUE(project,started_at),
 FOREIGN KEY(project) REFERENCES task_projects(name))` + mysqlTableOptions,
		`CREATE TABLE IF NOT EXISTS check_run_due (
 project VARCHAR(128) PRIMARY KEY, due_merges BIGINT NOT NULL, due_hours BIGINT NOT NULL,
 notified_run BIGINT NOT NULL DEFAULT 0, updated_by LONGTEXT NOT NULL,
 FOREIGN KEY(project) REFERENCES task_projects(name))` + mysqlTableOptions,
	}})
}
