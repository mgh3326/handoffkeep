package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"
)

// milestoneServer records every request and answers {} unless status names a
// status for a path (the value is the whole response body).
type milestoneServer struct {
	calls  []recordedCall
	status map[string]int
	bodies map[string]string
}

type recordedCall struct {
	method, target string
	body           map[string]any
}

func (s *milestoneServer) start(t *testing.T) *httptest.Server {
	t.Helper()
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		call := recordedCall{method: r.Method, target: r.URL.RequestURI(), body: map[string]any{}}
		_ = json.NewDecoder(r.Body).Decode(&call.body)
		s.calls = append(s.calls, call)
		w.Header().Set("Content-Type", "application/json")
		if code, ok := s.status[r.URL.Path]; ok {
			w.WriteHeader(code)
		}
		body := `{}`
		if b, ok := s.bodies[r.URL.Path]; ok {
			body = b
		}
		_, _ = w.Write([]byte(body))
	}))
	t.Cleanup(h.Close)
	return h
}

func TestTaskModelCommands(t *testing.T) {
	srv := &milestoneServer{}
	h := srv.start(t)
	cases := []struct {
		args   []string
		method string
		target string
		key    string
		value  any
	}{
		{[]string{"milestone", "7", "--to", "2"}, "POST", "/v1/tasks/7/milestone", "milestone_id", float64(2)},
		{[]string{"milestone", "7", "--clear"}, "POST", "/v1/tasks/7/milestone", "milestone_id", nil},
		{[]string{"milestone", "create", "m", "--project", "experiment", "--order", "2"}, "POST", "/v1/milestones", "sort_order", float64(2)},
		{[]string{"milestone", "update", "5", "--order", "2"}, "PATCH", "/v1/milestones/5", "sort_order", float64(2)},
		{[]string{"milestones", "--project", "experiment"}, "GET", "/v1/milestones?project=experiment", "", nil},
		{[]string{"milestones"}, "GET", "/v1/milestones", "", nil},
	}
	for _, tc := range cases {
		srv.calls = nil
		args := append([]string{"tasks"}, tc.args...)
		args = append(args, "--url", h.URL, "--token", "tok")
		if err := run(args, io.Discard, io.Discard); err != nil {
			t.Fatalf("%v: %v", tc.args, err)
		}
		if len(srv.calls) != 1 {
			t.Fatalf("%v sent %d requests", tc.args, len(srv.calls))
		}
		got := srv.calls[0]
		if got.method != tc.method || got.target != tc.target {
			t.Fatalf("%v: got %s %s", tc.args, got.method, got.target)
		}
		if tc.key != "" && got.body[tc.key] != tc.value {
			t.Fatalf("%v: body %v", tc.args, got.body)
		}
	}
}

func TestMilestoneUpdatePatchesOnlyNamedFields(t *testing.T) {
	srv := &milestoneServer{}
	h := srv.start(t)
	if err := run([]string{"tasks", "milestone", "update", "3", "--name", "new", "--url", h.URL, "--token", "tok"}, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	var keys []string
	for k := range srv.calls[0].body {
		keys = append(keys, k)
	}
	if len(keys) != 1 || keys[0] != "name" || srv.calls[0].body["name"] != "new" {
		t.Fatalf("patch keys = %v body = %v", keys, srv.calls[0].body)
	}
}

func TestMilestoneBulkSetInOrder(t *testing.T) {
	srv := &milestoneServer{}
	h := srv.start(t)
	var out bytes.Buffer
	if err := run([]string{"tasks", "milestone", "3", "4", "5", "--to", "2", "--url", h.URL, "--token", "tok"}, &out, io.Discard); err != nil {
		t.Fatal(err)
	}
	var paths []string
	for _, c := range srv.calls {
		if c.method != "POST" || c.body["milestone_id"] != float64(2) {
			t.Fatalf("call %s %s %v", c.method, c.target, c.body)
		}
		paths = append(paths, c.target)
	}
	if want := []string{"/v1/tasks/3/milestone", "/v1/tasks/4/milestone", "/v1/tasks/5/milestone"}; !reflect.DeepEqual(paths, want) {
		t.Fatalf("paths = %v", paths)
	}
	var printed []map[string]any
	if err := json.Unmarshal(out.Bytes(), &printed); err != nil || len(printed) != 3 {
		t.Fatalf("printed %q: %v", out.String(), err)
	}
}

func TestMilestoneBulkStopsAtRefusal(t *testing.T) {
	srv := &milestoneServer{
		status: map[string]int{"/v1/tasks/4/milestone": http.StatusNotFound},
		bodies: map[string]string{"/v1/tasks/4/milestone": `{"error":"milestone_not_found"}`},
	}
	h := srv.start(t)
	err := run([]string{"tasks", "milestone", "3", "4", "5", "--to", "2", "--url", h.URL, "--token", "tok"}, io.Discard, io.Discard)
	if err == nil {
		t.Fatal("refusal at the second task was not an error")
	}
	if !strings.Contains(err.Error(), "task 4") || !strings.Contains(err.Error(), "after 1 of 3 set") {
		t.Fatalf("error %q does not name the task and the count", err)
	}
	if len(srv.calls) != 2 || srv.calls[1].target != "/v1/tasks/4/milestone" {
		t.Fatalf("third task was sent: %+v", srv.calls)
	}
}

func TestMilestoneRefusesBeforeAnyRequest(t *testing.T) {
	for _, args := range [][]string{
		{"milestone", "3", "4", "x", "--to", "2"},
		{"milestone", "3", "--to", "2", "--clear"},
		{"milestone", "3"},
		{"milestone", "update", "3"},
		{"milestone", "update", "3", "--target", ""},
		{"milestone", "update", "3", "--status", "open"},
		{"milestone", "update", "3", "--project", "experiment"},
		{"milestone", "update", "3", "new"},
		{"milestone", "create", "m", "--target", "2026-01-01T00:00:00Z", "--project", "experiment"},
	} {
		srv := &milestoneServer{}
		h := srv.start(t)
		full := append([]string{"tasks"}, args...)
		full = append(full, "--url", h.URL, "--token", "tok")
		if err := run(full, io.Discard, io.Discard); err == nil {
			t.Errorf("%v: no error", args)
		}
		if len(srv.calls) != 0 {
			t.Errorf("%v sent %d requests", args, len(srv.calls))
		}
	}
}

func TestTaskAddAndListWithMilestone(t *testing.T) {
	srv := &milestoneServer{bodies: map[string]string{
		"/v1/tasks": `{"tasks":[],"project":"experiment","milestone":4}`,
	}}
	h := srv.start(t)
	if err := run([]string{"tasks", "list", "--project", "experiment", "--milestone", "4", "--url", h.URL, "--token", "tok"}, io.Discard, io.Discard); err != nil {
		t.Fatal(err)
	}
	if got := srv.calls[0].target; !strings.Contains(got, "milestone=4") {
		t.Fatalf("list target = %s", got)
	}
	if err := run([]string{"tasks", "list", "--milestone", "0", "--url", h.URL, "--token", "tok"}, io.Discard, io.Discard); err == nil {
		t.Fatal("--milestone 0 was accepted")
	}
	if err := run([]string{"tasks", "transition", "1", "--to", "merged", "--milestone", "4", "--url", h.URL, "--token", "tok"}, io.Discard, io.Discard); err == nil {
		t.Fatal("--milestone was accepted by transition")
	}
}
