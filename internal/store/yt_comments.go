package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"slices"
	"strconv"
	"strings"
	"time"

	"github.com/mgh3326/handoffkeep/internal/guard"
	"github.com/mgh3326/handoffkeep/internal/ytwrite"
)

// Slice b1a (hk 3739) and comment mode on (hk 3810),
// docs/youtrack-write-protocol.md: a new hk comment on a task enrolled in the
// canary (mode canary) or bound to its issue (mode on) also gets a
// protocol-tracked copy on the task's YouTrack issue. PG stays canonical for
// comments; the comment row is written exactly as before, and its op, its
// ownership link and (for the first op) the task's map row are written in the
// same transaction. Nothing here calls YouTrack: the issue was verified at
// enrollment or binding, and the worker in serve sends the op
// (ytwrite.Protocol.Drive).

// YTCommentsMode gates the comment copy (HANDOFFKEEP_YT_COMMENTS_MODE).
type YTCommentsMode string

const (
	// YTCommentsOff writes no op row (the default).
	YTCommentsOff YTCommentsMode = "off"
	// YTCommentsCanary prepares one comment_append op for each new comment
	// on a task in yt_comment_canary, in the comment's own transaction.
	YTCommentsCanary YTCommentsMode = "canary"
	// YTCommentsOn prepares one comment_append op for each new comment on a
	// task with a consistent yt_task_bindings row.
	YTCommentsOn YTCommentsMode = "on"
)

// YTCommentPrincipal owns the comment-copy ops; their idempotency key is
// YTCommentKey(comment id), so one persisted comment has at most one op.
const YTCommentPrincipal = "hk:task-comments"

// ytCommentKeyPrefix is YTCommentKey without the comment id.
const ytCommentKeyPrefix = "task-comment:"

// YTCommentKey is the idempotency key of the op that copies one comment.
func YTCommentKey(commentID int64) string {
	return ytCommentKeyPrefix + strconv.FormatInt(commentID, 10)
}

// SetYTCommentsMode sets the gate for this process. serve calls it once at
// start, before any request.
func (s *Store) SetYTCommentsMode(m YTCommentsMode) { s.ytCommentsMode.Store(m) }

// ytCommentsModeNow is the gate; unset, and any value that is not canary or
// on, is off.
func (s *Store) ytCommentsModeNow() YTCommentsMode {
	switch m, _ := s.ytCommentsMode.Load().(YTCommentsMode); m {
	case YTCommentsCanary, YTCommentsOn:
		return m
	default:
		return YTCommentsOff
	}
}

// insertSystemTaskCommentTx adds an event comment without making comment
// delivery part of the event's success condition. The caller holds the
// comment insert lock before locking task rows; the savepoint contains a
// guard refusal or any write-protocol failure to this comment alone.
func (s *Store) insertSystemTaskCommentTx(ctx context.Context, tx transaction, taskID int64, source, eventKey, body string, createdAt time.Time) error {
	if err := CheckTaskCommentBody(body); err != nil {
		if _, ok := guard.SecretPattern(err); ok {
			return err
		}
		return err
	}
	key := systemTaskCommentKey(taskID, source, eventKey)
	sp, err := tx.Begin(ctx)
	if err != nil {
		return err
	}
	var c TaskComment
	var have bool
	if dialectFor(tx) == mysqlDialect {
		// A plain INSERT: a duplicate system_event_key is the only unique
		// conflict and means the comment is already here. A missing task
		// (foreign key) or a bad value must surface, not read as "present".
		_, err = sp.Exec(ctx, `INSERT INTO task_comments(task_id,body,author,created_at,system_event_key) VALUES(?,?,?,?,?)`,
			taskID, body, YTCommentPrincipal, createdAt.UTC(), key)
		switch {
		case errors.Is(err, errUniqueViolation):
			have, err = true, nil
		case err == nil:
			err = scanTaskComment(sp.QueryRow(ctx, `SELECT `+taskCommentColumns+` FROM task_comments WHERE task_id=? AND system_event_key=?`, taskID, key), &c)
		}
	} else {
		err = scanTaskComment(sp.QueryRow(ctx, `INSERT INTO task_comments(task_id,body,author,created_at,system_event_key) VALUES($1,$2,$3,$4,$5) ON CONFLICT (task_id,system_event_key) WHERE system_event_key IS NOT NULL DO NOTHING RETURNING `+taskCommentColumns, taskID, body, YTCommentPrincipal, createdAt.UTC(), key), &c)
		have = errors.Is(err, ErrNoRows)
		if have {
			err = nil
		}
	}
	if have {
		return sp.Commit(ctx)
	}
	if err == nil {
		var op ytwrite.Op
		var enqueued bool
		op, enqueued, err = s.enqueueYTCommentTx(ctx, sp, c)
		if err == nil {
			logYTCommentEnqueued(c, op, enqueued)
		}
	}
	if err != nil {
		// The savepoint's Rollback rolls back to it and releases it on both
		// dialects.
		return errors.Join(err, sp.Rollback(ctx))
	}
	return sp.Commit(ctx)
}

func systemTaskCommentKey(taskID int64, source, eventKey string) string {
	h := sha256.Sum256([]byte(fmt.Sprintf("%d\x00%s\x00%s", taskID, source, eventKey)))
	return "event:" + hex.EncodeToString(h[:])
}

func init() { registerYTKindGate(ytwrite.KindCommentAppend, ytCommentGateSQL) }

// ytCommentGateSQL is the comment_append gate (ytAdmitSQL): either the copy
// of an hk comment (ytCommentModeGateSQL, which never admits a document
// copy) or a document copy (ytDocCommentGateSQL).
func ytCommentGateSQL(s *Store) string {
	return `(` + ytCommentModeGateSQL(s) + `) OR (` + ytDocCommentGateSQL(s) + `)`
}

// ytCommentModeGateSQL admits o as an hk comment's copy: o's task is enrolled
// in the canary (mode canary) or bound (mode on, yt_task_bindings) with o's
// issue on o's tenant. Mode off admits nothing.
func ytCommentModeGateSQL(s *Store) string {
	switch s.ytCommentsModeNow() {
	case YTCommentsCanary:
		return `o.principal <> '` + ytDocCommentPrincipal + `' AND EXISTS (SELECT 1 FROM yt_comment_canary c
		WHERE o.entity_kind = 'task' AND ` + s.q(`c.task_id::text = o.entity_id`, `CAST(c.task_id AS CHAR) = o.entity_id`) + ` AND c.issue_id = o.yt_target_id AND c.tenant = o.tenant)`
	case YTCommentsOn:
		// An op with no target is a comment queued behind its task's
		// issue_create (hk 4263): lane order holds it until the create
		// resolves, and its claim fills the target from the create's binding
		// (claimYTCommentTargetTx) or rejects it.
		return `o.principal <> '` + ytDocCommentPrincipal + `' AND o.entity_kind = 'task' AND (EXISTS (SELECT 1 FROM yt_task_bindings b
		WHERE ` + s.q(`b.task_id::text = o.entity_id`, `CAST(b.task_id AS CHAR) = o.entity_id`) + ` AND b.issue_id = o.yt_target_id AND b.tenant = o.tenant)
		OR (o.principal = '` + YTCommentPrincipal + `' AND o.yt_target_id = ''))`
	default:
		return `FALSE`
	}
}

