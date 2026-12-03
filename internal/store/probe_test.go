package store

import (
	"context"
	"errors"
	"net"
	"sync/atomic"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgh3326/handoffkeep/internal/testdb"
)

func TestProbeNewConnectionSucceedsOnTestDB(t *testing.T) {
	s := schemaStore(t, "readyz_probe")
	if err := s.ProbeNewConnection(t.Context()); err != nil {
		t.Fatalf("ProbeNewConnection on a working store: %v", err)
	}
}

// The probe must dial, not reuse a pooled connection. The pool keeps a working
// idle connection while every new dial is refused; the probe has to fail then,
// and succeed (with a dial) once new dials work again.
func TestProbeNewConnectionDialsInsteadOfReusingThePool(t *testing.T) {
	ctx := t.Context()
	cfg, err := pgxpool.ParseConfig(testdb.URL(t))
	if err != nil {
		t.Fatal(err)
	}
	var dials atomic.Int32
	var refuse atomic.Bool
	dialTCP := cfg.ConnConfig.DialFunc
	cfg.ConnConfig.DialFunc = func(ctx context.Context, network, addr string) (net.Conn, error) {
		dials.Add(1)
		if refuse.Load() {
			return nil, errors.New("dial refused by test")
		}
		return dialTCP(ctx, network, addr)
	}
	pool, err := pgxpool.NewWithConfig(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	s := &Store{pool: pool}
	t.Cleanup(s.Close)

	// Leave one idle connection in the pool, then refuse every new dial.
	if _, err := pool.Exec(ctx, "SELECT 1"); err != nil {
		t.Fatal(err)
	}
	refuse.Store(true)
	if _, err := pool.Exec(ctx, "SELECT 1"); err != nil {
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
}
