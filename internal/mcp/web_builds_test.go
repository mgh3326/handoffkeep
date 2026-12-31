package mcp

import (
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mgh3326/handoffkeep/internal/api"
	"github.com/mgh3326/handoffkeep/internal/store"
)

// Each call is refused before the first statement, so no database. A refusal
// carries the /v1 code and names a field, never what was sent.
func TestWebBuildToolRefusals(t *testing.T) {
	tokens := api.Tokens{"tester": "bearer-secret"}
	srv := httptest.NewServer(HTTPHandler(api.Service{Store: &store.Store{}}, tokens, nil, nil))
	defer srv.Close()
	session := connectMCP(t, srv.URL, map[string]string{"Authorization": "Bearer bearer-secret"})
	const marker = "https://marker-host.example.com/marker-path?k=marker-query"
	add := func(key string, value any) map[string]any {
		in := map[string]any{"game": "road", "name": "n", "version": "1", "kind": "trial", "repo": "o/n",
			"commit_sha": strings.Repeat("a", 40), "task_id": 1, "host": "vercel", "address": marker, "changes": "c"}
		in[key] = value
		return in
	}
	for _, tc := range []struct {
		tool string
		args map[string]any
		want string
	}{
		{"web_build_add", add("task_id", marker), `{"error":"invalid_web_build","reason":"task_id"}`},
		{"web_build_add", add("size_bytes", marker), `{"error":"invalid_web_build","reason":"size_bytes"}`},
		{"web_build_add", add("expires_at", marker), `{"error":"invalid_web_build","reason":"expires_at"}`},
		{"web_build_add", add("expires_at", 1), `{"error":"invalid_web_build","reason":"expires_at"}`},
		{"web_build_add", add(marker, marker), `{"error":"invalid_web_build","reason":"arguments"}`},
		{"web_build_add", add("game", marker), `{"error":"invalid_web_build","reason":"game"}`},
		{"web_build_add", add("address", "http://marker.example.com/"), `{"error":"invalid_web_build","reason":"address"}`},
		{"web_build_add", add("changes", "ghp_"+strings.Repeat("a", 36)), `"error":"secret_like_content","field":"changes"`},
		{"web_build_set_state", map[string]any{"id": marker, "state": "done"}, `{"error":"invalid_web_build","reason":"id"}`},
		{"web_build_set_state", map[string]any{"id": 0, "state": "done"}, `{"error":"invalid_context"}`},
		{"web_build_set_state", map[string]any{"id": 1, "state": marker}, `{"error":"invalid_web_build","reason":"state"}`},
		{"web_builds_list", map[string]any{"limit": marker}, `{"error":"invalid_web_build","reason":"limit"}`},
		{"web_builds_list", map[string]any{"limit": 101}, `{"error":"invalid_web_build","reason":"limit"}`},
		{"web_builds_list", map[string]any{"state": marker}, `{"error":"invalid_web_build","reason":"state"}`},
	} {
		text, isError := toolText(t, session, tc.tool, tc.args)
		if !isError || !strings.Contains(text, tc.want) || strings.Contains(text, "marker") {
			t.Errorf("%s: %v %s, want %s", tc.tool, isError, text, tc.want)
		}
	}
	listed, err := session.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	found := map[string]bool{}
	for _, tool := range listed.Tools {
		switch tool.Name {
		case "web_builds_list", "web_build_add", "web_build_set_state":
			found[tool.Name] = strings.Contains(tool.Description, "돌려주지 않으며 콘솔에서만") &&
				tool.Annotations != nil && tool.Annotations.ReadOnlyHint == (tool.Name == "web_builds_list")
		}
	}
	if len(found) != 3 || !found["web_builds_list"] || !found["web_build_add"] || !found["web_build_set_state"] {
		t.Fatalf("tools: %v", found)
	}
}
