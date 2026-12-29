package store

import "testing"

// The milestone task order names every current state exactly once, so no task
// sorts after the rest by accident. This needs no database.
func TestMilestoneTaskOrderCoversEveryState(t *testing.T) {
	seen := map[string]int{}
	for i, state := range milestoneTaskOrder {
		if prev, dup := seen[state]; dup {
			t.Fatalf("state %s appears at %d and %d", state, prev, i)
		}
		seen[state] = i
	}
	for _, state := range TaskStates() {
		if _, ok := seen[state]; !ok {
			t.Fatalf("state %s is missing from milestoneTaskOrder", state)
		}
	}
	if len(milestoneTaskOrder) != len(TaskStates()) {
		t.Fatalf("milestoneTaskOrder has %d states, TaskStates has %d", len(milestoneTaskOrder), len(TaskStates()))
	}
}
