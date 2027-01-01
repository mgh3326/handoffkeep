package store

import (
	"context"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

// searchTestStore returns a Store migrated inside a fresh throwaway schema so
// task-search tests never observe rows seeded by other suites sharing the test
// database.
func searchTestStore(t *testing.T) (*Store, *pgxpool.Pool) {
	s := schemaStore(t, "search_tasks")
	return s, s.pool
}

func seedTaskRow(t *testing.T, pool *pgxpool.Pool, lane, title, state string) int64 {
	t.Helper()
	var id int64
	err := pool.QueryRow(context.Background(), `INSERT INTO tasks(lane,title,kind,state,created_by,created_at,updated_at,last_activity_at) VALUES($1,$2,'implement',$3,'search-test',now(),now(),now()) RETURNING id`, lane, title, state).Scan(&id)
	if err != nil {
		t.Fatal(err)
	}
	return id
}

// docsSeedTaskRow is seedTaskRow on MySQL.
func docsSeedTaskRow(t *testing.T, s *Store, lane, title, state string) int64 {
	t.Helper()
	return mysqlSetupInsert(t, s, `INSERT INTO tasks(lane,title,kind,state,created_by,created_at,updated_at,last_activity_at) VALUES(?,?,'implement',?,'search-test',NOW(6),NOW(6),NOW(6))`, lane, title, state)
}

// openMySQLStoreWithSQLMode opens a second pool on the migrated database at url
// with sql_mode set on every connection, and checks the session really has it.
// Search reads the same tables through either store.
func openMySQLStoreWithSQLMode(t *testing.T, url, mode string) *Store {
	t.Helper()
	ctx := t.Context()
	db, err := openMySQLPool(ctx, url, map[string]string{"sql_mode": "'" + mode + "'"})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { db.Close() })
	var got string
	if err := db.QueryRowContext(ctx, "SELECT @@SESSION.sql_mode").Scan(&got); err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(got, mode) {
		t.Fatalf("session sql_mode=%q, want %s", got, mode)
	}
	return &Store{mysqlPool: db, dialect: mysqlDialect, queries: sqlQuerier{db}}
}

// assertTaskHits checks that scope "tasks" returned exactly the wanted task ids.
func assertTaskHits(t *testing.T, label string, hits []SearchResult, want ...int64) {
	t.Helper()
	got := map[string]bool{}
	for _, h := range hits {
		if h.Scope == "tasks" {
			got[h.Key] = true
		}
	}
	if len(got) != len(want) {
		t.Fatalf("%s: hits=%+v, want %d task(s) %v", label, hits, len(want), want)
	}
	for _, id := range want {
		if key := strconv.FormatInt(id, 10); !got[key] {
			t.Fatalf("%s: hits=%+v, missing task %s", label, hits, key)
		}
	}
}

func resultKeys(xs []SearchResult) []string {
	out := []string{}
	for _, x := range xs {
		out = append(out, x.Key)
	}
	return out
}

func TestSearchTasksExactIDLeads(t *testing.T) {
	s := mysqlSchemaStore(t)
	ctx := context.Background()
	b := docsSeedTaskRow(t, s, "lane-a", "unrelated beta work", "backlog")
	// A task whose title contains the other's id digits must never outrank the
	// exact id match (mutant A-7a).
	a := docsSeedTaskRow(t, s, "lane-a", fmt.Sprintf("follow-up on #%d regression", b), "backlog")
	for _, q := range []string{"#" + strconv.FormatInt(b, 10), strconv.FormatInt(b, 10)} {
		xs, err := s.Search(ctx, q, "tasks", "", 10)
		if err != nil {
			t.Fatal(err)
		}
		if len(xs) == 0 || xs[0].Key != strconv.FormatInt(b, 10) {
			t.Fatalf("q=%s first=%+v", q, resultKeys(xs))
		}
		pos := -1
		for i, x := range xs {
			if x.Key == strconv.FormatInt(a, 10) {
				pos = i
			}
		}
		if pos <= 0 {
			t.Fatalf("q=%s title-hit position=%d keys=%v", q, pos, resultKeys(xs))
		}
	}
	xs, err := s.Search(ctx, "#999999999", "tasks", "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(xs) != 0 {
		t.Fatalf("missing id must be empty, got %v", resultKeys(xs))
	}
	xs, err = s.Search(ctx, "99999999999999999999999", "tasks", "", 10)
	if err != nil || len(xs) != 0 {
		t.Fatalf("oversized numeric q: xs=%v err=%v", resultKeys(xs), err)
	}
}

