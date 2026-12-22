package main

import (
	"context"
	"errors"
	"slices"
	"testing"
	"time"

	"github.com/mgh3326/handoffkeep/internal/store"
)

// recordingPasses stands in for *store.Store so the scheduled pass can be
// tested without a database. redactN and redactErr are what each redaction
// call returns.
type recordingPasses struct {
	calls     []string
	ytErr     error
	redactN   int64
	redactErr error
}

func (r *recordingPasses) EnqueueYTWriteOpAlerts(ctx context.Context, now time.Time) (int, error) {
	r.calls = append(r.calls, "yt_write_op")
	return 0, r.ytErr
}

func (r *recordingPasses) RedactYTPayloads(ctx context.Context, now time.Time, limit int) (int64, error) {
	r.calls = append(r.calls, "yt_payload_redact")
	return r.redactN, r.redactErr
}

func (r *recordingPasses) EnqueueDeployLagNotices(ctx context.Context, now time.Time) (int, error) {
	r.calls = append(r.calls, "deploy_lag")
	return 0, nil
}

// The scheduled alert tick must reach the deploy-lag notifier even when the
// YouTrack pass before it fails.
func TestRunOpsAlertPassesReachesDeployLag(t *testing.T) {
	p := &recordingPasses{ytErr: errors.New("boom")}
	var redact ytRedactSchedule
	runOpsAlertPasses(t.Context(), p, time.Date(2026, 11, 13, 9, 0, 0, 0, time.UTC), &redact)
	if len(p.calls) != 3 || p.calls[0] != "yt_write_op" || p.calls[1] != "yt_payload_redact" || p.calls[2] != "deploy_lag" {
		t.Fatalf("passes ran %v; want [yt_write_op yt_payload_redact deploy_lag]", p.calls)
	}
}

// The redaction pass has its own due time (hk 6875). Each case is one of the
// four rows of that schedule, driven by the now values of successive ticks:
// wantRedact says on which tick the redaction runs. The yt-write and
// deploy-lag passes must run on every tick.
func TestRunOpsAlertPassesRedactionSchedule(t *testing.T) {
	t0 := time.Date(2026, 12, 22, 9, 0, 0, 0, time.UTC)
	const tick = 5 * time.Second
	cases := []struct {
		name       string
		redactN    int64
		redactErr  error
		ticks      []time.Duration
		wantRedact []bool
	}{
		{
			name:       "none yet runs on the first tick",
			redactN:    0,
			ticks:      []time.Duration{0},
			wantRedact: []bool{true},
		},
		{
			name:       "fewer rows than a batch waits one hour",
			redactN:    3,
			ticks:      []time.Duration{0, tick, time.Hour - tick, time.Hour},
			wantRedact: []bool{true, false, false, true},
		},
		{
			name:       "a full batch runs again on the next tick",
			redactN:    store.YTPayloadRedactBatch,
			ticks:      []time.Duration{0, tick, 2 * tick},
			wantRedact: []bool{true, true, true},
		},
		{
			name:       "an error retries after one minute",
			redactErr:  errors.New("boom"),
			ticks:      []time.Duration{0, tick, time.Minute - tick, time.Minute},
			wantRedact: []bool{true, false, false, true},
		},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			p := &recordingPasses{redactN: c.redactN, redactErr: c.redactErr}
			var redact ytRedactSchedule
			for i, off := range c.ticks {
				p.calls = nil
				runOpsAlertPasses(t.Context(), p, t0.Add(off), &redact)
				want := []string{"yt_write_op"}
				if c.wantRedact[i] {
					want = append(want, "yt_payload_redact")
				}
				want = append(want, "deploy_lag")
				if !slices.Equal(p.calls, want) {
					t.Fatalf("tick %d at +%v ran %v; want %v", i, off, p.calls, want)
				}
			}
		})
	}
}
