package store

import (
	"context"
	"database/sql"
	"database/sql/driver"
	"encoding/json"
	"errors"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mgh3326/handoffkeep/internal/guard"
)

// Waiting playroom notes and the raw-text guard (hk 12195), on both dialects.

func init() {
	registerTaskAreaCase("playroom/guard-raw-and-body", playroomCaseGuard)
	registerTaskAreaCase("playroom/refusal-causes", playroomCaseRefusalCauses)
	registerTaskAreaCase("playroom/waiting-then-commented", playroomCaseWaitingThenCommented)
	registerTaskAreaCase("playroom/waiting-concurrent-passes", playroomCaseWaitingConcurrent)
	registerTaskAreaCase("playroom/waiting-cap-and-order", playroomCaseWaitingCapAndOrder)
	registerTaskAreaCase("playroom/waiting-limit-and-gone-task", playroomCaseWaitingLimit)
	registerTaskAreaCase("playroom/waiting-clock-expiry-per-try", playroomCaseWaitingClockExpiry)
	registerTaskAreaCase("playroom/waiting-clock-notice-time", playroomCaseWaitingClockNotice)
	registerTaskAreaCase("playroom/waiting-expiry-keeps-retry-cap", playroomCaseWaitingExpiryKeepsRetryCap)
}

// playroomMirrorOff makes comments canonical in YouTrack and then turns the
// comment copy off, so every new comment is refused for now (cause mode).
func playroomMirrorOff(t *testing.T, s *Store) {
	t.Helper()
	ytcrEnable(t, s)
	s.SetYTCommentsMode(YTCommentsOff)
}

// playroomYTTask is a task in a mapped project with no YouTrack issue.
func playroomYTTask(t *testing.T, s *Store, slug string) int64 {
	t.Helper()
	s.SetYTIssuesMode(YTIssuesOff, "")
	project := slug + "-p"
	ytcrProject(t, s, project, "0-2")
	return ytcrTask(t, s, project)
}

// playroomBoundTask is playroomYTTask bound to an issue: with comments mode on
// its comments have a YouTrack copy.
func playroomBoundTask(t *testing.T, s *Store, slug string) int64 {
	t.Helper()
	task := playroomYTTask(t, s, slug)
	ytcrBind(t, s, task, "0-2")
	return task
}

func playroomIngest(t *testing.T, s *Store, raw []byte, now time.Time, want string) {
	t.Helper()
	got, err := s.IngestPlayroomNote(t.Context(), raw, now)
	flowMust(t, err)
	if got != want {
		t.Fatalf("ingest outcome=%q, want %q", got, want)
	}
}

func playroomRetry(t *testing.T, s *Store, now time.Time, want PlayroomRetry) {
	t.Helper()
	got, err := s.RetryPlayroomNotes(t.Context(), now, func() time.Time { return now })
	flowMust(t, err)
	if got != want {
		t.Fatalf("retry=%+v, want %+v", got, want)
	}
}

// playroomRow checks one row's outcome, that pending_note is held exactly while
// it waits, and that only a commented row has a comment id.
func playroomRow(t *testing.T, s *Store, id, want string) {
	t.Helper()
	var outcome string
	var pending *string
	var commentID *int64
	flowMust(t, s.db().QueryRow(t.Context(), s.q(
		`SELECT outcome,pending_note,comment_id FROM playroom_notes WHERE note_id=$1`,
		`SELECT outcome,pending_note,comment_id FROM playroom_notes WHERE note_id=?`), id).Scan(&outcome, &pending, &commentID))
	if outcome != want || (pending != nil) != (want == PlayroomOutcomeWaiting) || (commentID != nil) != (want == PlayroomOutcomeCommented) {
		t.Fatalf("row %s outcome=%q pending=%v comment=%v, want %q", id, outcome, pending != nil, commentID != nil, want)
	}
}

