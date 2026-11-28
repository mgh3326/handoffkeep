package store

import (
	"fmt"
	"testing"
)

// Dialect-neutral check of the task list order (hk 7170): priority 1, 2, 3,
// 4, ... first and 0 last, equal priority by created_at then id. Runs on both
// PostgreSQL and MySQL through the shared case table, each case on a fresh
// database.

func init() {
	registerTaskAreaCase("core/priority-rank-order", casePriorityRankOrder)
}

func casePriorityRankOrder(t *testing.T, s *Store) {
	ctx := t.Context()
	project := coreProject(t, s, "core-rank")
	lane := "core-rank-lane"
	// Created in this order; the expected list is given by title below.
	seeds := []struct {
		title    string
		priority int
	}{
		{"p0 first created", 0},
		{"p3", 3},
		{"p1 first created", 1},
		{"p4", 4},
		{"p2", 2},
		{"p1 second created", 1},
		{"p0 second created", 0},
	}
	for _, x := range seeds {
		if _, err := s.CreateTask(ctx, Task{Lane: lane, Title: x.title, Kind: "implement", Priority: x.priority, CreatedBy: "tester", Project: project}); err != nil {
			t.Fatalf("create %q: %v", x.title, err)
		}
	}
	want := []string{
		"p1 first created", "p1 second created",
		"p2", "p3", "p4",
		"p0 first created", "p0 second created",
	}
	got, err := s.ListTasksFiltered(ctx, TaskQuery{Lane: lane, Limit: 100})
	if err != nil {
		t.Fatal(err)
	}
	if titles := taskTitles(got); fmt.Sprint(titles) != fmt.Sprint(want) {
		t.Fatalf("lane list order = %v, want %v", titles, want)
	}
	// The default order holds for a page that stops early too.
	page, err := s.ListTasksFiltered(ctx, TaskQuery{Lane: lane, Limit: 3})
	if err != nil {
		t.Fatal(err)
	}
	if titles := taskTitles(page); fmt.Sprint(titles) != fmt.Sprint(want[:3]) {
		t.Fatalf("first page = %v, want %v", titles, want[:3])
	}
}

func taskTitles(tasks []Task) []string {
	out := make([]string, 0, len(tasks))
	for _, x := range tasks {
		out = append(out, x.Title)
	}
	return out
}
