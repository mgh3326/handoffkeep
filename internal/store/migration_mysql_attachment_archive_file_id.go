package store

// The MySQL twin of 20261230-attachment-archive-file-id: the Drive file id of
// an attachment's archived copy (hk 11935).
//
// Expand-only: one nullable column, so the previous release keeps inserting and
// reading attachments without naming it. The guard makes the step safe to run
// again. Lock: ADD COLUMN takes an exclusive metadata lock on attachments for
// the change; a nullable column is added without rewriting rows.
func init() {
	registerMySQLMigration(mysqlMigration{id: attachmentArchiveFileIDMigrationID, after: []string{"20261118-mysql-relay-jobs"}, steps: []string{
		mysqlIfNoColumn("attachments", "archive_file_id", `ALTER TABLE attachments ADD COLUMN archive_file_id VARCHAR(100) NULL`),
	}})
}
