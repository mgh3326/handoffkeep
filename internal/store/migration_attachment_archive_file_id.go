package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

const attachmentArchiveFileIDMigrationID = "20261230-attachment-archive-file-id"

func init() {
	registerMigration(migration{ID: attachmentArchiveFileIDMigrationID, Apply: applyAttachmentArchiveFileIDMigration})
}

// applyAttachmentArchiveFileIDMigration adds the Drive file id of an
// attachment's archived copy, so an archived file can be opened in Google Drive
// from any host (hk 11935).
//
// It is expand-only: one nullable column, so the previous release keeps
// inserting and reading attachments without naming it.
//
// Lock: ADD COLUMN takes ACCESS EXCLUSIVE on attachments until the migrating
// transaction commits. A nullable column without a default rewrites no row, so
// the pause is a catalog update.
func applyAttachmentArchiveFileIDMigration(ctx context.Context, tx pgx.Tx) error {
	return execAll(ctx, tx, []string{`ALTER TABLE attachments ADD COLUMN IF NOT EXISTS archive_file_id TEXT`})
}
