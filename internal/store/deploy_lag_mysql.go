package store

import (
	"context"
	"encoding/json"
	"strings"
	"time"
)

func (s *Store) countMergedChangesSinceMySQL(ctx context.Context, repo string, since time.Time) (int, error) {
	var count int
	var err error
	if since.IsZero() {
		err = s.db().QueryRow(ctx, `SELECT COUNT(*) FROM changes WHERE repo=? AND state='merged'`, repo).Scan(&count)
	} else {
		err = s.db().QueryRow(ctx, `SELECT COUNT(*) FROM changes WHERE repo=? AND state='merged' AND merged_at>?`, repo, since.UTC()).Scan(&count)
	}
	return count, err
}

// lagStatusMySQL is deployLagStatusTx for MySQL: the same measure, `?` text.
func lagStatusMySQL(ctx context.Context, q rowQuerier, svc DeployService, since time.Time, hasSince bool) (DeployLagServiceStatus, error) {
	st := DeployLagServiceStatus{Service: svc.Name, Repo: svc.Repo, HasDeployed: hasSince}
	if !hasSince {
		return st, nil
	}
	at := since
	st.DeployedAt = &at
	var count int
	if err := q.QueryRow(ctx, `SELECT COUNT(*) FROM changes WHERE repo=? AND state='merged' AND merged_at>?`, svc.Repo, since.UTC()).Scan(&count); err != nil {
		return st, err
	}
	st.LagCount = count
	st.Lagging = IsDeployLagging(count)
	return st, nil
}

// deployLagCount is one service whose merged changes are counted: its repo and
// the boundary the count starts after.
type deployLagCount struct {
	name  string
	repo  string
	since time.Time
}

// mergedChangesBehindMySQL counts, for each service, the merged changes of its
// repo after its boundary. One statement answers every service: a SELECT per
// service, UNION ALL, each a range on changes_repo_state_merged (hk 12500).
func mergedChangesBehindMySQL(ctx context.Context, q rowsQuerier, counts []deployLagCount) (map[string]int, error) {
	out := make(map[string]int, len(counts))
	if len(counts) == 0 {
		return out, nil
	}
	parts := make([]string, 0, len(counts))
	args := make([]any, 0, 3*len(counts))
	for _, c := range counts {
		parts = append(parts, "SELECT ?,COUNT(*) FROM changes WHERE repo=? AND state='merged' AND merged_at>?")
		args = append(args, c.name, c.repo, c.since.UTC())
	}
	rs, err := q.Query(ctx, strings.Join(parts, " UNION ALL "), args...)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	for rs.Next() {
		var name string
		var count int
		if err = rs.Scan(&name, &count); err != nil {
			return nil, err
		}
		out[name] = count
	}
	return out, rs.Err()
}

func (s *Store) deployLagStatusesMySQL(ctx context.Context, svcs []DeployService) (map[string]DeployLagServiceStatus, error) {
	out := make(map[string]DeployLagServiceStatus, len(svcs))
	if len(svcs) == 0 {
		return out, nil
	}
	// A read-only snapshot, not a write transaction: the three reads see one
	// state, and the commit sends no sync allocation (hk 12500).
	tx, err := s.beginSnapshotA5(ctx)
	if err != nil {
		return nil, err
	}
	defer tx.Rollback(ctx)
	scan, err := readDeployScanMySQL(ctx, tx)
	if err != nil {
		return nil, err
	}
	var counts []deployLagCount
	for _, svc := range svcs {
		if _, dup := out[svc.Name]; dup {
			continue
		}
		since, ok := scan.boundary[svc.Name]
		st := DeployLagServiceStatus{Service: svc.Name, Repo: svc.Repo, HasDeployed: ok}
		if ok {
			at := since
			st.DeployedAt = &at
			counts = append(counts, deployLagCount{name: svc.Name, repo: svc.Repo, since: since})
		}
		out[svc.Name] = st
	}
	lag, err := mergedChangesBehindMySQL(ctx, tx, counts)
	if err != nil {
		return nil, err
	}
	for name, n := range lag {
		st := out[name]
		st.LagCount = n
		st.Lagging = IsDeployLagging(n)
		out[name] = st
	}
	return out, tx.Commit(ctx)
}

func (s *Store) enqueueDeployLagNoticesMySQL(ctx context.Context, now time.Time) (int, error) {
	now = now.UTC()
	tx, release, err := s.begin(ctx)
	if err != nil {
		return 0, err
	}
	defer release()
	defer tx.Rollback(ctx)
	if _, err = mysqlTransactionLock(ctx, tx, mysqlLockKey("text", "deploy_lag_notices"), false); err != nil {
		return 0, err
	}
	services, err := listDeployServicesMySQL(ctx, tx)
	if err != nil {
		return 0, err
	}
	scan, err := readDeployScanMySQL(ctx, tx)
	if err != nil {
		return 0, err
	}
	enqueued := 0
	for _, svc := range services {
		if !svc.Active {
			continue
		}
		since, ok := scan.boundary[svc.Name]
		st, err := lagStatusMySQL(ctx, tx, svc, since, ok)
		if err != nil {
			return 0, err
		}
		if !st.Lagging {
			continue
		}
		inserted, err := insertNotificationOutboxOnce(ctx, tx, OutboxKindDeployLag, "operator-desk", DeployLagNoticeEventID(svc.Name, now), DeployLagNoticeText(svc.Name, st.LagCount, since, scan.unreadableAfter(svc.Name)), now)
		if err != nil {
			return 0, err
		}
		if inserted {
			enqueued++
		}
	}
	return enqueued, tx.Commit(ctx)
}

