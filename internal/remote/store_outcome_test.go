package remote

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mgh3326/handoffkeep/internal/store"
)

// The two store codes of hk 8190 decode from their 503 answers the way
// store_unavailable does: ErrorCode and ErrorRequestID read them from the
// HTTPError, and each code is the constant the CLI branches on.
func TestStoreOutcomeCodesDecode(t *testing.T) {
	for _, tc := range []struct {
		code string
		want string
	}{
		{CodeStoreOutcomeUnknown, "store_outcome_unknown"},
		{CodeStoreRetryable, "store_retryable"},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": tc.want, "request_id": "req-52"})
		}))
		c := Client{URL: server.URL, Token: "t"}
		_, err := c.ApplyTaskEvent(context.Background(), store.TaskSourceEvent{Source: "mergewake.review"})
		server.Close()
		if err == nil {
			t.Fatalf("%s: expected error, got nil", tc.want)
		}
		if ErrorCode(err) != tc.code || tc.code != tc.want {
			t.Fatalf("ErrorCode = %q, want %q", ErrorCode(err), tc.want)
		}
		if got := ErrorRequestID(err); got != "req-52" {
			t.Fatalf("ErrorRequestID = %q, want req-52", got)
		}
	}
}
