package store

import (
	"bytes"
	"database/sql"
	"log"
	"testing"
	"time"
)

// TestMySQLPoolLimits holds the two bounds the constants must keep: serve's
// session-lock leases fit under the cap, and the four pools of a blue-green
// swap leave the server 40 of its 200 connections for other clients.
func TestMySQLPoolLimits(t *testing.T) {
	if mysqlMaxOpenConns < workerPoolFloor {
		t.Fatalf("mysqlMaxOpenConns=%d is below workerPoolFloor=%d", mysqlMaxOpenConns, workerPoolFloor)
	}
	if 4*mysqlMaxOpenConns > 160 {
		t.Fatalf("4 pools x mysqlMaxOpenConns=%d is over 160", mysqlMaxOpenConns)
	}
}

func TestMySQLPoolWaitLine(t *testing.T) {
	var buf bytes.Buffer
	prevOut, prevFlags := log.Writer(), log.Flags()
	log.SetOutput(&buf)
	log.SetFlags(0)
	t.Cleanup(func() {
		log.SetOutput(prevOut)
		log.SetFlags(prevFlags)
	})

	clock := time.Date(2026, 12, 22, 0, 0, 0, 0, time.UTC)
	stats := sql.DBStats{MaxOpenConnections: 40}
	r := &mysqlPoolWaitReporter{stats: func() sql.DBStats { return stats }, now: func() time.Time { return clock }}
	step := func(name, want string) {
		t.Helper()
		buf.Reset()
		r.step()
		if got := buf.String(); got != want {
			t.Fatalf("%s: logged %q, want %q", name, got, want)
		}
	}

	step("no wait yet", "")
	stats.WaitCount, stats.WaitDuration, stats.InUse = 3, 250*time.Millisecond, 40
	step("first waits", "store.mysql_pool_wait waits=3 wait_ms=250 in_use=40 max_open=40\n")

	clock = clock.Add(mysqlPoolWaitInterval - time.Second)
	stats.WaitCount, stats.WaitDuration, stats.InUse = 5, 400*time.Millisecond, 12
	step("rose inside the interval", "")

	clock = clock.Add(time.Second)
	stats.WaitCount, stats.WaitDuration = 9, time.Second
	step("interval over", "store.mysql_pool_wait waits=6 wait_ms=750 in_use=12 max_open=40\n")

	clock = clock.Add(time.Hour)
	step("no new wait", "")
}
