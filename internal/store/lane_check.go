package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"

	"github.com/mgh3326/handoffkeep/internal/guard"
)

// The per-lane wake check (operator decision 418, hk 5201; design
// design/2026-11-18/hk5112-track-b §10). Once per tick the check finds, for
// each design lane, the state that needs a look and queues one lane_check
// notice through the hub. It judges nothing and starts nothing: the design
// session decides what to do on the wake.
//
// Findings are ids only:
//
//	order_unacked   an order to this lane is not acknowledged
//	blocker_landed  a backlog or unstarted task's every blocker is settled,
//	                and the last of them settled after the task last moved,
//	                with no open wait and no open decision request
//	kept_backlog    a priority 1 or 2 backlog task older than 24h, with no
//	                open wait, no open decision request and no claim
//	triage_stale    a triage task created over 24h ago, with no open wait and
//	                no open decision request (a ticket-set child whose parent
//	                is in triage is left out). The owner is the task's project
//	                design lane, or operator-desk when there is none; the
//	                task's own lane is ignored. operator-desk gets this
//	                finding.
//	room_to_run     the lane has no started task with a live job while
//	                kept_backlog or blocker_landed is non-empty (both lists
//	                already exclude tasks with an open wait or decision)
//	wait_cleared    a task whose wait cleared since the lane last looked
//	comments_blocked a task that cannot take a comment now: not in a terminal
//	                state and not in the discussion lane, with either a
//	                yt_issue_intents row older than 10m or a yt_task_bindings
//	                row whose project disagrees with the task's hk project's
//	                YouTrack mapping. Computed only when comments authority is
//	                youtrack and the comments and issues modes are on. The
//	                owner is the design lane of hk project handoffkeep, or
//	                operator-desk when it has none or is operator-desk; no
//	                other lane gets it.
//
// A lane whose last look carries the current findings hash is skipped, so
// only a change of state re-notices it. The notice's event id carries the
// same hash and a 6-hour bucket, so the hub refuses a repeat inside a bucket
// and an unchanged state is noticed again after it.

// The finding names, in the order a notice lists them.
const (
	LaneFindingOrderUnacked    = "order_unacked"
	LaneFindingBlockerLanded   = "blocker_landed"
	LaneFindingKeptBacklog     = "kept_backlog"
	LaneFindingTriageStale     = "triage_stale"
	LaneFindingRoomToRun       = "room_to_run"
	LaneFindingWaitCleared     = "wait_cleared"
	LaneFindingCommentsBlocked = "comments_blocked"
)

const (
	// laneCheckBucketSeconds is the re-notice interval of one unchanged,
	// unlooked state: 6 hours.
	laneCheckBucketSeconds = 6 * 60 * 60
	// laneCheckNoticeMaxIDs is how many task ids one finding lists in the
	// notice text; the rest are a count.
	laneCheckNoticeMaxIDs = 10
	// laneCheckKeptBacklogAge is how long a priority 1 or 2 backlog task may
	// sit untouched before it is a kept_backlog finding.
	laneCheckKeptBacklogAge = 24 * time.Hour
	// laneCheckTriageStaleAge is how long an intake may sit in triage before
	// the check names it to its project's owner (operator decision 576).
	laneCheckTriageStaleAge = 24 * time.Hour
	// laneCheckTriageStaleExit is the one fixed hint a triage_stale finding
	// carries: the three exits that take a task out of triage.
	laneCheckTriageStaleExit = "[exit: tasks transition <id> --to backlog --priority N --kind K; --to dropped --note TEXT; --to duplicate --duplicate-of ID --note TEXT]"
	// laneCheckCommentsBlockedAge is how long an issue intent may sit before
	// it counts as a task that cannot take a comment now.
	laneCheckCommentsBlockedAge = 10 * time.Minute
	// laneCheckCommentsBlockedFix is the one fixed hint a comments_blocked
	// finding carries.
	laneCheckCommentsBlockedFix = "[fix: map the hk project with youtrack projects put, or move the issue]"
	// laneCheckCommentsBlockedProject is the hk project whose design lane owns
	// comments_blocked, because hk's own lane fixes hk's project mappings.
	laneCheckCommentsBlockedProject = "handoffkeep"
	// laneLookStoreActor and laneLookClearedNote are the clearing row the
	// check writes when a lane's findings go empty: no lane looked, so the
	// metrics do not count it as a look.
	laneLookStoreActor  = "hk-lane-check"
	laneLookClearedNote = "cleared: no findings"
)

// ErrLaneLookInvalid is a malformed look write: a lane name, a notice event
// id that is not this lane's lane_check id, or a note the store refuses.
var ErrLaneLookInvalid = errors.New("lane_look_invalid")

