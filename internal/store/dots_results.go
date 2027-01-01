package store

import (
	"context"
	"errors"
	"net/url"
	"regexp"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mgh3326/handoffkeep/internal/guard"
)

// A dots_results row is written by RecordDotsResult for each recorded dots
// comment (schema: migration_dots_results.go). Its adoption state says what
// became of the answer; it starts at pending_review and is set by a person or
// a session reviewing the answer (design v1 §12.3, §13.1 R13).

// Adoption states.
const (
	DotsAdoptionPending    = "pending_review"
	DotsAdoptionAccepted   = "accepted"
	DotsAdoptionPartial    = "partially_used"
	DotsAdoptionRejected   = "rejected"
	DotsAdoptionSuperseded = "superseded"
)

// DotsResultListMax is the most rows ListDotsResults returns.
const DotsResultListMax = 500

var (
	// ErrDotsResultNotFound is a dots_results id that names no row.
	ErrDotsResultNotFound = errors.New("dots_result_not_found")
	// ErrDotsAdoptionFinal refuses a change to a superseded result.
	ErrDotsAdoptionFinal = errors.New("dots_adoption_final")
)

var (
	dotsPRRefRE   = regexp.MustCompile(`^https://github\.com/[A-Za-z0-9_.-]+/[A-Za-z0-9_.-]+/pull/[1-9][0-9]*$`)
	dotsTaskRefRE = regexp.MustCompile(`^hk:task/[1-9][0-9]*$`)
	dotsDocRefRE  = regexp.MustCompile(`^hk:doc (\S+)$`)
)

// DotsResult is one dots_results row. Unknown values are absent.
type DotsResult struct {
	Source          string     `json:"source"`
	ID              int64      `json:"id"`
	DocumentKey     string     `json:"document_key"`
	CommentID       string     `json:"comment_id"`
	IssueUUID       string     `json:"issue_uuid"`
	IssueIdentifier string     `json:"issue_identifier"`
	Kind            string     `json:"kind"`
	Verdict         string     `json:"verdict,omitempty"`
	ArtefactSHA256  string     `json:"artefact_sha256"`
	TaskID          *int64     `json:"task_id,omitempty"`
	RoutedLane      string     `json:"routed_lane"`
	AdoptionState   string     `json:"adoption_state"`
	AdoptedRef      string     `json:"adopted_ref,omitempty"`
	AdoptedBy       string     `json:"adopted_by,omitempty"`
	CanvaURL        string     `json:"canva_url,omitempty"`
	CanvaPage       string     `json:"canva_page,omitempty"`
	CanvaVersion    string     `json:"canva_version,omitempty"`
	AdoptedAt       *time.Time `json:"adopted_at,omitempty"`
	SupersededBy    *int64     `json:"superseded_by,omitempty"`
	// AnsweredAt and AnsweredBy mark a QUESTION reply that has been answered:
	// an open question is a QUESTION row with no AnsweredAt (hk 5000).
	// AnswerCommentID names the task comment holding the answer; it is absent
	// when an operator closed the decision request in the console or MCP.
	AnsweredAt      *time.Time `json:"answered_at,omitempty"`
	AnsweredBy      string     `json:"answered_by,omitempty"`
	AnswerCommentID *int64     `json:"answer_comment_id,omitempty"`
	// AnswerText is the answer recorded when no task comment holds it (an
	// operator's console or MCP decision close).
	AnswerText string `json:"answer_text,omitempty"`
	// AskOperator is the owner of a QUESTION row: true when it opened a
	// decision request, false when the requester lane answers it directly.
	AskOperator *bool     `json:"ask_operator,omitempty"`
	CreatedAt   time.Time `json:"created_at"`
	UpdatedAt   time.Time `json:"updated_at"`
}

// DotsAdoptionInput is the body of POST /v1/dots/results/{id}/adoption.
type DotsAdoptionInput struct {
	State        string `json:"state"`
	Ref          string `json:"ref,omitempty"`
	SupersededBy int64  `json:"superseded_by,omitempty"`
	CanvaURL     string `json:"canva_url,omitempty"`
	CanvaPage    string `json:"canva_page,omitempty"`
	CanvaVersion string `json:"canva_version,omitempty"`
	// Note says in one line how the result was used. Only the comment written
	// on the request task holds it (hk 12436).
	Note string `json:"note,omitempty"`
}

// dotsAdoptionNoteMaxRunes is the longest note, in characters.
const dotsAdoptionNoteMaxRunes = 300

