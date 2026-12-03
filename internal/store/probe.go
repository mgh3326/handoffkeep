package store

import (
	"context"
	"database/sql"
	"errors"
	"fmt"

	"github.com/jackc/pgx/v5"
)

// ProbeNewConnection checks that the store can open a new connection and
// query on it. It dials with the configuration the pool uses (the same MySQL
// DSN or PostgreSQL connection config, TLS included) and closes the connection
// afterwards. It never takes a pooled connection: a pool can hold idle
// connections that still work after a CA or credential change breaks every new
// dial, and that is the failure this check exists to see.
func (s *Store) ProbeNewConnection(ctx context.Context) error {
	if s.mysqlPool != nil {
		return probeMySQL(ctx, s.mysqlDSN)
	}
	if s.pool == nil {
		return errors.New("store has no database pool")
	}
	return probePostgres(ctx, s.pool.Config().ConnConfig)
}

// probeMySQL dials through a database handle of its own, which holds no
// connection before Conn, so the query runs on a connection dialled now.
func probeMySQL(ctx context.Context, dsn string) error {
	if dsn == "" {
		return errors.New("store has no mysql dsn")
	}
	db, err := sql.Open("mysql", dsn)
	if err != nil {
		return fmt.Errorf("open mysql probe: %w", err)
	}
	defer db.Close()
	conn, err := db.Conn(ctx)
	if err != nil {
		return fmt.Errorf("dial mysql: %w", err)
	}
	defer conn.Close()
	if _, err := conn.ExecContext(ctx, "SELECT 1"); err != nil {
		return fmt.Errorf("mysql probe query: %w", err)
	}
	return nil
}

// probePostgres dials one connection from cfg, which the pool copied from its
// own config, and runs SELECT 1 on it.
func probePostgres(ctx context.Context, cfg *pgx.ConnConfig) error {
	conn, err := pgx.ConnectConfig(ctx, cfg)
	if err != nil {
		return fmt.Errorf("dial postgres: %w", err)
	}
	// Close with a context the probe deadline cannot cancel, so the
	// connection is torn down even when the probe timed out.
	defer conn.Close(context.WithoutCancel(ctx))
	if _, err := conn.Exec(ctx, "SELECT 1"); err != nil {
		return fmt.Errorf("postgres probe query: %w", err)
	}
	return nil
}
