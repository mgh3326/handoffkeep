package store

import (
	"errors"
	"slices"
	"testing"
)

func TestMCPServices(t *testing.T) {
	got := MCPServices()
	if !slices.Equal(got, []string{"dots", "duet", "muse", "pickle", "gemini"}) {
		t.Fatalf("MCPServices() = %v, want [dots duet muse pickle gemini]", got)
	}
	got[0] = "changed"
	if again := MCPServices(); again[0] != "dots" {
		t.Fatalf("MCPServices() shares its backing array: %v", again)
	}
}

func TestValidMCPService(t *testing.T) {
	for _, service := range []string{"dots", "duet", "muse", "pickle", "gemini"} {
		if !ValidMCPService(service) {
			t.Fatalf("ValidMCPService(%q) = false, want true", service)
		}
	}
	for _, service := range []string{"", "Dots", "Gemini", "claude", "operator:x"} {
		if ValidMCPService(service) {
			t.Fatalf("ValidMCPService(%q) = true, want false", service)
		}
	}
}

func TestMCPWriteValidateService(t *testing.T) {
	for _, tc := range []struct {
		name, service, author string
		want                  error
	}{
		{name: "bearer actor", author: "client-x"},
		{name: "bearer actor matching service", author: "dots"},
		{name: "matching service", service: "duet", author: "duet"},
		{name: "mismatched service", service: "duet", author: "dots", want: ErrInvalidMCPWrite},
		{name: "unknown service", service: "claude", author: "claude", want: ErrInvalidMCPWrite},
	} {
		t.Run(tc.name, func(t *testing.T) {
			write := MCPWrite{
				Tool: "task_comment", Actor: "tester", Channel: "mcp",
				Service: tc.service, Author: tc.author,
			}
			if err := write.validate(); !errors.Is(err, tc.want) {
				t.Fatalf("validate() = %v, want %v", err, tc.want)
			}
		})
	}
}
