package main

import (
	"bytes"
	"context"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mgh3326/handoffkeep/internal/api"
	hkmcp "github.com/mgh3326/handoffkeep/internal/mcp"
	"github.com/mgh3326/handoffkeep/internal/store"
	gmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

type lockedBuffer struct {
	mu sync.Mutex
	b  bytes.Buffer
}

func (l *lockedBuffer) Write(p []byte) (int, error) {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.Write(p)
}

func (l *lockedBuffer) String() string {
	l.mu.Lock()
	defer l.mu.Unlock()
	return l.b.String()
}

type bearer struct{}

func (bearer) RoundTrip(r *http.Request) (*http.Response, error) {
	r = r.Clone(r.Context())
	r.Header.Set("Authorization", "Bearer tok")
	return http.DefaultTransport.RoundTrip(r)
}

// The address is a secret link: with a marker in its host, path and query,
// the marker reaches no /v1 answer, no CLI output, no MCP answer and no log.
func TestWebBuildAddressNeverLeaks(t *testing.T) {
	const marker = "zqmarker"
	address := func(n int) string {
		return fmt.Sprintf("https://%s-host-%d.example.com/%s-path?k=%s-query", marker, n, marker, marker)
	}
	var logs, answers lockedBuffer
	previous := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(previous) })

	url := databases.Database(t)
	ctx := t.Context()
	st, err := store.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	task, err := st.CreateTask(ctx, store.Task{Lane: "game", Project: &[]string{"handoffkeep"}[0], Title: "web build", Kind: "implement", CreatedBy: "tester"})
	if err != nil {
		t.Fatal(err)
	}
	service, tokens := api.Service{Store: st}, api.Tokens{"tester": "tok"}
	mux := http.NewServeMux()
	mux.Handle("/", api.Server{Service: service, Tokens: tokens}.Handler())
	mux.Handle("/mcp", hkmcp.HTTPHandler(service, tokens, nil, nil))
	h := httptest.NewServer(mux)
	defer h.Close()
	buildsEnv(t, h.URL)

	// said records what a surface answered and requires it to hold want, so
	// that a call which never reached its case cannot pass.
	said := func(what, got, want string) {
		t.Helper()
		_, _ = answers.Write([]byte(got + "\n"))
		if !strings.Contains(got, want) {
			t.Errorf("%s: %s, want %s", what, got, want)
		}
	}

	// /v1: all five routes, success and refusals.
	v1 := func(method, path, token, body string, status int, want string) {
		t.Helper()
		req, err := http.NewRequestWithContext(ctx, method, h.URL+path, strings.NewReader(body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer "+token)
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		got, err := io.ReadAll(res.Body)
		if err != nil || res.StatusCode != status {
			t.Errorf("%s %s: %d %s %v, want %d", method, path, res.StatusCode, got, err, status)
		}
		said(method+" "+path, fmt.Sprint(res.Header, string(got)), want)
	}
	body := func(version, addr, extra string) string {
		return fmt.Sprintf(`{"game":"road","name":"n","version":%q,"kind":"trial","repo":"o/n","commit_sha":%q,"task_id":%d,"host":"vercel","address":%q,"changes":"c"%s}`,
			version, strings.Repeat("a", 40), task.ID, addr, extra)
	}
	quoted := strconv.Quote(address(1))
	v1("POST", "/v1/web-builds", "tok", body("1", address(1), ""), 200, `"has_address":true`)
	v1("POST", "/v1/web-builds", "tok", body("1", address(1), ""), 200, `"duplicate":true`)
	v1("POST", "/v1/web-builds", "wrong", body("1", address(1), ""), 401, "unauthorized")
	v1("POST", "/v1/web-builds", "tok", body("1", address(2), ""), 409, "web_build_conflict")
	v1("POST", "/v1/web-builds", "tok", body("2", address(1), ""), 409, "web_build_address_in_use")
	v1("POST", "/v1/web-builds", "tok", body("2", "http://"+marker+".example.com/"+marker, ""), 400, "invalid_web_build")
	v1("POST", "/v1/web-builds", "tok", body("2", "https://"+marker+"@example.com/", ""), 400, "invalid_web_build")
	v1("POST", "/v1/web-builds", "tok", body("2", address(3)+strings.Repeat("x", 500), ""), 400, "invalid_web_build")
	v1("POST", "/v1/web-builds", "tok", body("2", address(3)+strings.Repeat("x", 20000), ""), 400, "invalid_context")
	v1("POST", "/v1/web-builds", "tok", body("2", address(3), `,"expires_at":`+quoted), 400, "invalid_context")
	v1("POST", "/v1/web-builds", "tok", body("2", address(3), `,"size_bytes":`+quoted), 400, "invalid_context")
	v1("POST", "/v1/web-builds", "tok", body("2", address(3), `,`+quoted+`:1`), 400, "invalid_context")
	v1("POST", "/v1/web-builds", "tok", body("2", address(3), "")+quoted, 400, "invalid_context")
	v1("POST", "/v1/web-builds", "tok", strings.TrimSuffix(body("2", address(3), ""), "}"), 400, "invalid_context")
	v1("POST", "/v1/web-builds", "tok", body("2", address(3), `,"sha256":`+quoted), 400, "invalid_web_build")
	v1("POST", "/v1/web-builds", "tok", strings.Replace(body("2", address(3), ""), `"changes":"c"`, `"changes":"ghp_`+strings.Repeat("a", 36)+`"`, 1), 400, "secret_like_content")
	v1("GET", "/v1/web-builds", "tok", "", 200, `"has_address":true`)
	v1("GET", "/v1/web-builds?latest=1&game=road&state=first", "tok", "", 200, `"version":"1"`)
	v1("GET", "/v1/web-builds?game="+marker, "tok", "", 200, `"builds":[]`)
	v1("GET", "/v1/web-builds?state="+marker, "tok", "", 400, "invalid_web_build")
	v1("GET", "/v1/web-builds?limit="+marker, "tok", "", 400, "invalid_context")
	v1("GET", "/v1/web-builds", "wrong", "", 401, "unauthorized")
	v1("GET", "/v1/web-builds/1", "tok", "", 200, `"has_address":true`)
	v1("GET", "/v1/web-builds/1", "wrong", "", 401, "unauthorized")
	v1("GET", "/v1/web-builds/999999999", "tok", "", 404, "web_build_not_found")
	v1("GET", "/v1/web-builds/"+marker, "tok", "", 400, "invalid_context")
	v1("PUT", "/v1/web-builds/1/state", "tok", `{"state":"done"}`, 200, `"state":"done"`)
	v1("PUT", "/v1/web-builds/1/state", "tok", `{"state":`+quoted+`}`, 400, "invalid_web_build")
	v1("PUT", "/v1/web-builds/999999999/state", "tok", `{"state":"done"}`, 404, "web_build_not_found")
	v1("PUT", "/v1/web-builds/1/state", "wrong", `{"state":"done"}`, 401, "unauthorized")
	v1("PUT", "/v1/web-builds/1/address", "tok", `{"address":`+strconv.Quote(address(4))+`}`, 200, `"has_address":true`)
	v1("PUT", "/v1/web-builds/1/address", "tok", `{"address":`+quoted+`,"expires_at":`+quoted+`}`, 400, "invalid_context")
	v1("PUT", "/v1/web-builds/1/address", "tok", `{"address":"http://`+marker+`.example.com"}`, 400, "invalid_web_build")
	v1("PUT", "/v1/web-builds/999999999/address", "tok", `{"address":`+quoted+`}`, 404, "web_build_not_found")
	v1("PUT", "/v1/web-builds/1/address", "wrong", `{"address":`+quoted+`}`, 401, "unauthorized")

	// The CLI: stdout and stderr as main writes them.
	file := filepath.Join(t.TempDir(), "address")
	cli := func(want string, addr string, args ...string) {
		t.Helper()
		if err := os.WriteFile(file, []byte(addr+"\n"), 0o600); err != nil {
			t.Fatal(err)
		}
		var out, errout bytes.Buffer
		if err := run(append([]string{"builds"}, args...), &out, &errout); err != nil {
			reportError(&errout, err)
		}
		said("cli "+args[0], out.String()+errout.String(), want)
	}
	addArgs := func(version, changes string) []string {
		return []string{"add", "--game", "tower", "--name", "n", "--version", version, "--kind", "trial", "--repo", "o/n",
			"--commit", strings.Repeat("a", 40), "--task", strconv.FormatInt(task.ID, 10), "--host", "vercel",
			"--changes", changes, "--address-file", file}
	}
	cli(`"has_address":true`, address(10), addArgs("1", "c")...)
	cli(`"duplicate":true`, address(10), addArgs("1", "c")...)
	cli("web_build_conflict", address(10), addArgs("1", "other")...)
	cli("web_build_address_in_use", address(10), addArgs("2", "c")...)
	cli("invalid_web_build: address", "http://"+marker+".example.com", addArgs("2", "c")...)
	cli("flag provided but not defined: -address", address(11), append(addArgs("2", "c"), "--address", address(11))...)
	cli(`"has_address":true`, address(12), "renew", "1", "--address-file", file)
	cli("web_build_address_in_use", address(10), "renew", "1", "--address-file", file)
	cli("web_build_not_found", address(12), "renew", "999999999", "--address-file", file)
	cli(`"state":"fixing"`, "", "state", "1", "fixing")
	cli("invalid_web_build: state", "", "state", "1", address(13))
	cli(`"has_address":true`, "", "list")
	cli(`"has_address":true`, "", "show", "1")
	cli("web_build_not_found", "", "show", "999999999")

	// MCP.
	transport := &gmcp.StreamableClientTransport{Endpoint: h.URL + "/mcp", HTTPClient: &http.Client{Transport: bearer{}}, DisableStandaloneSSE: true}
	session, err := gmcp.NewClient(&gmcp.Implementation{Name: "test", Version: "v0"}, nil).Connect(context.Background(), transport, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer session.Close()
	tool := func(want, name string, args map[string]any) {
		t.Helper()
		result, err := session.CallTool(ctx, &gmcp.CallToolParams{Name: name, Arguments: args})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		var got string
		for _, c := range result.Content {
			if text, ok := c.(*gmcp.TextContent); ok {
				got += text.Text
			}
		}
		said("mcp "+name, got, want)
	}
	add := func(version string, addr any) map[string]any {
		return map[string]any{"game": "maze", "name": "n", "version": version, "kind": "trial", "repo": "o/n",
			"commit_sha": strings.Repeat("a", 40), "task_id": task.ID, "host": "cloudflare", "address": addr, "changes": "c"}
	}
	tool(`"has_address":true`, "web_build_add", add("1", address(20)))
	tool(`"duplicate":true`, "web_build_add", add("1", address(20)))
	tool("web_build_conflict", "web_build_add", add("1", address(21)))
	tool("web_build_address_in_use", "web_build_add", add("2", address(20)))
	tool("invalid_web_build", "web_build_add", add("2", "http://"+marker+".example.com"))
	tool("invalid_web_build", "web_build_add", add("2", map[string]any{"url": address(22)}))
	tool(`"has_address":true`, "web_builds_list", map[string]any{"latest": true})
	tool(`"state":"agent_review"`, "web_build_set_state", map[string]any{"id": 1, "state": "agent_review"})
	tool("web_build_not_found", "web_build_set_state", map[string]any{"id": 999999999, "state": "done"})
	tool("invalid_web_build", "web_build_set_state", map[string]any{"id": 1, "state": address(23)})

	// A down row loses its address and refuses a renewal on every surface.
	v1("PUT", "/v1/web-builds/1/state", "tok", `{"state":"down"}`, 200, `"has_address":false`)
	v1("PUT", "/v1/web-builds/1/state", "tok", `{"state":"done"}`, 409, "web_build_down")
	v1("PUT", "/v1/web-builds/1/address", "tok", `{"address":`+quoted+`}`, 409, "web_build_down")
	cli("web_build_down", address(12), "renew", "1", "--address-file", file)
	tool("web_build_down", "web_build_set_state", map[string]any{"id": 1, "state": "done"})

	// The address did reach the store, so the silence above means something.
	held, err := st.WebBuildWithAddress(ctx, 2, time.Now().UTC())
	if err != nil || !strings.Contains(held.Address, marker) {
		t.Fatalf("no address stored: %v %v", held.HasAddress, err)
	}

	// A store failure is logged; the line holds no address either. Drop the
	// register on its raw session; the lease cleanup sees the missing table
	// and retires this database instead of reusing it.
	conn := openTestDB(t, url)
	if _, err := conn.ExecContext(ctx, "SET FOREIGN_KEY_CHECKS=0"); err != nil {
		t.Fatal(err)
	}
	if _, err := conn.ExecContext(ctx, "DROP TABLE web_builds"); err != nil {
		t.Fatal(err)
	}
	v1("POST", "/v1/web-builds", "tok", body("9", address(30), ""), 500, "internal_error")
	v1("PUT", "/v1/web-builds/2/address", "tok", `{"address":`+quoted+`}`, 500, "internal_error")
	cli("internal_error", address(31), addArgs("9", "c")...)
	tool("internal_error", "web_build_add", add("9", address(32)))

	for _, event := range []string{"api.internal_error", "mcp.web_build_failed"} {
		if !strings.Contains(logs.String(), event) {
			t.Errorf("log capture saw no %s: %s", event, logs.String())
		}
	}
	for what, text := range map[string]string{"answers": answers.String(), "logs": logs.String()} {
		for _, line := range strings.Split(text, "\n") {
			if strings.Contains(line, marker) {
				t.Errorf("%s hold the address: %s", what, line)
			}
		}
	}
}
