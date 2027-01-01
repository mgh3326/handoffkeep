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

// A single independent row is enough to expose a missed reset. Use the
// migrated catalog for required columns, with concrete values for CHECKs.
// Fail on new constraints rather than silently skipping a table.
func dirtyEmptyTables(t *testing.T, db *sql.DB, baseline *fixture) {
	t.Helper()
	allowed := map[string]string{
		"quota_observations.kind":              "auto",
		"attachment_usage.month":               "2027-01",
		"lane_looks.findings_hash":             strings.Repeat("a", 8),
		"verifications.head_sha":               strings.Repeat("a", 40),
		"dots_results.artefact_sha256":         strings.Repeat("a", 64),
		"dots_run_tokens.token":                strings.Repeat("a", 64),
		"dots_run_tokens.issue_key":            strings.Repeat("a", 64),
		"ticket_sets.payload_sha256":           strings.Repeat("a", 64),
		"attachment_refs.ref_kind":             "checkpoint",
		"attachment_uploads.ref_kind":          "checkpoint",
		"attachment_uploads.status":            "pending",
		"bench_catalog.grade":                  "SS",
		"bench_grades.grade":                   "SS",
		"change_checks.source":                 "webhook",
		"change_findings.source":               "webhook",
		"change_gate_events.source":            "webhook",
		"change_gate_events.state":             "ready",
		"change_tasks.relation":                "implements",
		"change_threads.author_kind":           "mergewake",
		"change_threads.source":                "webhook",
		"chat_message_questions.relation_kind": "posted",
		"chat_messages.author":                 "operator",
		"chat_messages.relay_state":            "stored",
		"chat_questions.id":                    "Q-20270101-01",
		"checkpoints.kind":                     "checkpoint",
		"decision_answer_attempts.channel":     "cli",
		"decision_answer_attempts.result":      "answered",
		"decision_deliveries.destination":      "discord",
		"decision_deliveries.state":            "pending",
		"decision_notify_digest.state":         "pending",
		"decision_requests.source":             "task_flag",
		"decision_resolutions.kind":            "answered",
		"decision_resolutions.provenance":      "operator_direct",
		"documents.kind":                       "brief",
		"dots_results.kind":                    "RESULT",
		"memory.memory_type":                   "user",
		"notification_outbox.kind":             "decision_answered",
		"operator_inbox_events.action":         "read",
		"placement_decisions.outcome":          "placed",
		"placement_decisions.source":           "auto",
		"task_orders.channel":                  "console",
		"task_orders.id":                       "ord-aaaaaaaaaa",
		"task_origins.provider":                "linear",
		"task_relations.dst_id":                "2",
		"task_relations.kind":                  "blocks",
		"task_spawn_records.state":             "waiting",
		"task_thread_cursors.destination":      "discord",
		"task_thread_deliveries.destination":   "discord",
		"task_thread_deliveries.state":         "pending",
		"task_waits.on_kind":                   "operator",
		"translations.entity":                  "task",
		"translations.field":                   "title",
		"translations.lang":                    "ko",
		"verifications.level":                  "live-verified",
		"verifications.source":                 "direct_merge",
		"yt_article_bindings.origin":           "import_verified",
		"yt_authority.kind":                    "tasks",
		"yt_binding_intents.state":             "pending",
		"yt_decision_bindings.decision_id":     "1",
		"yt_decision_bindings.origin":          "import_verified",
		"yt_link_owned.kind":                   "parent",
		"yt_link_owned.link_type":              "subtask",
		"yt_link_owned.target_task_id":         "2",
		"yt_link_owned.to_issue":               "b",
		"yt_link_unowned.link_type":            "subtask",
		"yt_write_op_alerts.alert_class":       "stuck",
		"yt_write_ops.state":                   "prepared",
	}
	rows, err := db.QueryContext(t.Context(), `SELECT table_name,column_name,data_type
 FROM information_schema.columns WHERE table_schema=DATABASE() AND is_nullable='NO'
 AND column_default IS NULL AND extra NOT LIKE '%auto_increment%' AND generation_expression=''
 ORDER BY table_name,ordinal_position`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	fields := map[string][]string{}
	for rows.Next() {
		var name, col, kind string
		if err := rows.Scan(&name, &col, &kind); err != nil {
			t.Fatal(err)
		}
		value := "1"
		switch kind {
		case "char", "varchar", "tinytext", "text", "mediumtext", "longtext", "binary", "varbinary", "blob", "longblob":
			value = "'a'"
		case "date":
			value = "UTC_DATE()"
		case "datetime", "timestamp":
			value = "UTC_TIMESTAMP(6)"
		case "json":
			value = "JSON_ARRAY()"
		}
		if literal, ok := allowed[name+"."+col]; ok {
			value = "'" + literal + "'"
		}
		fields[name] = append(fields[name], quoteName(col)+"="+value)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	// Store operations may already have filled several initially empty
	// tables, including sync_log. Keep those writes intact.
	for name, before := range baseline.base {
		if len(before.rows) > 0 {
			continue
		}
		var exists bool
		if err := db.QueryRowContext(t.Context(), "SELECT EXISTS(SELECT 1 FROM "+quoteName(name)+")").Scan(&exists); err != nil {
			t.Fatal(err)
		}
		if exists {
			continue
		}
		stmt := "INSERT INTO " + quoteName(name) + " () VALUES ()"
		if len(fields[name]) > 0 {
			stmt = "INSERT INTO " + quoteName(name) + " SET " + strings.Join(fields[name], ",")
		}
		if _, err := db.ExecContext(t.Context(), stmt); err != nil {
			t.Errorf("dirty %s: %v", name, err)
		}
	}
}

func writeQuota(t *testing.T, url string) {
	st, err := store.Open(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	const key = "codex:0123456789abcdef"
	const holder = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
	lease, err := st.LeaseQuota(t.Context(), key, "client", holder, 120)
	if err != nil || !lease.Acquired {
		t.Fatalf("quota lease: %v acquired=%t", err, lease.Acquired)
	}
	obs := store.QuotaObservation{
		Kind:       "auto",
		MeasuredAt: time.Now().UTC().Add(-time.Minute).Truncate(time.Microsecond),
		Buckets:    []store.QuotaBucket{{Window: "5h", UsedPct: 25, Scope: "account"}},
	}
	if _, _, err := st.PutQuota(t.Context(), key, "client", holder, obs); err != nil {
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
		writeQuota(t, first)
		db := mysqlConn(t, first)

		// Use the same isolated copy session as seed replay. This lets the
		// fixture populate independent rows without a graph of foreign keys.
		execSQL(t, db, "SET FOREIGN_KEY_CHECKS=0, @hk_bulk_load=1")
		dirtyEmptyTables(t, db, baseline)
		for name, before := range baseline.base {
			if len(before.rows) > 0 {
				execSQL(t, db, "DELETE FROM "+quoteName(name))
			}
		}
		dirty := &fixture{mysqlDatabase: &mysqlDatabase{url: first}}
		if err := dirty.snapshot(t.Context()); err != nil {
			t.Fatal(err)
		}
		for name, before := range baseline.base {
			after := dirty.base[name]
			if reflect.DeepEqual(before.rows, after.rows) {
				t.Errorf("%s never dirtied", name)
			}
		}
		// Cover next-ID changes even when the final rows equal the seeds.
		execSQL(t, db, "DELETE FROM project_milestones")
		execSQL(t, db, "SET SESSION information_schema_stats_expiry=0")
		var next int64
		err := db.QueryRowContext(t.Context(), `SELECT AUTO_INCREMENT FROM information_schema.tables
   WHERE table_schema=DATABASE() AND table_name='project_milestones'`).Scan(&next)
		if err != nil || next <= 1 {
			t.Fatalf("next milestone ID=%d, err=%v", next, err)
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
		if baseline.charset != after.charset || baseline.collation != after.collation ||
			!reflect.DeepEqual(baseline.triggers, after.triggers) || len(after.base) != len(baseline.base) {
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
		{"collation", "ALTER DATABASE CHARACTER SET utf8mb4 COLLATE utf8mb4_0900_ai_ci", ""},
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
				var watchdog *time.Timer
				if tc.name == "leak" {
					// Bound the regression itself, even if DROP starts waiting again.
					t.Cleanup(func() {
						if watchdog != nil && !watchdog.Stop() {
							t.Error("cleanup blocked behind leaked transaction")
						}
					})

				}
				first = pool.Database(probe)
				if tc.name == "leak" {
					db := mysqlConn(parent, first)
					// Hold metadata locks past the child cleanup, exactly as a
					// leaked transaction in a parent fixture would.
					execSQL(t, db, "START TRANSACTION")
					execSQL(t, db, "SELECT * FROM tasks")
					execSQL(t, db, "SELECT * FROM sync_log")
					watchdog = time.AfterFunc(10*time.Second, func() { db.Close() })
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

func TestMySQLDatabaseDiscardRoutinesAndEvents(t *testing.T) {
	mysqlAddress(t)
	for _, tc := range []struct{ name, stmt, schema, schemaCol, nameCol string }{
		{"procedure", "CREATE PROCEDURE extra() SELECT 1", "routines", "routine_schema", "routine_name"},
		{"event", "CREATE EVENT extra ON SCHEDULE EVERY 1 DAY DO SELECT 1", "events", "event_schema", "event_name"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			var first string
			t.Run("change", func(t *testing.T) {
				first = pool.Database(t)
				execSQL(t, mysqlConn(t, first), tc.stmt)
			})
			next := pool.Database(t)
			if next == first {
				t.Fatal("reused a database with a leftover " + tc.name)
			}
			db := mysqlConn(t, next)
			var count int
			if err := db.QueryRowContext(t.Context(), "SELECT COUNT(*) FROM information_schema."+tc.schema+" WHERE "+tc.schemaCol+"=DATABASE() AND "+tc.nameCol+"='extra'").Scan(&count); err != nil {
				t.Fatal(err)
			}
			if count != 0 {
				t.Fatalf("new database has %d leftover %s objects", count, tc.name)
			}
		})
	}
}

func TestMySQLDatabaseDiscardChangedDefault(t *testing.T) {
	mysqlAddress(t)
	withDefault := NewMySQLPool(func(ctx context.Context, url string) error {
		if err := migrateStore(ctx, url); err != nil {
			return err
		}
		cfg, err := mysqlurl.Parse(url)
		if err != nil {
			return err
		}
		db, err := sql.Open("mysql", cfg.FormatDSN())
		if err != nil {
			return err
		}
		defer db.Close()
		_, err = db.ExecContext(ctx, "ALTER TABLE sync_state ADD COLUMN marker VARCHAR(64) NOT NULL DEFAULT ' AUTO_INCREMENT=9'")
		return err
	})
	t.Cleanup(func() { withDefault.close(t) })
	var first string
	t.Run("change", func(t *testing.T) {
		first = withDefault.Database(t)
		execSQL(t, mysqlConn(t, first), "ALTER TABLE sync_state MODIFY COLUMN marker VARCHAR(64) NOT NULL DEFAULT ' AUTO_INCREMENT=10'")
	})
	next := withDefault.Database(t)
	if next == first {
		t.Fatal("reused a database after a column default containing AUTO_INCREMENT changed")
	}
	db := mysqlConn(t, next)
	var def string
	if err := db.QueryRowContext(t.Context(), `SELECT column_default FROM information_schema.columns
 WHERE table_schema=DATABASE() AND table_name='sync_state' AND column_name='marker'`).Scan(&def); err != nil {
		t.Fatal(err)
	}
	if def != " AUTO_INCREMENT=9" {
		t.Fatalf("new database default = %q, want %q", def, " AUTO_INCREMENT=9")
	}
}

func TestSplitNextID(t *testing.T) {
	fresh := "CREATE TABLE `t` (\n  `id` bigint NOT NULL AUTO_INCREMENT,\n  `c` varchar(80) NOT NULL DEFAULT ' AUTO_INCREMENT=9'\n) ENGINE=InnoDB DEFAULT CHARSET=utf8mb4"
	after := "CREATE TABLE `t` (\n  `id` bigint NOT NULL AUTO_INCREMENT,\n  `c` varchar(80) NOT NULL DEFAULT ' AUTO_INCREMENT=9'\n) ENGINE=InnoDB AUTO_INCREMENT=2 DEFAULT CHARSET=utf8mb4"
	gotFresh, freshNext := splitNextID(fresh)
	gotAfter, afterNext := splitNextID(after)
	if freshNext != "" || afterNext != "AUTO_INCREMENT=2" {
		t.Fatalf("fresh next = %q, after next = %q", freshNext, afterNext)
	}
	if gotFresh != gotAfter {
		t.Fatalf("absent vs present AUTO_INCREMENT normalized differently:\nfresh: %q\nafter: %q", gotFresh, gotAfter)
	}
	ddl := "CREATE TABLE `t` (\n  `c` varchar(80) NOT NULL DEFAULT ' AUTO_INCREMENT=9'\n) ENGINE=InnoDB AUTO_INCREMENT=12 DEFAULT CHARSET=utf8mb4"
	got, next := splitNextID(ddl)
	if next != "AUTO_INCREMENT=12" {
		t.Fatalf("next = %q, want AUTO_INCREMENT=12", next)
	}
	if !strings.Contains(got, "' AUTO_INCREMENT=9'") {
		t.Fatalf("normalized DDL lost the column default: %s", got)
	}
	if strings.Contains(got, "AUTO_INCREMENT=12") {
		t.Fatalf("normalized DDL kept the table option next id: %s", got)
	}
	if !strings.Contains(got, "ENGINE=InnoDB DEFAULT CHARSET") {
		t.Fatalf("normalized DDL must keep the table options single-spaced: %q", got)
	}
	changed := strings.Replace(ddl, " AUTO_INCREMENT=9'", " AUTO_INCREMENT=10'", 1)
	gotChanged, _ := splitNextID(changed)
	if got == gotChanged {
		t.Fatal("default text change was erased")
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
	for _, db := range p.retired() {
		if err := db.drop(); err != nil {
			t.Error(err)
		}
	}
}
