package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// Waiting playroom notes (hk 12195): a note whose comment is refused for now
// keeps what its comment is rendered from in pending_note until it is
// commented or given up. tried_at orders the retries; commented_at is when a
// note that waited became a comment, which the lane notice counts from. All
// three are nullable without a default, so the previous release keeps writing
// its rows. ADD COLUMN takes ACCESS EXCLUSIVE on playroom_notes only, for a
// catalog change with no rewrite. No index: playroom_notes_notice already
// leads with outcome, and few rows wait.
const playroomNotesPendingMigrationID = "20261231-playroom-notes-pending"

func init() {
	registerMigration(migration{ID: playroomNotesPendingMigrationID, After: []string{playroomNotesMigrationID}, Apply: func(ctx context.Context, tx pgx.Tx) error {
		return execAll(ctx, tx, []string{
			`ALTER TABLE playroom_notes
 ADD COLUMN IF NOT EXISTS pending_note TEXT,
 ADD COLUMN IF NOT EXISTS tried_at TIMESTAMPTZ,
 ADD COLUMN IF NOT EXISTS commented_at TIMESTAMPTZ`,
		})
	}})
}