func playroomComments(t *testing.T, s *Store, task int64, want int64) {
	t.Helper()
	if n := playroomCount(t, s, `SELECT count(*) FROM task_comments WHERE task_id=$1 AND author=$2`, task, PlayroomAuthor); n != want {
		t.Fatalf("comments on task %d = %d, want %d", task, n, want)
	}
}

// playroomPEM is a multi-line private key, built in parts so this file holds no
// key-shaped text. header is what stands between BEGIN and the dashes.
func playroomPEM(header, marker string) string {
	return "-----BEGIN " + header + "-----\n" + marker + strings.Repeat("Ab3d", 12) + "\n" + strings.Repeat("Cd5f", 12) + "\n-----END " + header + "-----"
}

// Each view the guard reads catches a key the other two miss, or that only it
// is meant to read. Runs without a database.
func TestPlayroomSecretViews(t *testing.T) {
	for _, c := range []struct {
		name string
		text string
		want bool
	}{
		{"multi-line key", playroomPEM("RSA PRIVATE KEY", "PEMMARKER"), true},
		// Cleaning drops the tab and joins the words: only the raw text has it.
		{"key after a dropped tab", "key\t" + "AKIA" + "ABCDEFGHIJKLMNOP", true},
		{"key joined by the cleaning", "AKIA" + "\u200e" + "ABCDEFGHIJKLMNOP", true},
		{"multi-line key with a dropped character", playroomPEM("RSA PRIVATE\u200e KEY", "PEMMARKER"), true},
		{"plain note", "line one\nline two", false},
	} {
		if got := playroomSecret(PlayroomNote{ID: "n1", Page: "page", Item: 1, Text: &c.text}); got != c.want {
			t.Errorf("%s: secret=%v, want %v", c.name, got, c.want)
		}
	}
	if !playroomSecret(PlayroomNote{ID: "AKIA" + "ABCDEFGHIJKLMNOP", Page: "page", Item: 1}) {
		t.Error("a key only the rendered body holds passed")
	}
}

// playroomCancelOnConnect cancels the caller when a connection is asked for, so
// the one try of a retry pass fails by cancellation.
type playroomCancelOnConnect struct{ cancel context.CancelFunc }

func (c playroomCancelOnConnect) Connect(context.Context) (driver.Conn, error) {
	c.cancel()
	return nil, context.Canceled
}

func (playroomCancelOnConnect) Driver() driver.Driver { return nil }

type playroomFailConnect struct{}

func (playroomFailConnect) Connect(context.Context) (driver.Conn, error) {
	return nil, errors.New("simulated connection failure")
}

func (playroomFailConnect) Driver() driver.Driver { return nil }

// playroomOneWaiting answers the pass's own statements with one waiting note.
type playroomOneWaiting struct{ querier }

func (playroomOneWaiting) Exec(context.Context, string, ...any) (int64, error) { return 0, nil }

func (playroomOneWaiting) Query(context.Context, string, ...any) (rows, error) {
	return &playroomIDRows{ids: []string{"n1"}}, nil
}

type playroomExecCapture struct {
	playroomOneWaiting
	calls int
	args  []any
}

func (p *playroomExecCapture) Exec(_ context.Context, _ string, args ...any) (int64, error) {
	p.calls++
	p.args = append([]any(nil), args...)
	return 0, nil
}

type playroomIDRows struct {
	ids []string
	at  int
}

func (r *playroomIDRows) Next() bool { r.at++; return r.at <= len(r.ids) }
func (r *playroomIDRows) Scan(dest ...any) error {
	*dest[0].(*string) = r.ids[r.at-1]
	return nil
}
func (*playroomIDRows) Err() error { return nil }
func (*playroomIDRows) Close()     {}

// A cancellation during the last try is still returned, with the counts. Runs
// without a database.
func TestPlayroomRetryReportsCancellationInTheLastTry(t *testing.T) {
	ctx, cancel := context.WithCancel(t.Context())
	defer cancel()
	pool := sql.OpenDB(playroomCancelOnConnect{cancel})
	t.Cleanup(func() { _ = pool.Close() })
	s := &Store{dialect: mysqlDialect, mysqlPool: pool, queries: playroomOneWaiting{}}
	passNow := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	got, err := s.RetryPlayroomNotes(ctx, passNow, func() time.Time { return passNow })
	if !errors.Is(err, context.Canceled) || got != (PlayroomRetry{Failed: 1}) {
		t.Fatalf("retry=%+v err=%v, want one failed try and context.Canceled", got, err)
	}
}

