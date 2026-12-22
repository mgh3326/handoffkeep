package mcp

import (
	"strings"
	"testing"
)

// The search_context description states the default scope's documents, the
// scope=tasks switch, conditional task_search filters and the truncation
// meaning, while keeping snippet, get_document, partial and timed_out.
func TestSearchContextDescription(t *testing.T) {
	cs := connectTestServer(t, NewStdio(&spyBackend{}, "mcp-test"))
	list, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var desc string
	for _, tool := range list.Tools {
		if tool.Name == "search_context" {
			desc = tool.Description
		}
	}
	if desc == "" {
		t.Fatal("search_context is not registered")
	}
	for _, want := range []string{
		"the default scope finds documents",
		"scope=tasks",
		"snippet",
		"get_document",
		"truncated: true",
		"more rows matched than were returned",
		"partial",
		"timed_out",
	} {
		if !strings.Contains(desc, want) {
			t.Errorf("search_context description lacks %q: %q", want, desc)
		}
	}
	if strings.Contains(strings.ToLower(desc), "default scope finds tasks") {
		t.Errorf("search_context description says the default scope finds tasks: %q", desc)
	}
	mentions := 0
	for _, sentence := range strings.Split(desc, ". ") {
		if !strings.Contains(sentence, "task_search") {
			continue
		}
		mentions++
		for _, want := range []string{"listed", "state", "lane", "project"} {
			if !strings.Contains(sentence, want) {
				t.Errorf("task_search sentence lacks %q: %q", want, sentence)
			}
		}
	}
	if mentions != 1 {
		t.Errorf("task_search named in %d sentences, want 1 conditional sentence: %q", mentions, desc)
	}
}
