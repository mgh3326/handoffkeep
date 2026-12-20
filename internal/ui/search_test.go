package ui

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"net/url"
	"strconv"
	"strings"
	"testing"

	"github.com/mgh3326/handoffkeep/internal/cfaccess"
	"github.com/mgh3326/handoffkeep/internal/store"
	"github.com/mgh3326/handoffkeep/internal/testdb"
)

var searchOperator = cfaccess.Identity{Email: "operator@example.com"}

func searchRequest(h *Handler, rawQuery string, identity cfaccess.Identity) *httptest.ResponseRecorder {
	rec := httptest.NewRecorder()
	target := "/ui/api/search"
	if rawQuery != "" {
		target += "?" + rawQuery
	}
	h.serveAPI(rec, httptest.NewRequest(http.MethodGet, target, nil), identity)
	return rec
}

func TestSearchAPIRefusesServicePrincipals(t *testing.T) {
	rec := searchRequest(&Handler{}, "", cfaccess.Identity{ServiceName: "svc"})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status=%d body=%s, want 403", rec.Code, rec.Body.String())
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["error"] != "forbidden" {
		t.Fatalf("error=%q, want forbidden", body["error"])
	}
}

func TestSearchAPIRefusesInvalidContextBeforeStore(t *testing.T) {
	values := func(kv ...string) string {
		q := url.Values{}
		for i := 0; i < len(kv); i += 2 {
			q.Set(kv[i], kv[i+1])
		}
		return q.Encode()
	}
	cases := []struct {
		name  string
		query string
	}{
		{"missing q", ""},
		{"empty q", values("q", "")},
		{"blank q", values("q", "   ")},
		{"nul q", values("q", "bad\x00query")},
		{"q too long", values("q", strings.Repeat("a", 513))},
		{"ctx scope", values("q", "hello", "scope", "ctx")},
		{"unknown scope", values("q", "hello", "scope", "everything")},
		{"limit zero", values("q", "hello", "limit", "0")},
		{"limit negative", values("q", "hello", "limit", "-1")},
		{"limit above max", values("q", "hello", "limit", "51")},
		{"limit not an integer", values("q", "hello", "limit", "ten")},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			// A nil store proves validation runs before any database call.
			rec := searchRequest(&Handler{}, tc.query, searchOperator)
			if rec.Code != http.StatusBadRequest {
				t.Fatalf("status=%d body=%s, want 400", rec.Code, rec.Body.String())
			}
			var body map[string]string
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if body["error"] != "invalid_context" {
				t.Fatalf("error=%q, want invalid_context", body["error"])
			}
		})
	}
}

func TestSearchAPIResponseFlags(t *testing.T) {
	rows := []store.SearchResult{
		{Scope: "tasks", Key: "1", Title: "task", Truncated: true},
		{Scope: "docs", Key: "notes/a", Title: "notes/a", TimedOut: true},
	}
	response := searchResponseFor(rows)
	if !response.Truncated || !response.Partial {
		t.Fatalf("flags truncated=%v partial=%v, want both true", response.Truncated, response.Partial)
	}
	if len(response.Results) != 2 {
		t.Fatalf("results=%d, want 2", len(response.Results))
	}
	empty := searchResponseFor(nil)
	if empty.Results == nil || len(empty.Results) != 0 || empty.Truncated || empty.Partial {
		t.Fatalf("empty response=%+v, want empty non-nil results and false flags", empty)
	}
	body, err := json.Marshal(empty)
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != `{"results":[],"truncated":false,"partial":false}` {
		t.Fatalf("empty body=%s", body)
	}
}

