package telemetry

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"fmt"
	"io"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/getsentry/sentry-go"
	"github.com/go-sql-driver/mysql"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// fakeMySQL is a driver with the optional interfaces of go-sql-driver/mysql
// and no server. As there without interpolateParams, a statement with arguments
// answers ErrSkip on the connection and is prepared.
type fakeMySQL struct {
	// fail holds the errors the next calls of an operation return, in order.
	// The operations are begin, query, exec, prepare, stmt, commit, rollback
	// and next.
	fail map[string][]error
	// rows is how many rows every query returns.
	rows int
	// sent lists the calls that reached the fake "server"; quiet drops them.
	sent  []string
	quiet bool
}

func (f *fakeMySQL) call(op string) error {
	if errs := f.fail[op]; len(errs) > 0 {
		f.fail[op] = errs[1:]
		return errs[0]
	}
	if !f.quiet {
		f.sent = append(f.sent, op)
	}
	return nil
}

func (f *fakeMySQL) Connect(context.Context) (driver.Conn, error) { return &fakeConn{f}, nil }
func (f *fakeMySQL) Driver() driver.Driver                        { return mysql.MySQLDriver{} }

type fakeConn struct{ f *fakeMySQL }

func (c *fakeConn) Prepare(string) (driver.Stmt, error)      { panic("unused: PrepareContext") }
func (c *fakeConn) Begin() (driver.Tx, error)                { panic("unused: BeginTx") }
func (c *fakeConn) Close() error                             { return nil }
func (c *fakeConn) Ping(context.Context) error               { return c.f.call("ping") }
func (c *fakeConn) ResetSession(context.Context) error       { return nil }
func (c *fakeConn) IsValid() bool                            { return true }
func (c *fakeConn) CheckNamedValue(*driver.NamedValue) error { return nil }

func (c *fakeConn) BeginTx(context.Context, driver.TxOptions) (driver.Tx, error) {
	if err := c.f.call("begin"); err != nil {
		return nil, err
	}
	return fakeTx{c.f}, nil
}

func (c *fakeConn) ExecContext(_ context.Context, _ string, args []driver.NamedValue) (driver.Result, error) {
	if len(args) > 0 {
		return nil, driver.ErrSkip
	}
	if err := c.f.call("exec"); err != nil {
		return nil, err
	}
	return driver.RowsAffected(3), nil
}

func (c *fakeConn) QueryContext(_ context.Context, _ string, args []driver.NamedValue) (driver.Rows, error) {
	if len(args) > 0 {
		return nil, driver.ErrSkip
	}
	if err := c.f.call("query"); err != nil {
		return nil, err
	}
	return &fakeRows{f: c.f, left: c.f.rows}, nil
}

func (c *fakeConn) PrepareContext(context.Context, string) (driver.Stmt, error) {
	if err := c.f.call("prepare"); err != nil {
		return nil, err
	}
	return &fakeStmt{c.f}, nil
}

type fakeStmt struct{ f *fakeMySQL }

func (s *fakeStmt) Close() error                               { return nil }
func (s *fakeStmt) NumInput() int                              { return -1 }
func (s *fakeStmt) Exec([]driver.Value) (driver.Result, error) { panic("unused: ExecContext") }
func (s *fakeStmt) Query([]driver.Value) (driver.Rows, error)  { panic("unused: QueryContext") }
func (s *fakeStmt) CheckNamedValue(*driver.NamedValue) error   { return nil }
func (s *fakeStmt) ColumnConverter(int) driver.ValueConverter {
	return driver.DefaultParameterConverter
}

func (s *fakeStmt) ExecContext(context.Context, []driver.NamedValue) (driver.Result, error) {
	if err := s.f.call("stmt"); err != nil {
		return nil, err
	}
	return driver.RowsAffected(3), nil
}

func (s *fakeStmt) QueryContext(context.Context, []driver.NamedValue) (driver.Rows, error) {
	if err := s.f.call("stmt"); err != nil {
		return nil, err
	}
	return &fakeRows{f: s.f, left: s.f.rows}, nil
}

type fakeTx struct{ f *fakeMySQL }

