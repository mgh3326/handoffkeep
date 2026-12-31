package store

// The MySQL twin of 20261231-playroom-notes-pending: three nullable columns on
// playroom_notes in one ALTER, which is atomic, so the guard on the first one
// makes it safe to run again. It takes a metadata lock on playroom_notes only
// and rewrites no row (ADD COLUMN is INSTANT).
func init() {
	registerMySQLMigration(mysqlMigration{id: playroomNotesPendingMigrationID, after: []string{playroomNotesMigrationID}, steps: []string{
		mysqlIfNoColumn("playroom_notes", "pending_note", `ALTER TABLE playroom_notes
 ADD COLUMN pending_note TEXT NULL,
 ADD COLUMN tried_at DATETIME(6) NULL,
 ADD COLUMN commented_at DATETIME(6) NULL`),
	}})
}
