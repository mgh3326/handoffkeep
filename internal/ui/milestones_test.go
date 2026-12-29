package ui

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/mgh3326/handoffkeep/internal/cfaccess"
	"github.com/mgh3326/handoffkeep/internal/store"
	"github.com/mgh3326/handoffkeep/internal/testdb"
)

func TestMilestonesRefuseServicePrincipals(t *testing.T) {
	h := &Handler{}
	svc := cfaccess.Identity{ServiceName: "svc"}
	for _, path := range []string{"/ui/api/milestones", "/ui/api/milestones/5"} {
		rec := httptest.NewRecorder()
		h.serveAPI(rec, httptest.NewRequest(http.MethodGet, path, nil), svc)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s for a service identity: status=%d, want 403", path, rec.Code)
		}
	}
}

func TestMilestoneDetailBadIDIsInvalidContext(t *testing.T) {
	h := &Handler{}
	for _, raw := range []string{"0", "x", "-3", "1234567890123456", "5/tasks"} {
		rec := httptest.NewRecorder()
		h.milestoneDetail(rec, httptest.NewRequest(http.MethodGet, "/ui/api/milestones/"+raw, nil), operator, raw)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("id %q: status=%d body=%s, want 400", raw, rec.Code, rec.Body.String())
		}
		var body map[string]string
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil || body["error"] != "invalid_context" {
			t.Fatalf("id %q: body=%s, want error invalid_context", raw, rec.Body.String())
		}
	}
}

func TestMilestoneDetailPageRejectsBadIDBeforeShell(t *testing.T) {
	for _, path := range []string{"/ui/milestones/0", "/ui/milestones/x"} {
		rec := httptest.NewRecorder()
		(&Handler{}).serveSubroute(rec, httptest.NewRequest(http.MethodGet, path, nil), "operator@example.com")
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s: status=%d, want 400", path, rec.Code)
		}
	}
}

// The two good console paths serve the shell; the page reads the id itself.
func TestMilestonePagesServeTheShell(t *testing.T) {
	h := newAssetTestHandler(t, "")
	list := httptest.NewRecorder()
	h.shell(list, httptest.NewRequest(http.MethodGet, "/ui/milestones", nil))
	if list.Code != http.StatusOK || !strings.Contains(list.Body.String(), `id="shell-root"`) {
		t.Fatalf("/ui/milestones: status=%d, want the shell", list.Code)
	}
	detail := httptest.NewRecorder()
	h.serveSubroute(detail, httptest.NewRequest(http.MethodGet, "/ui/milestones/12", nil), "operator@example.com")
	if detail.Code != http.StatusOK || !strings.Contains(detail.Body.String(), `id="shell-root"`) {
		t.Fatalf("/ui/milestones/12: status=%d, want the shell", detail.Code)
	}
}

// A store that cannot be used answers the shared store failure codes, never 200.
func TestMilestonesStoreFailureIsServerSide(t *testing.T) {
	_, dbURL := testdb.Schema(t, "ui_milestone_failure")
	st, err := store.Open(context.Background(), dbURL)
	if err != nil {
		t.Fatal(err)
	}
	st.Close()
	h := &Handler{store: st}
	for name, call := range map[string]func(*httptest.ResponseRecorder){
		"list": func(rec *httptest.ResponseRecorder) {
			h.milestones(rec, httptest.NewRequest(http.MethodGet, "/ui/api/milestones", nil), operator)
		},
		"detail": func(rec *httptest.ResponseRecorder) {
			h.milestoneDetail(rec, httptest.NewRequest(http.MethodGet, "/ui/api/milestones/12", nil), operator, "12")
		},
	} {
		rec := httptest.NewRecorder()
		call(rec)
		var body map[string]string
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Fatalf("%s: body %q is not JSON: %v", name, rec.Body.String(), err)
		}
		switch {
		case rec.Code == http.StatusInternalServerError && body["error"] == "internal_error":
		case rec.Code == http.StatusServiceUnavailable && body["error"] == "store_unavailable":
		default:
			t.Fatalf("%s: status=%d body=%s, want 500 internal_error or 503 store_unavailable", name, rec.Code, rec.Body.String())
		}
	}
}