func TestPlayroomRetryMovesFailedTryToBackWithFallbackClock(t *testing.T) {
	pool := sql.OpenDB(playroomFailConnect{})
	t.Cleanup(func() { _ = pool.Close() })
	queries := &playroomExecCapture{}
	s := &Store{dialect: mysqlDialect, mysqlPool: pool, queries: queries}
	passNow := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	fallback := passNow.Add(time.Second)
	clockCalls := 0
	got, err := s.RetryPlayroomNotes(t.Context(), passNow, func() time.Time {
		clockCalls++
		return fallback
	})
	if err != nil || got != (PlayroomRetry{Failed: 1}) {
		t.Fatalf("retry=%+v err=%v, want one failed try", got, err)
	}
	if clockCalls != 1 || queries.calls != 2 || len(queries.args) != 3 || queries.args[0] != fallback || queries.args[1] != "n1" || queries.args[2] != PlayroomOutcomeWaiting {
		t.Fatalf("clock calls=%d exec calls=%d update args=%v, want one fallback read and a waiting-row requeue", clockCalls, queries.calls, queries.args)
	}
}

func playroomCaseGuard(t *testing.T, s *Store) {
	task := playroomTask(t, s)
	logs := ytbLog(t)
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	const marker = "PEMLEAKMARKER"
	cases := []struct {
		id, text            string
		task                any
		rawShows, bodyShows bool
	}{
		// A multi-line key is a key only with its line breaks.
		{"pem-raw", playroomPEM("RSA PRIVATE KEY", marker), task.ID, true, false},
		// Only the rendered body shows it: the dropped character joins the key.
		{"body-only", "AKIA" + "\u200e" + "BODYLEAKMARKER12", task.ID, false, true},
		// Neither shows it: a dropped character in the header and line breaks.
		{"pem-split", playroomPEM("RSA PRIVATE\u200e KEY", marker), task.ID, false, false},
		{"pem-no-task", playroomPEM("RSA PRIVATE KEY", marker), nil, true, false},
	}
	for _, c := range cases {
		raw := playroomRawNote(c.id, c.task, "pageguard0123456789ab", c.text, at, nil, nil)
		note, status := parsePlayroomNote(raw)
		if status != playroomParseOK || (guard.Reject(c.text) != nil) != c.rawShows || (guard.Reject(PlayroomCommentBody(note)) != nil) != c.bodyShows {
			t.Fatalf("%s premise: status=%d raw=%v body=%v", c.id, status, guard.Reject(c.text), guard.Reject(PlayroomCommentBody(note)))
		}
		playroomIngest(t, s, raw, at, PlayroomOutcomeSecret)
		playroomRow(t, s, c.id, PlayroomOutcomeSecret)
	}
	// A note id is in the body and nowhere in the text.
	playroomIngest(t, s, playroomRawNote("AKIA"+"ABCDEFGHIJKLMNOP", task.ID, "pageguard0123456789ab", "", at, "fix", nil), at, PlayroomOutcomeSecret)
	playroomComments(t, s, task.ID, 0)
	for _, leak := range []string{marker, "BODYLEAKMARKER"} {
		if n := playroomCount(t, s, `SELECT count(*) FROM task_comments WHERE body LIKE $1`, "%"+leak+"%"); n != 0 {
			t.Fatalf("%s is in %d comments", leak, n)
		}
		if strings.Contains(logs(), leak) {
			t.Fatalf("%s is in the log", leak)
		}
	}

	// The guard runs again at each try: a row kept with text it now refuses.
	playroomMirrorOff(t, s)
	playroomIngest(t, s, playroomRawNote("kept", task.ID, "pageguard0123456789ab", "harmless", at, nil, nil), at, PlayroomOutcomeWaiting)
	kept, err := json.Marshal(playroomPending{Page: "page", Item: 2, Text: func() *string { x := playroomPEM("RSA PRIVATE KEY", marker); return &x }()})
	flowMust(t, err)
	playroomExec(t, s, `UPDATE playroom_notes SET pending_note=$1 WHERE note_id=$2`, string(kept), "kept")
	playroomRetry(t, s, at.Add(time.Minute), PlayroomRetry{Secret: 1})
	playroomRow(t, s, "kept", PlayroomOutcomeSecret)
	playroomComments(t, s, task.ID, 0)
	if strings.Contains(logs(), marker) {
		t.Fatal("the key is in the log")
	}
}

