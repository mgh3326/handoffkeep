package api

import (
	"context"
	"errors"
	"log"
	"net/http"
	"sync"
	"time"
)

const (
	// readyzTTL is how long one probe answers every caller. The probe dials a
	// new connection, so unauthenticated traffic costs at most one dial per TTL.
	readyzTTL = 5 * time.Second
	// readyzTimeout bounds one probe: the dial and its query together.
	readyzTimeout = 3 * time.Second
	// readyzLogEvery throttles the failure log while the store stays down.
	readyzLogEvery = time.Minute
)

var (
	errNoStore = errors.New("no store configured")
	// errReadyzIncomplete is the result of a probe that never returned, such
	// as one that panicked; waiters must not read it as success.
	errReadyzIncomplete = errors.New("readyz probe did not finish")
)

// ConnectionProber is the store check behind GET /readyz: a new connection
// and one query on it.
type ConnectionProber interface {
	ProbeNewConnection(ctx context.Context) error
}

// ProbeNewConnection runs the readyz check through Probe when it is set, else
// through Store. A Service with neither refuses, so readyz answers 503.
func (s Service) ProbeNewConnection(ctx context.Context) error {
	if s.Probe != nil {
		return s.Probe.ProbeNewConnection(ctx)
	}
	if s.Store != nil {
		return s.Store.ProbeNewConnection(ctx)
	}
	return errNoStore
}

// readyzCheck shares one probe at a time between callers and caches its
// result for readyzTTL. It logs the store's ok/failed transitions.
type readyzCheck struct {
	svc Service
	now func() time.Time

	mu sync.Mutex
	// cur is the newest probe, running or finished; nil before the first call.
	cur *readyzProbe
	// failing is true from an ok-to-failed change until the next success.
	failing      bool
	failingSince time.Time
	lastFailLog  time.Time
}

// readyzProbe is one probe. err and at are set before done closes.
type readyzProbe struct {
	done chan struct{}
	err  error
	at   time.Time
}

func newReadyzCheck(svc Service) *readyzCheck {
	return &readyzCheck{svc: svc, now: func() time.Time { return time.Now().UTC() }}
}

// serve answers GET /readyz: 200 when a new store connection works, else 503.
// The body never carries the probe's error text.
func (c *readyzCheck) serve(w http.ResponseWriter, r *http.Request) {
	if err := c.check(r.Context()); err != nil {
		jsonOut(w, http.StatusServiceUnavailable, map[string]string{"status": "store_unavailable"})
		return
	}
	jsonOut(w, http.StatusOK, map[string]string{"status": "ok"})
}

// check returns the cached probe result if it is fresh, waits for a probe
// that is already running, and otherwise runs one.
func (c *readyzCheck) check(ctx context.Context) error {
	c.mu.Lock()
	p := c.cur
	if p != nil {
		select {
		case <-p.done:
			if c.now().Sub(p.at) < readyzTTL {
				c.mu.Unlock()
				return p.err
			}
		default:
			c.mu.Unlock()
			return waitProbe(ctx, p)
		}
	}
	p = &readyzProbe{done: make(chan struct{}), err: errReadyzIncomplete}
	c.cur = p
	c.mu.Unlock()
	c.run(p)
	return p.err
}

// run performs the probe on a context the caller cannot cancel, so a client
// that disconnects does not fail the probe every other caller shares.
func (c *readyzCheck) run(p *readyzProbe) {
	defer close(p.done)
	ctx, cancel := context.WithTimeout(context.Background(), readyzTimeout)
	defer cancel()
	p.err = c.svc.ProbeNewConnection(ctx)
	p.at = c.now()
	c.mu.Lock()
	defer c.mu.Unlock()
	c.observe(p.err, p.at)
}

// observe logs ok-to-failed once, repeats the failure at most once a minute,
// and logs the recovery with how long the store was down.
func (c *readyzCheck) observe(err error, at time.Time) {
	switch {
	case err == nil:
		if c.failing {
			log.Printf("api.readyz_recovered failed_for=%s", at.Sub(c.failingSince).Round(time.Second))
			c.failing = false
		}
	case !c.failing:
		c.failing, c.failingSince, c.lastFailLog = true, at, at
		log.Printf("api.readyz_failed err=%q", err.Error())
	case at.Sub(c.lastFailLog) >= readyzLogEvery:
		c.lastFailLog = at
		log.Printf("api.readyz_failed err=%q", err.Error())
	}
}

// waitProbe waits for a running probe, or gives up when ctx is done first.
func waitProbe(ctx context.Context, p *readyzProbe) error {
	select {
	case <-p.done:
		return p.err
	case <-ctx.Done():
		return ctx.Err()
	}
}
