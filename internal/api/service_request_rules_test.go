package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mgh3326/handoffkeep/internal/store"
)

func TestServiceRequestErrorStatus(t *testing.T) {
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodPost, "/", nil)
	appErr(w, r, store.ErrServiceRequired)
	if w.Code != http.StatusForbidden || !strings.Contains(w.Body.String(), `"service_required"`) {
		t.Fatalf("status=%d body=%s", w.Code, w.Body)
	}
	if code := relaneErrorCode(store.ErrServiceRequestConflict); code != "service_request_conflict" {
		t.Fatalf("batch relane error=%s", code)
	}
}

func TestServiceRequestGeneralWriteConflicts(t *testing.T) {
	h, st := relaneAPIServer(t)
	task, err := st.CreateDotsRequest(t.Context(), "requester", store.DotsRequestInput{
		Title: "Targeted review", Body: "Review the work", TargetService: store.MCPServiceDuet,
	})
	if err != nil {
		t.Fatal(err)
	}
	base := fmt.Sprintf("/v1/tasks/%d", task.ID)
	for _, tc := range []struct {
		path string
		body map[string]any
	}{
		{"/v1/tasks/relane", map[string]any{"ids": []int64{task.ID}, "to": "another-lane", "note": "move", "allow_new_lane": true}},
		{base + "/claim", map[string]any{"claimed_by": "worker", "job_id": "job"}},
		{base + "/transition", map[string]any{"to": store.StateDeveloping, "no_job": "standalone"}},
	} {
		code, out := projectRequest(t, h.URL, http.MethodPost, tc.path, "tok", tc.body)
		if code != http.StatusConflict || out["error"] != "service_request_conflict" {
			t.Fatalf("%s: status=%d body=%+v", tc.path, code, out)
		}
	}
	second, err := st.CreateDotsRequest(t.Context(), "requester", store.DotsRequestInput{
		Title: "Another review", Body: "Review the result", TargetService: store.MCPServiceDuet,
	})
	if err != nil {
		t.Fatal(err)
	}
	ordinary := relaneAPITask(t, st, "source", "Move this task")
	for _, tc := range []struct {
		ids   []int64
		want  int
		moved float64
	}{
		{[]int64{task.ID, second.ID}, http.StatusConflict, 0},
		{[]int64{task.ID, ordinary.ID}, http.StatusOK, 1},
	} {
		code, out := projectRequest(t, h.URL, http.MethodPost, "/v1/tasks/relane", "tok", map[string]any{
			"ids": tc.ids, "to": "another-lane", "note": "move", "allow_new_lane": true,
		})
		if code != tc.want || out["moved"] != tc.moved {
			t.Fatalf("batch relane status=%d body=%+v", code, out)
		}
		items, ok := out["results"].([]any)
		if !ok || len(items) != len(tc.ids) || items[0].(map[string]any)["error"] != "service_request_conflict" {
			t.Fatalf("batch relane results=%+v", out)
		}
	}

	code, out := projectRequest(t, h.URL, http.MethodGet, base, "tok", nil)
	if code != http.StatusOK || out["target_service"] != store.MCPServiceDuet {
		t.Fatalf("read status=%d body=%+v", code, out)
	}
}
