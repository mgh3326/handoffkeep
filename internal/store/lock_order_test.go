package store

import (
	"context"
	"database/sql"
	"errors"
	"net/url"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgconn"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/mgh3326/handoffkeep/internal/testdb"
)

// The tests in this file drive two real store calls into the interleaving
// that closes a lock cycle. A third connection (the blocker) holds one lock
// so the first call stops at a known statement; the second call starts only
// once the first is seen blocked by the blocker, and the blocker is released
// only once the second is blocked by one of them too (or has finished). There are
// no sleeps for ordering: every step waits on observed lock state. Each
// actor runs on its own pool whose @hk_lock_actor user variable identifies it,
// so the polling never mistakes another session for an actor. The tests here
// run on MySQL; the PostgreSQL helpers stay for yt_comments_on_test.go, which
// still runs there.

// lockActor runs one store call in the background.
type lockActor struct {
	app  string
	done chan struct{}
	err  error
}

func startLockActor(app string, f func() error) *lockActor {
	a := &lockActor{app: app, done: make(chan struct{})}
	go func() {
		defer close(a.done)
		a.err = f()
	}()
	return a
}

// waitBlockedBy returns once the actor's backend is blocked by a backend of
// one of the named applications (true) or the actor has finished (false).
// Naming the blockers matters on the shared CI database: the task-mutation
// and migration advisory locks are database-wide, so an actor may first
// queue behind another package's test, which is not the wait the cycle needs.
func waitBlockedBy(t *testing.T, ctx context.Context, probe *pgxpool.Pool, a *lockActor, by ...string) bool {
	t.Helper()
	for {
		select {
		case <-a.done:
			return false
		case <-ctx.Done():
			t.Fatalf("%s: neither blocked nor done: %v", a.app, ctx.Err())
		default:
		}
		var blocked bool
		if err := probe.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_stat_activity w, pg_stat_activity b WHERE w.application_name=$1 AND b.application_name=ANY($2) AND b.pid=ANY(pg_blocking_pids(w.pid)))`, a.app, by).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		if blocked {
			return true
		}
		time.Sleep(5 * time.Millisecond) // poll interval, not an ordering sleep
	}
}

// finishLockActors waits for every actor and fails with the full PgError on
// a deadlock, so a CI log names the locks of the cycle.
func finishLockActors(t *testing.T, ctx context.Context, actors ...*lockActor) {
	t.Helper()
	for _, a := range actors {
		select {
		case <-a.done:
		case <-ctx.Done():
			t.Fatalf("%s did not finish: %v", a.app, ctx.Err())
		}
	}
	for _, a := range actors {
		var pgErr *pgconn.PgError
		if errors.As(a.err, &pgErr) && pgErr.Code == "40P01" {
			t.Errorf("%s: deadlock (SQLSTATE %s): %s\nDETAIL: %s\nHINT: %s\nWHERE: %s", a.app, pgErr.Code, pgErr.Message, pgErr.Detail, pgErr.Hint, pgErr.Where)
		} else if a.err != nil {
			t.Errorf("%s: %v", a.app, a.err)
		}
	}
}

// lockOrderSchema returns a throwaway schema URL and a function that names
// an actor's application_name inside it.
func lockOrderSchema(t *testing.T, prefix string) (string, func(string) string) {
	t.Helper()
	schema, dbURL := testdb.Schema(t, prefix)
	return dbURL, func(role string) string { return schema + "_" + role }
}

func withApplicationName(t *testing.T, dbURL, app string) string {
	t.Helper()
	parsed, err := url.Parse(dbURL)
	if err != nil {
		t.Fatal(err)
	}
	q := parsed.Query()
	q.Set("application_name", app)
	parsed.RawQuery = q.Encode()
	return parsed.String()
}

func openLockActorStore(t *testing.T, dbURL, app string) *Store {
	t.Helper()
	s, err := Open(t.Context(), withApplicationName(t, dbURL, app))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

// restLockOrderDatabase leases a database for one lock-order test. It returns
// a store that only observes, the database's URL, and a function that names an
// actor inside it.
func restLockOrderDatabase(t *testing.T) (*Store, string, func(string) string) {
	t.Helper()
	s, dbURL := mysqlSchemaStoreAt(t)
	var name string
	if err := s.db().QueryRow(t.Context(), `SELECT DATABASE()`).Scan(&name); err != nil {
		t.Fatal(err)
	}
	return s, dbURL, func(role string) string { return name + "_" + role }
}

// restLockActorURL is dbURL with every connection setting @hk_lock_actor.
func restLockActorURL(t *testing.T, dbURL, app string) string {
	t.Helper()
	parsed, err := url.Parse(dbURL)
	if err != nil {
		t.Fatal(err)
	}
	q := parsed.Query()
	q.Set("@hk_lock_actor", "'"+app+"'")
	parsed.RawQuery = q.Encode()
	return parsed.String()
}

func restOpenLockActorStore(t *testing.T, dbURL, app string) *Store {
	t.Helper()
	s, err := Open(t.Context(), restLockActorURL(t, dbURL, app))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s
}

// restLockBlocker is a transaction on a connection of its own, for the lock
// that stops the first actor.
func restLockBlocker(t *testing.T, ctx context.Context, dbURL, app string) *sql.Tx {
	t.Helper()
	db, err := openMySQLPool(ctx, restLockActorURL(t, dbURL, app), nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = db.Close() })
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = tx.Rollback() })
	return tx
}

// restWaitBlockedBy returns once the actor's session waits for a lock that a
// session of one of the named actors holds (true) or the actor has finished
// (false). Row locks show in data_lock_waits; table metadata and named locks
// show in metadata_locks. A record lock's recorded thread can be the waiter's
// when InnoDB makes an implicit lock explicit, so the holder of a row is found
// by its transaction's table lock, which its own thread took.
func restWaitBlockedBy(t *testing.T, ctx context.Context, probe *Store, a *lockActor, by ...string) bool {
	t.Helper()
	marks := strings.TrimSuffix(strings.Repeat("?,", len(by)), ",")
	actor := func(alias, thread string) string {
		return `JOIN performance_schema.user_variables_by_thread ` + alias + ` ON ` + alias + `.THREAD_ID=` + thread + ` AND ` + alias + `.VARIABLE_NAME='hk_lock_actor' `
	}
	where := `CAST(wv.VARIABLE_VALUE AS CHAR)=? AND CAST(bv.VARIABLE_VALUE AS CHAR) IN (` + marks + `)`
	query := `SELECT EXISTS(SELECT 1 FROM performance_schema.data_lock_waits w ` +
		`JOIN performance_schema.data_locks h ON h.ENGINE_TRANSACTION_ID=w.BLOCKING_ENGINE_TRANSACTION_ID AND h.LOCK_TYPE='TABLE' ` +
		actor("wv", "w.REQUESTING_THREAD_ID") + actor("bv", "h.THREAD_ID") + `WHERE ` + where +
		` UNION ALL SELECT 1 FROM performance_schema.metadata_locks p ` +
		`JOIN performance_schema.metadata_locks g ON g.OBJECT_TYPE=p.OBJECT_TYPE AND g.OBJECT_SCHEMA<=>p.OBJECT_SCHEMA AND g.OBJECT_NAME<=>p.OBJECT_NAME AND g.LOCK_STATUS='GRANTED' ` +
		actor("wv", "p.OWNER_THREAD_ID") + actor("bv", "g.OWNER_THREAD_ID") + `WHERE p.LOCK_STATUS='PENDING' AND ` + where + `)`
	args := []any{a.app}
	for _, b := range by {
		args = append(args, b)
	}
	args = append(args, args...)
	for {
		select {
		case <-a.done:
			return false
		case <-ctx.Done():
			t.Fatalf("%s: neither blocked nor done: %v", a.app, ctx.Err())
		default:
		}
		var blocked bool
		if err := probe.db().QueryRow(ctx, query, args...).Scan(&blocked); err != nil {
			t.Fatal(err)
		}
		if blocked {
			return true
		}
		time.Sleep(5 * time.Millisecond) // poll interval, not an ordering sleep
	}
}

// restWaitsForTaskLock reports whether the actor's pending row lock is on
// hk_locks, where MySQL keeps the task-mutation lock.
func restWaitsForTaskLock(t *testing.T, ctx context.Context, probe *Store, a *lockActor) bool {
	t.Helper()
	var waits bool
	if err := probe.db().QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM performance_schema.data_locks l `+
		`JOIN performance_schema.user_variables_by_thread v ON v.THREAD_ID=l.THREAD_ID AND v.VARIABLE_NAME='hk_lock_actor' `+
		`WHERE CAST(v.VARIABLE_VALUE AS CHAR)=? AND l.LOCK_STATUS='WAITING' AND l.OBJECT_NAME='hk_locks')`, a.app).Scan(&waits); err != nil {
		t.Fatal(err)
	}
	return waits
}

