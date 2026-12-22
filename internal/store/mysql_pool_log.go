package store

import (
	"context"
	"database/sql"
	"log"
	"time"
)

const (
	// mysqlPoolWaitInterval is the least time between two pool wait lines.
	mysqlPoolWaitInterval = time.Minute
	// mysqlPoolPollInterval is how often LogMySQLPool reads the pool.
	mysqlPoolPollInterval = 10 * time.Second
)

// mysqlPoolWaitReporter prints how many callers waited for a pooled connection
// since its last line.
type mysqlPoolWaitReporter struct {
	stats func() sql.DBStats
	now   func() time.Time

	// The pool's totals and the time at the last line.
	waits  int64
	waited time.Duration
	last   time.Time
}

// step prints one line when a caller has waited since the last line and that
// line is at least mysqlPoolWaitInterval old. Waits it holds back stay in the
// next line's counts.
func (r *mysqlPoolWaitReporter) step() {
	st := r.stats()
	if st.WaitCount <= r.waits && st.WaitDuration <= r.waited {
		return
	}
	now := r.now()
	if !r.last.IsZero() && now.Sub(r.last) < mysqlPoolWaitInterval {
		return
	}
	log.Printf("store.mysql_pool_wait waits=%d wait_ms=%d in_use=%d max_open=%d",
		st.WaitCount-r.waits, (st.WaitDuration - r.waited).Milliseconds(), st.InUse, st.MaxOpenConnections)
	r.waits, r.waited, r.last = st.WaitCount, st.WaitDuration, now
}

// LogMySQLPool prints the MySQL pool's limits and then, until ctx ends, the
// waits for a connection. It is for the serve process. On PostgreSQL it
// returns at once.
func (s *Store) LogMySQLPool(ctx context.Context) {
	if s.dialect != mysqlDialect {
		return
	}
	log.Printf("store.mysql_pool max_open=%d max_idle=%d", mysqlMaxOpenConns, mysqlMaxIdleConns)
	r := &mysqlPoolWaitReporter{stats: s.mysqlPool.Stats, now: func() time.Time { return time.Now().UTC() }}
	ticker := time.NewTicker(mysqlPoolPollInterval)
	defer ticker.Stop()
	for {
		select {
		case <-ctx.Done():
			return
		case <-ticker.C:
			r.step()
		}
	}
}
