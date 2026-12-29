package api

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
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
