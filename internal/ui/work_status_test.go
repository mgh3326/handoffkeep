package ui

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"github.com/mgh3326/handoffkeep/internal/cfaccess"
	"github.com/mgh3326/handoffkeep/internal/store"
	"github.com/mgh3326/handoffkeep/internal/youtrack"
)

func TestWorkStatusAPIRefusesServicePrincipals(t *testing.T) {
	h := &Handler{}
	rec := httptest.NewRecorder()
	h.serveAPI(rec, httptest.NewRequest(http.MethodGet, "/ui/api/work-status", nil), cfaccess.Identity{ServiceName: "svc"})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status=%d, want 403", rec.Code)
	}
}

func TestWorkStatusUnknownViewIsInvalidContext(t *testing.T) {
	rec := httptest.NewRecorder()
	(&Handler{}).workStatus(rec, httptest.NewRequest(http.MethodGet, "/ui/api/work-status?view=full", nil), operator)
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
}

func TestWorkStatusSummaryViewMatchesFullHK(t *testing.T) {
	f := newYTRouteFixture(t)
	f.task(t, "open task")
	h := &Handler{store: f.st}
	fullRec := httptest.NewRecorder()
	h.workStatus(fullRec, httptest.NewRequest(http.MethodGet, "/ui/api/work-status", nil), operator)
	if fullRec.Code != http.StatusOK {
		t.Fatalf("full status=%d body=%s", fullRec.Code, fullRec.Body.String())
	}
	var full store.WorkStatus
	if err := json.Unmarshal(fullRec.Body.Bytes(), &full); err != nil {
		t.Fatal(err)
	}
	if full.Summary.Backlog == 0 {
		t.Fatalf("fixture summary has no backlog: %+v", full.Summary)
	}
	summaryRec := httptest.NewRecorder()
	h.workStatus(summaryRec, httptest.NewRequest(http.MethodGet, "/ui/api/work-status?view=summary", nil), operator)
	if summaryRec.Code != http.StatusOK {
		t.Fatalf("summary status=%d body=%s", summaryRec.Code, summaryRec.Body.String())
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(summaryRec.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	if len(raw) != 2 {
		t.Fatalf("summary view keys=%v, want generated_at and summary only", raw)
	}
	var summary workStatusSummaryResponse
	if err := json.Unmarshal(summaryRec.Body.Bytes(), &summary); err != nil {
		t.Fatal(err)
	}
	if _, ok := raw["generated_at"]; !ok {
		t.Fatalf("summary view has no generated_at: %s", summaryRec.Body.String())
	}
	if _, ok := raw["summary"]; !ok {
		t.Fatalf("summary view has no summary: %s", summaryRec.Body.String())
	}
	if summary.Summary != full.Summary {
		t.Fatalf("summary=%+v, want %+v", summary.Summary, full.Summary)
	}
}

func TestWorkStatusBacklogPagePagingAndFilters(t *testing.T) {
	generated := time.Date(2026, 12, 20, 1, 2, 3, 0, time.UTC)
	str := func(s string) *string { return &s }
	alpha, empty := "alpha", ""
	status := &store.WorkStatus{
		GeneratedAt: generated,
		Backlog: []store.WorkStatusBacklogTask{
			{ID: 1, Title: "alpha one", Project: &alpha},
			{ID: 2, Title: "no project", Project: nil},
			{ID: 3, Title: "empty project", Project: &empty},
			{ID: 4, Title: "alpha two", Project: &alpha},
			{ID: 5, Title: "beta one", Project: str("beta")},
			{ID: 6, Title: "named none", Project: str("_none")},
		},
	}

	first := workStatusBacklogPage(status, "", false, 0, 2)
	if !first.GeneratedAt.Equal(generated) || first.Total != 6 || first.Offset != 0 || len(first.Tasks) != 2 ||
		first.Tasks[0].ID != 1 || first.Tasks[1].ID != 2 {
		t.Fatalf("first page=%+v", first)
	}
	if first.NextOffset == nil || *first.NextOffset != 2 {
		t.Fatalf("first page next_offset=%v, want 2", first.NextOffset)
	}

	middle := workStatusBacklogPage(status, "", false, 2, 2)
	if len(middle.Tasks) != 2 || middle.Tasks[0].ID != 3 || middle.Tasks[1].ID != 4 || middle.Total != 6 {
		t.Fatalf("middle page=%+v", middle)
	}
	if middle.NextOffset == nil || *middle.NextOffset != 4 {
		t.Fatalf("middle page next_offset=%v, want 4", middle.NextOffset)
	}

	last := workStatusBacklogPage(status, "", false, 4, 2)
	if len(last.Tasks) != 2 || last.Tasks[0].ID != 5 || last.Tasks[1].ID != 6 || last.Total != 6 ||
		last.Offset != 4 || last.NextOffset != nil {
		t.Fatalf("last page=%+v, want next_offset nil", last)
	}

	past := workStatusBacklogPage(status, "", false, 20, 2)
	if len(past.Tasks) != 0 || past.Tasks == nil || past.Total != 6 || past.Offset != 20 || past.NextOffset != nil {
		t.Fatalf("past-end page=%+v", past)
	}

	alphaPage := workStatusBacklogPage(status, "alpha", false, 0, 1)
	if alphaPage.Total != 2 || len(alphaPage.Tasks) != 1 || alphaPage.Tasks[0].ID != 1 ||
		alphaPage.NextOffset == nil || *alphaPage.NextOffset != 1 {
		t.Fatalf("alpha page=%+v", alphaPage)
	}
	alphaLast := workStatusBacklogPage(status, "alpha", false, 1, 1)
	if alphaLast.Total != 2 || len(alphaLast.Tasks) != 1 || alphaLast.Tasks[0].ID != 4 || alphaLast.NextOffset != nil {
		t.Fatalf("alpha last page=%+v", alphaLast)
	}

	unassigned := workStatusBacklogPage(status, "", true, 0, 50)
	if unassigned.Total != 2 || len(unassigned.Tasks) != 2 || unassigned.Tasks[0].ID != 2 ||
		unassigned.Tasks[1].ID != 3 || unassigned.NextOffset != nil {
		t.Fatalf("unassigned page=%+v", unassigned)
	}
	namedNone := workStatusBacklogPage(status, "_none", false, 0, 50)
	if namedNone.Total != 1 || len(namedNone.Tasks) != 1 || namedNone.Tasks[0].ID != 6 || namedNone.NextOffset != nil {
		t.Fatalf("_none project page=%+v", namedNone)
	}
	beta := workStatusBacklogPage(status, "beta", false, 0, 50)
	if beta.Total != 1 || len(beta.Tasks) != 1 || beta.Tasks[0].ID != 5 || beta.NextOffset != nil {
		t.Fatalf("beta page=%+v", beta)
	}
}

func TestWorkStatusBacklogQueryValidation(t *testing.T) {
	parse := func(query string) (string, bool, int, int, bool) {
		r := httptest.NewRequest(http.MethodGet, "/ui/api/work-status/backlog?"+query, nil)
		return parseWorkStatusBacklogQuery(r.URL.Query())
	}
	if project, unassigned, offset, limit, ok := parse(""); !ok || project != "" || unassigned ||
		offset != 0 || limit != 50 {
		t.Fatalf("defaults=%q %v %d %d %v", project, unassigned, offset, limit, ok)
	}
	if project, unassigned, offset, limit, ok := parse("project=_none&offset=12&limit=200"); !ok ||
		project != "_none" || unassigned || offset != 12 || limit != 200 {
		t.Fatalf("valid query=%q %v %d %d %v", project, unassigned, offset, limit, ok)
	}
	if project, unassigned, offset, limit, ok := parse("unassigned=true&offset=3"); !ok ||
		project != "" || !unassigned || offset != 3 || limit != 50 {
		t.Fatalf("unassigned query=%q %v %d %d %v", project, unassigned, offset, limit, ok)
	}
	if project, _, _, limit, ok := parse("project=handoffkeep.v2&limit=1"); !ok || project != "handoffkeep.v2" || limit != 1 {
		t.Fatalf("board-name project=%q limit=%d ok=%v", project, limit, ok)
	}

	bad := []string{
		"project=bad%20name",
		"project=a%2Fb",
		"unassigned=yes",
		"unassigned=false",
		"unassigned=1",
		"unassigned=",
		"unassigned=true&project=alpha",
		"unassigned=true&project=_none",
		"unassigned=true&project=&project=alpha",
		"offset=-1",
		"offset=abc",
		"offset=1.5",
		"limit=0",
		"limit=201",
		"limit=abc",
	}
	for _, query := range bad {
		rec := httptest.NewRecorder()
		(&Handler{}).serveAPI(rec, httptest.NewRequest(http.MethodGet, "/ui/api/work-status/backlog?"+query, nil), operator)
		if rec.Code != http.StatusBadRequest {
			t.Errorf("%s: status=%d body=%s, want 400", query, rec.Code, rec.Body.String())
			continue
		}
		var body map[string]string
		if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
			t.Errorf("%s: %v", query, err)
			continue
		}
		if body["error"] != "invalid_context" {
			t.Errorf("%s: error=%q, want invalid_context", query, body["error"])
		}
	}
}

func TestWorkStatusBacklogAPIRefusesServicePrincipals(t *testing.T) {
	h := &Handler{}
	rec := httptest.NewRecorder()
	h.serveAPI(rec, httptest.NewRequest(http.MethodGet, "/ui/api/work-status/backlog", nil), cfaccess.Identity{ServiceName: "svc"})
	if rec.Code != http.StatusForbidden {
		t.Fatalf("status=%d, want 403", rec.Code)
	}
	var body map[string]string
	if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if body["error"] != "forbidden" {
		t.Fatalf("error=%q, want forbidden", body["error"])
	}
}

func TestWorkStatusWriteViews(t *testing.T) {
	generated := time.Date(2026, 12, 20, 1, 2, 3, 0, time.UTC)
	status := &store.WorkStatus{
		GeneratedAt: generated,
		Summary:     store.WorkStatusSummary{TotalOpen: 2, Backlog: 2},
		Projects: []store.WorkStatusProject{
			{Project: "alpha", Counts: store.WorkStatusCounts{Backlog: 1, TotalOpen: 1}},
		},
		InWork:   []store.WorkStatusInWorkTask{{ID: 9, Title: "working"}},
		Backlog:  []store.WorkStatusBacklogTask{{ID: 1, Title: "b1"}, {ID: 2, Title: "b2"}},
		Queued:   []store.WorkStatusQueuedTask{},
		Movement: []store.WorkStatusMovementDay{{Date: "2026-12-20", Created: 2}},
	}

	statusRec := httptest.NewRecorder()
	writeWorkStatus(statusRec, status, "status")
	if statusRec.Code != http.StatusOK {
		t.Fatalf("status view status=%d", statusRec.Code)
	}
	var statusRaw map[string]json.RawMessage
	if err := json.Unmarshal(statusRec.Body.Bytes(), &statusRaw); err != nil {
		t.Fatal(err)
	}
	if string(statusRaw["backlog"]) != "[]" {
		t.Fatalf("status view backlog=%s, want []", statusRaw["backlog"])
	}
	var statusDoc workStatusStatusResponse
	if err := json.Unmarshal(statusRec.Body.Bytes(), &statusDoc); err != nil {
		t.Fatal(err)
	}
	if statusDoc.BacklogTotal != 2 || len(statusDoc.Backlog) != 0 || len(statusDoc.InWork) != 1 ||
		len(statusDoc.Projects) != 1 || len(statusDoc.Movement) != 1 || statusDoc.Summary != status.Summary ||
		!statusDoc.GeneratedAt.Equal(generated) {
		t.Fatalf("status view=%+v", statusDoc)
	}
	if len(status.Backlog) != 2 {
		t.Fatalf("status view mutated backlog=%+v", status.Backlog)
	}

	fullRec := httptest.NewRecorder()
	writeWorkStatus(fullRec, status, "")
	var fullRaw map[string]json.RawMessage
	if err := json.Unmarshal(fullRec.Body.Bytes(), &fullRaw); err != nil {
		t.Fatal(err)
	}
	if _, ok := fullRaw["backlog_total"]; ok {
		t.Fatalf("default view has backlog_total: %s", fullRec.Body.String())
	}
	var full store.WorkStatus
	if err := json.Unmarshal(fullRec.Body.Bytes(), &full); err != nil {
		t.Fatal(err)
	}
	if len(full.Backlog) != 2 || len(fullRaw) != 7 || full.Summary != status.Summary || !full.GeneratedAt.Equal(generated) {
		t.Fatalf("default view=%+v raw=%v", full, fullRaw)
	}

	summaryRec := httptest.NewRecorder()
	writeWorkStatus(summaryRec, status, "summary")
	var summaryRaw map[string]json.RawMessage
	if err := json.Unmarshal(summaryRec.Body.Bytes(), &summaryRaw); err != nil {
		t.Fatal(err)
	}
	if len(summaryRaw) != 2 {
		t.Fatalf("summary view keys=%v, want generated_at and summary only", summaryRaw)
	}
	var summary workStatusSummaryResponse
	if err := json.Unmarshal(summaryRec.Body.Bytes(), &summary); err != nil {
		t.Fatal(err)
	}
	if summary.Summary != status.Summary || !summary.GeneratedAt.Equal(generated) {
		t.Fatalf("summary view=%+v", summary)
	}
}

func TestWorkStatusBacklogRouteHKAndYouTrack(t *testing.T) {
	f := newYTRouteFixture(t)
	project := "handoffkeep"
	tasks := make([]store.Task, 0, 3)
	for _, title := range []string{"first", "second"} {
		task, err := f.st.CreateTask(context.Background(), store.Task{Lane: "handoffkeep", Title: title, Kind: "implement", CreatedBy: "test", Project: &project})
		if err != nil {
			t.Fatal(err)
		}
		tasks = append(tasks, task)
	}
	var unassignedID int64
	f.queryRow(t, `INSERT INTO tasks(lane,title,kind,state,created_by,created_at,updated_at,last_activity_at)
		VALUES('handoffkeep','third','implement','backlog','test',now(),now(),now()) RETURNING id`, &unassignedID)
	tasks = append(tasks, store.Task{ID: unassignedID, Title: "third", Project: nil})

	hHK := &Handler{store: f.st}
	check := func(t *testing.T, h *Handler, wantProjectTotal int) {
		t.Helper()
		fullRec := httptest.NewRecorder()
		h.workStatus(fullRec, httptest.NewRequest(http.MethodGet, "/ui/api/work-status", nil), operator)
		if fullRec.Code != http.StatusOK {
			t.Fatalf("full status=%d body=%s", fullRec.Code, fullRec.Body.String())
		}
		var full store.WorkStatus
		if err := json.Unmarshal(fullRec.Body.Bytes(), &full); err != nil {
			t.Fatal(err)
		}
		if len(full.Backlog) != len(tasks) {
			t.Fatalf("full backlog=%+v, want %d rows", full.Backlog, len(tasks))
		}

		statusRec := httptest.NewRecorder()
		h.workStatus(statusRec, httptest.NewRequest(http.MethodGet, "/ui/api/work-status?view=status", nil), operator)
		if statusRec.Code != http.StatusOK {
			t.Fatalf("status view=%d body=%s", statusRec.Code, statusRec.Body.String())
		}
		var statusRaw map[string]json.RawMessage
		if err := json.Unmarshal(statusRec.Body.Bytes(), &statusRaw); err != nil {
			t.Fatal(err)
		}
		if string(statusRaw["backlog"]) != "[]" {
			t.Fatalf("status view backlog=%s, want []", statusRaw["backlog"])
		}
		var statusDoc workStatusStatusResponse
		if err := json.Unmarshal(statusRec.Body.Bytes(), &statusDoc); err != nil {
			t.Fatal(err)
		}
		if statusDoc.BacklogTotal != len(full.Backlog) || len(statusDoc.Backlog) != 0 ||
			len(statusDoc.InWork) != len(full.InWork) || len(statusDoc.Projects) != len(full.Projects) ||
			statusDoc.Summary != full.Summary {
			t.Fatalf("status view=%+v full=%+v", statusDoc, full)
		}

		get := func(query string) workStatusBacklogResponse {
			rec := httptest.NewRecorder()
			h.workStatusBacklog(rec, httptest.NewRequest(http.MethodGet, "/ui/api/work-status/backlog?"+query, nil), operator)
			if rec.Code != http.StatusOK {
				t.Fatalf("%s: status=%d body=%s", query, rec.Code, rec.Body.String())
			}
			var page workStatusBacklogResponse
			if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
				t.Fatal(err)
			}
			return page
		}
		page1 := get("limit=2")
		if page1.Total != len(tasks) || page1.Offset != 0 || len(page1.Tasks) != 2 ||
			page1.Tasks[0].ID != full.Backlog[0].ID || page1.Tasks[1].ID != full.Backlog[1].ID ||
			page1.NextOffset == nil || *page1.NextOffset != 2 {
			t.Fatalf("page1=%+v full backlog=%+v", page1, full.Backlog)
		}
		page2 := get("offset=2&limit=2")
		if page2.Total != len(tasks) || page2.Offset != 2 || len(page2.Tasks) != 1 ||
			page2.Tasks[0].ID != full.Backlog[2].ID || page2.NextOffset != nil {
			t.Fatalf("page2=%+v full backlog=%+v", page2, full.Backlog)
		}
		projectPage := get("project=handoffkeep&limit=50")
		if projectPage.Total != wantProjectTotal {
			t.Fatalf("project page total=%d, want %d: %+v", projectPage.Total, wantProjectTotal, projectPage)
		}
	}

	t.Run("hk", func(t *testing.T) { check(t, hHK, 2) })
	t.Run("unassigned", func(t *testing.T) {
		rec := httptest.NewRecorder()
		hHK.workStatusBacklog(rec, httptest.NewRequest(http.MethodGet, "/ui/api/work-status/backlog?unassigned=true", nil), operator)
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		var page workStatusBacklogResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
			t.Fatal(err)
		}
		if page.Total != 1 || len(page.Tasks) != 1 || page.Tasks[0].ID != unassignedID {
			t.Fatalf("unassigned page=%+v, want task %d", page, unassignedID)
		}
	})

	issues := make([]youtrack.Issue, 0, len(tasks))
	for i, task := range tasks {
		issues = append(issues, ytIssue(fmt.Sprintf("2-%d", i+1), task.ID, task.Title, "backlog", "handoffkeep", 0))
	}
	f.fake.set(issues...)
	t.Run("youtrack", func(t *testing.T) { check(t, f.h, 3) })
}