// enqueueYTCommentTx stores the op that copies comment c to YouTrack, inside
// the comment's transaction (after its insert, before its commit). It writes
// nothing when the gate is off. Mode on is enqueueYTCommentOnTx; what follows
// is mode canary, which writes nothing when the task is not enrolled. A
// comment PG accepts but the protocol cannot send (a body quoting the op
// marker, an author the provenance line cannot carry) and a task whose map row
// names another issue get a rejected op: the comment is untouched and nothing
// is ever sent. Any database error fails the whole comment.
//
// Locks, in this order after the comment insert lock and the comment's KEY
// SHARE on its task: the op's entity lane lock (lockYTEntity), then new rows
// of yt_write_ops, yt_comment_write_links and yt_entity_map (lockorder.go).
//
// A comment on a lane-discussion task is outside the YouTrack mirror. While
// comments are canonical in YouTrack (hk 4122), a comment that would
// end up only in PG is refused with ErrYTCommentUnsendable and the caller's
// transaction rolls back: a comment the protocol can never send, and a
// comment that gets no op or a born-rejected one (the mode is not on or
// canary, the task is not bound or enrolled, a source disagrees). One
// exception (hk 4263): in mode on, a task with no binding whose issue_create
// op is still pending gets a queued op behind that create
// (queueYTCommentTx). FOR SHARE on the comments row orders the comment
// against a switch (SetYTAuthority).
func (s *Store) enqueueYTCommentTx(ctx context.Context, tx transaction, c TaskComment) (ytwrite.Op, bool, error) {
	var lane string
	if err := tx.QueryRow(ctx, sqlFor(tx, `SELECT lane FROM tasks WHERE id=$1`, `SELECT lane FROM tasks WHERE id=?`), c.TaskID).Scan(&lane); err != nil {
		return ytwrite.Op{}, false, err
	}
	if lane == LaneDiscussion {
		return ytwrite.Op{}, false, nil
	}
	side, err := ytAuthorityShareTx(ctx, tx, YTAuthorityComments)
	if err != nil {
		return ytwrite.Op{}, false, err
	}
	if side != YTAuthorityYouTrack {
		return s.enqueueYTCommentModeTx(ctx, tx, c)
	}
	if cerr := ytwrite.CheckCommentContent(c.Author, c.Body); cerr != nil {
		project, err := taskProjectTx(ctx, tx, c.TaskID)
		if err != nil {
			return ytwrite.Op{}, false, err
		}
		return ytwrite.Op{}, false, ytCommentRefusedTx(c.TaskID, project, ytCauseBody, fmt.Sprintf("the body cannot be sent: %v", cerr))
	}
	op, enqueued, err := s.enqueueYTCommentModeTx(ctx, tx, c)
	if err == nil && !enqueued && s.ytCommentsModeNow() == YTCommentsOn {
		op, enqueued, err = queueYTCommentTx(ctx, tx, c)
	}
	switch {
	case err != nil:
		return op, enqueued, err
	case !enqueued:
		if s.ytCommentsModeNow() == YTCommentsOn {
			project, cause, reason, readErr := ytCommentRefusalTx(ctx, s, tx, c.TaskID)
			if readErr != nil {
				return ytwrite.Op{}, false, readErr
			}
			return ytwrite.Op{}, false, ytCommentRefusedTx(c.TaskID, project, cause, reason)
		}
		project, readErr := taskProjectTx(ctx, tx, c.TaskID)
		if readErr != nil {
			return ytwrite.Op{}, false, readErr
		}
		return ytwrite.Op{}, false, ytCommentRefusedTx(c.TaskID, project, "mode",
			fmt.Sprintf("comments mode %s has no YouTrack copy for task %d (not bound or enrolled, or a mapping disagrees)",
				s.ytCommentsModeNow(), c.TaskID))
	case op.State == ytwrite.StateRejected:
		project, readErr := taskProjectTx(ctx, tx, c.TaskID)
		if readErr != nil {
			return ytwrite.Op{}, false, readErr
		}
		return ytwrite.Op{}, false, ytCommentRefusedTx(c.TaskID, project, ytCauseRejected,
			fmt.Sprintf("its YouTrack copy would be rejected (%s)", op.Reason))
	}
	return op, enqueued, nil
}

// The two refusal causes that hold for a comment's whole life: its body cannot
// be sent, or its YouTrack copy is born rejected. Every other cause names a
// state that can change.
const (
	ytCauseBody     = "body"
	ytCauseRejected = "rejected"
)

// YTCommentRefusedError is ErrYTCommentUnsendable with its cause, the fixed
// token the ytwrite.comment_refused line logs. errors.Is matches the sentinel,
// and the text is the sentinel's followed by the reason.
type YTCommentRefusedError struct {
	Cause  string
	reason string
}

func (e *YTCommentRefusedError) Error() string {
	return ErrYTCommentUnsendable.Error() + ": " + e.reason
}

func (e *YTCommentRefusedError) Unwrap() error { return ErrYTCommentUnsendable }

// ytCommentRefusedTx logs one refused comment and returns the sentinel error
// the caller answers: the log line carries no body, only the fixed cause.
func ytCommentRefusedTx(taskID int64, project, cause, reason string) error {
	log.Printf("ytwrite.comment_refused task_id=%d project=%q cause=%s", taskID, project, cause)
	return &YTCommentRefusedError{Cause: cause, reason: reason}
}

// taskProjectTx reads a task's hk project ("" when it has none): a plain read
// under the lane lock the comment enqueue already holds.
func taskProjectTx(ctx context.Context, tx transaction, taskID int64) (string, error) {
	var project string
	if err := tx.QueryRow(ctx, sqlFor(tx, `SELECT coalesce(project,'') FROM tasks WHERE id=$1`, `SELECT coalesce(project,'') FROM tasks WHERE id=?`), taskID).Scan(&project); err != nil {
		return "", err
	}
	return project, nil
}

