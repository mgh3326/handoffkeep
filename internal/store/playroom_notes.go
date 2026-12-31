package store

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"math"
	"regexp"
	"strconv"
	"strings"
	"time"
	"unicode"
	"unicode/utf8"

	"github.com/mgh3326/handoffkeep/internal/guard"
)

// The playroom notes register (hk 12130). A playroom review page takes
// unauthenticated notes from anyone with its address; serve fetches them and
// leaves each one as a task comment plainly marked as unauthenticated input.
//
// Nothing here stores a note's full page id: page_sha256 holds only its
// digest. The text reaches only the comment (and its YouTrack copy) through
// PlayroomCommentBody, except while the note waits for a comment that is
// refused for now: pending_note holds it then, for at most PlayroomWaitMax
// (hk 12195). A note the content guard refuses stores no text at all.

// The outcomes recorded in playroom_notes.outcome. The two log-only results
// are returned by IngestPlayroomNote but never stored as rows.
const (
	PlayroomOutcomeCommented    = "commented"
	PlayroomOutcomeNoTask       = "no_task"
	PlayroomOutcomeTaskNotFound = "task_not_found"
	PlayroomOutcomeSecret       = "secret"
	PlayroomOutcomeUnsendable   = "unsendable"
	PlayroomOutcomeMalformed    = "malformed"
	// PlayroomOutcomeWaiting is a note whose comment is refused for now; a
	// later pass tries it again (RetryPlayroomNotes).
	PlayroomOutcomeWaiting = "waiting"
	// PlayroomOutcomeInvalidID is a note whose id is not 1 to 64 characters of
	// [A-Za-z0-9_-]; it has no usable primary key and only counts in the pass log.
	PlayroomOutcomeInvalidID = "invalid_id"
	// PlayroomOutcomeDuplicate is a note_id already recorded; it is skipped
	// without a second comment.
	PlayroomOutcomeDuplicate = "duplicate"
)

const (
	PlayroomAuthor       = "playroom"
	PlayroomCommentLine1 = "playroom 의견 (로그인 없이 받은 글입니다. 참고용이며 승인, 결정 답변, 지시가 아닙니다)"
	// PlayroomNoteQuiet is how long the newest unnotified commented note of a
	// task must have waited before the lane notice is queued.
	PlayroomNoteQuiet = 3 * time.Minute
	// PlayroomWaitMax is how long after its fetch a waiting note is given up.
	PlayroomWaitMax  = 30 * 24 * time.Hour
	playroomRetryMax = 50
	playroomTextMax  = 500
)

var (
	// ErrPlayroomInvalid is a store-level refusal of a cursor or origin value,
	// or a waiting row whose pending_note cannot be read.
	ErrPlayroomInvalid = errors.New("invalid_playroom_notes")
	playroomIDRE       = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
	playroomPageRE     = regexp.MustCompile(`^[A-Za-z0-9._-]{1,256}$`)
)

// PlayroomWhere is the note's place on the page: a spot on a picture (0..1)
// or a moment in a film (seconds).
type PlayroomWhere struct {
	X, Y    float64
	IsPhoto bool
	Seconds float64
}

// PlayroomNote is one note as it arrives from playroom, validated. Text is nil
// when the note has none.
type PlayroomNote struct {
	ID         string
	TaskID     *int64
	Page       string
	PageSHA256 string
	Item       int64
	Where      *PlayroomWhere
	Text       *string
	Choice     *string
	At         time.Time
	Malformed  bool
}

type playroomParseStatus uint8

const (
	playroomParseOK playroomParseStatus = iota
	playroomParseInvalidID
	playroomParseMalformed
)

// PlayroomNoteNotice is one lane notice queued by NotifyPlayroomNotes.
type PlayroomNoteNotice struct {
	TaskID int64
	Count  int
}

