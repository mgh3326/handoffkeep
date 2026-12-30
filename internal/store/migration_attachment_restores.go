package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

const attachmentRestoresID = "20261230-attachment-restores"

// The queue tracks one fetch per blob. ADD COLUMN takes ACCESS EXCLUSIVE
// (metadata only). CREATE TABLE takes ACCESS EXCLUSIVE on the new table
// and SHARE ROW EXCLUSIVE on attachments for the foreign key.
func init() {
	registerMigration(migration{ID: attachmentRestoresID, Apply: func(ctx context.Context, tx pgx.Tx) error {
		return execAll(ctx, tx, []string{
			`ALTER TABLE attachments ADD COLUMN IF NOT EXISTS hot_until TIMESTAMPTZ`,
			`CREATE TABLE IF NOT EXISTS attachment_restores (
 sha256 TEXT PRIMARY KEY REFERENCES attachments(sha256) ON DELETE RESTRICT,
 state TEXT NOT NULL, requested_by TEXT NOT NULL, requested_at TIMESTAMPTZ NOT NULL,
 attempts INTEGER NOT NULL, lease_nonce TEXT NOT NULL, lease_until TIMESTAMPTZ,
 reason TEXT NOT NULL, updated_at TIMESTAMPTZ NOT NULL, finished_at TIMESTAMPTZ)`})
	}})
}