// ytCommentRefusalTx decides why a comment under comments authority youtrack
// in mode on has no YouTrack copy: the first matching row of the table in
// docs/youtrack-write-protocol.md decides, and project is the task's hk
// project for the log line. Every read is plain and runs under the task lane
// lock enqueueYTCommentTx already holds.
func ytCommentRefusalTx(ctx context.Context, s *Store, tx transaction, taskID int64) (project, cause, reason string, err error) {
	if project, err = taskProjectTx(ctx, tx, taskID); err != nil {
		return "", "", "", err
	}
	b, found, err := readYTBinding(ctx, tx, taskID)
	if err != nil {
		return "", "", "", err
	}
	if found {
		source, err := ytBindingDisagreement(ctx, tx, b)
		if err != nil {
			return "", "", "", err
		}
		switch source {
		case ytSourceProject:
			if project == "" {
				return project, "project_mismatch", `its YouTrack issue is in another YouTrack project; its hk project is empty; a retry does not help until the issue is moved`, nil
			}
			return project, "project_mismatch", fmt.Sprintf(`its YouTrack issue is in another YouTrack project than hk project %q; a retry does not help until the issue is moved`, project), nil
		case "":
		default:
			return project, "source_disagrees", fmt.Sprintf(`its YouTrack link disagrees with %s; a retry does not help until that is fixed`, source), nil
		}
	} else {
		action, err := ytBindingLatestActionTx(ctx, tx, taskID)
		if err != nil {
			return "", "", "", err
		}
		if action == ytBindingActionUnbound {
			return project, "unbound", `it was unbound from its YouTrack issue; a retry does not help until it is bound again`, nil
		}
		var state, opReason string
		err = tx.QueryRow(ctx, sqlFor(tx, `SELECT state, coalesce(reason,'') FROM yt_write_ops
			WHERE principal=$1 AND kind=$2 AND idem_key=$3 AND entity_kind='task' AND entity_id=$4 LIMIT 1`,
			`SELECT state, coalesce(reason,'') FROM yt_write_ops
			WHERE principal=? AND kind=? AND idem_key=? AND entity_kind='task' AND entity_id=? LIMIT 1`),
			YTIssuePrincipal, ytwrite.KindIssueCreate, ytwrite.IssueKey(taskID), strconv.FormatInt(taskID, 10)).Scan(&state, &opReason)
		switch {
		case err == nil && state == string(ytwrite.StateRejected):
			return project, "issue_refused", fmt.Sprintf(`its YouTrack issue was refused (%s); a retry does not help`, opReason), nil
		case err == nil && state == string(ytwrite.StateApplied):
			return project, "issue_not_linked", `its YouTrack issue was created but not linked; a retry does not help`, nil
		case err != nil && !errors.Is(err, ErrNoRows):
			return "", "", "", err
		}
		if errors.Is(err, ErrNoRows) {
			mapped := false
			if project != "" {
				_, mapped, err = readYTIssueProject(ctx, tx, project)
				if err != nil {
					return "", "", "", err
				}
				if !mapped {
					return project, "project_unmapped", fmt.Sprintf(`hk project %q has no YouTrack project; a retry does not help until it gets one`, project), nil
				}
			}
			var hasIntent bool
			if err = tx.QueryRow(ctx, sqlFor(tx, `SELECT EXISTS(SELECT 1 FROM yt_issue_intents WHERE task_id=$1)`,
				`SELECT EXISTS(SELECT 1 FROM yt_issue_intents WHERE task_id=?)`), taskID).Scan(&hasIntent); err != nil {
				return "", "", "", err
			}
			if hasIntent {
				if project == "" {
					_, mapped, err = s.ytIssueProject(ctx, tx, project)
					if err != nil {
						return "", "", "", err
					}
				}
				if mapped {
					return project, "issue_creating", `its YouTrack issue is about to be created; retry in a minute`, nil
				}
			}
		}
	}
	return project, "no_issue", `it has no YouTrack issue and none is being created; a retry does not help`, nil
}

// queueYTCommentTx is the comment copy of a task that has no binding yet
// because its issue is still being created (hk 4263): a task created a moment
// ago gets its binding only when its issue_create op applies. When the task
// has no binding and its issue_create op (YTIssuePrincipal, IssueKey) is
// prepared, dispatched or remote_unknown, it prepares the comment's
// comment_append op with the usual key and payload, on the create's tenant,
// with no target, and links it to the comment. The op is on the task's lane
// behind the create, so it is never claimed before the create resolves; its
// claim takes the target from the binding the create published
// (claimYTCommentTargetTx). A create that ends rejected, or applied without a
// binding (binding_conflict), publishes none, and the claim rejects the op
// (ytwrite.ReasonIssueNotBound) instead of dispatching it; so does a binding
// a local source disagrees with (ytwrite.ReasonAmbiguousIssue). The
// rejected-op alert reports both. No map anchor is written: the create's apply writes the task's map
// row. A task with a binding (a source disagreed) or with no pending create
// gets nothing (enqueued false).
//
// Only enqueueYTCommentTx calls it, under comments authority youtrack in mode
// on; under hk such a comment commits with no op and the catch-up copies it
// once the binding exists.
//
// Locks: the task's lane lock (already held from ytCommentOnOpTx; advisory
// locks are re-entrant), then plain reads of the binding and the create op,
// then new rows of yt_write_ops and yt_comment_write_links (lockorder.go).
// Apply takes the same lane lock before it publishes the binding, so either
// the binding is seen here or the create is still pending.
func queueYTCommentTx(ctx context.Context, tx transaction, c TaskComment) (ytwrite.Op, bool, error) {
	taskKey := strconv.FormatInt(c.TaskID, 10)
	if err := lockYTEntity(ctx, tx, "task", taskKey); err != nil {
		return ytwrite.Op{}, false, err
	}
	if _, found, err := readYTBinding(ctx, tx, c.TaskID); err != nil || found {
		return ytwrite.Op{}, false, err
	}
	createID, tenant, pending, err := pendingYTIssueCreateTx(ctx, tx, c.TaskID)
	if err != nil {
		return ytwrite.Op{}, false, err
	}
	if !pending {
		return ytwrite.Op{}, false, nil
	}
	n, err := ytwrite.CommentOp(ytwrite.CommentRequest{Principal: YTCommentPrincipal, Key: YTCommentKey(c.ID), Actor: c.Author, TaskID: c.TaskID, Tenant: tenant, Body: c.Body})
	if err != nil {
		return ytwrite.Op{}, false, err
	}
	now := c.CreatedAt.UTC()
	op, _, err := prepareYTOpTx(ctx, tx, now, n)
	if err != nil {
		return ytwrite.Op{}, false, err
	}
	if _, err := tx.Exec(ctx, sqlFor(tx, `INSERT INTO yt_comment_write_links(comment_id, op_id, created_at) VALUES ($1,$2,$3)`,
		`INSERT INTO yt_comment_write_links(comment_id, op_id, created_at) VALUES (?,?,?)`), c.ID, op.ID, now); err != nil {
		return ytwrite.Op{}, false, err
	}
	log.Printf("ytwrite.comment_queued op_id=%d task_id=%d comment_id=%d issue_op_id=%d", op.ID, c.TaskID, c.ID, createID)
	return op, true, nil
}

