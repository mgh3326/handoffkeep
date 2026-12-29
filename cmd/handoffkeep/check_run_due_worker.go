package main

import (
	"context"
	"log"
	"time"

	"github.com/mgh3326/handoffkeep/internal/store"
)

type checkRunNotifier interface {
	NotifyDueCheckRuns(context.Context, time.Time) ([]store.CheckRunNotice, error)
}

type checkRunDueWorker struct {
	store checkRunNotifier
	now   func() time.Time
}

func (w *checkRunDueWorker) Run(ctx context.Context) {
	now := w.now
	if now == nil {
		now = time.Now
	}
	ticker := time.NewTicker(5 * time.Minute)
	defer ticker.Stop()
	for ctx.Err() == nil {
		notices, err := w.store.NotifyDueCheckRuns(ctx, now().UTC())
		for _, n := range notices {
			log.Printf("check_run_due.queued project=%s run_number=%d merges=%d", n.Project, n.Run, n.Merges)
		}
		if err != nil && ctx.Err() == nil {
			log.Printf("check_run_due.pass_failed err=%q", err.Error())
		}
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
		}
	}
}