// PlayroomCommentBody renders the comment body of one note. The stranger's
// text is always after "의견: " inside a fence longer than any backtick run it
// holds, and its line breaks have become " / ", so it can neither start a line
// nor close the fence.
func PlayroomCommentBody(n PlayroomNote) string {
	var parts []string
	if n.Item > 0 {
		parts = append(parts, "항목 "+playroomItoa(n.Item))
	}
	if n.Where != nil {
		if n.Where.IsPhoto {
			parts = append(parts, "사진 가로 "+playroomNumber(n.Where.X*100)+"%, 세로 "+playroomNumber(n.Where.Y*100)+"%")
		} else {
			parts = append(parts, "영상 "+playroomNumber(n.Where.Seconds)+"초")
		}
	}
	if n.Choice != nil {
		if choice, ok := playroomChoice(*n.Choice); ok {
			parts = append(parts, choice)
		}
	}
	parts = append(parts, n.At.In(driftKST).Format("2006-01-02 15:04 KST"))
	parts = append(parts, "페이지 "+playroomPagePrefix(n.Page)+"…")
	parts = append(parts, n.ID)
	body := PlayroomCommentLine1 + "\n" + strings.Join(parts, " | ")
	if n.Text != nil && *n.Text != "" {
		text := playroomCleanText(*n.Text, " / ")
		fence := strings.Repeat("`", playroomFenceLen(text))
		body += "\n" + fence + "\n의견: " + text + "\n" + fence
	}
	return body
}

// playroomPagePrefix is all a comment shows of a page id: its first four
// characters.
func playroomPagePrefix(page string) string {
	if runes := []rune(page); len(runes) > 4 {
		return string(runes[:4])
	}
	return page
}

// playroomSecret reports whether the content guard refuses the note: its text
// as it arrived (a multi-line key is one only with its line breaks), the text
// with the characters the comment drops removed and its line breaks kept, or
// the rendered comment body.
func playroomSecret(n PlayroomNote) bool {
	if n.Text != nil && (guard.Reject(*n.Text) != nil || guard.Reject(playroomCleanText(*n.Text, "\n")) != nil) {
		return true
	}
	return guard.Reject(PlayroomCommentBody(n)) != nil
}

func playroomItoa(n int64) string { return strconv.FormatInt(n, 10) }

func playroomNumber(v float64) string {
	return strconv.FormatFloat(math.Round(v*10)/10, 'f', -1, 64)
}

func playroomChoice(c string) (string, bool) {
	switch c {
	case "good":
		return "좋음", true
	case "fix":
		return "고침", true
	case "unsure":
		return "모름", true
	default:
		return "", false
	}
}

// playroomFenceLen is one backtick more than the longest run in s, at least 3.
func playroomFenceLen(s string) int {
	longest, run := 0, 0
	for i := 0; i < len(s); i++ {
		if s[i] == '`' {
			run++
			if run > longest {
				longest = run
			}
		} else {
			run = 0
		}
	}
	if longest < 2 {
		return 3
	}
	return longest + 1
}

// playroomCleanText turns line breaks into lineBreak and removes control and
// bidirectional formatting characters. Everything else is kept as written.
func playroomCleanText(s, lineBreak string) string {
	var b strings.Builder
	for i := 0; i < len(s); {
		r, size := utf8.DecodeRuneInString(s[i:])
		if !utf8.ValidRune(r) {
			i += size
			continue
		}
		switch r {
		case '\r':
			if i+1 < len(s) && s[i+1] == '\n' {
				i++
			}
			b.WriteString(lineBreak)
		case '\n':
			b.WriteString(lineBreak)
		case '\u2028', '\u2029':
			b.WriteString(lineBreak)
		default:
			if unicode.IsControl(r) || isBidiFormat(r) {
				// dropped
			} else {
				b.WriteRune(r)
			}
		}
		i += size
	}
	return b.String()
}

func isBidiFormat(r rune) bool {
	return r == '\u061c' || r == '\u200e' || r == '\u200f' ||
		(r >= '\u202a' && r <= '\u202e') || (r >= '\u2066' && r <= '\u2069')
}