func pendingYTIssueCreateTx(ctx context.Context, tx transaction, taskID int64) (createID int64, tenant string, pending bool, err error) {
	taskKey := strconv.FormatInt(taskID, 10)
	err = tx.QueryRow(ctx, sqlFor(tx, `SELECT id, tenant FROM yt_write_ops WHERE principal=$1 AND kind=$2 AND idem_key=$3
		AND entity_kind='task' AND entity_id=$4 AND state IN ('prepared','dispatched','remote_unknown')`,
		`SELECT id, tenant FROM yt_write_ops WHERE principal=? AND kind=? AND idem_key=?
		AND entity_kind='task' AND entity_id=? AND state IN ('prepared','dispatched','remote_unknown')`),
		YTIssuePrincipal, ytwrite.KindIssueCreate, ytwrite.IssueKey(taskID), taskKey).Scan(&createID, &tenant)
	if errors.Is(err, ErrNoRows) {
		return 0, "", false, nil
	}
	if err != nil {
		return 0, "", false, err
	}
	if tenant == "" {
		return createID, "", false, nil
	}
	return createID, tenant, true, nil
}

// claimYTCommentTargetTx is the target of a queued comment op (no target,
// queueYTCommentTx) at its claim, in Claim's transaction under the task's
// lane lock: the issue of the task's binding published by the task's own
// issue_create op (origin op_applied, that op applied) on the op's tenant,
// and the payload hash that covers it. The binding is checked against every
// local source as a fresh comment's is (ytBindingDisagreement): a task moved
// to another project while its create was pending, for example, keeps a
// binding in the old project, and its comment must not go there.
//
// reject is the reason Claim rejects the op with, in the same transaction,
// instead of dispatching it: ytwrite.ReasonIssueNotBound when the task has no
// such binding (the create was rejected, or applied with binding_conflict),
// ytwrite.ReasonAmbiguousIssue when a source disagrees with it. The claim
// never holds the op for a later op on its lane (hk 4569): an ambiguous_issue
// op is copied again by RequeueYTMovedComments once the binding agrees, as a
// new op at the lane's tail (yt_comment_requeue.go). A targetless
// op is never dispatched, so it never reaches stale recovery or
// remote_unknown. Any other op is returned unchanged.
func claimYTCommentTargetTx(ctx context.Context, tx transaction, op ytwrite.Op) (target, sha, reject, detail string, err error) {
	if op.Kind != ytwrite.KindCommentAppend || op.Principal != YTCommentPrincipal || op.EntityKind != "task" || op.YTTargetID != "" {
		return op.YTTargetID, op.PayloadSHA, "", "", nil
	}
	const unbound = "the comment was queued behind the task's issue_create op, which published no binding"
	taskID, err := strconv.ParseInt(op.EntityID, 10, 64)
	if err != nil || taskID < 1 {
		return "", "", ytwrite.ReasonIssueNotBound, unbound, nil
	}
	b, found, err := readYTBinding(ctx, tx, taskID)
	if err != nil {
		return "", "", "", "", err
	}
	var createID int64
	if found {
		err = tx.QueryRow(ctx, sqlFor(tx, `SELECT id FROM yt_write_ops WHERE principal=$1 AND kind=$2 AND idem_key=$3 AND state='applied'`,
			`SELECT id FROM yt_write_ops WHERE principal=? AND kind=? AND idem_key=? AND state='applied'`),
			YTIssuePrincipal, ytwrite.KindIssueCreate, ytwrite.IssueKey(taskID)).Scan(&createID)
		if err != nil && !errors.Is(err, ErrNoRows) {
			return "", "", "", "", err
		}
	}
	if !found || b.Origin != YTBindingOpApplied || b.OpID == 0 || b.OpID != createID || b.Tenant != op.Tenant {
		log.Printf("ytwrite.comment_queued_unbound op_id=%d task_id=%d", op.ID, taskID)
		return "", "", ytwrite.ReasonIssueNotBound, unbound, nil
	}
	source, err := ytBindingDisagreement(ctx, tx, b)
	if err != nil {
		return "", "", "", "", err
	}
	if source != "" {
		log.Printf("ytwrite.comment_queued_ambiguous op_id=%d task_id=%d issue_id=%q source=%s", op.ID, taskID, b.IssueID, source)
		return "", "", ytwrite.ReasonAmbiguousIssue, "binding to " + b.IssueID + " disagrees with " + source, nil
	}
	var p ytwrite.CommentPayload
	if err := json.Unmarshal(op.Payload, &p); err != nil {
		return "", "", "", "", fmt.Errorf("payload of op %d: %w", op.ID, err)
	}
	n, err := ytwrite.CommentOp(ytwrite.CommentRequest{Principal: op.Principal, Key: op.Key, Actor: op.Actor, TaskID: taskID, YTIssueID: b.IssueID, Tenant: op.Tenant, Body: p.Body})
	if err != nil {
		return "", "", "", "", err
	}
	log.Printf("ytwrite.comment_queued_targeted op_id=%d task_id=%d issue_id=%q", op.ID, taskID, b.IssueID)
	return n.YTTargetID, n.PayloadSHA, "", "", nil
}

// enqueueYTCommentIfCanonicalTx is the YouTrack copy of a comment whose writer
// prepares no op while hk is canonical (ReplyDots): nothing under hk, today's
// behaviour; under youtrack, enqueueYTCommentTx, which refuses a comment that
// would stay only in PG.
func (s *Store) enqueueYTCommentIfCanonicalTx(ctx context.Context, tx transaction, c TaskComment) (ytwrite.Op, bool, error) {
	side, err := ytAuthorityShareTx(ctx, tx, YTAuthorityComments)
	if err != nil || side != YTAuthorityYouTrack {
		return ytwrite.Op{}, false, err
	}
	return s.enqueueYTCommentTx(ctx, tx, c)
}

