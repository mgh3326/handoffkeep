package ui

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/mgh3326/handoffkeep/internal/store"
)

func TestBoardTasksIncludesStalledForHKRows(t *testing.T) {
	url := databases.Database(t)
	st, err := store.Open(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	db := openTestDB(t, url)
	var staleID, freshID int64
	for _, row := range []struct {
		name string
		age  int
		id   *int64
	}{{"stale", 30, &staleID}, {"fresh", 0, &freshID}} {
		at := time.Now().UTC().Add(-time.Duration(row.age) * 24 * time.Hour)
		res, err := db.ExecContext(context.Background(), `INSERT INTO tasks(lane,title,kind,state,created_by,created_at,updated_at)
			VALUES('example',?,'implement','developing','test',?,?)`, row.name, at, at)
		if err != nil {
			t.Fatal(err)
		}
		id, err := res.LastInsertId()
		if err != nil {
			t.Fatal(err)
		}
		*row.id = id
	}
	h := &Handler{store: st}
	rec := httptest.NewRecorder()
	h.boardTasks(rec, httptest.NewRequest(http.MethodGet, "/ui/api/board/tasks?lane=example", nil))
	if rec.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
	}
	got := stalledFlags(t, rec.Body.Bytes())
	if len(got) != 2 {
		t.Fatalf("tasks=%d; want stale=%d and fresh=%d", len(got), staleID, freshID)
	}
	wantStalled(t, got, staleID, true)
	wantStalled(t, got, freshID, false)
}

// stalledFlags reads each task's stalled field from a board response. The field
// is a pointer so an omitted field stays distinct from an explicit false: read
// into a bool, a missing field would pass as false.
func stalledFlags(t *testing.T, body []byte) map[int64]*bool {
	t.Helper()
	var response struct {
		Tasks []struct {
			ID      int64 `json:"id"`
			Stalled *bool `json:"stalled"`
		} `json:"tasks"`
	}
	if err := json.Unmarshal(body, &response); err != nil {
		t.Fatal(err)
	}
	got := map[int64]*bool{}
	for _, task := range response.Tasks {
		got[task.ID] = task.Stalled
	}
	return got
}

// wantStalled fails unless the task is in the response with an explicit stalled
// value equal to want.
func wantStalled(t *testing.T, got map[int64]*bool, id int64, want bool) {
	t.Helper()
	v := got[id]
	if v == nil {
		t.Fatalf("task %d has no stalled field; want %v", id, want)
	}
	if *v != want {
		t.Fatalf("task %d stalled=%v; want %v", id, *v, want)
	}
}