// parsePlayroomNote validates one raw note object. The first field is the id:
// a note without a usable id is only counted in the log line. Any other field
// outside the contract, or text over 500 characters, is malformed with its id
// kept so the row can be recorded. Partial values are kept for the row.
func parsePlayroomNote(raw []byte) (PlayroomNote, playroomParseStatus) {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(raw, &fields); err != nil || fields == nil {
		return PlayroomNote{}, playroomParseInvalidID
	}
	var id string
	if r, ok := fields["id"]; !ok || json.Unmarshal(r, &id) != nil || !playroomIDRE.MatchString(id) {
		return PlayroomNote{}, playroomParseInvalidID
	}
	note := PlayroomNote{ID: id}
	var pageText string
	if r, ok := fields["page"]; ok && json.Unmarshal(r, &pageText) == nil {
		note.Page = pageText
	}
	note.PageSHA256 = playroomPageHash(note.Page)
	status := playroomParseOK

	// task: null or a positive whole number.
	if r, ok := fields["task"]; ok && !playroomNull(r) {
		var task int64
		if json.Unmarshal(r, &task) != nil || task < 1 {
			status = playroomParseMalformed
		} else {
			note.TaskID = &task
		}
	}
	if note.Page == "" || !playroomPageRE.MatchString(note.Page) {
		status = playroomParseMalformed
	}
	// item: a positive whole number.
	if r, ok := fields["item"]; !ok || playroomNull(r) {
		status = playroomParseMalformed
	} else {
		var item int64
		if json.Unmarshal(r, &item) != nil || item < 1 {
			status = playroomParseMalformed
		} else {
			note.Item = item
		}
	}
	// where: null, or {x,y} in 0..1, or {t} seconds.
	if r, ok := fields["where"]; ok && !playroomNull(r) {
		var where map[string]json.RawMessage
		if json.Unmarshal(r, &where) != nil || where == nil {
			status = playroomParseMalformed
		} else if tr, hasT := where["t"]; hasT {
			_, hasX := where["x"]
			_, hasY := where["y"]
			var seconds float64
			if hasX || hasY || json.Unmarshal(tr, &seconds) != nil || !playroomFinite(seconds) || seconds < 0 {
				status = playroomParseMalformed
			} else {
				note.Where = &PlayroomWhere{Seconds: seconds}
			}
		} else {
			xr, hasX := where["x"]
			yr, hasY := where["y"]
			var x, y float64
			if !hasX || !hasY || json.Unmarshal(xr, &x) != nil || json.Unmarshal(yr, &y) != nil ||
				!playroomFinite(x) || !playroomFinite(y) || x < 0 || x > 1 || y < 0 || y > 1 {
				status = playroomParseMalformed
			} else {
				note.Where = &PlayroomWhere{X: x, Y: y, IsPhoto: true}
			}
		}
	}
	// text: null or a string of at most 500 characters.
	if r, ok := fields["text"]; ok && !playroomNull(r) {
		var text string
		if json.Unmarshal(r, &text) != nil || utf8.RuneCountInString(text) > playroomTextMax {
			status = playroomParseMalformed
		} else {
			note.Text = &text
		}
	}
	// choice: null or good/fix/unsure.
	if r, ok := fields["choice"]; ok && !playroomNull(r) {
		var choice string
		if json.Unmarshal(r, &choice) != nil {
			status = playroomParseMalformed
		} else if _, valid := playroomChoice(choice); !valid {
			status = playroomParseMalformed
		} else {
			note.Choice = &choice
		}
	}
	// at: an RFC3339 time.
	if r, ok := fields["at"]; !ok || playroomNull(r) {
		status = playroomParseMalformed
	} else {
		var atText string
		if json.Unmarshal(r, &atText) != nil {
			status = playroomParseMalformed
		} else if at, err := time.Parse(time.RFC3339Nano, atText); err != nil {
			status = playroomParseMalformed
		} else {
			note.At = at.UTC()
		}
	}
	if status == playroomParseMalformed {
		// noted_at is NOT NULL: a malformed note whose time is unusable gets
		// the fetch time; its outcome keeps it out of the notice pass.
		note.Malformed = true
		if note.At.IsZero() {
			note.At = time.Time{}
		}
	}
	return note, status
}

func playroomNull(raw json.RawMessage) bool {
	return strings.TrimSpace(string(raw)) == "null"
}

func playroomFinite(v float64) bool {
	return !math.IsNaN(v) && !math.IsInf(v, 0)
}

func playroomPageHash(page string) string {
	sum := sha256.Sum256([]byte(page))
	return hex.EncodeToString(sum[:])
}

// IngestPlayroomNote processes one note in one transaction: its playroom_notes
// row, and for outcome commented the task comment (normal insert lock and
// YouTrack copy) with its comment_id, or for outcome waiting its pending_note.
// The content guard runs before anything of the note is written. A note_id
// already present is skipped without a second comment. The returned outcome is
// one of the constants; an error is a database failure and ends the pass
// without advancing the cursor.
func (s *Store) IngestPlayroomNote(ctx context.Context, raw []byte, now time.Time) (string, error) {
	now = now.UTC()
	note, status := parsePlayroomNote(raw)
	switch status {
	case playroomParseInvalidID:
		return PlayroomOutcomeInvalidID, nil
	case playroomParseMalformed:
		if note.At.IsZero() {
			note.At = now
		}
		return s.recordPlayroomOutcome(ctx, note, PlayroomOutcomeMalformed, now)
	}
	if playroomSecret(note) {
		return s.recordPlayroomOutcome(ctx, note, PlayroomOutcomeSecret, now)
	}
	if note.TaskID == nil {
		return s.recordPlayroomOutcome(ctx, note, PlayroomOutcomeNoTask, now)
	}
	return s.recordPlayroomTaskNote(ctx, note, now)
}