func TestSearchTasksCapAndTruncated(t *testing.T) {
	s := mysqlSchemaStore(t)
	ctx := context.Background()
	for i := 0; i < 7; i++ {
		docsSeedTaskRow(t, s, "lane-a", fmt.Sprintf("capprobe target %d", i), "backlog")
	}
	xs, err := s.Search(ctx, "capprobe", "tasks", "", 5)
	if err != nil {
		t.Fatal(err)
	}
	if len(xs) != 5 {
		t.Fatalf("limit=5 got %d", len(xs))
	}
	for _, x := range xs {
		if !x.Truncated {
			t.Fatal("truncated page must mark every row")
		}
	}
	xs, err = s.Search(ctx, "capprobe", "tasks", "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(xs) != 7 {
		t.Fatalf("limit=10 got %d", len(xs))
	}
	for _, x := range xs {
		if x.Truncated {
			t.Fatal("complete page must not claim truncation")
		}
	}
	// Default page is 20 and the hard cap is 50.
	for i := 0; i < 55; i++ {
		docsSeedTaskRow(t, s, "lane-a", fmt.Sprintf("capfill target %d", i), "backlog")
	}
	xs, err = s.Search(ctx, "capfill", "tasks", "", 0)
	if err != nil {
		t.Fatal(err)
	}
	if len(xs) != 20 {
		t.Fatalf("default limit got %d", len(xs))
	}
	xs, err = s.Search(ctx, "capfill", "tasks", "", 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(xs) != 50 || !xs[0].Truncated {
		t.Fatalf("cap 50 got %d truncated=%v", len(xs), xs[0].Truncated)
	}
}

func TestSearchTasksIncludesClosedStates(t *testing.T) {
	s := mysqlSchemaStore(t)
	m := docsSeedTaskRow(t, s, "lane-a", "closedprobe merged work", "merged")
	d := docsSeedTaskRow(t, s, "lane-a", "closedprobe dropped work", "dropped")
	docsSeedTaskRow(t, s, "lane-a", "closedprobe open work", "backlog")
	xs, err := s.Search(context.Background(), "closedprobe", "tasks", "", 10)
	if err != nil {
		t.Fatal(err)
	}
	keys := resultKeys(xs)
	for _, want := range []int64{m, d} {
		found := false
		for _, k := range keys {
			if k == strconv.FormatInt(want, 10) {
				found = true
			}
		}
		if !found {
			t.Fatalf("closed task %d missing from %v", want, keys)
		}
	}
	if len(xs) != 3 {
		t.Fatalf("want 3 got %v", keys)
	}
}

func TestSearchTasksKoreanQueries(t *testing.T) {
	s := mysqlSchemaStore(t)
	deploy := docsSeedTaskRow(t, s, "lane-a", "배포 대기 보류 작업", "backlog")
	install := docsSeedTaskRow(t, s, "lane-a", "설치 절차 점검", "backlog")
	for q, want := range map[string]int64{"배포 대기": deploy, "설치": install, "배포 대": deploy} {
		xs, err := s.Search(context.Background(), q, "tasks", "", 10)
		if err != nil {
			t.Fatal(err)
		}
		if len(xs) == 0 || xs[0].Key != strconv.FormatInt(want, 10) {
			t.Fatalf("q=%q keys=%v", q, resultKeys(xs))
		}
	}
}

// TestSearchTasksWildcardLiteral covers the escape of the MySQL search
// statements. Each query is matched in task titles, in their Korean translations and in comments and comment translations,
// once under the default sql_mode and once with NO_BACKSLASH_ESCAPES on every
// connection. The decoy rows differ from the query only where a wildcard or an
// escape would match them, so a leaked wildcard or a doubled backslash shows.
// Queries with quotes or a statement in them are only text, and a query over the
// size limit is refused.
func TestSearchTasksWildcardLiteral(t *testing.T) {
	ctx := t.Context()
	s, url := mysqlSchemaStoreAt(t)
	noBackslash := openMySQLStoreWithSQLMode(t, url, "NO_BACKSLASH_ESCAPES")

	n := strconv.FormatInt(time.Now().UnixNano(), 10)
	lane := "srch-lit-" + n
	newTask := func(title string) int64 {
		t.Helper()
		task, err := s.CreateTask(ctx, Task{Lane: lane, Title: title, Kind: "implement", CreatedBy: "test", Project: projectPtr(testProjectName)})
		if err != nil {
			t.Fatal(err)
		}
		return task.ID
	}
	translate := func(entity, entityID, field, original, text string) {
		t.Helper()
		if err := s.PutTranslation(ctx, Translation{Entity: entity, EntityID: entityID, Field: field, Lang: "ko", SourceSHA256: SourceSHA256(original), Text: text, Translator: "test"}); err != nil {
			t.Fatal(err)
		}
	}
	comment := func(taskID int64, body string) TaskComment {
		t.Helper()
		c, err := s.CreateTaskComment(ctx, taskID, "test", body)
		if err != nil {
			t.Fatal(err)
		}
		return c
	}

	// Titles: an underscore, a percent sign and a backslash, each beside a decoy
	// that only a wildcard or a doubled backslash would match.
	underTitle := "under_score task " + n
	newTask("underXscore task " + n)
	under := newTask(underTitle)
	pct := newTask("100% rollout plan " + n)
	newTask("1000 rollout plan " + n)
	slash := newTask(`a\b path ` + n)
	newTask("axb path " + n)
	newTask("plain ordinary work " + n)

	// Korean translations of titles: the query matches the translated text.
	pctTranslated := newTask("translated pct one " + n)
	translate("task", strconv.FormatInt(pctTranslated, 10), "title", "translated pct one "+n, "번역 100% 계획 "+n)
	translate("task", strconv.FormatInt(newTask("translated pct two "+n), 10), "title", "translated pct two "+n, "번역 1000 계획 "+n)

	// Comments: the task matches through its comment, and through the comment's
	// Korean translation.
	host := newTask("comment host " + n)
	comment(host, "comment under_score note "+n)
	comment(newTask("comment decoy "+n), "comment underXscore note "+n)
	slashHost := newTask("comment slash host " + n)
	c := comment(slashHost, "placeholder comment "+n)
	translate("task_comment", strconv.FormatInt(c.ID, 10), "body", "placeholder comment "+n, `번역 a\b 주석 `+n)

	for _, mode := range []struct {
		name string
		s    *Store
	}{{"default sql_mode", s}, {"NO_BACKSLASH_ESCAPES", noBackslash}} {
		t.Run(mode.name, func(t *testing.T) {
			// With no lane filter and with one: the database holds this test's
			// tasks only, so both return the same tasks.
			filter := ""
			search := func(q string) []SearchResult {
				t.Helper()
				hits, err := mode.s.Search(ctx, q, "tasks", filter, 20)
				if err != nil {
					t.Fatalf("search %q lane=%q: %v", q, filter, err)
				}
				return hits
			}
			for _, filter = range []string{"", lane} {
				// "_" is a literal underscore: the title and the comment that hold it,
				// not the decoys with an X where it stands.
				assertTaskHits(t, "_", search("_"), under, host)
				assertTaskHits(t, "under_score", search("under_score"), under, host)
				// "%" is a literal percent sign: the title and its translation.
				assertTaskHits(t, "%", search("%"), pct, pctTranslated)
				assertTaskHits(t, "100%", search("100%"), pct, pctTranslated)
				// A backslash is a literal character, in titles and in translations.
				assertTaskHits(t, `a\b`, search(`a\b`), slash, slashHost)
				for _, q := range []string{"'", "''; DROP TABLE tasks;--", "\"", `a\\b`} {
					search(q)
				}
			}
			if _, err := mode.s.Search(ctx, strings.Repeat("x", 513), "tasks", "", 10); err == nil {
				t.Fatal("oversized query must be rejected")
			}
		})
	}
}

func TestSearchTasksCommentsOptional(t *testing.T) {
	s := mysqlSchemaStore(t)
	ctx := context.Background()
	hit := docsSeedTaskRow(t, s, "lane-a", "commentprobe in title", "backlog")
	other := docsSeedTaskRow(t, s, "lane-a", "unrelated title here", "backlog")
	// Table absent (pre-#537 schema): search must still succeed. Move it aside
	// so the test stays valid on a migrated database that has it.
	mysqlSetupExec(t, s, `RENAME TABLE task_comments TO task_comments_aside`)
	xs, err := s.Search(ctx, "commentprobe", "tasks", "", 10)
	if err != nil || len(xs) != 1 {
		t.Fatalf("absent task_comments: xs=%v err=%v", resultKeys(xs), err)
	}
	mysqlSetupExec(t, s, `RENAME TABLE task_comments_aside TO task_comments`)
	mysqlSetupExec(t, s, `INSERT INTO task_comments(task_id,body,author,created_at) VALUES(?,'코멘트 본문 고유키워드','tester',NOW(6))`, other)
	// Comment-body hit surfaces the owning task.
	xs, err = s.Search(ctx, "고유키워드", "tasks", "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(xs) != 1 || xs[0].Key != strconv.FormatInt(other, 10) {
		t.Fatalf("comment match keys=%v", resultKeys(xs))
	}
	// A task matching title and comment yields one row.
	mysqlSetupExec(t, s, `INSERT INTO task_comments(task_id,body,author,created_at) VALUES(?,'commentprobe in body','tester',NOW(6))`, hit)
	xs, err = s.Search(ctx, "commentprobe", "tasks", "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(xs) != 1 {
		t.Fatalf("duplicate task rows: %v", resultKeys(xs))
	}
}

// A task with many matching comments must not consume the fetch window:
// without per-task dedupe in SQL the LIMIT+1 rows are spent on one task and
// the page reports "complete" while other tasks went unfetched.
func TestSearchTasksCommentDedupeKeepsPage(t *testing.T) {
	s := mysqlSchemaStore(t)
	ctx := context.Background()
	for i := 0; i < 25; i++ {
		id := docsSeedTaskRow(t, s, "lane-a", fmt.Sprintf("commented task %d", i), "backlog")
		mysqlSetupExec(t, s, `INSERT INTO task_comments(task_id,body,author,created_at) VALUES(?,'starvekw body','t',NOW(6))`, id)
	}
	// Created last so its comment rows lead the match_rank=1 ordering.
	heavy := docsSeedTaskRow(t, s, "lane-a", "heavy comments task", "backlog")
	for i := 0; i < 30; i++ {
		mysqlSetupExec(t, s, `INSERT INTO task_comments(task_id,body,author,created_at) VALUES(?,'starvekw body','t',NOW(6))`, heavy)
	}
	xs, err := s.Search(ctx, "starvekw", "tasks", "", 20)
	if err != nil {
		t.Fatal(err)
	}
	if len(xs) != 20 || !xs[0].Truncated {
		t.Fatalf("want 20 truncated rows, got %d truncated=%v", len(xs), len(xs) > 0 && xs[0].Truncated)
	}
	seen := map[string]int{}
	for _, k := range resultKeys(xs) {
		seen[k]++
	}
	for k, n := range seen {
		if n > 1 {
			t.Fatalf("duplicate key %s in %v", k, resultKeys(xs))
		}
	}
}

func TestSearchTasksLaneFilterAndOtherScopes(t *testing.T) {
	s := mysqlSchemaStore(t)
	ctx := context.Background()
	a := docsSeedTaskRow(t, s, "lane-a", "laneprobe alpha", "backlog")
	docsSeedTaskRow(t, s, "lane-b", "laneprobe beta", "backlog")
	xs, err := s.Search(ctx, "laneprobe", "tasks", "lane-a", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(xs) != 1 || xs[0].Key != strconv.FormatInt(a, 10) {
		t.Fatalf("lane filter keys=%v", resultKeys(xs))
	}
	// scope "all" holds tasks and documents in turn; the other scopes keep theirs.
	if _, _, err = s.PutDocument(ctx, Document{Key: "k/laneprobe", Kind: "note", Body: "laneprobe body", CreatedBy: "t"}); err != nil {
		t.Fatal(err)
	}
	xs, err = s.Search(ctx, "laneprobe", "all", "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(xs) != 3 || xs[0].Scope != "tasks" || xs[1].Scope != "docs" || xs[2].Scope != "tasks" {
		t.Fatalf("scope=all want task, doc, task got %+v", xs)
	}
	xs, err = s.Search(ctx, "laneprobe", "docs", "", 10)
	if err != nil || len(xs) != 1 || xs[0].Scope != "docs" {
		t.Fatalf("docs scope=%v", xs)
	}
}

func TestSearchDocsLinkBodyDoc(t *testing.T) {
	s := mysqlSchemaStore(t)
	ctx := context.Background()
	if _, _, err := s.PutDocument(ctx, Document{Key: "k/bodydoc", Kind: "note", Body: "docprobe body", CreatedBy: "t"}); err != nil {
		t.Fatal(err)
	}
	// With no task pointing at the document the docs result carries no link.
	unrelated := docsSeedTaskRow(t, s, "lane-a", "no body doc", "backlog")
	xs, err := s.Search(ctx, "docprobe", "docs", "", 10)
	if err != nil || len(xs) != 1 {
		t.Fatalf("docs xs=%v err=%v", xs, err)
	}
	if len(xs[0].Refs["tasks"]) != 0 {
		t.Fatalf("unexpected task link without body_doc: %+v", xs[0].Refs)
	}
	id := docsSeedTaskRow(t, s, "lane-a", "has body doc", "backlog")
	mysqlSetupExec(t, s, `UPDATE tasks SET body_doc='k/bodydoc' WHERE id=?`, id)
	// A transitional key#section pointer links to its key as well; a pointer
	// that only shares a prefix does not.
	section := docsSeedTaskRow(t, s, "lane-a", "has body doc section", "backlog")
	mysqlSetupExec(t, s, `UPDATE tasks SET body_doc='k/bodydoc#3-task' WHERE id=?`, section)
	mysqlSetupExec(t, s, `UPDATE tasks SET body_doc='k/bodydoc-other' WHERE id=?`, unrelated)
	xs, err = s.Search(ctx, "docprobe", "docs", "", 10)
	if err != nil || len(xs) != 1 {
		t.Fatalf("docs xs=%v err=%v", xs, err)
	}
	got := xs[0].Refs["tasks"]
	want := []string{strconv.FormatInt(id, 10), strconv.FormatInt(section, 10)}
	if len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("task link=%v want %v", got, want)
	}
}

// TestMigrateAddsTaskBodyDoc proves the production migrate creates
// tasks.body_doc (so docs search links tasks without any hand-applied DDL) and
// that a second migrate over the same schema stays idempotent.
func TestMigrateAddsTaskBodyDoc(t *testing.T) {
	s := mysqlSchemaStore(t)
	ctx := context.Background()
	var n int
	if err := s.db().QueryRow(ctx, `SELECT count(*) FROM information_schema.columns WHERE table_schema = DATABASE() AND table_name = 'tasks' AND column_name = 'body_doc' AND is_nullable = 'NO' AND data_type = 'longtext' AND column_default IS NOT NULL`).Scan(&n); err != nil || n != 1 {
		t.Fatalf("tasks.body_doc column count=%d err=%v", n, err)
	}
	if err := migrateMySQL(ctx, s.mysqlPool, mysqlMigrations); err != nil {
		t.Fatalf("second migrate: %v", err)
	}
	if _, _, err := s.PutDocument(ctx, Document{Key: "k/migrated", Kind: "note", Body: "migrateprobe body", CreatedBy: "t"}); err != nil {
		t.Fatal(err)
	}
	x, err := s.CreateTask(ctx, Task{Lane: "lane-a", Title: "migrated body", Kind: "implement", CreatedBy: "t", BodyDoc: "k/migrated", Project: projectPtr(testProjectName)})
	if err != nil {
		t.Fatal(err)
	}
	xs, err := s.Search(ctx, "migrateprobe", "docs", "", 10)
	if err != nil || len(xs) != 1 {
		t.Fatalf("docs xs=%v err=%v", xs, err)
	}
	if got := xs[0].Refs["tasks"]; len(got) != 1 || got[0] != strconv.FormatInt(x.ID, 10) {
		t.Fatalf("task link=%v want %d", got, x.ID)
	}
}

func TestSearchTasksRanksTranslatedBodyBelowTitle(t *testing.T) {
	s := mysqlSchemaStore(t)
	ctx := t.Context()
	titleID := docsSeedTaskRow(t, s, "translation-search", "Title result", "backlog")
	bodyID := docsSeedTaskRow(t, s, "translation-search", "Body result", "backlog")
	mysqlSetupExec(t, s, `INSERT INTO documents(`+"`key`"+`,kind,body,sha256,created_by,created_at,updated_at) VALUES('search/body','note','original body','hash','test',NOW(6),NOW(6))`)
	mysqlSetupExec(t, s, `UPDATE tasks SET body_doc='search/body#section' WHERE id=?`, bodyID)
	for _, x := range []struct {
		id                  int64
		field, text, source string
	}{{titleID, "title", "검색표적 제목", "Title result"}, {bodyID, "body", "본문 검색표적 내용", "original body"}} {
		if err := s.PutTranslation(ctx, Translation{Entity: "task", EntityID: strconv.FormatInt(x.id, 10), Field: x.field, Lang: "ko", SourceSHA256: SourceSHA256(x.source), Text: x.text, Translator: "test"}); err != nil {
			t.Fatal(err)
		}
	}
	results, err := s.Search(ctx, "검색표적", "tasks", "translation-search", 10)
	if err != nil || len(results) != 2 {
		t.Fatalf("results=%+v err=%v", results, err)
	}
	if results[0].Key != strconv.FormatInt(titleID, 10) || results[1].Key != strconv.FormatInt(bodyID, 10) || !strings.Contains(results[0].Snippet, "검색표적") || !strings.Contains(results[1].Snippet, "검색표적") {
		t.Fatalf("incorrect ranking or snippet: %+v", results)
	}
}

func TestSearchTasksExcludesStaleTranslations(t *testing.T) {
	s := mysqlSchemaStore(t)
	ctx := t.Context()
	id := docsSeedTaskRow(t, s, "stale-search", "Original title", "backlog")
	mysqlSetupExec(t, s, `INSERT INTO documents(`+"`key`"+`,kind,body,sha256,created_by,created_at,updated_at) VALUES('search/stale','note','Original body','hash','test',NOW(6),NOW(6))`)
	mysqlSetupExec(t, s, `UPDATE tasks SET body_doc='search/stale#section' WHERE id=?`, id)
	commentID := mysqlSetupInsert(t, s, `INSERT INTO task_comments(task_id,body,author,created_at) VALUES(?,'Original comment','test',NOW(6))`, id)
	for _, x := range []struct{ entity, entityID, field, original, text string }{
		{"task", strconv.FormatInt(id, 10), "title", "Original title", "제목표적"},
		{"task", strconv.FormatInt(id, 10), "body", "Original body", "본문표적"},
		{"task_comment", strconv.FormatInt(commentID, 10), "body", "Original comment", "댓글표적"},
	} {
		if err := s.PutTranslation(ctx, Translation{Entity: x.entity, EntityID: x.entityID, Field: x.field, Lang: "ko", SourceSHA256: SourceSHA256(x.original), Text: x.text, Translator: "test"}); err != nil {
			t.Fatal(err)
		}
		results, err := s.Search(ctx, x.text, "tasks", "stale-search", 10)
		if err != nil || len(results) != 1 || !strings.Contains(results[0].Snippet, x.text) {
			t.Fatalf("fresh %s: %+v %v", x.field, results, err)
		}
	}
	mysqlSetupExec(t, s, `UPDATE tasks SET title='Changed title' WHERE id=?`, id)
	mysqlSetupExec(t, s, `UPDATE documents SET body='Changed body' WHERE `+"`key`"+`='search/stale'`)
	mysqlSetupExec(t, s, `UPDATE translations SET source_sha256=? WHERE entity='task_comment' AND entity_id=?`, SourceSHA256("Different comment"), strconv.FormatInt(commentID, 10))
	for _, query := range []string{"제목표적", "본문표적", "댓글표적"} {
		results, err := s.Search(ctx, query, "tasks", "stale-search", 10)
		if err != nil || len(results) != 0 {
			t.Fatalf("stale %s: %+v %v", query, results, err)
		}
	}
}
