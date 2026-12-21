package store

import (
	"context"
	"errors"
	"fmt"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/jackc/pgx/v5"
	"github.com/mgh3326/handoffkeep/internal/guard"
	"github.com/mgh3326/handoffkeep/internal/ytwrite"
)

// TaskCommentListMax bounds one page of comments.
const TaskCommentListMax = 500

// taskCommentInsertLock serializes comment inserts. A BIGSERIAL id is issued
// before commit, so two concurrent writers could otherwise commit ids 11 and
// 12 in the order 12, 11 and a reader holding "last read = 12" would never see
// 11. Holding this transaction lock across nextval and commit makes id order
// equal visibility order, which is what an after_id cursor needs.
const taskCommentInsertLock = 824180046

var (
	ErrTaskCommentEmpty      = errors.New("comment_empty")
	ErrTaskCommentTooLong    = errors.New("comment_too_long")
	ErrTaskCommentInvalid    = errors.New("invalid_comment")
	ErrDiscussionTurnContext = errors.New("invalid_context")
)

// TaskComment is one append-only note on a task. Comments are data only: they
// never change task state, priority, events, or lane events. A correction is a
// new comment. Author is always the authenticated client, never request data.
type TaskComment struct {
	ID        int64     `json:"id"`
	TaskID    int64     `json:"task_id"`
	Body      string    `json:"body"`
	Author    string    `json:"author"`
	CreatedAt time.Time `json:"created_at"`
}

const taskCommentColumns = `id,task_id,body,author,created_at`

// taskCommentMigrations are unconditional and idempotent. They deliberately
// do not claim a schema_version number: the table needs no gated DDL, and a
// number claimed here could collide with a gated migration developed in
// parallel and silently skip it.
var taskCommentMigrations = []string{
	`CREATE TABLE IF NOT EXISTS task_comments (id BIGSERIAL PRIMARY KEY, task_id BIGINT NOT NULL REFERENCES tasks(id), body TEXT NOT NULL, author TEXT NOT NULL, created_at TIMESTAMPTZ NOT NULL)`,
	`CREATE INDEX IF NOT EXISTS task_comments_task_id ON task_comments(task_id, id ASC)`,
	`CREATE OR REPLACE FUNCTION handoffkeep_task_comments_append_only() RETURNS trigger LANGUAGE plpgsql AS $$ BEGIN RAISE EXCEPTION 'task_comments is append-only'; RETURN NULL; END; $$`,
	`DO $$ BEGIN IF NOT EXISTS (SELECT 1 FROM pg_trigger WHERE tgname = 'task_comments_append_only' AND tgrelid = 'task_comments'::regclass) THEN CREATE TRIGGER task_comments_append_only BEFORE UPDATE OR DELETE OR TRUNCATE ON task_comments FOR EACH STATEMENT EXECUTE FUNCTION handoffkeep_task_comments_append_only(); END IF; END $$`,
}

func migrateTaskComments(ctx context.Context, tx pgx.Tx) error {
	return execAll(ctx, tx, taskCommentMigrations)
}

func scanTaskComment(row interface{ Scan(...any) error }, x *TaskComment) error {
	return row.Scan(&x.ID, &x.TaskID, &x.Body, &x.Author, &x.CreatedAt)
}

// CheckTaskCommentBody reports the specific reason a body is unacceptable
// so callers can answer empty and oversized bodies with distinct responses.
// The size is YouTrack's text bound (ytwrite.TextMaxChars, in characters).
func CheckTaskCommentBody(body string) error {
	if strings.TrimSpace(body) == "" {
		return ErrTaskCommentEmpty
	}
	if !ytwrite.WithinTextMax(body) {
		// The code stays comment_too_long; the message names the bound.
		return fmt.Errorf("%w: body is over %d characters (YouTrack's text bound)", ErrTaskCommentTooLong, ytwrite.TextMaxChars)
	}
	if !utf8.ValidString(body) || strings.ContainsRune(body, 0) {
		return ErrTaskCommentInvalid
	}
	return guard.Reject(body)
}

// CreateTaskComment appends one comment. The transaction writes task_comments
// (and, for a task in the YouTrack comment canary, its write-protocol op);
// tasks is read for existence and is never locked for update.
func (s *Store) CreateTaskComment(ctx context.Context, taskID int64, author, body string) (TaskComment, error) {
	x, err := s.CreateTaskCommentProjected(ctx, taskID, author, body)
	return x.TaskComment, err
}