// LaneCheckFinding is one finding and the task ids it names.
type LaneCheckFinding struct {
	Name    string  `json:"name"`
	TaskIDs []int64 `json:"task_ids"`
}

// LaneCheck is one lane's findings and the identity of its notice.
type LaneCheck struct {
	Lane     string             `json:"lane"`
	Findings []LaneCheckFinding `json:"findings"`
	// FindingsHash covers every finding, wait_cleared included: a newly
	// cleared wait changes the notice id, so it is not deduplicated away.
	FindingsHash string `json:"findings_hash"`
	// LookHash covers the findings a look leaves behind: wait_cleared is
	// excluded, because the look itself advances its baseline and removes
	// that finding. Comparing it is what stops a notice the lane looked at.
	LookHash string `json:"look_hash"`
	// LookEpoch is the id of the lane's newest look or clearing row. It makes
	// a notice id distinct from an earlier notice of the same findings: a
	// state that goes away and returns is noticed again even inside one
	// bucket, where the outbox would otherwise refuse the repeated id.
	LookEpoch     int64  `json:"look_epoch"`
	NoticeEventID string `json:"notice_event_id"`
}

// LaneLook is one recorded look.
type LaneLook struct {
	ID            int64     `json:"id"`
	Lane          string    `json:"lane"`
	NoticeEventID string    `json:"notice_event_id"`
	FindingsHash  string    `json:"findings_hash"`
	Note          string    `json:"note,omitempty"`
	Actor         string    `json:"actor"`
	CreatedAt     time.Time `json:"created_at"`
}

// LaneCheckEventID is the deterministic notice id of one lane's state in one
// 6-hour bucket, for one look epoch. The same findings, unlooked, inside a
// bucket give the same id, which the outbox refuses as a duplicate; a look or
// a clearing advances the epoch, so a state that returns later gets a new id.
func LaneCheckEventID(lane, hash string, epoch int64, now time.Time) string {
	return fmt.Sprintf("lanecheck-%s-%s-e%d-%d", lane, hash, epoch, now.UTC().Unix()/laneCheckBucketSeconds)
}

var (
	laneCheckHashRE   = regexp.MustCompile(`^[0-9a-f]{8}$`)
	laneCheckDigitsRE = regexp.MustCompile(`^[0-9]+$`)
)

// ParseLaneCheckEventID splits a lane_check notice id into its lane and
// findings hash, ignoring the epoch and bucket segments. It is how a look
// binds the id it was given to the lane and state it names. The older format
// without an epoch segment is still read.
func ParseLaneCheckEventID(eventID string) (lane, hash string, ok bool) {
	rest, found := strings.CutPrefix(eventID, "lanecheck-")
	if !found {
		return "", "", false
	}
	// Bucket, then an optional e<epoch> segment, then the hash.
	i := strings.LastIndex(rest, "-")
	if i < 0 || !laneCheckDigitsRE.MatchString(rest[i+1:]) {
		return "", "", false
	}
	rest = rest[:i]
	if j := strings.LastIndex(rest, "-"); j >= 0 {
		if seg := rest[j+1:]; strings.HasPrefix(seg, "e") && laneCheckDigitsRE.MatchString(seg[1:]) {
			rest = rest[:j]
		}
	}
	i = strings.LastIndex(rest, "-")
	if i <= 0 {
		return "", "", false
	}
	hash = rest[i+1:]
	if !laneCheckHashRE.MatchString(hash) {
		return "", "", false
	}
	return rest[:i], hash, true
}

// laneCheckHash is the sha8 of the sorted finding tokens ("name:id", and the
// finding name alone when it names no task). A change in any finding or id
// changes it.
func laneCheckHash(findings []LaneCheckFinding) string {
	var parts []string
	for _, f := range findings {
		if len(f.TaskIDs) == 0 {
			parts = append(parts, f.Name)
			continue
		}
		for _, id := range f.TaskIDs {
			parts = append(parts, f.Name+":"+strconv.FormatInt(id, 10))
		}
	}
	sort.Strings(parts)
	sum := sha256.Sum256([]byte(strings.Join(parts, "\n")))
	return hex.EncodeToString(sum[:])[:8]
}