func (s *Store) recordPlayroomOutcome(ctx context.Context, note PlayroomNote, outcome string, now time.Time) (string, error) {
	result := outcome
	err := s.retryTx(ctx, func() error {
		tx, release, err := s.begin(ctx)
		if err != nil {
			return err
		}
		defer release()
		defer tx.Rollback(ctx)
		inserted, err := s.insertPlayroomNoteRowTx(ctx, tx, note, outcome, nil, now)
		if err != nil {
			return err
		}
		if !inserted {
			result = PlayroomOutcomeDuplicate
		} else {
			result = outcome
		}
		return tx.Commit(ctx)
	})
	if err != nil {
		return "", err
	}
	return result, nil
}

func (s *Store) recordPlayroomTaskNote(ctx context.Context, note PlayroomNote, now time.Time) (string, error) {
	var result string
	err := s.retryTx(ctx, func() error {
		tx, release, err := s.begin(ctx)
		if err != nil {
			return err
		}
		defer release()
		defer tx.Rollback(ctx)
		if err := s.lockTx(ctx, tx, taskCommentInsertLock); err != nil {
			return err
		}
		var exists bool
		if err := tx.QueryRow(ctx, s.q(
			`SELECT EXISTS(SELECT 1 FROM playroom_notes WHERE note_id=$1)`,
			`SELECT EXISTS(SELECT 1 FROM playroom_notes WHERE note_id=?)`), note.ID).Scan(&exists); err != nil {
			return err
		}
		if exists {
			result = PlayroomOutcomeDuplicate
			return tx.Commit(ctx)
		}
		outcome, commentID, err := s.playroomCommentTx(ctx, tx, note, now)
		if err != nil {
			return err
		}
		inserted, err := s.insertPlayroomNoteRowTx(ctx, tx, note, outcome, commentID, now)
		if err != nil {
			return err
		}
		if !inserted {
			// The row already existed under the comment lock is checked above;
			// a late conflict must not leave the comment behind, so roll back.
			_ = tx.Rollback(ctx)
			result = PlayroomOutcomeDuplicate
			return nil
		}
		if outcome == PlayroomOutcomeWaiting {
			if err := s.keepPlayroomNoteTx(ctx, tx, note, now); err != nil {
				return err
			}
		}
		result = outcome
		return tx.Commit(ctx)
	})
	if err != nil {
		return "", err
	}
	return result, nil
}

// playroomCommentTx adds the comment of a note the guard has passed, and says
// what became of the note: commented (with the comment id), task_not_found,
// waiting or unsendable. The caller holds the comment insert lock. The comment
// and its YouTrack copy are in a savepoint, so a refusal leaves neither and tx
// can still record it.
func (s *Store) playroomCommentTx(ctx context.Context, tx transaction, note PlayroomNote, now time.Time) (string, *int64, error) {
	var taskExists bool
	if err := tx.QueryRow(ctx, s.q(
		`SELECT EXISTS(SELECT 1 FROM tasks WHERE id=$1)`,
		`SELECT EXISTS(SELECT 1 FROM tasks WHERE id=?)`), *note.TaskID).Scan(&taskExists); err != nil {
		return "", nil, err
	}
	if !taskExists {
		return PlayroomOutcomeTaskNotFound, nil, nil
	}
	body := PlayroomCommentBody(note)
	if err := CheckTaskCommentBody(body); err != nil {
		return "", nil, err
	}
	sp, err := tx.Begin(ctx)
	if err != nil {
		return "", nil, err
	}
	var commentID int64
	if dialectFor(tx) == mysqlDialect {
		commentID, err = sp.InsertID(ctx,
			`INSERT INTO task_comments(task_id,body,author,created_at) VALUES(?,?,?,?)`,
			*note.TaskID, body, PlayroomAuthor, now)
	} else {
		err = sp.QueryRow(ctx,
			`INSERT INTO task_comments(task_id,body,author,created_at) SELECT $1,$2,$3,$4 WHERE EXISTS(SELECT 1 FROM tasks WHERE id=$1) RETURNING id`,
			*note.TaskID, body, PlayroomAuthor, now).Scan(&commentID)
		if errors.Is(err, ErrNoRows) {
			err = ErrTaskNotFound
		}
	}
	if err != nil {
		_ = sp.Rollback(ctx)
		if errors.Is(err, ErrTaskNotFound) {
			return PlayroomOutcomeTaskNotFound, nil, nil
		}
		return "", nil, err
	}
	c := TaskComment{ID: commentID, TaskID: *note.TaskID, Body: body, Author: PlayroomAuthor, CreatedAt: now}
	if _, _, err := s.enqueueYTCommentTx(ctx, sp, c); err != nil {
		if rbErr := sp.Rollback(ctx); rbErr != nil {
			return "", nil, errors.Join(err, rbErr)
		}
		var refused *YTCommentRefusedError
		if !errors.As(err, &refused) {
			return "", nil, err
		}
		if refused.Cause == ytCauseBody || refused.Cause == ytCauseRejected {
			return PlayroomOutcomeUnsendable, nil, nil
		}
		return PlayroomOutcomeWaiting, nil, nil
	}
	if err := sp.Commit(ctx); err != nil {
		return "", nil, err
	}
	return PlayroomOutcomeCommented, &commentID, nil
}

