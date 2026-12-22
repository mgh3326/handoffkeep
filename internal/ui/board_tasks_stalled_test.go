package ui

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/jackc/pgx/v5"

	"github.com/mgh3326/handoffkeep/internal/store"
	"github.com/mgh3326/handoffkeep/internal/testdb"
)

func TestBoardTasksIncludesStalledForHKRows(t *testing.T) {
	_, url := testdb.Schema(t, "ui_board_stalled")
	st, err := store.Open(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	pool, err := pgx.Connect(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = pool.Close(context.Background()) })
	var staleID, freshID int64
	for _, row := range []struct {
		name string
		age  string
		id   *int64
	}{{"stale", "30 days", &staleID}, {"fresh", "0 days", &freshID}} {
		if err := pool.QueryRow(context.Background(), `INSERT INTO tasks(lane,title,kind,state,created_by,created_at,updated_at)
			VALUES('example','`+row.name+`','implement','developing','test',now()-$1::interval,now()-$1::interval) RETURNING id`, row.age).Scan(row.id); err != nil {
			t.Fatal(err)
		}
	}
	h := &Handler{store: st}
	rec := httptest.NewRecorder()
	h.boardTasks(rec, httptest.NewRequest(http.MethodGet, "/ui/api/board/tasks?lane=example", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	var response boardTasksResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	got := map[int64]bool{}
	for _, task := range response.Tasks {
		got[task.ID] = task.Stalled
	}
	if len(got) != 2 || !got[staleID] || got[freshID] {
		t.Fatalf("stalled by task=%v; want stale=%d true and fresh=%d false", got, staleID, freshID)
	}
}
