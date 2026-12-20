package mcp

import (
	"encoding/json"
	"fmt"
	"strings"
	"testing"

	"github.com/mgh3326/handoffkeep/internal/api"
	"github.com/mgh3326/handoffkeep/internal/store"
	gmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

// TestInputSchemaDescriptions lists every registered tool and fails, naming
// the tool and property, when any input schema property at any nesting depth
// has an empty description. The go-sdk derives these descriptions from the
// jsonschema struct tags on every tool input.
func TestInputSchemaDescriptions(t *testing.T) {
	s := newServer(&spyBackend{}, "schema-test", true)
	registerOperatorTools(s, api.Service{Store: &store.Store{}}, principal{})
	registerDotsTools(s, api.Service{Store: &store.Store{}}, principal{})

	a, b := gmcp.NewInMemoryTransports()
	ss, err := s.Connect(t.Context(), a, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	cs, err := gmcp.NewClient(&gmcp.Implementation{Name: "test", Version: "v0"}, nil).Connect(t.Context(), b, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	listed, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	if len(listed.Tools) == 0 {
		t.Fatal("no tools registered")
	}

	for _, tool := range listed.Tools {
		raw, err := json.Marshal(tool.InputSchema)
		if err != nil {
			t.Fatalf("tool %s: marshaling input schema: %v", tool.Name, err)
		}
		var schema map[string]any
		if err := json.Unmarshal(raw, &schema); err != nil {
			t.Fatalf("tool %s: input schema is not JSON: %v", tool.Name, err)
		}
		checkSchemaDescriptions(t, tool.Name, "", schema)
	}
}

func checkSchemaDescriptions(t *testing.T, tool, path string, schema map[string]any) {
	t.Helper()
	if properties, ok := schema["properties"].(map[string]any); ok {
		for name, raw := range properties {
			propertyPath := name
			if path != "" {
				propertyPath = path + "." + name
			}
			property, ok := raw.(map[string]any)
			if !ok {
				t.Errorf("tool %s: input schema property %s is not an object", tool, propertyPath)
				continue
			}
			description, _ := property["description"].(string)
			if strings.TrimSpace(description) == "" {
				t.Errorf("tool %s: input schema property %s has no description", tool, propertyPath)
			}
			checkSchemaDescriptions(t, tool, propertyPath, property)
		}
	}
	if items, ok := schema["items"].(map[string]any); ok {
		checkSchemaDescriptions(t, tool, path+"[]", items)
	}
	for _, keyword := range []string{"$defs", "definitions"} {
		if defs, ok := schema[keyword].(map[string]any); ok {
			for name, raw := range defs {
				if def, ok := raw.(map[string]any); ok {
					checkSchemaDescriptions(t, tool, fmt.Sprintf("%s/%s", keyword, name), def)
				}
			}
		}
	}
	for _, keyword := range []string{"anyOf", "oneOf", "allOf"} {
		if branches, ok := schema[keyword].([]any); ok {
			for i, raw := range branches {
				if branch, ok := raw.(map[string]any); ok {
					checkSchemaDescriptions(t, tool, fmt.Sprintf("%s[%d]", path, i), branch)
				}
			}
		}
	}
}
