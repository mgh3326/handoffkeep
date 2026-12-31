package store

// The MySQL twin of 20261231-playroom-notes. Both statements create new
// tables, so InnoDB takes metadata locks on those tables only and no existing
// table or row changes. CREATE TABLE IF NOT EXISTS is safe to run again.
func init() {
	registerMySQLMigration(mysqlMigration{id: playroomNotesMigrationID, steps: []string{
		`CREATE TABLE IF NOT EXISTS playroom_notes (
 note_id VARCHAR(64) NOT NULL PRIMARY KEY,
 task_id BIGINT NULL,
 page_sha256 VARCHAR(64) NOT NULL,
 comment_id BIGINT NULL,
 outcome VARCHAR(32) NOT NULL,
 noted_at DATETIME(6) NOT NULL,
 fetched_at DATETIME(6) NOT NULL,
 notified_at DATETIME(6) NULL,
 UNIQUE KEY playroom_notes_comment (comment_id),
 KEY playroom_notes_notice (outcome, notified_at, task_id)
)` + mysqlTableOptions,
		`CREATE TABLE IF NOT EXISTS playroom_cursor (
 origin VARCHAR(512) NOT NULL PRIMARY KEY,
 cursor_value VARCHAR(64) NOT NULL,
 updated_at DATETIME(6) NOT NULL
)` + mysqlTableOptions,
	}})
}