// LaneCheckNoticeText is the lane notice body. It lists each finding with up
// to ten task ids plus a count, a triage_stale finding carries the fixed exit
// hint, a comments_blocked finding carries the fixed fix hint, and the text
// says how the lane records its look.
func LaneCheckNoticeText(c LaneCheck) string {
	var b strings.Builder
	fmt.Fprintf(&b, "lane %s needs a look", c.Lane)
	for _, f := range c.Findings {
		fmt.Fprintf(&b, "; %s:", f.Name)
		if len(f.TaskIDs) == 0 {
			b.WriteString(" yes")
			continue
		}
		n := len(f.TaskIDs)
		shown := f.TaskIDs
		if len(shown) > laneCheckNoticeMaxIDs {
			shown = shown[:laneCheckNoticeMaxIDs]
		}
		ids := make([]string, len(shown))
		for i, id := range shown {
			ids[i] = strconv.FormatInt(id, 10)
		}
		fmt.Fprintf(&b, " %s (%d)", strings.Join(ids, ", "), n)
		if f.Name == LaneFindingTriageStale {
			b.WriteString(" " + laneCheckTriageStaleExit)
		}
		if f.Name == LaneFindingCommentsBlocked {
			b.WriteString(" " + laneCheckCommentsBlockedFix)
		}
	}
	fmt.Fprintf(&b, " | look: handoffkeep lanes look %s --notice %s", c.Lane, c.NoticeEventID)
	return b.String()
}

// LaneChecks computes every active design lane's findings at now, and
// operator-desk's, which holds triage_stale and comments_blocked. A design
// lane is a project's design_lane. Every lane is returned in lane order,
// including one with no findings: RunLaneCheck records the empty state as the
// lane's last known state, so a finding that returns later is not mistaken for
// one already looked at.
func (s *Store) LaneChecks(ctx context.Context, now time.Time) ([]LaneCheck, error) {
	now = now.UTC()
	lanes, err := s.laneCheckLanes(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]LaneCheck, 0, len(lanes))
	for _, lane := range lanes {
		c, err := s.laneCheck(ctx, lane, now)
		if err != nil {
			return nil, err
		}
		out = append(out, c)
	}
	return out, nil
}

// laneCheckLanes reads the design lanes of active projects, never
// operator-desk, then adds operator-desk: it owns the triage_stale intakes of
// projects with no design session (hk 8691). Lanes come back in name order.
func (s *Store) laneCheckLanes(ctx context.Context) ([]string, error) {
	query := `SELECT DISTINCT design_lane FROM task_projects WHERE design_lane <> '' AND design_lane <> 'operator-desk' AND design_lane <> $1 ORDER BY design_lane`
	rows, err := s.db().Query(ctx, s.q(query, mysqlPlaceholders(query)), LaneDiscussion)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var lanes []string
	for rows.Next() {
		var lane string
		if err := rows.Scan(&lane); err != nil {
			return nil, err
		}
		lanes = append(lanes, lane)
	}
	if err := rows.Err(); err != nil {
		return nil, err
	}
	lanes = append(lanes, OperatorDeskLane)
	sort.Strings(lanes)
	return lanes, nil
}

// laneCheck computes one lane's findings. The store never decides "do this".
// operator-desk holds no design session, so only its triage_stale and
// comments_blocked findings are computed for it.
func (s *Store) laneCheck(ctx context.Context, lane string, now time.Time) (LaneCheck, error) {
	// The newest look is the wait_cleared baseline and the notice epoch: its
	// row id is the epoch.
	lastLook, epoch, looked, err := s.laneCheckLastLook(ctx, lane)
	if err != nil {
		return LaneCheck{}, fmt.Errorf("lane check %s: %w", LaneFindingWaitCleared, err)
	}
	findings := make([]LaneCheckFinding, 0, 6)
	add := func(name string, ids []int64) {
		findings = append(findings, LaneCheckFinding{Name: name, TaskIDs: ids})
	}

	triageStale, err := s.laneCheckTriageStale(ctx, lane, now)
	if err != nil {
		return LaneCheck{}, fmt.Errorf("lane check %s: %w", LaneFindingTriageStale, err)
	}
	commentsBlocked, err := s.laneCheckCommentsBlockedFor(ctx, lane, now)
	if err != nil {
		return LaneCheck{}, fmt.Errorf("lane check %s: %w", LaneFindingCommentsBlocked, err)
	}
	if lane == OperatorDeskLane {
		add(LaneFindingTriageStale, triageStale)
		add(LaneFindingCommentsBlocked, commentsBlocked)
		return laneCheckResult(lane, findings, epoch, now), nil
	}

	orderUnacked, err := s.laneCheckIDs(ctx, laneCheckOrderUnackedSQL, lane)
	if err != nil {
		return LaneCheck{}, fmt.Errorf("lane check %s: %w", LaneFindingOrderUnacked, err)
	}
	add(LaneFindingOrderUnacked, orderUnacked)

	blockerLanded, err := s.laneCheckIDs(ctx, laneCheckBlockerLandedSQL, lane)
	if err != nil {
		return LaneCheck{}, fmt.Errorf("lane check %s: %w", LaneFindingBlockerLanded, err)
	}
	add(LaneFindingBlockerLanded, blockerLanded)

	keptBacklog, err := s.laneCheckIDs(ctx, laneCheckKeptBacklogSQL, lane, now.Add(-laneCheckKeptBacklogAge))
	if err != nil {
		return LaneCheck{}, fmt.Errorf("lane check %s: %w", LaneFindingKeptBacklog, err)
	}
	add(LaneFindingKeptBacklog, keptBacklog)
	// triage_stale is not in room_to_run: triage work cannot start.
	add(LaneFindingTriageStale, triageStale)

	live, err := s.laneCheckLive(ctx, lane)
	if err != nil {
		return LaneCheck{}, fmt.Errorf("lane check %s: %w", LaneFindingRoomToRun, err)
	}
	if !live && len(keptBacklog)+len(blockerLanded) > 0 {
		// The room names the work that could start, so a notice that says
		// room_to_run lists those tasks.
		room := append(append([]int64{}, blockerLanded...), keptBacklog...)
		sort.Slice(room, func(i, j int) bool { return room[i] < room[j] })
		add(LaneFindingRoomToRun, room)
	}

	// wait_cleared needs the lane's last look as its baseline: a first notice
	// cannot say what was cleared since a look that never happened.
	var waitCleared []int64
	if looked {
		waitCleared, err = s.laneCheckIDs(ctx, laneCheckWaitClearedSQL, lane, lastLook)
		if err != nil {
			return LaneCheck{}, fmt.Errorf("lane check %s: %w", LaneFindingWaitCleared, err)
		}
	}
	add(LaneFindingWaitCleared, waitCleared)
	add(LaneFindingCommentsBlocked, commentsBlocked)
	return laneCheckResult(lane, findings, epoch, now), nil
}

