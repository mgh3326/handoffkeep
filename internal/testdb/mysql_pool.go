package testdb

import (
	"context"
	"database/sql"
	"fmt"
	"os"
	"reflect"
	"slices"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mgh3326/handoffkeep/internal/mysqlurl"
)

// MySQLPool owns one test process's idle databases. Give each migration
// function its own pool and call os.Exit(pool.Run(m)) in TestMain.
type MySQLPool struct {
	migrate    func(context.Context, string) error
	mu         sync.Mutex
	idle       []*fixture
	quarantine []*mysqlDatabase
}

func NewMySQLPool(migrate func(context.Context, string) error) *MySQLPool {
	return &MySQLPool{migrate: migrate}
}

func (p *MySQLPool) Run(m *testing.M) int {
	code := m.Run()
	for _, db := range p.retired() {
		if err := db.drop(); err != nil {
			fmt.Fprintln(os.Stderr, err)
			code = 1
		}
	}
	return code
}

// Called after all test and parent cleanups, when leaked transaction
// holders have had a chance to release metadata locks.
func (p *MySQLPool) retired() []*mysqlDatabase {
	dbs := p.quarantine
	for _, f := range p.idle {
		dbs = append(dbs, f.mysqlDatabase)
	}
	return dbs
}

type fixture struct {
	charset, collation string
	*mysqlDatabase
	base     map[string]table
	triggers [][]any
	routines [][]any
	events   [][]any
}

type table struct {
	ddl     string
	next    string
	columns []string
	rows    [][]any
}

// Database leases a migrated database until cleanup. Register all connection
// cleanups after this call, so they run before the lease is returned.
func (p *MySQLPool) Database(t testing.TB) string {
	t.Helper()
	raw := mysqlAddress(t)
	p.mu.Lock()
	var f *fixture
	// Prefer the most recently returned database, including after a
	// previous test held several leases at once.
	for i := len(p.idle) - 1; i >= 0; i-- {
		candidate := p.idle[i]
		if candidate.server == raw {
			f = candidate
			p.idle = slices.Delete(p.idle, i, i+1)
			break
		}
	}
	p.mu.Unlock()
	ready := f != nil
	if !ready {
		f = &fixture{mysqlDatabase: newMySQLDatabase(t)}
	}
	t.Cleanup(func() {
		if ready {
			reusable, err := f.reset()
			if err != nil {
				t.Errorf("reset %s: %v", f.name, err)
			}
			if reusable && err == nil {
				p.mu.Lock()
				p.idle = append(p.idle, f)
				p.mu.Unlock()
				return
			}
		}
		// DROP can wait for a transaction held until the parent cleanup.
		// Quarantined names are never offered to another lease.
		p.mu.Lock()
		p.quarantine = append(p.quarantine, f.mysqlDatabase)
		p.mu.Unlock()
	})
	if !ready {
		if err := p.migrate(t.Context(), f.url); err != nil {
			t.Fatal(err)
		}
		if err := f.snapshot(t.Context()); err != nil {
			t.Fatal(err)
		}
		ready = true
	}
	return f.url
}

// Use one private session for the batched reads and all FK overrides.
// Closing it also discards those settings on every error path.
func (f *fixture) connect() (*sql.DB, error) {
	cfg, err := mysqlurl.Parse(f.url)
	if err != nil {
		return nil, err
	}
	cfg.MultiStatements = true
	cfg.ParseTime = false
	db, err := sql.Open("mysql", cfg.FormatDSN())
	if err == nil {
		db.SetMaxOpenConns(1)
	}
	return db, err
}

func (f *fixture) snapshot(ctx context.Context) error {
	db, err := f.connect()
	if err != nil {
		return err
	}
	defer db.Close()
	f.charset, f.collation, err = defaults(ctx, db)
	if err != nil {
		return err
	}
	f.triggers, err = triggers(ctx, db)
	if err != nil {
		return err
	}
	f.routines, f.events, err = objects(ctx, db)
	if err != nil {
		return err
	}
	f.base, err = readTables(ctx, db, nil)
	return err
}

