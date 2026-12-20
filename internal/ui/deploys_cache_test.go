package ui

import (
	"context"
	"errors"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync"
	"testing"
	"time"

	"github.com/mgh3326/handoffkeep/internal/store"
)

// deployPendingTestStore is a counting store fake: one ListMergedTaskEvents
// call starts one build, so builds counts pendingDeploys builds without a DB.
type deployPendingTestStore struct {
	mu          sync.Mutex
	builds      int
	services    []store.DeployService
	events      []store.MergedTaskEvent
	pages       map[string]store.DeployRecordPage
	lags        map[string]store.DeployLagServiceStatus
	fail        error
	block       chan struct{}
	started     chan struct{}
	startedOnce sync.Once
	ctxSeen     context.Context
	ctxErr      error
}

func newDeployPendingTestStore() *deployPendingTestStore {
	deployedAt := "2026-09-20T01:00:00Z"
	return &deployPendingTestStore{
		services: []store.DeployService{{
			Name:           "hk",
			Repo:           "mgh3326/handoffkeep",
			RecordPrefixes: []string{"deploy/hk/"},
			Active:         true,
		}},
		events: []store.MergedTaskEvent{{
			TaskID: 7,
			Title:  "merged task",
			At:     time.Date(2026, 9, 21, 1, 0, 0, 0, time.UTC),
			Refs:   &store.TaskRefs{PR: "https://github.com/mgh3326/handoffkeep/pull/1"},
		}},
		pages: map[string]store.DeployRecordPage{
			"deploy/hk/": {Records: []store.StoredDeployRecord{{
				Key: "deploy/hk/20260920T010000Z",
				Record: store.DeployRecord{
					Schema:     store.DeployRecordSchema,
					Service:    "hk",
					Result:     "success",
					DeployedAt: &deployedAt,
				},
				Decoded:   true,
				CreatedAt: time.Date(2026, 9, 20, 1, 0, 0, 0, time.UTC),
			}}},
		},
		lags: map[string]store.DeployLagServiceStatus{"hk": {Service: "hk", HasDeployed: true}},
	}
}

func (s *deployPendingTestStore) ListMergedTaskEvents(ctx context.Context, limit int) ([]store.MergedTaskEvent, error) {
	s.mu.Lock()
	s.builds++
	s.ctxSeen = ctx
	block, fail := s.block, s.fail
	s.mu.Unlock()
	if s.started != nil {
		s.startedOnce.Do(func() { close(s.started) })
	}
	if block != nil {
		select {
		case <-block:
		case <-ctx.Done():
			s.recordContextError(ctx.Err())
			return nil, ctx.Err()
		}
	}
	s.recordContextError(ctx.Err())
	if fail != nil {
		return nil, fail
	}
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]store.MergedTaskEvent(nil), s.events...), nil
}

func (s *deployPendingTestStore) ListDeployServices(ctx context.Context) ([]store.DeployService, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	return append([]store.DeployService(nil), s.services...), nil
}

func (s *deployPendingTestStore) ListDeployRecordsByPrefix(ctx context.Context, prefixes []string, limit int) (map[string]store.DeployRecordPage, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]store.DeployRecordPage, len(s.pages))
	for k, v := range s.pages {
		out[k] = v
	}
	return out, nil
}

func (s *deployPendingTestStore) DeployLagStatuses(ctx context.Context, svcs []store.DeployService) (map[string]store.DeployLagServiceStatus, error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make(map[string]store.DeployLagServiceStatus, len(s.lags))
	for k, v := range s.lags {
		out[k] = v
	}
	return out, nil
}

func (s *deployPendingTestStore) setFail(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.fail = err
}

func (s *deployPendingTestStore) setEvents(events []store.MergedTaskEvent) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.events = events
}

func (s *deployPendingTestStore) clearBlockAndFail() {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.block = nil
	s.fail = nil
}

func (s *deployPendingTestStore) buildCount() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.builds
}

func (s *deployPendingTestStore) recordContextError(err error) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.ctxErr = err
}

func (s *deployPendingTestStore) seenContext() context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ctxSeen
}

func (s *deployPendingTestStore) contextError() error {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ctxErr
}

type deployPendingTestClock struct {
	mu  sync.Mutex
	now time.Time
}

