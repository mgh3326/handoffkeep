package mcp

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/mgh3326/handoffkeep/internal/api"
	"github.com/mgh3326/handoffkeep/internal/store"
	"github.com/mgh3326/handoffkeep/internal/youtrack"
	gmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

// A title holding a straight single quote used to send the quote to YouTrack,
// which answered 400 invalid_query and refused the intake. The duplicate search
// must reach YouTrack with a quote-free query, and the task must still file.
func TestTaskIntakeQuotedTitleSearchesWithoutQuotes(t *testing.T) {
	st := newOperatorStore(t)
	ctx := context.Background()
	const project = "mcp-project"
	if _, err := st.AddTaskProject(ctx, project, "tester"); err != nil {
		t.Fatal(err)
	}
	if err := st.PutYouTrackProject(ctx, store.YouTrackProject{HKProject: project, ShortName: "HK"}); err != nil {
		t.Fatal(err)
	}

	var (
		mu      sync.Mutex
		queries []string
	)
	ytHTTP := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.URL.Path != "/api/issues" {
			http.NotFound(w, r)
			return
		}
		mu.Lock()
		queries = append(queries, r.URL.Query().Get("query"))
		mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`[]`))
	}))
	defer ytHTTP.Close()
	client, err := youtrack.New(youtrack.Config{BaseURL: ytHTTP.URL, Token: "test", HTTPClient: ytHTTP.Client(), MaxRetries: 1})
	if err != nil {
		t.Fatal(err)
	}
	search := youtrack.NewService(st, client, youtrack.Options{Tenant: "tenant"})

	svc := api.Service{Store: st, YouTrack: search, SearchBackend: "youtrack"}
	s := gmcp.NewServer(&gmcp.Implementation{Name: "test", Version: "v0"}, nil)
	registerOperatorTools(s, svc, principal{Actor: "operator:operator@example.com", Channel: ChannelChatGPT, Access: true, Service: "dots"})
	a, b := gmcp.NewInMemoryTransports()
	ss, err := s.Connect(ctx, a, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	cs, err := gmcp.NewClient(&gmcp.Implementation{Name: "test", Version: "v0"}, nil).Connect(ctx, b, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })

	const title = `'일부 저장 봉을 읽지 못했습니다' 경고`
	text, isError := toolText(t, cs, "task_intake", map[string]any{
		"title": title, "body": "filed with a quoted title", "project": project,
	})
	if isError {
		t.Fatalf("task_intake returned an error: %s", text)
	}
	var out struct {
		Created bool `json:"created"`
		Task    struct {
			ID    int64  `json:"id"`
			Title string `json:"title"`
		} `json:"task"`
	}
	if err := json.Unmarshal([]byte(text), &out); err != nil {
		t.Fatalf("task_intake result is not JSON: %v: %s", err, text)
	}
	if !out.Created || out.Task.ID == 0 || out.Task.Title != title {
		t.Fatalf("task_intake result=%s want created task titled %q", text, title)
	}
	filed, found, err := st.GetTask(ctx, out.Task.ID)
	if err != nil || !found || filed.Title != title {
		t.Fatalf("filed task %d: found=%v err=%v title=%q, want %q", out.Task.ID, found, err, filed.Title, title)
	}

	mu.Lock()
	got := append([]string(nil), queries...)
	mu.Unlock()
	if len(got) == 0 {
		t.Fatal("task_intake did not query the YouTrack search fake")
	}
	for _, q := range got {
		if strings.ContainsAny(q, `'"`) {
			t.Errorf("YouTrack query %q contains a straight quote", q)
		}
		if !strings.Contains(q, `\일부`) {
			t.Errorf("YouTrack query %q does not search the title's first word", q)
		}
	}
}
