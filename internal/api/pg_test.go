package api

import (
	"context"
	"net/http/httptest"
	"testing"

	"github.com/mgh3326/handoffkeep/internal/store"
	"github.com/mgh3326/handoffkeep/internal/testdb"
)

// pgAPIServer runs the Server on a throwaway PostgreSQL schema for the tests
// of the YouTrack copy, which stay on PostgreSQL until that code's fate is
// decided (hk 12353).
func pgAPIServer(t *testing.T, prefix string) (*httptest.Server, *store.Store) {
	t.Helper()
	_, dbURL := testdb.Schema(t, prefix)
	st, err := store.Open(context.Background(), dbURL)
	if err != nil {
		t.Fatal(err)
	}
	h := httptest.NewServer(Server{Service: Service{Store: st}, Tokens: Tokens{"tester": "tok"}}.Handler())
	t.Cleanup(h.Close)
	t.Cleanup(st.Close)
	return h, st
}