// laneCheckResult drops the empty findings, so the hash and the text name only
// real state, and stamps the identity the notice and the look carry.
func laneCheckResult(lane string, findings []LaneCheckFinding, epoch int64, now time.Time) LaneCheck {
	kept := findings[:0]
	for _, f := range findings {
		if len(f.TaskIDs) > 0 {
			kept = append(kept, f)
		}
	}
	hash := laneCheckHash(kept)
	return LaneCheck{
		Lane:          lane,
		Findings:      kept,
		FindingsHash:  hash,
		LookHash:      laneCheckLookHash(kept),
		LookEpoch:     epoch,
		NoticeEventID: LaneCheckEventID(lane, hash, epoch, now),
	}
}

// laneCheckLookHash is the hash a look records: the stable findings, with
// wait_cleared left out because the look itself advances that baseline and
// removes the finding. A wait that clears after the look is new state and
// keeps the lane awake.
func laneCheckLookHash(findings []LaneCheckFinding) string {
	stable := make([]LaneCheckFinding, 0, len(findings))
	for _, f := range findings {
		if f.Name != LaneFindingWaitCleared {
			stable = append(stable, f)
		}
	}
	return laneCheckHash(stable)
}

// laneCheckIDs runs one finding query, binding lane plus any extra arguments.
func (s *Store) laneCheckIDs(ctx context.Context, query, lane string, extra ...any) ([]int64, error) {
	args := append([]any{lane}, extra...)
	rows, err := s.db().Query(ctx, s.q(query, mysqlPlaceholders(query)), args...)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// mysqlPlaceholders turns a PostgreSQL statement's $n parameters into MySQL's
// ? markers, in order. The finding statements use $n once each.
func mysqlPlaceholders(query string) string {
	return placeholderRE.ReplaceAllString(query, "?")
}

const laneCheckOrderUnackedSQL = `SELECT o.task_id FROM task_orders o
WHERE o.target_lane=$1 AND o.acked_at IS NULL AND o.withdrawn_at IS NULL
ORDER BY o.created_at, o.id`

// laneCheckNoOpenWaitSQL excludes the task t.id when it has an open hand wait
// or an open decision request (waits lists it as needs_operator). blocker_landed
// and kept_backlog both use it, so a task an operator or another lane is holding
// is not listed by either.
const laneCheckNoOpenWaitSQL = `NOT EXISTS (SELECT 1 FROM task_waits w WHERE w.task_id=t.id AND w.cleared_at IS NULL)
  AND NOT EXISTS (SELECT 1 FROM decision_requests d WHERE d.task_id=t.id AND d.status='open')`

// laneCheckBlockerLandedSQL: a backlog or unstarted task whose every live
// blocks source is settled, and whose newest settled source moved after the
// task last moved, with no open wait or decision request.
const laneCheckBlockerLandedSQL = `SELECT t.id FROM tasks t
WHERE t.lane=$1 AND t.state IN ('backlog','unstarted')
  AND ` + laneCheckNoOpenWaitSQL + `
  AND EXISTS (SELECT 1 FROM task_relations r WHERE r.kind='blocks' AND r.dst_id=t.id AND r.archived_at IS NULL)
  AND NOT EXISTS (SELECT 1 FROM task_relations r JOIN tasks b ON b.id=r.src_id
                  WHERE r.kind='blocks' AND r.dst_id=t.id AND r.archived_at IS NULL AND b.state NOT IN (` + settledStatesSQL + `))
  AND EXISTS (SELECT 1 FROM task_relations r JOIN tasks b ON b.id=r.src_id
              WHERE r.kind='blocks' AND r.dst_id=t.id AND r.archived_at IS NULL
                AND b.updated_at > COALESCE((SELECT max(e.at) FROM task_events e WHERE e.task_id=t.id AND e.kind='transition'), t.created_at))
ORDER BY t.id`

// laneCheckKeptBacklogSQL: a priority 1 or 2 backlog task older than the
// second argument (an instant), with no open hand wait, no open decision
// request (waits lists it as needs_operator) and no claim.
const laneCheckKeptBacklogSQL = `SELECT t.id FROM tasks t
WHERE t.lane=$1 AND t.state='backlog' AND t.priority IN (1,2)
  AND t.created_at < $2 AND t.claimed_by=''
  AND ` + laneCheckNoOpenWaitSQL + `
ORDER BY t.priority, t.created_at, t.id`

// laneCheckTriageStaleSQL: a triage task created before the second argument (an
// instant), with no open hand wait and no open decision request. A ticket-set
// child whose parent is in triage is left out: the parent stands for the set,
// as ListTriage shows it (its clause is the same). It returns the task's
// project design lane ("" when none), and laneCheckTriageStale resolves the
// owner from it with effectiveProjectOwner, so the owner rule is written once.
const laneCheckTriageStaleSQL = `SELECT t.id, COALESCE(p.design_lane,'') FROM tasks t
LEFT JOIN task_projects p ON p.name=t.project
WHERE t.state='triage' AND t.created_at < $1 AND t.lane <> $2
  AND ` + laneCheckNoOpenWaitSQL + `
  AND NOT EXISTS (SELECT 1 FROM ticket_sets ps JOIN tasks pt ON pt.id=ps.parent_task_id
                  WHERE ps.parent_task_id=t.parent_id AND pt.state='triage')
ORDER BY t.id`

// laneCheckTriageStale returns the ids of the stale intakes whose owner is lane.
// The task's own lane plays no part: the project decides who looks at it.
func (s *Store) laneCheckTriageStale(ctx context.Context, lane string, now time.Time) ([]int64, error) {
	rows, err := s.db().Query(ctx, s.q(laneCheckTriageStaleSQL, mysqlPlaceholders(laneCheckTriageStaleSQL)), now.Add(-laneCheckTriageStaleAge), LaneDiscussion)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		var designLane string
		if err := rows.Scan(&id, &designLane); err != nil {
			return nil, err
		}
		if effectiveProjectOwner(designLane) == lane {
			ids = append(ids, id)
		}
	}
	return ids, rows.Err()
}