// insertPlayroomNoteRowTx writes one row, reporting false when its note_id is
// already there (ON CONFLICT DO NOTHING on PostgreSQL; a confirmed unique
// violation on MySQL).
func (s *Store) insertPlayroomNoteRowTx(ctx context.Context, tx transaction, note PlayroomNote, outcome string, commentID *int64, now time.Time) (bool, error) {
	var taskID, cid any
	if note.TaskID != nil {
		taskID = *note.TaskID
	}
	if commentID != nil {
		cid = *commentID
	}
	if dialectFor(tx) == mysqlDialect {
		_, err := tx.Exec(ctx,
			`INSERT INTO playroom_notes(note_id,task_id,page_sha256,comment_id,outcome,noted_at,fetched_at,notified_at) VALUES(?,?,?,?,?,?,?,?)`,
			note.ID, taskID, note.PageSHA256, cid, outcome, note.At.UTC(), now.UTC(), nil)
		if errors.Is(err, errUniqueViolation) {
			var exists bool
			if qerr := tx.QueryRow(ctx, `SELECT EXISTS(SELECT 1 FROM playroom_notes WHERE note_id=?)`, note.ID).Scan(&exists); qerr != nil {
				return false, qerr
			}
			if exists {
				return false, nil
			}
		}
		if err != nil {
			return false, err
		}
		return true, nil
	}
	tag, err := tx.Exec(ctx,
		`INSERT INTO playroom_notes(note_id,task_id,page_sha256,comment_id,outcome,noted_at,fetched_at,notified_at) VALUES($1,$2,$3,$4,$5,$6,$7,$8) ON CONFLICT(note_id) DO NOTHING`,
		note.ID, taskID, note.PageSHA256, cid, outcome, note.At.UTC(), now.UTC(), nil)
	if err != nil {
		return false, err
	}
	return tag == 1, nil
}

// playroomPending is pending_note: what a waiting note's comment is rendered
// from, beside the row's note_id, task_id and noted_at. Page is only the
// prefix the comment shows.
type playroomPending struct {
	Page   string         `json:"page"`
	Item   int64          `json:"item"`
	Where  *PlayroomWhere `json:"where,omitempty"`
	Choice *string        `json:"choice,omitempty"`
	Text   *string        `json:"text,omitempty"`
}

// keepPlayroomNoteTx fills the new waiting row's pending_note. Its first try
// was the ingest, so it takes its turn from now.
func (s *Store) keepPlayroomNoteTx(ctx context.Context, tx transaction, note PlayroomNote, now time.Time) error {
	pending, err := json.Marshal(playroomPending{Page: playroomPagePrefix(note.Page), Item: note.Item, Where: note.Where, Choice: note.Choice, Text: note.Text})
	if err != nil {
		return err
	}
	_, err = tx.Exec(ctx, s.q(
		`UPDATE playroom_notes SET pending_note=$1,tried_at=$2 WHERE note_id=$3`,
		`UPDATE playroom_notes SET pending_note=?,tried_at=? WHERE note_id=?`), string(pending), now, note.ID)
	return err
}

// PlayroomRetry counts the rows of one RetryPlayroomNotes call by what became
// of them. Failed rows stay waiting.
type PlayroomRetry struct {
	Commented, Waiting, Unsendable, Secret, TaskNotFound, Failed int
}