func TestWorkStatusBacklogProjectNamedNone(t *testing.T) {
	f := newYTRouteFixture(t)
	project := "_none"
	if _, err := f.st.AddTaskProject(context.Background(), project, "test"); err != nil {
		t.Fatal(err)
	}
	named, err := f.st.CreateTask(context.Background(), store.Task{
		Lane: "handoffkeep", Title: "named none", Kind: "implement", CreatedBy: "test", Project: &project,
	})
	if err != nil {
		t.Fatal(err)
	}
	var unassignedID int64
	f.queryRow(t, `INSERT INTO tasks(lane,title,kind,state,created_by,created_at,updated_at,last_activity_at)
		VALUES('handoffkeep','unassigned','implement','backlog','test',now(),now(),now()) RETURNING id`, &unassignedID)

	h := &Handler{store: f.st}
	get := func(query string) workStatusBacklogResponse {
		t.Helper()
		rec := httptest.NewRecorder()
		h.workStatusBacklog(rec, httptest.NewRequest(http.MethodGet, "/ui/api/work-status/backlog?"+query, nil), operator)
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status=%d body=%s", query, rec.Code, rec.Body.String())
		}
		var page workStatusBacklogResponse
		if err := json.Unmarshal(rec.Body.Bytes(), &page); err != nil {
			t.Fatal(err)
		}
		return page
	}

	namedPage := get("project=_none")
	if namedPage.Total != 1 || len(namedPage.Tasks) != 1 || namedPage.Tasks[0].ID != named.ID {
		t.Fatalf("project=_none page=%+v, want task %d", namedPage, named.ID)
	}
	unassignedPage := get("unassigned=true")
	if unassignedPage.Total != 1 || len(unassignedPage.Tasks) != 1 || unassignedPage.Tasks[0].ID != unassignedID {
		t.Fatalf("unassigned page=%+v, want task %d", unassignedPage, unassignedID)
	}
}