// laneCheckCommentsNotSettledSQL is the non-terminal state list as a MySQL-
// and PostgreSQL-usable IN list. It is derived from TaskStates and
// IsSettledState, the terminal rule, so a new state joins the right side
// without a second list to maintain.
var laneCheckCommentsNotSettledSQL = func() string {
	var states []string
	for _, state := range TaskStates() {
		if !IsSettledState(state) {
			states = append(states, "'"+state+"'")
		}
	}
	return strings.Join(states, ",")
}()

// laneCheckCommentsBlockedOwner is the design lane of hk project handoffkeep,
// or operator-desk when it has no design lane or its lane is operator-desk.
func (s *Store) laneCheckCommentsBlockedOwner(ctx context.Context) (string, error) {
	var designLane string
	err := s.db().QueryRow(ctx, s.q(
		`SELECT design_lane FROM task_projects WHERE name=$1`,
		`SELECT design_lane FROM task_projects WHERE name=?`), laneCheckCommentsBlockedProject).Scan(&designLane)
	if errors.Is(err, ErrNoRows) {
		designLane = ""
	} else if err != nil {
		return "", err
	}
	return effectiveProjectOwner(designLane), nil
}

// laneCheckCommentsBlockedSQL lists tasks that cannot take a comment now:
// not terminal, not the discussion lane, with an old issue intent (its $2 is
// the age threshold) or a binding whose project_id is not the yt_project_id
// of the task's hk project (the project rule of ytBindingDisagreement,
// including its empty-project case). $1 is the discussion lane.
var laneCheckCommentsBlockedSQL = `SELECT t.id FROM tasks t
WHERE t.state IN (` + laneCheckCommentsNotSettledSQL + `) AND t.lane <> $1
  AND (
    EXISTS (SELECT 1 FROM yt_issue_intents i
            WHERE i.task_id=t.id AND i.recorded_at < $2)
    OR EXISTS (SELECT 1 FROM yt_task_bindings b
               WHERE b.task_id=t.id
                 AND NOT (
                   EXISTS (SELECT 1 FROM youtrack_projects p
                           WHERE p.hk_project=t.project AND p.yt_project_id=b.project_id)
                   OR (coalesce(t.project,'')=''
                       AND NOT EXISTS (SELECT 1 FROM youtrack_projects p2
                                       WHERE p2.yt_project_id=b.project_id))
                 ))
  )
ORDER BY t.id`

