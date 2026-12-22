package mcp

import (
	"reflect"
	"regexp"
	"testing"
	"time"

	"github.com/mgh3326/handoffkeep/internal/store"
)

// TestLaneLookNoticeExampleMatchesTheIssuedID keeps the notice example in the
// lane_look schema an id the store both issues and accepts.
func TestLaneLookNoticeExampleMatchesTheIssuedID(t *testing.T) {
	field, ok := reflect.TypeOf(laneLookInput{}).FieldByName("Notice")
	if !ok {
		t.Fatal("laneLookInput has no Notice field")
	}
	m := regexp.MustCompile(`Example: (\S+)\.$`).FindStringSubmatch(field.Tag.Get("jsonschema"))
	if m == nil {
		t.Fatalf("notice description has no example: %s", field.Tag.Get("jsonschema"))
	}
	lane, hash, ok := store.ParseLaneCheckEventID(m[1])
	if !ok {
		t.Fatalf("the store refuses the example %q", m[1])
	}
	shape := regexp.MustCompile(`-e[0-9]+-[0-9]+$`)
	if issued := store.LaneCheckEventID(lane, hash, 1, time.Now().UTC()); !shape.MatchString(issued) || !shape.MatchString(m[1]) {
		t.Fatalf("example %q and issued id %q differ in form", m[1], issued)
	}
}
