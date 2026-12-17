package main

import (
	"bytes"
	"log"
	"maps"
	"strings"
	"testing"
)

func TestMCPAccessFromEnv(t *testing.T) {
	for _, tc := range []struct {
		name              string
		team, aud, emails string
		wantConfigured    bool
	}{
		{"missing all", "", "", "", false},
		{"missing audience", "team.example", "", "operator@example.com", false},
		{"missing allowlist", "team.example", "mcp-aud", "", false},
		{"complete", "team.example", "mcp-aud", "operator@example.com", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HANDOFFKEEP_MCP_CF_TEAM_DOMAIN", tc.team)
			t.Setenv("HANDOFFKEEP_MCP_CF_AUD", tc.aud)
			t.Setenv("HANDOFFKEEP_MCP_ALLOWED_EMAILS", tc.emails)
			access, _, err := mcpAccessFromEnv()
			if err != nil {
				t.Fatal(err)
			}
			if configured := access != nil; configured != tc.wantConfigured {
				t.Fatalf("configured=%v want %v", configured, tc.wantConfigured)
			}
		})
	}
}

func TestMCPAccessServicesFromEnv(t *testing.T) {
	const primary, duet, muse, pickle, gemini = "fixture-primary", "fixture-duet", "fixture-muse", "fixture-pickle", "fixture-gemini"
	for _, tc := range []struct {
		name                       string
		duet, muse, pickle, gemini string
		want                       map[string]string
		names                      string
		duplicate                  bool
	}{
		{"primary only", "", "", "", "", map[string]string{primary: "dots"}, "dots", false},
		{"five services", duet, muse, pickle, gemini, map[string]string{primary: "dots", duet: "duet", muse: "muse", pickle: "pickle", gemini: "gemini"}, "dots,duet,muse,pickle,gemini", false},
		{"extra matches primary", " " + primary + " ", muse, pickle, "", map[string]string{primary: "dots"}, "dots", true},
		{"two extras match", duet, muse, duet, "", map[string]string{primary: "dots"}, "dots", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("HANDOFFKEEP_MCP_CF_TEAM_DOMAIN", "team")
			t.Setenv("HANDOFFKEEP_MCP_CF_AUD", primary)
			t.Setenv("HANDOFFKEEP_MCP_ALLOWED_EMAILS", "operator")
			t.Setenv("HANDOFFKEEP_MCP_CF_AUD_DUET", tc.duet)
			t.Setenv("HANDOFFKEEP_MCP_CF_AUD_MUSE", tc.muse)
			t.Setenv("HANDOFFKEEP_MCP_CF_AUD_PICKLE", tc.pickle)
			t.Setenv("HANDOFFKEEP_MCP_CF_AUD_GEMINI", tc.gemini)

			var logs bytes.Buffer
			previous := log.Writer()
			log.SetOutput(&logs)
			t.Cleanup(func() { log.SetOutput(previous) })
			access, services, err := mcpAccessFromEnv()
			if err != nil || access == nil || !maps.Equal(services, tc.want) {
				t.Fatalf("services=%v configured=%v err=%v, want %v", services, access != nil, err, tc.want)
			}
			output := logs.String()
			if !strings.Contains(output, "mcp.access enabled services="+tc.names+"\n") {
				t.Fatalf("unexpected service log %q", output)
			}
			if strings.Contains(output, "mcp.access_services disabled reason=duplicate_aud") != tc.duplicate {
				t.Fatalf("unexpected duplicate log %q", output)
			}
			for _, aud := range []string{primary, duet, muse, pickle, gemini} {
				if strings.Contains(output, aud) {
					t.Fatalf("log exposes a configured audience: %q", output)
				}
			}
		})
	}
}
