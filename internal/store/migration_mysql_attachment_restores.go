package store

// The hold column needs an ALTER metadata lock. Creating the queue locks
// its new name and takes a metadata lock on the referenced attachments.
func init() {
	registerMySQLMigration(mysqlMigration{id: attachmentRestoresID, steps: []string{
		mysqlIfNoColumn("attachments", "hot_until", `ALTER TABLE attachments ADD COLUMN hot_until DATETIME(6) NULL`),
		`CREATE TABLE IF NOT EXISTS attachment_restores (
 sha256 CHAR(64) PRIMARY KEY, state VARCHAR(16) NOT NULL, requested_by LONGTEXT NOT NULL,
 requested_at DATETIME(6) NOT NULL, attempts INT NOT NULL, lease_nonce VARCHAR(64) NOT NULL,
 lease_until DATETIME(6) NULL, reason VARCHAR(64) NOT NULL, updated_at DATETIME(6) NOT NULL,
 finished_at DATETIME(6) NULL, CONSTRAINT attachment_restores_attachment_fk FOREIGN KEY(sha256) REFERENCES attachments(sha256) ON DELETE RESTRICT)` + mysqlTableOptions,
	}})
}
