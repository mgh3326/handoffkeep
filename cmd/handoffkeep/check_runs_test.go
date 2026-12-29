package main

import (
	"bytes"
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mgh3326/handoffkeep/internal/api"
	"github.com/mgh3326/handoffkeep/internal/store"
	"github.com/mgh3326/handoffkeep/internal/testdb"
)

const checkRunJSON = `{"started_at":"2026-12-30T02:47:00+09:00","where":"test-mac","head":"main","drives":[{"name":"road","verdict":"pass","minutes":0}]}`

func TestCheckRunCommands(t *testing.T) {
	file := filepath.Join(t.TempDir(), "run.json")
	if err := os.WriteFile(file, []byte(checkRunJSON), 0600); err != nil {
		t.Fatal(err)
	}
	srv := &milestoneServer{bodies: map[string]string{"/v1/check-runs": `{"runs":[{"number":4}],"created":true,"run":{"number":4}}`}}
	h := srv.start(t)
	for _, tc := range []struct {
		args, method, path, key string
		value                   any
	}{
		{"check-run add --number 4 --file " + file, "POST", "?number=4&project=game", "head", "main"},
		{"check-run replace --file " + file + " 4", "PUT", "/4?project=game", "where", "test-mac"},
		{"check-run show 4", "GET", "/4?project=game", "", nil},
		{"check-runs", "GET", "?limit=20&project=game", "", nil},
		{"check-runs --limit 3", "GET", "?limit=3&project=game", "", nil},
		{"check-run due", "GET", "/due?project=game", "", nil},
		{"check-run due --merges 3 --hours 6", "PUT", "/due?project=game", "due_merges", float64(3)},
		{"check-run due --off", "PUT", "/due?project=game", "off", true},
	} {
		srv.calls = nil
		args := append(strings.Fields("tasks "+tc.args), "--project", "game", "--url", h.URL, "--token", "test")
		var out bytes.Buffer
		if err := run(args, &out, io.Discard); err != nil {
			t.Fatalf("%s: %v", tc.args, err)
		}
		if len(srv.calls) != 1 || !json.Valid(out.Bytes()) {
			t.Fatalf("%s: %+v %s", tc.args, srv.calls, out.String())
		}
		call := srv.calls[0]
		if call.method != tc.method || call.target != "/v1/check-runs"+tc.path || tc.key != "" && call.body[tc.key] != tc.value {
			t.Fatalf("%s: %+v", tc.args, call)
		}
	}
	args := []string{"check-run", "add", "--project", "game", "--file", "-", "--url", h.URL, "--token", "test"}
	if err := checkRunCmd(args, strings.NewReader(checkRunJSON), io.Discard); err != nil {
		t.Fatal(err)
	}
	for _, body := range []string{checkRunJSON + " {}", strings.Replace(checkRunJSON, "minutes", "unknown", 1)} {
		if err := checkRunCmd(args, strings.NewReader(body), io.Discard); err == nil {
			t.Fatal(body)
		}
	}
	for _, flags := range []string{"--merges 1", "--hours 2", "--merges 0 --hours 2", "--off --hours 1"} {
		if err := run(strings.Fields("tasks check-run due --project game --url "+h.URL+" --token test "+flags), io.Discard, io.Discard); err == nil {
			t.Fatal(flags)
		}
	}
}

func TestCheckRunOldServer(t *testing.T) {
	h := httptest.NewServer(http.NotFoundHandler())
	defer h.Close()
	err := run([]string{"tasks", "check-runs", "--project", "game", "--url", h.URL, "--token", "test"}, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "check_runs_unsupported") {
		t.Fatal(err)
	}
}