// RetryPlayroomNotes first gives up every note that has waited PlayroomWaitMax
// since its fetch (unsendable, its text cleared), then tries at most
// playroomRetryMax waiting notes again, the longest untried first. One note's
// failure is counted and never stops the others; the error is for a failure
// before any note was tried, or a canceled context.
func (s *Store) RetryPlayroomNotes(ctx context.Context, passNow time.Time, now func() time.Time) (PlayroomRetry, error) {
	passNow = passNow.UTC()
	var counts PlayroomRetry
	expired, err := s.db().Exec(ctx, s.q(
		`UPDATE playroom_notes SET outcome=$1,pending_note=NULL WHERE outcome=$2 AND fetched_at<=$3`,
		`UPDATE playroom_notes SET outcome=?,pending_note=NULL WHERE outcome=? AND fetched_at<=?`),
		PlayroomOutcomeUnsendable, PlayroomOutcomeWaiting, passNow.Add(-PlayroomWaitMax))
	if err != nil {
		return counts, err
	}
	counts.Unsendable = int(expired)
	rows, err := s.db().Query(ctx, s.q(
		`SELECT note_id FROM playroom_notes WHERE outcome=$1 ORDER BY tried_at, note_id LIMIT $2`,
		`SELECT note_id FROM playroom_notes WHERE outcome=? ORDER BY tried_at, note_id LIMIT ?`),
		PlayroomOutcomeWaiting, playroomRetryMax)
	if err != nil {
		return counts, err
	}
	ids, err := collectRows(rows, rowTo[string])
	if err != nil {
		return counts, err
	}
	for _, id := range ids {
		if err := ctx.Err(); err != nil {
			return counts, err
		}
		outcome, tryAt, err := s.retryPlayroomNote(ctx, id, now)
		if err != nil {
			counts.Failed++
			// To the back of the line, so rows that keep failing never hold the
			// others. Best effort: the try is already counted as failed.
			if tryAt.IsZero() {
				tryAt = now().UTC()
			}
			_, _ = s.db().Exec(ctx, s.q(
				`UPDATE playroom_notes SET tried_at=$1 WHERE note_id=$2 AND outcome=$3`,
				`UPDATE playroom_notes SET tried_at=? WHERE note_id=? AND outcome=?`), tryAt, id, PlayroomOutcomeWaiting)
			continue
		}
		switch outcome {
		case PlayroomOutcomeCommented:
			counts.Commented++
		case PlayroomOutcomeWaiting:
			counts.Waiting++
		case PlayroomOutcomeUnsendable:
			counts.Unsendable++
		case PlayroomOutcomeSecret:
			counts.Secret++
		case PlayroomOutcomeTaskNotFound:
			counts.TaskNotFound++
		}
	}
	return counts, ctx.Err()
}

// retryPlayroomNote is one try, in one transaction under the comment insert
// lock. It reads the row again FOR UPDATE, and only a row still waiting may get
// a comment; for any other it returns "". The guard runs again.
func (s *Store) retryPlayroomNote(ctx context.Context, noteID string, clock func() time.Time) (string, time.Time, error) {
	var result string
	var triedAt time.Time
	err := s.retryTx(ctx, func() error {
		result = ""
		tx, release, err := s.begin(ctx)
		if err != nil {
			return err
		}
		defer release()
		defer tx.Rollback(ctx)
		if err := s.lockTx(ctx, tx, taskCommentInsertLock); err != nil {
			return err
		}
		var taskID *int64
		var outcome string
		var pendingText *string
		var notedAt, fetchedAt time.Time
		err = tx.QueryRow(ctx, s.q(
			`SELECT task_id,outcome,pending_note,noted_at,fetched_at FROM playroom_notes WHERE note_id=$1 FOR UPDATE`,
			`SELECT task_id,outcome,pending_note,noted_at,fetched_at FROM playroom_notes WHERE note_id=? FOR UPDATE`), noteID).Scan(&taskID, &outcome, &pendingText, &notedAt, &fetchedAt)
		if errors.Is(err, ErrNoRows) || (err == nil && outcome != PlayroomOutcomeWaiting) {
			return tx.Commit(ctx)
		}
		if err != nil {
			return err
		}
		now := clock().UTC()
		triedAt = now
		if !now.Before(fetchedAt.UTC().Add(PlayroomWaitMax)) {
			_, err = tx.Exec(ctx, s.q(
				`UPDATE playroom_notes SET outcome=$1,pending_note=NULL,tried_at=$2 WHERE note_id=$3`,
				`UPDATE playroom_notes SET outcome=?,pending_note=NULL,tried_at=? WHERE note_id=?`), PlayroomOutcomeUnsendable, now, noteID)
			if err != nil {
				return err
			}
			result = PlayroomOutcomeUnsendable
			return tx.Commit(ctx)
		}
		var pending playroomPending
		if taskID == nil || pendingText == nil || json.Unmarshal([]byte(*pendingText), &pending) != nil {
			return ErrPlayroomInvalid
		}
		note := PlayroomNote{ID: noteID, TaskID: taskID, Page: pending.Page, Item: pending.Item, Where: pending.Where, Choice: pending.Choice, Text: pending.Text, At: notedAt.UTC()}
		next := PlayroomOutcomeSecret
		var commentID *int64
		if !playroomSecret(note) {
			if next, commentID, err = s.playroomCommentTx(ctx, tx, note, now); err != nil {
				return err
			}
		}
		if next == PlayroomOutcomeWaiting {
			_, err = tx.Exec(ctx, s.q(
				`UPDATE playroom_notes SET tried_at=$1 WHERE note_id=$2`,
				`UPDATE playroom_notes SET tried_at=? WHERE note_id=?`), now, noteID)
		} else {
			// commented_at is when the notice rule starts to count a late
			// comment; only a commented row has it.
			var cid, commentedAt any
			if commentID != nil {
				cid, commentedAt = *commentID, now
			}
			_, err = tx.Exec(ctx, s.q(
				`UPDATE playroom_notes SET outcome=$1,comment_id=$2,commented_at=$3,tried_at=$4,pending_note=NULL WHERE note_id=$5`,
				`UPDATE playroom_notes SET outcome=?,comment_id=?,commented_at=?,tried_at=?,pending_note=NULL WHERE note_id=?`),
				next, cid, commentedAt, now, noteID)
		}
		if err != nil {
			return err
		}
		result = next
		return tx.Commit(ctx)
	})
	if err != nil {
		return "", triedAt, err
	}
	return result, triedAt, nil
}

