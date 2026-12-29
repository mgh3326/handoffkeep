package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"io"
	"strings"
	"testing"
	"time"
)

// A migration holds its lock on one pinned session, so a cleanup statement the
// server never answers must time out, and the session must not be pooled again.
func TestMySQLMigrationCleanupIsBounded(t *testing.T) {
	for _, tc := range []struct {
		name, stall string
		run         func(context.Context, *sql.DB) error
	}{
		{"synced step token reset", "SET @hk_txn = NULL", func(ctx context.Context, db *sql.DB) error {
			conn, err := db.Conn(ctx)
			if err != nil {
				return err
			}
			defer conn.Close()
			return execMySQLStep(ctx, conn, mysqlSynced("tasks", "UPDATE tasks SET lane=lane"))
		}},
		{"migration lock release", "RELEASE_LOCK", func(ctx context.Context, db *sql.DB) error {
			return migrateMySQL(ctx, db, nil)
		}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Parallel()
			fake := &stallingSession{stall: tc.stall, unblock: make(chan struct{}), closed: make(chan struct{}, 1)}
			db := sql.OpenDB(fake)
			t.Cleanup(func() { _ = db.Close() })
			// Runs before db.Close, so an unbounded statement cannot hang the run.
			t.Cleanup(func() { close(fake.unblock) })
			done := make(chan error, 1)
			go func() { done <- tc.run(context.Background(), db) }()
			select {
			case err := <-done:
				if err != nil {
					t.Fatalf("run = %v", err)
				}
			case <-time.After(10 * time.Second):
				t.Fatalf("%s has no time limit", tc.name)
			}
			select {
			case <-fake.closed:
			default:
				t.Fatal("the session with an unfinished cleanup went back to the pool")
			}
		})
	}
}

// stallingSession is a one-session MySQL that never answers the statement
// containing stall, until its context ends or the test unblocks it.
type stallingSession struct {
	stall   string
	unblock chan struct{}
	closed  chan struct{}
}

func (s *stallingSession) Connect(context.Context) (driver.Conn, error) { return s, nil }
func (s *stallingSession) Driver() driver.Driver                        { return lockResultDriver{} }
func (s *stallingSession) Prepare(string) (driver.Stmt, error)          { return nil, driver.ErrSkip }
func (s *stallingSession) Begin() (driver.Tx, error)                    { return s, nil }
func (s *stallingSession) Commit() error                                { return nil }
func (s *stallingSession) Rollback() error                              { return nil }
func (s *stallingSession) Close() error {
	s.closed <- struct{}{}
	return nil
}

func (s *stallingSession) wait(ctx context.Context, query string) error {
	if !strings.Contains(query, s.stall) {
		return nil
	}
	select {
	case <-ctx.Done():
		return ctx.Err()
	case <-s.unblock:
		return nil
	}
}

func (s *stallingSession) ExecContext(ctx context.Context, query string, _ []driver.NamedValue) (driver.Result, error) {
	return driver.RowsAffected(0), s.wait(ctx, query)
}

// Every query here reads one value: GET_LOCK answers 1, and each EXISTS says
// that nothing is applied or pending.
func (s *stallingSession) QueryContext(ctx context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	if err := s.wait(ctx, query); err != nil {
		return nil, err
	}
	value := int64(0)
	if strings.Contains(query, "_LOCK(") {
		value = 1
	}
	return &stallingRows{value: value}, nil
}

type stallingRows struct {
	value int64
	read  bool
}

func (*stallingRows) Columns() []string { return []string{"value"} }
func (*stallingRows) Close() error      { return nil }
func (r *stallingRows) Next(dest []driver.Value) error {
	if r.read {
		return io.EOF
	}
	r.read = true
	dest[0] = r.value
	return nil
}
