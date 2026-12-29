package store

import (
	"bytes"
	"cmp"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strings"
	"time"
)

var (
	ErrMilestoneNotFound = errors.New("milestone_not_found")
	ErrMilestoneProject  = errors.New("milestone_project")
)

// ProjectMilestone is a named group of one project's tasks. A task joins one
// milestone of its own project (tasks.milestone_id).
type ProjectMilestone struct {
	ID          int64  `json:"id"`
	Project     string `json:"project"`
	Name        string `json:"name"`
	Description string `json:"description"`
	SortOrder   int    `json:"sort_order"`
}

// MilestoneCounts is how one milestone's tasks stand. Each task is in exactly
// one of Merged, Dropped and Open; Blocked counts the open tasks that have an
// open blocker.
type MilestoneCounts struct {
	Open    int `json:"open"`
	Blocked int `json:"blocked"`
	Merged  int `json:"merged"`
	Dropped int `json:"dropped"`
}

// MilestoneSummary is a milestone with its task counts, as ListMilestones
// returns it.
type MilestoneSummary struct {
	ProjectMilestone
	Tasks MilestoneCounts `json:"tasks"`
}

// CreateMilestone stores a new milestone of an existing project and returns it
// with the id the store assigned; m.ID is ignored.
func (s *Store) CreateMilestone(ctx context.Context, m ProjectMilestone) (ProjectMilestone, error) {
	if !validName(m.Project) || m.Name == "" || !validText(m.Name, 256) || !validText(m.Description, MaxBytes) {
		return ProjectMilestone{}, errors.New("invalid milestone")
	}
	in := m
	err := s.retryTx(ctx, func() error {
		m = in
		tx, release, err := s.begin(ctx)
		if err != nil {
			return err
		}
		defer release()
		defer tx.Rollback(ctx)
		var known bool
		if err = tx.QueryRow(ctx, s.q(`SELECT EXISTS(SELECT 1 FROM task_projects WHERE name=$1)`, `SELECT EXISTS(SELECT 1 FROM task_projects WHERE name=?)`), m.Project).Scan(&known); err != nil {
			return err
		}
		if !known {
			return ErrProjectNotFound
		}
		m.ID, err = tx.InsertID(ctx, s.q(`INSERT INTO project_milestones(project,name,description,sort_order) VALUES($1,$2,$3,$4) RETURNING id`, `INSERT INTO project_milestones(project,name,description,sort_order) VALUES(?,?,?,?)`), m.Project, m.Name, m.Description, m.SortOrder)
		if err != nil {
			return err
		}
		return tx.Commit(ctx)
	})
	if err != nil {
		return ProjectMilestone{}, err
	}
	return m, nil
}

// checkTaskMilestoneTx is the one rule for a task taking a milestone: the
// milestone must exist and belong to the task's project. It runs in the
// transaction that writes the task.
func (s *Store) checkTaskMilestoneTx(ctx context.Context, tx transaction, project *string, milestone int64) error {
	var owner string
	if err := tx.QueryRow(ctx, s.q(`SELECT project FROM project_milestones WHERE id=$1`, `SELECT project FROM project_milestones WHERE id=?`), milestone).Scan(&owner); err != nil {
		if errors.Is(err, ErrNoRows) {
			return ErrMilestoneNotFound
		}
		return err
	}
	if project == nil || *project != owner {
		return ErrMilestoneProject
	}
	return nil
}

