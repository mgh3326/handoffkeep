package ui

import (
	"context"
	"database/sql"
	"os"
	"testing"

	"github.com/mgh3326/handoffkeep/internal/mysqlurl"
	"github.com/mgh3326/handoffkeep/internal/store"
	"github.com/mgh3326/handoffkeep/internal/testdb"
)

// databases is the package's one MySQL pool. Every DB-backed test of this
// package (except tests of the YouTrack copy, kept on PostgreSQL) leases a
// clean migrated database from it and closes its store and connections before
// the lease is returned.
var databases = testdb.NewMySQLPool(func(ctx context.Context, url string) error {
	st, err := store.Open(ctx, url)
	if err == nil {
		st.Close()
	}
	return err
})

func TestMain(m *testing.M) { os.Exit(databases.Run(m)) }

// openTestDB opens the one raw session a test seeds through. The cleanup runs
// before the lease cleanup because it is registered after the lease. The
// session sets @hk_bulk_load=1 so raw setup writes skip the sync triggers, as
// the copy tool's bulk load does; without it a MySQL write on a synced table
// leaves a sync_log row with no sync_id and the lease cleanup refuses it.
func openTestDB(t *testing.T, url string) *sql.DB {
	t.Helper()
	cfg, err := mysqlurl.Parse(url)
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		t.Fatal(err)
	}
	db.SetMaxOpenConns(1)
	if _, err := db.ExecContext(context.Background(), "SET @hk_bulk_load=1"); err != nil {
		db.Close()
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	return db
}
