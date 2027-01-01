package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"math"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mgh3326/handoffkeep/internal/testdb"
)

const quotaTestKey = "codex:0123456789abcdef"
const holderA = "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa"
const holderB = "bbbbbbbbbbbbbbbbbbbbbbbbbbbbbbbb"

func TestQuotaValidation(t *testing.T) {
	for _, key := range []string{"codex:raw-account-identity", "codex:token", "codex:0123456789abcdef/path", ""} {
		if ValidQuotaKey(key) {
			t.Fatalf("accepted %q", key)
		}
	}
	x := QuotaObservation{Kind: "auto", MeasuredAt: time.Now(), Buckets: []QuotaBucket{{Window: "5h", UsedPct: 25, Scope: "account"}}}
	if !ValidQuotaObservation(x, time.Now()) {
		t.Fatal("valid refused")
	}
	// Antigravity meters by provider group (gemini-5h, 3p-weekly, ...);
	// pacelever publishes those buckets with scope "group".
	x.Buckets = append(x.Buckets, QuotaBucket{Window: "7d", UsedPct: 2, Scope: "group", Model: "3p-weekly"})
	if !ValidQuotaObservation(x, time.Now()) {
		t.Fatal("group-scoped bucket refused")
	}
	x.Buckets[1].Model = ""
	if ValidQuotaObservation(x, time.Now()) {
		t.Fatal("group bucket without a group name accepted")
	}
	x.Buckets[1].Model = "3p-weekly"
	x.Buckets[1].Scope = "team"
	if ValidQuotaObservation(x, time.Now()) {
		t.Fatal("unknown scope accepted")
	}
	x.Buckets = x.Buckets[:1]
	x.Buckets[0].UsedPct = 101
	if ValidQuotaObservation(x, time.Now()) {
		t.Fatal("invalid percent accepted")
	}
}

// quotaRemigrate removes the markers of the two MySQL quota migrations and
// opens the database again, so their steps run on the objects they already
// made, as after a run that stopped before it wrote its markers.
func quotaRemigrate(t *testing.T, s *Store, url string) {
	t.Helper()
	result, err := s.mysqlPool.ExecContext(t.Context(), `DELETE FROM schema_migrations WHERE id IN (?,?)`, "20261117-quota-bench-baseline", "20261117-mysql-bulk-guards")
	if err != nil {
		t.Fatal(err)
	}
	if n, err := result.RowsAffected(); err != nil || n != 2 {
		t.Fatalf("quota migration markers removed=%d %v", n, err)
	}
	again, err := Open(t.Context(), url)
	if err != nil {
		t.Fatal("idempotent migration", err)
	}
	again.Close()
}