// readDeployScanMySQL is readDeployScanTx for MySQL: the same boundaries and
// unreadable records. Every configured prefix is paged newest key first, one
// statement per page round for all of them, and a prefix that held no success
// pages again from its own cursor (hk 12500).
func readDeployScanMySQL(ctx context.Context, tx transaction) (lastDeployScan, error) {
	all, err := listDeployServicesMySQL(ctx, tx)
	if err != nil {
		return lastDeployScan{}, err
	}
	var services []deployScanService
	var prefixes []lastSuccessPrefix
	seen := map[string]bool{}
	for _, svc := range all {
		if !svc.Active {
			continue
		}
		services = append(services, deployScanService{name: svc.Name, repo: svc.Repo, prefixes: svc.RecordPrefixes})
		for _, prefix := range svc.RecordPrefixes {
			// The first service to name a prefix decides the names it reads under.
			if seen[prefix] {
				continue
			}
			seen[prefix] = true
			prefixes = append(prefixes, lastSuccessPrefix{prefix: prefix, services: lastSuccessNamesMySQL(svc.Name, prefix)})
		}
	}
	byPrefix, err := scanPrefixesLastSuccessMySQL(ctx, tx, prefixes)
	if err != nil {
		return lastDeployScan{}, err
	}
	return assembleDeployScan(services, byPrefix), nil
}

// lastSuccessNamesMySQL is the service names a record under prefix may carry:
// the configured name and, for a legacy-named prefix, its alias.
func lastSuccessNamesMySQL(name, prefix string) []string {
	alias := strings.TrimSuffix(prefix, "/")
	if i := strings.LastIndex(alias, "/"); i >= 0 {
		alias = alias[i+1:]
	}
	names := []string{name}
	if alias != name {
		names = append(names, alias)
	}
	return names
}

// scanPrefixesLastSuccessMySQL is scanPrefixesLastSuccessDeployTx for MySQL: it
// returns each prefix's newest success and unreadable records on the pages read.
func scanPrefixesLastSuccessMySQL(ctx context.Context, tx transaction, prefixes []lastSuccessPrefix) (map[string]deployPage, error) {
	found := make(map[string]deployPage, len(prefixes))
	after := make(map[string]string, len(prefixes))
	pending := prefixes
	for len(pending) > 0 {
		docs, err := scanPrefixesLastSuccessPageMySQL(ctx, tx, pending, after)
		if err != nil {
			return nil, err
		}
		var deeper []lastSuccessPrefix
		for _, p := range pending {
			page := readDeployPage(docs[p.prefix], p.services)
			acc := found[p.prefix]
			acc.unreadable = append(acc.unreadable, page.unreadable...)
			if page.newest != nil {
				acc.newest = page.newest
			}
			found[p.prefix] = acc
			if acc.newest != nil {
				continue
			}
			// A page shorter than lastSuccessPageSize is the whole prefix.
			read := docs[p.prefix]
			if len(read) < lastSuccessPageSize {
				continue
			}
			after[p.prefix] = read[len(read)-1].Key
			deeper = append(deeper, p)
		}
		pending = deeper
	}
	return found, nil
}

// scanPrefixesLastSuccessPageMySQL reads one page of documents under each
// prefix, below that prefix's cursor when it has one, in one statement. It
// returns the documents read per prefix, newest key first.
func scanPrefixesLastSuccessPageMySQL(ctx context.Context, tx transaction, prefixes []lastSuccessPrefix, after map[string]string) (map[string][]StoredDeployRecord, error) {
	blocks := make([]deployPrefixBlock, 0, len(prefixes))
	for _, p := range prefixes {
		blocks = append(blocks, deployPrefixBlock{prefix: p.prefix, after: after[p.prefix], limit: lastSuccessPageSize})
	}
	query, args := deployPrefixPagesSQL(blocks)
	rs, err := tx.Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	docs := make(map[string][]StoredDeployRecord, len(prefixes))
	for rs.Next() {
		var prefix string
		var doc StoredDeployRecord
		var raw []byte
		var decoded *bool
		var body *string
		if err = rs.Scan(&prefix, &doc.Key, &doc.SHA256, &doc.CreatedAt, &raw, &decoded, &body); err != nil {
			return nil, err
		}
		if body != nil {
			doc = parseStoredDeployRecord(doc.Key, doc.SHA256, *body, doc.CreatedAt)
		} else if raw != nil && decoded != nil && json.Unmarshal(raw, &doc.Record) == nil {
			doc.Decoded = *decoded
		}
		docs[prefix] = append(docs[prefix], doc)
	}
	return docs, rs.Err()
}
