package store

import (
	"context"
	"encoding/json"
	"errors"
	"strconv"
	"time"
)

// How a dots result was used reaches three readers (hk 12436): a comment on
// the request task (SetDotsAdoption), the agent's recent_results in
// agent_inbox, and the requester lane's results_without_use when it files its
// next request.

const (
	// dotsRecentResultsMax and dotsRecentResultsAge bound recent_results.
	dotsRecentResultsMax = 20
	dotsRecentResultsAge = 30 * 24 * time.Hour
	// dotsWithoutUseMax bounds results_without_use, which lists results older
	// than dotsWithoutUseMinAge and younger than dotsRecentResultsAge.
	dotsWithoutUseMax    = 5
	dotsWithoutUseMinAge = 24 * time.Hour
)

// DotsResultUse is one RESULT of a request and the use recorded for it. State
// is the adoption state. Ref, Line and RecordedAt are absent until a use is
// recorded; Line is the comment written on the request task.
type DotsResultUse struct {
	TaskID     int64      `json:"task_id"`
	Title      string     `json:"title"`
	ResultID   int64      `json:"result_id"`
	CreatedAt  time.Time  `json:"created_at"`
	State      string     `json:"state"`
	Ref        string     `json:"ref,omitempty"`
	Line       string     `json:"line,omitempty"`
	RecordedAt *time.Time `json:"recorded_at,omitempty"`
}

// dotsUseRequestTx locks and returns the request task a result belongs to, or
// nil when the result has no task or its task is not a request.
func dotsUseRequestTx(ctx context.Context, tx transaction, taskID *int64) (*Task, error) {
	if taskID == nil {
		return nil, nil
	}
	var x Task
	if err := scanTask(tx.QueryRow(ctx, sqlFor(tx, `SELECT `+taskColumns+` FROM tasks WHERE id=$1 FOR UPDATE`, `SELECT `+taskColumns+` FROM tasks WHERE id=? FOR UPDATE`), *taskID), &x); err != nil {
		return nil, err
	}
	if _, request := serviceRequestTarget(x); !request {
		return nil, nil
	}
	return &x, nil
}

// dotsUseLastLineTx reads the comment last written for the result, "" when
// none was. The comment is found by its id in the task's refs, never by text.
func dotsUseLastLineTx(ctx context.Context, tx transaction, request Task, resultID int64) (string, error) {
	commentID := request.Refs.DotsUse[resultID]
	if commentID == 0 {
		return "", nil
	}
	var body string
	err := tx.QueryRow(ctx, sqlFor(tx, `SELECT body FROM task_comments WHERE id=$1 AND task_id=$2`, `SELECT body FROM task_comments WHERE id=? AND task_id=?`), commentID, request.ID).Scan(&body)
	if errors.Is(err, ErrNoRows) {
		return "", nil
	}
	return body, err
}

// writeDotsUseLineTx writes the line as a comment on the request task and keeps
// its id in refs.dots_use. It queues no notice and leaves the task's state and
// updated_at alone, so an agent's START still matches the revision it read. The
// caller holds the comment insert lock and the task row. The returned function
// is the work that follows the commit.
func (s *Store) writeDotsUseLineTx(ctx context.Context, tx transaction, taskID, resultID int64, by, line string, at time.Time) (func(), error) {
	if err := CheckTaskCommentBody(line); err != nil {
		return nil, err
	}
	var comment TaskComment
	if err := insertDotsAnswerCommentTx(ctx, tx, &comment, taskID, line, by, at); err != nil {
		return nil, err
	}
	op, enqueued, err := s.enqueueYTCommentTx(ctx, tx, comment)
	if err != nil {
		return nil, err
	}
	patch, err := json.Marshal(map[int64]int64{resultID: comment.ID})
	if err != nil {
		return nil, err
	}
	if _, err := tx.Exec(ctx, sqlFor(tx,
		`UPDATE tasks SET refs=jsonb_set(refs,'{dots_use}',COALESCE(refs->'dots_use','{}'::jsonb)||$1::jsonb) WHERE id=$2`,
		`UPDATE tasks SET refs=JSON_MERGE_PATCH(refs,JSON_OBJECT('dots_use',CAST(? AS JSON))) WHERE id=?`), string(patch), taskID); err != nil {
		return nil, err
	}
	return func() { logYTCommentEnqueued(comment, op, enqueued) }, nil
}

