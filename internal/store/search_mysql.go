package store

import (
	"context"
	"errors"
	"fmt"
	"math"
	"strconv"
	"strings"
	"time"

	"github.com/go-sql-driver/mysql"
)

// Search on MySQL (hk 5912, hk 12354). PostgreSQL answers with full-text
// matching (to_tsvector / plainto_tsquery) OR ILIKE. The MySQL schema has no
// FULLTEXT index on these tables (the ngram index is B8 work), so MySQL matches
// with LIKE.
//
// Words (searchWords): the query is split at white space and a text matches when
// it holds every word, in any order, without regard to case. A query of more
// than searchMaxWords words is matched as one phrase. All words must be in one
// field: a task's title, its body or one comment, each as written or in its
// Korean translation; for a document, its key and body together.
//
// Documents are read newest first by id, in primary-key ranges (scanDocsMySQL),
// so a search over a large table answers with what it has read when the time is
// up. The bodies of automatic review prompts are not searched.
//
// Snippets: ts_headline has no MySQL equivalent, so a snippet is 160
// characters starting 40 characters before the first query word found in the
// text, or the first 160 characters when no word is in it.
//
// Matching is case-insensitive through LOWER on both sides, because the MySQL
// collation (utf8mb4_0900_bin) is case-sensitive. `key` is reserved in MySQL, so
// it is backtick-quoted, and the result key is item_key, as the ctx port does.
//
// LIKE wildcards: every LIKE predicate here names one escape character, `!`, in
// an ESCAPE clause, and mysqlContainsPattern escapes `!`, `%` and `_` with it.
// MySQL's implicit escape is a backslash, and the backslash a query carries is
// also sql_mode-dependent (NO_BACKSLASH_ESCAPES), so no backslash is used here
// and the match does not depend on sql_mode.

// searchMarkKey marks a context as a MySQL search's: every statement sent under
// it carries the hint (searchHinted). Search and SearchCtx set it on MySQL. The
// contexts a search derives inherit it, such as the task-link read, which runs
// after the search deadline under its own timeout.
type searchMarkKey struct{}

// mysqlQueryTimeout is the error the server returns when MAX_EXECUTION_TIME
// ends a statement (ER_QUERY_TIMEOUT, 3024).
const mysqlQueryTimeout = 3024

// searchContext is the context one search runs under, with its deadline timeout
// from now. On MySQL it is marked, so its statements get the hint.
func (s *Store) searchContext(ctx context.Context, timeout time.Duration) (context.Context, context.CancelFunc) {
	sctx, cancel := context.WithTimeout(ctx, timeout)
	if s.dialect == mysqlDialect {
		sctx = context.WithValue(sctx, searchMarkKey{}, true)
	}
	return sctx, cancel
}

// searchDeadlineExceeded reports whether a search ended at its deadline: its
// context's deadline passed, or the server ended a statement with the hint. Both
// count, whichever notices the deadline first.
func searchDeadlineExceeded(sctx context.Context, err error) bool {
	var my *mysql.MySQLError
	return errors.Is(sctx.Err(), context.DeadlineExceeded) ||
		(errors.As(err, &my) && my.Number == mysqlQueryTimeout)
}

// isSearchContext reports whether statements sent under ctx are MySQL search
// statements.
func isSearchContext(ctx context.Context) bool {
	return ctx.Value(searchMarkKey{}) != nil
}

// searchHinted gives a SELECT sent under a marked context the optimizer hint
// MAX_EXECUTION_TIME(n). n is the time left to the deadline of ctx, the context
// the statement runs under, in whole milliseconds, rounded up and at least 1,
// since 0 would mean no limit. The hint goes after the first SELECT: the manual
// places it there for statements with UNION or subqueries, and every search
// statement begins with "SELECT ". Nothing else is changed.
func searchHinted(ctx context.Context, sql string) string {
	at, ok := ctx.Deadline()
	if !ok || !isSearchContext(ctx) || !strings.HasPrefix(sql, "SELECT ") {
		return sql
	}
	ms := max(int64((time.Until(at)+time.Millisecond-1)/time.Millisecond), 1)
	return "SELECT /*+ MAX_EXECUTION_TIME(" + strconv.FormatInt(ms, 10) + ") */ " + sql[len("SELECT "):]
}

