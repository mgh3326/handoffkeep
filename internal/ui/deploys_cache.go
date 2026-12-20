package ui

import (
	"context"
	"net/http"
	"sync"
	"time"

	"golang.org/x/sync/singleflight"

	"github.com/mgh3326/handoffkeep/internal/store"
)

const (
	// deployPendingTTL is how long one successful build of the deploy-pending
	// document serves /ui/api/deploy-pending and /ui/api/attention before a
	// call rebuilds.
	deployPendingTTL = 15 * time.Second
	// deployPendingFlightKey is the one singleflight key: both routes and
	// every viewer share the same in-flight build.
	deployPendingFlightKey = "deploy-pending"
	// deployPendingBuildTimeout bounds one build's store reads. The build is
	// detached from its first caller's cancellation so concurrent callers
	// share it, but a stuck read must not hold the flight forever. 20s matches
	// the CLI command store-read bounds in cmd/handoffkeep.
	deployPendingBuildTimeout = 20 * time.Second
)

// deployPendingStore is the part of the store pendingDeploys reads.
type deployPendingStore interface {
	ListMergedTaskEvents(ctx context.Context, limit int) ([]store.MergedTaskEvent, error)
	ListDeployServices(ctx context.Context) ([]store.DeployService, error)
	ListDeployRecordsByPrefix(ctx context.Context, prefixes []string, limit int) (map[string]store.DeployRecordPage, error)
	DeployLagStatuses(ctx context.Context, svcs []store.DeployService) (map[string]store.DeployLagServiceStatus, error)
}

// deployPendingEntry is the last build's outcome: the built document, the
// time it was built and its error status. An entry carrying an error never
// serves as a cached document.
type deployPendingEntry struct {
	response deployPendingResponse
	builtAt  time.Time
	err      error
}

// deployPendingCache shares pendingDeploys' document across both routes and
// every viewer. A successful build is served for deployPendingTTL; a failed
// build is not cached, so the next call tries again. At most one build runs at
// a time.
type deployPendingCache struct {
	mu    sync.Mutex
	entry deployPendingEntry
	group singleflight.Group
	// now is the clock; nil reads the wall clock in UTC. Tests inject it.
	now func() time.Time
	// timeout bounds one build; zero uses deployPendingBuildTimeout. Tests
	// shrink it to exercise the timeout without a 20s wait.
	timeout time.Duration
}

func (c *deployPendingCache) buildTimeout() time.Duration {
	if c.timeout > 0 {
		return c.timeout
	}
	return deployPendingBuildTimeout
}

func (c *deployPendingCache) clock() time.Time {
	if c.now != nil {
		return c.now().UTC()
	}
	return time.Now().UTC()
}

// fresh returns the cached document when the last build succeeded less than
// deployPendingTTL ago.
func (c *deployPendingCache) fresh(now time.Time) (deployPendingResponse, bool) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.entry.err != nil || c.entry.builtAt.IsZero() {
		return deployPendingResponse{}, false
	}
	age := now.Sub(c.entry.builtAt)
	if age < 0 || age >= deployPendingTTL {
		return deployPendingResponse{}, false
	}
	return c.entry.response, true
}

// record stores the build outcome. A failed build keeps only its error status
// so no stale document survives and the next call builds again.
func (c *deployPendingCache) record(response deployPendingResponse, builtAt time.Time, err error) {
	c.mu.Lock()
	defer c.mu.Unlock()
	if err != nil {
		c.entry = deployPendingEntry{err: err}
		return
	}
	c.entry = deployPendingEntry{response: response, builtAt: builtAt}
}

// deployPendingSource reads h.store unless a test supplied a counting fake.
func (h *Handler) deployPendingSource() deployPendingStore {
	if h.deployStore != nil {
		return h.deployStore
	}
	return h.store
}

// pendingDeploys returns the deploy-pending document shared by
// /ui/api/deploy-pending and /ui/api/attention. A call within deployPendingTTL
// of a successful build returns the cached document; a call after it joins or
// starts the one build in flight. The build runs in the singleflight goroutine
// on the first caller's context with cancellation removed and bounded by
// deployPendingBuildTimeout, so a caller leaving does not fail the others and a
// stuck read cannot hold the flight forever. Each caller waits on its own
// request context and returns its error if it ends while the build continues.
func (h *Handler) pendingDeploys(r *http.Request) (deployPendingResponse, error) {
	cache := &h.deployCache
	if response, ok := cache.fresh(cache.clock()); ok {
		return response, nil
	}
	detached := context.WithoutCancel(r.Context())
	ch := cache.group.DoChan(deployPendingFlightKey, func() (any, error) {
		// A caller may reach DoChan just after a previous flight stored a fresh
		// document; re-check so it does not start a second build.
		now := cache.clock()
		if response, ok := cache.fresh(now); ok {
			return response, nil
		}
		ctx, cancel := context.WithTimeout(detached, cache.buildTimeout())
		defer cancel()
		response, err := h.buildPendingDeploys(ctx, now)
		cache.record(response, now, err)
		if err != nil {
			return deployPendingResponse{}, err
		}
		return response, nil
	})
	select {
	case result := <-ch:
		if result.Err != nil {
			return deployPendingResponse{}, result.Err
		}
		return result.Val.(deployPendingResponse), nil
	case <-r.Context().Done():
		return deployPendingResponse{}, r.Context().Err()
	}
}
