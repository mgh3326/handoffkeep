package store

import (
	"context"
	"errors"
	"fmt"
	"net"
	"sync/atomic"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"

	"github.com/mgh3326/handoffkeep/internal/mysqlurl"
)

func TestProbeNewConnectionSucceedsOnTestDB(t *testing.T) {
	s := mysqlSchemaStore(t)
	if err := s.ProbeNewConnection(t.Context()); err != nil {
		t.Fatalf("ProbeNewConnection on a working store: %v", err)
	}
}

// The probe must dial, not reuse a pooled connection. The pool keeps a working
// idle connection while every new dial is refused; the probe has to fail then,
// and succeed (with a dial) once new dials work again. A dial refused by a real
// address is reported too, though the pool was opened earlier.
func TestProbeNewConnectionDialsInsteadOfReusingThePool(t *testing.T) {
	ctx := t.Context()
	cfg, err := mysqlurl.Parse(databases.Database(t))
	if err != nil {
		t.Fatal(err)
	}
	var dials atomic.Int32
	var refuse atomic.Bool
	// The network name routes this DSN's dials through the counter below.
	network := fmt.Sprintf("hk-probe-test-%d", time.Now().UnixNano())
	mysql.RegisterDialContext(network, func(ctx context.Context, addr string) (net.Conn, error) {
		dials.Add(1)
		if refuse.Load() {
			return nil, errors.New("dial refused by test")
		}
		return (&net.Dialer{}).DialContext(ctx, "tcp", addr)
	})
	t.Cleanup(func() { mysql.DeregisterDialContext(network) })
	cfg.Net = network
	dsn := cfg.FormatDSN()
	db, err := openMySQLDB(dsn)
	if err != nil {
		t.Fatal(err)
	}
	s := &Store{mysqlPool: db, mysqlDSN: dsn, dialect: mysqlDialect, queries: sqlQuerier{db}}
	t.Cleanup(s.Close)

	// Leave one idle connection in the pool, then refuse every new dial.
	if _, err := db.ExecContext(ctx, "SELECT 1"); err != nil {
		t.Fatal(err)
	}
	refuse.Store(true)
	if _, err := db.ExecContext(ctx, "SELECT 1"); err != nil {
		t.Fatalf("pooled query should still use its idle connection: %v", err)
	}
	if err := s.ProbeNewConnection(ctx); err == nil {
		t.Fatal("probe passed while every new dial is refused: it reused a pooled connection")
	}

	refuse.Store(false)
	before := dials.Load()
	if err := s.ProbeNewConnection(ctx); err != nil {
		t.Fatalf("probe after dials recover: %v", err)
	}
	if dials.Load() == before {
		t.Fatal("probe succeeded without dialling a new connection")
	}

	s.mysqlDSN = "probe:probe@tcp(127.0.0.1:1)/probe?timeout=1s"
	if err := s.ProbeNewConnection(ctx); err == nil {
		t.Fatal("ProbeNewConnection succeeded against a refused address")
	}
}
