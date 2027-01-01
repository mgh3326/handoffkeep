package mcp

import (
	"context"
	"testing"

	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/mgh3326/handoffkeep/internal/store"
	"github.com/mgh3326/handoffkeep/internal/testdb"
)

// The tests of the copy to YouTrack stay on PostgreSQL until the copy's future
// is decided (hk 12352; design/2027-01-01/hk-postgres-removal, slice 5).
func newPostgresOperatorStore(t *testing.T) *store.Store {
	t.Helper()
	_, url := testdb.Schema(t, "mcp_youtrack_copy")
	st, err := store.Open(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	return st
}

func newPostgresOperatorStoreWithPool(t *testing.T) (*store.Store, *pgxpool.Pool) {
	t.Helper()
	_, url := testdb.Schema(t, "mcp_youtrack_copy_pool")
	st, err := store.Open(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	pool, err := pgxpool.New(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return st, pool
}