// laneCheckCommentsBlocked reads the finding query once, for the owner lane.
func (s *Store) laneCheckCommentsBlocked(ctx context.Context, now time.Time) ([]int64, error) {
	query := laneCheckCommentsBlockedSQL
	rows, err := s.db().Query(ctx, s.q(query, mysqlPlaceholders(query)), LaneDiscussion, now.Add(-laneCheckCommentsBlockedAge))
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	var ids []int64
	for rows.Next() {
		var id int64
		if err := rows.Scan(&id); err != nil {
			return nil, err
		}
		ids = append(ids, id)
	}
	return ids, rows.Err()
}

// laneCheckCommentsBlockedFor computes comments_blocked only for its owner
// lane and only when comments authority is youtrack and both the comments and
// issues modes are on.
func (s *Store) laneCheckCommentsBlockedFor(ctx context.Context, lane string, now time.Time) ([]int64, error) {
	if s.ytCommentsModeNow() != YTCommentsOn {
		return nil, nil
	}
	if m, _ := s.ytIssuesNow(); m != YTIssuesOn {
		return nil, nil
	}
	side, err := s.YTAuthorityOf(ctx, YTAuthorityComments)
	if err != nil {
		return nil, err
	}
	if side != YTAuthorityYouTrack {
		return nil, nil
	}
	owner, err := s.laneCheckCommentsBlockedOwner(ctx)
	if err != nil {
		return nil, err
	}
	if lane != owner {
		return nil, nil
	}
	return s.laneCheckCommentsBlocked(ctx, now)
}

const laneCheckWaitClearedSQL = `SELECT w.task_id FROM task_waits w JOIN tasks t ON t.id=w.task_id
WHERE t.lane=$1 AND w.cleared_at IS NOT NULL AND w.cleared_at > $2
ORDER BY w.cleared_at DESC, w.id DESC`

// laneCheckLive reports whether the lane has a task in developing or
// reviewing with a live job.
func (s *Store) laneCheckLive(ctx context.Context, lane string) (bool, error) {
	var live bool
	err := s.db().QueryRow(ctx, s.q(`SELECT EXISTS(SELECT 1 FROM tasks t JOIN jobs j ON j.task_id=t.id
		WHERE t.lane=$1 AND t.state IN ('developing','reviewing') AND j.state IN ('claimed','spawned'))`,
		`SELECT EXISTS(SELECT 1 FROM tasks t JOIN jobs j ON j.task_id=t.id
		WHERE t.lane=? AND t.state IN ('developing','reviewing') AND j.state IN ('claimed','spawned'))`), lane).Scan(&live)
	return live, err
}

// laneCheckLastLook returns the lane's newest look time and row id, and
// whether one exists.
func (s *Store) laneCheckLastLook(ctx context.Context, lane string) (time.Time, int64, bool, error) {
	var at time.Time
	var id int64
	err := s.db().QueryRow(ctx, s.q(
		`SELECT id,created_at FROM lane_looks WHERE lane=$1 ORDER BY id DESC LIMIT 1`,
		`SELECT id,created_at FROM lane_looks WHERE lane=? ORDER BY id DESC LIMIT 1`), lane).Scan(&id, &at)
	if errors.Is(err, ErrNoRows) {
		return time.Time{}, 0, false, nil
	}
	if err != nil {
		return time.Time{}, 0, false, err
	}
	return at.UTC(), id, true, nil
}

// laneCheckClearingEventID names a store-written clearing row. Unlike a notice
// id it carries the instant, because two clearings can fall inside one 6-hour
// notice bucket and lane_looks is unique per (lane, notice event id): a reused
// id would silently drop the second clearing and leave the lane looking as if
// it still held the earlier findings.
func laneCheckClearingEventID(lane, hash string, at time.Time) string {
	return fmt.Sprintf("lanecheck-clear-%s-%s-%d", lane, hash, at.UnixNano())
}