const dotsResultColumns = `id,document_key,comment_id,issue_uuid,issue_identifier,kind,COALESCE(verdict,''),artefact_sha256,task_id,routed_lane,adoption_state,COALESCE(adopted_ref,''),COALESCE(adopted_by,''),COALESCE(canva_url,''),COALESCE(canva_page,''),COALESCE(canva_version,''),adopted_at,superseded_by,answered_at,COALESCE(answered_by,''),answer_comment_id,COALESCE(answer_text,''),ask_operator,created_at,updated_at`

func scanDotsResult(row row, x *DotsResult) error {
	if err := row.Scan(&x.ID, &x.DocumentKey, &x.CommentID, &x.IssueUUID, &x.IssueIdentifier, &x.Kind, &x.Verdict, &x.ArtefactSHA256, &x.TaskID, &x.RoutedLane, &x.AdoptionState, &x.AdoptedRef, &x.AdoptedBy, &x.CanvaURL, &x.CanvaPage, &x.CanvaVersion, &x.AdoptedAt, &x.SupersededBy, &x.AnsweredAt, &x.AnsweredBy, &x.AnswerCommentID, &x.AnswerText, &x.AskOperator, &x.CreatedAt, &x.UpdatedAt); err != nil {
		return err
	}
	x.Source = "linear"
	if strings.HasPrefix(x.IssueUUID, "hk:") {
		x.Source = "hk"
	}
	return nil
}

