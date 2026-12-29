package api

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mgh3326/handoffkeep/internal/store"
)

func TestCheckRunRefusals(t *testing.T) {
	// Decode and store validation both precede the first database query.
	h := httptest.NewServer(Server{Tokens: Tokens{"tester": "tok"}}.Handler())
	defer h.Close()
	for _, tc := range []struct {
		key         string
		v           any
		code, field string
	}{
		{"random", true, "invalid_context", "random"},
		{"drives", []any{map[string]string{"unknown": "x"}}, "invalid_context", "unknown"},
		{"note", "ghp_" + strings.Repeat("a", 36), "secret_like_content", "note"},
		{"figures", []any{map[string]any{"name": "draw", "value": json.Number("9007199254740993")}}, "invalid_check_run", "figures[0].value"},
		{"figures", []any{map[string]any{"name": "draw", "value": json.Number("1000000000000000.01")}}, "invalid_check_run", "figures[0].value"},
		{"started_at", "yesterday", "invalid_check_run", "started_at"},
		{"ended_at", "tomorrow", "invalid_check_run", "ended_at"},
		{"head", "", "invalid_check_run", "head"},
	} {
		in := map[string]any{"started_at": "2026-12-30T02:47:00+09:00", "where": "test-mac", "head": "main", "drives": []any{map[string]string{"name": "road", "verdict": "pass"}}}
		in[tc.key] = tc.v
		got, out := projectRequest(t, h.URL, "POST", "/v1/check-runs?project=experiment", "tok", in)
		if got != http.StatusBadRequest || out["error"] != tc.code || (out["field"] != tc.field && out["reason"] != tc.field) {
			t.Errorf("%s: %d %+v", tc.key, got, out)
		}
	}
}

func TestCheckRunHeadDoesNotDecode(t *testing.T) {
	handler := Server{Tokens: Tokens{"tester": "tok"}}.Handler()
	// A missing project lets both reads stop before their first query. A write
	// would instead refuse the unknown body field.
	for _, suffix := range []string{"", "/4", "/due"} {
		url := "/v1/check-runs" + suffix

		req, err := http.NewRequest("HEAD", url, strings.NewReader(`{"unknown":true}`))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer tok")
		recorder := httptest.NewRecorder()
		handler.ServeHTTP(recorder, req)
		if recorder.Code != http.StatusBadRequest || !strings.Contains(recorder.Body.String(), `"reason":"project"`) {
			t.Errorf("HEAD %s: %d %s", suffix, recorder.Code, recorder.Body.String())
		}
	}
}

func TestCheckRunHeadWithBody(t *testing.T) {
	h, st := relaneAPIServer(t)
	const path = "/v1/check-runs"
	const project = "?project=experiment"
	ctx := t.Context()
	if _, err := st.SetCheckRunDue(ctx, "experiment", store.CheckRunRule{Merges: 3, Hours: 6}, "owner"); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		suffix string
		body   any
	}{
		{"", map[string]any{"started_at": "2026-12-30T02:47:00+09:00", "where": "test-mac", "head": "main", "drives": []any{map[string]string{"name": "road", "verdict": "pass"}}}},
		{"/due", map[string]bool{"off": true}},
	} {
		status, _ := projectRequest(t, h.URL, "HEAD", path+tc.suffix+project, "tok", tc.body)
		if status != http.StatusOK {
			t.Errorf("%s: %d", tc.suffix, status)
		}
	}
	if runs, err := st.ListCheckRuns(ctx, "experiment", 0, 1); err != nil || len(runs) != 0 {
		t.Errorf("after HEAD %+v %v", runs, err)
	}
	if rule, err := st.GetCheckRunDue(ctx, "experiment"); err != nil || rule.DueMerges != 3 || rule.DueHours != 6 {
		t.Errorf("after HEAD %+v %v", rule, err)
	}
}

func TestCheckRunRoutes(t *testing.T) {
	h, _ := relaneAPIServer(t)
	do := func(method, path string, body any, status int, code string) map[string]any {
		t.Helper()
		got, out := projectRequest(t, h.URL, method, "/v1/check-runs"+path, "tok", body)
		if got != status || code != "" && out["error"] != code {
			t.Fatalf("%s %s: %d %+v", method, path, got, out)
		}
		return out
	}
	const project = "?project=experiment"
	in := map[string]any{"started_at": "2026-12-30T02:47:00+09:00", "where": "test-mac", "head": "main", "drives": []any{map[string]string{"name": "road", "verdict": "pass"}}}
	do("POST", "?project=unknown-project", in, http.StatusNotFound, "project_not_found")
	do("GET", "/4"+project, nil, http.StatusNotFound, "check_run_not_found")
	in["findings"] = []any{map[string]any{"task": 99999999, "note": "missing"}}
	do("POST", project, in, http.StatusNotFound, "finding_task_not_found")
	delete(in, "findings")
	out := do("POST", project+"&number=4", in, http.StatusOK, "")
	if out["created"] != true || out["run"].(map[string]any)["updated_by"] != "tester" {
		t.Fatal(out)
	}
	if do("POST", project, in, http.StatusOK, "")["created"] != false {
		t.Fatal("duplicate")
	}
	in["note"] = "correction"
	if out = do("POST", project, in, http.StatusConflict, "check_run_conflict"); !strings.Contains(out["reason"].(string), "replace 4") {
		t.Fatal(out)
	}
	do("PUT", "/4"+project, in, http.StatusOK, "")
	if out = do("GET", "/4"+project, nil, http.StatusOK, ""); out["note"] != "correction" {
		t.Fatal(out)
	}
	if out = do("GET", project+"&limit=1", nil, http.StatusOK, ""); len(out["runs"].([]any)) != 1 {
		t.Fatal(out)
	}
	do("GET", project+"&limit=101", nil, http.StatusBadRequest, "invalid_context")
	do("PUT", "/due"+project, map[string]int{"due_merges": 1, "due_hours": 2}, http.StatusOK, "")
	if out = do("GET", "/due"+project, nil, http.StatusOK, ""); out["due_hours"] != float64(2) {
		t.Fatal(out)
	}
	do("PUT", "/due"+project, map[string]bool{"off": true}, http.StatusOK, "")
}
