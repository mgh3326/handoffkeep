package store

// A research task whose job ended with a report and no pull request has nothing
// left that would close it, so it stayed researching until its lane completed it
// by hand. The server completes it (hk 11687, operator direction A615) and tells
// the lane once. README.md, "Finished research tasks", holds the decision table;
// the row numbers below are its rows.

import (
	"context"
	"errors"
	"fmt"
	"time"

	"github.com/mgh3326/handoffkeep/internal/clip"
)

const (
	// SourceTaskClose is the event source of that close. Its source_ref is
	// job_ended/<job_id>, so one job completes one task at most once (row 8).
	SourceTaskClose = "hk.task_close"
	// TaskCloseLimit bounds the closes of one pass.
	TaskCloseLimit = 50
	// taskCloseQuiet is how long the task must have been left alone (row 7).
	taskCloseQuiet      = time.Hour
	taskCloseTitleRunes = 120
)

// TaskClose is one task a pass completed, and the job that ended it.
type TaskClose struct {
	TaskID int64
	JobID  string
}

// CloseFinishedResearch runs one pass at now: it completes each research task
// that meets the whole table, at most TaskCloseLimit of them, each in its own
// transaction. A task that fails does not stop the others: the closes made are
// returned together with the joined failures.
func (s *Store) CloseFinishedResearch(ctx context.Context, now time.Time) ([]TaskClose, error) {
	ids, err := s.taskCloseCandidates(ctx, now)
	if err != nil {
		return nil, err
	}
	return s.closeTaskCandidates(ctx, ids, now)
}

// taskCloseCandidates lists, without locks, the tasks worth deciding: research
// in a started state with a job that reported and ended at least an hour ago.
func (s *Store) taskCloseCandidates(ctx context.Context, now time.Time) ([]int64, error) {
	const query = `SELECT t.id FROM tasks t WHERE t.kind='research' AND t.state IN ($1,$2)
		AND EXISTS (SELECT 1 FROM jobs j WHERE j.task_id=t.id AND j.state='completed' AND j.report_sha256 IS NOT NULL AND j.ended_at<=$3)
		ORDER BY t.id`
	rows, err := s.db().Query(ctx, s.q(query, mysqlPlaceholders(query)), StateResearching, StateDeveloping, now.Add(-taskCloseQuiet))
	if err != nil {
		return nil, err
	}
	return collectRows(rows, rowTo[int64])
}

// closeTaskCandidates decides the candidates in id order until the pass has
// made TaskCloseLimit closes.
func (s *Store) closeTaskCandidates(ctx context.Context, ids []int64, now time.Time) ([]TaskClose, error) {
	var closed []TaskClose
	var failed []error
	for _, id := range ids {
		if len(closed) == TaskCloseLimit {
			break
		}
		if err := ctx.Err(); err != nil {
			failed = append(failed, err)
			break
		}
		jobID, err := s.closeFinishedTask(ctx, id, now)
		if err != nil {
			failed = append(failed, fmt.Errorf("task %d: %w", id, err))
			continue
		}
		if jobID != "" {
			closed = append(closed, TaskClose{TaskID: id, JobID: jobID})
		}
	}
	return closed, errors.Join(failed...)
}

// closeFinishedTask decides one candidate in its own transaction. It returns the
// job that completed the task, or "" when a row of the table does not hold.
func (s *Store) closeFinishedTask(ctx context.Context, id int64, now time.Time) (jobID string, err error) {
	err = s.retryTx(ctx, func() error {
		tx, release, err := s.begin(ctx)
		if err != nil {
			return err
		}
		defer release()
		defer tx.Rollback(ctx)
		if jobID, err = s.closeFinishedTaskTx(ctx, tx, id, now); err != nil || jobID == "" {
			return err
		}
		return tx.Commit(ctx)
	})
	if err != nil {
		return "", err
	}
	return jobID, nil
}