// enqueueYTCommentModeTx is enqueueYTCommentTx by the comments mode alone.
func (s *Store) enqueueYTCommentModeTx(ctx context.Context, tx transaction, c TaskComment) (ytwrite.Op, bool, error) {
	switch s.ytCommentsModeNow() {
	case YTCommentsOn:
		return enqueueYTCommentOnTx(ctx, tx, c)
	case YTCommentsCanary:
	default:
		return ytwrite.Op{}, false, nil
	}
	var issueID, projectID, tenant string
	err := tx.QueryRow(ctx, sqlFor(tx, `SELECT issue_id, project_id, tenant FROM yt_comment_canary WHERE task_id=$1`, `SELECT issue_id, project_id, tenant FROM yt_comment_canary WHERE task_id=?`), c.TaskID).Scan(&issueID, &projectID, &tenant)
	if errors.Is(err, ErrNoRows) {
		return ytwrite.Op{}, false, nil
	}
	if err != nil {
		return ytwrite.Op{}, false, err
	}
	// The op is bound to the tenant the task is enrolled on now; a later
	// re-enrollment elsewhere never retargets it.
	req := ytwrite.CommentRequest{Principal: YTCommentPrincipal, Key: YTCommentKey(c.ID), Actor: c.Author, TaskID: c.TaskID, YTIssueID: issueID, Tenant: tenant, Body: c.Body}
	reason, detail := "", ""
	if cerr := ytwrite.CheckComment(req); cerr != nil {
		reason, detail = ytwrite.ReasonInvalidComment, cerr.Error()
	}
	n, err := ytwrite.CommentOp(req)
	if err != nil {
		return ytwrite.Op{}, false, err
	}
	now := c.CreatedAt.UTC()
	op, _, err := prepareYTOpTx(ctx, tx, now, n)
	if err != nil {
		return ytwrite.Op{}, false, err
	}
	if _, err := tx.Exec(ctx, sqlFor(tx, `INSERT INTO yt_comment_write_links(comment_id, op_id, created_at) VALUES ($1,$2,$3)`,
		`INSERT INTO yt_comment_write_links(comment_id, op_id, created_at) VALUES (?,?,?)`), c.ID, op.ID, now); err != nil {
		return ytwrite.Op{}, false, err
	}
	if reason == "" {
		// The first op of a task anchors its map row; every later op must
		// agree with it. ON CONFLICT without a target also covers the issue
		// being mapped to another task.
		taskKey := strconv.FormatInt(c.TaskID, 10)
		mapN, err := tx.Exec(ctx, sqlFor(tx, `INSERT INTO yt_entity_map(entity_kind, tenant, hk_key, yt_id, yt_parent_id, op_id, created_at)
			VALUES ('task',$1,$2,$3,$4,$5,$6) ON CONFLICT DO NOTHING`,
			`INSERT INTO yt_entity_map(entity_kind, tenant, hk_key, yt_id, yt_parent_id, op_id, created_at)
			VALUES ('task',?,?,?,?,?,?)`), tenant, taskKey, issueID, projectID, op.ID, now)
		// A duplicate on either unique key (hk_key or yt_id) is "no row
		// written", as PostgreSQL's ON CONFLICT DO NOTHING reports it; a
		// foreign-key or check error is not swallowed.
		if errors.Is(err, errUniqueViolation) {
			mapN, err = 0, nil
		}
		if err != nil {
			return ytwrite.Op{}, false, err
		}
		if mapN == 0 {
			var have string
			err := tx.QueryRow(ctx, sqlFor(tx, `SELECT yt_id FROM yt_entity_map WHERE entity_kind='task' AND hk_key=$1`, `SELECT yt_id FROM yt_entity_map WHERE entity_kind='task' AND hk_key=?`), taskKey).Scan(&have)
			switch {
			case errors.Is(err, ErrNoRows):
				reason, detail = ytwrite.ReasonAmbiguousIssue, "issue "+issueID+" is mapped to another task"
			case err != nil:
				return ytwrite.Op{}, false, err
			case have != issueID:
				reason, detail = ytwrite.ReasonAmbiguousIssue, "task is mapped to issue "+have+", canary names "+issueID
			}
		}
	}
	if reason != "" {
		if op, err = rejectYTOpTx(ctx, tx, now, op.ID, reason, detail); err != nil {
			return ytwrite.Op{}, false, err
		}
	}
	return op, true, nil
}

func logYTCommentEnqueued(c TaskComment, op ytwrite.Op, enqueued bool) {
	if !enqueued {
		return
	}
	log.Printf("ytwrite.comment_enqueued op_id=%d task_id=%d comment_id=%d state=%s reason=%q", op.ID, c.TaskID, c.ID, op.State, op.Reason)
}

// Projection statuses a comment answer reports.
const (
	// YTProjectionNone: no op (the mode is off or the task is not enrolled).
	YTProjectionNone = "none"
)

// YTProjection is what a comment answer says about the comment's YouTrack
// copy: the op that will make it and where it stands. Status is "none" (no
// op), or the op's ytwrite.Status: "pending" (prepared, dispatched or
// remote_unknown), "rejected" (Reason is the op's stable reason code, never
// its free-form error) or, on an MCP replay of a comment already copied,
// "applied". A fresh comment is never reported applied: the local commit is
// not a YouTrack write.
type YTProjection struct {
	Status string `json:"status"`
	OpID   int64  `json:"op_id,omitempty"`
	Reason string `json:"reason,omitempty"`
}

// ytProjectionOf is the projection of op (enqueued false: no op).
func ytProjectionOf(op ytwrite.Op, enqueued bool) YTProjection {
	if !enqueued {
		return YTProjection{Status: YTProjectionNone}
	}
	p := YTProjection{Status: string(ytwrite.StatusOf(op.State)), OpID: op.ID}
	if op.State == ytwrite.StateRejected {
		p.Reason = op.Reason
	}
	return p
}

// ytCommentProjectionTx reads the projection of an existing comment (an MCP
// replay).
func ytCommentProjectionTx(ctx context.Context, tx transaction, commentID int64) (YTProjection, error) {
	op, err := scanYTOp(tx.QueryRow(ctx, sqlFor(tx, `SELECT `+ytOpColumns+` FROM yt_write_ops
		WHERE id = (SELECT op_id FROM yt_comment_write_links WHERE comment_id=$1)`,
		`SELECT `+ytOpColumns+` FROM yt_write_ops
		WHERE id = (SELECT op_id FROM yt_comment_write_links WHERE comment_id=?)`), commentID))
	if errors.Is(err, ErrNoRows) {
		return ytProjectionOf(ytwrite.Op{}, false), nil
	}
	if err != nil {
		return YTProjection{}, err
	}
	return ytProjectionOf(op, true), nil
}

