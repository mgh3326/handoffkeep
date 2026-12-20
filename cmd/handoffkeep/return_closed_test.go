package main

import (
	"bytes"
	"io"
	"strings"
	"testing"
)

// TestTasksReturnClosedCLI (hk 9492 acceptance 3): the id and --reason may come
// in either order, the command posts to <id>/return-closed with the reason and
// prints the JSON response.
func TestTasksReturnClosedCLI(t *testing.T) {
	h, seen := relaneServer(t, 200, `{"task":{"id":42,"state":"unstarted"},"returned":true}`)
	var out bytes.Buffer
	for _, reason := range []string{"", " \n"} {
		if err := run([]string{"tasks", "return-closed", "42", "--reason", reason, "--url", h.URL, "--token", "tok"}, &out, io.Discard); err == nil {
			t.Fatal("missing reason accepted")
		}
	}
	if len(*seen) != 0 {
		t.Fatal("invalid return-closed sent a request")
	}
	for _, args := range [][]string{
		{"tasks", "return-closed", "42", "--reason", "closed unmerged", "--url", h.URL, "--token", "tok"},
		{"tasks", "return-closed", "--reason", "closed unmerged", "42", "--url", h.URL, "--token", "tok"},
	} {
		out.Reset()
		if err := run(args, &out, io.Discard); err != nil {
			t.Fatalf("%v: %v", args, err)
		}
		if !strings.Contains(out.String(), `"returned":true`) || !strings.Contains(out.String(), `"state":"unstarted"`) {
			t.Fatalf("%v output=%s", args, &out)
		}
	}
	if len(*seen) != 2 {
		t.Fatalf("requests=%+v", *seen)
	}
	for _, req := range *seen {
		if req.Method != "POST" || req.Path != "/v1/tasks/42/return-closed" || req.Auth != "Bearer tok" || req.Body["reason"] != "closed unmerged" {
			t.Fatalf("request=%+v", req)
		}
	}
}
