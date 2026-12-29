package mcp

import (
	"testing"

	"github.com/mgh3326/handoffkeep/internal/store"
	"github.com/mgh3326/handoffkeep/internal/testdb"
)

// taskPageOut is task_list's paged answer: the page, whether it was cut, and
// the cursor of the next page.
type taskPageOut struct {
	Tasks      []taskSummaryOut `json:"tasks"`
	Truncated  bool             `json:"truncated"`
	NextCursor string           `json:"next_cursor"`
}

type milestonesOut struct {
	Milestones []store.MilestoneSummary `json:"milestones"`
}

func TestMilestonesListAndTaskListMilestoneFilter(t *testing.T) {
	_, url := testdb.Schema(t, "mcp_milestones")
	ctx := t.Context()
	st, err := store.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	mileProject := "mcp-mile"
	if _, err := st.AddTaskProject(ctx, mileProject, "tester"); err != nil {
		t.Fatal(err)
	}
	m, err := st.CreateMilestone(ctx, store.ProjectMilestone{Project: mileProject, Name: "one"})
	if err != nil {
		t.Fatal(err)
	}
	for _, title := range []string{"in one first", "in one second"} {
		if _, err := st.CreateTask(ctx, store.Task{Lane: "mcp-mile-lane", Title: title, Kind: "implement", CreatedBy: "tester", Project: &mileProject, MilestoneID: &m.ID}); err != nil {
			t.Fatal(err)
		}
	}
	if _, err := st.CreateTask(ctx, store.Task{Lane: "mcp-mile-lane", Title: "outside", Kind: "implement", CreatedBy: "tester", Project: &mileProject}); err != nil {
		t.Fatal(err)
	}

	session := newMetaSession(t, st)
	listed := callTool[milestonesOut](t, session, "milestones_list", map[string]any{"project": mileProject})
	if len(listed.Milestones) != 1 || listed.Milestones[0].ID != m.ID || listed.Milestones[0].Tasks.Open != 2 {
		t.Fatalf("milestones_list = %+v", listed.Milestones)
	}

	unpaged := callTool[taskPageOut](t, session, "task_list", map[string]any{"milestone_id": m.ID})
	if len(unpaged.Tasks) != 2 || unpaged.Truncated {
		t.Fatalf("unpaged task_list by milestone = %+v", unpaged)
	}
	for _, task := range unpaged.Tasks {
		if task.Title == "outside" {
			t.Fatalf("task_list by milestone returned %q", task.Title)
		}
	}

	first := callTool[taskPageOut](t, session, "task_list", map[string]any{"milestone_id": m.ID, "cursor": "", "limit": 1})
	if len(first.Tasks) != 1 || first.NextCursor == "" {
		t.Fatalf("first page = %+v", first)
	}
	second := callTool[taskPageOut](t, session, "task_list", map[string]any{"milestone_id": m.ID, "cursor": first.NextCursor, "limit": 1})
	if len(second.Tasks) != 1 || second.Tasks[0].ID == first.Tasks[0].ID || second.NextCursor != "" {
		t.Fatalf("second page = %+v", second)
	}

	if text := callToolError(t, session, "task_list", map[string]any{"milestone_id": int64(0)}); text == "" {
		t.Fatal("milestone_id 0 was accepted")
	}
	if text := callToolError(t, session, "task_list", map[string]any{"milestone_id": m.ID + 1000}); text == "" {
		t.Fatal("unknown milestone_id was accepted")
	}
}