func (s *Store) SetTaskMilestone(ctx context.Context, id int64, milestone *int64, by string) (Task, bool, error) {
	if id < 1 || (milestone != nil && *milestone < 1) || by == "" || !validText(by, 128) {
		return Task{}, false, invalidTask("invalid task milestone")
	}
	var x Task
	changed := false
	err := s.retryTx(ctx, func() error {
		x, changed = Task{}, false
		tx, release, err := s.begin(ctx)
		if err != nil {
			return err
		}
		defer release()
		defer tx.Rollback(ctx)
		if err = scanTask(tx.QueryRow(ctx, s.q(`SELECT `+taskColumns+` FROM tasks WHERE id=$1 FOR UPDATE`, `SELECT `+taskColumns+` FROM tasks WHERE id=? FOR UPDATE`), id), &x); err != nil {
			if errors.Is(err, ErrNoRows) {
				return ErrTaskNotFound
			}
			return err
		}
		if milestone != nil {
			if err = s.checkTaskMilestoneTx(ctx, tx, x.Project, *milestone); err != nil {
				return err
			}
		}
		from, to := "", ""
		if x.MilestoneID != nil {
			from = fmt.Sprint(*x.MilestoneID)
		}
		if milestone != nil {
			to = fmt.Sprint(*milestone)
		}
		if from == to {
			return tx.Commit(ctx)
		}
		now := time.Now().UTC()
		if err = s.updateTaskReturningCore(ctx, tx, &x, id,
			`UPDATE tasks SET milestone_id=$2,updated_at=$3 WHERE id=$1 RETURNING `, []any{id, milestone, now},
			`UPDATE tasks SET milestone_id=?,updated_at=? WHERE id=?`, []any{milestone, now, id}); err != nil {
			return err
		}
		if _, _, err = insertEvent(ctx, tx, taskEventInput{TaskID: id, Kind: "metadata", From: x.State, To: x.State, By: by, Refs: x.Refs, Into: &x, At: now, Field: "milestone_id", FromValue: from, ToValue: to}); err != nil {
			return err
		}
		changed = true
		return tx.Commit(ctx)
	})
	if err != nil {
		return Task{}, false, err
	}
	return x, changed, nil
}

// ListMilestones returns the milestones of project, or of every project when
// project is "", each with its task counts. An unknown project answers
// ErrProjectNotFound. The rows come from one query. Order: project; then the
// milestones that are not finished before the finished ones (finished means
// no open task and at least one merged); then sort_order; then id.
func (s *Store) ListMilestones(ctx context.Context, project string) ([]MilestoneSummary, error) {
	if project != "" {
		var known bool
		if err := s.db().QueryRow(ctx, s.q(`SELECT EXISTS(SELECT 1 FROM task_projects WHERE name=$1)`, `SELECT EXISTS(SELECT 1 FROM task_projects WHERE name=?)`), project).Scan(&known); err != nil {
			return nil, err
		}
		if !known {
			return nil, ErrProjectNotFound
		}
	}
	where, args := "", []any{}
	if project != "" {
		where = " WHERE m.project=" + s.q("$1", "?")
		args = append(args, project)
	}
	out, err := s.milestoneSummaries(ctx, s.db(), where, args...)
	if err != nil {
		return nil, err
	}
	finished := func(m MilestoneSummary) bool { return m.Tasks.Open == 0 && m.Tasks.Merged > 0 }
	slices.SortFunc(out, func(a, b MilestoneSummary) int {
		if c := strings.Compare(a.Project, b.Project); c != 0 {
			return c
		}
		if fa, fb := finished(a), finished(b); fa != fb {
			if fa {
				return 1
			}
			return -1
		}
		if c := cmp.Compare(a.SortOrder, b.SortOrder); c != 0 {
			return c
		}
		return cmp.Compare(a.ID, b.ID)
	})
	return out, nil
}

