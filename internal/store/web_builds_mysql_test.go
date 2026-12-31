//go:build mysql

package store

import (
	"testing"

	"github.com/mgh3326/handoffkeep/internal/testdb"
)

func TestMySQLWebBuilds(t *testing.T) {
	open := func(t *testing.T) *Store {
		s, err := Open(t.Context(), testdb.MySQLDatabase(t))
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(s.Close)
		return s
	}
	t.Run("register", func(t *testing.T) { exerciseWebBuilds(t, open(t)) })
	t.Run("concurrent", func(t *testing.T) { exerciseWebBuildsConcurrent(t, open(t)) })
}
