//go:build mysql

package store

import (
	"bytes"
	"context"
	"fmt"
	"log"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"

	"github.com/mgh3326/handoffkeep/internal/telemetry"
	"github.com/mgh3326/handoffkeep/internal/testdb"
)

// The same read counts the same on both engines, with the real drivers: a
// statement with arguments is prepared first on MySQL and still counts once,
// and BEGIN and ROLLBACK count as pgx's statements do.
func TestMySQLQueryCountMatchesPostgres(t *testing.T) {
	my, err := Open(t.Context(), testdb.MySQLDatabase(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(my.Close)
	for name, s := range map[string]*Store{"postgres": schemaStore(t, "query_hook"), "mysql": my} {
		task, err := s.CreateTask(t.Context(), Task{Lane: "query-hook", Title: "statement count", Kind: "implement", CreatedBy: "query-hook-test", Project: projectPtr(testProjectName)})
		if err != nil {
			t.Fatalf("%s: %v", name, err)
		}
		count := func(read func(context.Context) error) int {
			ctx, n := telemetry.WithQueryCount(t.Context())
			if err := read(ctx); err != nil {
				t.Fatalf("%s: %v", name, err)
			}
			return n.Count()
		}
		// One QueryRow outside a transaction.
		if got := count(func(ctx context.Context) error {
			_, _, err := s.GetDocument(ctx, "query-hook/none")
			return err
		}); got != 1 {
			t.Fatalf("%s: GetDocument count=%d, want 1", name, got)
		}
		// BEGIN, a QueryRow, a Query and ROLLBACK.
		if got := count(func(ctx context.Context) error {
			_, err := s.ListTaskComments(ctx, task.ID, 0, 10)
			return err
		}); got != 4 {
			t.Fatalf("%s: ListTaskComments count=%d, want 4", name, got)
		}
	}
}

// A request that runs more statements than the budget on a MySQL store raises
// the alarm of the telemetry handler.
func TestMySQLRequestOverQueryBudgetRaisesTheAlarm(t *testing.T) {
	s, err := Open(t.Context(), testdb.MySQLDatabase(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	mux := http.NewServeMux()
	mux.HandleFunc("GET /v1/test/many", func(w http.ResponseWriter, r *http.Request) {
		for range telemetry.QueryBudget + 1 {
			if _, _, err := s.GetDocument(r.Context(), "query-hook/none"); err != nil {
				http.Error(w, "read failed", http.StatusInternalServerError)
				return
			}
		}
	})
	var logs bytes.Buffer
	log.SetOutput(&logs)
	defer log.SetOutput(os.Stderr)
	w := httptest.NewRecorder()
	(&telemetry.Monitor{}).Handler(mux).ServeHTTP(w, httptest.NewRequest(http.MethodGet, "/v1/test/many", nil))
	log.SetOutput(os.Stderr)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d", w.Code)
	}
	want := fmt.Sprintf(`db.query_budget_exceeded route="/v1/test/many" count=%d budget=%d`, telemetry.QueryBudget+1, telemetry.QueryBudget)
	if got := logs.String(); !strings.Contains(got, want) {
		t.Fatalf("log %q, want a line with %q", got, want)
	}
}
