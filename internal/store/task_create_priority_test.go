package store

import (
	"context"
	"errors"
	"math"
	"testing"
)

// TestCreateTaskRefusesPriorityOutsideRange pins the create rule to the one
// set-priority, set-priority-direct and the MCP update already apply: a
// priority is 0..math.MaxInt32, and a value outside it is refused with
// ErrInvalidTaskPriority (the API's invalid_task_priority).
func TestCreateTaskRefusesPriorityOutsideRange(t *testing.T) {
	s, _ := searchTestStore(t)
	ctx := context.Background()
	lane := taskProjectLane(t)
	create := func(priority int) (Task, error) {
		return s.CreateTask(ctx, Task{Lane: lane, Title: "create priority", Kind: "implement", CreatedBy: "test", Project: projectPtr("experiment"), Priority: priority})
	}

	if _, err := create(-1); !errors.Is(err, ErrInvalidTaskPriority) {
		t.Fatalf("priority -1: err = %v, want ErrInvalidTaskPriority", err)
	}
	if _, err := create(math.MaxInt32 + 1); !errors.Is(err, ErrInvalidTaskPriority) {
		t.Fatalf("priority MaxInt32+1: err = %v, want ErrInvalidTaskPriority", err)
	}
	for _, p := range []int{0, 1, 2, 3, 4, math.MaxInt32} {
		x, err := create(p)
		if err != nil {
			t.Fatalf("priority %d: %v", p, err)
		}
		if x.Priority != p {
			t.Fatalf("priority %d: stored %d", p, x.Priority)
		}
	}
}

// TestCheckTaskPriorityRange is the store-free half of the rule: it runs
// without a database, so the boundary values are checked on every host.
func TestCheckTaskPriorityRange(t *testing.T) {
	for _, p := range []int{-1, -1 << 31, math.MaxInt32 + 1} {
		if err := checkTaskPriority(p); !errors.Is(err, ErrInvalidTaskPriority) {
			t.Fatalf("priority %d: err = %v, want ErrInvalidTaskPriority", p, err)
		}
	}
	for _, p := range []int{0, 1, 4, math.MaxInt32} {
		if err := checkTaskPriority(p); err != nil {
			t.Fatalf("priority %d: %v", p, err)
		}
	}
}
