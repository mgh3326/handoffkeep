package store

import (
	"context"
	"errors"
	"testing"
)

func TestCreateTaskRejectsDiscussionLane(t *testing.T) {
	project := "handoffkeep"
	x := Task{Lane: LaneDiscussion, Title: "ordinary task", Kind: "fix", CreatedBy: "tester", Project: &project}
	for name, create := range map[string]func() (Task, error){
		"unchecked": func() (Task, error) { return (&Store{}).CreateTask(context.Background(), x) },
		"checked": func() (Task, error) {
			return (&Store{}).CreateTaskChecked(context.Background(), x, DuplicateCheck{New: true})
		},
	} {
		if _, err := create(); !errors.Is(err, ErrDiscussionLaneReserved) || err.Error() != "invalid_context: lane discussion is reserved; set discussion: true" {
			t.Errorf("%s CreateTask error=%v, want reserved-lane refusal", name, err)
		}
	}
}