// mysqlLikeEscape is the escape character named by every LIKE predicate of the
// search statements (`ESCAPE '!'` in the SQL text).
const mysqlLikeEscape = "!"

// mysqlLikeEscaper escapes the escape character itself and the two LIKE
// wildcards, so the query matches as literal text.
var mysqlLikeEscaper = strings.NewReplacer("!", "!!", "%", "!%", "_", "!_")

// mysqlContainsPattern is the LIKE pattern that matches q anywhere in the text.
func mysqlContainsPattern(q string) string {
	return "%" + mysqlLikeEscaper.Replace(q) + "%"
}

// searchMaxWords is the longest query MySQL matches word by word.
const searchMaxWords = 8

// searchWords is the words a MySQL search looks for: the query split at white
// space, or the whole query as one phrase when it has more than searchMaxWords.
func searchWords(q string) []string {
	words := strings.Fields(q)
	if len(words) == 0 || len(words) > searchMaxWords {
		return []string{q}
	}
	return words
}

// mysqlHoldsAll is the predicate "expr holds every word", with its arguments.
func mysqlHoldsAll(expr string, words []string) (string, []any) {
	conds := make([]string, len(words))
	args := make([]any, len(words))
	for i, w := range words {
		conds[i] = "LOWER(" + expr + ") LIKE LOWER(?) ESCAPE '!'"
		args[i] = mysqlContainsPattern(w)
	}
	return "(" + strings.Join(conds, " AND ") + ")", args
}

// mysqlSnippet is the snippet of expr around the first of words that it holds,
// with its arguments.
func mysqlSnippet(expr string, words []string) (string, []any) {
	sql := "CASE "
	args := make([]any, 0, 2*len(words))
	for _, w := range words {
		sql += "WHEN LOCATE(LOWER(?), LOWER(" + expr + ")) > 0 " +
			"THEN SUBSTRING(" + expr + ", GREATEST(1, LOCATE(LOWER(?), LOWER(" + expr + ")) - 40), 160) "
		args = append(args, w, w)
	}
	return sql + "ELSE LEFT(" + expr + ", 160) END", args
}

// docExactMySQL is the documents row for a numeric id query. Its arguments are
// the id, then the session twice; ExactNumericHit uses the same statement.
const docExactMySQL = "SELECT `key`,session,kind,LEFT(body,160),created_at FROM documents WHERE id=? AND (?='' OR session=?)"

// docReviewPromptMySQL is true for the prompts of automatic reviews (keys
// briefs/mwr-* and review/mwr-*). They are a large part of all document text, so
// only their keys are searched.
const docReviewPromptMySQL = "LEFT(d.`key`, 11) IN ('briefs/mwr-', 'review/mwr-')"

// docsRangeMySQL finds the lower bound of one scan range: the id of the
// OFFSET-th document below the last range. Its arguments are that bound and the
// range's row count minus one.
const docsRangeMySQL = "SELECT id FROM documents FORCE INDEX (PRIMARY) WHERE id < ? ORDER BY id DESC LIMIT 1 OFFSET ?"

// docsSearchMySQL is the documents part of scope "all" and "docs" on MySQL over
// one id range [from, below), newest first, in the column order of the
// PostgreSQL statement. limit is the rows still wanted.
func docsSearchMySQL(q, session string, from, below int64, limit int) (string, []any) {
	words := searchWords(q)
	snippet, args := mysqlSnippet("d.body", words)
	match, matchArgs := mysqlHoldsAll("CASE WHEN "+docReviewPromptMySQL+" THEN d.`key` ELSE CONCAT(d.`key`, ' ', d.body) END", words)
	sql := "SELECT 'docs' scope, d.`key` item_key, d.session, d.kind, d.`key` title, " +
		"CASE WHEN " + docReviewPromptMySQL + " THEN LEFT(d.body, 160) ELSE " + snippet + " END snippet, " +
		"CAST('{}' AS JSON) refs, d.created_at " +
		"FROM documents d FORCE INDEX (PRIMARY) " +
		"WHERE d.id >= ? AND d.id < ? AND (? = '' OR d.session = ?) AND " + match + " " +
		"ORDER BY d.id DESC LIMIT ?"
	args = append(args, from, below, session, session)
	args = append(args, matchArgs...)
	return sql, append(args, limit)
}

