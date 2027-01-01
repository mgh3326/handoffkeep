package tests

import (
	"context"
	"database/sql"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/mgh3326/handoffkeep/internal/mysqlurl"
	"github.com/mgh3326/handoffkeep/internal/store"
	"github.com/mgh3326/handoffkeep/internal/testdb"
)

// databases is the package's one MySQL pool. Every DB-backed test of this
// package (except tests of the copy to YouTrack, kept on PostgreSQL) leases a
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

var (
	testDatabasesMu sync.Mutex
	testDatabases   = map[*testing.T]string{}
)

// testDatabase returns the one MySQL database leased for t. Every helper of a
// test uses this URL so the store and any raw setup session share one lease;
// asking again for the same test returns the same database.
func testDatabase(t *testing.T) string {
	t.Helper()
	testDatabasesMu.Lock()
	defer testDatabasesMu.Unlock()
	if url, ok := testDatabases[t]; ok {
		return url
	}
	url := databases.Database(t)
	testDatabases[t] = url
	t.Cleanup(func() {
		testDatabasesMu.Lock()
		delete(testDatabases, t)
		testDatabasesMu.Unlock()
	})
	return url
}

// openTestDB opens the one raw session a test seeds through. The cleanup runs
// before the lease cleanup because it is registered after the lease. The
// session sets @hk_bulk_load=1 so raw setup writes skip the sync and
// append-only triggers, as the copy tool's bulk load does; without it a MySQL
// write on a synced table leaves a sync_log row with no sync_id and the lease
// cleanup refuses it.
func openTestDB(t *testing.T, url string) *sql.DB {
	t.Helper()
	db := openRawTestDB(t, url)
	if _, err := db.ExecContext(context.Background(), "SET @hk_bulk_load=1"); err != nil {
		db.Close()
		t.Fatal(err)
	}
	return db
}

// openGuardedDB opens a raw session without the bulk-load bypass, for tests
// that assert the append-only triggers refuse writes.
func openGuardedDB(t *testing.T, url string) *sql.DB {
	t.Helper()
	return openRawTestDB(t, url)
}

func openRawTestDB(t *testing.T, url string) *sql.DB {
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
	t.Cleanup(func() { db.Close() })
	return db
}

func questionMarks(n int) string {
	if n == 0 {
		return "NULL"
	}
	return strings.TrimSuffix(strings.Repeat("?,", n), ",")
}

// testStore opens the one store a test uses on its leased database.
func testStore(t *testing.T) *store.Store {
	t.Helper()
	s, err := store.Open(t.Context(), testDatabase(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

// testStoreAndDatabase opens the test's store and returns the same leased
// database URL for whole-table counts on that database.
func testStoreAndDatabase(t *testing.T) (*store.Store, string) {
	t.Helper()
	s := testStore(t)
	return s, testDatabase(t)
}
