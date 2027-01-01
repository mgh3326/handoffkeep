package store

import (
	"context"
	"database/sql"
	"fmt"
	"time"

	"github.com/go-sql-driver/mysql"
	"github.com/mgh3326/handoffkeep/internal/mysqlurl"
	"github.com/mgh3326/handoffkeep/internal/telemetry"
)

// The limits of every MySQL pool (hk 9696). The production server accepts 200
// connections, shared by both hk services, the panewire hub, mergewake and
// brewdial. The worst moment is a blue-green swap: two services of two colours
// each is 4 pools, and 4 x 40 = 160 leaves 40 for the other clients. A caller
// over the cap waits for a free connection under its own context.
// This budget holds only when every running serve process has the cap; it does
// not hold during the first rollout from, or a rollback to, a release without it.
//
// mysqlMaxOpenConns stays at or above workerPoolFloor. A request path must not
// hold one pooled connection while it asks for a second: a full pool of such
// holders waits on itself until their contexts end.
const (
	mysqlMaxOpenConns    = 40
	mysqlMaxIdleConns    = 10
	mysqlConnMaxIdleTime = 5 * time.Minute
)

func openMySQL(ctx context.Context, rawURL string) (*Store, error) {
	db, dsn, err := openMySQLPoolDSN(ctx, rawURL, nil)
	if err != nil {
		return nil, err
	}
	if err = migrateMySQL(ctx, db, mysqlMigrations); err != nil {
		db.Close()
		return nil, err
	}
	return &Store{mysqlPool: db, mysqlDSN: dsn, dialect: mysqlDialect, queries: sqlQuerier{db}}, nil
}

// openMySQLReadOnly is OpenReadOnly for a mysql:// URL: it runs no migration,
// and every connection sets transaction_read_only, so MySQL refuses any write
// through the pool (error 1792), as default_transaction_read_only does on
// PostgreSQL.
func openMySQLReadOnly(ctx context.Context, rawURL string) (*Store, error) {
	db, dsn, err := openMySQLPoolDSN(ctx, rawURL, map[string]string{"transaction_read_only": "1"})
	if err != nil {
		return nil, err
	}
	return &Store{mysqlPool: db, mysqlDSN: dsn, dialect: mysqlDialect, queries: sqlQuerier{db}}, nil
}

// openMySQLPool opens and pings a MySQL pool for rawURL, with extra session
// variables set on every connection.
func openMySQLPool(ctx context.Context, rawURL string, session map[string]string) (*sql.DB, error) {
	db, _, err := openMySQLPoolDSN(ctx, rawURL, session)
	return db, err
}

// openMySQLPoolDSN is openMySQLPool that also returns the DSN the pool dials
// with, so ProbeNewConnection can dial the same configuration.
func openMySQLPoolDSN(ctx context.Context, rawURL string, session map[string]string) (*sql.DB, string, error) {
	cfg, err := mysqlurl.Parse(rawURL)
	if err != nil {
		return nil, "", err
	}
	for k, v := range session {
		cfg.Params[k] = v
	}
	dsn := cfg.FormatDSN()
	db, err := openMySQLDB(dsn)
	if err != nil {
		return nil, "", fmt.Errorf("open mysql pool: %w", err)
	}
	db.SetMaxOpenConns(mysqlMaxOpenConns)
	db.SetMaxIdleConns(mysqlMaxIdleConns)
	db.SetConnMaxIdleTime(mysqlConnMaxIdleTime)
	if err = db.PingContext(ctx); err != nil {
		db.Close()
		return nil, "", fmt.Errorf("ping mysql: %w", err)
	}
	return db, dsn, nil
}

// openMySQLDB is sql.Open("mysql", dsn) with the statement hook on every
// connection, so that no statement of the store runs outside its count and
// trace, as newPoolFloored's tracer does on PostgreSQL.
func openMySQLDB(dsn string) (*sql.DB, error) {
	connector, err := mysql.MySQLDriver{}.OpenConnector(dsn)
	if err != nil {
		return nil, err
	}
	return sql.OpenDB(telemetry.TraceMySQL(connector)), nil
}