func playroomCaseRefusalCauses(t *testing.T, s *Store) {
	ytcrEnable(t, s)
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	type causeCase struct {
		name, cause, outcome, text string
		setup                      func(t *testing.T) int64
	}
	// The cause each row of the refusal table gives.
	rowCause := map[string]string{
		"row1_project_disagrees": "project_mismatch",
		"row1_project_empty":     "project_mismatch",
		"row2_source_disagrees":  "source_disagrees",
		"row3_unbound_history":   "unbound",
		"row4_issue_refused":     "issue_refused",
		"row5_issue_not_linked":  "issue_not_linked",
		"row6_project_unmapped":  "project_unmapped",
		"row7_intent_creating":   "issue_creating",
		"row8_nothing_creating":  "no_issue",
	}
	var cases []causeCase
	for _, row := range ytCommentRefusalCases() {
		row := row
		cases = append(cases, causeCase{
			name: row.name, cause: rowCause[row.name], outcome: PlayroomOutcomeWaiting, text: "plain note",
			setup: func(t *testing.T) int64 { return row.setup(t, s, row.slug) },
		})
	}
	cases = append(cases,
		causeCase{"mode", "mode", PlayroomOutcomeWaiting, "plain note", func(t *testing.T) int64 {
			task := playroomBoundTask(t, s, "pmode")
			s.SetYTCommentsMode(YTCommentsOff)
			return task
		}},
		causeCase{"body", "body", PlayroomOutcomeUnsendable, "quotes <!-- hk-op:12 -->", func(t *testing.T) int64 {
			return playroomBoundTask(t, s, "pbody")
		}},
		causeCase{"rejected", "rejected", PlayroomOutcomeUnsendable, "plain note", func(t *testing.T) int64 {
			// Enrolled in the canary, mapped to another issue: the copy is born
			// rejected.
			task := playroomYTTask(t, s, "prej")
			ytcEnroll(t, s, task)
			ytcrAnchor(t, s, task, "2-778")
			s.SetYTCommentsMode(YTCommentsCanary)
			return task
		}},
	)
	covered := map[string]bool{}
	for _, c := range cases {
		covered[c.cause] = true
		t.Run(c.name, func(t *testing.T) {
			s.SetYTCommentsMode(YTCommentsOn)
			task := c.setup(t)
			// The ordinary comment path names the cause and keeps the sentinel.
			_, err := s.CreateTaskComment(t.Context(), task, "worker", c.text)
			var refused *YTCommentRefusedError
			if !errors.As(err, &refused) || refused.Cause != c.cause || !errors.Is(err, ErrYTCommentUnsendable) || !strings.HasPrefix(err.Error(), ErrYTCommentUnsendable.Error()+": ") {
				t.Fatalf("comment err=%v, want cause %q", err, c.cause)
			}
			id := "cause-" + c.name
			playroomIngest(t, s, playroomRawNote(id, task, "pagecause0123456789ab", c.text, at, "fix", nil), at, c.outcome)
			playroomRow(t, s, id, c.outcome)
			playroomComments(t, s, task, 0)
		})
	}
	for _, cause := range []string{"body", "rejected", "mode", "project_mismatch", "source_disagrees", "unbound", "issue_refused", "issue_not_linked", "project_unmapped", "issue_creating", "no_issue"} {
		if !covered[cause] {
			t.Errorf("cause %q has no case", cause)
		}
	}
}

