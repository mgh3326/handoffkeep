package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/go-sql-driver/mysql"
)

func TestSearchTimeoutEnv(t *testing.T) {
	cases := []struct {
		name string
		env  string
		want time.Duration
	}{
		{"unset", "", defaultSearchTimeout},
		{"duration", "3s", 3 * time.Second},
		{"spaces", " 250ms ", 250 * time.Millisecond},
		{"not a duration", "soon", defaultSearchTimeout},
		{"zero", "0s", defaultSearchTimeout},
		{"negative", "-1s", defaultSearchTimeout},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			t.Setenv("HANDOFFKEEP_SEARCH_TIMEOUT", c.env)
			if got := searchTimeout(); got != c.want {
				t.Fatalf("searchTimeout() = %s, want %s", got, c.want)
			}
		})
	}
}

// A search blocked on a lock must give up at its deadline with
// ErrSearchTimeout, and the cancel must reach the server: the blocked session
// has to leave the lock queue while the lock is still held. A client that
// merely stopped waiting would leave the statement queued until the lock is
// released.
func TestSearchTimeoutCancelsServerQuery(t *testing.T) {
	s := mysqlSchemaStore(t)
	ctx := t.Context()

	holder, err := s.mysqlPool.Conn(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close()
	if _, err = holder.ExecContext(ctx, `LOCK TABLES documents WRITE`); err != nil {
		t.Fatal(err)
	}
	defer func() {
		if _, err := holder.ExecContext(context.Background(), `UNLOCK TABLES`); err != nil {
			t.Error(err)
		}
	}()

	t.Setenv("HANDOFFKEEP_SEARCH_TIMEOUT", "200ms")
	start := time.Now()
	_, err = s.Search(ctx, "배포", "docs", "", 10)
	elapsed := time.Since(start)
	if !errors.Is(err, ErrSearchTimeout) {
		t.Fatalf("Search under a held lock: err = %v, want ErrSearchTimeout", err)
	}
	if elapsed > 5*time.Second {
		t.Fatalf("Search returned after %s, want about its 200ms deadline", elapsed)
	}

	deadline := time.Now().Add(5 * time.Second)
	for {
		var waiting int
		if err := holder.QueryRowContext(ctx, `SELECT COUNT(*) FROM information_schema.processlist WHERE db = DATABASE() AND state = 'Waiting for table metadata lock'`).Scan(&waiting); err != nil {
			t.Fatal(err)
		}
		if waiting == 0 {
			return
		}
		if time.Now().After(deadline) {
			t.Fatalf("%d search session(s) still queued on documents 5s after the deadline: the cancel did not reach the server", waiting)
		}
		time.Sleep(50 * time.Millisecond)
	}
}

// searchHintPrefix opens every statement a MySQL search sends with its hint.
const searchHintPrefix = "SELECT /*+ MAX_EXECUTION_TIME("

func TestSearchHintedSQL(t *testing.T) {
	const sql = "SELECT a FROM t UNION SELECT b FROM u"
	marked := context.WithValue(t.Context(), searchMarkKey{}, true)
	future, cancelFuture := context.WithTimeout(marked, time.Second)
	defer cancelFuture()
	past, cancelPast := context.WithDeadline(marked, time.Now().Add(-time.Minute))
	defer cancelPast()
	cases := []struct {
		name string
		ctx  context.Context
		sql  string
		want string // exact text, or "" when only the prefix is checked
	}{
		{"context not marked as a search", context.WithValue(future, searchMarkKey{}, nil), sql, sql},
		{"not a select", future, "UPDATE t SET a = 1", "UPDATE t SET a = 1"},
		{"deadline passed", past, sql, "SELECT /*+ MAX_EXECUTION_TIME(1) */ a FROM t UNION SELECT b FROM u"},
		{"deadline ahead", future, sql, ""},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			got := searchHinted(c.ctx, c.sql)
			if c.want != "" {
				if got != c.want {
					t.Fatalf("searchHinted = %q, want %q", got, c.want)
				}
				return
			}
			// The hint is one integer in [1, 1000] ms: the time left, rounded up.
			rest, ok := strings.CutPrefix(got, searchHintPrefix)
			if !ok {
				t.Fatalf("searchHinted = %q, want the hint after the first SELECT", got)
			}
			ms, tail, ok := strings.Cut(rest, ") */ ")
			if !ok || tail != "a FROM t UNION SELECT b FROM u" {
				t.Fatalf("searchHinted = %q, want the hint and the statement unchanged", got)
			}
			if n := strings.Count(got, "MAX_EXECUTION_TIME"); n != 1 {
				t.Fatalf("searchHinted put the hint %d times, want once", n)
			}
			if ms == "" || ms[0] == '0' || len(ms) > 4 {
				t.Fatalf("hint milliseconds = %q, want an integer in [1, 1000]", ms)
			}
		})
	}
}