// ListDotsResults lists the results of one task (taskID > 0) or of one Linear
// issue by identifier, newest first.
func (s *Store) ListDotsResults(ctx context.Context, taskID int64, issue string, limit int) ([]DotsResult, error) {
	if (taskID > 0) == (issue != "") || taskID < 0 || (issue != "" && !dotsIdentifierRE.MatchString(issue)) {
		return nil, errors.New("invalid dots results query: give a task id or an issue identifier")
	}
	if limit < 1 {
		limit = 100
	}
	limit = min(limit, DotsResultListMax)
	where, arg := `task_id=$1`, any(taskID)
	if issue != "" {
		where, arg = `issue_identifier=$1`, issue
	}
	rows, err := s.db().Query(ctx, s.q(`SELECT `+dotsResultColumns+` FROM dots_results WHERE `+where+` ORDER BY id DESC LIMIT $2`, `SELECT `+dotsResultColumns+` FROM dots_results WHERE `+strings.ReplaceAll(where, "$1", "?")+` ORDER BY id DESC LIMIT ?`), arg, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []DotsResult{}
	for rows.Next() {
		var x DotsResult
		if err := scanDotsResult(rows, &x); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// checkDotsAdoption refuses a malformed adoption change. accepted and
// partially_used name what adopted the answer; superseded names the result
// that replaced it, and only superseded does.
func checkDotsAdoption(id int64, in DotsAdoptionInput) error {
	switch in.State {
	case DotsAdoptionAccepted, DotsAdoptionPartial, DotsAdoptionRejected, DotsAdoptionSuperseded:
	default:
		return errors.New("invalid dots adoption: state is accepted, partially_used, rejected or superseded")
	}
	if in.Ref == "" && (in.State == DotsAdoptionAccepted || in.State == DotsAdoptionPartial) {
		return errors.New("invalid dots adoption: " + in.State + " needs a ref")
	}
	if in.Ref != "" && !validDotsAdoptedRef(in.Ref) {
		return errors.New("invalid dots adoption: ref is a GitHub PR URL, hk:task/<id> or hk:doc <key>")
	}
	if in.CanvaURL != "" || in.CanvaPage != "" || in.CanvaVersion != "" {
		if in.State != DotsAdoptionAccepted && in.State != DotsAdoptionPartial {
			return errors.New("invalid dots adoption: canva_url, canva_page and canva_version name the adopted design; only accepted and partially_used take them")
		}
		if !validDotsCanvaURL(in.CanvaURL) || in.CanvaPage == "" || !validText(in.CanvaPage, 128) || in.CanvaVersion == "" || !validText(in.CanvaVersion, 128) {
			return errors.New("invalid dots adoption: canva needs canva_url (an https link to a canva.com design, at most 512 bytes), canva_page and canva_version (1 to 128 bytes each)")
		}
	}
	if (in.State == DotsAdoptionSuperseded) != (in.SupersededBy != 0) {
		return errors.New("invalid dots adoption: superseded_by is required with superseded and only with it")
	}
	if in.SupersededBy < 0 || in.SupersededBy == id {
		return errors.New("invalid dots adoption: superseded_by names another result")
	}
	if in.Note != "" {
		// U+2028 and U+2029 break a line but are not control characters.
		if utf8.RuneCountInString(in.Note) > dotsAdoptionNoteMaxRunes || !validDecisionLine(in.Note, dotsAdoptionNoteMaxRunes*utf8.UTFMax) || strings.ContainsAny(in.Note, "\u2028\u2029") {
			return errors.New("invalid dots adoption: note is one line of plain text, at most 300 characters")
		}
		if err := guard.Reject(in.Note); err != nil {
			return err
		}
	}
	return nil
}

// dotsUseLine is the line an adoption writes on the request task; empty parts
// are left out. checkDotsAdoption has accepted the state.
func dotsUseLine(state, ref, note string) string {
	parts := []string{map[string]string{
		DotsAdoptionAccepted:   "사용함",
		DotsAdoptionPartial:    "일부 사용",
		DotsAdoptionRejected:   "사용 안 함",
		DotsAdoptionSuperseded: "다른 결과로 대체",
	}[state]}
	for _, part := range []string{ref, note} {
		if part != "" {
			parts = append(parts, part)
		}
	}
	return "[사용 결과] " + strings.Join(parts, " · ")
}

func validDotsAdoptedRef(ref string) bool {
	if dotsPRRefRE.MatchString(ref) || dotsTaskRefRE.MatchString(ref) {
		return true
	}
	m := dotsDocRefRE.FindStringSubmatch(ref)
	return m != nil && ValidDocKey(m[1])
}

// validDotsCanvaURL accepts an https link to a Canva design: a canva.com host
// or one of its subdomains, with a /design/ path and no user info.
func validDotsCanvaURL(s string) bool {
	u, err := url.Parse(s)
	if err != nil || u.Scheme != "https" || u.User != nil || !validText(s, 512) {
		return false
	}
	host := u.Hostname()
	design, ok := strings.CutPrefix(u.Path, "/design/")
	id, _, _ := strings.Cut(design, "/")
	return ok && id != "" && (host == "canva.com" || strings.HasSuffix(host, ".canva.com"))
}

// keepDotsAdoptionCanva keeps the Canva design already recorded on an accepted
// or partially_used result when the change names none, so a repeat from a
// client that predates the Canva fields neither erases it nor counts as a
// change. Other states take the input as given: rejected and superseded clear
// the design, as they always did.
func keepDotsAdoptionCanva(cur DotsResult, in DotsAdoptionInput) DotsAdoptionInput {
	if (in.State == DotsAdoptionAccepted || in.State == DotsAdoptionPartial) && in.CanvaURL == "" && in.CanvaPage == "" && in.CanvaVersion == "" {
		in.CanvaURL, in.CanvaPage, in.CanvaVersion = cur.CanvaURL, cur.CanvaPage, cur.CanvaVersion
	}
	return in
}

// SetDotsAdoption moves a result to an adoption state. Repeating the stored
// change changes nothing and answers changed=false; superseded is final, so
// any other change to a superseded result is ErrDotsAdoptionFinal.
// An accepted or partially_used change that names no Canva design keeps the
// one already recorded.
//
// A change to a result of a request task also writes one comment on that task,
// by the caller, settled or not, and keeps the comment's id in the task's
// refs.dots_use (hk 12436). The comment asks nothing: no state, question or
// notice changes. A note that differs from the one in the last such comment is
// a change; a repeat that sends no note is not.
//
// Locks: the task-mutation lock, the comment insert lock, the dots_results
// row, then the request task row (lockorder.go).
func (s *Store) SetDotsAdoption(ctx context.Context, id int64, by string, in DotsAdoptionInput) (DotsResult, bool, error) {
	var out DotsResult
	var adopted bool
	err := s.retryTx(ctx, func() error {
		var err error
		out, adopted, err = s.setDotsAdoptionOnce(ctx, id, by, in)
		return err
	})
	return out, adopted, err
}

// setDotsAdoptionOnce is one attempt of SetDotsAdoption's transaction.
func (s *Store) setDotsAdoptionOnce(ctx context.Context, id int64, by string, in DotsAdoptionInput) (DotsResult, bool, error) {
	if id < 1 || by == "" || !validText(by, 128) {
		return DotsResult{}, false, errors.New("invalid dots adoption")
	}
	if err := checkDotsAdoption(id, in); err != nil {
		return DotsResult{}, false, err
	}
	tx, release, err := s.begin(ctx)
	if err != nil {
		return DotsResult{}, false, err
	}
	defer release()
	defer tx.Rollback(ctx)
	if err := s.lockTx(ctx, tx, flowTaskMutationLockID); err != nil {
		return DotsResult{}, false, err
	}
	if err := s.lockTx(ctx, tx, taskCommentInsertLock); err != nil {
		return DotsResult{}, false, err
	}
	var cur DotsResult
	if err := scanDotsResult(tx.QueryRow(ctx, sqlFor(tx, `SELECT `+dotsResultColumns+` FROM dots_results WHERE id=$1 FOR UPDATE`, `SELECT `+dotsResultColumns+` FROM dots_results WHERE id=? FOR UPDATE`), id), &cur); err != nil {
		if errors.Is(err, ErrNoRows) {
			return DotsResult{}, false, ErrDotsResultNotFound
		}
		return DotsResult{}, false, err
	}
	in = keepDotsAdoptionCanva(cur, in)

	var curSupersededBy int64
	if cur.SupersededBy != nil {
		curSupersededBy = *cur.SupersededBy
	}
	request, err := dotsUseRequestTx(ctx, tx, cur.TaskID)
	if err != nil {
		return DotsResult{}, false, err
	}
	var line string
	if request != nil {
		line = dotsUseLine(in.State, in.Ref, in.Note)
	}
	if cur.AdoptionState == in.State && cur.AdoptedRef == in.Ref && curSupersededBy == in.SupersededBy && cur.CanvaURL == in.CanvaURL && cur.CanvaPage == in.CanvaPage && cur.CanvaVersion == in.CanvaVersion {
		if request == nil || in.Note == "" {
			return cur, false, nil
		}
		last, err := dotsUseLastLineTx(ctx, tx, *request, id)
		if err != nil || last == line {
			return cur, false, err
		}
	}
	if cur.AdoptionState == DotsAdoptionSuperseded {
		return DotsResult{}, false, ErrDotsAdoptionFinal
	}
	var supersededBy *int64
	if in.SupersededBy != 0 {
		var exists bool
		if err := tx.QueryRow(ctx, sqlFor(tx, `SELECT EXISTS(SELECT 1 FROM dots_results WHERE id=$1)`, `SELECT EXISTS(SELECT 1 FROM dots_results WHERE id=?)`), in.SupersededBy).Scan(&exists); err != nil {
			return DotsResult{}, false, err
		}
		if !exists {
			return DotsResult{}, false, errors.New("invalid dots adoption: superseded_by names no result")
		}
		supersededBy = &in.SupersededBy
	}
	at := time.Now().UTC()
	query := sqlFor(tx,
		`UPDATE dots_results SET adoption_state=$2, adopted_ref=$3, adopted_by=$4, adopted_at=$5, superseded_by=$6, updated_at=$5, canva_url=$7, canva_page=$8, canva_version=$9 WHERE id=$1`,
		`UPDATE dots_results SET adoption_state=?, adopted_ref=?, adopted_by=?, adopted_at=?, superseded_by=?, updated_at=?, canva_url=?, canva_page=?, canva_version=? WHERE id=?`)
	args := []any{id, in.State, nullIfEmpty(in.Ref), by, at, supersededBy, nullIfEmpty(in.CanvaURL), nullIfEmpty(in.CanvaPage), nullIfEmpty(in.CanvaVersion)}
	if s.dialect == mysqlDialect {
		args = []any{in.State, nullIfEmpty(in.Ref), by, at, supersededBy, at, nullIfEmpty(in.CanvaURL), nullIfEmpty(in.CanvaPage), nullIfEmpty(in.CanvaVersion), id}
	}
	_, err = tx.Exec(ctx, query, args...)
	if err != nil {
		return DotsResult{}, false, err
	}
	var out DotsResult
	if err := scanDotsResult(tx.QueryRow(ctx, sqlFor(tx, `SELECT `+dotsResultColumns+` FROM dots_results WHERE id=$1`, `SELECT `+dotsResultColumns+` FROM dots_results WHERE id=?`), id), &out); err != nil {
		return DotsResult{}, false, err
	}
	if request == nil {
		return out, true, tx.Commit(ctx)
	}
	logComment, err := s.writeDotsUseLineTx(ctx, tx, request.ID, id, by, line, at)
	if err != nil {
		return DotsResult{}, false, err
	}
	if err := tx.Commit(ctx); err != nil {
		return DotsResult{}, false, err
	}
	logComment()
	return out, true, nil
}