// PlayroomCursor returns the stored cursor for origin, or "" when none has
// been stored yet.
func (s *Store) PlayroomCursor(ctx context.Context, origin string) (string, error) {
	if !validText(origin, 512) {
		return "", ErrPlayroomInvalid
	}
	var cursor string
	err := s.db().QueryRow(ctx, s.q(
		`SELECT cursor_value FROM playroom_cursor WHERE origin=$1`,
		`SELECT cursor_value FROM playroom_cursor WHERE origin=?`), origin).Scan(&cursor)
	if errors.Is(err, ErrNoRows) {
		return "", nil
	}
	return cursor, err
}

// SetPlayroomCursor stores the following cursor for origin.
func (s *Store) SetPlayroomCursor(ctx context.Context, origin, cursor string, now time.Time) error {
	if !validText(origin, 512) || len(cursor) > 64 || !playroomCursorRE.MatchString(cursor) {
		return ErrPlayroomInvalid
	}
	_, err := s.db().Exec(ctx, s.q(
		`INSERT INTO playroom_cursor(origin,cursor_value,updated_at) VALUES($1,$2,$3) ON CONFLICT(origin) DO UPDATE SET cursor_value=excluded.cursor_value,updated_at=excluded.updated_at`,
		`INSERT INTO playroom_cursor(origin,cursor_value,updated_at) VALUES(?,?,?) AS incoming ON DUPLICATE KEY UPDATE cursor_value=incoming.cursor_value,updated_at=incoming.updated_at`),
		origin, cursor, now.UTC())
	return err
}

var playroomCursorRE = regexp.MustCompile(`^[0-9]+$`)

// NotifyPlayroomNotes queues one lane notice per task whose newest unnotified
// commented note is at least PlayroomNoteQuiet old, and marks those rows
// notified_at in the same transaction. A note that waited counts from when it
// was commented (commented_at), any other from its own time. Only commented
// rows count, and the notice carries no note text.
func (s *Store) NotifyPlayroomNotes(ctx context.Context, now time.Time) ([]PlayroomNoteNotice, error) {
	now = now.UTC()
	cutoff := now.Add(-PlayroomNoteQuiet)
	rows, err := s.db().Query(ctx, s.q(
		`SELECT task_id FROM playroom_notes WHERE outcome=$1 AND notified_at IS NULL AND task_id IS NOT NULL GROUP BY task_id HAVING MAX(COALESCE(commented_at,noted_at)) <= $2 ORDER BY task_id`,
		`SELECT task_id FROM playroom_notes WHERE outcome=? AND notified_at IS NULL AND task_id IS NOT NULL GROUP BY task_id HAVING MAX(COALESCE(commented_at,noted_at)) <= ? ORDER BY task_id`),
		PlayroomOutcomeCommented, cutoff)
	if err != nil {
		return nil, err
	}
	taskIDs, err := collectRows(rows, rowTo[int64])
	if err != nil {
		return nil, err
	}
	var notices []PlayroomNoteNotice
	var failed []error
	for _, taskID := range taskIDs {
		if err := ctx.Err(); err != nil {
			failed = append(failed, err)
			break
		}
		n, err := s.notifyPlayroomTask(ctx, taskID, now)
		if err != nil {
			failed = append(failed, err)
		} else if n.Count > 0 {
			notices = append(notices, n)
		}
	}
	return notices, errors.Join(failed...)
}

