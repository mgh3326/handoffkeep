package main

import (
	"bytes"
	"context"
	"errors"
	"log"
	"slices"
	"strings"
	"testing"
	"testing/synctest"
	"time"

	"github.com/mgh3326/handoffkeep/internal/store"
)

type fakeCheckRunNotifier struct {
	times []time.Time
	stop  context.CancelFunc
}

func (f *fakeCheckRunNotifier) NotifyDueCheckRuns(_ context.Context, now time.Time) ([]store.CheckRunNotice, error) {
	f.times = append(f.times, now)
	if len(f.times) == 1 {
		return []store.CheckRunNotice{{Project: "road", Run: 4, Merges: 8}}, errors.New("project game: failed")
	}
	f.stop()
	return nil, nil
}

func TestCheckRunDueWorker(t *testing.T) {
	var logs bytes.Buffer
	defer log.SetOutput(log.Writer())
	log.SetOutput(&logs)
	synctest.Test(t, func(t *testing.T) {
		ctx, cancel := context.WithCancel(t.Context())
		defer cancel()
		f := &fakeCheckRunNotifier{stop: cancel}
		start := time.Now().UTC()
		w := checkRunDueWorker{store: f, now: func() time.Time { return time.Now().In(time.FixedZone("KST", 9*3600)) }}
		w.Run(ctx)
		if !slices.Equal(f.times, []time.Time{start, start.Add(5 * time.Minute)}) {
			t.Fatalf("passes at %v", f.times)
		}
	})
	for _, want := range []string{"check_run_due.queued project=road run_number=4 merges=8", `check_run_due.pass_failed err="project game: failed"`} {
		if strings.Count(logs.String(), want) != 1 {
			t.Errorf("want %q once in %s", want, logs.String())
		}
	}
}