// restDeadlocks is the server's deadlock count.
func restDeadlocks(t *testing.T, s *Store) int64 {
	t.Helper()
	var n int64
	if err := s.db().QueryRow(t.Context(), "SELECT `COUNT` FROM information_schema.INNODB_METRICS WHERE NAME='lock_deadlocks'").Scan(&n); err != nil {
		t.Fatal(err)
	}
	return n
}

// restFinishLockActors waits for every actor and fails on an error or on any
// deadlock since before. The store runs a deadlocked MySQL transaction once
// more, so an actor can succeed after a cycle; the server's count shows it.
func restFinishLockActors(t *testing.T, ctx context.Context, probe *Store, before int64, actors ...*lockActor) {
	t.Helper()
	for _, a := range actors {
		select {
		case <-a.done:
		case <-ctx.Done():
			t.Fatalf("%s did not finish: %v", a.app, ctx.Err())
		}
	}
	for _, a := range actors {
		if a.err != nil {
			t.Errorf("%s: %v", a.app, a.err)
		}
	}
	if after := restDeadlocks(t, probe); after != before {
		var kind, name, status string
		if err := probe.mysqlPool.QueryRowContext(ctx, `SHOW ENGINE INNODB STATUS`).Scan(&kind, &name, &status); err != nil {
			status = err.Error()
		}
		t.Errorf("deadlocks went from %d to %d:\n%s", before, after, status)
	}
}