func playroomCaseWaitingThenCommented(t *testing.T, s *Store) {
	ctx := t.Context()
	playroomMirrorOff(t, s)
	task := playroomBoundTask(t, s, "pwait")
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	const page = "pageWAIT0123456789abcd"
	raw := playroomRawNote("wait-1", task, page, "line one\nline two", start, "fix", map[string]any{"x": 0.41, "y": 0.2})
	playroomIngest(t, s, raw, start, PlayroomOutcomeWaiting)
	playroomRow(t, s, "wait-1", PlayroomOutcomeWaiting)
	playroomComments(t, s, task, 0)
	if n := playroomCount(t, s, `SELECT count(*) FROM playroom_notes WHERE pending_note LIKE $1`, "%"+page+"%"); n != 0 {
		t.Fatal("pending_note holds the full page id")
	}

	// Fetched again while it waits, before and after comments can be sent.
	playroomIngest(t, s, raw, start.Add(time.Minute), PlayroomOutcomeDuplicate)
	playroomRetry(t, s, start.Add(time.Minute), PlayroomRetry{Waiting: 1})
	s.SetYTCommentsMode(YTCommentsOn)
	playroomIngest(t, s, raw, start.Add(2*time.Minute), PlayroomOutcomeDuplicate)
	playroomComments(t, s, task, 0)
	if n := playroomCount(t, s, `SELECT count(*) FROM playroom_notes`); n != 1 {
		t.Fatalf("rows=%d, want 1", n)
	}

	commented := start.Add(time.Hour)
	playroomRetry(t, s, commented, PlayroomRetry{Commented: 1})
	playroomRow(t, s, "wait-1", PlayroomOutcomeCommented)
	playroomComments(t, s, task, 1)
	var body string
	var commentID int64
	flowMust(t, s.db().QueryRow(ctx, s.q(`SELECT id,body FROM task_comments WHERE task_id=$1 AND author=$2`, `SELECT id,body FROM task_comments WHERE task_id=? AND author=?`), task, PlayroomAuthor).Scan(&commentID, &body))
	note, _ := parsePlayroomNote(raw)
	if want := PlayroomCommentBody(note); body != want {
		t.Fatalf("late comment =\n%s\nwant\n%s", body, want)
	}
	if n := playroomCount(t, s, `SELECT count(*) FROM yt_comment_write_links WHERE comment_id=$1`, commentID); n != 1 {
		t.Fatalf("YouTrack copies=%d, want 1", n)
	}
	playroomRetry(t, s, commented.Add(time.Minute), PlayroomRetry{})
	playroomComments(t, s, task, 1)

	// The three quiet minutes run from the comment, not from the note.
	got, err := s.NotifyPlayroomNotes(ctx, commented.Add(PlayroomNoteQuiet-time.Second))
	flowMust(t, err)
	if len(got) != 0 {
		t.Fatalf("early notice=%+v", got)
	}
	got, err = s.NotifyPlayroomNotes(ctx, commented.Add(PlayroomNoteQuiet))
	flowMust(t, err)
	if len(got) != 1 || got[0].TaskID != task || got[0].Count != 1 {
		t.Fatalf("notice=%+v, want one for the late comment", got)
	}
}

