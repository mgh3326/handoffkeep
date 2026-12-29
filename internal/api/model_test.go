package api

import (
	"fmt"
	"net/http"
	"testing"
)

func TestModelRoutes(t *testing.T) {
	h, _ := relaneAPIServer(t)
	request := func(method, path string, body any, want int) map[string]any {
		t.Helper()
		code, out := projectRequest(t, h.URL, method, path, "tok", body)
		if code != want {
			t.Fatalf("%s %s got=%d body=%v want=%d", method, path, code, out, want)
		}
		return out
	}
	project := "/v1/tasks/projects/experiment/metadata"
	request(http.MethodGet, project, nil, http.StatusOK)
	request(http.MethodGet, "/v1/tasks/projects/missing/metadata", nil, http.StatusNotFound)
	request(http.MethodPut, project, map[string]any{"status": "active"}, http.StatusOK)
	request(http.MethodPut, "/v1/tasks/projects/missing/metadata", map[string]any{"status": "active"}, http.StatusNotFound)
	request(http.MethodPut, project, map[string]any{"status": 123}, http.StatusBadRequest)
	request(http.MethodPatch, project, map[string]any{"status": "paused"}, http.StatusOK)
	request(http.MethodPatch, "/v1/tasks/projects/missing/metadata", map[string]any{"status": "paused"}, http.StatusNotFound)
	request(http.MethodPatch, project, map[string]any{"status": 123}, http.StatusBadRequest)
	request(http.MethodPatch, project, map[string]any{"start_at": "2026-01-01T00:00:00Z"}, http.StatusBadRequest)
}

