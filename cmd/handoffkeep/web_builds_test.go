package main

import (
	"bytes"
	"io"
	"net/http/httptest"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mgh3326/handoffkeep/internal/api"
)

const buildsMarkerAddress = "https://marker-host.example.com/marker-path?k=marker-query"

// buildsEnv points the CLI at url with no config file of this host.
func buildsEnv(t *testing.T, url string) {
	t.Helper()
	t.Setenv("HOME", t.TempDir())
	t.Setenv("HANDOFFKEEP_URL", url)
	t.Setenv("HANDOFFKEEP_TOKEN", "tok")
}

// builds add --address is an unknown flag, and neither that error nor any
// other mistyped call repeats what was typed.
func TestBuildsMistypedCallsNeverRepeatTheAddress(t *testing.T) {
	// The routes refuse these before their first query, so no database.
	h := httptest.NewServer(api.Server{Tokens: api.Tokens{"tester": "tok"}}.Handler())
	defer h.Close()
	buildsEnv(t, h.URL)
	a := buildsMarkerAddress
	full := []string{"builds", "add", "--game", "road", "--name", "n", "--version", "1", "--kind", "trial", "--repo", "o/n",
		"--commit", strings.Repeat("a", 40), "--task", "1", "--host", "vercel", "--changes", "c"}
	with := func(extra ...string) []string { return append(append([]string{}, full...), extra...) }
	for _, tc := range []struct {
		args []string
		want string
	}{
		{with("--address", a), "flag provided but not defined: -address"},
		{with("--address=" + a), "flag provided but not defined: -address"},
		{[]string{"builds", "add", "--address", a}, "flag provided but not defined: -address"},
		{[]string{"builds", "renew", "1", "--address", a}, "flag provided but not defined: -address"},
		{with("--" + a), "unknown flag"},
		{with(a), "wrong number of arguments"},
		{with("--task", a), "--task must be a task id"},
		{with("--size", a), "--size must be a number"},
		{with("--expires", a), "--expires must be RFC3339"},
		{with("--address-file", a), "cannot open the --address-file"},
		{with("--changes", "-"+a), "a flag is missing its value"},
		{with("--game", a), "invalid_web_build: game"},
		{with("--sha256", a), "invalid_web_build: sha256"},
		{[]string{"builds", "list", "--latest=" + a}, "invalid flag value"},
		{[]string{"builds", "list", "--state", a}, "invalid_web_build: state"},
		{[]string{"builds", "list", a}, "wrong number of arguments"},
		{[]string{"builds", "state", a, "done"}, "ID must be a positive number"},
		{[]string{"builds", "state", "1", a}, "invalid_web_build: state"},
		{[]string{"builds", "show", a}, "ID must be a positive number"},
		{[]string{"builds", "renew", "1", a}, "wrong number of arguments"},
		{[]string{"builds", "renew", "1"}, "--address-file is required"},
		{[]string{"builds", a}, "usage: handoffkeep builds"},
	} {
		var out, errout bytes.Buffer
		err := run(tc.args, &out, &errout)
		if err == nil || !strings.Contains(err.Error(), tc.want) {
			t.Errorf("%q: %v, want %q", tc.args[len(tc.args)-2:], err, tc.want)
			continue
		}
		reportError(&errout, err)
		if strings.Contains(out.String()+errout.String(), "marker") {
			t.Errorf("%q printed the address: %s %s", tc.want, out.String(), errout.String())
		}
	}
}

func TestBuildsHelp(t *testing.T) {
	buildsEnv(t, "")
	for _, tc := range []struct {
		args []string
		want string
	}{
		{[]string{"-h"}, "builds add|state|renew|list|show"},
		{[]string{"add", "-h"}, "--address-file FILE|-"},
		{[]string{"add", "--help"}, "release_candidate"},
		{[]string{"state", "-h"}, "first | agent_review | fixing | your_turn | done | down"},
		{[]string{"renew", "-h"}, "--address-file FILE|-"},
		{[]string{"list", "-h"}, "--latest"},
		{[]string{"show", "-h"}, "builds show ID"},
	} {
		var out bytes.Buffer
		if err := buildsCmd(tc.args, strings.NewReader(""), &out); err != nil || !strings.Contains(out.String(), tc.want) {
			t.Errorf("%v: %q %v", tc.args, out.String(), err)
		}
	}
}

