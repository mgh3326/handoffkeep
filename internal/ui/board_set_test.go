package ui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"slices"
	"strconv"
	"testing"

	"github.com/mgh3326/handoffkeep/internal/store"
)

// boardSetGet reads one board tasks page and returns its status, task ids in
// response order and the decoded response.
func boardSetGet(t *testing.T, h *Handler, path string) (int, []int64, boardTasksResponse) {
	t.Helper()
	rec := httptest.NewRecorder()
	h.boardTasks(rec, httptest.NewRequest(http.MethodGet, path, nil))
	if rec.Code != http.StatusOK {
		return rec.Code, nil, boardTasksResponse{}
	}
	var page boardTasksResponse
	if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	ids := make([]int64, 0, len(page.Tasks))
	for _, task := range page.Tasks {
		ids = append(ids, task.ID)
	}
	return rec.Code, ids, page
}

func wantBoardIDs(t *testing.T, got []int64, want ...int64) {
	t.Helper()
	if !slices.Equal(got, want) {
		t.Fatalf("task ids = %v, want %v", got, want)
	}
}

// set=closed keeps a settled state that does not await a decision; set=open
// keeps every other task, on both the hk and the YouTrack read paths (hk
// 10088).
func TestBoardTasksSetHKPath(t *testing.T) {
	f := newYTRouteFixture(t)
	h := &Handler{store: f.st}
	backlog := f.task(t, "set backlog")
	merged := f.task(t, "set merged")
	awaitingMerged := f.task(t, "set merged awaiting")
	icebox := f.task(t, "set icebox")
	f.exec(t, `UPDATE tasks SET state='merged' WHERE id=$1`, merged.ID)
	f.exec(t, `UPDATE tasks SET state='merged',awaiting_decision=true WHERE id=$1`, awaitingMerged.ID)
	f.exec(t, `UPDATE tasks SET state='icebox' WHERE id=$1`, icebox.ID)
	project := "handoffkeep"
	hkOpen, err := f.st.CreateTask(t.Context(), store.Task{Lane: "handoffkeep", Title: "set hk open", Kind: "implement", Project: &project, CreatedBy: "test"})
	if err != nil {
		t.Fatal(err)
	}
	hkClosed, err := f.st.CreateTask(t.Context(), store.Task{Lane: "handoffkeep", Title: "set hk closed", Kind: "implement", Project: &project, CreatedBy: "test"})
	if err != nil {
		t.Fatal(err)
	}
	f.exec(t, `UPDATE tasks SET state='completed' WHERE id=$1`, hkClosed.ID)

	all := []int64{backlog.ID, merged.ID, awaitingMerged.ID, icebox.ID, hkOpen.ID, hkClosed.ID}
	open := []int64{backlog.ID, awaitingMerged.ID, icebox.ID, hkOpen.ID}
	closed := []int64{merged.ID, hkClosed.ID}

	code, ids, _ := boardSetGet(t, h, "/ui/api/board/tasks")
	if code != http.StatusOK {
		t.Fatalf("no set: status=%d", code)
	}
	wantBoardIDs(t, ids, all...)
	code, ids, _ = boardSetGet(t, h, "/ui/api/board/tasks?set=")
	if code != http.StatusOK {
		t.Fatalf("set empty: status=%d", code)
	}
	wantBoardIDs(t, ids, all...)
	_, ids, _ = boardSetGet(t, h, "/ui/api/board/tasks?set=open")
	wantBoardIDs(t, ids, open...)
	_, ids, page := boardSetGet(t, h, "/ui/api/board/tasks?set=closed")
	wantBoardIDs(t, ids, closed...)
	for _, task := range page.Tasks {
		if task.AwaitingDecision {
			t.Fatalf("closed set returned awaiting task %d", task.ID)
		}
	}

	// set combines with project by AND.
	_, ids, _ = boardSetGet(t, h, "/ui/api/board/tasks?set=open&project=handoffkeep")
	wantBoardIDs(t, ids, hkOpen.ID)
	_, ids, _ = boardSetGet(t, h, "/ui/api/board/tasks?set=closed&project=experiment")
	wantBoardIDs(t, ids, merged.ID)

	// Paging follows the filtered set.
	_, ids, page = boardSetGet(t, h, "/ui/api/board/tasks?set=open&project=experiment&limit=2")
	wantBoardIDs(t, ids, backlog.ID, awaitingMerged.ID)
	if !page.Truncated || page.NextAfterID != awaitingMerged.ID {
		t.Fatalf("page 1 truncated=%v next_after_id=%d", page.Truncated, page.NextAfterID)
	}
	_, ids, page = boardSetGet(t, h, "/ui/api/board/tasks?set=open&project=experiment&limit=2&after_id="+strconv.FormatInt(awaitingMerged.ID, 10))
	wantBoardIDs(t, ids, icebox.ID)
	if page.Truncated {
		t.Fatalf("page 2 truncated=%v", page.Truncated)
	}

	// Bad set values answer like the handler's other bad query values.
	for _, path := range []string{
		"/ui/api/board/tasks?set=Open",
		"/ui/api/board/tasks?set=done",
		"/ui/api/board/tasks?set=open&set=closed",
	} {
		if code, _, _ := boardSetGet(t, h, path); code != http.StatusBadRequest {
			t.Fatalf("%s: status=%d, want 400", path, code)
		}
	}
	code, ids, _ = boardSetGet(t, h, "/ui/api/board/tasks?set=open&set=open")
	if code != http.StatusOK {
		t.Fatalf("repeated same set: status=%d", code)
	}
	wantBoardIDs(t, ids, open...)
}

