package store

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strings"
	"time"

	"github.com/mgh3326/handoffkeep/internal/guard"
)

var ErrInvalidTaskPriority = errors.New("invalid_task_priority")

// checkTaskPriority refuses a priority outside 0..math.MaxInt32, the range that
// SetTaskPriority, SetTaskPriorityDirect and the MCP task update accept. Task
// create uses it too, so every path that writes a priority refuses the same
// values with ErrInvalidTaskPriority.
func checkTaskPriority(priority int) error {
	if priority < 0 || priority > math.MaxInt32 {
		return ErrInvalidTaskPriority
	}
	return nil
}

// PriorityResult is the result recorded for an idempotent priority write.
type PriorityResult struct {
	Previous int `json:"previous"`
	Priority int `json:"priority"`
	// Replayed is true when the event key was already recorded and this call
	// wrote nothing, so the recorded values may not be the row's current ones.
	Replayed bool `json:"replayed,omitempty"`
}

// SetTaskPriority records an operator's priority change and replays its first result.
func (s *Store) SetTaskPriority(ctx context.Context, id int64, priority int, by, reason, key string) (PriorityResult, error) {
	var out PriorityResult
	if id < 1 || priority < 0 || priority > math.MaxInt32 || by == "" || !validText(by, 128) || !validText(reason, MaxBytes) || strings.TrimSpace(key) == "" || !validText(key, 128) {
		return out, ErrInvalidTaskPriority
	}
	if err := guard.Reject(reason); err != nil {
		return out, err
	}
	err := s.retryTx(ctx, func() (err error) {
		out, err = s.setTaskPriorityOnce(ctx, id, priority, by, reason, key)
		return err
	})
	if err != nil {
		return PriorityResult{}, err
	}
	return out, nil
}

// setTaskPriorityOnce is one attempt of SetTaskPriority, in its own transaction.
func (s *Store) setTaskPriorityOnce(ctx context.Context, id int64, priority int, by, reason, key string) (out PriorityResult, err error) {
	tx, release, err := s.begin(ctx)
	if err != nil {
		return out, err
	}
	defer release()
	defer tx.Rollback(ctx)
	var x Task
	if err = scanTask(tx.QueryRow(ctx, s.q(`SELECT `+taskColumns+` FROM tasks WHERE id=$1 FOR UPDATE`, `SELECT `+taskColumns+` FROM tasks WHERE id=? FOR UPDATE`), id), &x); err != nil {
		if errors.Is(err, ErrNoRows) {
			return out, ErrTaskNotFound
		}
		return out, err
	}
	err = tx.QueryRow(ctx, s.q(`SELECT from_value::int,to_value::int FROM task_events WHERE task_id=$1 AND source='ui-priority' AND source_ref=$2`,
		`SELECT CAST(from_value AS SIGNED),CAST(to_value AS SIGNED) FROM task_events WHERE task_id=? AND source='ui-priority' AND source_ref=?`), id, key).Scan(&out.Previous, &out.Priority)
	if err == nil {
		out.Replayed = true
		return out, tx.Commit(ctx)
	}
	if !errors.Is(err, ErrNoRows) {
		return out, err
	}
	out = PriorityResult{Previous: x.Priority, Priority: priority}
	if err = setTaskPriorityTx(ctx, tx, &x, priority, by, reason, "ui-priority", key); err != nil {
		return PriorityResult{}, err
	}
	return out, tx.Commit(ctx)
}

// SetTaskPriorityDirect changes a task's priority without an idempotency key and returns
// the updated task and whether it changed (hk 3219). Terminal tasks are refused with
// ErrTaskTerminal, whatever priority is sent. A task with an active worker claim is refused by
// the wrk fence (Binding), so priority cannot change through this path while a claim is held.
func (s *Store) SetTaskPriorityDirect(ctx context.Context, id int64, priority int, by, reason string) (Task, bool, error) {
	if id < 1 || priority < 0 || priority > math.MaxInt32 || by == "" || !validText(by, 128) || !validText(reason, MaxBytes) {
		return Task{}, false, ErrInvalidTaskPriority
	}
	if err := guard.Reject(reason); err != nil {
		return Task{}, false, err
	}
	var out Task
	var changed bool
	err := s.retryTx(ctx, func() (err error) {
		out, changed, err = s.setTaskPriorityDirectOnce(ctx, id, priority, by, reason)
		return err
	})
	if err != nil {
		return Task{}, false, err
	}
	return out, changed, nil
}

// setTaskPriorityDirectOnce is one attempt of SetTaskPriorityDirect, in its own transaction.
func (s *Store) setTaskPriorityDirectOnce(ctx context.Context, id int64, priority int, by, reason string) (Task, bool, error) {
	tx, release, err := s.begin(ctx)
	if err != nil {
		return Task{}, false, err
	}
	defer release()
	defer tx.Rollback(ctx)
	if err = s.lockTx(ctx, tx, flowTaskMutationLockID); err != nil {
		return Task{}, false, err
	}
	var x Task
	if err = scanTask(tx.QueryRow(ctx, s.q(`SELECT `+taskColumns+` FROM tasks WHERE id=$1 FOR UPDATE`, `SELECT `+taskColumns+` FROM tasks WHERE id=? FOR UPDATE`), id), &x); err != nil {
		if errors.Is(err, ErrNoRows) {
			return Task{}, false, ErrTaskNotFound
		}
		return Task{}, false, err
	}
	if IsSettledState(x.State) {
		return Task{}, false, ErrTaskTerminal
	}
	if x.Priority == priority {
		return x, false, tx.Commit(ctx)
	}
	if err = setTaskPriorityTx(ctx, tx, &x, priority, by, reason, "", ""); err != nil {
		return Task{}, false, err
	}
	return x, true, tx.Commit(ctx)
}

// setTaskPriorityTx writes a priority change and its event inside the caller's
// transaction. The caller has locked the task row and loaded it into x; on
// return x carries the new priority and updated_at.
func setTaskPriorityTx(ctx context.Context, tx transaction, x *Task, priority int, by, reason, source, key string) error {
	if IsSettledState(x.State) {
		return ErrTaskTerminal
	}
	now := time.Now().UTC()
	update, args := `UPDATE tasks SET priority=$2,updated_at=$3 WHERE id=$1`, []any{x.ID, priority, now}
	if dialectFor(tx) == mysqlDialect {
		update, args = `UPDATE tasks SET priority=?,updated_at=? WHERE id=?`, []any{priority, now, x.ID}
	}
	if _, err := tx.Exec(ctx, update, args...); err != nil {
		return err
	}
	note := fmt.Sprintf("priority %d → %d", x.Priority, priority)
	if reason != "" {
		note += ": " + reason
	}
	if _, _, err := insertEvent(ctx, tx, taskEventInput{TaskID: x.ID, Kind: "metadata", From: x.State, To: x.State, By: by, Note: note, Refs: x.Refs, At: now, Source: source, SourceRef: key, Field: "priority", FromValue: fmt.Sprint(x.Priority), ToValue: fmt.Sprint(priority)}); err != nil {
		return err
	}
	x.Priority, x.UpdatedAt = priority, now
	return nil
}