// The task-link read runs after the search deadline, on a context that keeps
// the search's marker but has its own timeout. Its statements carry the hint for
// that timeout, not for the search deadline, which had already passed.
func TestSearchTaskLinkHintUsesItsOwnTimeout(t *testing.T) {
	var sent []string
	db := sql.OpenDB(failingConnector{err: errors.New("stop after the probe"), sent: &sent})
	t.Cleanup(func() { _ = db.Close() })
	s := &Store{dialect: mysqlDialect, queries: sqlQuerier{db}, mysqlPool: db}

	expired, cancel := s.searchContext(t.Context(), time.Nanosecond)
	defer cancel()
	<-expired.Done()
	linkCtx, cancelLink := context.WithTimeout(context.WithoutCancel(expired), taskDocsLinkTimeout)
	defer cancelLink()
	_ = s.linkTaskDocs(linkCtx, []SearchResult{{Scope: "docs", Key: "k"}})

	if len(sent) == 0 {
		t.Fatal("the task-link read sent no statement")
	}
	ms := hintMilliseconds(t, sent[0])
	if ms < 500 {
		t.Fatalf("task-link hint = %d ms, want about taskDocsLinkTimeout (%s), not the passed search deadline", ms, taskDocsLinkTimeout)
	}
}

// A search statement that waits for a pooled connection is hinted with the time
// left when it is sent, not the time left when the search started.
func TestSearchHintCountsPoolWait(t *testing.T) {
	var sent []string
	db := sql.OpenDB(failingConnector{err: errors.New("sent"), sent: &sent})
	t.Cleanup(func() { _ = db.Close() })
	db.SetMaxOpenConns(1)
	s := &Store{dialect: mysqlDialect, queries: sqlQuerier{db}, mysqlPool: db}

	held, err := db.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	release := time.AfterFunc(400*time.Millisecond, func() { _ = held.Close() })
	defer release.Stop()

	t.Setenv("HANDOFFKEEP_SEARCH_TIMEOUT", "1s")
	if _, err := s.Search(t.Context(), "배포", "ctx", "", 10); err == nil {
		t.Fatal("Search: want the driver's error")
	}
	if len(sent) != 1 {
		t.Fatalf("statements sent = %q, want one", sent)
	}
	// About 600 ms were left when the statement was sent. Hinted before the
	// pool wait it would be about 1000.
	if ms := hintMilliseconds(t, sent[0]); ms > 800 {
		t.Fatalf("hint = %d ms after a 400 ms pool wait, want the time left when sent (about 600)", ms)
	}
}

// hintMilliseconds is n of the MAX_EXECUTION_TIME(n) hint that opens sql.
func hintMilliseconds(t *testing.T, sql string) int64 {
	t.Helper()
	rest, ok := strings.CutPrefix(sql, searchHintPrefix)
	if !ok {
		t.Fatalf("statement %.80q does not begin with the hint", sql)
	}
	digits, _, ok := strings.Cut(rest, ") */ ")
	if !ok {
		t.Fatalf("statement %.80q has no closed hint", sql)
	}
	ms, err := strconv.ParseInt(digits, 10, 64)
	if err != nil {
		t.Fatal(err)
	}
	return ms
}

// failingConnector is a database/sql connector whose every query fails with
// err, and which records the SQL text of each query it gets. A search runs
// through the real sqlQuerier on it, so the hint is checked where it is added.
type failingConnector struct {
	err  error
	sent *[]string
}

func (c failingConnector) Connect(context.Context) (driver.Conn, error) {
	return failingConn{c}, nil
}
func (c failingConnector) Driver() driver.Driver { return nil }

type failingConn struct{ c failingConnector }

func (failingConn) Prepare(string) (driver.Stmt, error) {
	return nil, errors.New("failingConn: no prepare")
}
func (failingConn) Close() error              { return nil }
func (failingConn) Begin() (driver.Tx, error) { return nil, errors.New("failingConn: no transaction") }
func (c failingConn) QueryContext(_ context.Context, query string, _ []driver.NamedValue) (driver.Rows, error) {
	*c.c.sent = append(*c.c.sent, query)
	return nil, c.c.err
}