func lockOrderTask(t *testing.T, s *Store, refs TaskRefs) Task {
	t.Helper()
	x, err := s.CreateTask(t.Context(), Task{Lane: "lock-order", Title: "lock order", Priority: 1, Kind: "implement", Refs: refs, CreatedBy: "lock-order-test", Project: projectPtr(testProjectName)})
	if err != nil {
		t.Fatal(err)
	}
	return x
}

// TestLockOrderStartupMigrationVersusTaskWrite is the cycle CI hit in
// tests/disposition_test.go: a store opened while another transaction writes
// a task. On PostgreSQL the startup migration's table locks closed a cycle
// with ApplyDisposition. MySQL commits each DDL statement, so the same mistake
// would show as a wait, not a cycle: a store opened on an up-to-date schema
// must take no lock the open write holds, and Open must finish while that
// write is still open.
func TestLockOrderStartupMigrationVersusTaskWrite(t *testing.T) {
	probe, dbURL, app := restLockOrderDatabase(t)
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	s := restOpenLockActorStore(t, dbURL, app("apply"))

	merged := time.Now().UTC().Add(-time.Hour)
	item, created, err := s.CreateDisposition(ctx, DispositionInput{Lane: "lock-order", Project: testProjectName, Title: "lock order disposition", OriginPR: "https://github.com/example/lock-order/pull/1", MergeSHA: strings.Repeat("a", 40), MergedAt: &merged, Install: DispositionInstall{State: "unknown"}, Recommended: "E", CreatedBy: "lock-order-test"})
	if err != nil || !created {
		t.Fatalf("create disposition created=%v err=%v", created, err)
	}
	tx, release, err := s.begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	gen, err := dispositionGenTx(ctx, tx, item.ID)
	release()
	if err != nil {
		t.Fatal(err)
	}
	if _, err = s.AnswerDisposition(ctx, DispositionAnswerInput{ID: item.ID, Gen: gen, Key: "E", OperatorEmail: "admin@example.com", EventID: "lock-order"}); err != nil {
		t.Fatal(err)
	}
	before := restDeadlocks(t, probe)

	// The blocker holds the sync state row, which ApplyDisposition takes at
	// commit: it stops with its task and task_events writes made and locked.
	blocker := restLockBlocker(t, ctx, dbURL, app("blocker"))
	var maxSync int64
	if err = blocker.QueryRowContext(ctx, `SELECT max_sync_id FROM sync_state WHERE singleton=1 FOR UPDATE`).Scan(&maxSync); err != nil {
		t.Fatal(err)
	}

	apply := startLockActor(app("apply"), func() error {
		_, err := s.ApplyDisposition(ctx, item.ID, "lock-order-test", "")
		return err
	})
	if !restWaitBlockedBy(t, ctx, probe, apply, app("blocker")) {
		t.Fatalf("ApplyDisposition finished before the blocker released: %v", apply.err)
	}
	openURL := restLockActorURL(t, dbURL, app("open"))
	open := startLockActor(app("open"), func() error {
		st, err := Open(ctx, openURL)
		if err == nil {
			st.Close()
		}
		return err
	})
	if restWaitBlockedBy(t, ctx, probe, open, app("apply"), app("blocker")) {
		t.Error("Open waited for a lock while a task write was open")
	}
	if err = blocker.Rollback(); err != nil {
		t.Fatal(err)
	}
	restFinishLockActors(t, ctx, probe, before, apply, open)
}

