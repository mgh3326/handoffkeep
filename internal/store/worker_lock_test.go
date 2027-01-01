package store

import (
	"context"
	"fmt"
	"testing"
	"time"
)

func TestWorkerLeaseDetectsTerminatedSession(t *testing.T) {
	s := mysqlSchemaStore(t)
	lease, held, err := s.TryWorkerLock(t.Context(), HubForwardWorkerLock)
	if err != nil || !held {
		t.Fatalf("held=%v err=%v", held, err)
	}
	defer lease.Release()
	var pid int64
	if err := lease.mysqlConn.QueryRowContext(t.Context(), `SELECT CONNECTION_ID()`).Scan(&pid); err != nil {
		t.Fatal(err)
	}
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	lost := make(chan error, 1)
	go func() { lost <- lease.Watch(ctx) }()
	if _, err := s.mysqlPool.ExecContext(t.Context(), fmt.Sprintf("KILL %d", pid)); err != nil {
		t.Fatalf("terminate: %v", err)
	}
	select {
	case err := <-lost:
		if err == nil || err == context.Canceled {
			t.Fatalf("watch error=%v", err)
		}
	case <-time.After(6 * time.Second):
		t.Fatal("watch did not detect the terminated session")
	}
}

func TestWorkerLeaseReleaseIsIdempotent(t *testing.T) {
	s := mysqlSchemaStore(t)
	lease, held, err := s.TryWorkerLock(t.Context(), HubForwardWorkerLock)
	if err != nil || !held {
		t.Fatalf("held=%v err=%v", held, err)
	}
	lease.Release()
	lease.Release()
	again, held, err := s.TryWorkerLock(t.Context(), HubForwardWorkerLock)
	if err != nil || !held {
		t.Fatalf("after double release: held=%v err=%v", held, err)
	}
	again.Release()
	again.Release()
}
