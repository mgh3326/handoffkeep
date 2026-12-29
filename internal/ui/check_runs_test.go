package ui

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"
	"time"

	"github.com/mgh3326/handoffkeep/internal/cfaccess"
	"github.com/mgh3326/handoffkeep/internal/store"
)

func TestCheckRunsRefuseServicePrincipalsAndBadNumbers(t *testing.T) {
	h := &Handler{}
	svc := cfaccess.Identity{ServiceName: "svc"}
	for _, path := range []string{"/ui/api/check-runs", "/ui/api/check-runs/demo/1"} {
		rec := httptest.NewRecorder()
		h.serveAPI(rec, httptest.NewRequest(http.MethodGet, path, nil), svc)
		if rec.Code != http.StatusForbidden {
			t.Fatalf("%s for a service identity: status=%d, want 403", path, rec.Code)
		}
	}
	for _, raw := range []string{"demo/0", "demo/x", "demo/1234567890123456"} {
		rec := httptest.NewRecorder()
		h.checkRunDetail(rec, httptest.NewRequest(http.MethodGet, "/ui/api/check-runs/"+raw, nil), operator, raw)
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("number %q: status=%d body=%s, want 400", raw, rec.Code, rec.Body.String())
		}
	}
	rec := httptest.NewRecorder()
	h.checkRunDetail(rec, httptest.NewRequest(http.MethodGet, "/ui/api/check-runs/demo/1/extra", nil), operator, "demo/1/extra")
	if rec.Code != http.StatusNotFound {
		t.Fatalf("malformed path status=%d, want 404", rec.Code)
	}
}

func TestCheckRunsAPIShapesDefaultAndLimit(t *testing.T) {
	f := newYTRouteFixture(t)
	ctx := context.Background()
	for _, project := range []string{"check-ui-a", "check-ui-b"} {
		if _, err := f.st.AddTaskProject(ctx, project, "tester"); err != nil {
			t.Fatal(err)
		}
	}
	projectB := "check-ui-b"
	findingTask, err := f.st.CreateTask(ctx, store.Task{Lane: "made-up-lane", Title: "made-up source title", Kind: "implement", CreatedBy: "tester", Project: &projectB})
	if err != nil {
		t.Fatal(err)
	}
	if err = f.st.PutTranslation(ctx, store.Translation{Entity: "task", EntityID: strconv.FormatInt(findingTask.ID, 10), Field: "title", Lang: "ko", SourceSHA256: store.SourceSHA256(findingTask.Title), Text: "가짜 번역 제목", Translator: "tester"}); err != nil {
		t.Fatal(err)
	}
	started := time.Date(2026, 12, 30, 1, 0, 0, 0, time.UTC)
	for i := int64(1); i <= 21; i++ {
		in := store.CheckRunInput{StartedAt: started.Add(time.Duration(i) * time.Minute), Head: "abc123", Where: "made-up-host", Drives: []store.CheckDrive{{Name: "road", Verdict: "pass", Minutes: runMinutes(1.25)}}}
		if _, err := f.st.AddCheckRun(ctx, "check-ui-a", nil, in, "tester"); err != nil {
			t.Fatal(err)
		}
	}
	newest := store.CheckRunInput{StartedAt: started.Add(24 * time.Hour), Head: "def456", Where: "made-up-host", Drives: []store.CheckDrive{{Name: "road", Verdict: "fail", Note: "made-up failure"}}, Findings: []store.CheckFinding{{Task: findingTask.ID, Note: "made-up finding note"}}}
	if _, err := f.st.AddCheckRun(ctx, "check-ui-b", nil, newest, "tester"); err != nil {
		t.Fatal(err)
	}
	h := &Handler{store: f.st}
	listRec := httptest.NewRecorder()
	h.checkRuns(listRec, httptest.NewRequest(http.MethodGet, "/ui/api/check-runs", nil), operator)
	if listRec.Code != http.StatusOK {
		t.Fatalf("list status=%d body=%s", listRec.Code, listRec.Body.String())
	}
	var listed checkRunsResponse
	if err := json.Unmarshal(listRec.Body.Bytes(), &listed); err != nil {
		t.Fatal(err)
	}
	if listed.Project != "check-ui-b" || len(listed.Projects) != 2 || len(listed.Runs) != 1 || listed.Runs[0].Number != 1 {
		t.Fatalf("default response = %+v", listed)
	}
	pageRec := httptest.NewRecorder()
	h.checkRuns(pageRec, httptest.NewRequest(http.MethodGet, "/ui/api/check-runs?project=check-ui-a", nil), operator)
	var page checkRunsResponse
	if err := json.Unmarshal(pageRec.Body.Bytes(), &page); err != nil {
		t.Fatal(err)
	}
	if page.Project != "check-ui-a" || len(page.Runs) != 20 || page.Runs[0].Number != 21 {
		t.Fatalf("run page project=%q count=%d first=%d", page.Project, len(page.Runs), page.Runs[0].Number)
	}
	detailRec := httptest.NewRecorder()
	h.checkRunDetail(detailRec, httptest.NewRequest(http.MethodGet, "/ui/api/check-runs/check-ui-b/1", nil), operator, "check-ui-b/1")
	var detail checkRunDetailResponse
	if err := json.Unmarshal(detailRec.Body.Bytes(), &detail); err != nil || detail.Run.Project != "check-ui-b" || detail.Run.Number != 1 || detail.AsOf.IsZero() || len(detail.Run.Findings) != 1 || detail.Run.Findings[0].TitleKO != "가짜 번역 제목" {
		t.Fatalf("detail=%+v err=%v body=%s", detail, err, detailRec.Body.String())
	}
	for _, tc := range []struct{ path, project, raw string }{{"/ui/api/check-runs?project=absent", "absent", ""}, {"/ui/api/check-runs/check-ui-b/2", "", "check-ui-b/2"}} {
		rec := httptest.NewRecorder()
		if tc.raw == "" {
			h.checkRuns(rec, httptest.NewRequest(http.MethodGet, tc.path, nil), operator)
		} else {
			h.checkRunDetail(rec, httptest.NewRequest(http.MethodGet, tc.path, nil), operator, tc.raw)
		}
		if rec.Code != http.StatusNotFound {
			t.Fatalf("%s: status=%d body=%s, want 404", tc.path, rec.Code, rec.Body.String())
		}
	}
}

func runMinutes(v float64) *float64 { return &v }

func TestCheckRunPageRoutes(t *testing.T) {
	h := newAssetTestHandler(t, "")
	for _, path := range []string{"/ui/check-runs", "/ui/check-runs/demo/12"} {
		rec := httptest.NewRecorder()
		if path == "/ui/check-runs" {
			h.shell(rec, httptest.NewRequest(http.MethodGet, path, nil))
		} else {
			h.serveSubroute(rec, httptest.NewRequest(http.MethodGet, path, nil), "operator@example.com")
		}
		if rec.Code != http.StatusOK {
			t.Fatalf("%s status=%d", path, rec.Code)
		}
	}
	for _, path := range []string{"/ui/check-runs/demo/0", "/ui/check-runs/demo/x"} {
		rec := httptest.NewRecorder()
		h.serveSubroute(rec, httptest.NewRequest(http.MethodGet, path, nil), "operator@example.com")
		if rec.Code != http.StatusBadRequest {
			t.Fatalf("%s status=%d, want 400", path, rec.Code)
		}
	}
	if got := routePattern("/ui/check-runs/demo/12"); got != "/ui/check-runs/{project}/{number}" {
		t.Fatalf("route pattern = %q", got)
	}
}
