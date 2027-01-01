package testdb

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/handoffkeep/internal/mysqlurl"
	"github.com/mgh3326/handoffkeep/internal/store"
)

func migrateStore(ctx context.Context, url string) error {
	st, err := store.Open(ctx, url)
	if err == nil {
		st.Close()
	}
	return err
}

var pool = NewMySQLPool(migrateStore)

func TestMain(m *testing.M) { os.Exit(pool.Run(m)) }

func mysqlConn(t *testing.T, url string) *sql.DB {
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

func execSQL(t *testing.T, db *sql.DB, stmt string) {
	t.Helper()
	if _, err := db.ExecContext(t.Context(), stmt); err != nil {
		t.Fatal(err)
	}
}

func writeTask(t *testing.T, url string) {
	st, err := store.Open(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	project := "handoffkeep"
	if _, err = st.CreateTask(t.Context(), store.Task{Lane: "mysql-test", Project: &project, Title: "restore test", Kind: "implement", CreatedBy: "test"}); err != nil {
		t.Fatal(err)
	}
}

func TestMySQLDatabaseRestoresMigration(t *testing.T) {
	mysqlAddress(t)
	var first string
	var baseline *fixture
	t.Run("write", func(t *testing.T) {
		first = pool.Database(t)
		baseline = &fixture{mysqlDatabase: &mysqlDatabase{url: first}}
		if err := baseline.snapshot(t.Context()); err != nil {
			t.Fatal(err)
		}
		writeTask(t, first)
		db := mysqlConn(t, first)

		execSQL(t, db, "INSERT INTO project_milestones(project,name) VALUES ('handoffkeep','extra')")
		execSQL(t, db, "DELETE FROM project_milestones")
		// Remove every migration seed, including binary keys, timestamps,
		// JSON and the registry itself, while retaining the store-written rows.
		execSQL(t, db, "SET FOREIGN_KEY_CHECKS=0, @hk_bulk_load=1")
		for name, table := range baseline.base {
			if len(table.rows) > 0 {
				execSQL(t, db, "DELETE FROM "+quoteName(name))
			}
		}
	})
	t.Run("read", func(t *testing.T) {
		if first == "" {
			t.Skip("requires write subtest")
		}
		url := pool.Database(t)
		if url != first {
			t.Fatal("expected reuse")
		}
		after := &fixture{mysqlDatabase: &mysqlDatabase{url: url}}
		if err := after.snapshot(t.Context()); err != nil {
			t.Fatal(err)
		}
		if !reflect.DeepEqual(baseline.triggers, after.triggers) || len(after.base) != len(baseline.base) {
			t.Fatal("schema changed")
		}
		for name, want := range baseline.base {
			if !reflect.DeepEqual(after.base[name], want) {
				t.Errorf("%s differs from fresh migration", name)
			}
		}
		writeTask(t, url)
		db := mysqlConn(t, url)
		var id int64
		if err := db.QueryRow("SELECT MIN(sync_id) FROM sync_log").Scan(&id); err != nil || id != 1 {
			t.Fatalf("first sync_id=%d err=%v", id, err)
		}
	})
}

// Capture the expected cleanup failure without suppressing any other error.
type cleanupProbe struct {
	testing.TB
	want string
	seen bool
}

func (p *cleanupProbe) Errorf(format string, args ...any) {
	if p.want != "" && strings.Contains(fmt.Sprintf(format, args...), p.want) {
		p.seen = true
		return
	}
	p.TB.Errorf(format, args...)
}

func TestMySQLDatabaseDiscard(t *testing.T) {
	mysqlAddress(t)
	for _, tc := range []struct{ name, stmt, want string }{
		{"column", "ALTER TABLE sync_state ADD extra INT", ""},
		{"index", "CREATE INDEX extra ON sync_state(max_sync_id)", ""},
		{"table", "CREATE TABLE extra(id INT)", ""},
		{"trigger", "CREATE TRIGGER extra BEFORE INSERT ON sync_state FOR EACH ROW SET @flag=1", ""},
		{"pending", "INSERT INTO sync_log(txn,model,model_id,action,at) VALUES (UNHEX('0000000000000001'),'task','1','I',UTC_TIMESTAMP(6))", "no sync_id"},
		{"leak", "", "connections still open"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var first string
			parent := t
			t.Run("change", func(t *testing.T) {
				probe := &cleanupProbe{TB: t, want: tc.want}
				t.Cleanup(func() {
					if tc.want != "" && !probe.seen {
						t.Errorf("missing cleanup error %s", tc.want)
					}
				})
				first = pool.Database(probe)
				if tc.name == "leak" {
					db := mysqlConn(parent, first)
					if err := db.Ping(); err != nil {
						t.Fatal(err)
					}
					return
				}
				execSQL(t, mysqlConn(t, first), tc.stmt)
			})

			if pool.Database(t) == first {
				t.Fatal("reused a discarded database")
			}
		})
	}
}

func TestMySQLDatabaseFailedRestore(t *testing.T) {
	mysqlAddress(t)
	broken := NewMySQLPool(func(ctx context.Context, url string) error {
		if err := migrateStore(ctx, url); err != nil {
			return err
		}
		db := mysqlConn(t, url)
		defer db.Close()
		_, err := db.ExecContext(ctx, `CREATE TRIGGER fail_restore BEFORE INSERT ON sync_state FOR EACH ROW SIGNAL SQLSTATE '45000' SET MESSAGE_TEXT='seed replay failed'`)
		return err
	})
	t.Cleanup(func() { broken.close(t) })
	var first string
	probe := &cleanupProbe{want: "seed replay failed"}
	t.Run("dirty", func(t *testing.T) {
		probe.TB = t
		first = broken.Database(probe)
		execSQL(t, mysqlConn(t, first), "UPDATE sync_state SET max_sync_id=9")
	})
	if !probe.seen {
		t.Fatal("cleanup ignored failed seed replay")
	}
	if broken.Database(t) == first {
		t.Fatal("reused partially restored database")
	}
}

func TestMySQLDatabaseHolders(t *testing.T) {
	if pool.Database(t) == pool.Database(t) {
		t.Fatal("two live leases share a database")
	}
}

func TestMySQLDatabaseTiming(t *testing.T) {
	mysqlAddress(t)
	// A separate pool ensures the first lease includes migration even with -shuffle.
	timed := NewMySQLPool(migrateStore)
	t.Cleanup(func() { timed.close(t) })
	var first string
	var samples []time.Duration
	for i := 0; i <= 50; i++ {
		start := time.Now()
		t.Run(fmt.Sprint(i), func(t *testing.T) {
			url := timed.Database(t)
			if i == 0 {
				first = url
			} else if url != first {
				t.Fatal("expected reuse")
			}
			writeTask(t, url)
		})
		if i == 0 {
			t.Logf("MySQL first database including cleanup: %s", time.Since(start))
		} else {
			samples = append(samples, time.Since(start))
		}
	}
	slices.Sort(samples)
	t.Logf("MySQL median of 50 reuses including cleanup: %s", (samples[24]+samples[25])/2)
}

func (p *MySQLPool) close(t *testing.T) {
	for _, f := range p.idle {
		if err := f.drop(); err != nil {
			t.Error(err)
		}
	}
}
