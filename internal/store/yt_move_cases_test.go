package store

import (
	"testing"
	"time"

	"github.com/mgh3326/handoffkeep/internal/ytwrite"
)

// The project move on both dialects (hk 9906). The move tests of
// yt_move_test.go use PostgreSQL fixtures, so MySQL never ran this path.
func init() {
	registerYTAreaCase("move/project-change-moves-once-and-binds", func(t *testing.T, s *Store) {
		ctx := t.Context()
		const tenant = "yt.example"
		for _, p := range []YouTrackProject{{HKProject: "handoffkeep", ProjectID: "0-1", ShortName: "HK"},
			{HKProject: "yt-move-target", ProjectID: "0-2", ShortName: "OT"}} {
			if err := s.PutYouTrackProject(ctx, p); err != nil {
				t.Fatal(err)
			}
		}
		if _, err := s.AddTaskProject(ctx, "yt-move-target", "tester"); err != nil {
			t.Fatal(err)
		}
		task, err := s.CreateTask(ctx, Task{Lane: "yt-move-case", Project: projectPtr("handoffkeep"), Title: "move task",
			Kind: "implement", State: StateBacklog, CreatedBy: "tester"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.AddYTTaskBinding(ctx, YTTaskBinding{TaskID: task.ID, Tenant: tenant, IssueID: "3-101",
			IssueReadable: "HK-101", ProjectID: "0-1", BoundBy: "tester", BoundAt: time.Now().UTC()},
			YTCanaryCandidate{TaskID: task.ID, Project: "handoffkeep", ShortName: "HK", ProjectID: "0-1"}); err != nil {
			t.Fatal(err)
		}
		s.SetYTFieldsMode(YTFieldsOn, tenant)
		s.SetYTMovesMode(YTMovesOn)
		pass := func(what string, want YTFieldsBackfillCounts) {
			t.Helper()
			r, err := s.BackfillYTFieldsOps(ctx, YTFieldsBackfillOptions{TaskID: task.ID})
			if err != nil {
				t.Fatalf("%s: %v", what, err)
			}
			if r.Total != want {
				t.Fatalf("%s = %+v, want %+v", what, r.Total, want)
			}
		}

		// A task already in its project only gets its snapshot.
		pass("in its project", YTFieldsBackfillCounts{Scanned: 1, Prepared: 1, Ops: 1})
		if _, _, err := s.SetTaskProject(ctx, task.ID, "yt-move-target", "tester", ""); err != nil {
			t.Fatal(err)
		}
		// The change makes a move and a snapshot; the next pass sees the move
		// pending and makes nothing.
		pass("after the change", YTFieldsBackfillCounts{Scanned: 1, Moved: 1, Ops: 2})
		pass("move pending", YTFieldsBackfillCounts{Scanned: 1, Moved: 1})

		l := s.YTTenantLedger(tenant)
		ops, err := l.ListState(ctx, ytwrite.StatePrepared, 10)
		if err != nil {
			t.Fatal(err)
		}
		if len(ops) != 3 {
			t.Fatalf("prepared ops %+v, want snapshot, move, snapshot", ops)
		}
		byID := map[int64]ytwrite.Op{}
		first := ops[0].ID
		for _, op := range ops {
			byID[op.ID] = op
			first = min(first, op.ID)
		}
		var last ytwrite.Op
		for id := first; len(byID) > 0; id++ {
			op, ok := byID[id]
			if !ok {
				continue
			}
			delete(byID, id)
			last = op
			if _, out, err := l.Claim(ctx, time.Now().UTC(), id); err != nil || out != ytwrite.ClaimClaimed {
				t.Fatalf("claim %s op %d: %s %v", op.Kind, id, out, err)
			}
			if _, err := l.Apply(ctx, time.Now().UTC(), id, "3-101", nil); err != nil {
				t.Fatalf("apply %s op %d: %v", op.Kind, id, err)
			}
			b, found, err := s.YTTaskBinding(ctx, task.ID)
			if err != nil || !found {
				t.Fatalf("binding found=%v err=%v", found, err)
			}
			if op.Kind == ytwrite.KindIssueMove && b.ProjectID != "0-2" {
				t.Fatalf("binding project %q after the move, want 0-2", b.ProjectID)
			}
		}
		if last.Kind != ytwrite.KindIssueFields {
			t.Fatalf("last op is %s, want the snapshot after the move", last.Kind)
		}
		pass("after the move", YTFieldsBackfillCounts{Scanned: 1, Unchanged: 1})
	})
}