// quotaMigrationStore is a Store on a MySQL database of its own, for a test
// that runs migrations again.
func quotaMigrationStore(t *testing.T) (*Store, string) {
	t.Helper()
	url := testdb.MySQLDatabase(t)
	s, err := Open(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	return s, url
}

func TestQuotaStore(t *testing.T) {
	s, url := quotaMigrationStore(t)
	ctx := context.Background()
	quotaRemigrate(t, s, url)
	latest, err := s.LatestQuota(ctx, quotaTestKey)
	if err != nil || latest.Observation != nil || len(latest.Manual) != 0 {
		t.Fatalf("empty %+v %v", latest, err)
	}
	var wg sync.WaitGroup
	winners := make(chan string, 2)
	for _, h := range []string{holderA, holderB} {
		wg.Add(1)
		go func(h string) {
			defer wg.Done()
			x, e := s.LeaseQuota(ctx, quotaTestKey, "client", h, 120)
			if e != nil {
				t.Error(e)
			} else if x.Acquired {
				winners <- h
			}
		}(h)
	}
	wg.Wait()
	close(winners)
	var holder string
	n := 0
	for h := range winners {
		holder = h
		n++
	}
	if n != 1 {
		t.Fatalf("winners=%d", n)
	}
	other := holderA
	if holder == holderA {
		other = holderB
	}
	x := QuotaObservation{Kind: "auto", MeasuredAt: time.Now().UTC().Truncate(time.Microsecond), Buckets: []QuotaBucket{{Window: "5h", UsedPct: 25, Scope: "account"}}}
	if _, _, err = s.PutQuota(ctx, quotaTestKey, "client", other, x); !errors.Is(err, ErrQuotaLease) {
		t.Fatalf("nonholder: %v", err)
	}
	if _, _, err = s.PutQuota(ctx, quotaTestKey, "different-client", holder, x); !errors.Is(err, ErrQuotaLease) {
		t.Fatalf("owner check: %v", err)
	}
	first, deduped, err := s.PutQuota(ctx, quotaTestKey, "client", holder, x)
	if err != nil {
		t.Fatal(err)
	}
	if deduped {
		t.Fatal("first publish deduped")
	}
	x.MeasuredAt = x.MeasuredAt.Add(-time.Minute)
	x.Buckets[0].UsedPct = 10
	if _, _, err = s.PutQuota(ctx, quotaTestKey, "client", holder, x); err != nil {
		t.Fatal(err)
	}
	expiry := time.Now().Add(time.Hour)
	m := QuotaObservation{Kind: "manual", Window: "7d", MeasuredAt: time.Now(), ExpiresAt: &expiry, Buckets: []QuotaBucket{{Window: "7d", UsedPct: 42, Scope: "account"}}}
	if _, _, err = s.PutQuota(ctx, quotaTestKey, "client", holder, m); err != nil {
		t.Fatal(err)
	}
	latest, err = s.LatestQuota(ctx, quotaTestKey)
	if err != nil || latest.Observation.ID != first.ID || len(latest.Manual) != 1 {
		t.Fatalf("latest %+v %v", latest, err)
	}
	var count int
	if err = s.db().QueryRow(ctx, `SELECT count(*) FROM quota_observations`).Scan(&count); err != nil || count != 3 {
		t.Fatalf("history=%d %v", count, err)
	}
	if _, err = s.db().Exec(ctx, `UPDATE quota_observations SET window_key=window_key`); err == nil {
		t.Fatal("history mutable")
	}
	renewed, err := s.LeaseQuota(ctx, quotaTestKey, "client", holder, 120)
	if err != nil || !renewed.Acquired {
		t.Fatalf("renew %+v %v", renewed, err)
	}
	if err = s.ReleaseQuota(ctx, quotaTestKey, "client", other); err != nil {
		t.Fatal(err)
	}
	blocked, err := s.LeaseQuota(ctx, quotaTestKey, "client", other, 120)
	if err != nil || blocked.Acquired || blocked.Holder != holder {
		t.Fatalf("wrong release %+v %v", blocked, err)
	}
	if _, err = s.db().Exec(ctx, `UPDATE quota_leases SET expires_at=DATE_SUB(UTC_TIMESTAMP(6), INTERVAL 1 SECOND)`); err != nil {
		t.Fatal(err)
	}
	if _, _, err = s.PutQuota(ctx, quotaTestKey, "client", holder, x); !errors.Is(err, ErrQuotaLease) {
		t.Fatalf("expired publication: %v", err)
	}
	takeover, err := s.LeaseQuota(ctx, quotaTestKey, "client", other, 120)
	if err != nil || !takeover.Acquired {
		t.Fatalf("takeover %+v %v", takeover, err)
	}
	if err = s.ReleaseQuota(ctx, quotaTestKey, "client", holder); err != nil {
		t.Fatal(err)
	}
	if _, _, err = s.PutQuota(ctx, quotaTestKey, "client", holder, x); !errors.Is(err, ErrQuotaLease) {
		t.Fatalf("old holder: %v", err)
	}
	if _, _, err = s.PutQuota(ctx, quotaTestKey, "client", other, x); err != nil {
		t.Fatal(err)
	}
	if err = s.ReleaseQuota(ctx, quotaTestKey, "client", other); err != nil {
		t.Fatal(err)
	}
	acquired, err := s.LeaseQuota(ctx, quotaTestKey, "client", holder, 120)
	if err != nil || !acquired.Acquired {
		t.Fatalf("released %+v %v", acquired, err)
	}
}

// PostgreSQL only, removed with slice 8 of hk 12353: it replays a pre-90
// PostgreSQL schema and reads the schema_version rows, which MySQL does not
// have.
func TestQuotaPostgresUpgrade(t *testing.T) {
	s, pool := searchTestStore(t)
	ctx := context.Background()
	if err := s.migrate(ctx); err != nil {
		t.Fatal("idempotent migration", err)
	}
	// The replay below runs over quota rows, as on a server that had published.
	if _, err := s.LeaseQuota(ctx, quotaTestKey, "client", holderA, 120); err != nil {
		t.Fatal(err)
	}
	x := QuotaObservation{Kind: "auto", MeasuredAt: time.Now().UTC().Truncate(time.Microsecond), Buckets: []QuotaBucket{{Window: "5h", UsedPct: 25, Scope: "account"}}}
	if _, _, err := s.PutQuota(ctx, quotaTestKey, "client", holderA, x); err != nil {
		t.Fatal(err)
	}
	var err error
	var v23 bool
	if err = pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM schema_version WHERE version=23)`).Scan(&v23); err != nil || !v23 {
		t.Fatalf("quota schema_version row missing: %v", err)
	}
	colExists := func(table, col string) bool {
		var ok bool
		if err := pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM pg_attribute WHERE attrelid=$1::regclass AND attname=$2 AND NOT attisdropped)`, table, col).Scan(&ok); err != nil {
			t.Fatal(err)
		}
		return ok
	}
	if !colExists("tasks", "expected") {
		t.Fatal("v22-gated tasks.expected missing after migrate")
	}
	if !colExists("quota_latest", "confirmed_at") {
		t.Fatal("quota_latest.confirmed_at missing after migrate")
	}
	// Replay the pre-90 state: #92's v22 row and the PR 89 quota tables exist,
	// without v23 or confirmed_at — migrate must restore both idempotently.
	for _, q := range []string{
		`DELETE FROM schema_version WHERE version IN (22,23)`,
		`ALTER TABLE tasks DROP COLUMN expected`,
		`ALTER TABLE quota_latest DROP COLUMN confirmed_at`,
	} {
		if _, err = pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if err = s.migrate(ctx); err != nil {
		t.Fatal("migrate on v22+PR89 state", err)
	}
	if !colExists("tasks", "expected") || !colExists("quota_latest", "confirmed_at") {
		t.Fatal("re-migrate did not restore expected or confirmed_at")
	}
	var rows int
	if err = pool.QueryRow(ctx, `SELECT count(*) FROM schema_version WHERE version IN (22,23)`).Scan(&rows); err != nil || rows != 2 {
		t.Fatalf("version rows after re-migrate=%d %v", rows, err)
	}
}

// PostgreSQL only, removed with slice 8 of hk 12353: the prune there is the
// function quota_prune_history(), and its flag must not outlive it inside a
// larger transaction.
func TestQuotaPostgresPruneFunction(t *testing.T) {
	_, pool := searchTestStore(t)
	ctx := context.Background()
	var id int64
	if err := pool.QueryRow(ctx, `INSERT INTO quota_observations(account_key,kind,window_key,measured_at,value) VALUES($1,'auto','',now(),'{}'::jsonb) RETURNING id`, quotaTestKey).Scan(&id); err != nil {
		t.Fatal(err)
	}
	tx, err := pool.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, `SELECT quota_prune_history()`); err != nil {
		t.Fatalf("retention prune in tx: %v", err)
	}
	if _, err := tx.Exec(ctx, `DELETE FROM quota_observations WHERE id=$1`, id); err == nil {
		t.Fatal("retention prune flag leaked into the enclosing transaction")
	}
}