func TestBuildsCommands(t *testing.T) {
	srv := &milestoneServer{}
	h := srv.start(t)
	buildsEnv(t, h.URL)
	file := filepath.Join(t.TempDir(), "address")
	if err := os.WriteFile(file, []byte(buildsMarkerAddress+"\n"), 0o600); err != nil {
		t.Fatal(err)
	}
	for _, tc := range []struct {
		args           []string
		stdin          string
		method, target string
		body           map[string]any
	}{
		{[]string{"add", "--game", "road", "--name", "n", "--version", "1", "--kind", "trial", "--repo", "o/n", "--commit", "c",
			"--task", "7", "--host", "vercel", "--changes", "x", "--sha256", "d", "--size", "0", "--expires", "2999-01-01T09:00:00+09:00", "--address-file", "-"},
			buildsMarkerAddress + "\n", "POST", "/v1/web-builds",
			map[string]any{"game": "road", "name": "n", "version": "1", "kind": "trial", "repo": "o/n", "commit_sha": "c", "task_id": float64(7),
				"host": "vercel", "changes": "x", "sha256": "d", "size_bytes": float64(0), "expires_at": "2999-01-01T09:00:00+09:00", "address": buildsMarkerAddress}},
		{[]string{"renew", "3", "--address-file", file}, "", "PUT", "/v1/web-builds/3/address", map[string]any{"address": buildsMarkerAddress}},
		{[]string{"state", "3", "down"}, "", "PUT", "/v1/web-builds/3/state", map[string]any{"state": "down"}},
		{[]string{"list", "--latest", "--game", "road", "--state", "done"}, "", "GET", "/v1/web-builds?game=road&latest=1&state=done", nil},
		{[]string{"show", "3"}, "", "GET", "/v1/web-builds/3", nil},
	} {
		srv.calls = nil
		var out bytes.Buffer
		if err := buildsCmd(tc.args, strings.NewReader(tc.stdin), &out); err != nil {
			t.Fatalf("%v: %v", tc.args, err)
		}
		if len(srv.calls) != 1 || srv.calls[0].method != tc.method || srv.calls[0].target != tc.target {
			t.Fatalf("%v: %+v", tc.args, srv.calls)
		}
		for key, want := range tc.body {
			if got := srv.calls[0].body[key]; got != want {
				t.Fatalf("%v: %s = %v, want %v", tc.args, key, got, want)
			}
		}
		if len(srv.calls[0].body) != len(tc.body) || !strings.HasPrefix(out.String(), "{") || strings.Contains(out.String(), "marker") {
			t.Fatalf("%v: %v %s", tc.args, srv.calls[0].body, out.String())
		}
	}
	if err := buildsCmd([]string{"renew", "3", "--address-file", "-"}, strings.NewReader(" \n"), io.Discard); err == nil {
		t.Fatal("an empty address file was sent")
	}
}

// An address file or stdin holds at most 4096 bytes. A longer one is refused
// whole, not cut to its first 4096 bytes, and the refusal shows none of it.
func TestBuildsAddressFileLimit(t *testing.T) {
	const tail = "TAILTEXT-ZZ"
	// padded is the address followed by spaces up to n bytes.
	padded := func(n int) string { return buildsMarkerAddress + strings.Repeat(" ", n-len(buildsMarkerAddress)) }
	dir := t.TempDir()
	write := func(name, content string) string {
		t.Helper()
		p := filepath.Join(dir, name)
		if err := os.WriteFile(p, []byte(content), 0o600); err != nil {
			t.Fatal(err)
		}
		return p
	}
	for _, tc := range []struct {
		name    string
		content string
		viaFile bool
		refused bool
	}{
		{"stdin exactly 4096", padded(4096), false, false},
		{"file exactly 4096", padded(4096), true, false},
		{"stdin 4096 then text", padded(4096) + tail, false, true},
		{"file 4096 then text", padded(4096) + tail, true, true},
		{"stdin 4097 of spaces", padded(4097), false, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			srv := &milestoneServer{}
			h := srv.start(t)
			buildsEnv(t, h.URL)
			args, stdin := []string{"renew", "3", "--address-file", "-"}, tc.content
			if tc.viaFile {
				args, stdin = []string{"renew", "3", "--address-file", write("address-"+strings.ReplaceAll(tc.name, " ", "-"), tc.content)}, ""
			}
			var out bytes.Buffer
			err := buildsCmd(args, strings.NewReader(stdin), &out)
			if tc.refused {
				if err == nil || !strings.Contains(err.Error(), "longer than 4096 bytes") {
					t.Fatalf("want a refusal, got %v", err)
				}
				if strings.Contains(err.Error()+out.String(), "marker") || strings.Contains(err.Error(), tail) {
					t.Fatalf("the refusal shows content: %v", err)
				}
				if len(srv.calls) != 0 {
					t.Fatalf("a refused address was sent: %+v", srv.calls)
				}
				return
			}
			if err != nil {
				t.Fatal(err)
			}
			if len(srv.calls) != 1 || srv.calls[0].body["address"] != buildsMarkerAddress {
				t.Fatalf("sent %+v, want the trimmed address", srv.calls)
			}
		})
	}
}