func TestMilestonesAPIShapesAndErrors(t *testing.T) {
	f := newYTRouteFixture(t)
	ctx := context.Background()
	if _, err := f.st.AddTaskProject(ctx, "ms-ui", "tester"); err != nil {
		t.Fatal(err)
	}
	m, err := f.st.CreateMilestone(ctx, store.ProjectMilestone{Project: "ms-ui", Name: "first", Description: "d"})
	if err != nil {
		t.Fatal(err)
	}
	project := "ms-ui"
	blocker, err := f.st.CreateTask(ctx, store.Task{Lane: "ms-lane", Title: "blocker", Kind: "implement", CreatedBy: "tester", Project: &project, MilestoneID: &m.ID})
	if err != nil {
		t.Fatal(err)
	}
	blocked, err := f.st.CreateTask(ctx, store.Task{Lane: "ms-lane", Title: "blocked", Kind: "implement", CreatedBy: "tester", Project: &project, MilestoneID: &m.ID})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := f.st.AddTaskRelation(ctx, blocker.ID, store.RelationBlocks, blocked.ID, "tester"); err != nil {
		t.Fatal(err)
	}
	h := &Handler{store: f.st}

	listRec := httptest.NewRecorder()
	h.milestones(listRec, httptest.NewRequest(http.MethodGet, "/ui/api/milestones?project=ms-ui", nil), operator)
	if listRec.Code != http.StatusOK {
		t.Fatalf("list status=%d body=%s", listRec.Code, listRec.Body.String())
	}
	var list map[string]json.RawMessage
	if err := json.Unmarshal(listRec.Body.Bytes(), &list); err != nil {
		t.Fatal(err)
	}
	if _, ok := list["as_of"]; !ok || len(list) != 2 {
		t.Fatalf("list keys = %s, want as_of and milestones", listRec.Body.String())
	}
	var listed milestonesResponse
	if err := json.Unmarshal(listRec.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	if len(listed.Milestones) != 1 || listed.Milestones[0].Tasks.Open != 2 || listed.Milestones[0].Tasks.Blocked != 1 {
		t.Fatalf("listed = %+v", listed.Milestones)
	}

	mid := strconv.FormatInt(m.ID, 10)
	detailRec := httptest.NewRecorder()
	h.milestoneDetail(detailRec, httptest.NewRequest(http.MethodGet, "/ui/api/milestones/"+mid, nil), operator, mid)
	if detailRec.Code != http.StatusOK {
		t.Fatalf("detail status=%d body=%s", detailRec.Code, detailRec.Body.String())
	}
	var detail map[string]json.RawMessage
	if err := json.Unmarshal(detailRec.Body.Bytes(), &detail); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"as_of", "milestone", "tasks", "truncated"} {
		if _, ok := detail[key]; !ok {
			t.Fatalf("detail has no %s: %s", key, detailRec.Body.String())
		}
	}
	var got milestoneDetailResponse
	if err := json.Unmarshal(detailRec.Body.Bytes(), &got); err != nil {
		t.Fatal(err)
	}
	if got.Truncated || len(got.Tasks) != 2 || got.Milestone.Tasks.Blocked != 1 {
		t.Fatalf("detail = %+v", got)
	}
	for _, task := range got.Tasks {
		if task.BlockedBy == nil {
			t.Fatalf("task %d: blocked_by is null, want []", task.ID)
		}
		if task.ID == blocked.ID && (len(task.BlockedBy) != 1 || task.BlockedBy[0] != blocker.ID) {
			t.Fatalf("blocked task blocked_by = %v, want [%d]", task.BlockedBy, blocker.ID)
		}
	}

	unknown := httptest.NewRecorder()
	h.milestoneDetail(unknown, httptest.NewRequest(http.MethodGet, "/ui/api/milestones/999999", nil), operator, "999999")
	if unknown.Code != http.StatusNotFound || !json.Valid(unknown.Body.Bytes()) {
		t.Fatalf("unknown milestone: status=%d body=%s", unknown.Code, unknown.Body.String())
	}
	var missing map[string]string
	if err := json.Unmarshal(unknown.Body.Bytes(), &missing); err != nil || missing["error"] != "milestone_not_found" {
		t.Fatalf("unknown milestone body = %s, want milestone_not_found", unknown.Body.String())
	}

	noProject := httptest.NewRecorder()
	h.milestones(noProject, httptest.NewRequest(http.MethodGet, "/ui/api/milestones?project=no-such-project", nil), operator)
	if noProject.Code != http.StatusNotFound {
		t.Fatalf("unknown project: status=%d body=%s, want 404", noProject.Code, noProject.Body.String())
	}
}