func TestQuotaDedupe(t *testing.T) {
	s := mysqlSchemaStore(t)
	ctx := context.Background()
	const key = "claude:fedcba9876543210"
	if _, err := s.LeaseQuota(ctx, key, "client", holderA, 120); err != nil {
		t.Fatal(err)
	}
	// Base 10 min in the past so later +1/+2 min observations stay within the
	// 1-minute future-skew limit enforced by ValidQuotaObservation.
	x := QuotaObservation{Kind: "auto", MeasuredAt: time.Now().UTC().Add(-10 * time.Minute).Truncate(time.Microsecond), Buckets: []QuotaBucket{{Window: "5h", UsedPct: 30, Scope: "account"}}}
	first, deduped, err := s.PutQuota(ctx, key, "client", holderA, x)
	if err != nil || deduped {
		t.Fatalf("first publish deduped=%v %v", deduped, err)
	}
	again, deduped, err := s.PutQuota(ctx, key, "client", holderA, x)
	if err != nil || !deduped || again.ID != first.ID {
		t.Fatalf("dedupe: id=%d want=%d deduped=%v err=%v", again.ID, first.ID, deduped, err)
	}
	// A newer measured_at on the same value dedupes and advances confirmed_at.
	newer := x
	newer.MeasuredAt = x.MeasuredAt.Add(time.Minute)
	confirmed, deduped, err := s.PutQuota(ctx, key, "client", holderA, newer)
	if err != nil || !deduped || confirmed.ID != first.ID {
		t.Fatalf("dedupe freshness: id=%d deduped=%v %v", confirmed.ID, deduped, err)
	}
	if confirmed.ConfirmedAt == nil || !confirmed.ConfirmedAt.Equal(newer.MeasuredAt) {
		t.Fatalf("dedupe freshness confirmed_at=%v want=%v", confirmed.ConfirmedAt, newer.MeasuredAt)
	}
	latestQ, err := s.LatestQuota(ctx, key)
	if err != nil || latestQ.Observation == nil || latestQ.Observation.ConfirmedAt == nil || !latestQ.Observation.ConfirmedAt.Equal(newer.MeasuredAt) {
		t.Fatalf("dedupe freshness latest=%+v %v", latestQ.Observation, err)
	}
	// An older measured_at on the same value dedupes without moving confirmed_at.
	older := x
	older.MeasuredAt = x.MeasuredAt.Add(-time.Minute)
	if got, deduped, err := s.PutQuota(ctx, key, "client", holderA, older); err != nil || !deduped || !got.ConfirmedAt.Equal(newer.MeasuredAt) {
		t.Fatalf("dedupe freshness older: confirmed_at=%v deduped=%v %v", got.ConfirmedAt, deduped, err)
	}
	// A legacy pointer (confirmed_at NULL) never confirms below its own
	// measured_at, even when the identical republish is older.
	if _, err = s.db().Exec(ctx, `UPDATE quota_latest SET confirmed_at=NULL WHERE account_key=?`, key); err != nil {
		t.Fatal(err)
	}
	if got, deduped, err := s.PutQuota(ctx, key, "client", holderA, older); err != nil || !deduped || got.ConfirmedAt == nil || !got.ConfirmedAt.Equal(x.MeasuredAt) {
		t.Fatalf("dedupe legacy floor: confirmed_at=%v want=%v deduped=%v %v", got.ConfirmedAt, x.MeasuredAt, deduped, err)
	}
	var count int
	if err = s.db().QueryRow(ctx, `SELECT count(*) FROM quota_observations`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("dedupe history=%d %v", count, err)
	}
	changed := x
	changed.Buckets = append([]QuotaBucket(nil), x.Buckets...) // deep copy: x shares the slice
	changed.Buckets[0].UsedPct = 31
	changed.MeasuredAt = newer.MeasuredAt.Add(time.Minute)
	// A client-supplied confirmed_at is never stored nor trusted.
	forgedAt := x.MeasuredAt.Add(-time.Hour)
	changed.ConfirmedAt = &forgedAt
	next, deduped, err := s.PutQuota(ctx, key, "client", holderA, changed)
	if err != nil || deduped || next.ID == first.ID {
		t.Fatalf("dedupe change: %+v deduped=%v %v", next, deduped, err)
	}
	var storedCA *string
	if err = s.db().QueryRow(ctx, `SELECT JSON_UNQUOTE(JSON_EXTRACT(value,'$.confirmed_at')) FROM quota_observations WHERE id=?`, next.ID).Scan(&storedCA); err != nil || storedCA != nil {
		t.Fatalf("confirmed_at stored: %v %v", storedCA, err)
	}
	latestQ, err = s.LatestQuota(ctx, key)
	if err != nil || latestQ.Observation.ConfirmedAt == nil || !latestQ.Observation.ConfirmedAt.Equal(changed.MeasuredAt) {
		t.Fatalf("confirmed_at not server-owned: %+v %v", latestQ.Observation, err)
	}
	if err = s.db().QueryRow(ctx, `SELECT count(*) FROM quota_observations`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("dedupe history=%d %v", count, err)
	}
	// Concurrent identical publishes under one holder must not double-append.
	var wg sync.WaitGroup
	results := make(chan QuotaObservation, 2)
	for i := 0; i < 2; i++ {
		wg.Add(1)
		go func() {
			defer wg.Done()
			got, _, e := s.PutQuota(ctx, key, "client", holderA, changed)
			if e != nil {
				t.Error(e)
				return
			}
			results <- got
		}()
	}
	wg.Wait()
	close(results)
	var ids []int64
	for got := range results {
		ids = append(ids, got.ID)
	}
	if len(ids) != 2 || ids[0] != ids[1] {
		t.Fatalf("dedupe concurrent ids=%v", ids)
	}
	if err = s.db().QueryRow(ctx, `SELECT count(*) FROM quota_observations`).Scan(&count); err != nil || count != 2 {
		t.Fatalf("dedupe concurrent history=%d %v", count, err)
	}
}