// CreateTaskCommentProjected is CreateTaskComment answering with the
// comment's YouTrack projection too (REST and the CLI show it).
func (s *Store) CreateTaskCommentProjected(ctx context.Context, taskID int64, author, body string) (CreatedTaskComment, error) {
	if taskID < 1 || author == "" || !validText(author, 128) {
		return CreatedTaskComment{}, ErrTaskCommentInvalid
	}
	if err := CheckTaskCommentBody(body); err != nil {
		return CreatedTaskComment{}, err
	}
	if s.dialect == mysqlDialect {
		x, _, err := s.mysqlCreateComment(ctx, taskID, author, body, nil)
		return x, err
	}
	var out CreatedTaskComment
	err := s.retryTx(ctx, func() error {
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback(ctx)
		if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, taskCommentInsertLock); err != nil {
			return err
		}
		var x TaskComment
		err = scanTaskComment(tx.QueryRow(ctx, `INSERT INTO task_comments(task_id,body,author,created_at) SELECT $1,$2,$3,$4 WHERE EXISTS(SELECT 1 FROM tasks WHERE id=$1) RETURNING `+taskCommentColumns, taskID, body, author, time.Now().UTC()), &x)
		if errors.Is(err, ErrNoRows) {
			return ErrTaskNotFound
		}
		if err != nil {
			return err
		}
		op, enqueued, err := s.enqueueYTCommentTx(ctx, pgTransaction{tx}, x)
		if err != nil {
			return err
		}
		if err := tx.Commit(ctx); err != nil {
			return err
		}
		logYTCommentEnqueued(x, op, enqueued)
		projection := ytProjectionOf(op, enqueued)
		out = CreatedTaskComment{TaskComment: x, YouTrackProjection: &projection}
		return nil
	})
	return out, err
}

// CreateMCPTaskComment appends one comment written through MCP, with its audit
// row, in one transaction. A key this actor already used returns the comment
// that key made (replayed true) and writes nothing; the same key on another
// task is ErrIdempotencyKeyReused. The comment's author is w.Author.
func (s *Store) CreateMCPTaskComment(ctx context.Context, taskID int64, body string, w MCPWrite) (TaskComment, bool, error) {
	x, replayed, err := s.CreateMCPTaskCommentProjected(ctx, taskID, body, w)
	return x.TaskComment, replayed, err
}

// CreateMCPTaskCommentProjected is CreateMCPTaskComment answering with the
// comment's YouTrack projection too; a replay reports the projection of the
// original comment's op, which a replay never creates a second time.
func (s *Store) CreateMCPTaskCommentProjected(ctx context.Context, taskID int64, body string, w MCPWrite) (CreatedTaskComment, bool, error) {
	return s.createMCPTaskCommentProjected(ctx, taskID, body, w, false)
}

// CreateMCPDiscussionTurnComment writes a service comment only while its task
// remains open in the discussion lane. The task row is locked and rechecked
// in the comment transaction so a concurrent close cannot slip between the
// caller's initial read and this write.
func (s *Store) CreateMCPDiscussionTurnComment(ctx context.Context, taskID int64, body string, w MCPWrite) (TaskComment, error) {
	x, _, err := s.createMCPTaskCommentProjected(ctx, taskID, body, w, true)
	return x.TaskComment, err
}

