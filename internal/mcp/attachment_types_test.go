package mcp

import (
	"strings"
	"testing"

	"github.com/mgh3326/handoffkeep/internal/api"
	"github.com/mgh3326/handoffkeep/internal/attachments"
)

// The upload tools state the list the server enforces, not a built-in one.
func TestUploadToolsNameTheServersOwnTypes(t *testing.T) {
	service := api.Service{Attachments: &attachments.Manager{Enabled: true, Config: attachments.Config{Allow: map[string]bool{"video/mp4": true, "audio/wav": true}}}}
	cs := connectTestServer(t, New(service, "mcp-test"))
	tools, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	seen := 0
	for _, tool := range tools.Tools {
		if tool.Name != "attachment_put" && tool.Name != "attachment_upload_begin" {
			continue
		}
		seen++
		if !strings.Contains(tool.Description, "This server accepts these types: audio/wav, video/mp4. ") {
			t.Errorf("%s does not state the server's list: %s", tool.Name, tool.Description)
		}
		if strings.Contains(tool.Description, "application/pdf") {
			t.Errorf("%s names a type this server refuses", tool.Name)
		}
	}
	if seen != 2 {
		t.Fatalf("saw %d upload tools, want 2", seen)
	}
}