func TestQuotaObservationHistory(t *testing.T) {
	s := mysqlSchemaStore(t)
	ctx := context.Background()
	key := quotaTestKey
	base := time.Date(2026, 10, 1, 0, 0, 0, 0, time.UTC)
	insert := func(at time.Time, pct float64) {
		t.Helper()
		value, err := json.Marshal(QuotaObservation{Kind: "auto", MeasuredAt: at, Buckets: []QuotaBucket{{Window: "5h", UsedPct: pct, Scope: "account"}}})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.db().Exec(ctx, `INSERT INTO quota_observations(account_key,kind,window_key,measured_at,value) VALUES(?,'auto','',?,?)`, key, at, value); err != nil {
			t.Fatal(err)
		}
	}
	insert(base.Add(2*time.Hour), 30)
	insert(base.Add(time.Hour), 20)
	insert(base.Add(time.Hour), 21)

	rows, found, err := s.QuotaObservationHistory(ctx, key, base, base.Add(3*time.Hour), 2)
	if err != nil || !found || len(rows) != 2 || rows[0].MeasuredAt != base.Add(time.Hour) || rows[1].MeasuredAt != base.Add(time.Hour) || rows[0].ID >= rows[1].ID {
		t.Fatalf("ordered/capped rows=%+v found=%v err=%v", rows, found, err)
	}
	if rows[0].Buckets[0].UsedPct != 20 || rows[1].Buckets[0].UsedPct != 21 {
		t.Fatalf("same-time ID order buckets=%+v", rows)
	}
	rows, found, err = s.QuotaObservationHistory(ctx, key, base.Add(5*time.Hour), base.Add(6*time.Hour), 500)
	if err != nil || !found || rows == nil || len(rows) != 0 {
		t.Fatalf("empty range rows=%v found=%v err=%v", rows, found, err)
	}
	rows, found, err = s.QuotaObservationHistory(ctx, "claude:0123456789abcdef", base, base.Add(time.Hour), 500)
	if err != nil || found || rows == nil || len(rows) != 0 {
		t.Fatalf("unknown account rows=%v found=%v err=%v", rows, found, err)
	}
}