// On the YouTrack path the set is decided after the join, on the state the
// response shows and the hk row's awaiting_decision.
func TestBoardTasksSetYouTrackPath(t *testing.T) {
	f := newYTRouteFixture(t)
	dev := f.task(t, "yt developing")
	done := f.task(t, "yt completed")
	mergedAwaiting := f.task(t, "yt merged awaiting")
	awaitingDone := f.task(t, "yt completed awaiting")
	f.exec(t, `UPDATE tasks SET awaiting_decision=true WHERE id = ANY($1)`, []int64{mergedAwaiting.ID, awaitingDone.ID})
	f.fake.set(
		ytIssue("2-1", dev.ID, "yt dev", "developing", "handoffkeep", 0),
		ytIssue("2-2", done.ID, "yt done", "completed", "handoffkeep", 0),
		ytIssue("2-3", mergedAwaiting.ID, "yt merged", "merged", "handoffkeep", 0),
		ytIssue("2-4", awaitingDone.ID, "yt done awaiting", "completed", "handoffkeep", 0),
	)
	// hk still holds every row in backlog; the shown state is YouTrack's, so
	// the completed and merged issues decide the set, and awaiting_decision
	// comes from the hk row.
	all := []int64{dev.ID, done.ID, mergedAwaiting.ID, awaitingDone.ID}
	open := []int64{dev.ID, mergedAwaiting.ID, awaitingDone.ID}
	closed := []int64{done.ID}

	code, ids, page := boardSetGet(t, f.h, "/ui/api/board/tasks")
	if code != http.StatusOK || page.Source != taskSourceYouTrack {
		t.Fatalf("no set: status=%d source=%q", code, page.Source)
	}
	wantBoardIDs(t, ids, all...)
	_, ids, _ = boardSetGet(t, f.h, "/ui/api/board/tasks?set=")
	wantBoardIDs(t, ids, all...)
	_, ids, _ = boardSetGet(t, f.h, "/ui/api/board/tasks?set=open")
	wantBoardIDs(t, ids, open...)
	_, ids, _ = boardSetGet(t, f.h, "/ui/api/board/tasks?set=closed")
	wantBoardIDs(t, ids, closed...)

	// set combines with project by AND; every fixture issue is in the
	// handoffkeep project.
	_, ids, _ = boardSetGet(t, f.h, "/ui/api/board/tasks?set=open&project=handoffkeep")
	wantBoardIDs(t, ids, open...)
	_, ids, _ = boardSetGet(t, f.h, "/ui/api/board/tasks?set=open&project=experiment")
	wantBoardIDs(t, ids)

	// Paging follows the filtered set.
	_, ids, page = boardSetGet(t, f.h, "/ui/api/board/tasks?set=open&limit=2")
	wantBoardIDs(t, ids, dev.ID, mergedAwaiting.ID)
	if !page.Truncated || page.NextAfterID != mergedAwaiting.ID {
		t.Fatalf("page 1 truncated=%v next_after_id=%d", page.Truncated, page.NextAfterID)
	}
	_, ids, page = boardSetGet(t, f.h, "/ui/api/board/tasks?set=open&limit=2&after_id="+strconv.FormatInt(mergedAwaiting.ID, 10))
	wantBoardIDs(t, ids, awaitingDone.ID)
	if page.Truncated {
		t.Fatalf("page 2 truncated=%v", page.Truncated)
	}
}
