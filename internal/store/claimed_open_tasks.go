package store

import (
	"context"
	"encoding/json"
	"errors"
	"time"
)

// ClaimedOpenTask is one open (non-settled) task held by a claimant.
type ClaimedOpenTask struct {
	ID        int64     `json:"id"`
	Title     string    `json:"title"`
	Lane      string    `json:"lane"`
	Project   *string   `json:"project"`
	State     string    `json:"state"`
	JobID     string    `json:"job_id"`
	UpdatedAt time.Time `json:"updated_at"`
}

// ClaimedOpenTaskGroup is one claimed_by's open tasks: the total count, the
// first limit tasks by updated_at then id, and whether the list was cut.
type ClaimedOpenTaskGroup struct {
	ClaimedBy string            `json:"claimed_by"`
	Count     int               `json:"count"`
	Truncated bool              `json:"truncated"`
	Tasks     []ClaimedOpenTask `json:"tasks"`
}

// ClaimedOpenTasks lists open tasks with a non-empty claimed_by, grouped by
// claimed_by. A non-empty agent limits the read to that claimed_by. Groups are
// ordered by claimed_by, tasks by updated_at then id; each group lists at most
// limit tasks. Both reads are bounded and run the same SQL on PostgreSQL and
// MySQL (orderSQL translates the ordered $n placeholders).
func (s *Store) ClaimedOpenTasks(ctx context.Context, agent string, limit int) ([]ClaimedOpenTaskGroup, error) {
	if limit < 1 {
		return nil, errors.New("invalid claimed open tasks limit")
	}
	const groupCounts = `SELECT claimed_by,COUNT(*) FROM tasks
		WHERE state NOT IN (` + settledStatesSQL + `) AND claimed_by<>'' AND ($1='' OR claimed_by=$2)
		GROUP BY claimed_by ORDER BY claimed_by`
	rows, err := s.db().Query(ctx, s.orderSQL(groupCounts), agent, agent)
	if err != nil {
		return nil, err
	}
	groups := []ClaimedOpenTaskGroup{}
	index := map[string]int{}
	totalLimit := 0
	for rows.Next() {
		var claimedBy string
		var count int
		if err := rows.Scan(&claimedBy, &count); err != nil {
			rows.Close()
			return nil, err
		}
		index[claimedBy] = len(groups)
		groups = append(groups, ClaimedOpenTaskGroup{
			ClaimedBy: claimedBy,
			Count:     count,
			Tasks:     []ClaimedOpenTask{},
		})
		if count < limit {
			totalLimit += count
		} else {
			totalLimit += limit
		}
	}
	if err := rows.Err(); err != nil {
		rows.Close()
		return nil, err
	}
	rows.Close()
	if len(groups) == 0 {
		return groups, nil
	}
	const groupTasks = `SELECT id,claimed_by,title,lane,project,state,refs,updated_at FROM (
		SELECT id,claimed_by,title,lane,project,state,refs,updated_at,
			ROW_NUMBER() OVER (PARTITION BY claimed_by ORDER BY updated_at,id) AS rn
		FROM tasks
		WHERE state NOT IN (` + settledStatesSQL + `) AND claimed_by<>'' AND ($1='' OR claimed_by=$2)
	) ranked
	WHERE rn<=$3
	ORDER BY claimed_by,updated_at,id
	LIMIT $4`
	rows, err = s.db().Query(ctx, s.orderSQL(groupTasks), agent, agent, limit, totalLimit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	for rows.Next() {
		var (
			id                            int64
			claimedBy, title, lane, state string
			project                       *string
			refsRaw                       []byte
			updatedAt                     time.Time
		)
		if err := rows.Scan(&id, &claimedBy, &title, &lane, &project, &state, &refsRaw, &updatedAt); err != nil {
			return nil, err
		}
		var refs TaskRefs
		if err := json.Unmarshal(refsRaw, &refs); err != nil {
			return nil, err
		}
		i, ok := index[claimedBy]
		if !ok {
			continue
		}
		groups[i].Tasks = append(groups[i].Tasks, ClaimedOpenTask{
			ID:        id,
			Title:     title,
			Lane:      lane,
			Project:   project,
			State:     state,
			JobID:     refs.JobID,
			UpdatedAt: updatedAt,
		})
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	for i := range groups {
		groups[i].Truncated = groups[i].Count > len(groups[i].Tasks)
	}
	return groups, nil
}
