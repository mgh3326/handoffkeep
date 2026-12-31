package store

// The MySQL twin of 20261231-web-builds. InnoDB takes metadata locks on the new
// table and on tasks, its foreign-key parent, for the CREATE: the statement
// waits for open transactions that used tasks, and new ones wait for it. The
// one step is restartable.
func init() {
	registerMySQLMigration(mysqlMigration{id: webBuildsMigration, after: []string{"20261118-mysql-tasks"}, steps: []string{
		`CREATE TABLE IF NOT EXISTS web_builds (
 id BIGINT NOT NULL AUTO_INCREMENT PRIMARY KEY,
 game VARCHAR(40) NOT NULL, name VARCHAR(60) NOT NULL, version VARCHAR(40) NOT NULL, kind VARCHAR(24) NOT NULL,
 repo VARCHAR(255) NOT NULL, commit_sha VARCHAR(64) NOT NULL,
 task_id BIGINT NOT NULL,
 host VARCHAR(16) NOT NULL, address VARCHAR(500),
 sha256 VARCHAR(64), size_bytes BIGINT,
 created_at DATETIME(6) NOT NULL, expires_at DATETIME(6),
 state VARCHAR(16) NOT NULL, state_changed_at DATETIME(6) NOT NULL,
 changes VARCHAR(200) NOT NULL,
 previous_id BIGINT,
 created_by LONGTEXT NOT NULL, updated_by LONGTEXT NOT NULL,
 UNIQUE KEY web_builds_game_version (game, version),
 KEY web_builds_game_newest (game, id DESC),
 FOREIGN KEY(task_id) REFERENCES tasks(id),
 FOREIGN KEY(previous_id) REFERENCES web_builds(id))` + mysqlTableOptions,
	}})
}