// TestMilestoneRoutes covers the milestone surface: create and patch, the
// list with its counts, the task filter, filing with a milestone, and the
// routes that were removed.
func TestMilestoneRoutes(t *testing.T) {
	h, st := relaneAPIServer(t)
	other, err := st.AddTaskProject(t.Context(), "model-other", "tester")
	if err != nil || !other {
		t.Fatalf("add project: %v, %v", other, err)
	}
	lane := relaneLane(t, "model")
	task := relaneAPITask(t, st, lane, "model")
	request := func(method, path string, body any, want int) map[string]any {
		t.Helper()
		code, out := projectRequest(t, h.URL, method, path, "tok", body)
		if code != want {
			t.Fatalf("%s %s got=%d body=%v want=%d", method, path, code, out, want)
		}
		return out
	}
	refused := func(method, path string, body any, wantStatus int, wantCode string) {
		t.Helper()
		code, out := projectRequest(t, h.URL, method, path, "tok", body)
		if code != wantStatus || out["error"] != wantCode {
			t.Fatalf("%s %s got=%d %v want=%d %s", method, path, code, out, wantStatus, wantCode)
		}
	}

	m := request(http.MethodPost, "/v1/milestones", map[string]any{"project": "experiment", "name": "first"}, http.StatusOK)
	mid := int64(m["id"].(float64))
	request(http.MethodPost, "/v1/milestones", map[string]any{"project": "experiment"}, http.StatusBadRequest)
	refused(http.MethodPost, "/v1/milestones", map[string]any{"project": "missing", "name": "x"}, http.StatusNotFound, "project_not_found")
	// The removed fields are refused, not ignored.
	request(http.MethodPost, "/v1/milestones", map[string]any{"project": "experiment", "name": "x", "status": "open"}, http.StatusBadRequest)
	mpath := fmt.Sprintf("/v1/milestones/%d", mid)
	request(http.MethodPatch, mpath, map[string]any{"name": "patched", "sort_order": 3}, http.StatusOK)
	refused(http.MethodPatch, "/v1/milestones/999999", map[string]any{"name": "patched"}, http.StatusNotFound, "milestone_not_found")
	request(http.MethodPatch, mpath, map[string]any{"name": ""}, http.StatusBadRequest)
	request(http.MethodPatch, mpath, map[string]any{"target_at": nil}, http.StatusBadRequest)

	// The removed routes answer 404 or 405.
	for _, c := range []struct{ method, path string }{{http.MethodGet, mpath}, {http.MethodPut, mpath}} {
		code, _ := projectRequest(t, h.URL, c.method, c.path, "tok", map[string]any{"project": "experiment", "name": "x"})
		if code != http.StatusNotFound && code != http.StatusMethodNotAllowed {
			t.Fatalf("removed %s %s answered %d", c.method, c.path, code)
		}
	}

	// Filing: one task joins the milestone through the route, one is filed into it.
	taskpath := fmt.Sprintf("/v1/tasks/%d", task.ID)
	request(http.MethodPost, taskpath+"/milestone", map[string]any{"milestone_id": mid}, http.StatusOK)
	request(http.MethodPost, "/v1/tasks/999999/milestone", map[string]any{"milestone_id": mid}, http.StatusNotFound)
	request(http.MethodPost, taskpath+"/milestone", map[string]any{"milestone_id": -1}, http.StatusBadRequest)
	filed := request(http.MethodPost, "/v1/tasks", map[string]any{"lane": lane, "title": "filed in milestone", "kind": "implement", "project": "experiment", "milestone_id": mid}, http.StatusCreated)
	if filed["milestone_id"] != float64(mid) {
		t.Fatalf("filed task milestone_id = %v, want %d", filed["milestone_id"], mid)
	}
	refused(http.MethodPost, "/v1/tasks", map[string]any{"lane": lane, "title": "ghost", "kind": "implement", "project": "experiment", "milestone_id": mid + 1000}, http.StatusNotFound, "milestone_not_found")
	otherM := request(http.MethodPost, "/v1/milestones", map[string]any{"project": "model-other", "name": "elsewhere"}, http.StatusOK)
	refused(http.MethodPost, "/v1/tasks", map[string]any{"lane": lane, "title": "foreign", "kind": "implement", "project": "experiment", "milestone_id": otherM["id"]}, http.StatusBadRequest, "milestone_project")

	// The list carries each milestone's counts: two open tasks, none blocked.
	list := request(http.MethodGet, "/v1/milestones?project=experiment", nil, http.StatusOK)
	ms, _ := list["milestones"].([]any)
	found := false
	for _, raw := range ms {
		row := raw.(map[string]any)
		if row["id"] == float64(mid) {
			found = true
			counts := row["tasks"].(map[string]any)
			if counts["open"] != float64(2) || counts["blocked"] != float64(0) || counts["merged"] != float64(0) || counts["dropped"] != float64(0) {
				t.Fatalf("counts = %v", counts)
			}
		}
	}
	if !found {
		t.Fatalf("list = %v has no milestone %d", list, mid)
	}
	request(http.MethodGet, "/v1/milestones", nil, http.StatusOK)
	refused(http.MethodGet, "/v1/milestones?project=missing", nil, http.StatusNotFound, "project_not_found")

	// The task filter keeps the milestone's tasks and echoes the filter.
	byMilestone := request(http.MethodGet, fmt.Sprintf("/v1/tasks?milestone=%d", mid), nil, http.StatusOK)
	if xs, _ := byMilestone["tasks"].([]any); len(xs) != 2 || byMilestone["milestone"] != float64(mid) {
		t.Fatalf("tasks by milestone = %v", byMilestone)
	}
	request(http.MethodGet, "/v1/tasks?milestone=bad", nil, http.StatusBadRequest)
	request(http.MethodGet, "/v1/tasks?milestone=0", nil, http.StatusBadRequest)
	refused(http.MethodGet, "/v1/tasks?milestone=999999", nil, http.StatusNotFound, "milestone_not_found")
	request(http.MethodGet, fmt.Sprintf("/v1/tasks?milestone=%d&change=1", mid), nil, http.StatusBadRequest)
}