func (s *Store) createMCPTaskCommentProjected(ctx context.Context, taskID int64, body string, w MCPWrite, discussionTurn bool) (CreatedTaskComment, bool, error) {
	if taskID < 1 || w.Tool == "" {
		return CreatedTaskComment{}, false, ErrTaskCommentInvalid
	}
	if err := w.validate(); err != nil {
		return CreatedTaskComment{}, false, err
	}
	if err := CheckTaskCommentBody(body); err != nil {
		return CreatedTaskComment{}, false, err
	}
	if s.dialect == mysqlDialect {
		if discussionTurn {
			return s.mysqlCreateComment(ctx, taskID, w.Author, body, &w, true)
		}
		return s.mysqlCreateComment(ctx, taskID, w.Author, body, &w)
	}
	var out CreatedTaskComment
	var outReplayed bool
	err := s.retryTx(ctx, func() error {
		tx, err := s.pool.Begin(ctx)
		if err != nil {
			return err
		}
		defer tx.Rollback(ctx)
		if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock($1)`, taskCommentInsertLock); err != nil {
			return err
		}
		if discussionTurn {
			var lane, state string
			err = tx.QueryRow(ctx, `SELECT lane,state FROM tasks WHERE id=$1 FOR UPDATE`, taskID).Scan(&lane, &state)
			if errors.Is(err, ErrNoRows) {
				return ErrDiscussionTurnContext
			}
			if err != nil {
				return err
			}
			if lane != LaneDiscussion || IsSettledState(state) {
				return ErrDiscussionTurnContext
			}
		}
		var x TaskComment
		rp, err := replayMCPWriteTx(ctx, tx, w, &x)
		if err != nil {
			return err
		}
		if rp {
			if x.TaskID != taskID {
				return ErrIdempotencyKeyReused
			}
			projection, err := ytCommentProjectionTx(ctx, pgTransaction{tx}, x.ID)
			if err != nil {
				return err
			}
			if err := tx.Commit(ctx); err != nil {
				return err
			}
			out = CreatedTaskComment{TaskComment: x, YouTrackProjection: &projection}
			outReplayed = true
			return nil
		}
		if discussionTurn {
			needsCopy, err := s.discussionTurnNeedsUnavailableYTCommentCopyTx(ctx, pgTransaction{tx}, taskID)
			if err != nil {
				return err
			}
			if needsCopy {
				return fmt.Errorf("%w: discussion_turn is unavailable while YouTrack comment authority applies to this task (hk 9581)", ErrDiscussionTurnContext)
			}
		}
		now := time.Now().UTC()
		err = scanTaskComment(tx.QueryRow(ctx, `INSERT INTO task_comments(task_id,body,author,created_at,source_ref) SELECT $1,$2,$3,$4,$5 WHERE EXISTS(SELECT 1 FROM tasks WHERE id=$1) RETURNING `+taskCommentColumns, taskID, body, w.Author, now, w.Key), &x)
		if errors.Is(err, ErrNoRows) {
			if discussionTurn {
				return ErrDiscussionTurnContext
			}
			return ErrTaskNotFound
		}
		if err != nil {
			return err
		}
		if err := insertMCPWriteAuditTx(ctx, tx, w, taskID, x, now); err != nil {
			return err
		}
		// An MCP service comment also queues its design-lane note in this transaction
		// (hk 6307). Only this non-replay branch queues it, so a replay adds none.
		if w.Service != "" {
			if err := queueDotsCommentNoteTx(ctx, pgTransaction{tx}, w.Service, x); err != nil {
				return err
			}
		}
		logOp, logEnqueued, err := s.enqueueYTCommentTx(ctx, pgTransaction{tx}, x)
		if err != nil {
			return err
		}
		projection := ytProjectionOf(logOp, logEnqueued)
		if err := tx.Commit(ctx); err != nil {
			return err
		}
		logYTCommentEnqueued(x, logOp, logEnqueued)
		out = CreatedTaskComment{TaskComment: x, YouTrackProjection: &projection}
		outReplayed = false
		return nil
	})
	return out, outReplayed, err
}

// ListTaskComments returns comments in id order after afterID. A missing task
// is ErrTaskNotFound so callers never confuse it with a task without comments.
func (s *Store) ListTaskComments(ctx context.Context, taskID, afterID int64, limit int) ([]TaskComment, error) {
	if taskID < 1 || afterID < 0 || limit < 1 || limit > TaskCommentListMax {
		return nil, ErrTaskCommentInvalid
	}
	var tx transaction
	var err error
	if s.dialect == mysqlDialect {
		tx, err = s.db().Begin(ctx)
	} else {
		var pgTx pgx.Tx
		pgTx, err = s.pool.BeginTx(ctx, pgx.TxOptions{AccessMode: pgx.ReadOnly})
		if err == nil {
			tx = pgTransaction{pgTx}
		}
	}
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	var exists bool
	if err = tx.QueryRow(ctx, s.q(`SELECT EXISTS(SELECT 1 FROM tasks WHERE id=$1)`, `SELECT EXISTS(SELECT 1 FROM tasks WHERE id=?)`), taskID).Scan(&exists); err != nil {
		return nil, err
	}
	if !exists {
		return nil, ErrTaskNotFound
	}
	rows, err := tx.Query(ctx, s.q(`SELECT `+taskCommentColumns+` FROM task_comments WHERE task_id=$1 AND id>$2 ORDER BY id ASC LIMIT $3`, `SELECT `+taskCommentColumns+` FROM task_comments WHERE task_id=? AND id>? ORDER BY id ASC LIMIT ?`), taskID, afterID, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []TaskComment{}
	for rows.Next() {
		var x TaskComment
		if err := scanTaskComment(rows, &x); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// DiscussionTurnInboxComment is one comment relevant to a service's turn
// inbox. DiscussionTurn is true only when mcp_write_audit proves that the
// discussion_turn tool wrote this exact comment.
type DiscussionTurnInboxComment struct {
	Comment        TaskComment
	DiscussionTurn bool
}

// DiscussionTurnInboxComments returns verified turn comments and the
// service's later comments in one statement snapshot, in task/comment order.
func (s *Store) DiscussionTurnInboxComments(ctx context.Context, service string) ([]DiscussionTurnInboxComment, error) {
	query := `SELECT c.id,c.task_id,c.body,c.author,c.created_at,` + discussionTurnCommentMatchSQL("c", false) + `
		FROM task_comments c JOIN tasks t ON t.id=c.task_id
		WHERE t.lane=$1 AND t.state NOT IN (` + settledStatesSQL + `)
		AND (` + discussionTurnCommentMatchSQL("c", false) + ` OR c.author=$2)
		ORDER BY c.task_id,c.id`
	mysqlMatch := discussionTurnCommentMatchSQL("c", true)
	mysqlQuery := `SELECT c.id,c.task_id,c.body,c.author,c.created_at,` + mysqlMatch + `
		FROM task_comments c JOIN tasks t ON t.id=c.task_id
		WHERE t.lane=? AND t.state NOT IN (` + settledStatesSQL + `)
		AND (` + mysqlMatch + ` OR c.author=?) ORDER BY c.task_id,c.id`
	rows, err := s.db().Query(ctx, s.q(query, mysqlQuery), LaneDiscussion, service)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var out []DiscussionTurnInboxComment
	for rows.Next() {
		var x DiscussionTurnInboxComment
		if err := rows.Scan(&x.Comment.ID, &x.Comment.TaskID, &x.Comment.Body, &x.Comment.Author, &x.Comment.CreatedAt, &x.DiscussionTurn); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}
