package store

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
)

// deployPrefixBlock is one prefix's page in a batched MySQL read: the documents
// under prefix, newest key first, resuming below after when it is set, at most
// limit rows.
type deployPrefixBlock struct {
	prefix string
	after  string
	limit  int
}

// deployPrefixPagesSQL is one statement that reads every block's page, so the
// statement count does not grow with the prefix count (hk 12500). Each block is
// its own query block over the range of its prefix on the `key` index; several
// blocks are a UNION ALL, ordered by prefix and key. The first column names the
// prefix the row belongs to.
func deployPrefixPagesSQL(blocks []deployPrefixBlock) (string, []any) {
	var args []any
	parts := make([]string, 0, len(blocks))
	for _, b := range blocks {
		lo, hi := keyPrefixBounds(b.prefix)
		q := "SELECT ? AS pfx,d.`key` AS doc_key,d.sha256,d.created_at,p.record,p.decoded," + deployRecordBodyFallbackMySQL + " AS body" +
			" FROM documents d LEFT JOIN deploy_record_projection p ON p.`key`=d.`key` AND p.sha256=d.sha256" +
			" WHERE d.`key`>=? AND d.`key`<?"
		args = append(args, b.prefix, lo, hi)
		if b.after != "" {
			q += " AND d.`key`<?"
			args = append(args, b.after)
		}
		q += " ORDER BY d.`key` DESC LIMIT ?"
		args = append(args, b.limit)
		if len(blocks) > 1 {
			q = "(" + q + ")"
		}
		parts = append(parts, q)
	}
	q := strings.Join(parts, " UNION ALL ")
	if len(blocks) > 1 {
		q += " ORDER BY pfx,doc_key DESC"
	}
	return q, args
}

func (s *Store) listDeployRecordsByPrefixMySQL(ctx context.Context, prefixes []string, limit int) (map[string]DeployRecordPage, error) {
	out := make(map[string]DeployRecordPage, len(prefixes))
	if len(prefixes) == 0 {
		return out, nil
	}
	if limit < 1 {
		limit = 100
	}
	if limit > maxDeployRecordsPerPrefix {
		limit = maxDeployRecordsPerPrefix
	}
	var blocks []deployPrefixBlock
	for _, prefix := range prefixes {
		if prefix == "" || !validText(prefix, maxDocumentPrefixBytes) {
			return nil, errors.New("invalid deploy record prefix")
		}
		if _, exists := out[prefix]; exists {
			continue
		}
		out[prefix] = DeployRecordPage{Records: []StoredDeployRecord{}}
		blocks = append(blocks, deployPrefixBlock{prefix: prefix, limit: limit + 1})
	}
	query, args := deployPrefixPagesSQL(blocks)
	rows, err := s.db().Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var prefix string
		var x StoredDeployRecord
		var raw []byte
		var decoded *bool
		var body *string
		if err = rows.Scan(&prefix, &x.Key, &x.SHA256, &x.CreatedAt, &raw, &decoded, &body); err != nil {
			return nil, err
		}
		page := out[prefix]
		// The extra row only says the prefix holds more.
		if len(page.Records) == limit {
			page.More = true
			out[prefix] = page
			continue
		}
		if body != nil {
			x = parseStoredDeployRecord(x.Key, x.SHA256, *body, x.CreatedAt)
		} else {
			if err = json.Unmarshal(raw, &x.Record); err != nil {
				return nil, err
			}
			x.Decoded = *decoded
		}
		page.Records = append(page.Records, x)
		out[prefix] = page
	}
	if err = rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

const deployServiceProjectionColumns = "`key`,sha256,record,decoded"

const deployRecordBodyFallbackMySQL = "CASE WHEN p.`key` IS NULL OR NOT p.decoded\n\tOR NOT JSON_CONTAINS_PATH(p.record,'one','$.failed_step_name') THEN d.body ELSE NULL END"

func writeDeployProjectionMySQL(ctx context.Context, tx transaction, x StoredDeployRecord) error {
	data, err := json.Marshal(x.Record)
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, `INSERT INTO deploy_record_projection(`+"`key`"+`,sha256,record,decoded) VALUES(?,?,?,?)
		ON DUPLICATE KEY UPDATE sha256=VALUES(sha256),record=VALUES(record),decoded=VALUES(decoded)`, x.Key, x.SHA256, string(data), x.Decoded)
	return err
}

func deployRecordForPRMySQL(ctx context.Context, tx transaction, pr string) (StoredDeployRecord, bool, error) {
	lo, hi := keyPrefixBounds("deploy/")
	rows, err := tx.Query(ctx, `SELECT d.`+"`key`"+`,d.sha256,d.created_at,p.record,p.decoded,`+deployRecordBodyFallbackMySQL+
		` FROM documents d LEFT JOIN deploy_record_projection p ON p.`+"`key`"+`=d.`+"`key`"+` AND p.sha256=d.sha256
		WHERE d.`+"`key`"+`>=? AND d.`+"`key`"+`<? AND (LOCATE(?,d.body)>0 OR (p.decoded=TRUE AND JSON_CONTAINS(CAST(p.record AS JSON),JSON_QUOTE(?),'$.included_prs')))
		ORDER BY d.`+"`key`"+` DESC`, lo, hi, pr, pr)
	if err != nil {
		return StoredDeployRecord{}, false, err
	}
	defer rows.Close()
	for rows.Next() {
		var x StoredDeployRecord
		var raw []byte
		var decoded *bool
		var body *string
		if err = rows.Scan(&x.Key, &x.SHA256, &x.CreatedAt, &raw, &decoded, &body); err != nil {
			return StoredDeployRecord{}, false, err
		}
		if body != nil {
			x = parseStoredDeployRecord(x.Key, x.SHA256, *body, x.CreatedAt)
		} else {
			if err = json.Unmarshal(raw, &x.Record); err != nil {
				return StoredDeployRecord{}, false, fmt.Errorf("decode deploy record projection: %w", err)
			}
			x.Decoded = *decoded
		}
		prs, ok := deployedPRs(x)
		if !ok {
			continue
		}
		for _, listed := range prs {
			if listed == pr {
				return x, true, nil
			}
		}
	}
	if err = rows.Err(); err != nil {
		return StoredDeployRecord{}, false, err
	}
	return StoredDeployRecord{}, false, nil
}
