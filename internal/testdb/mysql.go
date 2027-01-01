package testdb

import (
	"context"
	"crypto/rand"
	"database/sql"
	"encoding/hex"
	"fmt"
	"net/url"
	"os"
	"testing"
	"time"

	"github.com/mgh3326/handoffkeep/internal/mysqlurl"
)

const MySQLEnvVar = "HANDOFFKEEP_TEST_MYSQL_URL"

// MySQLDatabase creates an isolated database and returns its mysql URL. The
// caller must close its connections before cleanup drops the database.
func MySQLDatabase(t testing.TB) string {
	t.Helper()
	db := newMySQLDatabase(t)
	t.Cleanup(func() {
		if err := db.checkSync(); err != nil {
			t.Error(err)
		}
		if err := db.drop(); err != nil {
			t.Error(err)
		}
	})
	return db.url
}

type mysqlDatabase struct {
	admin             *sql.DB
	name, url, server string
}

func mysqlAddress(t testing.TB) string {
	t.Helper()
	raw := os.Getenv(MySQLEnvVar)
	if raw == "" {
		if os.Getenv(NoDBVar) == "1" {
			t.Skipf("%s=1: this job runs without a database", NoDBVar)
		}
		if InCI() {
			t.Fatalf("%s must be set in CI; MySQL tests may not skip there", MySQLEnvVar)
		}
		t.Skipf("%s is not set; skipping MySQL test", MySQLEnvVar)
	}
	return raw
}

func newMySQLDatabase(t testing.TB) *mysqlDatabase {
	t.Helper()
	raw := mysqlAddress(t)
	cfg, err := mysqlurl.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	db, err := sql.Open("mysql", cfg.FormatDSN())
	if err != nil {
		t.Fatal(err)
	}
	var random [12]byte
	if _, err = rand.Read(random[:]); err != nil {
		db.Close()
		t.Fatal(err)
	}
	name := "hk_t_" + hex.EncodeToString(random[:])
	if _, err = db.ExecContext(context.Background(), "CREATE DATABASE `"+name+"` CHARACTER SET utf8mb4 COLLATE utf8mb4_0900_bin"); err != nil {
		db.Close()
		t.Fatal(err)
	}
	u, err := url.Parse(raw)
	if err != nil {
		t.Fatal(err)
	}
	u.RawPath = ""
	u.Path = "/" + name
	return &mysqlDatabase{db, name, u.String(), raw}
}

func (db *mysqlDatabase) checkSync() error {
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	var exists bool
	if err := db.admin.QueryRowContext(ctx, "SELECT EXISTS(SELECT 1 FROM information_schema.tables WHERE table_schema=? AND table_name='sync_log')", db.name).Scan(&exists); err != nil {
		return fmt.Errorf("check sync_log existence: %w", err)
	}
	if exists {
		var pending int64
		if err := db.admin.QueryRowContext(ctx, "SELECT COUNT(*) FROM `"+db.name+"`.sync_log WHERE sync_id IS NULL").Scan(&pending); err != nil {
			return fmt.Errorf("check pending sync rows: %w", err)
		}
		if pending != 0 {
			return fmt.Errorf("%d sync_log rows have no sync_id", pending)
		}
	}
	return nil
}

func (db *mysqlDatabase) drop() error {
	// Drop only the exact random name created by this process.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_, err := db.admin.ExecContext(ctx, "DROP DATABASE `"+db.name+"`")
	if closeErr := db.admin.Close(); err == nil {
		return closeErr
	}
	return err
}
