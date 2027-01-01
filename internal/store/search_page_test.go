package store

import (
	"context"
	"reflect"
	"testing"
	"time"
)

func TestSearchPageOrdersScopesAndMarksTruncatedTies(t *testing.T) {
	s := mysqlSchemaStore(t)
	ctx := context.Background()
	createdAt := time.Date(2026, time.January, 1, 0, 0, 0, 0, time.UTC)
	for _, key := range []string{"a-doc-orderprobe", "z-doc-orderprobe"} {
		mysqlSetupExec(t, s, "INSERT INTO documents(`key`,kind,session,job,body,sha256,created_by,created_at,updated_at) VALUES(?,'note','lane-a','', 'docorderprobe body','sha','test',?,?)", key, createdAt, createdAt)
	}
	// Two documents and a page of one: MySQL reads documents newest first by id,
	// so the one written second is the page, the other is cut, and the row is
	// marked truncated.
	got, err := s.Search(ctx, "orderprobe", "all", "", 1)
	if err != nil {
		t.Fatal(err)
	}
	want := []string{"docs:z-doc-orderprobe"}
	keys := make([]string, 0, len(got))
	for _, row := range got {
		keys = append(keys, row.Scope+":"+row.Title)
		if !row.CreatedAt.Equal(createdAt) {
			t.Errorf("%s created_at=%s, want %s", row.Title, row.CreatedAt, createdAt)
		}
		if !row.Truncated {
			t.Errorf("%s: truncated page row was not marked", row.Title)
		}
	}
	if !reflect.DeepEqual(keys, want) {
		t.Fatalf("ordered page=%v, want %v", keys, want)
	}
}
