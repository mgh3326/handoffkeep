package mcp

import (
	"context"
	"net/http"
	"net/http/httptest"
	"strconv"
	"sync"
	"testing"

	"github.com/mgh3326/handoffkeep/internal/remote"
	gmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

// limitWire records the limit each fake /v1 request carried.
type limitWire struct {
	mu   sync.Mutex
	seen []string
}

func (w *limitWire) record(path string, limit int) {
	w.mu.Lock()
	defer w.mu.Unlock()
	w.seen = append(w.seen, path+"="+strconv.Itoa(limit))
}

func (w *limitWire) last(t *testing.T) string {
	t.Helper()
	w.mu.Lock()
	defer w.mu.Unlock()
	if len(w.seen) == 0 {
		t.Fatal("fake /v1 saw no accepted request")
	}
	return w.seen[len(w.seen)-1]
}

// fakeQueryLimit refuses a limit the way queryLimit does: absent is the
// default, and anything non-numeric or outside 1..max is 400 invalid_context.
func fakeQueryLimit(w http.ResponseWriter, r *http.Request, def, max int) (int, bool) {
	raw := r.URL.Query().Get("limit")
	if raw == "" {
		return def, true
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 || n > max {
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(http.StatusBadRequest)
		_, _ = w.Write([]byte(`{"error":"invalid_context"}`))
		return 0, false
	}
	return n, true
}

// newLimitFake serves the three read routes behind a queryLimit-style check.
func newLimitFake(t *testing.T) (*httptest.Server, *limitWire) {
	t.Helper()
	wire := &limitWire{}
	mux := http.NewServeMux()
	mux.HandleFunc("/v1/search", func(w http.ResponseWriter, r *http.Request) {
		n, ok := fakeQueryLimit(w, r, 20, 100)
		if !ok {
			return
		}
		wire.record(r.URL.Path, n)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"results":[],"partial":false,"timed_out":false}`))
	})
	mux.HandleFunc("/v1/documents", func(w http.ResponseWriter, r *http.Request) {
		n, ok := fakeQueryLimit(w, r, 100, 1000)
		if !ok {
			return
		}
		wire.record(r.URL.Path, n)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"documents":[]}`))
	})
	mux.HandleFunc("/v1/attachments", func(w http.ResponseWriter, r *http.Request) {
		n, ok := fakeQueryLimit(w, r, 100, 1000)
		if !ok {
			return
		}
		wire.record(r.URL.Path, n)
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{"attachments":[]}`))
	})
	srv := httptest.NewServer(mux)
	t.Cleanup(srv.Close)
	return srv, wire
}

// Over stdio the three read tools normalise limit before the backend call:
// omitted and 0 ask for the default, above the maximum asks for the maximum.
// remote.SearchPage probes one row past a positive limit below the wire cap,
// so search_context's default 20 reaches /v1 as limit=21.
func TestStdioReadToolsNormaliseLimitBeforeV1(t *testing.T) {
	srv, wire := newLimitFake(t)
	cs := connectTestServer(t, NewStdio(remote.Client{URL: srv.URL, Token: "fixture-token"}, "mcp-test"))
	ctx := context.Background()
	for _, tc := range []struct {
		tool, path           string
		args                 map[string]any
		defaultWire, maxWire int
	}{
		{"search_context", "/v1/search", map[string]any{"q": "fixture"}, 21, 100},
		{"list_documents", "/v1/documents", map[string]any{}, 100, 1000},
		{"attachment_list", "/v1/attachments", map[string]any{}, 100, 1000},
	} {
		for _, limit := range []struct {
			name     string
			set      bool
			value    int
			wantWire int
		}{
			{"omitted", false, 0, tc.defaultWire},
			{"zero", true, 0, tc.defaultWire},
			{"above max", true, 5000, tc.maxWire},
		} {
			t.Run(tc.tool+"/"+limit.name, func(t *testing.T) {
				args := map[string]any{}
				for k, v := range tc.args {
					args[k] = v
				}
				if limit.set {
					args["limit"] = limit.value
				}
				res, err := cs.CallTool(ctx, &gmcp.CallToolParams{Name: tc.tool, Arguments: args})
				if err != nil {
					t.Fatalf("%s(%v): %v", tc.tool, args, err)
				}
				if res.IsError {
					t.Fatalf("%s(%v) was refused: %s", tc.tool, args, resultText(res))
				}
				want := tc.path + "=" + strconv.Itoa(limit.wantWire)
				if got := wire.last(t); got != want {
					t.Fatalf("fake /v1 saw %q, want %q", got, want)
				}
			})
		}
	}
}