func TestWorkStatusSummaryViewMatchesFullYouTrack(t *testing.T) {
	f := newYTRouteFixture(t)
	task := f.task(t, "yt task")
	f.fake.set(ytIssue("2-1", task.ID, "yt task", "backlog", "handoffkeep", 0))
	fullRec := httptest.NewRecorder()
	f.h.workStatus(fullRec, httptest.NewRequest(http.MethodGet, "/ui/api/work-status", nil), operator)
	if fullRec.Code != http.StatusOK {
		t.Fatalf("full status=%d body=%s", fullRec.Code, fullRec.Body.String())
	}
	var full store.WorkStatus
	if err := json.Unmarshal(fullRec.Body.Bytes(), &full); err != nil {
		t.Fatal(err)
	}
	if full.Summary.Backlog == 0 {
		t.Fatalf("fixture summary has no backlog: %+v", full.Summary)
	}
	summaryRec := httptest.NewRecorder()
	f.h.workStatus(summaryRec, httptest.NewRequest(http.MethodGet, "/ui/api/work-status?view=summary", nil), operator)
	if summaryRec.Code != http.StatusOK {
		t.Fatalf("summary status=%d body=%s", summaryRec.Code, summaryRec.Body.String())
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(summaryRec.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	if len(raw) != 2 {
		t.Fatalf("summary view keys=%v, want generated_at and summary only", raw)
	}
	var summary workStatusSummaryResponse
	if err := json.Unmarshal(summaryRec.Body.Bytes(), &summary); err != nil {
		t.Fatal(err)
	}
	if _, ok := raw["generated_at"]; !ok {
		t.Fatalf("summary view has no generated_at: %s", summaryRec.Body.String())
	}
	if _, ok := raw["summary"]; !ok {
		t.Fatalf("summary view has no summary: %s", summaryRec.Body.String())
	}
	if summary.Summary != full.Summary {
		t.Fatalf("summary=%+v, want %+v", summary.Summary, full.Summary)
	}
}
