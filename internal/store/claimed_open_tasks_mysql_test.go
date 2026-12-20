//go:build mysql

package store

import (
	"testing"

	"github.com/mgh3326/handoffkeep/internal/testdb"
)

// The MySQL leg of the claimed_open_tasks tests: each top-level test runs
// again on a fresh MySQL database when built with -tags=mysql.
func init() {
	claimedOpenTasksMySQLStore = func(t *testing.T, _ string) *Store {
		t.Helper()
		s, err := Open(t.Context(), testdb.MySQLDatabase(t))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(s.Close)
		return s
	}
}