func playroomCaseWaitingConcurrent(t *testing.T, s *Store) {
	ctx := t.Context()
	playroomMirrorOff(t, s)
	task := playroomBoundTask(t, s, "pconc")
	at := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	playroomIngest(t, s, playroomRawNote("conc-1", task, "pageconc0123456789ab", "once", at, nil, nil), at, PlayroomOutcomeWaiting)
	s.SetYTCommentsMode(YTCommentsOn)

	// Holding the comment lock lets both passes list the row before either
	// tries it.
	tx, release, err := s.begin(ctx)
	flowMust(t, err)
	defer release()
	defer tx.Rollback(ctx)
	flowMust(t, s.lockTx(ctx, tx, taskCommentInsertLock))
	var wg sync.WaitGroup
	var results [2]PlayroomRetry
	var errs [2]error
	for i := range results {
		wg.Add(1)
		go func() {
			defer wg.Done()
			results[i], errs[i] = s.RetryPlayroomNotes(ctx, at.Add(time.Minute), func() time.Time { return at.Add(time.Minute) })
		}()
	}
	time.Sleep(500 * time.Millisecond)
	flowMust(t, tx.Commit(ctx))
	wg.Wait()
	for _, err := range errs {
		flowMust(t, err)
	}
	if results[0].Commented+results[1].Commented != 1 || results[0].Failed+results[1].Failed != 0 {
		t.Fatalf("passes=%+v, want one comment between them", results)
	}
	playroomRow(t, s, "conc-1", PlayroomOutcomeCommented)
	playroomComments(t, s, task, 1)
}

func playroomCaseWaitingCapAndOrder(t *testing.T, s *Store) {
	ytcrEnable(t, s)
	stuck := playroomYTTask(t, s, "pstuck")
	bound := playroomBoundTask(t, s, "pfresh")
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	noteID := func(i int) string { return "cap-" + playroomItoa(int64(100+i)) }
	for i := range playroomRetryMax + 1 {
		playroomIngest(t, s, playroomRawNote(noteID(i), stuck, "pagecap0123456789abc", "waits", start, nil, nil), start.Add(time.Duration(i)*time.Second), PlayroomOutcomeWaiting)
	}
	triedSince := func(at time.Time) int64 {
		return playroomCount(t, s, `SELECT count(*) FROM playroom_notes WHERE outcome=$1 AND tried_at >= $2`, PlayroomOutcomeWaiting, at)
	}

	// One pass: at most 50 tries, and a fresh note still lands.
	first := start.Add(time.Hour)
	playroomRetry(t, s, first, PlayroomRetry{Waiting: playroomRetryMax})
	playroomIngest(t, s, playroomRawNote("cap-fresh", bound, "pagecap0123456789abc", "fresh", first, nil, nil), first, PlayroomOutcomeCommented)
	playroomComments(t, s, bound, 1)
	if n := triedSince(first); n != playroomRetryMax {
		t.Fatalf("tried in the first pass=%d, want %d", n, playroomRetryMax)
	}
	// The one left over has the next turn.
	second := first.Add(time.Minute)
	playroomRetry(t, s, second, PlayroomRetry{Waiting: playroomRetryMax})
	if n := triedSince(first); n != playroomRetryMax+1 {
		t.Fatalf("tried within two passes=%d, want %d", n, playroomRetryMax+1)
	}
	if n := playroomCount(t, s, `SELECT count(*) FROM playroom_notes WHERE note_id=$1 AND tried_at >= $2`, noteID(playroomRetryMax), second); n != 1 {
		t.Fatal("the untried row did not go first in the second pass")
	}

	// Two rows whose try fails and one that can now be sent, all first in line.
	for _, id := range []string{noteID(0), noteID(1)} {
		playroomExec(t, s, `UPDATE playroom_notes SET pending_note='not json',tried_at=$1 WHERE note_id=$2`, start, id)
	}
	playroomExec(t, s, `UPDATE playroom_notes SET task_id=$1,tried_at=$2 WHERE note_id=$3`, bound, start.Add(time.Second), noteID(2))
	third := second.Add(time.Minute)
	playroomRetry(t, s, third, PlayroomRetry{Failed: 2, Commented: 1, Waiting: playroomRetryMax - 3})
	playroomRow(t, s, noteID(0), PlayroomOutcomeWaiting)
	playroomRow(t, s, noteID(2), PlayroomOutcomeCommented)
	playroomComments(t, s, bound, 2)
	if n := playroomCount(t, s, `SELECT count(*) FROM playroom_notes WHERE note_id=$1 AND tried_at >= $2`, noteID(0), third); n != 1 {
		t.Fatal("a failing row did not go to the back of the line")
	}
}