// The rows of one scan range. The first range is small, so a common word answers
// at once; each next one doubles up to the largest, which keeps both the round
// trips and the work lost to a deadline small.
const (
	docsScanFirstRows = 500
	docsScanMaxRows   = 4000
)

// docsScanProbe lets a test fix the range size and act after a range that is not
// the last. Production code never puts one on the context.
type docsScanProbe struct {
	rows       int
	afterRange func(context.Context)
}

type docsScanProbeKey struct{}

// scanDocsMySQL reads documents newest first by id until it has fetch hits or
// has read them all. The hits read before an error are returned with it, so a
// deadline keeps them.
func (s *Store) scanDocsMySQL(ctx context.Context, q, session string, fetch int) ([]SearchResult, error) {
	size, largest := docsScanFirstRows, docsScanMaxRows
	probe, _ := ctx.Value(docsScanProbeKey{}).(docsScanProbe)
	if probe.rows > 0 {
		size, largest = probe.rows, probe.rows
	}
	out := []SearchResult{}
	for below := int64(math.MaxInt64); ; size = min(2*size, largest) {
		var from int64
		args := []any{below, size - 1}
		if capture, ok := ctx.Value(searchCaptureKey{}).(searchCapture); ok {
			capture(docsRangeMySQL, args)
		}
		switch err := s.db().QueryRow(ctx, docsRangeMySQL, args...).Scan(&from); {
		case errors.Is(err, ErrNoRows):
			from = 0 // fewer rows than one range are left
		case err != nil:
			return out, fmt.Errorf("search docs range: %w", err)
		}
		sql, args := docsSearchMySQL(q, session, from, below, fetch-len(out))
		hits, err := s.queryDocHits(ctx, sql, args)
		out = append(out, hits...)
		if err != nil || len(out) >= fetch || from == 0 {
			return out, err
		}
		below = from
		if probe.afterRange != nil {
			probe.afterRange(ctx)
		}
	}
}

// tasksExactMySQL is the tasks row for a numeric id query: the id, then the lane
// twice (the lane filter is skipped when it is empty).
const tasksExactMySQL = "SELECT CAST(t.id AS CHAR),t.lane,t.kind,t.title," + taskRefsExprMySQL + ",t.created_at FROM tasks t WHERE t.id=? AND (?='' OR t.lane=?)"

// tasksProbeCommentsMySQL reports whether task_comments exists; the PostgreSQL
// twin is to_regclass('task_comments').
const tasksProbeCommentsMySQL = "SELECT EXISTS (SELECT 1 FROM information_schema.tables WHERE table_schema = DATABASE() AND table_name = 'task_comments')"