func (c *deployPendingTestClock) Now() time.Time {
	c.mu.Lock()
	defer c.mu.Unlock()
	return c.now
}

func (c *deployPendingTestClock) Advance(d time.Duration) {
	c.mu.Lock()
	defer c.mu.Unlock()
	c.now = c.now.Add(d)
}

func newDeployPendingTestHandler(src *deployPendingTestStore) (*Handler, *deployPendingTestClock) {
	clock := &deployPendingTestClock{now: time.Date(2026, 12, 20, 9, 0, 0, 0, time.UTC)}
	h := &Handler{deployStore: src}
	h.deployCache.now = clock.Now
	return h, clock
}

func callPendingDeploys(h *Handler, ctx context.Context) (deployPendingResponse, error) {
	r := httptest.NewRequest(http.MethodGet, "/ui/api/deploy-pending", nil).WithContext(ctx)
	return h.pendingDeploys(r)
}

// (a) Two calls one second apart share the one build.
func TestPendingDeploysCachesBuildForOneSecond(t *testing.T) {
	src := newDeployPendingTestStore()
	h, clock := newDeployPendingTestHandler(src)
	base := clock.Now()

	first, err := callPendingDeploys(h, context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !first.GeneratedAt.Equal(base) {
		t.Fatalf("generated_at = %v, want build time %v", first.GeneratedAt, base)
	}
	clock.Advance(time.Second)
	second, err := callPendingDeploys(h, context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if builds := src.buildCount(); builds != 1 {
		t.Fatalf("builds = %d, want 1 across two calls 1s apart", builds)
	}
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("cached document differs:\nfirst=%+v\nsecond=%+v", first, second)
	}
	if !second.GeneratedAt.Equal(base) {
		t.Fatalf("cached generated_at = %v, want original build time %v", second.GeneratedAt, base)
	}
}

// (b) A call 16s after the build rebuilds.
func TestPendingDeploysRebuildsAfterSixteenSeconds(t *testing.T) {
	src := newDeployPendingTestStore()
	h, clock := newDeployPendingTestHandler(src)
	base := clock.Now()

	if _, err := callPendingDeploys(h, context.Background()); err != nil {
		t.Fatal(err)
	}
	clock.Advance(14 * time.Second)
	if _, err := callPendingDeploys(h, context.Background()); err != nil {
		t.Fatal(err)
	}
	if builds := src.buildCount(); builds != 1 {
		t.Fatalf("builds after 14s = %d, want 1", builds)
	}
	clock.Advance(2 * time.Second)
	second, err := callPendingDeploys(h, context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if builds := src.buildCount(); builds != 2 {
		t.Fatalf("builds after 16s = %d, want 2", builds)
	}
	if want := base.Add(16 * time.Second); !second.GeneratedAt.Equal(want) {
		t.Fatalf("generated_at = %v, want rebuilt time %v", second.GeneratedAt, want)
	}
}

// (c) Ten concurrent calls run one build and all receive the same document.
func TestPendingDeploysConcurrentCallsBuildOnce(t *testing.T) {
	src := newDeployPendingTestStore()
	release := make(chan struct{})
	started := make(chan struct{})
	src.block = release
	src.started = started
	h, clock := newDeployPendingTestHandler(src)
	base := clock.Now()

	const callers = 10
	responses := make([]deployPendingResponse, callers)
	errs := make([]error, callers)
	var launched sync.WaitGroup
	var done sync.WaitGroup
	launched.Add(callers)
	done.Add(callers)
	for i := range callers {
		go func(i int) {
			defer done.Done()
			launched.Done()
			responses[i], errs[i] = callPendingDeploys(h, context.Background())
		}(i)
	}
	launched.Wait()
	<-started
	// Let the other callers join the in-flight build; a late caller would hit
	// the fresh cache instead, so the build count is one either way.
	time.Sleep(20 * time.Millisecond)
	close(release)
	done.Wait()

	if builds := src.buildCount(); builds != 1 {
		t.Fatalf("builds = %d, want 1 for %d concurrent calls", builds, callers)
	}
	for i := range callers {
		if errs[i] != nil {
			t.Fatalf("caller %d err = %v", i, errs[i])
		}
		if !reflect.DeepEqual(responses[i], responses[0]) {
			t.Fatalf("caller %d document differs:\ngot=%+v\nwant=%+v", i, responses[i], responses[0])
		}
		if !responses[i].GeneratedAt.Equal(base) {
			t.Fatalf("caller %d generated_at = %v, want %v", i, responses[i].GeneratedAt, base)
		}
	}
}

// (d) A failed build reaches its callers and is not cached.
func TestPendingDeploysFailedBuildIsNotCached(t *testing.T) {
	src := newDeployPendingTestStore()
	boom := errors.New("store unavailable")
	src.setFail(boom)
	release := make(chan struct{})
	started := make(chan struct{})
	src.block = release
	src.started = started
	h, clock := newDeployPendingTestHandler(src)
	base := clock.Now()

	const callers = 2
	errs := make([]error, callers)
	var done sync.WaitGroup
	done.Add(callers)
	go func() {
		defer done.Done()
		_, errs[0] = callPendingDeploys(h, context.Background())
	}()
	<-started
	go func() {
		defer done.Done()
		_, errs[1] = callPendingDeploys(h, context.Background())
	}()
	// Either the second caller joins this failing flight or starts its own
	// after it: both outcomes must deliver the error, and failedBuilds below
	// records what happened instead of assuming a scheduler timing.
	close(release)
	done.Wait()

	for i, err := range errs {
		if !errors.Is(err, boom) {
			t.Fatalf("caller %d err = %v, want %v", i, err, boom)
		}
	}
	failedBuilds := src.buildCount()
	if failedBuilds < 1 || failedBuilds > callers {
		t.Fatalf("builds during failure = %d, want 1 or %d", failedBuilds, callers)
	}

	// The failure was not cached: the next call builds again and succeeds.
	src.clearBlockAndFail()
	clock.Advance(time.Second)
	response, err := callPendingDeploys(h, context.Background())
	if err != nil {
		t.Fatalf("next call err = %v, want rebuild success", err)
	}
	if builds := src.buildCount(); builds != failedBuilds+1 {
		t.Fatalf("builds after failed call = %d, want %d", builds, failedBuilds+1)
	}
	if want := base.Add(time.Second); !response.GeneratedAt.Equal(want) {
		t.Fatalf("generated_at = %v, want %v", response.GeneratedAt, want)
	}
}

// (e) One caller canceling its context returns on cancellation while the build
// continues for a concurrent caller.
func TestPendingDeploysCanceledCallerDoesNotFailOthers(t *testing.T) {
	src := newDeployPendingTestStore()
	release := make(chan struct{})
	started := make(chan struct{})
	var unblockOnce sync.Once
	unblock := func() { unblockOnce.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	src.block = release
	src.started = started
	h, clock := newDeployPendingTestHandler(src)
	base := clock.Now()

	type contextKey struct{}
	ctxA, cancelA := context.WithCancel(context.WithValue(context.Background(), contextKey{}, "request-value"))
	defer cancelA()

	type result struct {
		response deployPendingResponse
		err      error
	}
	first := make(chan result, 1)
	go func() {
		response, err := callPendingDeploys(h, ctxA)
		first <- result{response, err}
	}()
	<-started
	cancelA()

	select {
	case firstResult := <-first:
		if !errors.Is(firstResult.err, context.Canceled) {
			t.Fatalf("canceled caller err = %v, want context.Canceled", firstResult.err)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("canceled caller kept waiting for the in-flight build")
	}

	// The build is still running after the first caller left; a concurrent
	// caller gets its result.
	second := make(chan result, 1)
	go func() {
		response, err := callPendingDeploys(h, context.Background())
		second <- result{response, err}
	}()
	unblock()
	secondResult := <-second
	if secondResult.err != nil {
		t.Fatalf("concurrent caller err = %v", secondResult.err)
	}
	if builds := src.buildCount(); builds != 1 {
		t.Fatalf("builds = %d, want 1", builds)
	}
	if len(secondResult.response.Services) != 1 || !secondResult.response.GeneratedAt.Equal(base) {
		t.Fatalf("concurrent caller document = %+v, want build generated_at %v", secondResult.response, base)
	}
	seen := src.seenContext()
	if seen == nil {
		t.Fatal("store saw no context")
	}
	if err := src.contextError(); err != nil {
		t.Fatalf("build context err during store read = %v, want cancellation removed", err)
	}
	if got := seen.Value(contextKey{}); got != "request-value" {
		t.Fatalf("build context lost request value: got %v", got)
	}
}

// A store mutation is visible through a fresh handler, while the original
// handler keeps serving its cached document for the remainder of the TTL.
func TestPendingDeploysCacheIsPerHandler(t *testing.T) {
	src := newDeployPendingTestStore()
	h, clock := newDeployPendingTestHandler(src)
	base := clock.Now()

	first, err := callPendingDeploys(h, context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Services) != 1 || len(first.Services[0].MergedSince) != 1 {
		t.Fatalf("initial document = %+v, want one merged task", first.Services)
	}
	src.setEvents(nil)
	clock.Advance(time.Second)

	cached, err := callPendingDeploys(h, context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if builds := src.buildCount(); builds != 1 {
		t.Fatalf("builds after mutation within TTL = %d, want 1", builds)
	}
	if !reflect.DeepEqual(cached, first) {
		t.Fatalf("cached document changed:\ngot=%+v\nwant=%+v", cached, first)
	}

	fresh := &Handler{deployStore: src}
	fresh.deployCache.now = clock.Now
	mutated, err := callPendingDeploys(fresh, context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if builds := src.buildCount(); builds != 2 {
		t.Fatalf("fresh handler builds = %d, want 2", builds)
	}
	if len(mutated.Services) != 1 || len(mutated.Services[0].MergedSince) != 0 {
		t.Fatalf("fresh handler document = %+v, want the mutated store state", mutated.Services)
	}
	if want := base.Add(time.Second); !mutated.GeneratedAt.Equal(want) {
		t.Fatalf("fresh handler generated_at = %v, want %v", mutated.GeneratedAt, want)
	}
}

// The detached build context is bounded so a stuck store read cannot hold the
// singleflight flight forever.
func TestPendingDeploysBuildContextIsBounded(t *testing.T) {
	src := newDeployPendingTestStore()
	h, _ := newDeployPendingTestHandler(src)
	if _, err := callPendingDeploys(h, context.Background()); err != nil {
		t.Fatal(err)
	}
	seen := src.seenContext()
	if seen == nil {
		t.Fatal("store saw no context")
	}
	deadline, ok := seen.Deadline()
	if !ok {
		t.Fatal("build context has no deadline; a stuck store read would hold the flight forever")
	}
	remaining := time.Until(deadline)
	if remaining <= 0 || remaining > time.Minute {
		t.Fatalf("build deadline is %v away, want within a minute", remaining)
	}
}

// A build past its deadline fails its caller, is not cached, and the next call
// rebuilds.
func TestPendingDeploysBuildTimeoutFailsAndIsNotCached(t *testing.T) {
	src := newDeployPendingTestStore()
	release := make(chan struct{})
	started := make(chan struct{})
	var unblockOnce sync.Once
	unblock := func() { unblockOnce.Do(func() { close(release) }) }
	t.Cleanup(unblock)
	src.block = release
	src.started = started
	h, clock := newDeployPendingTestHandler(src)
	h.deployCache.timeout = 25 * time.Millisecond
	base := clock.Now()

	done := make(chan error, 1)
	go func() {
		_, err := callPendingDeploys(h, context.Background())
		done <- err
	}()
	<-started
	var err error
	select {
	case err = <-done:
	case <-time.After(2 * time.Second):
		t.Fatal("build did not fail on its timeout")
	}
	if !errors.Is(err, context.DeadlineExceeded) {
		t.Fatalf("timed-out build err = %v, want context.DeadlineExceeded", err)
	}
	unblock()
	if builds := src.buildCount(); builds != 1 {
		t.Fatalf("builds for timed-out build = %d, want 1", builds)
	}
	if ctxErr := src.contextError(); !errors.Is(ctxErr, context.DeadlineExceeded) {
		t.Fatalf("store context err = %v, want context.DeadlineExceeded", ctxErr)
	}

	src.clearBlockAndFail()
	clock.Advance(time.Second)
	response, err := callPendingDeploys(h, context.Background())
	if err != nil {
		t.Fatalf("next call err = %v, want rebuild success", err)
	}
	if builds := src.buildCount(); builds != 2 {
		t.Fatalf("builds after timed-out call = %d, want 2", builds)
	}
	if want := base.Add(time.Second); !response.GeneratedAt.Equal(want) {
		t.Fatalf("generated_at = %v, want %v", response.GeneratedAt, want)
	}
}
