package store

import (
	"context"
	"fmt"
	"strings"
	"time"
)

// milestoneTaskOrder is the list order of a milestone's tasks: the open states
// first, then the merged group, then the dropped group. Tasks with the same
// state are ordered by id. Every current state appears once; a state missing
// here would sort after all the others.
//
// icebox sits among the open states, before merged, because a held task is
// unfinished and milestoneOpenSQL counts it as open. The console's
// STATE_GROUP_ORDER (web/console/src/shared/states.ts) lists icebox last, so the
// two orders differ at icebox on purpose.
var milestoneTaskOrder = []string{
	StateTriage, StateBacklog, StateUnstarted, StateResearching, StateDeveloping, StateReviewing, StateIcebox,
	StateMerged, StateDeployed, StateCompleted,
	StateDropped, StateDuplicate,
}

// milestoneReadSeam is a test-only barrier run by MilestoneWithTasks after its
// counts are read and before its tasks and blockers are. Production code leaves
// it nil; it is unexported and unreachable from any network surface.
var milestoneReadSeam func(ctx context.Context)

// milestoneTaskRankSQL is milestoneTaskOrder as a CASE on tasks.state. The
// states are constants of this package, so they are written in as literals.
var milestoneTaskRankSQL = func() string {
	var b strings.Builder
	b.WriteString("CASE state")
	for i, state := range milestoneTaskOrder {
		fmt.Fprintf(&b, " WHEN '%s' THEN %d", state, i)
	}
	fmt.Fprintf(&b, " ELSE %d END", len(milestoneTaskOrder))
	return b.String()
}()

// MilestoneTask is a task of a milestone with the open tasks that block it.
// BlockedBy holds the ids of those blockers in id order; it is empty, never
// nil, when nothing blocks the task.
type MilestoneTask struct {
	Task
	BlockedBy []int64 `json:"blocked_by"`
}

// MilestoneDetail is one milestone with its counts and its first tasks in list
// order. Truncated is true when the milestone holds more tasks than Tasks has.
type MilestoneDetail struct {
	Milestone MilestoneSummary
	Tasks     []MilestoneTask
	Truncated bool
}

// MilestoneWithTasks reads milestone id with its counts and up to limit of its
// tasks, in milestoneTaskOrder. The counts and BlockedBy use one rule
// (openBlockerSQL), so the number of tasks with a non-empty BlockedBy equals
// the milestone's Blocked count. Stalled is read at now. An id no milestone has
// answers ErrMilestoneNotFound. The read is a fixed number of queries, however
// many tasks the milestone holds.
//
// The queries share one read snapshot (beginSnapshotA5): a blocker merged by a
// write that commits between them is seen by none of them, so the counts and
// the blocked_by lists agree.
func (s *Store) MilestoneWithTasks(ctx context.Context, id int64, limit int, now time.Time) (MilestoneDetail, error) {
	tx, err := s.beginSnapshotA5(ctx)
	if err != nil {
		return MilestoneDetail{}, err
	}
	defer tx.Rollback(ctx)
	summaries, err := s.milestoneSummaries(ctx, tx, " WHERE m.id="+s.q("$1", "?"), id)
	if err != nil {
		return MilestoneDetail{}, err
	}
	if len(summaries) == 0 {
		return MilestoneDetail{}, ErrMilestoneNotFound
	}
	out := MilestoneDetail{Milestone: summaries[0]}
	if milestoneReadSeam != nil {
		milestoneReadSeam(ctx)
	}
	rows, err := tx.Query(ctx, `SELECT `+taskColumns+` FROM tasks WHERE milestone_id=`+s.q("$1", "?")+
		` ORDER BY `+milestoneTaskRankSQL+`,id LIMIT `+s.q("$2", "?"), id, limit+1)
	if err != nil {
		return MilestoneDetail{}, err
	}
	tasks, err := collectRows(rows, func(r row) (Task, error) {
		var x Task
		err := scanTask(r, &x)
		return x, err
	})
	if err != nil {
		return MilestoneDetail{}, err
	}
	if len(tasks) > limit {
		out.Truncated = true
		tasks = tasks[:limit]
	}
	if err := s.markStalled(ctx, tx, tasks, now); err != nil {
		return MilestoneDetail{}, err
	}
	blockers, err := s.milestoneBlockers(ctx, tx, id)
	if err != nil {
		return MilestoneDetail{}, err
	}
	out.Tasks = make([]MilestoneTask, 0, len(tasks))
	for _, x := range tasks {
		by := blockers[x.ID]
		if by == nil {
			by = []int64{}
		}
		out.Tasks = append(out.Tasks, MilestoneTask{Task: x, BlockedBy: by})
	}
	return out, nil
}

// milestoneBlockers maps the open tasks of milestone id to the open tasks that
// block them, in id order. It is one query for the whole milestone; the rule is
// openBlockerSQL, and the blocked task is limited to the open states the
// milestone counts use, so a finished or dropped task never lists blockers.
func (s *Store) milestoneBlockers(ctx context.Context, q querier, id int64) (map[int64][]int64, error) {
	rows, err := q.Query(ctx, `SELECT r.dst_id,b.id FROM tasks t
		JOIN task_relations r ON r.dst_id=t.id JOIN tasks b ON b.id=r.src_id
		WHERE t.milestone_id=`+s.q("$1", "?")+` AND t.state IN (`+milestoneOpenSQL+`) AND `+openBlockerSQL+` ORDER BY r.dst_id,b.id`, id)
	if err != nil {
		return nil, err
	}
	edges, err := collectRows(rows, func(r row) ([2]int64, error) {
		var e [2]int64
		err := r.Scan(&e[0], &e[1])
		return e, err
	})
	if err != nil {
		return nil, err
	}
	out := map[int64][]int64{}
	for _, e := range edges {
		out[e[0]] = append(out[e[0]], e[1])
	}
	return out, nil
}
