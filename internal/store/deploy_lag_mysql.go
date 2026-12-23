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

func (s *Store) deployLagStatusesMySQL(ctx context.Context, svcs []DeployService) (map[string]DeployLagServiceStatus, error) {
	out := make(map[string]DeployLagServiceStatus, len(svcs))
	if len(svcs) == 0 {
		return out, nil
	}
	tx, release, err := s.begin(ctx)
	if err != nil {
		return nil, err
	}
	defer release()
	defer tx.Rollback(ctx)
	scan, err := readDeployScanMySQL(ctx, tx)
	if err != nil {
		return nil, err
	}
	for _, svc := range svcs {
		if _, dup := out[svc.Name]; dup {
			continue
		}
		since, ok := scan.boundary[svc.Name]
		st, err := lagStatusMySQL(ctx, tx, svc, since, ok)
		if err != nil {
			return nil, err
		}
		out[svc.Name] = st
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
// unreadable records, read prefix by prefix. Each prefix pages newest-key-first
// until a page holds a success or the prefix runs out.
func readDeployScanMySQL(ctx context.Context, tx transaction) (lastDeployScan, error) {
	all, err := listDeployServicesMySQL(ctx, tx)
	if err != nil {
		return lastDeployScan{}, err
	}
	var services []deployScanService
	for _, svc := range all {
		if svc.Active {
			services = append(services, deployScanService{name: svc.Name, repo: svc.Repo, prefixes: svc.RecordPrefixes})
		}
	}
	byPrefix := map[string]deployPage{}
	for _, svc := range services {
		for _, prefix := range svc.prefixes {
			if _, done := byPrefix[prefix]; done {
				continue
			}
			alias := strings.TrimSuffix(prefix, "/")
			if i := strings.LastIndex(alias, "/"); i >= 0 {
				alias = alias[i+1:]
			}
			names := []string{svc.name}
			if alias != svc.name {
				names = append(names, alias)
			}
			page, err := lastSuccessUnderPrefixMySQL(ctx, tx, prefix, names)
			if err != nil {
				return lastDeployScan{}, err
			}
			byPrefix[prefix] = page
		}
	}
	return assembleDeployScan(services, byPrefix), nil
}

// lastSuccessUnderPrefixMySQL pages one prefix newest key first, through the
// page that holds its newest success, and returns what it read: that success and
// the unreadable records on the pages read.
func lastSuccessUnderPrefixMySQL(ctx context.Context, tx transaction, prefix string, names []string) (deployPage, error) {
	lo, hi := keyPrefixBounds(prefix)
	var read deployPage
	after := ""
	for {
		rs, err := tx.Query(ctx, `SELECT d.`+"`key`"+`,d.sha256,d.created_at,p.record,p.decoded,`+deployRecordBodyFallbackMySQL+
			` FROM documents d LEFT JOIN deploy_record_projection p ON p.`+"`key`"+`=d.`+"`key`"+` AND p.sha256=d.sha256
			WHERE d.`+"`key`"+`>=? AND d.`+"`key`"+`<? AND (?='' OR d.`+"`key`"+`<?) ORDER BY d.`+"`key`"+` DESC LIMIT ?`,
			lo, hi, after, after, lastSuccessPageSize)
		if err != nil {
			return deployPage{}, err
		}
		var docs []StoredDeployRecord
		for rs.Next() {
			var doc StoredDeployRecord
			var raw []byte
			var decoded *bool
			var body *string
			if err = rs.Scan(&doc.Key, &doc.SHA256, &doc.CreatedAt, &raw, &decoded, &body); err != nil {
				rs.Close()
				return deployPage{}, err
			}
			if body != nil {
				doc = parseStoredDeployRecord(doc.Key, doc.SHA256, *body, doc.CreatedAt)
			} else if raw != nil && decoded != nil && json.Unmarshal(raw, &doc.Record) == nil {
				doc.Decoded = *decoded
			}
			docs = append(docs, doc)
		}
		err = rs.Err()
		rs.Close()
		if err != nil {
			return deployPage{}, err
		}
		page := readDeployPage(docs, names)
		read.unreadable = append(read.unreadable, page.unreadable...)
		if page.newest != nil {
			read.newest = page.newest
			return read, nil
		}
		if len(docs) < lastSuccessPageSize {
			return read, nil
		}
		after = docs[len(docs)-1].Key
	}
}
