package main

import (
	"context"
	"fmt"
	"net/http"
	"net/http/httptest"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mgh3326/handoffkeep/internal/hubforward"
	"github.com/mgh3326/handoffkeep/internal/store"
)

type observedWorkerLocker struct {
	*store.Store
	attempts chan bool
}

func (l observedWorkerLocker) TryWorkerLock(ctx context.Context, id store.WorkerLock) (*store.WorkerLease, bool, error) {
	lease, held, err := l.Store.TryWorkerLock(ctx, id)
	l.attempts <- held
	return lease, held, err
}

// namedWorkerLocker records the lock name of the lease a worker really holds,
// on the connection the MySQL lock lookup can name.
type namedWorkerLocker struct {
	*store.Store
	acquired chan string
}

func (l namedWorkerLocker) TryWorkerLock(ctx context.Context, id store.WorkerLock) (*store.WorkerLease, bool, error) {
	lease, held, err := l.Store.TryWorkerLock(ctx, id)
	if held && lease != nil {
		select {
		case l.acquired <- lease.LockName():
		default:
		}
	}
	return lease, held, err
}

type countedWorker struct {
	started    chan int
	number     int
	active     *atomic.Int32
	duplicates *atomic.Int32
	effect     func(context.Context) error
	errors     chan error
}

func (w countedWorker) Run(ctx context.Context) {
	if w.active.Add(1) != 1 {
		w.duplicates.Add(1)
	}
	w.errors <- w.effect(ctx)
	w.started <- w.number
	<-ctx.Done()
	w.active.Add(-1)
}

func TestSingletonServeWorkers(t *testing.T) {
	for _, tc := range []struct {
		name string
		id   store.WorkerLock
	}{
		{"hub forwarder", store.HubForwardWorkerLock},
		{"drift delivery", store.DriftWorkerLock},
	} {
		t.Run(tc.name, func(t *testing.T) {
			url := databases.Database(t)
			st, err := store.Open(t.Context(), url)
			if err != nil {
				t.Fatal(err)
			}
			defer st.Close()
			var posts atomic.Int32
			effect := func(context.Context) error { return nil }
			check := func() {}
			if tc.id == store.HubForwardWorkerLock {
				conn := openTestDB(t, url)
				if _, err := conn.ExecContext(t.Context(), `INSERT INTO notification_outbox(kind,target_lane,event_id,text,created_at) VALUES('dots_followup','operator-desk','singleton-test-1','[dots-watch] test',NOW(6))`); err != nil {
					t.Fatal(err)
				}
				server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
					posts.Add(1)
					w.WriteHeader(http.StatusCreated)
					fmt.Fprint(w, `{"id":1}`)
				}))
				defer server.Close()
				effect = func(ctx context.Context) error {
					f := hubforward.Forwarder{Store: st, URL: server.URL, Token: "test", Cutoff: time.Now().UTC().Add(-time.Hour)}
					_, failed, err := f.Once(ctx)
					if err != nil {
						return err
					}
					if failed != 0 {
						return fmt.Errorf("forward failed")
					}
					return nil
				}
				check = func() {
					if got := posts.Load(); got != 1 {
						t.Fatalf("posts=%d", got)
					}
				}
			}
			locker := observedWorkerLocker{Store: st, attempts: make(chan bool, 100)}
			started := make(chan int, 2)
			errs := make(chan error, 2)
			var active, duplicates atomic.Int32
			ctx1, cancel1 := context.WithCancel(t.Context())
			defer cancel1()
			ctx2, cancel2 := context.WithCancel(t.Context())
			defer cancel2()
			done := make(chan struct{}, 2)
			for i, ctx := range []context.Context{ctx1, ctx2} {
				w := singletonWorker{store: locker, id: tc.id, interval: 10 * time.Millisecond, worker: countedWorker{started: started, number: i, active: &active, duplicates: &duplicates, effect: effect, errors: errs}}
				go func() { w.Run(ctx); done <- struct{}{} }()
			}
			var first int
			select {
			case first = <-started:
			case <-time.After(10 * time.Second):
				t.Fatal("worker did not start")
			}
			if err := <-errs; err != nil {
				t.Fatal(err)
			}
			// Both workers have attempted the real Postgres lock while the winner runs.
			for acquired, refused := false, false; !acquired || !refused; {
				select {
				case held := <-locker.attempts:
					if held {
						acquired = true
					} else {
						refused = true
					}
				case <-time.After(5 * time.Second):
					t.Fatal("workers did not contend")
				}
			}
			if got := active.Load(); got != 1 || duplicates.Load() != 0 {
				t.Fatalf("active=%d duplicates=%d", got, duplicates.Load())
			}
			check()
			if first == 0 {
				cancel1()
			} else {
				cancel2()
			}
			select {
			case second := <-started:
				if second == first {
					t.Fatal("same worker took over")
				}
			case <-time.After(5 * time.Second):
				t.Fatal("standby did not take over")
			}
			if err := <-errs; err != nil {
				t.Fatal(err)
			}
			cancel1()
			cancel2()
			<-done
			<-done
			if duplicates.Load() != 0 {
				t.Fatalf("duplicate concurrent effects: %d", duplicates.Load())
			}
		})
	}
}

type cancellationWorker struct{ started, stopped chan struct{} }

func (w cancellationWorker) Run(ctx context.Context) {
	close(w.started)
	<-ctx.Done()
	close(w.stopped)
}

func TestSingletonWorkerStopsOnLockSessionLoss(t *testing.T) {
	url := databases.Database(t)
	st, err := store.Open(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	started, stopped, done := make(chan struct{}), make(chan struct{}), make(chan struct{})
	acquired := make(chan string, 1)
	w := singletonWorker{store: namedWorkerLocker{Store: st, acquired: acquired}, id: store.TaskThreadWorkerLock, worker: cancellationWorker{started: started, stopped: stopped}}
	go func() { w.Run(ctx); close(done) }()
	select {
	case <-started:
	case <-time.After(10 * time.Second):
		t.Fatal("worker did not start")
	}
	var lockName string
	select {
	case lockName = <-acquired:
	case <-time.After(10 * time.Second):
		t.Fatal("worker acquired no lock")
	}
	conn := openTestDB(t, url)
	var pid int64
	deadline := time.Now().Add(5 * time.Second)
	for {
		if err := conn.QueryRowContext(t.Context(), `SELECT IFNULL(IS_USED_LOCK(?),0)`, lockName).Scan(&pid); err != nil {
			t.Fatal(err)
		}
		if pid != 0 {
			break
		}
		if time.Now().After(deadline) {
			t.Fatalf("lock %q has no holder", lockName)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := conn.ExecContext(t.Context(), fmt.Sprintf("KILL %d", pid)); err != nil {
		t.Fatal(err)
	}
	select {
	case <-stopped:
	case <-time.After(6 * time.Second):
		t.Fatal("worker did not stop after lock loss")
	}
	cancel()
	<-done
}
