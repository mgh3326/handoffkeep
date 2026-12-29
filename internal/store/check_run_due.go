package store

import (
	"context"
	"errors"
)

type CheckRunDue struct {
	Project     string `json:"project"`
	DueMerges   int64  `json:"due_merges"`
	DueHours    int64  `json:"due_hours"`
	NotifiedRun int64  `json:"notified_run"`
	UpdatedBy   string `json:"updated_by,omitempty"`
}

type CheckRunRule struct {
	Merges int64 `json:"due_merges"`
	Hours  int64 `json:"due_hours"`
	Off    bool  `json:"off,omitempty"`
}

func (s *Store) GetCheckRunDue(ctx context.Context, project string) (CheckRunDue, error) {
	out := CheckRunDue{Project: project}
	if !validName(project) {
		return out, invalidRun("project")
	}
	err := s.db().QueryRow(ctx, s.q(
		`SELECT COALESCE(d.due_merges,0),COALESCE(d.due_hours,0),COALESCE(d.notified_run,0),COALESCE(d.updated_by,'') FROM task_projects p LEFT JOIN check_run_due d ON d.project=p.name WHERE p.name=$1`,
		`SELECT COALESCE(d.due_merges,0),COALESCE(d.due_hours,0),COALESCE(d.notified_run,0),COALESCE(d.updated_by,'') FROM task_projects p LEFT JOIN check_run_due d ON d.project=p.name WHERE p.name=?`), project).Scan(&out.DueMerges, &out.DueHours, &out.NotifiedRun, &out.UpdatedBy)
	if errors.Is(err, ErrNoRows) {
		return out, ErrProjectNotFound
	}
	return out, err
}

func (s *Store) SetCheckRunDue(ctx context.Context, project string, rule CheckRunRule, by string) (CheckRunDue, error) {
	out := CheckRunDue{Project: project}
	if !validName(project) {
		return out, invalidRun("project")
	}
	if rule.Off {
		if rule.Merges != 0 || rule.Hours != 0 {
			return out, invalidRun("off")
		}
	} else {
		if rule.Merges < 1 {
			return out, invalidRun("due_merges")
		}
		if rule.Hours < 1 {
			return out, invalidRun("due_hours")
		}
	}
	err := s.retryTx(ctx, func() error {
		tx, release, err := s.begin(ctx)
		if err != nil {
			return err
		}
		defer release()
		defer tx.Rollback(ctx)
		if err = s.lockCheckProject(ctx, tx, project); err != nil {
			return err
		}
		if rule.Off {
			_, err = tx.Exec(ctx, s.q("DELETE FROM check_run_due WHERE project=$1", "DELETE FROM check_run_due WHERE project=?"), project)
		} else {
			_, err = tx.Exec(ctx, s.q(
				`INSERT INTO check_run_due(project,due_merges,due_hours,updated_by) VALUES($1,$2,$3,$4)
 ON CONFLICT(project) DO UPDATE SET due_merges=excluded.due_merges,due_hours=excluded.due_hours,updated_by=excluded.updated_by`,
				`INSERT INTO check_run_due(project,due_merges,due_hours,updated_by) VALUES(?,?,?,?) AS incoming
 ON DUPLICATE KEY UPDATE due_merges=incoming.due_merges,due_hours=incoming.due_hours,updated_by=incoming.updated_by`), project, rule.Merges, rule.Hours, by)
			if err == nil {
				out.DueMerges, out.DueHours, out.UpdatedBy = rule.Merges, rule.Hours, by
				err = tx.QueryRow(ctx, s.q("SELECT notified_run FROM check_run_due WHERE project=$1", "SELECT notified_run FROM check_run_due WHERE project=?"), project).Scan(&out.NotifiedRun)
			}
		}
		if err != nil {
			return err
		}
		return tx.Commit(ctx)
	})
	return out, err
}