func TestQuotaRetention(t *testing.T) {
	s := mysqlSchemaStore(t)
	// One connection, so a prune flag left on its session meets the later DELETE.
	s.mysqlPool.SetMaxOpenConns(1)
	ctx := context.Background()
	const key = "claude:fedcba9876543210"
	insert := func(measured time.Time, old bool) int64 {
		received := `UTC_TIMESTAMP(6)`
		if old {
			received = `DATE_SUB(UTC_TIMESTAMP(6), INTERVAL 100 DAY)`
		}
		result, err := s.mysqlPool.ExecContext(ctx, `INSERT INTO quota_observations(account_key,kind,window_key,measured_at,value,received_at) VALUES(?,'auto','',?,'{}',`+received+`)`, key, measured.UTC())
		if err != nil {
			t.Fatal(err)
		}
		id, err := result.LastInsertId()
		if err != nil {
			t.Fatal(err)
		}
		return id
	}
	oldReferenced := insert(time.Now(), true)
	oldFree := insert(time.Now(), true)
	freshFree := insert(time.Now(), false)
	if _, err := s.db().Exec(ctx, `INSERT INTO quota_latest(account_key,kind,window_key,observation_id,measured_at) VALUES(?,'auto','',?,?)`, key, oldReferenced, time.Now().UTC()); err != nil {
		t.Fatal(err)
	}
	// No delete outside the retention prune: an arbitrary DELETE, every
	// UPDATE and TRUNCATE all stay blocked. MySQL has no TRUNCATE trigger: the
	// quota_latest foreign key refuses this one (hk 12509).
	if _, err := s.db().Exec(ctx, `DELETE FROM quota_observations WHERE id=?`, oldFree); err == nil {
		t.Fatal("retention arbitrary delete allowed")
	}
	if _, err := s.db().Exec(ctx, `UPDATE quota_observations SET value='{}'`); err == nil {
		t.Fatal("retention update allowed")
	}
	if _, err := s.db().Exec(ctx, `TRUNCATE quota_observations`); err == nil {
		t.Fatal("retention truncate allowed")
	}
	n, err := s.PruneQuotaHistory(ctx)
	if err != nil {
		t.Fatalf("retention prune: %v", err)
	}
	if n != 1 {
		t.Fatalf("retention pruned=%d want=1", n)
	}
	for id, want := range map[int64]bool{oldReferenced: true, oldFree: false, freshFree: true} {
		var exists bool
		if err := s.db().QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM quota_observations WHERE id=?)`, id).Scan(&exists); err != nil || exists != want {
			t.Fatalf("retention referenced guard id=%d exists=%v want=%v %v", id, exists, want, err)
		}
	}
	// A second prune deletes nothing new and stays idempotent.
	if n, err = s.PruneQuotaHistory(ctx); err != nil || n != 0 {
		t.Fatalf("retention second prune=%d %v", n, err)
	}
	// The prune flag must not outlive the prune on its session: a later
	// arbitrary DELETE on the same connection stays blocked.
	if _, err := s.db().Exec(ctx, `DELETE FROM quota_observations WHERE id=?`, freshFree); err == nil {
		t.Fatal("retention prune flag leaked into the pool")
	}
}
func TestQuotaPresenceValidation(t *testing.T) {
	now := time.Now()
	ok := QuotaPresence{HostID: "host-0123456789abcdef", AccountKey: quotaTestKey, LastSeen: now}
	if !ValidQuotaPresence(ok, now) {
		t.Fatal("valid presence refused")
	}
	long := ok
	long.HostID = strings.Repeat("a", 64)
	if !ValidQuotaPresence(long, now) {
		t.Fatal("64-char host refused")
	}
	for name, mutate := range map[string]func(*QuotaPresence){
		"empty host":     func(x *QuotaPresence) { x.HostID = "" },
		"long host":      func(x *QuotaPresence) { x.HostID = strings.Repeat("a", 65) },
		"host slash":     func(x *QuotaPresence) { x.HostID = "host/x" },
		"host space":     func(x *QuotaPresence) { x.HostID = "host x" },
		"leading dot":    func(x *QuotaPresence) { x.HostID = ".host" },
		"raw identity":   func(x *QuotaPresence) { x.AccountKey = "codex:raw-account-identity" },
		"empty key":      func(x *QuotaPresence) { x.AccountKey = "" },
		"zero last_seen": func(x *QuotaPresence) { x.LastSeen = time.Time{} },
		"future skew":    func(x *QuotaPresence) { x.LastSeen = now.Add(2 * time.Minute) },
		"past retention": func(x *QuotaPresence) { x.LastSeen = now.Add(-QuotaPresenceRetention - time.Minute) },
	} {
		x := ok
		mutate(&x)
		if ValidQuotaPresence(x, now) {
			t.Fatalf("%s accepted", name)
		}
	}
}
func TestQuotaPresence(t *testing.T) {
	s, url := quotaMigrationStore(t)
	ctx := context.Background()
	quotaRemigrate(t, s, url)
	empty, truncated, err := s.QuotaPresence(ctx, "", "", 10)
	if err != nil || empty == nil || len(empty) != 0 || truncated {
		t.Fatalf("empty presence=%v truncated=%v %v", empty, truncated, err)
	}
	base := time.Now().UTC().Add(-10 * time.Minute).Truncate(time.Microsecond)
	a := QuotaPresence{HostID: "host-a", AccountKey: quotaTestKey, LastSeen: base}
	got, err := s.PutQuotaPresence(ctx, a)
	if err != nil || !got.LastSeen.Equal(base) {
		t.Fatalf("first presence %+v %v", got, err)
	}
	// An older last_seen never moves the row backward; the stored value returns.
	older := a
	older.LastSeen = base.Add(-time.Minute)
	if got, err = s.PutQuotaPresence(ctx, older); err != nil || !got.LastSeen.Equal(base) {
		t.Fatalf("older presence %+v %v", got, err)
	}
	newer := a
	newer.LastSeen = base.Add(time.Minute)
	if got, err = s.PutQuotaPresence(ctx, newer); err != nil || !got.LastSeen.Equal(newer.LastSeen) {
		t.Fatalf("newer presence %+v %v", got, err)
	}
	// Within the one-minute tolerance a fast host is clamped to the database
	// clock, so the stored row never sits in the future.
	fast := QuotaPresence{HostID: "host-b", AccountKey: quotaTestKey, LastSeen: time.Now().Add(30 * time.Second)}
	if got, err = s.PutQuotaPresence(ctx, fast); err != nil || !got.LastSeen.Before(fast.LastSeen) || got.LastSeen.After(time.Now().Add(time.Second)) {
		t.Fatalf("future clamp %+v %v", got, err)
	}
	if _, err = s.PutQuotaPresence(ctx, QuotaPresence{HostID: "host-b", AccountKey: quotaTestKey, LastSeen: time.Now().Add(5 * time.Minute)}); err == nil {
		t.Fatal("future presence beyond skew accepted")
	}
	if _, err = s.PutQuotaPresence(ctx, QuotaPresence{HostID: "host/b", AccountKey: quotaTestKey, LastSeen: base}); err == nil {
		t.Fatal("invalid host stored")
	}
	const otherKey = "claude:fedcba9876543210"
	if _, err = s.PutQuotaPresence(ctx, QuotaPresence{HostID: "host-a", AccountKey: otherKey, LastSeen: base}); err != nil {
		t.Fatal(err)
	}
	var count int
	if err = s.db().QueryRow(ctx, `SELECT count(*) FROM quota_presence`).Scan(&count); err != nil || count != 3 {
		t.Fatalf("presence rows=%d %v", count, err)
	}
	all, truncated, err := s.QuotaPresence(ctx, "", "", 10)
	if err != nil || len(all) != 3 || truncated || all[0].HostID != "host-b" {
		t.Fatalf("all presence=%+v truncated=%v %v", all, truncated, err)
	}
	byHost, _, err := s.QuotaPresence(ctx, "host-a", "", 10)
	if err != nil || len(byHost) != 2 || byHost[0].AccountKey != quotaTestKey {
		t.Fatalf("host filter=%+v %v", byHost, err)
	}
	byKey, _, err := s.QuotaPresence(ctx, "", otherKey, 10)
	if err != nil || len(byKey) != 1 || byKey[0].HostID != "host-a" {
		t.Fatalf("account filter=%+v %v", byKey, err)
	}
	both, _, err := s.QuotaPresence(ctx, "host-b", otherKey, 10)
	if err != nil || len(both) != 0 {
		t.Fatalf("combined filter=%+v %v", both, err)
	}
	capped, truncated, err := s.QuotaPresence(ctx, "", "", 2)
	if err != nil || len(capped) != 2 || !truncated {
		t.Fatalf("limit presence=%+v truncated=%v %v", capped, truncated, err)
	}
	// Concurrent upserts for one row keep the newest value, whatever the order.
	var wg sync.WaitGroup
	for i := 1; i <= 8; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			x := a
			x.LastSeen = newer.LastSeen.Add(time.Duration(i) * time.Second)
			if _, e := s.PutQuotaPresence(ctx, x); e != nil {
				t.Error(e)
			}
		}(i)
	}
	wg.Wait()
	byKey, _, err = s.QuotaPresence(ctx, "host-a", quotaTestKey, 10)
	if err != nil || len(byKey) != 1 || !byKey[0].LastSeen.Equal(newer.LastSeen.Add(8*time.Second)) {
		t.Fatalf("concurrent newest=%+v %v", byKey, err)
	}
	// A restart that runs the quota migrations again keeps the rows.
	quotaRemigrate(t, s, url)
	if err = s.db().QueryRow(ctx, `SELECT count(*) FROM quota_presence`).Scan(&count); err != nil || count != 3 {
		t.Fatalf("presence rows after re-migrate=%d %v", count, err)
	}
}

// PostgreSQL only, removed with slice 8 of hk 12353: it replays a v23
// PostgreSQL schema and reads the schema_version rows, which MySQL does not
// have.
func TestQuotaPresencePostgresUpgrade(t *testing.T) {
	s, pool := searchTestStore(t)
	ctx := context.Background()
	if err := s.migrate(ctx); err != nil {
		t.Fatal("idempotent migration", err)
	}
	a := QuotaPresence{HostID: "host-a", AccountKey: quotaTestKey, LastSeen: time.Now().UTC().Add(-10 * time.Minute).Truncate(time.Microsecond)}
	var count int
	var err error
	var v24 bool
	if err = pool.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM schema_version WHERE version=24)`).Scan(&v24); err != nil || !v24 {
		t.Fatalf("presence schema_version row missing: %v", err)
	}
	// Replay a v23 database: no presence table, no v24 row. Restart restores
	// both, and a second restart over existing rows keeps them.
	for _, q := range []string{`DROP TABLE quota_presence`, `DELETE FROM schema_version WHERE version=24`} {
		if _, err = pool.Exec(ctx, q); err != nil {
			t.Fatal(err)
		}
	}
	if err = s.migrate(ctx); err != nil {
		t.Fatal("migrate on v23 state", err)
	}
	if _, err = s.PutQuotaPresence(ctx, a); err != nil {
		t.Fatal(err)
	}
	if err = s.migrate(ctx); err != nil {
		t.Fatal("re-migrate with presence rows", err)
	}
	if err = pool.QueryRow(ctx, `SELECT count(*) FROM quota_presence`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("presence rows after re-migrate=%d %v", count, err)
	}
	if err = pool.QueryRow(ctx, `SELECT count(*) FROM schema_version WHERE version=24`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("v24 rows after re-migrate=%d %v", count, err)
	}
}

