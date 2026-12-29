package main

import (
	"context"
	"log"
	"time"

	"github.com/mgh3326/handoffkeep/internal/store"
)

// taskCloseWorker completes the research tasks whose job ended with a report
// and no pull request (hk 11687). The rule is store.CloseFinishedResearch; the
// table is in README.md, "Finished research tasks".
type taskCloseWorker struct {
	store    taskCloser
	interval time.Duration
	now      func() time.Time
}

// taskCloser is the store surface one pass needs.
type taskCloser interface {
	CloseFinishedResearch(ctx context.Context, now time.Time) ([]store.TaskClose, error)
}

const taskCloseWorkerInterval = 5 * time.Minute

func (w *taskCloseWorker) Run(ctx context.Context) {
	if w.store == nil {
		return
	}
	interval := w.interval
	if interval <= 0 {
		interval = taskCloseWorkerInterval
	}
	now := w.now
	if now == nil {
		now = time.Now
	}
	ticker := time.NewTicker(interval)
	defer ticker.Stop()
	for ctx.Err() == nil {
		closed, err := w.store.CloseFinishedResearch(ctx, now().UTC())
		for _, c := range closed {
			log.Printf("task_close.completed task_id=%d job_id=%s", c.TaskID, c.JobID)
		}
		if err != nil {
			if ctx.Err() != nil {
				return
			}
			log.Printf("task_close.pass_failed err=%q", err.Error())
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
