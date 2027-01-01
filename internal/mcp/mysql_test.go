package mcp

import (
	"context"
	"database/sql"
	"os"
	"testing"

	"github.com/mgh3326/handoffkeep/internal/mysqlurl"
	"github.com/mgh3326/handoffkeep/internal/store"
	"github.com/mgh3326/handoffkeep/internal/testdb"
)

// One pool of migrated MySQL databases for this package's tests.
var databases = testdb.NewMySQLPool(func(ctx context.Context, url string) error {
	st, err := store.Open(ctx, url)
	if err == nil {
		st.Close()
	}
	return err
})

func TestMain(m *testing.M) { os.Exit(databases.Run(m)) }

// testMySQLDB opens a direct handle on the leased database, for the rows a
// test seeds or checks without a store call.
func testMySQLDB(t *testing.T, url string) *sql.DB {
	t.Helper()
	cfg, err := mysqlurl.Parse(url)
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}

// clearPendingSync removes the sync_log rows a raw write left without a
// sync_id; only the store's own write path assigns sync_id at commit.
func clearPendingSync(t *testing.T, db *sql.DB) {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), "DELETE FROM sync_log WHERE sync_id IS NULL"); err != nil {
		t.Fatal(err)
	}
}
