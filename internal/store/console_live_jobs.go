package store

import (
	"context"
	"time"
)

// LiveJob is one job in the claimed or spawned state with the task it runs
// for. TaskID is 0 and TaskTitle empty when the job has no task.
type LiveJob struct {
	JobID     string    `json:"job_id"`
	TaskID    int64     `json:"task_id"`
	TaskTitle string    `json:"task_title"`
	Host      string    `json:"host"`
	Role      string    `json:"role"`
	Profile   string    `json:"profile"`
	Model     string    `json:"model"`
	State     string    `json:"state"`
	CreatedAt time.Time `json:"created_at"`
}

// ListLiveJobs returns the live jobs (claimed or spawned), ordered by host,
// creation time and job ID, with at most limit entries and truncated reporting
// that more rows exist. It reads limit+1 rows in one query, joins each job to
// its task title, and converts CreatedAt to UTC on both dialects.
func (s *Store) ListLiveJobs(ctx context.Context, limit int) ([]LiveJob, bool, error) {
	if limit < 1 {
		return []LiveJob{}, false, nil
	}
	rows, err := s.db().Query(ctx, s.q(
		`SELECT j.job_id, COALESCE(j.task_id, 0), COALESCE(t.title, ''), j.host, j.role, j.profile, j.model, j.state, j.created_at
		FROM jobs j
		LEFT JOIN tasks t ON t.id = j.task_id
		WHERE j.state IN ('claimed', 'spawned')
		ORDER BY j.host, j.created_at, j.job_id
		LIMIT $1`,
		`SELECT j.job_id, COALESCE(j.task_id, 0), COALESCE(t.title, ''), j.host, j.role, j.profile, j.model, j.state, j.created_at
		FROM jobs j
		LEFT JOIN tasks t ON t.id = j.task_id
		WHERE j.state IN ('claimed', 'spawned')
		ORDER BY j.host, j.created_at, j.job_id
		LIMIT ?`,
	), limit+1)
	if err != nil {
		return nil, false, err
	}
	defer rows.Close()
	out := []LiveJob{}
	for rows.Next() {
		if len(out) == limit {
			return out, true, nil
		}
		var job LiveJob
		var createdAt time.Time
		if err := rows.Scan(&job.JobID, &job.TaskID, &job.TaskTitle, &job.Host, &job.Role, &job.Profile, &job.Model, &job.State, &createdAt); err != nil {
			return nil, false, err
		}
		job.CreatedAt = createdAt.UTC()
		out = append(out, job)
	}
	if err := rows.Err(); err != nil {
		return nil, false, err
	}
	return out, false, nil
}
