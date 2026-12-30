package mcp

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/mgh3326/handoffkeep/internal/remote"
)

// Over stdio the 410 attachment_archived answer becomes the same archived
// tool answer as the HTTP server's; 404 and 500 keep their existing errors.
func TestAttachmentArchivedOverStdio(t *testing.T) {
	archived := strings.Repeat("a", 64)
	missing := strings.Repeat("b", 64)
	failing := strings.Repeat("c", 64)
	const location = "fleet-artifacts/archive/tasks/7/attachments/a.txt"
	const driveURL = "https://drive.google.com/file/d/1AbCdEfGhIjKlMnOpQrStUv/view"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		switch r.URL.Path {
		case "/v1/attachments/" + archived:
			w.WriteHeader(http.StatusGone)
			_, _ = w.Write([]byte(`{"error":"attachment_archived","sha256":"` + archived + `","location":"` + location + `","drive_url":"` + driveURL + `"}`))
		case "/v1/attachments/" + missing:
			w.WriteHeader(http.StatusNotFound)
			_, _ = w.Write([]byte(`{"error":"not_found"}`))
		case "/v1/attachments/" + failing:
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"error":"internal_error"}`))
		default:
			http.NotFound(w, r)
		}
	}))
	defer srv.Close()
	cs := connectTestServer(t, NewStdio(remote.Client{URL: srv.URL, Token: "fixture-token"}, "mcp-test"))

	for _, tool := range []string{"attachment_get_url", "attachment_read"} {
		t.Run(tool+"/archived", func(t *testing.T) {
			out, err := attachmentCall(t, cs, tool, map[string]any{"sha256": archived})
			if err != nil {
				t.Fatalf("%s refused an archived blob: %v", tool, err)
			}
			if out["archived"] != true || out["sha256"] != archived || out["location"] != location || out["drive_url"] != driveURL {
				t.Fatalf("%s archived answer %v", tool, out)
			}
		})
		presentErrors := map[string]map[string]string{
			"attachment_get_url": {"404": "attachment_url_failed", "500": "attachment_url_failed"},
			"attachment_read":    {"404": "not_found", "500": "internal_error"},
		}[tool]
		for name, sha := range map[string]string{"404": missing, "500": failing} {
			t.Run(tool+"/"+name, func(t *testing.T) {
				_, err := attachmentCall(t, cs, tool, map[string]any{"sha256": sha})
				if err == nil {
					t.Fatalf("%s succeeded on a %s answer", tool, name)
				}
				if !strings.Contains(err.Error(), presentErrors[name]) {
					t.Fatalf("%s %s error=%q want %q", tool, name, err.Error(), presentErrors[name])
				}
			})
		}
	}
}