// laneCheckLooked reports whether the lane's last look already covers c. A
// look stores the state it leaves (LookHash, wait_cleared excluded), so it
// covers the same stable findings; a wait that cleared after the look is new
// state, so the finding keeps the lane awake until the next look.
func (s *Store) laneCheckLooked(ctx context.Context, q rowQuerier, c LaneCheck) (bool, error) {
	for _, f := range c.Findings {
		if f.Name == LaneFindingWaitCleared && len(f.TaskIDs) > 0 {
			return false, nil
		}
	}
	var last string
	err := q.QueryRow(ctx, s.q(
		`SELECT findings_hash FROM lane_looks WHERE lane=$1 ORDER BY id DESC LIMIT 1`,
		`SELECT findings_hash FROM lane_looks WHERE lane=? ORDER BY id DESC LIMIT 1`), c.Lane).Scan(&last)
	if errors.Is(err, ErrNoRows) {
		return false, nil
	}
	if err != nil {
		return false, err
	}
	return last == c.LookHash, nil
}

// RunLaneCheck computes every lane's findings and queues one lane_check
// notice per lane that has findings and whose last look does not carry the
// current hash. Event ids are deterministic per lane, hash and bucket, so a
// repeated run inside a bucket writes nothing new. It returns how many rows
// this call wrote.
func (s *Store) RunLaneCheck(ctx context.Context, now time.Time) (int, error) {
	var wrote int
	err := s.retryTx(ctx, func() error {
		var err error
		wrote, err = s.runLaneCheckOnce(ctx, now)
		return err
	})
	return wrote, err
}

// runLaneCheckOnce is one whole RunLaneCheck pass (retried on MySQL after a
// deadlock or lock-wait timeout). Its writes are outbox and look rows keyed by
// deterministic event ids, and no send happens inside it, so a retry that
// repeats them writes nothing new.
func (s *Store) runLaneCheckOnce(ctx context.Context, now time.Time) (int, error) {
	now = now.UTC()
	checks, err := s.LaneChecks(ctx, now)
	if err != nil {
		return 0, err
	}
	if len(checks) == 0 {
		return 0, nil
	}
	tx, release, err := s.begin(ctx)
	if err != nil {
		return 0, err
	}
	defer release()
	defer tx.Rollback(ctx)
	if s.dialect == mysqlDialect {
		if _, err = mysqlTransactionLock(ctx, tx, mysqlLockKey("text", "lane_check_notices"), false); err != nil {
			return 0, err
		}
	} else if _, err = tx.Exec(ctx, `SELECT pg_advisory_xact_lock(hashtextextended('lane_check_notices', 0))`); err != nil {
		return 0, err
	}
	wrote := 0
	for _, c := range checks {
		looked, err := s.laneCheckLooked(ctx, tx, c)
		if err != nil {
			return 0, err
		}
		if len(c.Findings) == 0 {
			// The empty state is the lane's last known state. Recording it
			// means a finding that returns with the same ids after a quiet
			// period is new state, not one the lane already looked at.
			if looked {
				continue
			}
			if _, _, err := insertLaneLookTx(ctx, tx, c.Lane, laneCheckClearingEventID(c.Lane, c.LookHash, now), c.LookHash, laneLookClearedNote, laneLookStoreActor, now); err != nil {
				return 0, err
			}
			continue
		}
		if looked {
			continue
		}
		ok, err := insertNotificationOutboxOnce(ctx, tx, OutboxKindLaneCheck, c.Lane, c.NoticeEventID, LaneCheckNoticeText(c), now)
		if err != nil {
			return 0, err
		}
		if ok {
			wrote++
		}
	}
	if err := tx.Commit(ctx); err != nil {
		return 0, err
	}
	return wrote, nil
}

const laneLookColumns = `id,lane,notice_event_id,findings_hash,note,actor,created_at`

// RecordLaneLook records that a lane looked at the state its notice names
// (`lanes look <lane> --notice <event_id>`). The notice id must be this lane's
// lane_check id; the stored hash is the state the look leaves behind (its
// wait_cleared excluded, since the look advances that baseline), and the next
// check skips the lane while its findings still hash to that value. A repeat of
// the same (lane, notice) changes nothing.
func (s *Store) RecordLaneLook(ctx context.Context, lane, noticeEventID, note, actor string, now time.Time) (LaneLook, bool, error) {
	var look LaneLook
	var changed bool
	err := s.retryTx(ctx, func() error {
		var err error
		look, changed, err = s.recordLaneLookOnce(ctx, lane, noticeEventID, note, actor, now)
		return err
	})
	return look, changed, err
}