func (s *Store) closeFinishedTaskTx(ctx context.Context, tx transaction, id int64, now time.Time) (string, error) {
	// Lock order (lockorder.go): the task-mutation lock, then the comment insert
	// lock, so that no comment commits between row 7 and the close (on MySQL a
	// comment does not wait on the task row), then the task row.
	for _, lock := range []int64{flowTaskMutationLockID, taskCommentInsertLock} {
		if err := s.lockTx(ctx, tx, lock); err != nil {
			return "", err
		}
	}
	var x Task
	err := scanTask(tx.QueryRow(ctx, s.q(`SELECT `+taskColumns+` FROM tasks WHERE id=$1 FOR UPDATE`,
		`SELECT `+taskColumns+` FROM tasks WHERE id=? FOR UPDATE`), id), &x)
	if errors.Is(err, ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	// Row 1. hk has no task archive, so there is nothing to test for one.
	if x.Kind != "research" || (x.State != StateResearching && x.State != StateDeveloping) || x.Source == "dots" || x.CloseRule == CloseRuleExplicit {
		return "", nil
	}
	// Row 2.
	jobID := x.Refs.JobID
	var report string
	var endedAt time.Time
	const jobQuery = `SELECT report_doc,ended_at FROM jobs WHERE job_id=$1 AND task_id=$2 AND state='completed' AND role<>'consult'
		AND ended_at IS NOT NULL AND report_doc<>'' AND report_sha256<>''`
	err = tx.QueryRow(ctx, s.q(jobQuery, mysqlPlaceholders(jobQuery)), jobID, id).Scan(&report, &endedAt)
	if errors.Is(err, ErrNoRows) {
		return "", nil
	}
	if err != nil {
		return "", err
	}
	if held, err := s.taskCloseHeldTx(ctx, tx, x, endedAt, now.Add(-taskCloseQuiet)); err != nil || held {
		return "", err
	}
	// Row 8. Read before the transition: a recorded source_ref would keep the
	// event from being written, not the state from changing.
	sourceRef := "job_ended/" + jobID
	if seen, err := sourceEventRecordedTx(ctx, tx, id, SourceTaskClose, sourceRef); err != nil || seen {
		return "", err
	}
	lane := x.Lane
	if lane == "" {
		if lane, err = dotsNoteOwnerTx(ctx, tx, x.Project); err != nil {
			return "", err
		}
	}
	if _, err := s.transitionTaskTx(ctx, tx, id, TransitionInput{
		To: StateCompleted, By: SourceTaskClose, Evidence: "hk:doc " + report,
		Note:   "잡 " + jobID + " 이(가) 보고서를 남기고 PR 없이 끝나 자동 완료",
		Source: SourceTaskClose, SourceRef: sourceRef, auto: true,
	}, false); err != nil {
		return "", err
	}
	text := fmt.Sprintf("[task-close] 태스크 #%d 자동 완료: %s | 잡 %s 이(가) PR 없이 보고서를 남기고 끝남 | 보고서: hk:doc %s | 다시 열기: handoffkeep tasks reopen %d --reason \"<이유>\"",
		id, clip.RunesMarked(x.Title, taskCloseTitleRunes), jobID, report, id)
	if _, err := insertNotificationOutboxOnce(ctx, tx, OutboxKindTaskDrift, lane, fmt.Sprintf("task-close:%d:%s", id, jobID), text, now); err != nil {
		return "", err
	}
	return jobID, nil
}

// taskCloseHeldTx reports whether rows 3 to 7 keep x open. endedAt is the end of
// the job that reported, and quietSince the latest instant at which anything may
// have happened on the task for it to count as left alone.
func (s *Store) taskCloseHeldTx(ctx context.Context, tx transaction, x Task, endedAt, quietSince time.Time) (bool, error) {
	// Row 4, the refs half; row 7, the job's end.
	if x.Refs.PR != "" || endedAt.After(quietSince) {
		return true, nil
	}
	// Row 5, the close gate.
	if reason, err := s.closeGateTx(ctx, tx, x, ""); err != nil || reason != "" {
		return reason != "", err
	}
	// Rows 3, 4, 5 (decision request), 6 and 7 (comments and applied events).
	query := `SELECT EXISTS(SELECT 1 FROM jobs WHERE task_id=$1 AND state IN ('claimed','spawned'))
		OR EXISTS(SELECT 1 FROM change_tasks WHERE task_id=$2)
		OR EXISTS(SELECT 1 FROM decision_requests WHERE task_id=$3 AND status='open')
		OR EXISTS(SELECT 1 FROM tasks WHERE parent_id=$4 AND state NOT IN (` + settledStatesSQL + `))
		OR EXISTS(SELECT 1 FROM task_comments WHERE task_id=$5 AND created_at>$6)
		OR EXISTS(SELECT 1 FROM task_events e WHERE e.task_id=$7 AND e.applied AND e.at>$8)`
	var held bool
	if err := tx.QueryRow(ctx, s.q(query, mysqlPlaceholders(query)), x.ID, x.ID, x.ID, x.ID, x.ID, quietSince, x.ID, quietSince).Scan(&held); err != nil || held {
		return held, err
	}
	// Row 5, the open wait: what the waits read lists against this task. Open
	// decision requests and open changes are refused above.
	for _, read := range []func(context.Context, transaction) ([]WaitRow, error){
		readHandWaits, readBlockWaits, readSpawnStartWaits, readSpawnFailureWaits, readOrderWaits,
	} {
		waits, err := read(ctx, tx)
		if err != nil {
			return false, err
		}
		for _, w := range waits {
			if w.TaskID == x.ID {
				return true, nil
			}
		}
	}
	return false, nil
}
