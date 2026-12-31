package attachmentarchive

import (
	"context"
	"errors"
	"log"
	"syscall"
	"time"
)

const (
	// notReadyPoll is the pause between tries of a read that answered
	// not-ready. The scheduled job has a two-hour limit, so a slower poll
	// would waste a run on one stalled file.
	notReadyPoll = 2 * time.Second
	// notReadyPerFile bounds the wait for one file. The scheduled job has a
	// two-hour limit, so one stalled file may not wait longer than this.
	notReadyPerFile = 3 * time.Minute
	// notReadyPerRun bounds the waiting of one whole run. The scheduled job
	// has a two-hour limit, so many stalled files together may not wait
	// longer than this.
	notReadyPerRun = 20 * time.Minute
)

// notReadyError reports whether err says the file is not local yet: EAGAIN
// or EDEADLK. An online-only Drive for desktop file answers a read with
// EDEADLK on macOS while it fetches the bytes; a non-blocking read can
// answer EAGAIN.
func notReadyError(err error) bool {
	return errors.Is(err, syscall.EAGAIN) || errors.Is(err, syscall.EDEADLK)
}

// readyFile is one path's wait state within a run: the deadline set at its
// first not-ready answer and whether that answer was logged.
type readyFile struct {
	deadline time.Time
	logged   bool
}

// readyWait is one archive run's budget for reads that answer not-ready.
// A path waits at most notReadyPerFile from its first not-ready answer and
// the run waits at most notReadyPerRun in total; after either bound a
// not-ready read fails as it did before the wait existed. now and sleep are
// injectable so tests run on a fake clock.
type readyWait struct {
	now   func() time.Time
	sleep func(ctx context.Context, d time.Duration) error

	spent time.Duration
	files map[string]readyFile
}

// call runs attempt until it answers anything but not-ready or a bound ends
// the wait, and returns the last answer. attempt must be restartable: every
// call opens the file again and reads it from the start, so no partial read
// is reused. The first not-ready answer for path logs one line; retries log
// nothing. A done context ends the wait at once with the context's error.
func (w *readyWait) call(ctx context.Context, path string, attempt func() error) error {
	if w.now == nil {
		w.now = func() time.Time { return time.Now().UTC() }
	}
	if w.sleep == nil {
		w.sleep = sleepContext
	}
	if w.files == nil {
		w.files = map[string]readyFile{}
	}
	err := attempt()
	if err == nil || !notReadyError(err) {
		return err
	}
	f, seen := w.files[path]
	if !seen {
		f.deadline = w.now().Add(notReadyPerFile)
	}
	if !f.logged {
		f.logged = true
		log.Printf("attachment_archive.not_ready path=%q err=%q", path, err)
	}
	w.files[path] = f
	start := w.now()
	for {
		now := w.now()
		left := min(f.deadline.Sub(now), notReadyPerRun-w.spent-now.Sub(start), notReadyPoll)
		if left <= 0 {
			w.spent += now.Sub(start)
			return err
		}
		if serr := w.sleep(ctx, left); serr != nil {
			w.spent += w.now().Sub(start)
			return serr
		}
		err = attempt()
		if err == nil || !notReadyError(err) {
			w.spent += w.now().Sub(start)
			return err
		}
	}
}

// sleepContext waits d or until ctx ends, whichever is first.
func sleepContext(ctx context.Context, d time.Duration) error {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-t.C:
		return nil
	}
}
