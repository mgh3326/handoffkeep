package remote

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mgh3326/handoffkeep/internal/store"
)

// A 503 store_unavailable answer decodes into an HTTPError that carries the
// code and the request_id the server logged, and ErrorCode and ErrorRequestID
// read them.
func TestStoreUnavailableCarriesCodeAndRequestID(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "store_unavailable", "request_id": "req-41"})
	}))
	defer server.Close()
	c := Client{URL: server.URL, Token: "t"}
	_, err := c.ApplyTaskEvent(context.Background(), store.TaskSourceEvent{Source: "mergewake.review"})
	if err == nil {
		t.Fatal("expected error, got nil")
	}
	if ErrorCode(err) != CodeStoreUnavailable || CodeStoreUnavailable != "store_unavailable" {
		t.Fatalf("ErrorCode = %q, want %q", ErrorCode(err), CodeStoreUnavailable)
	}
	if got := ErrorRequestID(err); got != "req-41" {
		t.Fatalf("ErrorRequestID = %q, want req-41", got)
	}
}