func (t fakeTx) Commit() error   { return t.f.call("commit") }
func (t fakeTx) Rollback() error { return t.f.call("rollback") }

type fakeRows struct {
	f    *fakeMySQL
	left int
}

func (r *fakeRows) Columns() []string                                 { return []string{"n"} }
func (r *fakeRows) Close() error                                      { return nil }
func (r *fakeRows) ColumnTypeDatabaseTypeName(int) string             { return "BIGINT" }
func (r *fakeRows) ColumnTypeNullable(int) (bool, bool)               { return false, true }
func (r *fakeRows) ColumnTypePrecisionScale(int) (int64, int64, bool) { return 0, 0, false }
func (r *fakeRows) ColumnTypeScanType(int) reflect.Type               { return reflect.TypeFor[int64]() }
func (r *fakeRows) HasNextResultSet() bool                            { return false }
func (r *fakeRows) NextResultSet() error                              { return io.EOF }

func (r *fakeRows) Next(dest []driver.Value) error {
	if errs := r.f.fail["next"]; len(errs) > 0 {
		r.f.fail["next"] = errs[1:]
		return errs[0]
	}
	if r.left == 0 {
		return io.EOF
	}
	r.left--
	dest[0] = int64(r.left)
	return nil
}

func fakeDB(t testing.TB, f *fakeMySQL) *sql.DB {
	t.Helper()
	db := sql.OpenDB(TraceMySQL(f))
	t.Cleanup(func() { _ = db.Close() })
	return db
}

// sqlRunner is what *sql.DB, *sql.Conn and *sql.Tx have in common.
type sqlRunner interface {
	ExecContext(context.Context, string, ...any) (sql.Result, error)
	QueryContext(context.Context, string, ...any) (*sql.Rows, error)
	QueryRowContext(context.Context, string, ...any) *sql.Row
}

// statementKinds runs one statement of each kind, without and with arguments.
var statementKinds = []struct {
	name string
	run  func(context.Context, sqlRunner, ...any) error
}{
	{"exec", func(ctx context.Context, r sqlRunner, args ...any) error {
		_, err := r.ExecContext(ctx, "UPDATE tasks SET state='x'", args...)
		return err
	}},
	{"query", func(ctx context.Context, r sqlRunner, args ...any) error {
		rows, err := r.QueryContext(ctx, "SELECT n FROM tasks", args...)
		if err != nil {
			return err
		}
		defer rows.Close()
		for rows.Next() {
		}
		return rows.Err()
	}},
	{"query row", func(ctx context.Context, r sqlRunner, args ...any) error {
		var n int64
		return r.QueryRowContext(ctx, "SELECT n FROM tasks", args...).Scan(&n)
	}},
}

func TestMySQLStatementsCountOnce(t *testing.T) {
	for _, kind := range statementKinds {
		for _, args := range [][]any{nil, {7}} {
			t.Run(fmt.Sprintf("%s args=%d", kind.name, len(args)), func(t *testing.T) {
				f := &fakeMySQL{rows: 2}
				db := fakeDB(t, f)
				ctx, count := WithQueryCount(t.Context())
				if err := kind.run(ctx, db, args...); err != nil {
					t.Fatal(err)
				}
				if got := count.Count(); got != 1 {
					t.Fatalf("outside a transaction: count=%d, want 1 (sent %v)", got, f.sent)
				}

				ctx, count = WithQueryCount(t.Context())
				tx, err := db.BeginTx(ctx, nil)
				if err != nil {
					t.Fatal(err)
				}
				if got := count.Count(); got != 1 {
					t.Fatalf("after BEGIN: count=%d, want 1", got)
				}
				if err := kind.run(ctx, tx, args...); err != nil {
					t.Fatal(err)
				}
				if got := count.Count(); got != 2 {
					t.Fatalf("in a transaction: count=%d, want 2 (sent %v)", got, f.sent)
				}
				if err := tx.Commit(); err != nil {
					t.Fatal(err)
				}
				// A Rollback after Commit reaches no driver, as with pgx.
				_ = tx.Rollback()
				if got := count.Count(); got != 3 {
					t.Fatalf("after COMMIT: count=%d, want 3", got)
				}
			})
		}
	}
}