// TestMigrateVersionsMatchFreshSchema keeps mysqlMigrationsCurrent honest: a
// fresh schema records exactly the migrations it waits for, so a start on it
// runs no DDL, and a schema missing one is not current.
func TestMigrateVersionsMatchFreshSchema(t *testing.T) {
	s := mysqlSchemaStore(t)
	rows, err := s.db().Query(t.Context(), `SELECT id FROM schema_migrations`)
	if err != nil {
		t.Fatal(err)
	}
	got, err := collectRows(rows, rowTo[string])
	if err != nil {
		t.Fatal(err)
	}
	var want []string
	for _, m := range mysqlMigrations {
		want = append(want, m.id)
	}
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		t.Fatalf("recorded migrations %v, registry %v", got, want)
	}
	tx, err := s.mysqlPool.BeginTx(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback()
	if current, err := mysqlMigrationsCurrent(t.Context(), tx, mysqlMigrations); err != nil || !current {
		t.Fatalf("fresh schema current=%v err=%v", current, err)
	}
	last := want[len(want)-1]
	if _, err = tx.ExecContext(t.Context(), `DELETE FROM schema_migrations WHERE id=?`, last); err != nil {
		t.Fatal(err)
	}
	if current, err := mysqlMigrationsCurrent(t.Context(), tx, mysqlMigrations); err != nil || current {
		t.Fatalf("schema without %s current=%v err=%v", last, current, err)
	}
}

func TestRetryDeadlockIsBounded(t *testing.T) {
	deadlock := &pgconn.PgError{Code: "40P01", Message: "deadlock detected"}
	calls := 0
	err := retryDeadlock(t.Context(), 3, func(context.Context) error { calls++; return deadlock })
	if !errors.Is(err, deadlock) || calls != 3 {
		t.Fatalf("always deadlocking: calls=%d err=%v", calls, err)
	}
	calls = 0
	err = retryDeadlock(t.Context(), 3, func(context.Context) error {
		calls++
		if calls == 1 {
			return deadlock
		}
		return nil
	})
	if err != nil || calls != 2 {
		t.Fatalf("deadlock then success: calls=%d err=%v", calls, err)
	}
	other := &pgconn.PgError{Code: "40001"}
	calls = 0
	err = retryDeadlock(t.Context(), 3, func(context.Context) error { calls++; return other })
	if !errors.Is(err, other) || calls != 1 {
		t.Fatalf("other error retried: calls=%d err=%v", calls, err)
	}
}

