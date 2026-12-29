package store

import (
	"context"
	"errors"
	"fmt"
	"time"
)

// CheckRunNotice describes a new outbox row committed by a pass.
type CheckRunNotice struct {
	Project     string
	Run, Merges int64
}

func (d CheckRunDue) due(run, merges, hours int64) bool {
	return run != 0 && run != d.NotifiedRun && merges > 0 &&
		(merges >= d.DueMerges || hours >= d.DueHours)
}

func (n CheckRunNotice) text(start time.Time, hours int64, rule CheckRunDue) string {
	return fmt.Sprintf("[check-run] %s: 점검 실행 시기 | %d차 실행(%s) 이후 PR %d개 머지, %d시간 지남 | 기준: PR %d개 또는 %d시간 | 미뤄도 됩니다. 기록: handoffkeep tasks check-run add --project %s --file <파일>",
		n.Project, n.Run, start.In(driftKST).Format("01-02 15:04"), n.Merges, hours, rule.DueMerges, rule.DueHours, n.Project)
}

// NotifyDueCheckRuns decides each configured project in its own transaction.
func (s *Store) NotifyDueCheckRuns(ctx context.Context, now time.Time) ([]CheckRunNotice, error) {
	rows, err := s.db().Query(ctx, "SELECT project FROM check_run_due ORDER BY project")
	if err != nil {
		return nil, err
	}
	projects, err := collectRows(rows, rowTo[string])
	if err != nil {
		return nil, err
	}
	var notices []CheckRunNotice
	var failed []error
	for _, project := range projects {
		if err := ctx.Err(); err != nil {
			failed = append(failed, err)
			break
		}
		n, err := s.notifyCheckProject(ctx, project, now.UTC())
		if err != nil {
			failed = append(failed, fmt.Errorf("project %s: %w", project, err))
		} else if n.Run != 0 {
			notices = append(notices, n)
		}
	}
	return notices, errors.Join(failed...)
}

func (s *Store) notifyCheckProject(ctx context.Context, project string, now time.Time) (CheckRunNotice, error) {
	var notice CheckRunNotice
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
		notice, err = s.checkRunNoticeTx(ctx, tx, project, now)
		if err != nil {
			return err
		}
		return tx.Commit(ctx)
	})
	if err != nil {
		return CheckRunNotice{}, err
	}
	return notice, nil
}

func (s *Store) checkRunNoticeTx(ctx context.Context, tx transaction, project string, now time.Time) (CheckRunNotice, error) {
	const latest = `SELECT d.due_merges,d.due_hours,d.notified_run,r.run_number,r.started_at
		FROM check_run_due d JOIN check_runs r ON r.project=d.project
		WHERE d.project=$1 ORDER BY r.run_number DESC LIMIT 1`
	var rule CheckRunDue
	var run int64
	var raw string
	err := tx.QueryRow(ctx, s.q(latest, mysqlPlaceholders(latest)), project).Scan(&rule.DueMerges, &rule.DueHours, &rule.NotifiedRun, &run, &raw)
	if errors.Is(err, ErrNoRows) {
		return CheckRunNotice{}, nil
	}
	if err != nil {
		return CheckRunNotice{}, err
	}
	if run == rule.NotifiedRun {
		return CheckRunNotice{}, nil
	}
	start, err := time.Parse(time.RFC3339Nano, raw)
	if err != nil {
		return CheckRunNotice{}, err
	}
	merges, err := s.checkRunMerges(ctx, tx, project, start)
	if err != nil {
		return CheckRunNotice{}, err
	}
	hours := int64(now.Sub(start) / time.Hour)
	if !rule.due(run, merges, hours) {
		return CheckRunNotice{}, nil
	}
	lane, err := dotsNoteOwnerTx(ctx, tx, &project)
	if err != nil {
		return CheckRunNotice{}, err
	}
	notice := CheckRunNotice{Project: project, Run: run, Merges: merges}
	event := fmt.Sprintf("check-run-due:%s:%d", project, run)
	added, err := insertNotificationOutboxOnce(ctx, tx, OutboxKindTaskDrift, lane, event, notice.text(start, hours, rule), now)
	if err != nil {
		return CheckRunNotice{}, err
	}
	// Turning the rule off deletes its marker, but the event id survives.
	_, err = tx.Exec(ctx, s.q("UPDATE check_run_due SET notified_run=$1 WHERE project=$2", "UPDATE check_run_due SET notified_run=? WHERE project=?"), run, project)
	if err != nil || !added {
		return CheckRunNotice{}, err
	}
	return notice, nil
}

func (s *Store) checkRunMerges(ctx context.Context, tx transaction, project string, start time.Time) (int64, error) {
	// Event timestamps have microsecond precision. Round the inclusive lower
	// bound up so a fractional start never admits an earlier event.
	if floor := start.Truncate(time.Microsecond); floor.Before(start) {
		start = floor.Add(time.Microsecond)
	}
	var merges int64
	err := tx.QueryRow(ctx, s.q(
		`SELECT COUNT(DISTINCT NULLIF(e.refs->>'pr',''))
		 FROM task_events e JOIN tasks t ON t.id=e.task_id
		 WHERE t.project=$1 AND e.kind='transition' AND e."to"='merged'
		 AND e.applied AND e.source=$2 AND e.at >= $3`,
		"SELECT COUNT(DISTINCT NULLIF(JSON_UNQUOTE(JSON_EXTRACT(e.refs,'$.pr')) COLLATE utf8mb4_0900_bin,'')) "+
			"FROM task_events e JOIN tasks t ON t.id=e.task_id "+
			"WHERE t.project=? AND e.kind='transition' AND e.`to`='merged' "+
			"AND e.applied AND e.source=? AND e.at >= ? "+
			"AND JSON_TYPE(JSON_EXTRACT(e.refs,'$.pr')) COLLATE utf8mb4_0900_bin='STRING'"),
		project, SourceMergewakeMerge, start).Scan(&merges)
	return merges, err
}
