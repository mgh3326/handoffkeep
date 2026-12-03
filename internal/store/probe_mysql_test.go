//go:build mysql

package store

import (
	"testing"

	"github.com/mgh3326/handoffkeep/internal/testdb"
)

func TestMySQLProbeNewConnectionSucceeds(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, testdb.MySQLDatabase(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	if err := s.ProbeNewConnection(ctx); err != nil {
		t.Fatalf("ProbeNewConnection on MySQL: %v", err)
	}
}

// A dial that fails is reported, even though the pool was opened earlier and
// may hold working connections.
func TestMySQLProbeNewConnectionReportsADialFailure(t *testing.T) {
	ctx := t.Context()
	s, err := Open(ctx, testdb.MySQLDatabase(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	s.mysqlDSN = "probe:probe@tcp(127.0.0.1:1)/probe?timeout=1s"
	if err := s.ProbeNewConnection(ctx); err == nil {
		t.Fatal("ProbeNewConnection succeeded against a refused address")
	}
}