// CreatedTaskComment is the answer to a comment create (REST, CLI): the
// comment with its keys unchanged, plus its YouTrack projection.
type CreatedTaskComment struct {
	TaskComment
	YouTrackProjection *YTProjection `json:"youtrack_projection,omitempty"`
}

// YTCommentCanary is one task in the canary set with the issue it was bound
// to at enrollment: the tenant and the stable internal issue id (not the
// readable id, which changes when an issue moves project).
type YTCommentCanary struct {
	TaskID        int64     `json:"task_id"`
	Tenant        string    `json:"tenant"`
	IssueID       string    `json:"issue_id"`
	IssueReadable string    `json:"issue_readable"`
	ProjectID     string    `json:"project_id"`
	AddedBy       string    `json:"added_by"`
	AddedAt       time.Time `json:"added_at"`
}

// YTCanaryCandidate is what hk already keeps about a task's YouTrack issue,
// read in one statement for a canary enrollment.
type YTCanaryCandidate struct {
	TaskID int64
	// Project is the task's hk project ("" when it has none); ShortName and
	// ProjectID its exact youtrack_projects row ("" when unmapped: there is no
	// OTHER fallback here).
	Project   string
	ShortName string
	ProjectID string
	// MirrorIssueID and MirrorTenant are the old mirror's task_origins link.
	MirrorIssueID string
	MirrorTenant  string
	// MappedIssueID is the yt_entity_map task row.
	MappedIssueID string
}

// YTCanaryCandidate reads a task's mappings. A missing task is ErrTaskNotFound.
func (s *Store) YTCanaryCandidate(ctx context.Context, taskID int64) (YTCanaryCandidate, error) {
	return readYTCanaryCandidate(ctx, s.db(), taskID, "")
}

// ytRowQuerier is the driver-neutral single-row querier the yt helpers share.
type ytRowQuerier interface {
	QueryRow(ctx context.Context, sql string, args ...any) row
}

// readYTCanaryCandidate reads the mappings VerifyCanary checks. lock is ""
// or " FOR SHARE", applied to the youtrack_projects and task_origins rows.
func readYTCanaryCandidate(ctx context.Context, q ytRowQuerier, taskID int64, lock string) (YTCanaryCandidate, error) {
	c := YTCanaryCandidate{TaskID: taskID}
	optional := func(err error) error {
		if errors.Is(err, ErrNoRows) {
			return nil
		}
		return err
	}
	err := q.QueryRow(ctx, sqlFor(q, `SELECT coalesce(project,'') FROM tasks WHERE id=$1`, `SELECT coalesce(project,'') FROM tasks WHERE id=?`), taskID).Scan(&c.Project)
	if errors.Is(err, ErrNoRows) {
		return YTCanaryCandidate{}, ErrTaskNotFound
	}
	if err != nil {
		return YTCanaryCandidate{}, err
	}
	if c.Project != "" {
		err := q.QueryRow(ctx, `SELECT coalesce(short_name,''), coalesce(yt_project_id,'') FROM youtrack_projects WHERE hk_project=`+sqlFor(q, `$1`, `?`)+lock,
			c.Project).Scan(&c.ShortName, &c.ProjectID)
		if err := optional(err); err != nil {
			return YTCanaryCandidate{}, err
		}
	}
	err = q.QueryRow(ctx, `SELECT coalesce(external_id,''), coalesce(tenant,'') FROM task_origins WHERE task_id=`+sqlFor(q, `$1`, `?`)+` AND provider='youtrack'`+lock,
		taskID).Scan(&c.MirrorIssueID, &c.MirrorTenant)
	if err := optional(err); err != nil {
		return YTCanaryCandidate{}, err
	}
	err = q.QueryRow(ctx, sqlFor(q, `SELECT yt_id FROM yt_entity_map WHERE entity_kind='task' AND hk_key=$1`, `SELECT yt_id FROM yt_entity_map WHERE entity_kind='task' AND hk_key=?`), strconv.FormatInt(taskID, 10)).Scan(&c.MappedIssueID)
	if err := optional(err); err != nil {
		return YTCanaryCandidate{}, err
	}
	return c, nil
}

// ErrYTCanaryConflict is an enrollment that disagrees with a binding or map
// row already stored.
var ErrYTCanaryConflict = errors.New("yt_canary_conflict")

const ytCanaryColumns = `task_id, tenant, issue_id, issue_readable, project_id, added_by, added_at`

func scanYTCanary(row interface{ Scan(...any) error }, c *YTCommentCanary) error {
	err := row.Scan(&c.TaskID, &c.Tenant, &c.IssueID, &c.IssueReadable, &c.ProjectID, &c.AddedBy, &c.AddedAt)
	c.AddedAt = c.AddedAt.UTC()
	return err
}

// AddYTCommentCanary puts a verified binding in the canary set. verified is
// the candidate the binding was verified against (VerifyCanary): the
// transaction reads the task's mappings again and refuses with
// ErrYTCanaryConflict if any of them changed since. Adding the same binding
// again is a no-op; another binding for an enrolled task, an issue another
// task is enrolled with or mapped to, a task mapped to another issue, and a
// yt_task_bindings row that binds the task elsewhere or the issue to another
// task (mode on, hk 3810), is ErrYTCanaryConflict. Nothing else is written: an
// enrollment creates no op row.
//
// Locks, as AddYTTaskBinding takes them (lockorder.go): the issue ownership
// lock, FOR UPDATE on the task row (a project change or a first mirror link
// waits), the task's lane lock (the one Claim and the comment enqueue take,
// so the yt_entity_map row of the task and the claim's admission cannot
// change under it), then FOR SHARE on the task's youtrack_projects and
// task_origins rows, then the new canary row.
func (s *Store) AddYTCommentCanary(ctx context.Context, c YTCommentCanary, verified YTCanaryCandidate) (YTCommentCanary, error) {
	var out YTCommentCanary
	err := s.retryTx(ctx, func() error {
		var err error
		out, err = s.addYTCommentCanaryOnce(ctx, c, verified)
		return err
	})
	return out, err
}

