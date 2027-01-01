package telemetry

import (
	"context"
	"database/sql/driver"
	"errors"
	"io"
	"regexp"
	"time"
)

// mysqlSQL names and scrubs MySQL text, where an identifier is quoted with
// backticks and a double quote delimits a string.
var mysqlSQL = sqlDialect{
	system:   "mysql",
	relation: regexp.MustCompile("(?i)\\b(?:from|into|update|join)\\s+`?([a-z_][a-z0-9_]*)`?(?:[\\s(),;]|$)"),
	mysql:    true,
}

// The interfaces of go-sql-driver/mysql that database/sql looks for. The
// wrappers embed them, so every method they do not override stays the driver's.
type mysqlDriverConn interface {
	driver.Conn
	driver.ConnBeginTx
	driver.ConnPrepareContext
	driver.ExecerContext
	driver.QueryerContext
	driver.Pinger
	driver.NamedValueChecker
	driver.SessionResetter
	driver.Validator
}

type mysqlDriverStmt interface {
	driver.Stmt
	driver.StmtExecContext
	driver.StmtQueryContext
	driver.NamedValueChecker
	driver.ColumnConverter
}

type mysqlDriverRows interface {
	driver.RowsColumnTypeDatabaseTypeName
	driver.RowsColumnTypeNullable
	driver.RowsColumnTypePrecisionScale
	driver.RowsColumnTypeScanType
	driver.RowsNextResultSet
}

var errMySQLDriverShape = errors.New("telemetry: mysql driver value lacks an expected interface")

// TraceMySQL wraps the connector of go-sql-driver/mysql so that the statements
// of its connections are counted and traced by the rules QueryTracer applies to
// PostgreSQL. Each Query, QueryRow and Exec counts once, however many round
// trips the driver makes, and so does each BEGIN, COMMIT and ROLLBACK, which
// pgx runs as statements. Ping and the session settings of a new connection do
// not count, as on PostgreSQL. An attempt the driver refused with
// driver.ErrBadConn sent nothing and is not counted; database/sql retries it.
//
// The wrappers never read argument values or error text, and every error is the
// driver's own.
func TraceMySQL(connector driver.Connector) driver.Connector {
	return mysqlConnector{connector}
}

type mysqlConnector struct{ driver.Connector }

func (c mysqlConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	full, ok := conn.(mysqlDriverConn)
	if !ok {
		_ = conn.Close()
		return nil, errMySQLDriverShape
	}
	return tracedConn{full}, nil
}

// traceStart is the start time of a statement that a backend will record under
// ctx, and zero otherwise.
func traceStart(ctx context.Context) time.Time {
	if sentryOn, otelOn := traced(ctx); !sentryOn && !otelOn {
		return time.Time{}
	}
	return time.Now()
}

// sent reports whether err ends a statement. The other two answers make
// database/sql run it again: ErrSkip by preparing it, ErrBadConn on another
// connection.
func sent(err error) bool {
	return !errors.Is(err, driver.ErrSkip) && !errors.Is(err, driver.ErrBadConn)
}

// observe counts one statement and, when start is set, opens its spans.
func observe(ctx context.Context, query string, start time.Time) querySpans {
	countStatement(ctx)
	if start.IsZero() {
		return querySpans{}
	}
	_, spans := startSpans(ctx, mysqlSQL, query, start)
	return spans
}

func observeExec(ctx context.Context, query string, start time.Time, result driver.Result, err error) {
	if !sent(err) {
		return
	}
	spans := observe(ctx, query, start)
	var affected int64
	if err == nil && !start.IsZero() {
		affected, _ = result.RowsAffected()
	}
	spans.end(affected, err != nil)
}

// observeQuery observes a statement that returns rows. Under a trace its span
// stays open until the rows close, as on PostgreSQL.
func observeQuery(ctx context.Context, query string, start time.Time, rows driver.Rows, err error) (driver.Rows, error) {
	if !sent(err) {
		return rows, err
	}
	spans := observe(ctx, query, start)
	if start.IsZero() {
		return rows, err
	}
	if err != nil {
		spans.end(0, true)
		return rows, err
	}
	full, ok := rows.(mysqlDriverRows)
	if !ok {
		spans.end(0, false)
		return rows, nil
	}
	return &tracedRows{mysqlDriverRows: full, spans: spans}, nil
}