// RecentDotsResults lists one service's RESULTs of the last 30 days, at most
// 20: the newest recorded use first, then those without one, newest first. It
// runs one statement for the rows and one for their lines.
func (s *Store) RecentDotsResults(ctx context.Context, service string) ([]DotsResultUse, error) {
	if !ValidMCPService(service) {
		return nil, ErrServiceRequired
	}
	// serviceRequestTarget's rule for whose a request is.
	const recent = `SELECT r.task_id,t.title,r.id,r.created_at,r.adoption_state,COALESCE(r.adopted_ref,''),r.adopted_at,t.refs
		FROM dots_results r JOIN tasks t ON t.id=r.task_id
		WHERE r.kind='RESULT' AND r.created_at>$1 AND t.source='dots' AND t.source_ref LIKE 'hk-%'
		AND (t.target_service=$2 OR ($3='dots' AND t.target_service IS NULL AND t.lane='dots'))`
	const tail = ` r.created_at DESC,r.id DESC LIMIT $4`
	// MySQL sorts NULL last under DESC; PostgreSQL has to be told.
	query := s.q(recent+` ORDER BY r.adopted_at DESC NULLS LAST,`+tail, placeholderRE.ReplaceAllString(recent+` ORDER BY r.adopted_at DESC,`+tail, "?"))
	return s.dotsResultUses(ctx, query, time.Now().UTC().Add(-dotsRecentResultsAge), service, service, dotsRecentResultsMax)
}

// ListDotsResultsWithoutUse lists the RESULTs of one requester lane that are
// older than a day, younger than 30 and have no recorded use: the newest 5.
func (s *Store) ListDotsResultsWithoutUse(ctx context.Context, lane string) ([]DotsResultUse, error) {
	if !validName(lane) {
		return nil, errors.New("invalid dots results query: requester lane must match [A-Za-z0-9._-]{1,128}")
	}
	now := time.Now().UTC()
	return s.dotsResultUses(ctx, s.orderSQL(`SELECT r.task_id,t.title,r.id,r.created_at,r.adoption_state,COALESCE(r.adopted_ref,''),r.adopted_at,t.refs
		FROM dots_results r JOIN tasks t ON t.id=r.task_id
		WHERE r.kind='RESULT' AND r.adoption_state='pending_review' AND r.created_at<$1 AND r.created_at>$2
		AND t.source='dots' AND t.source_ref LIKE 'hk-%' AND t.parent_lane=$3
		ORDER BY r.created_at DESC,r.id DESC LIMIT $4`),
		now.Add(-dotsWithoutUseMinAge), now.Add(-dotsRecentResultsAge), lane, dotsWithoutUseMax)
}

// dotsResultUses runs a DotsResultUse query and then reads, in one statement,
// the comments its rows' refs name.
func (s *Store) dotsResultUses(ctx context.Context, query string, args ...any) ([]DotsResultUse, error) {
	rs, err := s.db().Query(ctx, query, args...)
	if err != nil {
		return nil, err
	}
	defer rs.Close()
	out := []DotsResultUse{}
	// lines maps a comment id to the index in out that shows it.
	lines := map[int64]int{}
	ids := []int64{}
	for rs.Next() {
		var x DotsResultUse
		var raw []byte
		if err := rs.Scan(&x.TaskID, &x.Title, &x.ResultID, &x.CreatedAt, &x.State, &x.Ref, &x.RecordedAt, &raw); err != nil {
			return nil, err
		}
		var refs TaskRefs
		if _, err := scanJSONB(raw, &refs); err != nil {
			return nil, errors.New("dots results: task " + strconv.FormatInt(x.TaskID, 10) + " has unreadable refs: " + err.Error())
		}
		if commentID := refs.DotsUse[x.ResultID]; commentID != 0 {
			lines[commentID] = len(out)
			ids = append(ids, commentID)
		}
		out = append(out, x)
	}
	if err := rs.Err(); err != nil {
		return nil, err
	}
	rs.Close()
	if len(ids) == 0 {
		return out, nil
	}
	comments, err := s.queryByIDs(ctx, `SELECT id,body FROM task_comments WHERE id=ANY($1)`, `SELECT id,body FROM task_comments WHERE id IN (%s)`, ids)
	if err != nil {
		return nil, err
	}
	defer comments.Close()
	for comments.Next() {
		var id int64
		var body string
		if err := comments.Scan(&id, &body); err != nil {
			return nil, err
		}
		out[lines[id]].Line = body
	}
	return out, comments.Err()
}