// addYTCommentCanaryOnce is one attempt of AddYTCommentCanary's transaction.
func (s *Store) addYTCommentCanaryOnce(ctx context.Context, c YTCommentCanary, verified YTCanaryCandidate) (YTCommentCanary, error) {
	if c.TaskID < 1 || c.Tenant == "" || len(c.Tenant) > 255 || c.IssueID == "" || len(c.IssueID) > 64 ||
		len(c.IssueReadable) > 64 || len(c.ProjectID) > 64 || c.AddedBy == "" || !validText(c.AddedBy, 200) || verified.TaskID != c.TaskID {
		return YTCommentCanary{}, errors.New("invalid canary binding")
	}
	tx, release, err := s.begin(ctx)
	if err != nil {
		return YTCommentCanary{}, err
	}
	defer release()
	defer tx.Rollback(ctx)
	taskKey := strconv.FormatInt(c.TaskID, 10)
	if err := lockYTIssueOwnershipTx(ctx, s, tx, c.TaskID); err != nil {
		return YTCommentCanary{}, err
	}
	if err := lockYTEntity(ctx, tx, "task", taskKey); err != nil {
		return YTCommentCanary{}, err
	}
	current, err := readYTCanaryCandidate(ctx, tx, c.TaskID, " FOR SHARE")
	if err != nil {
		return YTCommentCanary{}, err
	}
	if current != verified {
		return YTCommentCanary{}, fmt.Errorf("%w: task %d's YouTrack mappings changed after verification (verified %+v, now %+v); verify again",
			ErrYTCanaryConflict, c.TaskID, verified, current)
	}
	var mapped bool
	if err := tx.QueryRow(ctx, sqlFor(tx, `SELECT EXISTS(SELECT 1 FROM yt_entity_map WHERE entity_kind='task'
		AND ((hk_key=$1 AND yt_id<>$2) OR (hk_key<>$1 AND (tenant=$3 OR tenant='') AND yt_id=$2)))`,
		`SELECT EXISTS(SELECT 1 FROM yt_entity_map WHERE entity_kind='task'
		AND ((hk_key=? AND yt_id<>?) OR (hk_key<>? AND (tenant=? OR tenant='') AND yt_id=?)))`),
		ytCanaryMapArgs(tx, taskKey, c)...).Scan(&mapped); err != nil {
		return YTCommentCanary{}, err
	}
	if mapped {
		return YTCommentCanary{}, fmt.Errorf("%w: yt_entity_map maps task %d or issue %s elsewhere", ErrYTCanaryConflict, c.TaskID, c.IssueID)
	}
	var bound bool
	if err := tx.QueryRow(ctx, sqlFor(tx, `SELECT EXISTS(SELECT 1 FROM yt_task_bindings
		WHERE (task_id=$1 AND (tenant<>$2 OR issue_id<>$3)) OR (task_id<>$1 AND tenant=$2 AND issue_id=$3))`,
		`SELECT EXISTS(SELECT 1 FROM yt_task_bindings
		WHERE (task_id=? AND (tenant<>? OR issue_id<>?)) OR (task_id<>? AND tenant=? AND issue_id=?))`),
		ytCanaryBoundArgs(tx, c)...).Scan(&bound); err != nil {
		return YTCommentCanary{}, err
	}
	if bound {
		return YTCommentCanary{}, fmt.Errorf("%w: yt_task_bindings binds task %d or issue %s elsewhere", ErrYTCanaryConflict, c.TaskID, c.IssueID)
	}
	pending, err := ytIssueOpPendingTx(ctx, tx, c.TaskID)
	if err != nil {
		return YTCommentCanary{}, err
	}
	if pending {
		return YTCommentCanary{}, fmt.Errorf("%w: task %d has an unresolved issue_create op (hk 3898)", ErrYTCanaryConflict, c.TaskID)
	}
	var got YTCommentCanary
	if dialectFor(tx) == mysqlDialect {
		var n int64
		n, err = tx.Exec(ctx, `INSERT INTO yt_comment_canary(`+ytCanaryColumns+`) VALUES (?,?,?,?,?,?,?)`,
			c.TaskID, c.Tenant, c.IssueID, c.IssueReadable, c.ProjectID, c.AddedBy, time.Now().UTC())
		// A duplicate (this task or the issue already enrolled) writes
		// nothing; the checks below read the row that holds the key.
		if errors.Is(err, errUniqueViolation) {
			n, err = 0, nil
		}
		if err == nil {
			err = scanYTCanary(tx.QueryRow(ctx, `SELECT `+ytCanaryColumns+` FROM yt_comment_canary WHERE task_id=?`, c.TaskID), &got)
			switch {
			case errors.Is(err, ErrNoRows) && n == 0:
				// The (tenant, issue_id) unique key is held by another task:
				// the ignore left nothing and this task has no canary row.
				return YTCommentCanary{}, fmt.Errorf("%w: task %d or issue %s is already enrolled with another binding", ErrYTCanaryConflict, c.TaskID, c.IssueID)
			case err == nil && n == 0 && (got.Tenant != c.Tenant || got.IssueID != c.IssueID):
				return YTCommentCanary{}, fmt.Errorf("%w: task %d or issue %s is already enrolled with another binding", ErrYTCanaryConflict, c.TaskID, c.IssueID)
			}
		}
	} else {
		err = scanYTCanary(tx.QueryRow(ctx, `INSERT INTO yt_comment_canary(`+ytCanaryColumns+`) VALUES ($1,$2,$3,$4,$5,$6,$7)
			ON CONFLICT DO NOTHING RETURNING `+ytCanaryColumns,
			c.TaskID, c.Tenant, c.IssueID, c.IssueReadable, c.ProjectID, c.AddedBy, time.Now().UTC()), &got)
		if errors.Is(err, ErrNoRows) {
			err = scanYTCanary(tx.QueryRow(ctx, `SELECT `+ytCanaryColumns+` FROM yt_comment_canary WHERE task_id=$1`, c.TaskID), &got)
			if errors.Is(err, ErrNoRows) || (err == nil && (got.Tenant != c.Tenant || got.IssueID != c.IssueID)) {
				return YTCommentCanary{}, fmt.Errorf("%w: task %d or issue %s is already enrolled with another binding", ErrYTCanaryConflict, c.TaskID, c.IssueID)
			}
		}
	}
	if err != nil {
		return YTCommentCanary{}, err
	}
	return got, tx.Commit(ctx)
}

// RemoveYTCommentCanary takes a task out of the canary set; removed is false
// when it was not in it. Ops already prepared are not touched: the worker's
// claim holds them (YTTenantLedger) until the task is enrolled again on the
// op's tenant. It takes the task's lane lock first, the lock a claim holds
// while it reads the admission: a removal that commits first holds every
// later claim, and one that waits behind a claim follows that claim.
func (s *Store) RemoveYTCommentCanary(ctx context.Context, taskID int64) (bool, error) {
	var out bool
	err := s.retryTx(ctx, func() error {
		var err error
		out, err = s.removeYTCommentCanaryOnce(ctx, taskID)
		return err
	})
	return out, err
}

