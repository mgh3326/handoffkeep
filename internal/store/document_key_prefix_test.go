package store

import (
	"context"
	"database/sql"
	"regexp"
	"strconv"
	"strings"
	"testing"
	"time"
)

// TestKeyPrefixBounds pins the half-open range that stands in for a prefix
// match: the prefix itself, and the first string that sorts after every key
// beginning with it under byte order.
func TestKeyPrefixBounds(t *testing.T) {
	cases := []struct{ prefix, hi string }{
		{"doc/", "doc0"}, // '/'(0x2f) → '0'(0x30)
		{"a", "b"},
		{"reports/mwr-", "reports/mwr."}, // '-'(0x2d) → '.'(0x2e)
		{`back\`, `back]`},               // '\'(0x5c) → ']'(0x5d)
		{"é", "ê"},                       // U+00e9 → U+00ea
		{"\uD7FF", "\uE000"},             // the surrogate block holds no code point
		// A last code point with no successor is closed by the key length.
		{"x" + keyPrefixSentinel, "x" + keyPrefixSentinel + strings.Repeat(keyPrefixSentinel, maxDocKeyBytes-len("x"+keyPrefixSentinel)+1)},
		{"", strings.Repeat(keyPrefixSentinel, maxDocKeyBytes+1)},
		{"\xff", "\xff" + strings.Repeat(keyPrefixSentinel, maxDocKeyBytes)}, // not UTF-8: matches no key
	}
	for _, tc := range cases {
		lo, hi := keyPrefixBounds(tc.prefix)
		if lo != tc.prefix || hi != tc.hi {
			t.Errorf("keyPrefixBounds(%q) = (%q, %q), want (%q, %q)", tc.prefix, lo, hi, tc.prefix, tc.hi)
		}
	}
}

// TestListDocumentsPrefixReachesUnboundableKeys pins the case a bound cannot
// express: a prefix whose last code point is U+10FFFF still reads the keys
// that extend it, which the previous release can write during a rollout.
func TestListDocumentsPrefixReachesUnboundableKeys(t *testing.T) {
	s := mysqlSchemaStore(t)
	keys := []string{"policy/" + keyPrefixSentinel, "policy/" + keyPrefixSentinel + keyPrefixSentinel, "policy/other"}
	for _, key := range keys {
		if _, _, err := s.PutDocument(t.Context(), Document{Key: key, Kind: "note", Session: "s", Body: "b", CreatedBy: "tester"}); err != nil {
			t.Fatalf("put %q: %v", key, err)
		}
	}
	rows, err := s.ListDocuments(t.Context(), "policy/"+keyPrefixSentinel, "", "", 0, nil, 10)
	if err != nil {
		t.Fatal(err)
	}
	var got []string
	for _, doc := range rows {
		got = append(got, doc.Key)
	}
	if want := []string{keys[0], keys[1]}; strings.Join(got, "\x00") != strings.Join(want, "\x00") {
		t.Fatalf("prefix read = %q, want %q", got, want)
	}
}

// TestListDocumentsPrefixMatchesLike is the equivalence the rewrite owes: a
// prefix read must return the rows, in the order, that the escaped LIKE filter
// it replaced returned — including keys holding LIKE metacharacters.
func TestListDocumentsPrefixMatchesLike(t *testing.T) {
	s := mysqlSchemaStore(t)
	ctx := t.Context()
	keys := []string{
		"doc/", "doc/a", "doc/a/b", "doc/a/b/", "doc/a%", "doc/a_b",
		`doc/back\slash`, "doc/aé", "doc/zzz", "doc0", "doc-", "doc.",
		"do", "docs", "doc_", "deploy/doc/x", "DOC/x",
	}
	for _, key := range keys {
		if _, _, err := s.PutDocument(ctx, Document{Key: key, Kind: "note", Session: "prefix-test", Body: "body", CreatedBy: "tester"}); err != nil {
			t.Fatalf("put %q: %v", key, err)
		}
	}
	prefixes := []string{"", "doc/", "doc", "doc/a", "doc/a_", "doc/a%", `doc/back\`, "doc0", "docs", "DOC/", "deploy/doc/"}
	for _, prefix := range prefixes {
		got, err := s.ListDocuments(ctx, prefix, "", "", 0, nil, 1000)
		if err != nil {
			t.Fatalf("prefix %q: %v", prefix, err)
		}
		var gotKeys []string
		for _, doc := range got {
			gotKeys = append(gotKeys, doc.Key)
		}
		if want := likePrefixKeys(t, s, prefix); strings.Join(gotKeys, "\x00") != strings.Join(want, "\x00") {
			t.Fatalf("prefix %q = %v, want the LIKE read %v", prefix, gotKeys, want)
		}
	}

	// Paging by id keeps the same rows under the same prefix.
	zero := int64(0)
	paged, err := s.ListDocuments(ctx, "doc/", "", "", 0, &zero, 1000)
	if err != nil {
		t.Fatal(err)
	}
	if want := likePrefixKeys(t, s, "doc/"); len(paged) != len(want) {
		t.Fatalf("after_id read under doc/ returned %d rows, want %d", len(paged), len(want))
	}
}

// likePrefixKeys is the read the prefix filter replaced: the escaped prefix
// followed by '%', which is the literal-prefix match ListDocuments made.
func likePrefixKeys(t *testing.T, s *Store, prefix string) []string {
	t.Helper()
	pattern := strings.NewReplacer(`!`, `!!`, `%`, `!%`, `_`, `!_`).Replace(prefix) + "%"
	rows, err := s.db().Query(t.Context(), "SELECT `key` FROM documents WHERE `key` LIKE ? ESCAPE '!' ORDER BY `key`", pattern)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []string
	for rows.Next() {
		var key string
		if err := rows.Scan(&key); err != nil {
			t.Fatal(err)
		}
		out = append(out, key)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// documentsSeedCount mirrors the production row count of documents on
// 2026-11-16 (33,482, hk 4899), so the planner is asked at the size the bug
// appeared at rather than at a fixture's.
const documentsSeedCount = 33482

// docsSeedProductionDocuments fills documents with documentsSeedCount keys spread
// over prefixes production holds, so a prefix read is as selective as it is
// there.
func docsSeedProductionDocuments(t *testing.T, s *Store) {
	t.Helper()
	mwr := documentsSeedCount / 100
	mysqlSetupExec(t, s, "INSERT INTO documents(`key`,kind,session,job,body,sha256,created_by,created_at,updated_at)"+`
WITH d(n) AS (SELECT 0 UNION ALL SELECT 1 UNION ALL SELECT 2 UNION ALL SELECT 3 UNION ALL SELECT 4
	UNION ALL SELECT 5 UNION ALL SELECT 6 UNION ALL SELECT 7 UNION ALL SELECT 8 UNION ALL SELECT 9),
seq(g) AS (SELECT d1.n+10*d2.n+100*d3.n+1000*d4.n+10000*d5.n+1 FROM d d1, d d2, d d3, d d4, d d5)
SELECT CONCAT('reports/mwr-',LPAD(g,6,'0')),'report','seed','job',REPEAT('r',64),CONCAT('sha-r-',g),'tester',NOW(6),NOW(6)
FROM seq WHERE g <= ?
UNION ALL
SELECT CONCAT('brief/',LPAD(g,6,'0')),'brief','seed','job',REPEAT('b',64),CONCAT('sha-b-',g),'tester',NOW(6),NOW(6)
FROM seq WHERE g <= ?`, mwr, documentsSeedCount-mwr)
	var seeded int
	if err := s.db().QueryRow(t.Context(), `SELECT COUNT(*) FROM documents WHERE session='seed'`).Scan(&seeded); err != nil || seeded != documentsSeedCount {
		t.Fatalf("seeded %d documents err=%v, want %d", seeded, err, documentsSeedCount)
	}
	mysqlSetupExec(t, s, `ANALYZE TABLE documents`)
}

// mysqlPlanRow is the part of one EXPLAIN row the plan tests read.
type mysqlPlanRow struct {
	table, typ, key, extra string
}

// mysqlPlanRows EXPLAINs query with its own arguments and returns its rows.
func mysqlPlanRows(t *testing.T, s *Store, query string, args []any) []mysqlPlanRow {
	t.Helper()
	rows, err := s.db().Query(t.Context(), "EXPLAIN FORMAT=TRADITIONAL "+query, args...)
	if err != nil {
		t.Fatalf("explain: %v", err)
	}
	defer rows.Close()
	var out []mysqlPlanRow
	for rows.Next() {
		var id, selectType, table, partitions, typ, possible, key, keyLen, ref, est, filtered, extra sql.NullString
		if err := rows.Scan(&id, &selectType, &table, &partitions, &typ, &possible, &key, &keyLen, &ref, &est, &filtered, &extra); err != nil {
			t.Fatalf("explain: scan plan: %v", err)
		}
		out = append(out, mysqlPlanRow{table: table.String, typ: typ.String, key: key.String, extra: extra.String})
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("explain: plan rows: %v", err)
	}
	return out
}

// TestConsolePrefixReadsUseIndex is the plan evidence for the batched console
// reads: at production row counts every statement one console-shaped read
// issues against documents is a range on the `key` index, and that holds for
// every prefix block of a statement that reads several prefixes. None is a scan
// of the whole table.
func TestConsolePrefixReadsUseIndex(t *testing.T) {
	s, counter := mysqlCountingStore(t)
	ctx := t.Context()
	docsSeedProductionDocuments(t, s)
	hk := DeployService{Name: "hk", Repo: "mgh3326/handoffkeep", RecordPrefixes: []string{"deploy/hk/"}, Active: true}
	mw := DeployService{Name: "mw", Repo: "mgh3326/mw", RecordPrefixes: []string{"deploy/mw/"}, Active: true}
	for _, svc := range []DeployService{hk, mw} {
		if _, err := s.PutDeployService(ctx, svc); err != nil {
			t.Fatal(err)
		}
	}
	for i := range 5 {
		seedDeployRecord(t, s, "hk", "success", time.Date(2026, 11, 1+i, 0, 0, 0, 0, time.UTC))
	}
	seedDeployRecord(t, s, "mw", "success", time.Date(2026, 11, 1, 0, 0, 0, 0, time.UTC))

	counter.Reset()
	if _, err := s.ListDocuments(ctx, "brief/00001", "", "", 0, nil, 100); err != nil {
		t.Fatal(err)
	}
	pages, err := s.ListDeployRecordsByPrefix(ctx, []string{"deploy/hk/", "deploy/mw/"}, 100)
	if err != nil {
		t.Fatal(err)
	}
	if n := len(pages["deploy/hk/"].Records); n != 5 {
		t.Fatalf("deploy/hk/ page holds %d records, want 5", n)
	}
	if n := len(pages["deploy/mw/"].Records); n != 1 {
		t.Fatalf("deploy/mw/ page holds %d records, want 1", n)
	}
	if _, err := s.DeployLagStatuses(ctx, []DeployService{hk, mw}); err != nil {
		t.Fatal(err)
	}

	// The listing, the record page and the last-success scan.
	statements := counter.StatementsMatching("FROM documents")
	if len(statements) != 3 {
		t.Fatalf("captured %d statements reading documents, want 3", len(statements))
	}
	for _, st := range statements {
		reads := 0
		for _, row := range mysqlPlanRows(t, s, st.SQL, st.Args) {
			if row.table != "documents" && row.table != "d" {
				continue
			}
			reads++
			if row.typ == "ALL" || row.key != "key" {
				t.Fatalf("statement reads documents by %s (key %q), want a range on key:\n%s", row.typ, row.key, st.SQL)
			}
		}
		if reads == 0 {
			t.Fatalf("statement has no documents read in its plan:\n%s", st.SQL)
		}
	}
}

// explainAnalyzedPlan is the plan with the row counts it actually touched, on
// PostgreSQL. The console deploys plan test reads it.
func explainAnalyzedPlan(t *testing.T, s *Store, query string, args []any) string {
	t.Helper()
	return explainWith(t, s, "EXPLAIN (ANALYZE, BUFFERS) ", query, args)
}

func explainWith(t *testing.T, s *Store, prefix, query string, args []any) string {
	t.Helper()
	rows, err := s.pool.Query(t.Context(), prefix+query, args...)
	if err != nil {
		t.Fatalf("explain: %v", err)
	}
	defer rows.Close()
	var lines []string
	for rows.Next() {
		var line string
		if err := rows.Scan(&line); err != nil {
			t.Fatalf("explain: %v", err)
		}
		lines = append(lines, line)
	}
	if err := rows.Err(); err != nil {
		t.Fatalf("explain: %v", err)
	}
	return strings.Join(lines, "\n")
}

// maxScanRows is the largest actual row count among the nodes of an EXPLAIN
// ANALYZE tree that read the table aliased d.
func maxScanRows(t *testing.T, plan string) int {
	t.Helper()
	re := regexp.MustCompile(` on d using .*\(actual time=\S+ rows=([0-9.e+]+) loops=`)
	largest := -1
	for _, line := range strings.Split(plan, "\n") {
		m := re.FindStringSubmatch(line)
		if m == nil {
			continue
		}
		n, err := strconv.ParseFloat(m[1], 64)
		if err != nil {
			t.Fatalf("plan row count %q: %v", m[1], err)
		}
		largest = max(largest, int(n))
	}
	if largest < 0 {
		t.Fatalf("no index node over d in the plan:\n%s", plan)
	}
	return largest
}

// TestLastSuccessPageReadsOnePage pins the plan of the paged deploy-record
// read: the bounds, the cursor and the ORDER BY run on the `key` index, so a
// page is an ordered index scan of one page instead of a sort of the whole
// prefix range. Six hundred records under one prefix make the two plans differ
// by the rows they touch.
//
// MySQL needs the shape production has to choose between them: with only the
// prefix's own rows in documents and an empty projection it scans both tables.
func TestLastSuccessPageReadsOnePage(t *testing.T) {
	s, counter := mysqlCountingStore(t)
	ctx := t.Context()
	for i := range 600 {
		seedDeployRecord(t, s, "hk", "failed", time.Date(2026, 9, 1, 0, 0, i, 0, time.UTC))
	}
	// Every deploy record put also writes its projection row.
	mysqlSetupExec(t, s, "INSERT INTO deploy_record_projection(`key`,sha256,record,decoded) "+
		"SELECT `key`,sha256,JSON_OBJECT('schema','deploy-record/v0','service','hk','result','failed'),TRUE FROM documents")
	// The rest of documents, so the prefix is a small part of the table.
	docsSeedProductionDocuments(t, s)
	// Statistics for the planner.
	mysqlSetupExec(t, s, `ANALYZE TABLE deploy_record_projection`)
	tx, err := s.db().Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(context.Background())
	counter.Reset()
	if _, err := scanPrefixesLastSuccessMySQL(ctx, tx, []lastSuccessPrefix{{prefix: "deploy/hk/", services: []string{"hk"}}}); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	statements := counter.StatementsMatching("FROM documents")
	if len(statements) == 0 {
		t.Fatal("no documents statement captured")
	}
	var plan string
	if err := s.db().QueryRow(ctx, "EXPLAIN ANALYZE FORMAT=TREE "+statements[0].SQL, statements[0].Args...).Scan(&plan); err != nil {
		t.Fatalf("explain: %v", err)
	}
	t.Logf("last-success page plan:\n%s", plan)
	if rows := maxScanRows(t, plan); rows > 2*lastSuccessPageSize {
		t.Fatalf("a page read %d rows of documents, want about %d:\n%s", rows, lastSuccessPageSize, plan)
	}
}

// mysqlReadStatements is what a counted MySQL pool sent, without the session
// variable the store's transactions set and clear (SET @hk_txn): that is not a
// read, and a transaction's own statements are what the counts are about.
func mysqlReadStatements(counter *mysqlQueryCounter) []capturedStatement {
	var out []capturedStatement
	for _, st := range counter.StatementsMatching("") {
		if !strings.HasPrefix(st.SQL, "SET ") {
			out = append(out, st)
		}
	}
	return out
}

// TestDeployLagStatusesReadsAreBounded pins the batching: four services cost
// the same three statements a single service does (the service list, one page
// round over every prefix, one count for every boundary).
func TestDeployLagStatusesReadsAreBounded(t *testing.T) {
	s, counter := mysqlCountingStore(t)
	ctx := t.Context()
	var svcs []DeployService
	for i, name := range []string{"alpha", "beta", "gamma", "delta"} {
		svc := DeployService{Name: name, Repo: "org/" + name, RecordPrefixes: []string{"deploy/" + name + "/"}, Active: true}
		if _, err := s.PutDeployService(ctx, svc); err != nil {
			t.Fatal(err)
		}
		seedDeployRecord(t, s, name, "success", time.Date(2026, 11, 1+i, 0, 0, 0, 0, time.UTC))
		svcs = append(svcs, svc)
	}
	counter.Reset()
	statuses, err := s.DeployLagStatuses(ctx, svcs)
	if err != nil {
		t.Fatal(err)
	}
	for _, svc := range svcs {
		if st, ok := statuses[svc.Name]; !ok || !st.HasDeployed || st.DeployedAt == nil {
			t.Fatalf("statuses[%s] = %+v, want a deployed boundary", svc.Name, st)
		}
	}
	if got := mysqlReadStatements(counter); len(got) != 3 {
		for _, st := range counter.StatementsMatching("") {
			t.Logf("statement %.160q args=%v", st.SQL, st.Args)
		}
		t.Fatalf("DeployLagStatuses issued %d statements for %d services, want 3", len(got), len(svcs))
	}
}

// TestListDeployRecordsByPrefixReadsOnce pins the one-statement read and the
// page it reports: newest key first, and More when the prefix holds more than
// were asked for.
func TestListDeployRecordsByPrefixReadsOnce(t *testing.T) {
	s, counter := mysqlCountingStore(t)
	ctx := t.Context()
	for _, doc := range []struct{ key, service string }{
		{"deploy/a/20261101T000000Z", "a"},
		{"deploy/a/20261102T000000Z", "a"},
		{"deploy/a/20261103T000000Z", "a"},
		{"deploy/b/20261101T000000Z", "b"},
		{"deploy/c/20261101T000000Z", "c"},
	} {
		putDeploy(t, s, doc.key, doc.service, "success", nil)
	}
	counter.Reset()
	pages, err := s.ListDeployRecordsByPrefix(ctx, []string{"deploy/a/", "deploy/b/", "deploy/c/"}, 2)
	if err != nil {
		t.Fatal(err)
	}
	if n := counter.QueryCount(); n != 1 {
		t.Fatalf("ListDeployRecordsByPrefix issued %d queries for 3 prefixes, want 1", n)
	}
	page := pages["deploy/a/"]
	if !page.More || len(page.Records) != 2 || page.Records[0].Key != "deploy/a/20261103T000000Z" {
		t.Fatalf("deploy/a/ page = %+v (more=%v), want the two newest keys and more", page.Records, page.More)
	}
	if other := pages["deploy/b/"]; other.More || len(other.Records) != 1 {
		t.Fatalf("deploy/b/ page = %+v (more=%v), want one record and no more", other.Records, other.More)
	}
}
