//go:build mysql

package store

import (
	"database/sql"
	"fmt"
	"testing"
	"time"

	"github.com/mgh3326/handoffkeep/internal/testdb"
)

// MySQL's default cte_max_recursion_depth is 1000. A game with more versions
// than that must still copy out of MySQL, and every previous_id must survive.
func TestCopyWebBuildChainLongerThanRecursionLimit(t *testing.T) {
	const versions = 1100
	myURL := testdb.MySQLDatabase(t)
	my, err := Open(t.Context(), myURL)
	if err != nil {
		t.Fatal(err)
	}
	defer my.Close()
	task := webTestTask(t, my)
	when := time.Date(2026, 12, 31, 2, 0, 0, 0, time.UTC)
	// wantPrevious maps each seeded id to the previous_id it must keep.
	wantPrevious := make(map[int64]sql.NullInt64, versions)
	var previous sql.NullInt64
	for i := range versions {
		res, err := my.mysqlPool.ExecContext(t.Context(), `INSERT INTO web_builds(game,name,version,kind,repo,commit_sha,task_id,host,created_at,state,state_changed_at,changes,previous_id,created_by,updated_by) VALUES('chain-game','길 건너기',?,'trial','example-owner/example-game',?,?,'vercel',?,'done',?,'chain',?,'writer','writer')`,
			fmt.Sprintf("1.%d", i), webTestCommit, task, when, when, previous)
		if err != nil {
			t.Fatalf("seed version %d: %v", i, err)
		}
		id, err := res.LastInsertId()
		if err != nil {
			t.Fatal(err)
		}
		wantPrevious[id] = previous
		previous = sql.NullInt64{Int64: id, Valid: true}
	}

	pg, pgURL := schemaStoreAt(t, "copy_web_builds_chain")
	defer pg.Close()
	report, err := CopyStore(t.Context(), myURL, pgURL, []string{"task_projects", "sync_decisions", "tasks", "web_builds"}, false)
	if err != nil {
		t.Fatalf("copy from MySQL: %v", err)
	}
	if !report.Match {
		t.Fatalf("copy parity=%+v", report)
	}

	rows, err := pg.pool.Query(t.Context(), `SELECT id, previous_id FROM web_builds WHERE game='chain-game' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	copied := 0
	for rows.Next() {
		var id int64
		var got sql.NullInt64
		if err := rows.Scan(&id, &got); err != nil {
			t.Fatal(err)
		}
		want, ok := wantPrevious[id]
		if !ok {
			t.Fatalf("copied id %d was never seeded", id)
		}
		if got != want {
			t.Fatalf("id %d previous_id = %+v, want %+v", id, got, want)
		}
		copied++
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if copied != versions {
		t.Fatalf("copied %d versions, want %d", copied, versions)
	}
}
