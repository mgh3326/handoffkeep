package mcp

import (
	"encoding/json"
	"fmt"
	"regexp"
	"strconv"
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

// TestInputSchemaLimitDescriptions fails when an input description stops
// stating a byte limit from the store constant that enforces it.
func TestInputSchemaLimitDescriptions(t *testing.T) {
	s := newServer(&spyBackend{}, "schema-limit-test", true)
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
	schemas := map[string]map[string]any{}
	for _, tool := range listed.Tools {
		raw, err := json.Marshal(tool.InputSchema)
		if err != nil {
			t.Fatalf("tool %s: marshaling input schema: %v", tool.Name, err)
		}
		var schema map[string]any
		if err := json.Unmarshal(raw, &schema); err != nil {
			t.Fatalf("tool %s: input schema is not JSON: %v", tool.Name, err)
		}
		schemas[tool.Name] = schema
	}

	for _, check := range []struct {
		tool string
		path string
		want string
	}{
		{"dots_reply", "idempotency_key", strconv.Itoa(store.SourceRefMaxBytes)},
		{"agent_reply", "idempotency_key", strconv.Itoa(store.SourceRefMaxBytes)},
		{"decision_ask", "reason", strconv.Itoa(store.DecisionRequestReasonMaxBytes)},
		{"decision_ask", "default_action", strconv.Itoa(store.DecisionRequestActionMaxBytes)},
		{"decision_ask", "default_trigger", strconv.Itoa(store.DecisionRequestActionMaxBytes)},
		{"decision_ask", "refs", strconv.Itoa(store.DecisionRequestMaxRefs)},
		{"decision_ask", "refs", strconv.Itoa(store.DecisionRequestActionMaxBytes)},
		{"decision_ask", "grounds", strconv.Itoa(store.DecisionRequestGroundMaxBytes)},
		{"decision_ask", "question", strconv.Itoa(store.MaxBytes)},
		{"decision_ask", "options[].label", strconv.Itoa(store.DecisionOptionLabelMaxBytes)},
	} {
		description, ok := schemaPropertyDescription(schemas[check.tool], check.path)
		if !ok {
			t.Errorf("tool %s input property %s not found in schema", check.tool, check.path)
			continue
		}
		if !statesNumber(description, check.want) {
			t.Errorf("tool %s input property %s description %q does not state %s", check.tool, check.path, description, check.want)
		}
	}
}

var numberToken = regexp.MustCompile("[0-9]+")

// statesNumber reports whether description states want as a whole number: one
// of its maximal ASCII digit runs equals want exactly.
func statesNumber(description, want string) bool {
	for _, token := range numberToken.FindAllString(description, -1) {
		if token == want {
			return true
		}
	}
	return false
}

func TestStatesNumber(t *testing.T) {
	for _, tc := range []struct {
		name        string
		description string
		want        string
		got         bool
	}{
		{"whole number", "at most 500 bytes", "500", true},
		{"longer number", "at most 5000 bytes", "500", false},
		{"shorter number", "at most 500 bytes", "50", false},
		{"second of two numbers", "10 lines of at most 300 bytes", "300", true},
		{"first of two numbers", "10 lines of at most 300 bytes", "10", true},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := statesNumber(tc.description, tc.want); got != tc.got {
				t.Errorf("statesNumber(%q, %q) = %v, want %v", tc.description, tc.want, got, tc.got)
			}
		})
	}
}

// schemaPropertyDescription returns the description at a dot-separated path of
// input schema properties; a segment ending in [] descends into array items.
func schemaPropertyDescription(schema map[string]any, path string) (string, bool) {
	var node any = schema
	for _, part := range strings.Split(path, ".") {
		obj, ok := node.(map[string]any)
		if !ok {
			return "", false
		}
		properties, _ := obj["properties"].(map[string]any)
		name := strings.TrimSuffix(part, "[]")
		prop, ok := properties[name].(map[string]any)
		if !ok {
			return "", false
		}
		if strings.HasSuffix(part, "[]") {
			node = prop["items"]
		} else {
			node = prop
		}
	}
	obj, ok := node.(map[string]any)
	if !ok {
		return "", false
	}
	description, ok := obj["description"].(string)
	return description, ok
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