// A granted client inventing host ids cannot grow an account past the cap or
// evict hosts already present; rows past retention are hidden and pruned.
func TestQuotaPresenceBounds(t *testing.T) {
	s := mysqlSchemaStore(t)
	ctx := context.Background()
	seen := time.Now().UTC().Add(-time.Hour).Truncate(time.Microsecond)
	for i := 0; i < QuotaPresenceHosts; i++ {
		if _, err := s.PutQuotaPresence(ctx, QuotaPresence{HostID: fmt.Sprintf("host-%02d", i), AccountKey: quotaTestKey, LastSeen: seen}); err != nil {
			t.Fatal(i, err)
		}
	}
	flood := QuotaPresence{HostID: "host-flood", AccountKey: quotaTestKey, LastSeen: seen.Add(time.Minute)}
	if _, err := s.PutQuotaPresence(ctx, flood); !errors.Is(err, ErrQuotaPresenceFull) {
		t.Fatalf("cap: %v", err)
	}
	// A host already present still updates at the cap.
	present := QuotaPresence{HostID: "host-00", AccountKey: quotaTestKey, LastSeen: seen.Add(time.Minute)}
	if got, err := s.PutQuotaPresence(ctx, present); err != nil || !got.LastSeen.Equal(present.LastSeen) {
		t.Fatalf("present host at cap %+v %v", got, err)
	}
	// The cap is per account: another account is unaffected.
	if _, err := s.PutQuotaPresence(ctx, QuotaPresence{HostID: "host-flood", AccountKey: "claude:fedcba9876543210", LastSeen: seen}); err != nil {
		t.Fatal("other account", err)
	}
	// Concurrent new hosts at the cap all refuse; none slips past the count.
	var wg sync.WaitGroup
	for i := 0; i < 4; i++ {
		wg.Add(1)
		go func(i int) {
			defer wg.Done()
			if _, e := s.PutQuotaPresence(ctx, QuotaPresence{HostID: fmt.Sprintf("host-race-%d", i), AccountKey: quotaTestKey, LastSeen: seen}); !errors.Is(e, ErrQuotaPresenceFull) {
				t.Errorf("race %d: %v", i, e)
			}
		}(i)
	}
	wg.Wait()
	var count int
	if err := s.db().QueryRow(ctx, `SELECT count(*) FROM quota_presence WHERE account_key=?`, quotaTestKey).Scan(&count); err != nil || count != QuotaPresenceHosts {
		t.Fatalf("rows at cap=%d %v", count, err)
	}
	// Age one row past retention: listings hide it at once, and the next
	// write for the account prunes it, freeing the slot for a new host.
	if _, err := s.db().Exec(ctx, `UPDATE quota_presence SET last_seen=DATE_SUB(UTC_TIMESTAMP(6), INTERVAL 31 DAY) WHERE host_id='host-63' AND account_key=?`, quotaTestKey); err != nil {
		t.Fatal(err)
	}
	rows, _, err := s.QuotaPresence(ctx, "host-63", "", 10)
	if err != nil || len(rows) != 0 {
		t.Fatalf("stale row listed %+v %v", rows, err)
	}
	if _, err = s.PutQuotaPresence(ctx, flood); err != nil {
		t.Fatalf("slot after prune: %v", err)
	}
	var stale bool
	if err = s.db().QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM quota_presence WHERE host_id='host-63')`).Scan(&stale); err != nil || stale {
		t.Fatalf("stale row not pruned %v %v", stale, err)
	}
	if err = s.db().QueryRow(ctx, `SELECT count(*) FROM quota_presence WHERE account_key=?`, quotaTestKey).Scan(&count); err != nil || count != QuotaPresenceHosts {
		t.Fatalf("rows after prune=%d %v", count, err)
	}
}

func TestQuotaFreeBucketValidation(t *testing.T) {
	now := time.Now().UTC()
	reset := now.Add(time.Hour)
	zero := time.Time{}
	const devin = "devin:0123456789abcdef"
	validContributions := []QuotaFreeContribution{
		{Host: "host-a", State: "available", ObservedAt: now},
		{Host: "host-user-0123456789abcdef0123456789abcdef", State: "exhausted", ResetsAt: &reset, ObservedAt: now},
	}
	free := func(f *QuotaFreeBucket) QuotaObservation {
		return QuotaObservation{Kind: "auto", MeasuredAt: now, Buckets: []QuotaBucket{}, FreeBucket: f}
	}
	for _, tc := range []struct {
		name string
		key  string
		x    QuotaObservation
		want bool
	}{
		{"available", devin, free(&QuotaFreeBucket{State: "available"}), true},
		{"unknown", devin, free(&QuotaFreeBucket{State: "unknown"}), true},
		{"exhausted", devin, free(&QuotaFreeBucket{State: "exhausted", ResetsAt: &reset}), true},
		{"nil buckets", devin, QuotaObservation{Kind: "auto", MeasuredAt: now, FreeBucket: &QuotaFreeBucket{State: "available"}}, true},
		{"with percentage bucket", devin, QuotaObservation{Kind: "auto", MeasuredAt: now, Buckets: []QuotaBucket{{Window: "5h", UsedPct: 10, Scope: "account"}}, FreeBucket: &QuotaFreeBucket{State: "available"}}, true},
		{"empty state", devin, free(&QuotaFreeBucket{}), false},
		{"bad state", devin, free(&QuotaFreeBucket{State: "full"}), false},
		{"exhausted without reset", devin, free(&QuotaFreeBucket{State: "exhausted"}), false},
		{"exhausted zero reset", devin, free(&QuotaFreeBucket{State: "exhausted", ResetsAt: &zero}), false},
		{"available with reset", devin, free(&QuotaFreeBucket{State: "available", ResetsAt: &reset}), false},
		{"unknown with reset", devin, free(&QuotaFreeBucket{State: "unknown", ResetsAt: &reset}), false},
		{"two contributions", devin, free(&QuotaFreeBucket{State: "available", Contributions: validContributions}), true},
		{"33 contributions", devin, free(&QuotaFreeBucket{State: "available", Contributions: makeContributions(33, now)}), false},
		{"bad contribution host", devin, free(&QuotaFreeBucket{State: "available", Contributions: []QuotaFreeContribution{{Host: "bad host", State: "available", ObservedAt: now}}}), false},
		{"duplicate contribution host", devin, free(&QuotaFreeBucket{State: "available", Contributions: []QuotaFreeContribution{{Host: "host-a", State: "available", ObservedAt: now}, {Host: "host-a", State: "unknown", ObservedAt: now}}}), false},
		{"contribution exhausted without reset", devin, free(&QuotaFreeBucket{State: "available", Contributions: []QuotaFreeContribution{{Host: "host-a", State: "exhausted", ObservedAt: now}}}), false},
		{"contribution available with reset", devin, free(&QuotaFreeBucket{State: "available", Contributions: []QuotaFreeContribution{{Host: "host-a", State: "available", ResetsAt: &reset, ObservedAt: now}}}), false},
		{"contribution zero observed_at", devin, free(&QuotaFreeBucket{State: "available", Contributions: []QuotaFreeContribution{{Host: "host-a", State: "available"}}}), false},
		{"contribution observed_at too far ahead", devin, free(&QuotaFreeBucket{State: "available", Contributions: []QuotaFreeContribution{{Host: "host-a", State: "available", ObservedAt: now.Add(2 * time.Minute)}}}), false},
		{"contributions on non-devin account", "codex:0123456789abcdef", free(&QuotaFreeBucket{State: "available", Contributions: validContributions}), false},
		{"contributions on manual observation", devin, QuotaObservation{Kind: "manual", Window: "7d", MeasuredAt: now, ExpiresAt: &reset, FreeBucket: &QuotaFreeBucket{State: "available", Contributions: validContributions}}, false},
		{"empty buckets without free_bucket", devin, QuotaObservation{Kind: "auto", MeasuredAt: now, Buckets: []QuotaBucket{}}, false},
		{"devin percentage only", devin, QuotaObservation{Kind: "auto", MeasuredAt: now, Buckets: []QuotaBucket{{Window: "5h", UsedPct: 10, Scope: "account"}}}, true},
		{"invalid key", "devin:short", free(&QuotaFreeBucket{State: "available"}), false},
	} {
		if got := ValidQuotaObservationFor(tc.key, tc.x, now); got != tc.want {
			t.Errorf("%s: got %v want %v", tc.name, got, tc.want)
		}
	}
	// The key-less validator keeps today's rules and refuses free_bucket.
	if ValidQuotaObservation(free(&QuotaFreeBucket{State: "available"}), now) {
		t.Error("key-less validator accepted free_bucket")
	}
	if ValidQuotaObservation(QuotaObservation{Kind: "auto", MeasuredAt: now, Buckets: []QuotaBucket{}}, now) {
		t.Error("empty auto buckets accepted without free_bucket")
	}
}

func makeContributions(n int, observedAt time.Time) []QuotaFreeContribution {
	contributions := make([]QuotaFreeContribution, n)
	for i := range contributions {
		contributions[i] = QuotaFreeContribution{Host: fmt.Sprintf("host-%d", i), State: "unknown", ObservedAt: observedAt}
	}
	return contributions
}

func TestQuotaFreeContributionsJSONOmitZero(t *testing.T) {
	for _, tc := range []struct {
		name          string
		contributions []QuotaFreeContribution
		wantPresent   bool
	}{
		{name: "omitted", wantPresent: false},
		{name: "explicit empty", contributions: []QuotaFreeContribution{}, wantPresent: true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			data, err := json.Marshal(QuotaFreeBucket{State: "available", Contributions: tc.contributions})
			if err != nil {
				t.Fatal(err)
			}
			var decoded map[string]json.RawMessage
			if err = json.Unmarshal(data, &decoded); err != nil {
				t.Fatal(err)
			}
			contributions, present := decoded["contributions"]
			if present != tc.wantPresent || present && string(contributions) != "[]" {
				t.Fatalf("JSON %s has contributions=%s present=%v", data, contributions, present)
			}
		})
	}
}

func TestQuotaFreeBucketWithoutContributionsPersistsAndDedupes(t *testing.T) {
	s := mysqlSchemaStore(t)
	ctx := context.Background()
	const key = "devin:0123456789abcdef"
	if _, err := s.LeaseQuota(ctx, key, "writer", holderA, 120); err != nil {
		t.Fatal(err)
	}
	measuredAt := time.Now().UTC().Add(-time.Minute).Truncate(time.Second)
	observation := QuotaObservation{Kind: "auto", MeasuredAt: measuredAt, Buckets: []QuotaBucket{}, FreeBucket: &QuotaFreeBucket{State: "available"}}
	created, deduped, err := s.PutQuota(ctx, key, "writer", holderA, observation)
	if err != nil || deduped {
		t.Fatalf("initial put deduped=%v err=%v", deduped, err)
	}
	var hasContributions bool
	if err = s.db().QueryRow(ctx, `SELECT JSON_CONTAINS_PATH(value,'one','$.free_bucket.contributions') FROM quota_observations WHERE id=?`, created.ID).Scan(&hasContributions); err != nil || hasContributions {
		t.Fatalf("stored free_bucket has contributions key=%v err=%v", hasContributions, err)
	}
	observation.MeasuredAt = measuredAt.Add(time.Minute)
	got, deduped, err := s.PutQuota(ctx, key, "writer", holderA, observation)
	if err != nil || !deduped || got.ID != created.ID {
		t.Fatalf("identical put id=%d want=%d deduped=%v err=%v", got.ID, created.ID, deduped, err)
	}
	observation.MeasuredAt = measuredAt.Add(2 * time.Minute)
	observation.FreeBucket.Contributions = []QuotaFreeContribution{}
	got, deduped, err = s.PutQuota(ctx, key, "writer", holderA, observation)
	if err != nil || deduped || got.ID == created.ID || got.FreeBucket == nil || got.FreeBucket.Contributions == nil {
		t.Fatalf("explicit empty contribution put id=%d deduped=%v err=%v", got.ID, deduped, err)
	}
	var contributionCount int
	if err = s.db().QueryRow(ctx, `SELECT JSON_CONTAINS_PATH(value,'one','$.free_bucket.contributions'), JSON_LENGTH(value,'$.free_bucket.contributions') FROM quota_observations WHERE id=?`, got.ID).Scan(&hasContributions, &contributionCount); err != nil || !hasContributions || contributionCount != 0 {
		t.Fatalf("stored explicit empty contributions present=%v count=%d err=%v", hasContributions, contributionCount, err)
	}
}

func TestQuotaBalanceValidation(t *testing.T) {
	now := time.Now().UTC()
	fptr := func(f float64) *float64 { return &f }
	nan := math.NaN()
	inf := math.Inf(1)
	base := QuotaObservation{Kind: "auto", MeasuredAt: now, Buckets: []QuotaBucket{{Window: "5h", UsedPct: 10, Scope: "account"}}}
	for _, tc := range []struct {
		name string
		bal  *float64
		want bool
	}{
		{"absent balance accepted", nil, true},
		{"zero balance accepted", fptr(0), true},
		{"positive balance accepted", fptr(12.5), true},
		{"negative balance refused", fptr(-0.1), false},
		{"NaN balance refused", &nan, false},
		{"Inf balance refused", &inf, false},
	} {
		x := base
		x.Balance = tc.bal
		if got := ValidQuotaObservationFor(quotaTestKey, x, now); got != tc.want {
			t.Errorf("balance %s: got %v want %v", tc.name, got, tc.want)
		}
	}
	expiry := now.Add(time.Hour)
	m := QuotaObservation{Kind: "manual", Window: "7d", MeasuredAt: now, ExpiresAt: &expiry, Buckets: []QuotaBucket{{Window: "7d", UsedPct: 42, Scope: "account"}}, Balance: fptr(3)}
	if !ValidQuotaObservationFor(quotaTestKey, m, now) {
		t.Error("balance manual observation refused")
	}
	m.Balance = fptr(-1)
	if ValidQuotaObservationFor(quotaTestKey, m, now) {
		t.Error("balance negative manual observation accepted")
	}
}

func TestQuotaBalance(t *testing.T) {
	s := mysqlSchemaStore(t)
	ctx := context.Background()
	const key = "codex:cccccccccccccccc"
	if _, err := s.LeaseQuota(ctx, key, "client", holderA, 120); err != nil {
		t.Fatal(err)
	}
	base := time.Now().UTC().Add(-10 * time.Minute).Truncate(time.Microsecond)
	bal := 12.5
	x := QuotaObservation{Kind: "auto", MeasuredAt: base, Buckets: []QuotaBucket{{Window: "5h", UsedPct: 30, Scope: "account"}}, Balance: &bal}
	first, deduped, err := s.PutQuota(ctx, key, "client", holderA, x)
	if err != nil || deduped {
		t.Fatalf("balance first publish deduped=%v err=%v", deduped, err)
	}
	if first.Balance == nil || *first.Balance != 12.5 {
		t.Fatalf("balance not stored: %+v", first.Balance)
	}
	latest, err := s.LatestQuota(ctx, key)
	if err != nil || latest.Observation == nil || latest.Observation.Balance == nil || *latest.Observation.Balance != 12.5 {
		t.Fatalf("balance latest=%+v err=%v", latest.Observation, err)
	}
	history, found, err := s.QuotaObservationHistory(ctx, key, base.Add(-time.Minute), base.Add(time.Minute), 10)
	if err != nil || !found || len(history) != 1 || history[0].Balance == nil || *history[0].Balance != 12.5 {
		t.Fatalf("balance history=%+v found=%v err=%v", history, found, err)
	}
	pooled, _, err := s.ListLatestQuota(ctx, 100)
	if err != nil {
		t.Fatal(err)
	}
	var poolBal *float64
	for _, row := range pooled {
		if row.AccountKey == key && row.Observation != nil {
			poolBal = row.Observation.Balance
		}
	}
	if poolBal == nil || *poolBal != 12.5 {
		t.Fatalf("balance pool latest missing: %+v", pooled)
	}
	newer := x
	newer.MeasuredAt = base.Add(time.Minute)
	got, deduped, err := s.PutQuota(ctx, key, "client", holderA, newer)
	if err != nil || !deduped || got.ID != first.ID {
		t.Fatalf("balance dedupe: id=%d want=%d deduped=%v err=%v", got.ID, first.ID, deduped, err)
	}
	if got.Balance == nil || *got.Balance != 12.5 || got.ConfirmedAt == nil || !got.ConfirmedAt.Equal(newer.MeasuredAt) {
		t.Fatalf("balance dedupe freshness=%+v", got)
	}
	var count int
	if err = s.db().QueryRow(ctx, `SELECT count(*) FROM quota_observations`).Scan(&count); err != nil || count != 1 {
		t.Fatalf("balance dedupe history=%d %v", count, err)
	}
	bal2 := 9.5
	changed := x
	changed.Balance = &bal2
	changed.MeasuredAt = base.Add(2 * time.Minute)
	next, deduped, err := s.PutQuota(ctx, key, "client", holderA, changed)
	if err != nil || deduped || next.ID == first.ID {
		t.Fatalf("balance change deduped=%v err=%v", deduped, err)
	}
	if next.Balance == nil || *next.Balance != 9.5 {
		t.Fatalf("balance change stored=%+v", next.Balance)
	}
	latest, err = s.LatestQuota(ctx, key)
	if err != nil || latest.Observation == nil || latest.Observation.Balance == nil || *latest.Observation.Balance != 9.5 {
		t.Fatalf("balance change latest=%+v err=%v", latest.Observation, err)
	}
}

// quota_latest.observation_id is a foreign key into quota_observations: the
// schema must refuse a latest row that names no observation.
func TestQuotaLatestForeignKey(t *testing.T) {
	s := mysqlSchemaStore(t)
	_, err := s.db().Exec(context.Background(), `INSERT INTO quota_latest(account_key,kind,window_key,observation_id,measured_at) VALUES(?,'manual','day',999999,UTC_TIMESTAMP(6))`, quotaTestKey)
	if err == nil || !strings.Contains(strings.ToLower(err.Error()), "foreign key") {
		t.Fatalf("quota_latest accepted an observation that does not exist: %v", err)
	}
}
