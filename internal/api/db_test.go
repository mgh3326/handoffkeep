package api

import (
	"context"
	"database/sql"
	"os"
	"testing"

	"github.com/mgh3326/handoffkeep/internal/mysqlurl"
	"github.com/mgh3326/handoffkeep/internal/store"
	"github.com/mgh3326/handoffkeep/internal/testdb"
)

// databases leases one migrated MySQL database to every database test of this
// package. A lease returns to the pool for the next test; a database whose
// schema or rows cannot be restored is dropped instead.
var databases = testdb.NewMySQLPool(func(ctx context.Context, url string) error {
	st, err := store.Open(ctx, url)
	if err == nil {
		st.Close()
	}
	return err
})

func TestMain(m *testing.M) { os.Exit(databases.Run(m)) }

// apiSQL opens a raw MySQL connection to url for the tests that write what no
// store method writes. It is closed at cleanup, before the lease returns.
func apiSQL(t *testing.T, url string) *sql.DB {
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
