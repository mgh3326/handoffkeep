package store

import (
	"context"

	"github.com/jackc/pgx/v5"
)

// The playroom notes register (hk 12130): one row for each unauthenticated
// review-page note fetched from playroom, and the read cursor per playroom
// origin. The note's text and full page id are in neither table; the text
// lives only in the task comment the note becomes, and the page only as its
// sha256. CREATE TABLE and its index take ACCESS EXCLUSIVE on the new table
// only, and no existing table or row changes.
const playroomNotesMigrationID = "20261231-playroom-notes"

func init() {
	registerMigration(migration{ID: playroomNotesMigrationID, Apply: func(ctx context.Context, tx pgx.Tx) error {
		return execAll(ctx, tx, []string{
			`CREATE TABLE IF NOT EXISTS playroom_notes (
 note_id TEXT PRIMARY KEY,
 task_id BIGINT,
 page_sha256 TEXT NOT NULL,
 comment_id BIGINT UNIQUE,
 outcome TEXT NOT NULL,
 noted_at TIMESTAMPTZ NOT NULL,
 fetched_at TIMESTAMPTZ NOT NULL,
 notified_at TIMESTAMPTZ)`,
			`CREATE INDEX IF NOT EXISTS playroom_notes_notice ON playroom_notes(outcome, notified_at, task_id)`,
			`CREATE TABLE IF NOT EXISTS playroom_cursor (
 origin TEXT PRIMARY KEY,
 cursor_value TEXT NOT NULL,
 updated_at TIMESTAMPTZ NOT NULL)`,
		})
	}})
}