// A statement the server ends with MAX_EXECUTION_TIME (error 3024) answers
// ErrSearchTimeout while the caller is live, even when the search's own deadline
// has not passed yet. Any other error, or a cancelled caller, keeps its error.
func TestSearchMapsServerQueryTimeout(t *testing.T) {
	cases := []struct {
		name string
		ctx  context.Context
		err  error
		want error // nil: the error is returned unchanged
	}{
		{"server ended the statement", t.Context(), &mysql.MySQLError{Number: mysqlQueryTimeout, Message: "Query execution was interrupted, maximum statement execution time exceeded"}, ErrSearchTimeout},
		{"another MySQL error", t.Context(), &mysql.MySQLError{Number: 1146, Message: "table missing"}, nil},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			var sent []string
			db := sql.OpenDB(failingConnector{err: c.err, sent: &sent})
			t.Cleanup(func() { _ = db.Close() })
			s := &Store{dialect: mysqlDialect, queries: sqlQuerier{db}}
			_, err := s.Search(c.ctx, "배포", "ctx", "", 10)
			if c.want != nil {
				if !errors.Is(err, c.want) {
					t.Fatalf("Search: err = %v, want %v", err, c.want)
				}
			} else if errors.Is(err, ErrSearchTimeout) || !errors.Is(err, c.err) {
				t.Fatalf("Search: err = %v, want %v unchanged", err, c.err)
			}
			if len(sent) != 1 || !strings.HasPrefix(sent[0], searchHintPrefix) {
				t.Fatalf("statements sent = %q, want one that begins with the hint", sent)
			}
		})
	}
}

// A caller who cancels gets the plain context error, not ErrSearchTimeout, even
// when the server reports 3024 for the statement.
func TestSearchCancelledCallerKeepsContextError(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	var sent []string
	db := sql.OpenDB(failingConnector{err: &mysql.MySQLError{Number: mysqlQueryTimeout}, sent: &sent})
	t.Cleanup(func() { _ = db.Close() })
	s := &Store{dialect: mysqlDialect, queries: sqlQuerier{db}}
	_, err := s.Search(ctx, "배포", "ctx", "", 10)
	if !errors.Is(err, context.Canceled) || errors.Is(err, ErrSearchTimeout) {
		t.Fatalf("Search with a cancelled caller: err = %v, want the context error", err)
	}
}

// Every statement a MySQL search sends carries the hint, whatever the scope and
// the kind of query: the statements recorded by mysqlCountingStore are the
// ones the driver got.
func TestSearchStatementsCarryTimeoutHint(t *testing.T) {
	s, counter := mysqlCountingStore(t)
	for _, scope := range []string{"all", "docs", "tasks", "ctx"} {
		for _, q := range []string{"배포", "#1"} {
			counter.Reset()
			if _, err := s.Search(t.Context(), q, scope, "", 10); err != nil {
				t.Fatalf("Search(%q, %s): %v", q, scope, err)
			}
			counter.mu.Lock()
			sent := append([]capturedStatement(nil), counter.statements...)
			counter.mu.Unlock()
			if len(sent) == 0 {
				t.Fatalf("Search(%q, %s) sent no statement", q, scope)
			}
			for _, st := range sent {
				if !strings.HasPrefix(st.SQL, searchHintPrefix) {
					t.Errorf("Search(%q, %s) sent a statement without the hint: %.100s", q, scope, st.SQL)
				}
			}
		}
	}
}

// On MySQL, the task-link read of a search whose deadline has passed carries the
// hint for its own timeout: the statements the counting store records.
func TestSearchTaskLinkHintOnMySQL(t *testing.T) {
	s, counter := mysqlCountingStore(t)
	expired, cancel := s.searchContext(t.Context(), time.Nanosecond)
	defer cancel()
	<-expired.Done()
	linkCtx, cancelLink := context.WithTimeout(context.WithoutCancel(expired), taskDocsLinkTimeout)
	defer cancelLink()

	counter.Reset()
	if err := s.linkTaskDocs(linkCtx, []SearchResult{{Scope: "docs", Key: "k"}}); err != nil {
		t.Fatal(err)
	}
	counter.mu.Lock()
	sent := append([]capturedStatement(nil), counter.statements...)
	counter.mu.Unlock()
	if len(sent) == 0 {
		t.Fatal("the task-link read sent no statement")
	}
	for _, st := range sent {
		if ms := hintMilliseconds(t, st.SQL); ms < 500 {
			t.Fatalf("task-link statement hint = %d ms, want about taskDocsLinkTimeout (%s): %.80s", ms, taskDocsLinkTimeout, st.SQL)
		}
	}
}