// recordLaneLookOnce is one whole RecordLaneLook call (retried on MySQL after a
// deadlock or lock-wait timeout). Its only write is one lane_looks row keyed by
// (lane, notice), so a retry that repeats it finds the row or inserts it once.
func (s *Store) recordLaneLookOnce(ctx context.Context, lane, noticeEventID, note, actor string, now time.Time) (LaneLook, bool, error) {
	lane = strings.TrimSpace(lane)
	noticeEventID = strings.TrimSpace(noticeEventID)
	note = strings.TrimSpace(note)
	if !validName(lane) {
		return LaneLook{}, false, fmt.Errorf("%w: lane must be a name", ErrLaneLookInvalid)
	}
	parsedLane, noticeHash, ok := ParseLaneCheckEventID(noticeEventID)
	if !ok || parsedLane != lane {
		return LaneLook{}, false, fmt.Errorf("%w: notice must be lanecheck-%s-<hash>-e<epoch>-<bucket>", ErrLaneLookInvalid, lane)
	}
	if actor == "" || !validText(actor, 128) {
		return LaneLook{}, false, fmt.Errorf("%w: actor is required", ErrLaneLookInvalid)
	}
	if !validText(note, MaxBytes) {
		return LaneLook{}, false, fmt.Errorf("%w: note must be at most %d bytes", ErrLaneLookInvalid, MaxBytes)
	}
	if err := guard.Reject(note); err != nil {
		return LaneLook{}, false, err
	}
	now = now.UTC()
	// A look acknowledges exactly the state its notice named. Asking for a
	// look of anything else (a stale notice after the findings moved, or an
	// id that no notice ever carried) is refused: accepting it would mark
	// state the lane never saw as looked, and silence the newer findings.
	check, err := s.laneCheck(ctx, lane, now)
	if err != nil {
		return LaneLook{}, false, err
	}
	if noticeHash != check.FindingsHash {
		return LaneLook{}, false, fmt.Errorf("%w: notice %s does not name the lane's current findings (%s); look at the newest lane_check notice", ErrLaneLookInvalid, noticeEventID, check.NoticeEventID)
	}
	tx, release, err := s.begin(ctx)
	if err != nil {
		return LaneLook{}, false, err
	}
	defer release()
	defer tx.Rollback(ctx)
	// The stored hash is the state the look leaves behind: wait_cleared is
	// excluded because this look advances its baseline.
	look, changed, err := insertLaneLookTx(ctx, tx, lane, noticeEventID, check.LookHash, note, actor, now)
	if err != nil {
		return LaneLook{}, false, err
	}
	if !changed {
		return look, false, nil
	}
	if err = tx.Commit(ctx); err != nil {
		return LaneLook{}, false, err
	}
	return look, true, nil
}

// insertLaneLookTx records one lane_looks row inside the caller's transaction
// and reports whether this call wrote it. A repeat of (lane, notice) reads and
// returns the stored row.
func insertLaneLookTx(ctx context.Context, tx transaction, lane, noticeEventID, hash, note, actor string, at time.Time) (LaneLook, bool, error) {
	var look LaneLook
	if dialectFor(tx) == mysqlDialect {
		_, err := tx.Exec(ctx, `INSERT INTO lane_looks(lane,notice_event_id,findings_hash,note,actor,created_at) VALUES(?,?,?,?,?,?)`,
			lane, noticeEventID, hash, note, actor, at)
		if errors.Is(err, errUniqueViolation) {
			if err = scanLaneLook(tx.QueryRow(ctx, `SELECT `+laneLookColumns+` FROM lane_looks WHERE lane=? AND notice_event_id=?`, lane, noticeEventID), &look); err != nil {
				return LaneLook{}, false, err
			}
			return look, false, nil
		}
		if err != nil {
			return LaneLook{}, false, err
		}
		if err := scanLaneLook(tx.QueryRow(ctx, `SELECT `+laneLookColumns+` FROM lane_looks WHERE lane=? AND notice_event_id=?`, lane, noticeEventID), &look); err != nil {
			return LaneLook{}, false, err
		}
		return look, true, nil
	}
	err := scanLaneLook(tx.QueryRow(ctx, `INSERT INTO lane_looks(lane,notice_event_id,findings_hash,note,actor,created_at)
		VALUES($1,$2,$3,$4,$5,$6) ON CONFLICT (lane,notice_event_id) DO NOTHING
		RETURNING `+laneLookColumns, lane, noticeEventID, hash, note, actor, at), &look)
	if errors.Is(err, ErrNoRows) {
		if err = scanLaneLook(tx.QueryRow(ctx, `SELECT `+laneLookColumns+` FROM lane_looks WHERE lane=$1 AND notice_event_id=$2`, lane, noticeEventID), &look); err != nil {
			return LaneLook{}, false, err
		}
		return look, false, nil
	}
	if err != nil {
		return LaneLook{}, false, err
	}
	return look, true, nil
}

func scanLaneLook(r row, x *LaneLook) error {
	if err := r.Scan(&x.ID, &x.Lane, &x.NoticeEventID, &x.FindingsHash, &x.Note, &x.Actor, &x.CreatedAt); err != nil {
		return err
	}
	x.CreatedAt = x.CreatedAt.UTC()
	return nil
}
