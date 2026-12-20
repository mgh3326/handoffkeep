package store

import (
	"fmt"
	"testing"
	"time"
)

func init() {
	registerTaskAreaCase("relay-jobs/live-jobs-list", liveJobsCase)
}

func TestListLiveJobs(t *testing.T) {
	liveJobsCase(t, schemaStore(t, "live_jobs"))
}

// liveJobsCase seeds tasks and jobs on one Store and checks ListLiveJobs on
// both dialects: claimed/spawned only, host/created_at/job_id order, task title
// join, task-less jobs, and limit+1 truncation.
func liveJobsCase(t *testing.T, s *Store) {
	t.Helper()
	ctx := t.Context()
	suffix := time.Now().UnixNano()
	lane := fmt.Sprintf("live-jobs-%d", suffix)
	project := coreProject(t, s, lane)
	taskOne := coreTask(t, s, project, lane, fmt.Sprintf("Live job task one %d", suffix))
	taskTwo := coreTask(t, s, project, lane, fmt.Sprintf("Live job task two %d", suffix))

	base := time.Date(2026, 12, 20, 0, 0, 0, 0, time.UTC)
	type seededJob struct {
		id       string
		task     *int64
		host     string
		state    string
		role     string
		profile  string
		model    string
		expected bool
		created  time.Time
	}
	jobs := []seededJob{
		{id: fmt.Sprintf("a-early-%d", suffix), task: &taskOne.ID, host: "host-a", state: "spawned", role: "worker", profile: "high", model: "model-one", expected: true, created: base.Add(time.Hour)},
		{id: fmt.Sprintf("a-tie-b-%d", suffix), task: &taskOne.ID, host: "host-a", state: "claimed", role: "reviewer", profile: "medium", model: "model-two", expected: true, created: base.Add(2 * time.Hour)},
		{id: fmt.Sprintf("a-tie-a-%d", suffix), task: &taskTwo.ID, host: "host-a", state: "claimed", role: "worker", profile: "low", model: "model-three", expected: true, created: base.Add(2 * time.Hour)},
		{id: fmt.Sprintf("a-orphan-%d", suffix), task: nil, host: "host-a", state: "claimed", role: "consult", profile: "high", model: "model-four", expected: true, created: base.Add(3 * time.Hour)},
		{id: fmt.Sprintf("b-live-%d", suffix), task: &taskTwo.ID, host: "host-b", state: "spawned", role: "lead", profile: "high", model: "model-five", expected: true, created: base.Add(time.Hour)},
		{id: fmt.Sprintf("a-done-%d", suffix), task: &taskOne.ID, host: "host-a", state: "completed", role: "worker", profile: "high", model: "model-skip", created: base.Add(-time.Hour)},
		{id: fmt.Sprintf("b-lost-%d", suffix), task: &taskTwo.ID, host: "host-b", state: "lost", role: "worker", profile: "high", model: "model-skip", created: base.Add(-time.Hour)},
	}
	for _, job := range jobs {
		_, _, err := s.ClaimJob(ctx, Job{JobID: job.id, TaskID: job.task, Host: job.host, CreatedBy: "live-jobs-test"})
		if err != nil {
			t.Fatalf("ClaimJob(%s) = %v", job.id, err)
		}
		update := JobUpdate{Role: &job.role, Profile: &job.profile, Model: &job.model}
		if job.state == "completed" {
			spawned := "spawned"
			if _, err := s.UpdateJob(ctx, job.id, JobUpdate{State: &spawned}); err != nil {
				t.Fatalf("UpdateJob(%s spawned) = %v", job.id, err)
			}
		}
		if job.state != "claimed" {
			state := job.state
			update.State = &state
		}
		if _, err := s.UpdateJob(ctx, job.id, update); err != nil {
			t.Fatalf("UpdateJob(%s) = %v", job.id, err)
		}
		if _, err := s.db().Exec(ctx, s.q(`UPDATE jobs SET created_at=$1 WHERE job_id=$2`, `UPDATE jobs SET created_at=? WHERE job_id=?`), job.created, job.id); err != nil {
			t.Fatalf("set created_at(%s) = %v", job.id, err)
		}
	}

	live, truncated, err := s.ListLiveJobs(ctx, 10)
	if err != nil {
		t.Fatalf("ListLiveJobs(10) = %v", err)
	}
	if truncated {
		t.Fatal("ListLiveJobs(10) truncated with 5 live rows")
	}
	wantIDs := []string{
		fmt.Sprintf("a-early-%d", suffix),
		fmt.Sprintf("a-tie-a-%d", suffix),
		fmt.Sprintf("a-tie-b-%d", suffix),
		fmt.Sprintf("a-orphan-%d", suffix),
		fmt.Sprintf("b-live-%d", suffix),
	}
	if len(live) != len(wantIDs) {
		t.Fatalf("ListLiveJobs returned %d rows (%+v), want %d", len(live), live, len(wantIDs))
	}
	byID := map[string]LiveJob{}
	for i, job := range live {
		if job.JobID != wantIDs[i] {
			t.Fatalf("row %d job_id=%q, want %q (all=%+v)", i, job.JobID, wantIDs[i], live)
		}
		if job.CreatedAt.Location() != time.UTC {
			t.Fatalf("%s created_at location=%v, want UTC", job.JobID, job.CreatedAt.Location())
		}
		byID[job.JobID] = job
	}
	first := byID[fmt.Sprintf("a-early-%d", suffix)]
	if first.TaskID != taskOne.ID || first.TaskTitle != taskOne.Title || first.Host != "host-a" || first.Role != "worker" || first.Profile != "high" || first.Model != "model-one" || first.State != "spawned" || !first.CreatedAt.Equal(base.Add(time.Hour)) {
		t.Fatalf("a-early = %+v", first)
	}
	tieA := byID[fmt.Sprintf("a-tie-a-%d", suffix)]
	if tieA.TaskID != taskTwo.ID || tieA.TaskTitle != taskTwo.Title || tieA.Role != "worker" || tieA.Profile != "low" || tieA.Model != "model-three" || tieA.State != "claimed" || !tieA.CreatedAt.Equal(base.Add(2*time.Hour)) {
		t.Fatalf("a-tie-a = %+v", tieA)
	}
	orphan := byID[fmt.Sprintf("a-orphan-%d", suffix)]
	if orphan.TaskID != 0 || orphan.TaskTitle != "" || orphan.Host != "host-a" || orphan.Role != "consult" || orphan.State != "claimed" {
		t.Fatalf("a-orphan = %+v", orphan)
	}
	last := byID[fmt.Sprintf("b-live-%d", suffix)]
	if last.TaskID != taskTwo.ID || last.TaskTitle != taskTwo.Title || last.Host != "host-b" || last.Role != "lead" || last.Profile != "high" || last.Model != "model-five" || last.State != "spawned" || !last.CreatedAt.Equal(base.Add(time.Hour)) {
		t.Fatalf("b-live = %+v", last)
	}

	cut, truncated, err := s.ListLiveJobs(ctx, 3)
	if err != nil {
		t.Fatalf("ListLiveJobs(3) = %v", err)
	}
	if !truncated || len(cut) != 3 {
		t.Fatalf("ListLiveJobs(3) truncated=%v len=%d, want true and 3", truncated, len(cut))
	}
	for i, job := range cut {
		if job.JobID != wantIDs[i] {
			t.Fatalf("cut row %d job_id=%q, want %q", i, job.JobID, wantIDs[i])
		}
	}
	full, truncated, err := s.ListLiveJobs(ctx, 5)
	if err != nil {
		t.Fatalf("ListLiveJobs(5) = %v", err)
	}
	if truncated || len(full) != 5 {
		t.Fatalf("ListLiveJobs(5) truncated=%v len=%d, want false and 5", truncated, len(full))
	}
	empty, truncated, err := s.ListLiveJobs(ctx, 0)
	if err != nil || truncated || empty == nil || len(empty) != 0 {
		t.Fatalf("ListLiveJobs(0) = (%+v, %t, %v), want empty non-nil, false, nil", empty, truncated, err)
	}
}
