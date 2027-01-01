package store

import (
	"context"
	"database/sql"
	"fmt"
	"strings"
	"testing"
	"time"
)

// checkTaskBySourceLookup holds the (source, source_ref) lookup to its results:
// a recorded pair is found, an unrecorded ref or source is not, and an empty
// source is answered without error.
func checkTaskBySourceLookup(t *testing.T, s *Store) {
	t.Helper()
	ctx := t.Context()
	ref := fmt.Sprintf("lookup-%d", time.Now().UnixNano())
	const source = "lookup-test"
	x, created, err := s.IntakeTask(ctx, IntakeInput{Source: source, SourceRef: ref, Title: "lookup", CreatedBy: "tester"})
	if err != nil || !created {
		t.Fatalf("intake created=%t err=%v", created, err)
	}

	got, found, err := taskBySourceTx(ctx, s.db(), source, ref)
	if err != nil || !found || got.ID != x.ID {
		t.Fatalf("recorded pair: found=%t id=%d err=%v, want task %d", found, got.ID, err, x.ID)
	}
	if _, found, err := taskBySourceTx(ctx, s.db(), source, ref+"-missing"); err != nil || found {
		t.Fatalf("unrecorded ref: found=%t err=%v", found, err)
	}
	if _, found, err := taskBySourceTx(ctx, s.db(), source+"-other", ref); err != nil || found {
		t.Fatalf("other source: found=%t err=%v", found, err)
	}
	if _, found, err := taskBySourceTx(ctx, s.db(), "", ref); err != nil || found {
		t.Fatalf("empty source: found=%t err=%v", found, err)
	}
}

// agentsPlanKey is relayPlanKey for this file, which has no build tag: the
// index the planner picks for the outer read of table in one statement. An
// outer read with no key fails.
func agentsPlanKey(t *testing.T, ctx context.Context, s *Store, table, query string, args ...any) string {
	t.Helper()
	rows, err := s.db().Query(ctx, "EXPLAIN FORMAT=TRADITIONAL "+query, args...)
	if err != nil {
		t.Fatalf("EXPLAIN %s: %v", query, err)
	}
	defer rows.Close()
	key, outer := "", 0
	for rows.Next() {
		var id, selectType, tbl, partitions, typ, possible, k, keyLen, ref, est, filtered, extra sql.NullString
		if err := rows.Scan(&id, &selectType, &tbl, &partitions, &typ, &possible, &k, &keyLen, &ref, &est, &filtered, &extra); err != nil {
			t.Fatalf("scan plan: %v", err)
		}
		if tbl.String != table {
			continue
		}
		outer++
		key = k.String
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("plan rows: %v", err)
	}
	if outer != 1 {
		t.Fatalf("plan has %d outer reads of %s, want 1: %s", outer, table, query)
	}
	if key == "" {
		t.Fatalf("outer read of %s uses no index: %s", table, query)
	}
	return key
}

// TestTaskBySourceUsesSourceIndex checks the planner's choice for the
// (source, source_ref) lookup that intake and dots run on every request. The
// table is seeded so the planner has real statistics (a full scan of 6,000
// rows is what production showed); the lookup must read tasks_source_ref, the
// functional unique index over the CASE expressions, not the table. The seeded
// store then answers the lookup's results (checkTaskBySourceLookup).
func TestTaskBySourceUsesSourceIndex(t *testing.T) {
	ctx := t.Context()
	s := mysqlSchemaStore(t)

	const n = 2000
	const batch = 500
	const row = `(?,?,?,?,?,?,?,?,?,?)`
	when := time.Date(2026, 11, 25, 0, 0, 0, 0, time.UTC)
	seedSource := fmt.Sprintf("plan-source-%d", time.Now().UnixNano())
	lane := fmt.Sprintf("plan-lane-%d", time.Now().UnixNano())
	for start := 0; start < n; start += batch {
		end := min(start+batch, n)
		var args []any
		for i := start; i < end; i++ {
			args = append(args, lane, fmt.Sprintf("plan task %d", i), "implement", "backlog", "plan-test", when, when, when, seedSource, fmt.Sprintf("plan-ref-%d", i))
		}
		q := `INSERT INTO tasks(lane,title,kind,state,created_by,created_at,updated_at,last_activity_at,source,source_ref) VALUES ` +
			strings.TrimSuffix(strings.Repeat(row+",", end-start), ",")
		// tasks is a synced table: insert through the store's transaction so
		// the sync_log rows its trigger writes are numbered at commit.
		tx, release, err := s.begin(ctx)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.Exec(ctx, q, args...); err != nil {
			tx.Rollback(ctx)
			release()
			t.Fatal(err)
		}
		if err := tx.Commit(ctx); err != nil {
			release()
			t.Fatal(err)
		}
		release()
	}
	// Fresh statistics, as in the relay plan test. ANALYZE answers a result
	// set, so it is read and closed.
	ar, err := s.db().Query(ctx, `ANALYZE TABLE tasks`)
	if err != nil {
		t.Fatal(err)
	}
	ar.Close()

	const want = "tasks_source_ref"
	if key := agentsPlanKey(t, ctx, s, "tasks", taskBySourceQuery(s.db(), seedSource, "plan-ref-7"), seedSource, "plan-ref-7"); key != want {
		t.Errorf("source lookup uses %q, want %s", key, want)
	}

	checkTaskBySourceLookup(t, s)
}
