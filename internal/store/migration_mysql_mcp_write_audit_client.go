package store

// mcp_write_audit.client on MySQL (hk 8705), the twin of
// 20261211-mcp-write-audit-client. It runs after the relay-jobs migration,
// which creates the audit table. The step is catalog-guarded, so a restarted
// run skips what is there.
//
// Locks: ALTER TABLE mcp_write_audit takes a metadata lock on the table while
// it runs. The column is NOT NULL with a default, so the previous release,
// which never names it, keeps inserting and updating rows unchanged
// (expand-only).
func init() {
	registerMySQLMigration(mysqlMigration{
		id:    "20261211-mcp-write-audit-client",
		after: []string{"20261118-mysql-relay-jobs"},
		steps: []string{
			mysqlIfNoColumn("mcp_write_audit", "client", `ALTER TABLE mcp_write_audit ADD COLUMN client VARCHAR(64) NOT NULL DEFAULT ''`),
		},
	})
}