// milestoneSummaries reads the milestones that where selects (a WHERE clause on
// alias m, "" for every milestone) with their task counts, in one query. Every
// milestone answer counts through here, so they agree. The order is the
// query's: callers sort.
func (s *Store) milestoneSummaries(ctx context.Context, q querier, where string, args ...any) ([]MilestoneSummary, error) {
	rows, err := q.Query(ctx, `SELECT m.id,m.project,m.name,m.description,m.sort_order,
		COUNT(CASE WHEN t.state IN (`+milestoneOpenSQL+`) THEN 1 END),
		COUNT(CASE WHEN t.state IN (`+milestoneOpenSQL+`) AND `+openBlockedSQL+` THEN 1 END),
		COUNT(CASE WHEN t.state IN (`+milestoneMergedSQL+`) THEN 1 END),
		COUNT(CASE WHEN t.state IN (`+milestoneDroppedSQL+`) THEN 1 END)
		FROM project_milestones m LEFT JOIN tasks t ON t.milestone_id=m.id`+where+`
		GROUP BY m.id,m.project,m.name,m.description,m.sort_order`, args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []MilestoneSummary{}
	for rows.Next() {
		var m MilestoneSummary
		if err := rows.Scan(&m.ID, &m.Project, &m.Name, &m.Description, &m.SortOrder, &m.Tasks.Open, &m.Tasks.Blocked, &m.Tasks.Merged, &m.Tasks.Dropped); err != nil {
			return nil, err
		}
		out = append(out, m)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	return out, nil
}

// MilestonePatch changes a milestone's name, description and sort order. A nil
// field is unchanged. The project is fixed after creation: a patch may name it
// only to repeat it.
type MilestonePatch struct {
	Project     *string `json:"project,omitempty"`
	Name        *string `json:"name,omitempty"`
	Description *string `json:"description,omitempty"`
	SortOrder   *int    `json:"sort_order,omitempty"`
}

func (p *MilestonePatch) UnmarshalJSON(data []byte) error {
	type patchAlias MilestonePatch
	var decoded patchAlias
	d := json.NewDecoder(bytes.NewReader(data))
	d.DisallowUnknownFields()
	if err := d.Decode(&decoded); err != nil {
		return err
	}
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	// null is not "unchanged" for these fields: refuse it so a client that
	// means to clear one gets an error instead of a silent no-op.
	for _, key := range []string{"project", "name", "description", "sort_order"} {
		if raw, ok := fields[key]; ok && bytes.Equal(bytes.TrimSpace(raw), []byte("null")) {
			return fmt.Errorf("%s must not be null", key)
		}
	}
	*p = MilestonePatch(decoded)
	return nil
}

func (s *Store) PatchMilestone(ctx context.Context, id int64, p MilestonePatch) (ProjectMilestone, error) {
	if id < 1 || (p.Project != nil && !validName(*p.Project)) || (p.Name != nil && (*p.Name == "" || !validText(*p.Name, 256))) || (p.Description != nil && !validText(*p.Description, MaxBytes)) {
		return ProjectMilestone{}, errors.New("invalid milestone")
	}
	var m ProjectMilestone
	err := s.retryTx(ctx, func() error {
		m = ProjectMilestone{}
		tx, release, err := s.begin(ctx)
		if err != nil {
			return err
		}
		defer release()
		defer tx.Rollback(ctx)
		err = tx.QueryRow(ctx, s.q(`SELECT id,project,name,description,sort_order FROM project_milestones WHERE id=$1 FOR UPDATE`, `SELECT id,project,name,description,sort_order FROM project_milestones WHERE id=? FOR UPDATE`), id).Scan(&m.ID, &m.Project, &m.Name, &m.Description, &m.SortOrder)
		if errors.Is(err, ErrNoRows) {
			return ErrMilestoneNotFound
		}
		if err != nil {
			return err
		}
		if p.Project != nil && *p.Project != m.Project {
			return ErrMilestoneProject
		}
		if p.Name != nil {
			m.Name = *p.Name
		}
		if p.Description != nil {
			m.Description = *p.Description
		}
		if p.SortOrder != nil {
			m.SortOrder = *p.SortOrder
		}
		if _, err = tx.Exec(ctx, s.q(`UPDATE project_milestones SET name=$2,description=$3,sort_order=$4 WHERE id=$1`, `UPDATE project_milestones SET name=?,description=?,sort_order=? WHERE id=?`), milestoneUpdateArgsCore(s.dialect, id, m)...); err != nil {
			return err
		}
		return tx.Commit(ctx)
	})
	if err != nil {
		return ProjectMilestone{}, err
	}
	return m, nil
}

// milestoneUpdateArgsCore orders the arguments of PatchMilestone's UPDATE: the
// id is $1 on PostgreSQL and the last placeholder on MySQL.
func milestoneUpdateArgsCore(d storeDialect, id int64, m ProjectMilestone) []any {
	if d == mysqlDialect {
		return []any{m.Name, m.Description, m.SortOrder, id}
	}
	return []any{id, m.Name, m.Description, m.SortOrder}
}
