//go:build mysql

package store

import (
	"context"
	"database/sql"
	"errors"
	"slices"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/handoffkeep/internal/testdb"
)

// searchFixture writes the rows of one MySQL search test into one database.
type searchFixture struct {
	t    *testing.T
	s    *Store
	lane string
	n    string // makes every word and key of this test its own
}

func newSearchFixture(t *testing.T) searchFixture {
	t.Helper()
	s, err := Open(t.Context(), testdb.MySQLDatabase(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	n := strconv.FormatInt(time.Now().UnixNano()%1e9, 10)
	return searchFixture{t: t, s: s, lane: "words-" + n, n: n}
}

// word is a token no other row of the test holds by accident.
func (f searchFixture) word(name string) string { return name + f.n }

func (f searchFixture) task(title, bodyDoc string) string {
	f.t.Helper()
	task, err := f.s.CreateTask(f.t.Context(), Task{Lane: f.lane, Title: title, Kind: "implement", CreatedBy: "test", BodyDoc: bodyDoc, Project: projectPtr(testProjectName)})
	if err != nil {
		f.t.Fatal(err)
	}
	return strconv.FormatInt(task.ID, 10)
}

func (f searchFixture) comment(task, body string) {
	f.t.Helper()
	id, err := strconv.ParseInt(task, 10, 64)
	if err != nil {
		f.t.Fatal(err)
	}
	if _, err := f.s.CreateTaskComment(f.t.Context(), id, "test", body); err != nil {
		f.t.Fatal(err)
	}
}

func (f searchFixture) doc(key, body string) Document {
	f.t.Helper()
	doc, _, err := f.s.PutDocument(f.t.Context(), Document{Key: key, Kind: "note", Body: body, CreatedBy: "test"})
	if err != nil {
		f.t.Fatal(err)
	}
	return doc
}

func (f searchFixture) search(ctx context.Context, q, scope string, limit int) []SearchResult {
	f.t.Helper()
	hits, err := f.s.Search(ctx, q, scope, "", limit)
	if err != nil {
		f.t.Fatalf("search %q scope %s: %v", q, scope, err)
	}
	return hits
}

// hitKeys is the "scope:key" of each hit, in page order.
func hitKeys(hits []SearchResult) []string {
	out := []string{}
	for _, h := range hits {
		out = append(out, h.Scope+":"+h.Key)
	}
	return out
}

// wantHits checks that q finds exactly the wanted "scope:key" rows, in any order.
func (f searchFixture) wantHits(q, scope string, want ...string) []SearchResult {
	f.t.Helper()
	hits := f.search(f.t.Context(), q, scope, 20)
	got := hitKeys(hits)
	slices.Sort(got)
	slices.Sort(want)
	if !slices.Equal(got, want) {
		f.t.Errorf("search %q scope %s: got %v, want %v", q, scope, got, want)
	}
	return hits
}

// wantSnippets checks that every hit's snippet holds word.
func (f searchFixture) wantSnippets(hits []SearchResult, word string) {
	f.t.Helper()
	for _, h := range hits {
		if !strings.Contains(strings.ToLower(h.Snippet), strings.ToLower(word)) {
			f.t.Errorf("%s:%s: snippet %q lacks %q", h.Scope, h.Key, h.Snippet, word)
		}
	}
}

// TestMySQLSearchWords is hk 12354's rules for the words of a query.
func TestMySQLSearchWords(t *testing.T) {
	f := newSearchFixture(t)
	pad := strings.Repeat("filler ", 60)

	t.Run("reverse order", func(t *testing.T) {
		f := f
		f.t = t
		first, second := f.word("revfirst"), f.word("revsecond")
		q := second + " " + first
		text := pad + first + " between " + second
		titled := f.task(first+" between "+second, "")
		f.doc("words/rev-body-"+f.n, text)
		bodied := f.task(f.word("plainbody"), "words/rev-body-"+f.n+"#section")
		commented := f.task(f.word("plaincomment"), "")
		f.comment(commented, text)
		f.wantSnippets(f.wantHits(q, "tasks", "tasks:"+titled, "tasks:"+bodied, "tasks:"+commented), second)
		f.wantSnippets(f.wantHits(q, "docs", "docs:words/rev-body-"+f.n), second)
	})

	t.Run("translated body", func(t *testing.T) {
		f := f
		f.t = t
		doc := f.doc("words/ko-body-"+f.n, "an english body "+f.n)
		task := f.task(f.word("plainko"), doc.Key)
		first, second := f.word("번역첫째"), f.word("번역둘째")
		if err := f.s.PutTranslation(t.Context(), Translation{Entity: "task", EntityID: task, Field: "body", Lang: "ko", SourceSHA256: SourceSHA256(doc.Body), Text: pad + first + " 그리고 " + second, Translator: "test"}); err != nil {
			t.Fatal(err)
		}
		f.wantSnippets(f.wantHits(second+" "+first, "tasks", "tasks:"+task), second)
	})

	t.Run("one field", func(t *testing.T) {
		f := f
		f.t = t
		a, b := f.word("splita"), f.word("splitb")
		commented := f.task(f.word("twocomments"), "")
		f.comment(commented, a)
		f.comment(commented, b)
		f.doc("words/split-body-"+f.n, b)
		f.task("split title "+a, "words/split-body-"+f.n)
		f.wantHits(a+" "+b, "tasks")
	})

	t.Run("wildcards are literal", func(t *testing.T) {
		f := f
		f.t = t
		pct, under := "7"+f.n+"%", f.word("under")+"_x"
		real := "rate " + pct + " done " + under
		decoy := "rate 7" + f.n + "0 done " + f.word("under") + "Ax"
		titled := f.task(real, "")
		f.task(decoy, "")
		f.doc("words/lit-"+f.n, real)
		f.doc("words/lit-decoy-"+f.n, decoy)
		for _, q := range []string{under + " " + pct, pct, under} {
			f.wantHits(q, "tasks", "tasks:"+titled)
			f.wantHits(q, "docs", "docs:words/lit-"+f.n)
		}
	})

	t.Run("case", func(t *testing.T) {
		f := f
		f.t = t
		upper, mixed := f.word("CASEUPPER"), f.word("CaseMixed")
		titled := f.task(upper+" and "+mixed, "")
		f.doc("words/case-"+f.n, upper+" and "+mixed)
		q := strings.ToUpper(mixed) + " " + strings.ToLower(upper)
		f.wantHits(q, "tasks", "tasks:"+titled)
		f.wantHits(q, "docs", "docs:words/case-"+f.n)
	})

	t.Run("nine words are one phrase", func(t *testing.T) {
		f := f
		f.t = t
		words := []string{}
		for i := range 9 {
			words = append(words, f.word("nine"+strconv.Itoa(i)+"w"))
		}
		phrase := strings.Join(words, " ")
		reversed := slices.Clone(words)
		slices.Reverse(reversed)
		inOrder := f.task(phrase, "")
		shuffled := f.task(strings.Join(reversed, " "), "")
		f.doc("words/nine-"+f.n, phrase)
		f.doc("words/nine-rev-"+f.n, strings.Join(reversed, " "))
		f.wantHits(phrase, "tasks", "tasks:"+inOrder)
		f.wantHits(phrase, "docs", "docs:words/nine-"+f.n)
		f.wantHits(strings.Join(words[:8], " "), "tasks", "tasks:"+inOrder, "tasks:"+shuffled)
	})

	t.Run("word only in a task body", func(t *testing.T) {
		f := f
		f.t = t
		only := f.word("bodyonly")
		f.doc("words/only-"+f.n, pad+only)
		task := f.task(f.word("nothinginthetitle"), "words/only-"+f.n)
		f.wantSnippets(f.wantHits(only, "tasks", "tasks:"+task), only)
	})

	t.Run("review prompt bodies are not searched", func(t *testing.T) {
		f := f
		f.t = t
		word := f.word("promptword")
		f.doc("briefs/mwr-"+f.n, word)
		f.doc("review/mwr-"+f.n, word)
		f.doc("briefs/other-"+f.n, word)
		f.wantHits(word, "docs", "docs:briefs/other-"+f.n)
		f.wantHits("mwr-"+f.n, "docs", "docs:briefs/mwr-"+f.n, "docs:review/mwr-"+f.n)
		f.wantHits("briefs/mwr-"+f.n, "docs", "docs:briefs/mwr-"+f.n)
	})

	t.Run("documents newest first across ranges", func(t *testing.T) {
		f := f
		f.t = t
		word := f.word("ranged")
		want := []string{}
		for i := range 5 {
			key := "words/range-" + strconv.Itoa(i) + "-" + f.n
			f.doc(key, word)
			f.doc("words/gap-"+strconv.Itoa(i)+"-"+f.n, "no match")
			want = append([]string{"docs:" + key}, want...)
		}
		ctx := context.WithValue(t.Context(), docsScanProbeKey{}, docsScanProbe{rows: 3})
		all := f.search(ctx, word, "docs", 10)
		if got := hitKeys(all); !slices.Equal(got, want) || all[0].Truncated || all[0].Partial {
			t.Fatalf("got %v %+v, want %v complete", got, all, want)
		}
		page := f.search(ctx, word, "docs", 3)
		if got := hitKeys(page); !slices.Equal(got, want[:3]) || !page[0].Truncated {
			t.Fatalf("got %v %+v, want %v truncated", got, page, want[:3])
		}
	})
}

// TestMySQLSearchAll is scope "all": tasks and documents in turn under one page
// limit, and an exact id or key first.
func TestMySQLSearchAll(t *testing.T) {
	f := newSearchFixture(t)
	ctx := t.Context()
	word := f.word("both")
	tasks, docs := []string{}, []string{}
	for i := range 3 {
		// Newest first in both parts.
		tasks = append([]string{"tasks:" + f.task(word+" task "+strconv.Itoa(i), "")}, tasks...)
		key := "all/doc-" + strconv.Itoa(i) + "-" + f.n
		f.doc(key, word)
		docs = append([]string{"docs:" + key}, docs...)
		time.Sleep(time.Millisecond)
	}
	page := f.search(ctx, word, "all", 4)
	want := []string{tasks[0], docs[0], tasks[1], docs[1]}
	if got := hitKeys(page); !slices.Equal(got, want) {
		t.Fatalf("all limit 4: got %v, want %v", got, want)
	}
	for _, h := range page {
		if !h.Truncated || h.Partial {
			t.Fatalf("all limit 4: %+v, want truncated and complete", h)
		}
	}
	whole := f.search(ctx, word, "all", 20)
	if len(whole) != 6 || whole[0].Truncated {
		t.Fatalf("all limit 20: got %v, want six rows, not truncated", hitKeys(whole))
	}

	id := strings.TrimPrefix(tasks[2], "tasks:")
	f.doc("all/mentions-"+f.n, "task "+id)
	if got := hitKeys(f.search(ctx, "#"+id, "all", 20)); len(got) == 0 || got[0] != "tasks:"+id {
		t.Fatalf("exact id: got %v, want task %s first", got, id)
	}

	key := "all/exact-" + f.n
	f.doc(key, "the named document")
	f.doc("all/newer-"+f.n, "cites "+key)
	titled := f.task("about "+key, "")
	want = []string{"docs:" + key, "tasks:" + titled, "docs:all/newer-" + f.n}
	if got := hitKeys(f.search(ctx, key, "all", 20)); !slices.Equal(got, want) {
		t.Fatalf("exact key: got %v, want %v", got, want)
	}
}

// TestMySQLSearchOutOfTime ends the search's time between two document ranges:
// the probe waits for the deadline after the first, newest, document.
func TestMySQLSearchOutOfTime(t *testing.T) {
	f := newSearchFixture(t)
	inDocs, inTask := f.word("latedoc"), f.word("latetask")
	f.doc("late/old-"+f.n, inDocs)
	newest := f.doc("late/new-"+f.n, inDocs)
	task := f.task("title "+inTask, "")
	t.Setenv("HANDOFFKEEP_SEARCH_TIMEOUT", "3s")
	search := func(q, scope string) ([]SearchResult, error) {
		ctx := context.WithValue(t.Context(), docsScanProbeKey{}, docsScanProbe{rows: 1, afterRange: func(ctx context.Context) { <-ctx.Done() }})
		return f.s.Search(ctx, q, scope, "", 20)
	}
	wantPartial := func(label string, hits []SearchResult, err error, want string) {
		t.Helper()
		if err != nil {
			t.Fatalf("%s: %v", label, err)
		}
		if got := hitKeys(hits); !slices.Equal(got, []string{want}) || !hits[0].Partial || !hits[0].TimedOut {
			t.Fatalf("%s: got %v %+v, want partial %s", label, got, hits, want)
		}
	}

	hits, err := search(inDocs, "docs")
	wantPartial("docs with hits read", hits, err, "docs:"+newest.Key)
	hits, err = search(inDocs, "all")
	wantPartial("all with document hits read", hits, err, "docs:"+newest.Key)
	hits, err = search(inTask, "all")
	wantPartial("all with task hits only", hits, err, "tasks:"+task)
	for _, scope := range []string{"docs", "all"} {
		if hits, err = search(f.word("nowhere"), scope); !errors.Is(err, ErrSearchTimeout) {
			t.Fatalf("%s with no hit: hits=%+v err=%v, want ErrSearchTimeout", scope, hits, err)
		}
	}
}

// TestMySQLSearchReadsDocumentsByKeyRange runs one search over enough documents
// for several ranges and EXPLAINs every statement it ran: documents is read by a
// range of the primary key, or by one key for a task body, never in full, and no
// document statement sorts.
func TestMySQLSearchReadsDocumentsByKeyRange(t *testing.T) {
	f := newSearchFixture(t)
	ctx := t.Context()
	const rows, batch = 2000, 200
	for start := 0; start < rows; start += batch {
		var values []string
		var args []any
		for i := start; i < start+batch; i++ {
			values = append(values, "(?,'note','','',?,?,'test',NOW(6),NOW(6))")
			args = append(args, "plan/"+strconv.Itoa(i), strings.Repeat("plan body ", 20), strings.Repeat("0", 64))
		}
		if _, err := f.s.db().Exec(ctx, "INSERT INTO documents(`key`,kind,session,job,body,sha256,created_by,created_at,updated_at) VALUES "+strings.Join(values, ","), args...); err != nil {
			t.Fatal(err)
		}
	}
	// The raw inserts leave sync_log rows with no sync_id, which only the
	// store's own write path assigns.
	if _, err := f.s.db().Exec(ctx, "DELETE FROM sync_log WHERE sync_id IS NULL"); err != nil {
		t.Fatal(err)
	}
	for i := range 20 {
		f.comment(f.task("plan task "+strconv.Itoa(i), "plan/"+strconv.Itoa(i)), "plan comment")
	}
	if _, err := f.s.db().Exec(ctx, "ANALYZE TABLE documents, tasks, task_comments, translations"); err != nil {
		t.Fatal(err)
	}

	type statement struct {
		sql  string
		args []any
	}
	var ran []statement
	capture := context.WithValue(ctx, searchCaptureKey{}, searchCapture(func(sql string, args []any) {
		ran = append(ran, statement{sql, args})
	}))
	capture = context.WithValue(capture, docsScanProbeKey{}, docsScanProbe{rows: 500})
	if hits := f.search(capture, f.word("nowhere")+" twice", "all", 20); len(hits) != 0 {
		t.Fatalf("hits=%+v, want none", hits)
	}

	scans, lookups := 0, 0
	for _, st := range ran {
		isTasks := strings.Contains(st.sql, "FROM tasks t")
		plan, err := f.s.db().Query(ctx, "EXPLAIN FORMAT=TRADITIONAL "+st.sql, st.args...)
		if err != nil {
			t.Fatalf("EXPLAIN: %v\n%s", err, st.sql)
		}
		for plan.Next() {
			var id, selectType, table, partitions, typ, possible, key, keyLen, ref, est, filtered, extra sql.NullString
			if err := plan.Scan(&id, &selectType, &table, &partitions, &typ, &possible, &key, &keyLen, &ref, &est, &filtered, &extra); err != nil {
				t.Fatal(err)
			}
			if table.String != "d" && table.String != "documents" {
				continue
			}
			t.Logf("tasks=%v args=%v table=%s type=%s key=%s rows=%s extra=%q", isTasks, st.args[:min(2, len(st.args))], table.String, typ.String, key.String, est.String, extra.String)
			switch {
			case isTasks:
				lookups++
				if key.String != "key" || (typ.String != "eq_ref" && typ.String != "ref") {
					t.Errorf("task body read: type=%s key=%s, want one lookup by key", typ.String, key.String)
				}
			default:
				scans++
				if key.String != "PRIMARY" || typ.String != "range" {
					t.Errorf("documents read: type=%s key=%s, want a primary key range\n%s", typ.String, key.String, st.sql)
				}
				if strings.Contains(extra.String, "filesort") {
					t.Errorf("documents read sorts (extra %q)\n%s", extra.String, st.sql)
				}
			}
		}
		if err := plan.Err(); err != nil {
			t.Fatal(err)
		}
		plan.Close()
	}
	// 2000 documents in ranges of 500: at least a bound and a search for each.
	if scans < 8 || lookups == 0 {
		t.Fatalf("checked %d range reads and %d body lookups over %d statements, want at least 8 and 1", scans, lookups, len(ran))
	}
}
