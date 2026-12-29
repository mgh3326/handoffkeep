package main

import (
	"bytes"
	"context"
	"errors"
	"log"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/handoffkeep/internal/store"
)

// fakeTaskCloser answers each pass with one close and one failure, and ends the
// worker's context after passes passes.
type fakeTaskCloser struct {
	passes int
	at     []time.Time
	stop   context.CancelFunc
}

func (f *fakeTaskCloser) CloseFinishedResearch(_ context.Context, now time.Time) ([]store.TaskClose, error) {
	f.at = append(f.at, now)
	if len(f.at) == f.passes {
		f.stop()
		return []store.TaskClose{{TaskID: 7, JobID: "job-7"}}, nil
	}
	return []store.TaskClose{{TaskID: 5, JobID: "job-5"}}, errors.New("task 6: boom")
}

func TestTaskCloseWorkerLogsAndStops(t *testing.T) {
	var logs bytes.Buffer
	log.SetOutput(&logs)
	defer log.SetOutput(os.Stderr)

	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	ctx, stop := context.WithCancel(ctx)
	clock := time.Date(2026, 12, 29, 21, 0, 0, 0, time.FixedZone("KST", 9*60*60))
	f := &fakeTaskCloser{passes: 2, stop: stop}
	done := make(chan struct{})
	go func() {
		(&taskCloseWorker{store: f, interval: time.Millisecond, now: func() time.Time { return clock }}).Run(ctx)
		close(done)
	}()
	select {
	case <-done:
	case <-time.After(5 * time.Second):
		t.Fatal("worker did not stop when its context ended")
	}
	if len(f.at) != 2 || f.at[0] != clock.UTC() {
		t.Fatalf("passes at %v, want two at %v", f.at, clock.UTC())
	}
	for _, want := range []string{
		"task_close.completed task_id=5 job_id=job-5",
		`task_close.pass_failed err="task 6: boom"`,
		"task_close.completed task_id=7 job_id=job-7",
	} {
		if !strings.Contains(logs.String(), want) {
			t.Errorf("log misses %q in:\n%s", want, logs.String())
		}
	}
}