func TestMySQLRollbackCountsAndPingDoesNot(t *testing.T) {
	db := fakeDB(t, &fakeMySQL{})
	ctx, count := WithQueryCount(t.Context())
	if err := db.PingContext(ctx); err != nil {
		t.Fatal(err)
	}
	if got := count.Count(); got != 0 {
		t.Fatalf("ping: count=%d, want 0", got)
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	if got := count.Count(); got != 2 {
		t.Fatalf("BEGIN and ROLLBACK: count=%d, want 2", got)
	}
}

// database/sql runs a statement again after driver.ErrBadConn. Only the attempt
// that reached the server counts.
func TestMySQLRetriedBadConnectionCountsOnce(t *testing.T) {
	for _, tc := range []struct {
		op   string
		args []any
	}{{"exec", nil}, {"prepare", []any{7}}, {"stmt", []any{7}}} {
		t.Run(tc.op, func(t *testing.T) {
			f := &fakeMySQL{fail: map[string][]error{tc.op: {driver.ErrBadConn}}}
			db := fakeDB(t, f)
			ctx, count := WithQueryCount(t.Context())
			if _, err := db.ExecContext(ctx, "UPDATE tasks SET state='x'", tc.args...); err != nil {
				t.Fatal(err)
			}
			if len(f.fail[tc.op]) != 0 {
				t.Fatalf("the bad connection was never used (sent %v)", f.sent)
			}
			if got := count.Count(); got != 1 {
				t.Fatalf("count=%d, want 1 (sent %v)", got, f.sent)
			}
		})
	}
	t.Run("begin", func(t *testing.T) {
		db := fakeDB(t, &fakeMySQL{fail: map[string][]error{"begin": {driver.ErrBadConn}}})
		ctx, count := WithQueryCount(t.Context())
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		defer tx.Rollback()
		if got := count.Count(); got != 1 {
			t.Fatalf("count=%d, want 1", got)
		}
	})
}

// Errors reach the caller as the driver made them, and a failed statement still
// counts once.
func TestMySQLErrorsKeepTheirType(t *testing.T) {
	for _, tc := range []struct {
		op   string
		args []any
	}{{"exec", nil}, {"query", nil}, {"prepare", []any{7}}, {"stmt", []any{7}}} {
		for _, want := range []error{&mysql.MySQLError{Number: 1062, Message: "Duplicate entry"}, context.Canceled, context.DeadlineExceeded} {
			t.Run(tc.op+" "+want.Error(), func(t *testing.T) {
				db := fakeDB(t, &fakeMySQL{fail: map[string][]error{tc.op: {want}}})
				ctx, count := WithQueryCount(t.Context())
				var err error
				if tc.op == "query" || tc.op == "stmt" {
					var n int64
					err = db.QueryRowContext(ctx, "SELECT n FROM tasks", tc.args...).Scan(&n)
				} else {
					_, err = db.ExecContext(ctx, "UPDATE tasks SET state='x'", tc.args...)
				}
				if err != want {
					t.Fatalf("err=%#v, want the driver's %#v", err, want)
				}
				var me *mysql.MySQLError
				if _, ok := want.(*mysql.MySQLError); ok && !errors.As(err, &me) {
					t.Fatalf("errors.As does not find the MySQL error in %v", err)
				}
				if !errors.Is(err, want) {
					t.Fatalf("errors.Is(%v, %v) = false", err, want)
				}
				if got := count.Count(); got != 1 {
					t.Fatalf("count=%d, want 1", got)
				}
			})
		}
	}
}

// tracedBoth returns a context under a sampled Sentry transaction and a
// recording OTLP span, and a function that ends both and returns what each
// recorded, before scrubEvent.
func tracedBoth(t *testing.T) (context.Context, func() ([]*sentry.Span, tracetest.SpanStubs)) {
	t.Helper()
	transport := &testTransport{}
	client, err := sentry.NewClient(sentry.ClientOptions{
		Dsn: "https://public@example.invalid/1", Transport: transport,
		EnableTracing: true, TracesSampleRate: 1,
		Integrations: func([]sentry.Integration) []sentry.Integration { return nil },
	})
	if err != nil {
		t.Fatal(err)
	}
	exporter := tracetest.NewInMemoryExporter()
	provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
	t.Cleanup(func() { _ = provider.Shutdown(context.Background()) })
	ctx, server := provider.Tracer("test").Start(t.Context(), "server")
	tx := sentry.StartTransaction(sentry.SetHubOnContext(ctx, sentry.NewHub(client, sentry.NewScope())), "GET /test")
	// The transaction's context carries both parents.
	return tx.Context(), func() ([]*sentry.Span, tracetest.SpanStubs) {
		tx.Finish()
		client.Flush(flushTimeout)
		server.End()
		if len(transport.events) != 1 {
			t.Fatalf("sentry events=%d, want 1", len(transport.events))
		}
		spans := exporter.GetSpans()
		spans = slices.DeleteFunc(spans, func(s tracetest.SpanStub) bool { return s.Name == "server" })
		return transport.events[0].Spans, spans
	}
}

// Each statement of a traced request has a span named by PostgreSQL's rule,
// with the system mysql, and no argument or literal value in any field.
func TestMySQLSpansHaveNoArgumentValues(t *testing.T) {
	const secret = "secret-value-4711"
	f := &fakeMySQL{rows: 2, fail: map[string][]error{}}
	db := fakeDB(t, f)
	ctx, finish := tracedBoth(t)
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.ExecContext(ctx, "UPDATE `tasks` SET title=? WHERE lane=?", secret, 4711); err != nil {
		t.Fatal(err)
	}
	rows, err := tx.QueryContext(ctx, "SELECT n FROM `task_events` WHERE a=\""+secret+"\" # "+secret, []byte(secret))
	if err != nil {
		t.Fatal(err)
	}
	for rows.Next() {
	}
	if err := rows.Close(); err != nil {
		t.Fatal(err)
	}
	f.fail["stmt"] = []error{&mysql.MySQLError{Number: 1062, Message: "Duplicate entry '" + secret + "'"}}
	if _, err := tx.ExecContext(Label(ctx, "tasks.insert"), "INSERT INTO tasks(title) VALUES(?)", secret); err == nil {
		t.Fatal("want the driver's error")
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	sentrySpans, otelSpans := finish()

	labels := []string{"begin", "update tasks", "select task_events", "tasks.insert", "commit"}
	affected := []int64{0, 3, 2, 0, 0}
	if len(sentrySpans) != len(labels) || len(otelSpans) != len(labels) {
		t.Fatalf("spans: sentry=%d otel=%d, want %d", len(sentrySpans), len(otelSpans), len(labels))
	}
	for i, span := range sentrySpans {
		if span.Op != "db.sql.query" || span.Description != labels[i] || span.Data["db.system"] != "mysql" || span.Data["db.rows_affected"] != affected[i] {
			t.Fatalf("sentry span %d: op=%q description=%q data=%v", i, span.Op, span.Description, span.Data)
		}
		wantStatus := sentry.SpanStatusOK
		if labels[i] == "tasks.insert" {
			wantStatus = sentry.SpanStatusInternalError
		}
		if span.Status != wantStatus {
			t.Fatalf("sentry span %d: status=%v, want %v", i, span.Status, wantStatus)
		}
		// Ids and timestamps are random digits, so only the text fields are
		// searched for the numeric argument.
		text := fmt.Sprintf("%s %s %v %v", span.Op, span.Description, span.Data, span.Tags)
		if whole := fmt.Sprintf("%+v %s", span, text); strings.Contains(whole, secret) || strings.Contains(text, "4711") {
			t.Fatalf("sentry span %d carries a value: %s", i, whole)
		}
	}
	texts := []string{"begin", "UPDATE ? SET title=? WHERE lane=?", "SELECT n FROM ? WHERE a=?", "INSERT INTO tasks(title) VALUES(?)", "commit"}
	for i, span := range otelSpans {
		if got := attrString(span.Attributes, "db.system"); got != "mysql" {
			t.Fatalf("otel span %d: db.system=%q", i, got)
		}
		if got := attrString(span.Attributes, "db.query.text"); got != texts[i] {
			t.Fatalf("otel span %d: db.query.text=%q, want %q", i, got, texts[i])
		}
		if got := attrString(span.Attributes, "db.query.label"); got != labels[i] {
			t.Fatalf("otel span %d: label=%q, want %q", i, got, labels[i])
		}
		values := []string{span.Name, span.Status.Description}
		for _, kv := range span.Attributes {
			values = append(values, kv.Value.Emit())
		}
		for _, event := range span.Events {
			values = append(values, event.Name)
			for _, kv := range event.Attributes {
				values = append(values, kv.Value.Emit())
			}
		}
		for _, value := range values {
			if strings.Contains(value, secret) || strings.Contains(value, "4711") {
				t.Fatalf("otel span %d carries a value: %q", i, value)
			}
		}
	}
}

// A statement that fails while its rows are read marks its span.
func TestMySQLRowsErrorMarksSpan(t *testing.T) {
	db := fakeDB(t, &fakeMySQL{rows: 1, fail: map[string][]error{"next": {mysql.ErrInvalidConn}}})
	ctx, finish := tracedBoth(t)
	var n int64
	if err := db.QueryRowContext(ctx, "SELECT n FROM tasks").Scan(&n); err != mysql.ErrInvalidConn {
		t.Fatalf("err=%v", err)
	}
	sentrySpans, otelSpans := finish()
	if len(sentrySpans) != 1 || sentrySpans[0].Status != sentry.SpanStatusInternalError || len(otelSpans) != 1 || otelSpans[0].Status.Description != "" {
		t.Fatalf("sentry=%+v otel=%+v", sentrySpans, otelSpans)
	}
}

// A retried attempt leaves no span: one statement, one span.
func TestMySQLRetriedBadConnectionHasOneSpan(t *testing.T) {
	db := fakeDB(t, &fakeMySQL{fail: map[string][]error{"stmt": {driver.ErrBadConn}}})
	ctx, finish := tracedBoth(t)
	if _, err := db.ExecContext(ctx, "UPDATE tasks SET state=?", "x"); err != nil {
		t.Fatal(err)
	}
	sentrySpans, otelSpans := finish()
	if len(sentrySpans) != 1 || len(otelSpans) != 1 {
		t.Fatalf("spans: sentry=%d otel=%d, want 1", len(sentrySpans), len(otelSpans))
	}
}

func TestNormalizeMySQL(t *testing.T) {
	for _, test := range []struct{ sql, want string }{
		{"SELECT d.`key` FROM documents d WHERE d.id=?", "SELECT d.? FROM documents d WHERE d.id=?"},
		{"SELECT `a``b`, \"private\", 'private' FROM t", "SELECT ?, ?, ? FROM t"},
		{"SELECT 1 # private 'text\n FROM t -- private\n", "SELECT ? FROM t"},
		// "--" with no space is two minus signs in MySQL.
		{"SELECT 5--'private'", "SELECT ?--?"},
		{"SELECT E'a\\'b', 'private'", "[filtered statement]"},
		{"SELECT `unterminated", "[filtered statement]"},
	} {
		if got := normalizeStatement(test.sql, true); got != test.want {
			t.Errorf("normalizeStatement(%q) = %q, want %q", test.sql, got, test.want)
		}
	}
}

// BenchmarkMySQLHook is the cost of the hook on a statement that nothing
// traces or counts: "bare" is the driver alone, "hooked" is behind TraceMySQL.
func BenchmarkMySQLHook(b *testing.B) {
	for _, args := range [][]any{nil, {7}} {
		for _, kind := range statementKinds[:2] {
			for _, conn := range []string{"bare", "hooked"} {
				b.Run(fmt.Sprintf("%s/args=%d/%s", kind.name, len(args), conn), func(b *testing.B) {
					var connector driver.Connector = &fakeMySQL{rows: 1, quiet: true}
					if conn == "hooked" {
						connector = TraceMySQL(connector)
					}
					db := sql.OpenDB(connector)
					defer db.Close()
					ctx := context.Background()
					b.ReportAllocs()
					for b.Loop() {
						if err := kind.run(ctx, db, args...); err != nil {
							b.Fatal(err)
						}
					}
				})
			}
		}
	}
}