func playroomCaseWaitingLimit(t *testing.T, s *Store) {
	playroomMirrorOff(t, s)
	task := playroomTask(t, s)
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for _, id := range []string{"old", "gone-early", "gone-old"} {
		playroomIngest(t, s, playroomRawNote(id, task.ID, "pagelimit0123456789a", "text", start.Add(-time.Hour), nil, nil), start, PlayroomOutcomeWaiting)
	}
	const goneTask = int64(987654321)
	playroomExec(t, s, `UPDATE playroom_notes SET task_id=$1 WHERE note_id=$2`, goneTask, "gone-early")
	playroomRetry(t, s, start.Add(time.Hour), PlayroomRetry{Waiting: 2, TaskNotFound: 1})
	playroomRow(t, s, "gone-early", PlayroomOutcomeTaskNotFound)

	// The limit runs from the fetch, not from the note's own time.
	playroomRetry(t, s, start.Add(PlayroomWaitMax-time.Second), PlayroomRetry{Waiting: 2})
	playroomExec(t, s, `UPDATE playroom_notes SET task_id=$1 WHERE note_id=$2`, goneTask, "gone-old")
	playroomRetry(t, s, start.Add(PlayroomWaitMax), PlayroomRetry{Unsendable: 2})
	playroomRow(t, s, "old", PlayroomOutcomeUnsendable)
	playroomRow(t, s, "gone-old", PlayroomOutcomeUnsendable)
	playroomComments(t, s, task.ID, 0)
}

func playroomCaseWaitingClockExpiry(t *testing.T, s *Store) {
	playroomMirrorOff(t, s)
	task := playroomBoundTask(t, s, "pclock-expiry")
	start := time.Date(2026, 12, 1, 0, 0, 0, 0, time.UTC)
	for _, id := range []string{"clock-before", "clock-expires"} {
		playroomIngest(t, s, playroomRawNote(id, task, "pageclock0123456789ab", id, start, nil, nil), start, PlayroomOutcomeWaiting)
	}
	deadline := start.Add(time.Minute)
	playroomExec(t, s, `UPDATE playroom_notes SET fetched_at=$1 WHERE note_id=$2`, deadline.Add(-PlayroomWaitMax), "clock-expires")
	playroomExec(t, s, `UPDATE playroom_notes SET tried_at=$1 WHERE note_id=$2`, start.Add(-time.Second), "clock-before")
	playroomExec(t, s, `UPDATE playroom_notes SET tried_at=$1 WHERE note_id=$2`, start, "clock-expires")
	s.SetYTCommentsMode(YTCommentsOn)

	calls := 0
	got, err := s.RetryPlayroomNotes(t.Context(), start, func() time.Time {
		calls++
		if calls == 1 {
			return start
		}
		return deadline
	})
	flowMust(t, err)
	if got != (PlayroomRetry{Commented: 1, Unsendable: 1}) || calls != 2 {
		t.Fatalf("retry=%+v clock calls=%d, want one comment, one unsendable and two clock reads", got, calls)
	}
	playroomRow(t, s, "clock-before", PlayroomOutcomeCommented)
	playroomRow(t, s, "clock-expires", PlayroomOutcomeUnsendable)
	playroomComments(t, s, task, 1)
}

