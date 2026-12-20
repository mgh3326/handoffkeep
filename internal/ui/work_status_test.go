package ui

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mgh3326/handoffkeep/internal/cfaccess"
	"github.com/mgh3326/handoffkeep/internal/store"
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
