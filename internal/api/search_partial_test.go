package api

import (
	"testing"

	"github.com/jackc/pgx/v5"
	"github.com/mgh3326/handoffkeep/internal/store"
	"github.com/mgh3326/handoffkeep/internal/testdb"
)

// A documents part that cannot finish in time leaves the tasks found, and the
// page says it is partial, which /v1/search and the MCP search tool report.
func TestSearchPageKeepsTasksWhenDocumentsAreLate(t *testing.T) {
	ctx := t.Context()
	_, url := testdb.Schema(t, "api_search_partial")
	st, err := store.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	project := "handoffkeep"
	if _, err := st.CreateTask(ctx, store.Task{Lane: "lane", Title: "latedocs task", Kind: "implement", CreatedBy: "test", Project: &project}); err != nil {
		t.Fatal(err)
	}
	holder, err := pgx.Connect(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer holder.Close(ctx)
	tx, err := holder.Begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	if _, err = tx.Exec(ctx, `LOCK TABLE documents IN ACCESS EXCLUSIVE MODE`); err != nil {
		t.Fatal(err)
	}

	t.Setenv("HANDOFFKEEP_SEARCH_TIMEOUT", "1s")
	page, err := Service{Store: st}.SearchPage(ctx, "latedocs", "all", "", 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(page.Results) != 1 || page.Results[0].Scope != "tasks" || !page.Partial || !page.TimedOut {
		t.Fatalf("page=%+v, want the task, partial and timed out", page)
	}
}