// TestLockOrderJobUpdateVersusTaskWrite: UpdateJob for a new role locks the
// job's task row (applyJobRoleTx). Every task writer takes the task-mutation
// lock before the row, so the job update must take it first too.
func TestLockOrderJobUpdateVersusTaskWrite(t *testing.T) {
	probe, dbURL, app := restLockOrderDatabase(t)
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	jobs := restOpenLockActorStore(t, dbURL, app("job"))
	writer := restOpenLockActorStore(t, dbURL, app("relane"))

	task := lockOrderTask(t, jobs, TaskRefs{})
	const jobID = "lock-order-job"
	if _, _, err := jobs.ClaimJob(ctx, Job{JobID: jobID, TaskID: &task.ID, Host: "lock-host", CreatedBy: "lock-order-test"}); err != nil {
		t.Fatal(err)
	}
	if _, err := jobs.ClaimTask(ctx, task.ID, "lead", jobID, ""); err != nil {
		t.Fatal(err)
	}

	before := restDeadlocks(t, probe)
	blocker := restLockBlocker(t, ctx, dbURL, app("blocker"))
	if _, err := blocker.ExecContext(ctx, `SELECT id FROM tasks WHERE id=? FOR UPDATE`, task.ID); err != nil {
		t.Fatal(err)
	}
	role := "worker"
	update := startLockActor(app("job"), func() error {
		_, err := jobs.UpdateJob(ctx, jobID, JobUpdate{Role: &role})
		return err
	})
	if !restWaitBlockedBy(t, ctx, probe, update, app("blocker")) {
		t.Fatalf("UpdateJob finished before the blocker released: %v", update.err)
	}
	relane := startLockActor(app("relane"), func() error {
		_, _, err := writer.RelaneTask(ctx, task.ID, "lock-order-2", "lock-order-test", "lock order", true)
		return err
	})
	restWaitBlockedBy(t, ctx, probe, relane, app("job"), app("blocker"))
	if err := blocker.Rollback(); err != nil {
		t.Fatal(err)
	}
	restFinishLockActors(t, ctx, probe, before, update, relane)
}

// TestLockOrderRelationEndpointsVersusRelationWrite: a relation write locks
// its src row and then the other endpoint (bumpRelationEndpointsTx). Two
// writes on one pair in opposite directions would each hold one row and wait
// for the other; the task-mutation lock, taken first by every relation
// writer, makes the second wait before it locks anything. MySQL gives the
// released row to the first writer, so no cycle forms here even without that
// lock; the test therefore also checks which lock the second writer waits for.
func TestLockOrderRelationEndpointsVersusRelationWrite(t *testing.T) {
	probe, dbURL, app := restLockOrderDatabase(t)
	ctx, cancel := context.WithTimeout(t.Context(), 60*time.Second)
	defer cancel()
	related := restOpenLockActorStore(t, dbURL, app("related"))
	blocks := restOpenLockActorStore(t, dbURL, app("blocks"))
	lo := lockOrderTask(t, related, TaskRefs{})
	hi := lockOrderTask(t, related, TaskRefs{})

	before := restDeadlocks(t, probe)
	blocker := restLockBlocker(t, ctx, dbURL, app("blocker"))
	if _, err := blocker.ExecContext(ctx, `SELECT id FROM tasks WHERE id=? FOR UPDATE`, hi.ID); err != nil {
		t.Fatal(err)
	}
	// related is stored lo→hi: it locks lo, then waits for hi.
	add := startLockActor(app("related"), func() error {
		_, err := related.AddTaskRelation(ctx, hi.ID, RelationRelated, lo.ID, "lock-order-test")
		return err
	})
	if !restWaitBlockedBy(t, ctx, probe, add, app("blocker")) {
		t.Fatalf("AddTaskRelation finished before the blocker released: %v", add.err)
	}
	// blocks is stored hi→lo: it would lock hi, then wait for lo.
	reverse := startLockActor(app("blocks"), func() error {
		_, err := blocks.AddTaskRelation(ctx, hi.ID, RelationBlocks, lo.ID, "lock-order-test")
		return err
	})
	if !restWaitBlockedBy(t, ctx, probe, reverse, app("related"), app("blocker")) || !restWaitsForTaskLock(t, ctx, probe, reverse) {
		t.Error("the reverse write did not wait for the task-mutation lock before it locked a task")
	}
	if err := blocker.Rollback(); err != nil {
		t.Fatal(err)
	}
	restFinishLockActors(t, ctx, probe, before, add, reverse)
}