// removeYTCommentCanaryOnce is one attempt of RemoveYTCommentCanary's transaction.
func (s *Store) removeYTCommentCanaryOnce(ctx context.Context, taskID int64) (bool, error) {
	tx, release, err := s.begin(ctx)
	if err != nil {
		return false, err
	}
	defer release()
	defer tx.Rollback(ctx)
	if err := lockYTEntity(ctx, tx, "task", strconv.FormatInt(taskID, 10)); err != nil {
		return false, err
	}
	n, err := tx.Exec(ctx, sqlFor(tx, `DELETE FROM yt_comment_canary WHERE task_id=$1`, `DELETE FROM yt_comment_canary WHERE task_id=?`), taskID)
	if err != nil {
		return false, err
	}
	return n == 1, tx.Commit(ctx)
}

// ListYTCommentCanary lists the canary set by task id.
func (s *Store) ListYTCommentCanary(ctx context.Context) ([]YTCommentCanary, error) {
	rows, err := s.db().Query(ctx, `SELECT `+ytCanaryColumns+` FROM yt_comment_canary ORDER BY task_id`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []YTCommentCanary{}
	for rows.Next() {
		var c YTCommentCanary
		if err := scanYTCanary(rows, &c); err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, rows.Err()
}

// YTCommentConfig wires cfg for the comment worker of one YouTrack tenant:
// its ledger is YTTenantLedger(tenant), whose claim admits a dispatch in the
// claim's own transaction. Mode off, a removal from the canary (mode canary),
// a task with no matching binding (mode on), or an op bound to another tenant
// freezes sends without rejecting anything.
func (s *Store) YTCommentConfig(tenant string, cfg ytwrite.Config) ytwrite.Config {
	cfg.Ledger = s.YTTenantLedger(tenant)
	return cfg
}

// YTCommentEchoOp reports whether op opID is a comment_append op hk wrote (or
// is writing) to the YouTrack issue issueID on tenant: the ownership evidence
// the activity pull needs before it drops a comment as hk's own echo. Issue
// ids are only unique per YouTrack instance, so the tenant is part of the match.
func (s *Store) YTCommentEchoOp(ctx context.Context, opID int64, tenant, issueID string) (bool, error) {
	var ok bool
	err := s.db().QueryRow(ctx, sqlFor(s, `SELECT EXISTS(SELECT 1 FROM yt_write_ops o JOIN yt_comment_write_links w ON w.op_id = o.id
		WHERE o.id=$1 AND o.kind=$2 AND o.yt_target_id=$3 AND o.tenant=$4)`,
		`SELECT EXISTS(SELECT 1 FROM yt_write_ops o JOIN yt_comment_write_links w ON w.op_id = o.id
		WHERE o.id=? AND o.kind=? AND o.yt_target_id=? AND o.tenant=?)`), opID, ytwrite.KindCommentAppend, issueID, tenant).Scan(&ok)
	return ok, err
}

// YTOpFilter selects ops for the operator's view. State is a lifecycle state,
// "pending" (prepared, dispatched or remote_unknown; the default) or "all".
// "rejected" also lists applied ops whose binding was not published
// (reason binding_conflict).
type YTOpFilter struct {
	State   string
	Kind    string
	TaskID  int64
	AfterID int64
	Limit   int
}

// YTOpListMax bounds one page of the op view.
const YTOpListMax = 500

// ListYTWriteOps lists ops in id order for the operator's view.
func (s *Store) ListYTWriteOps(ctx context.Context, f YTOpFilter) ([]ytwrite.Op, error) {
	if f.Limit == 0 {
		f.Limit = 100
	}
	if f.Limit < 1 || f.Limit > YTOpListMax || f.TaskID < 0 || f.AfterID < 0 {
		return nil, errors.New("invalid yt op filter")
	}
	if f.Kind != "" && !slices.Contains(ytwrite.RegisteredKinds(), f.Kind) {
		return nil, fmt.Errorf("%w: unknown yt op kind %q", ytwrite.ErrInvalid, f.Kind)
	}
	var states []string
	switch strings.TrimSpace(f.State) {
	case "", "pending":
		states = []string{string(ytwrite.StatePrepared), string(ytwrite.StateDispatched), string(ytwrite.StateRemoteUnknown)}
	case "all":
		states = []string{}
	default:
		st := ytwrite.State(f.State)
		if !st.Valid() {
			return nil, fmt.Errorf("unknown yt op state %q", f.State)
		}
		states = []string{string(st)}
	}
	task := ""
	if f.TaskID > 0 {
		task = strconv.FormatInt(f.TaskID, 10)
	}
	// An applied issue_create op whose binding was not published is listed
	// with the rejected ops: the task has an issue hk does not use.
	conflicts := len(states) == 1 && states[0] == string(ytwrite.StateRejected)
	if s.dialect == mysqlDialect {
		args := []any{len(states)}
		for _, st := range states {
			args = append(args, st)
		}
		args = append(args, conflicts, task, task, f.Kind, f.Kind, f.AfterID, f.Limit)
		return s.YTWriteLedger().list(ctx, `SELECT `+ytOpColumns+` FROM yt_write_ops
			WHERE (? = 0 OR state IN (`+placeholders(len(states))+`) OR (? AND state = 'applied' AND reason = '`+ytwrite.ReasonBindingConflict+`'))
			AND (? = '' OR (entity_kind = 'task' AND entity_id = ?))
			AND (? = '' OR kind = ?)
			AND id > ? ORDER BY id LIMIT ?`, args...)
	}
	return s.YTWriteLedger().list(ctx, `SELECT `+ytOpColumns+` FROM yt_write_ops
		WHERE (cardinality($1::text[]) = 0 OR state = ANY($1::text[]) OR ($5 AND state = 'applied' AND reason = '`+ytwrite.ReasonBindingConflict+`'))
		AND ($2 = '' OR (entity_kind = 'task' AND entity_id = $2))
		AND ($6 = '' OR kind = $6)
		AND id > $3 ORDER BY id LIMIT $4`, states, task, f.AfterID, f.Limit, conflicts, f.Kind)
}

// ytCanaryMapArgs orders AddYTCommentCanary's map check arguments.
func ytCanaryMapArgs(tx transaction, taskKey string, c YTCommentCanary) []any {
	if dialectFor(tx) == mysqlDialect {
		return []any{taskKey, c.IssueID, taskKey, c.Tenant, c.IssueID}
	}
	return []any{taskKey, c.IssueID, c.Tenant}
}

// ytCanaryBoundArgs orders AddYTCommentCanary's binding check arguments.
func ytCanaryBoundArgs(tx transaction, c YTCommentCanary) []any {
	if dialectFor(tx) == mysqlDialect {
		return []any{c.TaskID, c.Tenant, c.IssueID, c.TaskID, c.Tenant, c.IssueID}
	}
	return []any{c.TaskID, c.Tenant, c.IssueID}
}
