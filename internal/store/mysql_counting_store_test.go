package store

import (
	"reflect"
	"strings"
	"testing"
)

// The counting store sees each statement the store sends once, with its
// arguments, and no transaction begin or commit: one read outside a
// transaction, the two of a read inside one, and one in a snapshot, whose
// begin and commit are statements of their own.
func TestMySQLCountingStoreCountsStatements(t *testing.T) {
	s, counter := mysqlCountingStore(t)
	ctx := t.Context()
	task, err := s.CreateTask(ctx, Task{Lane: "counting", Title: "counted", Kind: "implement", CreatedBy: "counting-test", Project: projectPtr(testProjectName)})
	if err != nil {
		t.Fatal(err)
	}
	counter.Reset()

	if _, found, err := s.GetDocument(ctx, "counting/none"); err != nil || found {
		t.Fatalf("GetDocument found=%t err=%v", found, err)
	}
	if _, err := s.ListTaskComments(ctx, task.ID, 0, 10); err != nil {
		t.Fatal(err)
	}
	tx, err := s.beginSnapshotA5(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(ctx)
	var echo int
	if err := tx.QueryRow(ctx, `SELECT ?`, 7).Scan(&echo); err != nil || echo != 7 {
		t.Fatalf("snapshot read = %d, %v", echo, err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}

	want := []struct {
		sql  string
		args []any
	}{
		{"FROM documents", []any{"counting/none"}},
		{"SELECT EXISTS(SELECT 1 FROM tasks", []any{task.ID}},
		{"FROM task_comments", []any{task.ID, int64(0), int64(10)}},
		{"SELECT ?", []any{int64(7)}},
	}
	got := counter.StatementsMatching("")
	if counter.QueryCount() != int64(len(want)) || len(got) != len(want) {
		t.Fatalf("count=%d statements=%+v, want %d", counter.QueryCount(), got, len(want))
	}
	for i, w := range want {
		if !strings.Contains(got[i].SQL, w.sql) || !reflect.DeepEqual(got[i].Args, w.args) {
			t.Fatalf("statement %d = %q %#v, want %q %#v", i, got[i].SQL, got[i].Args, w.sql, w.args)
		}
	}
}