func (f *fixture) reset() (bool, error) {
	if err := f.checkSync(); err != nil {
		return false, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
	defer cancel()
	// COM_QUIT has no acknowledgement. Allow a connection that the client
	// just closed to disappear from the server's thread list.
	for attempt := 0; ; attempt++ {
		var open int
		if err := f.admin.QueryRowContext(ctx, "SELECT COUNT(*) FROM performance_schema.threads WHERE processlist_db=? AND type='FOREGROUND'", f.name).Scan(&open); err != nil {
			return false, err
		}
		if open == 0 {
			break
		}
		if attempt == 5 {
			return false, fmt.Errorf("%d connections still open", open)
		}
		time.Sleep(10 * time.Millisecond)
	}
	db, err := f.connect()
	if err != nil {
		return false, err
	}
	defer db.Close()
	charset, collation, err := defaults(ctx, db)
	if err != nil || charset != f.charset || collation != f.collation {
		return false, err
	}
	current, err := triggers(ctx, db)
	if err != nil || !reflect.DeepEqual(current, f.triggers) {
		return false, err
	}
	routines, events, err := objects(ctx, db)
	if err != nil || !reflect.DeepEqual(routines, f.routines) || !reflect.DeepEqual(events, f.events) {
		return false, err
	}
	tables, err := readTables(ctx, db, f.base)
	if err != nil || len(tables) != len(f.base) {
		return false, err
	}
	for name, before := range f.base {
		if tables[name].ddl != before.ddl {
			return false, nil
		}
	}
	// TRUNCATE bypasses append-only triggers and resets AUTO_INCREMENT.
	// Suppress sync triggers only on the private seed replay session.
	if _, err = db.ExecContext(ctx, "SET FOREIGN_KEY_CHECKS=0, @hk_bulk_load=1, sql_mode=CONCAT_WS(',',@@sql_mode,'NO_AUTO_VALUE_ON_ZERO')"); err != nil {
		return false, err
	}
	for name, before := range f.base {
		after := tables[name]
		if before.next == after.next && reflect.DeepEqual(before.rows, after.rows) {
			continue
		}
		if err := before.restore(ctx, db, name); err != nil {
			return false, fmt.Errorf("restore %s: %w", name, err)
		}
	}
	return true, nil
}

func quoteName(name string) string { return "`" + strings.ReplaceAll(name, "`", "``") + "`" }

func (b table) restore(ctx context.Context, db *sql.DB, name string) error {
	if _, err := db.ExecContext(ctx, "TRUNCATE TABLE "+quoteName(name)); err != nil {
		return err
	}
	if len(b.rows) > 0 {
		marks := strings.Repeat("?,", len(b.columns)-1) + "?"
		insert := "INSERT INTO " + quoteName(name) + " (" + strings.Join(b.columns, ",") + ") VALUES (" + marks + ")"
		for _, row := range b.rows {
			if _, err := db.ExecContext(ctx, insert, row...); err != nil {
				return err
			}
		}
	}
	if b.next != "" {
		_, err := db.ExecContext(ctx, "ALTER TABLE "+quoteName(name)+" "+b.next)
		return err
	}
	return nil
}

func defaults(ctx context.Context, db *sql.DB) (string, string, error) {
	var charset, collation string
	err := db.QueryRowContext(ctx, `SELECT default_character_set_name, default_collation_name
 FROM information_schema.schemata WHERE schema_name=DATABASE()`).Scan(&charset, &collation)
	return charset, collation, err
}

func triggers(ctx context.Context, db *sql.DB) ([][]any, error) {
	rows, err := db.QueryContext(ctx, `SELECT trigger_name,event_object_table,event_manipulation,action_timing,action_order,action_statement,sql_mode,definer,character_set_client,collation_connection,database_collation FROM information_schema.triggers WHERE trigger_schema=DATABASE() ORDER BY trigger_name`)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	_, data, err := readRows(rows)
	return data, err
}

// Routines and events are schema objects too: a procedure or event left by
// a test must not reach the next lessee. Read both in one round trip.
func objects(ctx context.Context, db *sql.DB) ([][]any, [][]any, error) {
	rows, err := db.QueryContext(ctx, `SELECT routine_name,routine_type,routine_body,routine_definition,is_deterministic,sql_data_access,security_type,sql_mode,routine_comment,definer,character_set_client,collation_connection,database_collation FROM information_schema.routines WHERE routine_schema=DATABASE() ORDER BY routine_name,routine_type;SELECT event_name,definer,time_zone,event_body,event_definition,event_type,execute_at,interval_value,interval_field,sql_mode,starts,ends,status,on_completion,event_comment,character_set_client,collation_connection,database_collation FROM information_schema.events WHERE event_schema=DATABASE() ORDER BY event_name`)
	if err != nil {
		return nil, nil, err
	}
	defer rows.Close()
	_, routines, err := readRows(rows)
	if err != nil {
		return nil, nil, err
	}
	if !rows.NextResultSet() {
		if err := rows.Err(); err != nil {
			return nil, nil, err
		}
		return nil, nil, fmt.Errorf("missing events result")
	}
	_, events, err := readRows(rows)
	return routines, events, err
}

// SHOW CREATE includes indexes, constraints, generated expressions and the
// live next id (information_schema statistics can be cached for 24 hours).
// Split the next id only from the table options outside quotes: a column
// default may itself contain " AUTO_INCREMENT=9".
func splitNextID(ddl string) (string, string) {
	const key = "AUTO_INCREMENT="
	depth := 0
	quote := byte(0)
	for i := 0; i < len(ddl); i++ {
		c := ddl[i]
		if quote != 0 {
			if c == '\\' && quote != '`' && i+1 < len(ddl) {
				i++
				continue
			}
			if c == quote {
				if i+1 < len(ddl) && ddl[i+1] == quote {
					i++
					continue
				}
				quote = 0
			}
			continue
		}
		switch c {
		case '\'', '"', '`':
			quote = c
		case '(':
			depth++
		case ')':
			if depth > 0 {
				depth--
			}
		default:
			if depth != 0 || (c != ' ' && c != '\t' && c != '\n' && c != ',') {
				continue
			}
			if i+1 >= len(ddl) {
				continue
			}
			rest := ddl[i+1:]
			if len(rest) < len(key) || !strings.EqualFold(rest[:len(key)], key) {
				continue
			}
			start := i + 1
			end := start + len(key)
			for end < len(ddl) && ddl[end] >= '0' && ddl[end] <= '9' {
				end++
			}
			if end == start+len(key) {
				continue
			}
			return ddl[:i] + ddl[end:], ddl[start:end]
		}
	}
	return ddl, ""
}

// Batch the reads into one round trip. One row beyond the original seeds
// suffices to detect additions even in a test that populated a large table.
func readTables(ctx context.Context, db *sql.DB, base map[string]table) (map[string]table, error) {
	names, err := db.QueryContext(ctx, "SHOW FULL TABLES")
	if err != nil {
		return nil, err
	}
	defer names.Close()
	var list []string
	var batch strings.Builder
	for names.Next() {
		var name, kind string
		if err := names.Scan(&name, &kind); err != nil {
			return nil, err
		}
		if base != nil {
			if _, ok := base[name]; !ok || kind != "BASE TABLE" {
				return nil, nil
			}
		}
		list = append(list, name)
		fmt.Fprintf(&batch, "SHOW CREATE TABLE %s;SELECT * FROM %s", quoteName(name), quoteName(name))
		if base != nil {
			fmt.Fprintf(&batch, " LIMIT %d", len(base[name].rows)+1)
		}
		batch.WriteString(";")
	}
	if err := names.Err(); err != nil {
		return nil, err
	}
	result := make(map[string]table)
	if len(list) == 0 || base != nil && len(list) != len(base) {
		return result, nil
	}
	rows, err := db.QueryContext(ctx, batch.String())
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for i, name := range list {
		if i > 0 && !rows.NextResultSet() {
			return nil, fmt.Errorf("missing definition for %s: %w", name, rows.Err())
		}
		var got, ddl string
		if !rows.Next() {
			return nil, fmt.Errorf("empty definition for %s", name)
		}
		if err := rows.Scan(&got, &ddl); err != nil {
			return nil, err
		}
		if got != name || !rows.NextResultSet() {
			return nil, fmt.Errorf("missing data for %s: %w", name, rows.Err())
		}
		columns, data, err := readRows(rows)
		if err != nil {
			return nil, err
		}
		clean, next := splitNextID(ddl)
		result[name] = table{clean, next, columns, data}
	}
	return result, rows.Err()
}

func readRows(rows *sql.Rows) ([]string, [][]any, error) {
	cols, err := rows.Columns()
	if err != nil {
		return nil, nil, err
	}
	types, err := rows.ColumnTypes()
	if err != nil {
		return nil, nil, err
	}
	for i, name := range cols {
		cols[i] = quoteName(name)
	}
	var data [][]any
	dest := make([]any, len(cols))
	for rows.Next() {
		values := make([]any, len(cols))
		for i := range values {
			dest[i] = &values[i]
		}
		if err := rows.Scan(dest...); err != nil {
			return nil, nil, err
		}
		// Text-protocol fields arrive as byte slices. Replay JSON as UTF-8
		// text (a binary string is invalid JSON); preserve binary seed keys.
		for i, v := range values {
			if b, ok := v.([]byte); ok && types[i].DatabaseTypeName() == "JSON" {
				values[i] = string(b)
			}
		}
		data = append(data, values)
	}
	return cols, data, rows.Err()
}
