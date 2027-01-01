package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"errors"
	"os"
	"regexp"
	"testing"

	"github.com/go-sql-driver/mysql"

	"github.com/mgh3326/handoffkeep/internal/mysqlurl"
	"github.com/mgh3326/handoffkeep/internal/testdb"
)

// databases is the store tests' one MySQL pool. It has no build tag, so a test
// that leases from it runs wherever the package's tests run.
var databases = testdb.NewMySQLPool(func(ctx context.Context, url string) error {
	s, err := Open(ctx, url)
	if err == nil {
		s.Close()
	}
	return err
})

func TestMain(m *testing.M) { os.Exit(databases.Run(m)) }

// mysqlSchemaStore is schemaStore on MySQL: a Store opened through Open, as
// production opens it, on a clean migrated database leased for the test.
func mysqlSchemaStore(t *testing.T) *Store {
	t.Helper()
	s, _ := mysqlSchemaStoreAt(t)
	return s
}

// mysqlSchemaStoreAt is mysqlSchemaStore for a test that also needs the
// database's URL, to open a second connection or pool on it. Register that
// connection's cleanup after this call, so it closes before the lease ends.
func mysqlSchemaStoreAt(t *testing.T) (*Store, string) {
	t.Helper()
	url := databases.Database(t)
	s, err := Open(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s, url
}

// mysqlSetupExec runs one setup statement that writes tables by hand, on a
// connection of its own with @hk_bulk_load=1: a sync trigger would otherwise
// queue a sync_log row with no sync_id, which the lease cleanup refuses. The
// bypass skips every guarded trigger, not only the sync ones. Only test code
// may set it (mysql_bulk_load_lint_test.go).
func mysqlSetupExec(t *testing.T, s *Store, query string, args ...any) sql.Result {
	t.Helper()
	conn, err := s.mysqlPool.Conn(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer conn.Close()
	// A connection that may still bypass the triggers must not reach the store.
	defer func() {
		if _, err := conn.ExecContext(context.Background(), "SET @hk_bulk_load=NULL"); err != nil {
			_ = conn.Raw(func(any) error { return driver.ErrBadConn })
		}
	}()
	if _, err := conn.ExecContext(t.Context(), "SET @hk_bulk_load=1"); err != nil {
		t.Fatal(err)
	}
	result, err := conn.ExecContext(t.Context(), query, args...)
	if err != nil {
		t.Fatal(err)
	}
	return result
}

// mysqlSetupInsert is mysqlSetupExec for an insert, answering the new row's id.
func mysqlSetupInsert(t *testing.T, s *Store, query string, args ...any) int64 {
	t.Helper()
	id, err := mysqlSetupExec(t, s, query, args...).LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// mysqlQueryCounter is queryCounter for a MySQL store. It is filled by the
// connections of one pool and holds every statement they sent, with the
// arguments the driver got, and no transaction begin or commit.
type mysqlQueryCounter struct{ queryCounter }

// QueryCount is how many statements were sent. It hides queryCounter's, which
// counts SELECT texts only and would miss a "(SELECT ...) UNION" or a WITH.
func (c *mysqlQueryCounter) QueryCount() int64 {
	c.mu.Lock()
	defer c.mu.Unlock()
	return int64(len(c.statements))
}

// mysqlTransactionBoundary matches the statements that only open or close a
// transaction or a savepoint. database/sql's BeginTx and Commit send theirs
// past the recording methods; the store's snapshot and savepoints send text.
var mysqlTransactionBoundary = regexp.MustCompile(`(?i)^\s*(BEGIN|START\s+TRANSACTION|SET\s+TRANSACTION|COMMIT|ROLLBACK|SAVEPOINT|RELEASE\s+SAVEPOINT)\b`)

func (c *mysqlQueryCounter) record(query string, args []driver.NamedValue, err error) {
	// ErrSkip: database/sql prepares the statement and sends it then, so it
	// counts there. ErrBadConn: nothing was sent.
	if errors.Is(err, driver.ErrSkip) || errors.Is(err, driver.ErrBadConn) || mysqlTransactionBoundary.MatchString(query) {
		return
	}
	var values []any
	for _, arg := range args {
		values = append(values, arg.Value)
	}
	c.mu.Lock()
	c.statements = append(c.statements, capturedStatement{SQL: query, Args: values})
	c.mu.Unlock()
}

// mysqlCountingStore is mysqlSchemaStore with a pool that records its
// statements. The leased database is already migrated.
func mysqlCountingStore(t *testing.T) (*Store, *mysqlQueryCounter) {
	t.Helper()
	cfg, err := mysqlurl.Parse(databases.Database(t))
	if err != nil {
		t.Fatal(err)
	}
	dsn := cfg.FormatDSN()
	connector, err := mysql.MySQLDriver{}.OpenConnector(dsn)
	if err != nil {
		t.Fatal(err)
	}
	counter := &mysqlQueryCounter{}
	db := sql.OpenDB(recordingConnector{connector, counter})
	// The limits of openMySQL's pool, so a hold-and-wait shows here too.
	db.SetMaxOpenConns(mysqlMaxOpenConns)
	db.SetMaxIdleConns(mysqlMaxIdleConns)
	t.Cleanup(func() { _ = db.Close() })
	return &Store{mysqlPool: db, mysqlDSN: dsn, dialect: mysqlDialect, queries: sqlQuerier{db}}, counter
}

type recordingConnector struct {
	driver.Connector
	counter *mysqlQueryCounter
}

// The interfaces of go-sql-driver/mysql that database/sql looks for. The
// recording wrappers embed them, so what they do not override stays the
// driver's.
type recordableConn interface {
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

type recordableStmt interface {
	driver.Stmt
	driver.StmtExecContext
	driver.StmtQueryContext
	driver.NamedValueChecker
	driver.ColumnConverter
}

var errRecordingDriverShape = errors.New("mysql driver value lacks an expected interface")

func (c recordingConnector) Connect(ctx context.Context) (driver.Conn, error) {
	conn, err := c.Connector.Connect(ctx)
	if err != nil {
		return nil, err
	}
	full, ok := conn.(recordableConn)
	if !ok {
		_ = conn.Close()
		return nil, errRecordingDriverShape
	}
	return recordingConn{full, c.counter}, nil
}

type recordingConn struct {
	recordableConn
	counter *mysqlQueryCounter
}

func (c recordingConn) ExecContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Result, error) {
	result, err := c.recordableConn.ExecContext(ctx, query, args)
	c.counter.record(query, args, err)
	return result, err
}

func (c recordingConn) QueryContext(ctx context.Context, query string, args []driver.NamedValue) (driver.Rows, error) {
	rows, err := c.recordableConn.QueryContext(ctx, query, args)
	c.counter.record(query, args, err)
	return rows, err
}

// PrepareContext is the first half of a statement with arguments; its
// execution is what counts, and a failed prepare is the whole statement.
func (c recordingConn) PrepareContext(ctx context.Context, query string) (driver.Stmt, error) {
	stmt, err := c.recordableConn.PrepareContext(ctx, query)
	if err != nil {
		c.counter.record(query, nil, err)
		return nil, err
	}
	full, ok := stmt.(recordableStmt)
	if !ok {
		_ = stmt.Close()
		return nil, errRecordingDriverShape
	}
	return recordingStmt{full, query, c.counter}, nil
}

type recordingStmt struct {
	recordableStmt
	query   string
	counter *mysqlQueryCounter
}

func (s recordingStmt) ExecContext(ctx context.Context, args []driver.NamedValue) (driver.Result, error) {
	result, err := s.recordableStmt.ExecContext(ctx, args)
	s.counter.record(s.query, args, err)
	return result, err
}

func (s recordingStmt) QueryContext(ctx context.Context, args []driver.NamedValue) (driver.Rows, error) {
	rows, err := s.recordableStmt.QueryContext(ctx, args)
	s.counter.record(s.query, args, err)
	return rows, err
}
