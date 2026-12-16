package store

import (
	"slices"
	"testing"
)

func TestMCPServices(t *testing.T) {
	got := MCPServices()
	if !slices.Equal(got, []string{"dots", "duet", "muse", "pickle"}) {
		t.Fatalf("MCPServices() = %v, want [dots duet muse pickle]", got)
	}
	got[0] = "changed"
	if again := MCPServices(); again[0] != "dots" {
		t.Fatalf("MCPServices() shares its backing array: %v", again)
	}
}

func TestValidMCPService(t *testing.T) {
	for _, service := range []string{"dots", "duet", "muse", "pickle"} {
		if !ValidMCPService(service) {
			t.Fatalf("ValidMCPService(%q) = false, want true", service)
		}
	}
	for _, service := range []string{"", "Dots", "claude", "operator:x"} {
		if ValidMCPService(service) {
			t.Fatalf("ValidMCPService(%q) = true, want false", service)
		}
	}
}
