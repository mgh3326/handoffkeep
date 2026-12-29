//go:build mysql

package store

import (
	"github.com/mgh3326/handoffkeep/internal/testdb"
	"testing"
)

func TestMySQLCheckRuns(t *testing.T) {
	s, err := Open(t.Context(), testdb.MySQLDatabase(t))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	exerciseCheckRuns(t, s)
}
