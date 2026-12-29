package store

import (
	"context"
	"fmt"
	"sync/atomic"
	"testing"
	"time"
)

// claimedOpenTasksMySQLStore, set by claimed_open_tasks_mysql_test.go under
// -tags=mysql, opens a fresh MySQL store for the MySQL leg.
var claimedOpenTasksMySQLStore func(t *testing.T, prefix string) *Store

func forEachClaimedOpenTasksDialect(t *testing.T, prefix string, fn func(t *testing.T, s *Store)) {
	t.Helper()
	t.Run("postgres", func(t *testing.T) { fn(t, schemaStore(t, prefix)) })
	if claimedOpenTasksMySQLStore != nil {
		t.Run("mysql", func(t *testing.T) { fn(t, claimedOpenTasksMySQLStore(t, prefix)) })
	}
}

var claimedOpenSeq atomic.Int64

func claimedOpenName(prefix string) string {
	return fmt.Sprintf("hk9408-%s-%d-%d", prefix, time.Now().UnixNano(), claimedOpenSeq.Add(1))
}

// claimedOpenUpdate runs a raw fixture update through a store transaction so
// MySQL numbers its trigger's sync_log row at commit (testdb cleanup checks
// every row has a sync_id).
func claimedOpenUpdate(t *testing.T, ctx context.Context, s *Store, pg, mysql string, args ...any) {
	t.Helper()
	tx, release, err := s.begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, s.q(pg, mysql), args...); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

func TestClaimedOpenTasksGroupsBoundedOrderedAndFiltered(t *testing.T) {
	forEachClaimedOpenTasksDialect(t, "claimed_open_tasks", func(t *testing.T, s *Store) {
		ctx := t.Context()
		project := claimedOpenName("project")
		if _, err := s.AddTaskProject(ctx, project, "tester"); err != nil {
			t.Fatal(err)
		}
		claimA := claimedOpenName("claim-a")
		claimB := claimedOpenName("claim-b")
		lane := claimedOpenName("lane")
		makeTask := func(title, claimer, job string, settled bool, updated time.Time) (Task, string) {
			t.Helper()
			task, err := s.CreateTask(ctx, Task{Lane: lane, Title: title, Kind: "implement", CreatedBy: "tester", Project: &project})
			if err != nil {
				t.Fatal(err)
			}
			if claimer != "" {
				task, err = s.ClaimTask(ctx, task.ID, claimer, job, "")
				if err != nil {
					t.Fatal(err)
				}
			}
			if settled {
				task, err = s.TransitionTask(ctx, task.ID, StateDropped, "tester", "test settle", nil, "")
				if err != nil {
					t.Fatal(err)
				}
			}
			claimedOpenUpdate(t, ctx, s,
				`UPDATE tasks SET updated_at=$1 WHERE id=$2`,
				`UPDATE tasks SET updated_at=? WHERE id=?`, updated, task.ID)
			return task, job
		}
		base := time.Date(2026, 11, 1, 12, 0, 0, 0, time.UTC)
		a1, jobA1 := makeTask(claimedOpenName("a1"), claimA, claimedOpenName("job-a1"), false, base)
		a2, _ := makeTask(claimedOpenName("a2"), claimA, claimedOpenName("job-a2"), false, base.Add(time.Minute))
		a3, _ := makeTask(claimedOpenName("a3"), claimA, claimedOpenName("job-a3"), false, base.Add(time.Minute))
		a4, _ := makeTask(claimedOpenName("a4"), claimA, claimedOpenName("job-a4"), false, base.Add(2*time.Minute))
		b1, jobB1 := makeTask(claimedOpenName("b1"), claimB, claimedOpenName("job-b1"), false, base)
		b2, _ := makeTask(claimedOpenName("b2"), claimB, claimedOpenName("job-b2"), false, base.Add(2*time.Minute))
		makeTask(claimedOpenName("settled"), claimA, claimedOpenName("job-settled"), true, base.Add(3*time.Minute))
		makeTask(claimedOpenName("unclaimed"), "", "", false, base.Add(3*time.Minute))

		groups, err := s.ClaimedOpenTasks(ctx, "", 2)
		if err != nil {
			t.Fatal(err)
		}
		byClaimer := map[string]ClaimedOpenTaskGroup{}
		order := []string{}
		for _, g := range groups {
			if g.ClaimedBy != claimA && g.ClaimedBy != claimB {
				continue
			}
			byClaimer[g.ClaimedBy] = g
			order = append(order, g.ClaimedBy)
		}
		if len(byClaimer) != 2 || len(order) != 2 || order[0] != claimA || order[1] != claimB {
			t.Fatalf("group order=%v byClaimer=%+v", order, byClaimer)
		}
		ga := byClaimer[claimA]
		if ga.Count != 4 || !ga.Truncated || len(ga.Tasks) != 2 || ga.Tasks[0].ID != a1.ID || ga.Tasks[1].ID != a2.ID {
			t.Fatalf("group A=%+v", ga)
		}
		first := ga.Tasks[0]
		if first.Title != a1.Title || first.Lane != lane || first.Project == nil || *first.Project != project ||
			first.State == StateDropped || first.JobID != jobA1 || !first.UpdatedAt.Equal(base) {
			t.Fatalf("first task=%+v want title=%q lane=%q project=%q job=%q updated=%v", first, a1.Title, lane, project, jobA1, base)
		}
		gb := byClaimer[claimB]
		if gb.Count != 2 || gb.Truncated || len(gb.Tasks) != 2 || gb.Tasks[0].ID != b1.ID || gb.Tasks[1].ID != b2.ID ||
			gb.Tasks[0].JobID != jobB1 {
			t.Fatalf("group B=%+v", gb)
		}

		filtered, err := s.ClaimedOpenTasks(ctx, claimA, 3)
		if err != nil {
			t.Fatal(err)
		}
		if len(filtered) != 1 || filtered[0].ClaimedBy != claimA || filtered[0].Count != 4 || !filtered[0].Truncated ||
			len(filtered[0].Tasks) != 3 || filtered[0].Tasks[0].ID != a1.ID ||
			filtered[0].Tasks[1].ID != a2.ID || filtered[0].Tasks[2].ID != a3.ID {
			t.Fatalf("filtered=%+v ids a1=%d a2=%d a3=%d a4=%d", filtered, a1.ID, a2.ID, a3.ID, a4.ID)
		}
		none, err := s.ClaimedOpenTasks(ctx, claimedOpenName("ghost"), 10)
		if err != nil || len(none) != 0 {
			t.Fatalf("unknown claimant=%+v err=%v", none, err)
		}
		if _, err := s.ClaimedOpenTasks(ctx, "", 0); err == nil {
			t.Fatal("zero limit accepted")
		}
	})
}

