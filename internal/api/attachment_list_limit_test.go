package api

import (
	"net/http"
	"testing"

	"github.com/mgh3326/handoffkeep/internal/attachments"
)

// GET /v1/attachments reads limit: absent or below 1 is 100, above 1000 is
// 1000, and a non-integer is 400 invalid_context.
func TestAttachmentListLimit(t *testing.T) {
	h, db, _ := archiveTestServer(t, attachments.ArchiveModeOff)
	for _, tc := range []struct {
		name  string
		query string
		want  int
	}{
		{"absent", "", 100},
		{"zero", "?limit=0", 100},
		{"negative", "?limit=-5", 100},
		{"given", "?limit=7", 7},
		{"above max", "?limit=5000", 1000},
	} {
		t.Run(tc.name, func(t *testing.T) {
			db.lastListLimit = 0
			status, body := uploadCall(t, h, http.MethodGet, "/v1/attachments"+tc.query, "node-token", nil)
			if status != http.StatusOK {
				t.Fatalf("status=%d body=%v", status, body)
			}
			if db.lastListLimit != tc.want {
				t.Fatalf("limit=%d want %d", db.lastListLimit, tc.want)
			}
		})
	}
	t.Run("not an integer", func(t *testing.T) {
		status, body := uploadCall(t, h, http.MethodGet, "/v1/attachments?limit=x", "node-token", nil)
		if status != http.StatusBadRequest || body["error"] != "invalid_context" {
			t.Fatalf("status=%d body=%v", status, body)
		}
	})
}
