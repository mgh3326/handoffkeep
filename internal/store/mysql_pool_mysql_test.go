//go:build mysql

package store

import (
	"context"
	"errors"
	"fmt"
	"sync"
	"testing"
	"time"

	"github.com/mgh3326/handoffkeep/internal/testdb"
)

func TestMySQLPoolOpensWithLimits(t *testing.T) {
	url := testdb.MySQLDatabase(t)
	for _, open := range []struct {
		name string
		open func(context.Context, string) (*Store, error)
	}{
		{"Open", Open},
		{"OpenServing", OpenServing},
		{"OpenReadOnly", OpenReadOnly},
	} {
		s, err := open.open(t.Context(), url)
		if err != nil {
			t.Fatalf("%s: %v", open.name, err)
		}
		t.Cleanup(s.Close)
		if got := s.mysqlPool.Stats().MaxOpenConnections; got != 40 {
			t.Fatalf("%s: MaxOpenConnections=%d, want 40", open.name, got)
		}
	}
}

// TestMySQLPoolBurstOfJobReadsWaits is the hub's start: many job reads at once.
// Without the cap the pool never counts a wait, so the WaitCount check fails.
func TestMySQLPoolBurstOfJobReadsWaits(t *testing.T) {
	s, err := OpenServing(t.Context(), testdb.MySQLDatabase(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	const jobID = "hk9696-burst"
	if _, _, err := s.ClaimJob(t.Context(), Job{JobID: jobID, Host: "test-host", CreatedBy: "pool-test"}); err != nil {
		t.Fatal(err)
	}

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	const callers = 300
	start := make(chan struct{})
	errs := make(chan error, callers)
	for range callers {
		go func() {
			<-start
			_, found, err := s.GetJob(ctx, jobID)
			if err == nil && !found {
				err = errors.New("job not found")
			}
			errs <- err
		}()
	}
	before := s.mysqlPool.Stats().WaitCount
	close(start)
	peak := 0
	for done := 0; done < callers; {
		select {
		case err := <-errs:
			if err != nil {
				t.Fatalf("GetJob: %v", err)
			}
			done++
		default:
			time.Sleep(100 * time.Microsecond)
		}
		peak = max(peak, s.mysqlPool.Stats().OpenConnections)
	}
	if peak > 40 {
		t.Fatalf("peak open connections=%d, want at most 40", peak)
	}
	if s.mysqlPool.Stats().WaitCount == before {
		t.Fatalf("no caller waited for a connection (peak=%d): the pool is not capped", peak)
	}
}

// TestMySQLPoolOneCapResolvedChatConflictDoesNotDeadlock proves the resolved
// question path reads on its open transaction when no row transitions.
func TestMySQLPoolOneCapResolvedChatConflictDoesNotDeadlock(t *testing.T) {
	s, err := Open(t.Context(), testdb.MySQLDatabase(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	question := fmt.Sprintf("Q-%s-969601", time.Now().UTC().Format("20060102"))
	if _, _, err := s.UpsertChatQuestion(t.Context(), ChatQuestion{ID: question, Lane: "desk-lane", Body: "pool cap?"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TransitionChatQuestion(t.Context(), question, "resolved", "desk"); err != nil {
		t.Fatal(err)
	}
	s.mysqlPool.SetMaxOpenConns(1)
	s.mysqlPool.SetMaxIdleConns(1)

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	_, err = s.TransitionChatQuestion(ctx, question, "withdrawn", "desk")
	if !errors.Is(err, ErrChatQuestionConflict) {
		t.Fatalf("TransitionChatQuestion: got %v, want ErrChatQuestionConflict (context: %v)", err, ctx.Err())
	}
}

// TestMySQLPoolSmallCapDoesNotDeadlock runs more callers than the pool holds
// through paths that keep a transaction open. A path that asked the pool for a
// second connection would hang until ctx ends.
func TestMySQLPoolSmallCapDoesNotDeadlock(t *testing.T) {
	s, err := Open(t.Context(), testdb.MySQLDatabase(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	const poolCap, callers = 2, 12
	s.mysqlPool.SetMaxOpenConns(poolCap)
	s.mysqlPool.SetMaxIdleConns(poolCap)

	ctx, cancel := context.WithTimeout(t.Context(), time.Minute)
	defer cancel()
	concurrently := func(name string, call func(i int) error) {
		t.Helper()
		var wg sync.WaitGroup
		start := make(chan struct{})
		errs := make([]error, callers)
		for i := range callers {
			wg.Add(1)
			go func() {
				defer wg.Done()
				<-start
				errs[i] = call(i)
			}()
		}
		close(start)
		wg.Wait()
		for i, err := range errs {
			if err != nil {
				t.Fatalf("%s caller %d: %v (context: %v)", name, i, err, ctx.Err())
			}
		}
	}

	tasks := make([]int64, callers)
	concurrently("task create", func(i int) error {
		x, err := s.CreateTask(ctx, Task{Lane: "pool-cap", Title: fmt.Sprintf("pool cap task %d", i), Kind: "implement", Priority: 5, CreatedBy: "pool-test", Project: projectPtr(testProjectName)})
		tasks[i] = x.ID
		return err
	})
	concurrently("task transition", func(i int) error {
		_, err := s.TransitionTask(ctx, tasks[i], StateUnstarted, "pool-test", "ready", nil, "")
		return err
	})
}