func playroomCaseWaitingClockNotice(t *testing.T, s *Store) {
	playroomMirrorOff(t, s)
	task := playroomBoundTask(t, s, "pclock-notice")
	start := time.Date(2026, 12, 1, 1, 0, 0, 0, time.UTC)
	for i, id := range []string{"clock-notice-1", "clock-notice-2"} {
		at := start.Add(time.Duration(i) * time.Second)
		playroomIngest(t, s, playroomRawNote(id, task, "pageclock0123456789ab", id, at, nil, nil), at, PlayroomOutcomeWaiting)
	}
	playroomExec(t, s, `UPDATE playroom_notes SET tried_at=$1 WHERE note_id=$2`, start.Add(-time.Second), "clock-notice-1")
	playroomExec(t, s, `UPDATE playroom_notes SET tried_at=$1 WHERE note_id=$2`, start, "clock-notice-2")
	s.SetYTCommentsMode(YTCommentsOn)

	calls := 0
	got, err := s.RetryPlayroomNotes(t.Context(), start, func() time.Time {
		calls++
		return start.Add(time.Duration(calls-1) * time.Minute)
	})
	flowMust(t, err)
	if got != (PlayroomRetry{Commented: 2}) || calls != 2 {
		t.Fatalf("retry=%+v clock calls=%d, want two comments and two clock reads", got, calls)
	}
	lastComment := start.Add(time.Minute)
	var createdAt, commentedAt time.Time
	flowMust(t, s.db().QueryRow(t.Context(), s.q(
		`SELECT c.created_at,n.commented_at FROM playroom_notes n JOIN task_comments c ON c.id=n.comment_id WHERE n.note_id=$1`,
		`SELECT c.created_at,n.commented_at FROM playroom_notes n JOIN task_comments c ON c.id=n.comment_id WHERE n.note_id=?`), "clock-notice-2").Scan(&createdAt, &commentedAt))
	if !createdAt.Equal(lastComment) || !commentedAt.Equal(lastComment) {
		t.Fatalf("last comment created_at=%s commented_at=%s, want %s", createdAt.UTC(), commentedAt.UTC(), lastComment)
	}
	gotNotices, err := s.NotifyPlayroomNotes(t.Context(), lastComment.Add(PlayroomNoteQuiet-time.Second))
	flowMust(t, err)
	if len(gotNotices) != 0 {
		t.Fatalf("notice before quiet period=%+v", gotNotices)
	}
	gotNotices, err = s.NotifyPlayroomNotes(t.Context(), lastComment.Add(PlayroomNoteQuiet))
	flowMust(t, err)
	if len(gotNotices) != 1 || gotNotices[0].TaskID != task || gotNotices[0].Count != 2 {
		t.Fatalf("notice at quiet period=%+v, want one notice for both comments", gotNotices)
	}
}

func playroomCaseWaitingExpiryKeepsRetryCap(t *testing.T, s *Store) {
	playroomMirrorOff(t, s)
	task := playroomBoundTask(t, s, "pclock-cap")
	passNow := time.Date(2026, 12, 1, 2, 0, 0, 0, time.UTC)
	oldFetchedAt := passNow.Add(-PlayroomWaitMax)
	for i := range playroomRetryMax + 1 {
		id := "expired-" + playroomItoa(int64(i))
		playroomIngest(t, s, playroomRawNote(id, task, "pageclock0123456789ab", "expired", oldFetchedAt, nil, nil), oldFetchedAt, PlayroomOutcomeWaiting)
	}
	playroomIngest(t, s, playroomRawNote("live-after-expired", task, "pageclock0123456789ab", "live", passNow, nil, nil), passNow, PlayroomOutcomeWaiting)
	s.SetYTCommentsMode(YTCommentsOn)

	got, err := s.RetryPlayroomNotes(t.Context(), passNow, func() time.Time { return passNow })
	flowMust(t, err)
	if got != (PlayroomRetry{Commented: 1, Unsendable: playroomRetryMax + 1}) {
		t.Fatalf("retry=%+v, want live comment and all %d expired notes unsendable", got, playroomRetryMax+1)
	}
	if n := playroomCount(t, s, `SELECT count(*) FROM playroom_notes WHERE note_id LIKE 'expired-%' AND outcome=$1 AND pending_note IS NULL`, PlayroomOutcomeUnsendable); n != playroomRetryMax+1 {
		t.Fatalf("expired unsendable rows=%d, want %d", n, playroomRetryMax+1)
	}
	playroomRow(t, s, "live-after-expired", PlayroomOutcomeCommented)
	playroomComments(t, s, task, 1)
}
