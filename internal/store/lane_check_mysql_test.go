//go:build mysql

package store

import (
	"context"
	"testing"
	"time"

	"github.com/mgh3326/handoffkeep/internal/testdb"
)

// TestMySQLLaneCheckRunsOnMySQL runs the wake check's dialect-sensitive paths on MySQL:
// the findings queries, the notice insert under the MySQL transaction lock,
// the look insert with its duplicate, and the skip. PostgreSQL covers the same
// behaviour in lane_check_test.go.
func TestMySQLLaneCheckRunsOnMySQL(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, testdb.MySQLDatabase(t))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.AddTaskProject(ctx, "mylaneproj", "tester"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetProjectDesignLane(ctx, "mylaneproj", "mylane-design", "tester", "mysql lane check"); err != nil {
		t.Fatal(err)
	}
	project := "mylaneproj"
	blocker, err := s.CreateTask(ctx, Task{Lane: "mylane-design", Title: "mysql blocker", Kind: "ops", Project: &project, Priority: 3, CreatedBy: "tester"})
	if err != nil {
		t.Fatal(err)
	}
	blocked, err := s.CreateTask(ctx, Task{Lane: "mylane-design", Title: "mysql blocked work", Kind: "ops", Project: &project, Priority: 3, CreatedBy: "tester"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.AddTaskRelation(ctx, blocker.ID, RelationBlocks, blocked.ID, "tester"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.TransitionTaskWith(ctx, blocker.ID, TransitionInput{To: StateCompleted, By: "tester", Note: "blocker done", Evidence: "finished"}); err != nil {
		t.Fatal(err)
	}
	ordered, err := s.CreateTask(ctx, Task{Lane: "mylane-design", Title: "mysql ordered work", Kind: "ops", Project: &project, Priority: 3, CreatedBy: "tester"})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := s.CreateTaskOrder(ctx, CreateTaskOrderInput{TaskID: ordered.ID, Words: "go", Actor: "operator", Channel: TaskOrderChannelCLI, Verified: true, Key: "mysql-lane-key"}); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	checks, err := s.LaneChecks(ctx, now)
	if err != nil {
		t.Fatal(err)
	}
	var got LaneCheck
	for _, c := range checks {
		if c.Lane == "mylane-design" {
			got = c
		}
	}
	if got.FindingsHash == "" {
		t.Fatalf("no check for the lane: %+v", checks)
	}
	if ids := laneCheckFinding(got, LaneFindingBlockerLanded).TaskIDs; len(ids) != 1 || ids[0] != blocked.ID {
		t.Fatalf("blocker_landed = %v, want [%d]", ids, blocked.ID)
	}
	if ids := laneCheckFinding(got, LaneFindingOrderUnacked).TaskIDs; len(ids) != 1 || ids[0] != ordered.ID {
		t.Fatalf("order_unacked = %v, want [%d]", ids, ordered.ID)
	}
	if ids := laneCheckFinding(got, LaneFindingRoomToRun).TaskIDs; len(ids) == 0 {
		t.Fatal("room_to_run missing")
	}
	wrote, err := s.RunLaneCheck(ctx, now)
	if err != nil || wrote != 1 {
		t.Fatalf("RunLaneCheck = %d, %v; want 1", wrote, err)
	}
	if wrote, err = s.RunLaneCheck(ctx, now); err != nil || wrote != 0 {
		t.Fatalf("repeat RunLaneCheck = %d, %v; want 0", wrote, err)
	}
	look, changed, err := s.RecordLaneLook(ctx, "mylane-design", got.NoticeEventID, "looked", "mylane-design", now)
	if err != nil || !changed || look.FindingsHash != got.LookHash {
		t.Fatalf("look = %+v changed=%t err=%v", look, changed, err)
	}
	if _, changed, err = s.RecordLaneLook(ctx, "mylane-design", got.NoticeEventID, "again", "mylane-design", now); err != nil || changed {
		t.Fatalf("repeat look changed=%t err=%v", changed, err)
	}
	// The look stops the next bucket's notice.
	if wrote, err = s.RunLaneCheck(ctx, now.Add(6*time.Hour)); err != nil || wrote != 0 {
		t.Fatalf("after look RunLaneCheck = %d, %v; want 0", wrote, err)
	}
}

// TestMySQLLaneCheckTriageStale runs the triage_stale query on MySQL: a stale
// intake is named to its project's design lane, not to its own triage lane.
func TestMySQLLaneCheckTriageStale(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, testdb.MySQLDatabase(t))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	if _, err := s.AddTaskProject(ctx, "mytriageproj", "tester"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetProjectDesignLane(ctx, "mytriageproj", "mytriage-design", "tester", "mysql triage stale"); err != nil {
		t.Fatal(err)
	}
	project := "mytriageproj"
	x, _, err := s.IntakeTask(ctx, IntakeInput{Source: "mysql-lane-check", SourceRef: "stale-1", Title: "mysql stale intake", CreatedBy: "tester", Project: &project})
	if err != nil {
		t.Fatal(err)
	}
	// Checked 48h later, the fresh intake is past the 24h stale age. No
	// backdating write: a raw UPDATE of tasks leaves a sync_log row without
	// its sync_id, which the test database's cleanup refuses.
	checks, err := s.LaneChecks(ctx, time.Now().UTC().Add(48*time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	var got LaneCheck
	for _, c := range checks {
		if c.Lane == "mytriage-design" {
			got = c
		}
	}
	if ids := laneCheckFinding(got, LaneFindingTriageStale).TaskIDs; len(ids) != 1 || ids[0] != x.ID {
		t.Fatalf("triage_stale = %v, want [%d]; checks %+v", ids, x.ID, checks)
	}
}

// TestMySQLLaneCheckCommentsBlocked runs the comments_blocked matrix and its
// authority/mode gates on MySQL. PostgreSQL covers the same in
// lane_check_test.go.
func TestMySQLLaneCheckCommentsBlocked(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, testdb.MySQLDatabase(t))
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(s.Close)
	now := time.Now().UTC()
	fix := laneCheckCommentsBlockedFixture(t, s, now)
	laneCheckCommentsBlockedAssert(t, s, now, fix.want)
}