// Exercise the actual --number flag and both transports on three report
// excerpts. The full finding and figure fixtures run in both store dialects.
func TestCheckRunReportFiles(t *testing.T) {
	_, url := testdb.Schema(t, "cli_runs")
	st, err := store.Open(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	defer st.Close()
	server := httptest.NewServer(api.Server{Service: api.Service{Store: st}, Tokens: api.Tokens{"game": "test"}}.Handler())
	defer server.Close()
	cmd := func(args []string, dst any) {
		t.Helper()
		var out bytes.Buffer
		args = append(args, "--project", "experiment", "--url", server.URL, "--token", "test")
		if err := run(args, &out, io.Discard); err != nil {
			t.Fatal(err)
		}
		if err := json.Unmarshal(out.Bytes(), dst); err != nil {
			t.Fatal(err)
		}
	}
	file := filepath.Join(t.TempDir(), "check.json")
	for i, doc := range []struct {
		at, head string
		draws    int
	}{
		{"2026-12-29T12:35:13+09:00", "main 635d15426", 791},
		{"2026-12-30T00:33:00+09:00", "main a48622ce3", 732},
		{"2026-12-30T02:47:00+09:00", "main 9defbfd44 + #1593 + #1590", 731},
	} {
		input := fmt.Sprintf(`{"started_at":%q,"where":"fixture-mac","head":%q,"drives":[{"name":"northern avenue","verdict":"fail"}],"figures":[{"name":"worst","unit":"draws","value":%d}]}`, doc.at, doc.head, doc.draws)
		if err = os.WriteFile(file, []byte(input), 0600); err != nil {
			t.Fatal(err)
		}
		args := []string{"tasks", "check-run", "add", "--file", file}
		if i == 0 {
			args = append(args, "--number", "4")
		}
		var added store.CheckRunResult
		cmd(args, &added)
		if !added.Created || added.Run.Number != int64(i+4) {
			t.Fatal(added)
		}
	}
	var page struct {
		Runs []store.CheckRun `json:"runs"`
	}
	cmd([]string{"tasks", "check-runs"}, &page)
	if len(page.Runs) != 3 || page.Runs[0].Number != 6 || page.Runs[1].Number != 5 || page.Runs[2].Number != 4 {
		t.Fatal(page)
	}
	f := page.Runs[0].Figures[0]
	if f.PreviousRun != 5 || f.Change == nil || *f.Change != -1 {
		t.Fatal(f)
	}
}

func TestCheckRunFileBoundary(t *testing.T) {
	var calls int
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		calls++
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		io.WriteString(w, `{"error":"secret_like_content","field":"drives[0].note","pattern":"github_token"}`)
	}))
	defer srv.Close()
	args := []string{"check-run", "add", "--project", "game", "--file", "-", "--url", srv.URL, "--token", "test"}
	for _, v := range []string{"9007199254740993", "1000000000000000.01", "1000000000000000.02"} {
		input := strings.TrimSuffix(checkRunJSON, "}") + `,"figures":[{"name":"draws","value":` + v + `}]}`
		if err := checkRunCmd(args, strings.NewReader(input), io.Discard); err == nil || !strings.Contains(err.Error(), "figures[0].value") {
			t.Errorf("%s: %v", v, err)
		}
	}
	padded := io.MultiReader(strings.NewReader(checkRunJSON), strings.NewReader(strings.Repeat(" ", store.DocumentWireMaxBytes)), strings.NewReader("{}"))
	if err := checkRunCmd(args, padded, io.Discard); err == nil || !strings.Contains(err.Error(), "--file") {
		t.Errorf("padded: %v", err)
	}
	if calls != 0 {
		t.Errorf("%d invalid submissions", calls)
	}
	secret := "ghp_" + strings.Repeat("a", 36)
	input := strings.Replace(checkRunJSON, `"minutes":0`, `"note":"`+secret+`"`, 1)
	if err := checkRunCmd(args, strings.NewReader(input), io.Discard); err == nil || !strings.Contains(err.Error(), "drives[0].note") || !strings.Contains(err.Error(), "github_token") || strings.Contains(err.Error(), secret) {
		t.Errorf("refusal %v", err)
	}
}