type tracedConn struct{ mysqlDriverConn }

func (c tracedConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	start := traceStart(ctx)
	result, err := c.mysqlDriverConn.ExecContext(ctx, query, args)
	observeExec(ctx, query, start, result, err)
	return result, err
}

func (c tracedConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	start := traceStart(ctx)
	rows, err := c.mysqlDriverConn.QueryContext(ctx, query, args)
	return observeQuery(ctx, query, start, rows, err)
}

// PrepareContext is the first half of a statement with arguments, which the
// driver does not interpolate. Its execution is what counts; a prepare that
// fails is the whole statement.
func (c tracedConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	start := traceStart(ctx)
	stmt, err := c.mysqlDriverConn.PrepareContext(ctx, query)
	if err != nil {
		if sent(err) {
			observe(ctx, query, start).end(0, true)
		}
		return nil, err
	}
	full, ok := stmt.(mysqlDriverStmt)
	if !ok {
		_ = stmt.Close()
		return nil, errMySQLDriverShape
	}
	return &tracedStmt{mysqlDriverStmt: full, query: query, prepared: start}, nil
}

func (c tracedConn) BeginTx(ctx context.Context, opts driver.TxOptions) (driver.Tx, error) {
	start := traceStart(ctx)
	tx, err := c.mysqlDriverConn.BeginTx(ctx, opts)
	if sent(err) {
		observe(ctx, "begin", start).end(0, err != nil)
	}
	if err != nil {
		return nil, err
	}
	return tracedTx{Tx: tx, ctx: ctx}, nil
}

type tracedStmt struct {
	mysqlDriverStmt
	query string
	// prepared is when the traced prepare began. The first execution's span
	// starts there, so it covers both round trips, as on PostgreSQL.
	prepared time.Time
}

func (s *tracedStmt) start(ctx context.Context) time.Time {
	start := traceStart(ctx)
	if !start.IsZero() && !s.prepared.IsZero() {
		start = s.prepared
	}
	s.prepared = time.Time{}
	return start
}

func (s *tracedStmt) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	start := s.start(ctx)
	result, err := s.mysqlDriverStmt.ExecContext(ctx, args)
	observeExec(ctx, s.query, start, result, err)
	return result, err
}

func (s *tracedStmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	start := s.start(ctx)
	rows, err := s.mysqlDriverStmt.QueryContext(ctx, args)
	return observeQuery(ctx, s.query, start, rows, err)
}

// tracedTx keeps the context of BEGIN: driver.Tx takes none for COMMIT and
// ROLLBACK.
type tracedTx struct {
	driver.Tx
	ctx context.Context
}

func (t tracedTx) Commit() error   { return t.finish("commit", t.Tx.Commit) }
func (t tracedTx) Rollback() error { return t.finish("rollback", t.Tx.Rollback) }

func (t tracedTx) finish(statement string, run func() error) error {
	start := traceStart(t.ctx)
	err := run()
	if sent(err) {
		observe(t.ctx, statement, start).end(0, err != nil)
	}
	return err
}

// tracedRows ends the spans of a traced query when its rows close. For a read,
// db.rows_affected is the number of rows read.
type tracedRows struct {
	mysqlDriverRows
	spans  querySpans
	read   int64
	failed bool
}

func (r *tracedRows) Next(dest []driver.Value) error {
	err := r.mysqlDriverRows.Next(dest)
	switch {
	case err == nil:
		r.read++
	case err != io.EOF:
		r.failed = true
	}
	return err
}

func (r *tracedRows) NextResultSet() error {
	err := r.mysqlDriverRows.NextResultSet()
	if err != nil && err != io.EOF {
		r.failed = true
	}
	return err
}

func (r *tracedRows) Close() error {
	err := r.mysqlDriverRows.Close()
	r.spans.end(r.read, r.failed || err != nil)
	return err
}
