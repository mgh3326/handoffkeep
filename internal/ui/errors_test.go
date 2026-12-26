package ui

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/http/httptest"
	"reflect"
	"testing"

	"github.com/jackc/pgx/v5/pgconn"

	"github.com/mgh3326/handoffkeep/internal/api"
	"github.com/mgh3326/handoffkeep/internal/guard"
	"github.com/mgh3326/handoffkeep/internal/store"
)

// A console code is the sentinel's own text, as in internal/api, and a row
// that /v1 already names would let the two surfaces drift apart.
func TestConsoleErrorRulesAddOnlyWhatV1Lacks(t *testing.T) {
	r := httptest.NewRequest(http.MethodPost, "/ui/api/x", nil)
	for _, rule := range consoleErrorRules {
		if rule.code != rule.err.Error() {
			t.Errorf("sentinel %q answers %q; make the wire code the sentinel's text", rule.err, rule.code)
		}
		if answer, known := api.AnswerError(r, rule.err); known {
			t.Errorf("sentinel %q is already answered by internal/api (%v); drop the console row", rule.err, answer.Body)
		}
	}
}

func TestWriteStoreError(t *testing.T) {
	dial := &net.OpError{Op: "dial", Err: errors.New("connection refused")}
	lost := &net.OpError{Op: "read", Err: errors.New("connection reset")}
	secret := guard.Reject("see ghp_" + "aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa")
	if secret == nil {
		t.Fatal("the fixture is not secret-like")
	}
	pattern, _ := guard.SecretPattern(secret)
	for _, tc := range []struct {
		name     string
		method   string
		err      error
		status   int
		body     map[string]any
		internal bool
	}{
		{"shared rule", http.MethodPost, store.ErrTaskNotFound, 404, map[string]any{"error": "not_found"}, false},
		{"shared rule, legacy code", http.MethodPost, store.ErrDecisionRecordNotOpen, 409, map[string]any{"error": "decision_request_not_open"}, false},
		{"shared rule with a reason", http.MethodPost, fmt.Errorf("%w: words are empty", store.ErrOrderInvalid), 400, map[string]any{"error": "order_invalid", "reason": "words are empty"}, false},
		{"plain task refusal", http.MethodPost, store.ErrInvalidTaskRelane, 400, map[string]any{"error": "invalid_context"}, false},
		{"console rule", http.MethodPost, store.ErrTaskCommentTooLong, 413, map[string]any{"error": "comment_too_long"}, false},
		{"secret", http.MethodPost, secret, 400, map[string]any{"error": "secret_like_content", "pattern": pattern}, false},
		{"unreachable", http.MethodPost, dial, 503, map[string]any{"error": "store_unavailable"}, true},
		{"lost on a write", http.MethodPost, lost, 503, map[string]any{"error": "store_outcome_unknown"}, true},
		{"lost on a read", http.MethodGet, lost, 503, map[string]any{"error": "store_unavailable"}, true},
		{"query failure", http.MethodGet, &pgconn.PgError{Code: "42703"}, 500, map[string]any{"error": "internal_error"}, true},
		{"deadline", http.MethodGet, context.DeadlineExceeded, 500, map[string]any{"error": "internal_error"}, true},
		{"unnamed", http.MethodPost, errors.New("surprise"), 500, map[string]any{"error": "internal_error"}, true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			rec := httptest.NewRecorder()
			internal := writeStoreError(rec, httptest.NewRequest(tc.method, "/ui/api/x", nil), tc.err)
			var body map[string]any
			if err := json.Unmarshal(rec.Body.Bytes(), &body); err != nil {
				t.Fatal(err)
			}
			if rec.Code != tc.status || !reflect.DeepEqual(body, tc.body) || internal != tc.internal {
				t.Fatalf("%d %v internal=%v, want %d %v internal=%v", rec.Code, body, internal, tc.status, tc.body, tc.internal)
			}
		})
	}
}