func (s *Store) notifyPlayroomTask(ctx context.Context, taskID int64, now time.Time) (PlayroomNoteNotice, error) {
	var notice PlayroomNoteNotice
	err := s.retryTx(ctx, func() error {
		tx, release, err := s.begin(ctx)
		if err != nil {
			return err
		}
		defer release()
		defer tx.Rollback(ctx)
		if err := s.lockWorkerOperationTx(ctx, tx, "playroom_notes_notice"); err != nil {
			return err
		}
		rows, err := tx.Query(ctx, s.q(
			`SELECT note_id,COALESCE(commented_at,noted_at) FROM playroom_notes WHERE task_id=$1 AND outcome=$2 AND notified_at IS NULL ORDER BY COALESCE(commented_at,noted_at) ASC, note_id ASC`,
			`SELECT note_id,COALESCE(commented_at,noted_at) FROM playroom_notes WHERE task_id=? AND outcome=? AND notified_at IS NULL ORDER BY COALESCE(commented_at,noted_at) ASC, note_id ASC`),
			taskID, PlayroomOutcomeCommented)
		if err != nil {
			return err
		}
		type row struct {
			id string
			at time.Time
		}
		var unb struct {
			ids      []string
			newest   string
			newestAt time.Time
		}
		for rows.Next() {
			var r row
			if err := rows.Scan(&r.id, &r.at); err != nil {
				rows.Close()
				return err
			}
			unb.ids = append(unb.ids, r.id)
			unb.newest, unb.newestAt = r.id, r.at
		}
		if err := rows.Err(); err != nil {
			rows.Close()
			return err
		}
		rows.Close()
		if len(unb.ids) == 0 || unb.newestAt.After(now.Add(-PlayroomNoteQuiet)) {
			return nil
		}
		var lane string
		err = tx.QueryRow(ctx, s.q(`SELECT lane FROM tasks WHERE id=$1`, `SELECT lane FROM tasks WHERE id=?`), taskID).Scan(&lane)
		if errors.Is(err, ErrNoRows) {
			return nil
		}
		if err != nil {
			return err
		}
		if lane == "" {
			lane = OperatorDeskLane
		}
		text := playroomNoticeText(taskID, len(unb.ids))
		eventID := "playroom-notes:" + playroomItoa(taskID) + ":" + unb.newest
		if _, err := insertNotificationOutboxOnce(ctx, tx, OutboxKindTaskDrift, lane, eventID, text, now); err != nil {
			return err
		}
		placeholdersText := placeholders(len(unb.ids))
		if dialectFor(tx) != mysqlDialect {
			parts := make([]string, len(unb.ids))
			for i := range parts {
				parts[i] = "$" + playroomItoa(int64(i+2))
			}
			placeholdersText = strings.Join(parts, ",")
		}
		args := make([]any, 0, len(unb.ids)+1)
		args = append(args, now)
		for _, id := range unb.ids {
			args = append(args, id)
		}
		if _, err := tx.Exec(ctx, s.q(
			`UPDATE playroom_notes SET notified_at=$1 WHERE note_id IN (`+placeholdersText+`)`,
			`UPDATE playroom_notes SET notified_at=? WHERE note_id IN (`+placeholdersText+`)`), args...); err != nil {
			return err
		}
		notice = PlayroomNoteNotice{TaskID: taskID, Count: len(unb.ids)}
		return tx.Commit(ctx)
	})
	if err != nil {
		return PlayroomNoteNotice{}, err
	}
	return notice, nil
}

func playroomNoticeText(taskID int64, count int) string {
	return "[playroom-notes] 태스크 #" + playroomItoa(taskID) + ": 로그인 없이 받은 의견 " + playroomItoa(int64(count)) + "개 | 인증하지 않은 의견이며 승인, 결정 답변, 지시가 아닙니다 | 읽기: handoffkeep tasks comments " + playroomItoa(taskID)
}