// tasksSearchMySQL is scope "tasks" on MySQL: the title, the body and the
// comment bodies, each as written or translated, one row per task with the
// lowest match rank and then the newest created_at, as PostgreSQL's DISTINCT ON
// keeps. The window functions pick that row before the LIMIT, so a
// comment-heavy task cannot fill the page. fetch is the page size plus one.
func tasksSearchMySQL(q, lane string, fetch int, comments bool) (string, []any) {
	words := searchWords(q)
	// translated is what the translation of one field holds every word of.
	translated, translatedArgs := mysqlHoldsAll("tr.text", words)
	translatedSnippet, translatedSnippetArgs := mysqlSnippet("tr.text", words)

	// titleMatch: the task title, or its Korean translation, holds the words.
	title, titleArgs := mysqlHoldsAll("t.title", words)
	titleTranslation := "FROM translations tr WHERE tr.entity='task' AND tr.entity_id=CAST(t.id AS CHAR) AND tr.field='title' AND tr.lang='ko' AND tr.source_sha256=SHA2(t.title,256) AND " + translated
	titleMatch := "(" + title + " OR EXISTS (SELECT 1 " + titleTranslation + "))"
	titleMatchArgs := append(append([]any{}, titleArgs...), translatedArgs...)
	titleSnippet, titleSnippetArgs := mysqlSnippet("t.title", words)

	parts := []string{
		"SELECT 'tasks' scope, CAST(t.id AS CHAR) item_key, t.lane session, t.kind, t.title, " +
			"COALESCE((SELECT " + translatedSnippet + " " + titleTranslation + "), " + titleSnippet + ") snippet, " +
			taskRefsExprMySQL + " refs, t.created_at, 0 match_rank FROM tasks t WHERE (? = '' OR t.lane = ?) AND " + titleMatch,
	}
	var args []any
	args = append(args, translatedSnippetArgs...)
	args = append(args, translatedArgs...)
	args = append(args, titleSnippetArgs...)
	args = append(args, lane, lane)
	args = append(args, titleMatchArgs...)

	// The body arm reads the document body_doc names, and its translation. It
	// ranks below a title hit. STRAIGHT_JOIN keeps tasks the driving table, so
	// each document is one lookup by key and documents is never scanned.
	body, bodyArgs := mysqlHoldsAll("d.body", words)
	bodySnippet, bodySnippetArgs := mysqlSnippet("d.body", words)
	parts = append(parts,
		"SELECT 'tasks' scope, CAST(t.id AS CHAR) item_key, t.lane session, t.kind, t.title, "+
			"CASE WHEN "+translated+" THEN "+translatedSnippet+" ELSE "+bodySnippet+" END snippet, "+
			taskRefsExprMySQL+" refs, t.created_at, 1 match_rank "+
			"FROM tasks t STRAIGHT_JOIN documents d ON d.`key` = SUBSTRING_INDEX(t.body_doc, '#', 1) "+
			"LEFT JOIN translations tr ON tr.entity='task' AND tr.entity_id=CAST(t.id AS CHAR) AND tr.field='body' AND tr.lang='ko' "+
			"AND tr.source_sha256=SHA2(d.body,256) "+
			"WHERE (? = '' OR t.lane = ?) AND ("+body+" OR "+translated+") AND NOT "+titleMatch)
	args = append(args, translatedArgs...)
	args = append(args, translatedSnippetArgs...)
	args = append(args, bodySnippetArgs...)
	args = append(args, lane, lane)
	args = append(args, bodyArgs...)
	args = append(args, translatedArgs...)
	args = append(args, titleMatchArgs...)

	if comments {
		// The comment arm keeps the newest matching comment of each task. The
		// window runs after the WHERE, as PostgreSQL's DISTINCT ON does.
		comment, commentArgs := mysqlHoldsAll("c.body", words)
		commentSnippet, commentSnippetArgs := mysqlSnippet("c.body", words)
		commentTranslation := "FROM translations tr WHERE tr.entity='task_comment' AND tr.entity_id=CAST(c.id AS CHAR) AND tr.field='body' AND tr.lang='ko' AND tr.source_sha256=SHA2(c.body,256) AND " + translated
		parts = append(parts,
			"SELECT 'tasks' scope, item_key, session, kind, title, snippet, refs, created_at, 2 match_rank FROM ("+
				"SELECT CAST(t.id AS CHAR) item_key, t.lane session, t.kind, t.title, "+
				"COALESCE((SELECT "+translatedSnippet+" "+commentTranslation+"), "+commentSnippet+") snippet, "+
				taskRefsExprMySQL+" refs, t.created_at, "+
				"ROW_NUMBER() OVER (PARTITION BY t.id ORDER BY c.created_at DESC, c.id DESC) rn "+
				"FROM task_comments c JOIN tasks t ON t.id = c.task_id "+
				"WHERE (? = '' OR t.lane = ?) AND ("+comment+" OR EXISTS (SELECT 1 "+commentTranslation+")) AND NOT "+titleMatch+
				") cm WHERE cm.rn = 1")
		args = append(args, translatedSnippetArgs...)
		args = append(args, translatedArgs...)
		args = append(args, commentSnippetArgs...)
		args = append(args, lane, lane)
		args = append(args, commentArgs...)
		args = append(args, translatedArgs...)
		args = append(args, titleMatchArgs...)
	}

	sql := "SELECT scope, item_key, session, kind, title, snippet, refs, created_at FROM (" +
		"SELECT u.*, ROW_NUMBER() OVER (PARTITION BY u.item_key ORDER BY u.match_rank, u.created_at DESC) rn " +
		"FROM (" + strings.Join(parts, " UNION ALL ") + ") u) r " +
		"WHERE r.rn = 1 ORDER BY r.match_rank, r.created_at DESC, r.item_key DESC LIMIT ?"
	return sql, append(args, fetch)
}
