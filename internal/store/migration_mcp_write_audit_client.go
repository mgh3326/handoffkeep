package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// The MCP write audit gains the client label a chat client reports about
// itself (hk 8705). The label is the request's own User-Agent, not an
// authenticated identity, and nothing branches on it.
//
// Locks: the ALTER takes ACCESS EXCLUSIVE on mcp_write_audit for the length of
// the catalog change only; a constant default on a new column does not rewrite
// rows. The previous release never names client and keeps inserting rows,
// which the default fills (expand-only).
const mcpWriteAuditClientMigrationID = "20261211-mcp-write-audit-client"

func init() {
	registerMigration(migration{ID: mcpWriteAuditClientMigrationID, After: []string{mcpWritesMigrationID}, Apply: func(ctx context.Context, tx pgx.Tx) error {
		return execAll(ctx, tx, []string{
			`ALTER TABLE mcp_write_audit ADD COLUMN IF NOT EXISTS client TEXT NOT NULL DEFAULT ''`,
		})
	}})
}
