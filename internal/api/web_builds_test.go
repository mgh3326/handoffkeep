package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
)

func webBuildBody(task int64) map[string]any {
	return map[string]any{"game": "road", "name": "길 건너기", "version": "1.0", "kind": "trial",
		"repo": "example-owner/example-game", "commit_sha": strings.Repeat("a", 40), "task_id": task,
		"host": "vercel", "address": "https://road.example.com/play?k=1", "changes": "첫 빌드"}
}

// These refusals happen before the first statement, so they need no database.
func TestWebBuildRouteRefusals(t *testing.T) {
	h := httptest.NewServer(Server{Tokens: Tokens{"tester": "tok"}}.Handler())
	defer h.Close()
	check := func(method, path, token string, body any, status int, code, detail string) {
		t.Helper()
		got, out := projectRequest(t, h.URL, method, path, token, body)
		if got != status || out["error"] != code || detail != "" && out["reason"] != detail && out["field"] != detail {
			t.Errorf("%s %s: %d %+v, want %d %s %s", method, path, got, out, status, code, detail)
		}
	}
	for _, route := range []struct{ method, path string }{
		{"POST", "/v1/web-builds"}, {"GET", "/v1/web-builds"}, {"GET", "/v1/web-builds/1"},
		{"PUT", "/v1/web-builds/1/state"}, {"PUT", "/v1/web-builds/1/address"},
	} {
		check(route.method, route.path, "wrong", nil, http.StatusUnauthorized, "unauthorized", "")
	}
	for key, tc := range map[string]struct {
		value        any
		code, detail string
	}{
		"random":      {true, "invalid_context", "random"},
		"expires_at":  {"tomorrow", "invalid_context", ""},
		"previous_id": {1, "invalid_context", "previous_id"},
		"game":        {"Road", "invalid_web_build", "game"},
		"address":     {"http://road.example.com/", "invalid_web_build", "address"},
		"changes":     {"ghp_" + strings.Repeat("a", 36), "secret_like_content", "changes"},
	} {
		in := webBuildBody(1)
		in[key] = tc.value
		check("POST", "/v1/web-builds", "tok", in, http.StatusBadRequest, tc.code, tc.detail)
	}
	for _, path := range []string{"/v1/web-builds?limit=101", "/v1/web-builds?limit=0", "/v1/web-builds?after=-1",
		"/v1/web-builds?latest=yes", "/v1/web-builds/0", "/v1/web-builds/x"} {
		check("GET", path, "tok", nil, http.StatusBadRequest, "invalid_context", "")
	}
	check("GET", "/v1/web-builds?game=Road", "tok", nil, http.StatusBadRequest, "invalid_web_build", "game")
	check("GET", "/v1/web-builds?state=open", "tok", nil, http.StatusBadRequest, "invalid_web_build", "state")
	check("PUT", "/v1/web-builds/1/state", "tok", map[string]any{"state": "open"}, http.StatusBadRequest, "invalid_web_build", "state")
	check("PUT", "/v1/web-builds/1/address", "tok", map[string]any{}, http.StatusBadRequest, "invalid_web_build", "address")
	check("PUT", "/v1/web-builds/0/state", "tok", map[string]any{"state": "done"}, http.StatusBadRequest, "invalid_context", "")
}

func TestWebBuildRoutes(t *testing.T) {
	h, st := relaneAPIServer(t)
	task := relaneAPITask(t, st, "game", "web build").ID
	call := func(method, path string, body any, status int) map[string]any {
		t.Helper()
		got, out := projectRequest(t, h.URL, method, path, "tok", body)
		if got != status {
			t.Fatalf("%s %s: %d %+v, want %d", method, path, got, out, status)
		}
		return out
	}
	refused := func(method, path string, body any, status int, code string) {
		t.Helper()
		if out := call(method, path, body, status); out["error"] != code {
			t.Fatalf("%s %s: %+v, want %s", method, path, out, code)
		}
	}

	added := call("POST", "/v1/web-builds", webBuildBody(task), http.StatusOK)
	build := added["build"].(map[string]any)
	if added["duplicate"] != false || build["state"] != "first" || build["has_address"] != true || build["expired"] != false ||
		build["created_by"] != "tester" || build["address"] != nil {
		t.Fatalf("add: %+v", added)
	}
	path := fmt.Sprintf("/v1/web-builds/%d", int64(build["id"].(float64)))
	if again := call("POST", "/v1/web-builds", webBuildBody(task), http.StatusOK); again["duplicate"] != true {
		t.Fatalf("duplicate: %+v", again)
	}
	changed := webBuildBody(task)
	changed["changes"] = "다른 설명"
	refused("POST", "/v1/web-builds", changed, http.StatusConflict, "web_build_conflict")
	second := webBuildBody(task)
	second["version"] = "1.1"
	refused("POST", "/v1/web-builds", second, http.StatusConflict, "web_build_address_in_use")

	if got := call("GET", path, nil, http.StatusOK); got["game"] != "road" || got["address"] != nil {
		t.Fatalf("get: %+v", got)
	}
	page := call("GET", "/v1/web-builds?game=road&state=first&latest=1&limit=1&after=0", nil, http.StatusOK)
	if len(page["builds"].([]any)) != 1 || page["next_after"] != nil {
		t.Fatalf("list: %+v", page)
	}
	if got := call("PUT", path+"/state", map[string]any{"state": "your_turn"}, http.StatusOK); got["state"] != "your_turn" {
		t.Fatalf("state: %+v", got)
	}
	renew := map[string]any{"address": "https://road-2.example.com/", "expires_at": "2999-01-01T00:00:00Z"}
	if got := call("PUT", path+"/address", renew, http.StatusOK); got["expires_at"] != "2999-01-01T00:00:00Z" || got["has_address"] != true {
		t.Fatalf("renew: %+v", got)
	}
	if got := call("PUT", path+"/state", map[string]any{"state": "down"}, http.StatusOK); got["has_address"] != false {
		t.Fatalf("down: %+v", got)
	}
	refused("PUT", path+"/state", map[string]any{"state": "done"}, http.StatusConflict, "web_build_down")
	refused("PUT", path+"/address", renew, http.StatusConflict, "web_build_down")
	refused("GET", "/v1/web-builds/999999999", nil, http.StatusNotFound, "web_build_not_found")
	refused("PUT", "/v1/web-builds/999999999/state", map[string]any{"state": "done"}, http.StatusNotFound, "web_build_not_found")
	refused("PUT", "/v1/web-builds/999999999/address", renew, http.StatusNotFound, "web_build_not_found")
}