func TestAgentAssignmentsDotsInboxCount(t *testing.T) {
	forEachClaimedOpenTasksDialect(t, "dots_inbox_count", func(t *testing.T, s *Store) {
		ctx := t.Context()
		legacy, err := s.CreateDotsRequest(ctx, "requester", DotsRequestInput{Title: claimedOpenName("legacy"), Body: "Investigate"})
		if err != nil {
			t.Fatal(err)
		}
		if _, err := s.CreateDotsRequest(ctx, "requester", DotsRequestInput{Title: claimedOpenName("dots"), Body: "Investigate", TargetService: MCPServiceDots}); err != nil {
			t.Fatal(err)
		}
		if _, err := s.CreateDotsRequest(ctx, "requester", DotsRequestInput{Title: claimedOpenName("duet"), Body: "Investigate", TargetService: MCPServiceDuet}); err != nil {
			t.Fatal(err)
		}
		settled, err := s.CreateDotsRequest(ctx, "requester", DotsRequestInput{Title: claimedOpenName("settled"), Body: "Investigate", TargetService: MCPServiceDuet})
		if err != nil {
			t.Fatal(err)
		}
		claimedOpenUpdate(t, ctx, s,
			`UPDATE tasks SET state=$1 WHERE id=$2`,
			`UPDATE tasks SET state=? WHERE id=?`, StateDropped, settled.ID)
		if _, _, err := s.IntakeTask(ctx, IntakeInput{Source: "dots", SourceRef: claimedOpenName("non-hk"), Title: claimedOpenName("intake"), Lane: "dots", CreatedBy: "caller"}); err != nil {
			t.Fatal(err)
		}
		// The previous release's row: lane dots and no target.
		claimedOpenUpdate(t, ctx, s,
			`UPDATE tasks SET lane=$1,target_service=NULL WHERE id=$2`,
			`UPDATE tasks SET lane=?,target_service=NULL WHERE id=?`, "dots", legacy.ID)
		for service, want := range map[string]int{MCPServiceDots: 2, MCPServiceDuet: 1, MCPServiceMuse: 0} {
			got, err := s.DotsInboxCount(ctx, service)
			if err != nil {
				t.Fatal(err)
			}
			inbox, err := s.DotsInbox(ctx, service, 0, 100)
			if err != nil {
				t.Fatal(err)
			}
			if got != want || len(inbox) != want {
				t.Fatalf("%s count=%d inbox=%d want=%d", service, got, len(inbox), want)
			}
		}
	})
}