func TestSearchAPIFindsTaskAndDocumentAcrossProjects(t *testing.T) {
	ctx := context.Background()
	_, dbURL := testdb.Schema(t, "ui_search")
	st, err := store.Open(ctx, dbURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	alpha, beta := "handoffkeep", "experiment"
	taskA, err := st.CreateTask(ctx, store.Task{Lane: "lane-a", Title: "globalsearch alpha task", Kind: "implement", CreatedBy: "test", Project: &alpha})
	if err != nil {
		t.Fatal(err)
	}
	taskB, err := st.CreateTask(ctx, store.Task{Lane: "lane-b", Title: "globalsearch beta task", Kind: "implement", CreatedBy: "test", Project: &beta})
	if err != nil {
		t.Fatal(err)
	}
	const docKey = "notes/globalsearch"
	if _, _, err := st.PutDocument(ctx, store.Document{Key: docKey, Kind: "note", Session: "lane-doc", Body: "globalsearch document body", CreatedBy: "test"}); err != nil {
		t.Fatal(err)
	}
	h := &Handler{store: st}
	query := func(kv ...string) string {
		q := url.Values{"q": {"globalsearch"}}
		for i := 0; i < len(kv); i += 2 {
			q.Set(kv[i], kv[i+1])
		}
		return q.Encode()
	}

	rec := searchRequest(h, query(), searchOperator)
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var all searchResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &all); err != nil {
		t.Fatal(err)
	}
	if all.Truncated || all.Partial {
		t.Fatalf("flags truncated=%v partial=%v, want false", all.Truncated, all.Partial)
	}
	found := map[string]bool{}
	for _, row := range all.Results {
		found[row.Scope+":"+row.Key] = true
	}
	for _, want := range []string{"tasks:" + strconv.FormatInt(taskA.ID, 10), "tasks:" + strconv.FormatInt(taskB.ID, 10), "docs:" + docKey} {
		if !found[want] {
			t.Fatalf("missing %s in results %+v", want, all.Results)
		}
	}
	if len(all.Results) != 3 {
		t.Fatalf("results=%d, want 3: %+v", len(all.Results), all.Results)
	}

	rec = searchRequest(h, query("scope", "tasks", "limit", "1"), searchOperator)
	if rec.Code != http.StatusOK {
		t.Fatalf("tasks status=%d body=%s", rec.Code, rec.Body.String())
	}
	var tasks searchResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &tasks); err != nil {
		t.Fatal(err)
	}
	if len(tasks.Results) != 1 || tasks.Results[0].Scope != "tasks" || !tasks.Truncated {
		t.Fatalf("limit=1 tasks=%+v truncated=%v, want one truncated task row", tasks.Results, tasks.Truncated)
	}

	rec = searchRequest(h, query("scope", "docs"), searchOperator)
	if rec.Code != http.StatusOK {
		t.Fatalf("docs status=%d body=%s", rec.Code, rec.Body.String())
	}
	var docs searchResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &docs); err != nil {
		t.Fatal(err)
	}
	if len(docs.Results) != 1 || docs.Results[0].Scope != "docs" || docs.Results[0].Key != docKey || docs.Truncated {
		t.Fatalf("docs=%+v truncated=%v", docs.Results, docs.Truncated)
	}

	rec = searchRequest(h, query("limit", "1"), searchOperator)
	if rec.Code != http.StatusOK {
		t.Fatalf("all limit=1 status=%d body=%s", rec.Code, rec.Body.String())
	}
	var one searchResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &one); err != nil {
		t.Fatal(err)
	}
	if len(one.Results) != 1 || !one.Truncated {
		t.Fatalf("all limit=1 results=%+v truncated=%v, want one truncated row", one.Results, one.Truncated)
	}

	rec = searchRequest(h, query("limit", "2"), searchOperator)
	if rec.Code != http.StatusOK {
		t.Fatalf("all limit=2 status=%d body=%s", rec.Code, rec.Body.String())
	}
	var mixed searchResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &mixed); err != nil {
		t.Fatal(err)
	}
	if len(mixed.Results) != 2 || !mixed.Truncated {
		t.Fatalf("all limit=2 results=%+v truncated=%v, want two truncated rows", mixed.Results, mixed.Truncated)
	}
	scopes := map[string]int{}
	for _, row := range mixed.Results {
		scopes[row.Scope]++
	}
	if scopes["tasks"] != 1 || scopes["docs"] != 1 {
		t.Fatalf("all limit=2 scopes=%v, want one task and one document row", scopes)
	}
}
