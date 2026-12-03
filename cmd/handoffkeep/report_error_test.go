package main

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"

	"github.com/mgh3326/handoffkeep/internal/remote"
	"github.com/mgh3326/handoffkeep/internal/store"
)

// A 503 store_unavailable from the server prints one stderr line that names
// the request_id; any other failure prints as it always did.
func TestReportErrorStoreUnavailableLine(t *testing.T) {
	server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusServiceUnavailable)
		_ = json.NewEncoder(w).Encode(map[string]string{"error": "store_unavailable", "request_id": "req-7"})
	}))
	defer server.Close()
	c := remote.Client{URL: server.URL, Token: "t"}
	_, err := c.ApplyTaskEvent(context.Background(), store.TaskSourceEvent{Source: "mergewake.review"})
	var out bytes.Buffer
	reportError(&out, err)
	if want := "handoffkeep: hk database unavailable (request_id=req-7)\n"; out.String() != want {
		t.Fatalf("stderr = %q, want %q", out.String(), want)
	}

	out.Reset()
	reportError(&out, errors.New("boom"))
	if want := "handoffkeep: boom\n"; out.String() != want {
		t.Fatalf("stderr = %q, want %q", out.String(), want)
	}
}

// The two store codes of hk 8190 each print their own line with the request_id:
// a write whose outcome is unknown tells the operator to check before retrying,
// and a rolled-back transaction says nothing was stored.
func TestReportErrorStoreOutcomeLines(t *testing.T) {
	for _, tc := range []struct {
		code string
		want string
	}{
		{"store_outcome_unknown", "handoffkeep: hk database connection lost during the write; check whether it was stored before retrying (request_id=req-8)\n"},
		{"store_retryable", "handoffkeep: hk database busy, nothing stored; retry (request_id=req-8)\n"},
	} {
		server := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
			w.Header().Set("Content-Type", "application/json")
			w.WriteHeader(http.StatusServiceUnavailable)
			_ = json.NewEncoder(w).Encode(map[string]string{"error": tc.code, "request_id": "req-8"})
		}))
		c := remote.Client{URL: server.URL, Token: "t"}
		_, err := c.ApplyTaskEvent(context.Background(), store.TaskSourceEvent{Source: "mergewake.review"})
		server.Close()
		var out bytes.Buffer
		reportError(&out, err)
		if out.String() != tc.want {
			t.Fatalf("%s: stderr = %q, want %q", tc.code, out.String(), tc.want)
		}
	}
}
