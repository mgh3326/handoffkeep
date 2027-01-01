//go:build mysql

package store

import (
	"context"
	"errors"
	"testing"
	"time"

	"github.com/mgh3326/handoffkeep/internal/testdb"
)

// With every pooled connection held, a write whose context is canceled returns
// that context's error at once. BEGIN used to run on a context that never ends,
// so the write waited for a connection without end; on main this test fails
// when its one-second bound expires.
func TestMySQLWriteWithCancelledContextReturnsWhenPoolIsHeld(t *testing.T) {
	s, err := Open(t.Context(), testdb.MySQLDatabase(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	const poolCap = 2
	s.mysqlPool.SetMaxOpenConns(poolCap)
	s.mysqlPool.SetMaxIdleConns(poolCap)
	for range poolCap {
		conn, err := s.mysqlPool.Conn(t.Context())
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { _ = conn.Close() })
	}

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	done := make(chan error, 1)
	go func() {
		_, err := s.LeaseQuota(ctx, quotaTestKey, "client", "holder", 60)
		done <- err
	}()
	cancel()
	select {
	case err := <-done:
		if !errors.Is(err, context.Canceled) {
			t.Fatalf("LeaseQuota with a canceled context: got %v, want context.Canceled", err)
		}
	case <-time.After(time.Second):
		t.Fatal("LeaseQuota with a canceled context still waits for a pooled connection after 1s")
	}
}

// A transaction whose context is canceled midway is rolled back by database/sql,
// its statements fail with the context's error, and its connection goes back to
// the pool usable. A pool of one makes the connection reuse observable.
func TestMySQLCanceledTransactionRollsBackAndReleasesConnection(t *testing.T) {
	s, err := Open(t.Context(), testdb.MySQLDatabase(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	s.mysqlPool.SetMaxOpenConns(1)
	s.mysqlPool.SetMaxIdleConns(1)

	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	tx, err := s.db().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	var one int
	if err := tx.QueryRow(ctx, "SELECT 1").Scan(&one); err != nil {
		t.Fatalf("statement before cancel: %v", err)
	}
	cancel()

	// database/sql rolls the transaction back once its context ends, and that
	// returns the only connection to the pool.
	deadline := time.Now().Add(5 * time.Second)
	for s.mysqlPool.Stats().InUse != 0 {
		if time.Now().After(deadline) {
			t.Fatalf("canceled transaction still holds its connection: in use=%d", s.mysqlPool.Stats().InUse)
		}
		time.Sleep(10 * time.Millisecond)
	}
	if _, err := tx.Exec(ctx, "SELECT 1"); err == nil {
		t.Fatal("statement on a canceled transaction succeeded")
	}
	_ = tx.Rollback(ctx)

	reuse, reuseCancel := context.WithTimeout(t.Context(), time.Second)
	defer reuseCancel()
	if err := s.db().QueryRow(reuse, "SELECT 1").Scan(&one); err != nil {
		t.Fatalf("connection not reusable after rollback: %v", err)
	}
}
