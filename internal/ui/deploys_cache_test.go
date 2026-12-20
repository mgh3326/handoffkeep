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
			return nil, ctx.Err()
		}
	}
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

func (s *deployPendingTestStore) seenContext() context.Context {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.ctxSeen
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

// (d) A failed build reaches every waiting caller and is not cached.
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
	var launched sync.WaitGroup
	var done sync.WaitGroup
	launched.Add(callers)
	done.Add(callers)
	for i := range callers {
		go func(i int) {
			defer done.Done()
			launched.Done()
			_, errs[i] = callPendingDeploys(h, context.Background())
		}(i)
	}
	launched.Wait()
	<-started
	time.Sleep(20 * time.Millisecond)
	close(release)
	done.Wait()

	for i, err := range errs {
		if !errors.Is(err, boom) {
			t.Fatalf("waiting caller %d err = %v, want %v", i, err, boom)
		}
	}
	if builds := src.buildCount(); builds != 1 {
		t.Fatalf("builds for failing flight = %d, want 1", builds)
	}

	// The failure was not cached: the next call builds again and succeeds.
	src.clearBlockAndFail()
	clock.Advance(time.Second)
	response, err := callPendingDeploys(h, context.Background())
	if err != nil {
		t.Fatalf("next call err = %v, want rebuild success", err)
	}
	if builds := src.buildCount(); builds != 2 {
		t.Fatalf("builds after failed call = %d, want 2", builds)
	}
	if want := base.Add(time.Second); !response.GeneratedAt.Equal(want) {
		t.Fatalf("generated_at = %v, want %v", response.GeneratedAt, want)
	}
}

// (e) One caller canceling its context does not fail a concurrent caller.
func TestPendingDeploysCanceledCallerDoesNotFailOthers(t *testing.T) {
	src := newDeployPendingTestStore()
	release := make(chan struct{})
	started := make(chan struct{})
	src.block = release
	src.started = started
	h, _ := newDeployPendingTestHandler(src)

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

	second := make(chan result, 1)
	go func() {
		response, err := callPendingDeploys(h, context.Background())
		second <- result{response, err}
	}()
	time.Sleep(20 * time.Millisecond)
	close(release)

	firstResult := <-first
	if firstResult.err != nil {
		t.Fatalf("canceled caller err = %v", firstResult.err)
	}
	secondResult := <-second
	if secondResult.err != nil {
		t.Fatalf("concurrent caller err = %v", secondResult.err)
	}
	if builds := src.buildCount(); builds != 1 {
		t.Fatalf("builds = %d, want 1", builds)
	}
	if !reflect.DeepEqual(firstResult.response, secondResult.response) {
		t.Fatalf("callers got different documents:\nfirst=%+v\nsecond=%+v", firstResult.response, secondResult.response)
	}
	seen := src.seenContext()
	if seen == nil {
		t.Fatal("store saw no context")
	}
	if seen.Err() != nil {
		t.Fatalf("build context err = %v, want cancellation removed", seen.Err())
	}
	if got := seen.Value(contextKey{}); got != "request-value" {
		t.Fatalf("build context lost request value: got %v", got)
	}
}
