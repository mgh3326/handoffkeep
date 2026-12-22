package ui

import (
	"errors"
	"net/http"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/mgh3326/handoffkeep/internal/guard"
	"github.com/mgh3326/handoffkeep/internal/store"
)

// Task comments in the console. A comment is data: the write route calls
// store.CreateTaskComment and nothing else — no task transition, priority,
// task_events row, hub lane event, or relay record — and the body is never
// interpreted (a "[decision] #12: yes" comment is just text).

// boardCommentsPage bounds one page of the comment BFF. One extra row is read
// to tell "this is all of them" from "the page bound was hit".
const boardCommentsPage = 200

// uiCommentFormMax is the request-memory budget for ParseForm on this route.
// It leaves room for the comment body plus its form encoding and CSRF fields;
// a larger request is answered as comment_too_long.
const uiCommentFormMax = 3*store.MaxBytes + 4096

var taskCommentsPathRE = regexp.MustCompile(`^/ui/tasks/([1-9][0-9]{0,14})/comments$`)
var boardCommentsPathRE = regexp.MustCompile(`^/ui/api/board/tasks/([1-9][0-9]{0,14})/comments$`)

func pathTaskID(re *regexp.Regexp, path string) (int64, bool) {
	match := re.FindStringSubmatch(path)
	if match == nil {
		return 0, false
	}
	id, err := strconv.ParseInt(match[1], 10, 64)
	return id, err == nil && id > 0
}

type boardComment struct {
	ID          int64     `json:"id"`
	TaskID      int64     `json:"task_id"`
	Body        string    `json:"body"`
	BodyKO      string    `json:"body_ko,omitempty"`
	BodyKOStale bool      `json:"body_ko_stale,omitempty"`
	Author      string    `json:"author"`
	CreatedAt   time.Time `json:"created_at"`
}

type boardCommentsResponse struct {
	Comments    []boardComment `json:"comments"`
	Truncated   bool           `json:"truncated"`
	NextAfterID int64          `json:"next_after_id,omitempty"`
}

func projectBoardComment(x store.TaskComment) boardComment {
	return boardComment{ID: x.ID, TaskID: x.TaskID, Body: strings.ToValidUTF8(x.Body, "�"), Author: x.Author, CreatedAt: x.CreatedAt.UTC()}
}

// boardTaskComments lists a task's comments in id (= creation) order. A
// missing task is a 404, never an empty list.
func (h *Handler) boardTaskComments(w http.ResponseWriter, r *http.Request, taskID int64) {
	var afterID int64
	if raw := r.URL.Query().Get("after_id"); raw != "" {
		parsed, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || parsed < 0 {
			http.Error(w, "invalid after_id", http.StatusBadRequest)
			return
		}
		afterID = parsed
	}
	xs, err := h.store.ListTaskComments(r.Context(), taskID, afterID, boardCommentsPage+1)
	if errors.Is(err, store.ErrTaskNotFound) {
		http.NotFound(w, r)
		return
	}
	if err != nil {
		http.Error(w, "fleet console unavailable", http.StatusInternalServerError)
		return
	}
	response := boardCommentsResponse{Comments: make([]boardComment, 0, min(len(xs), boardCommentsPage))}
	if len(xs) > boardCommentsPage {
		xs = xs[:boardCommentsPage]
		response.Truncated = true
		response.NextAfterID = xs[len(xs)-1].ID
	}
	sources := make([]store.TranslationSource, 0, len(xs))
	for _, x := range xs {
		sources = append(sources, store.TranslationSource{EntityID: strconv.FormatInt(x.ID, 10), Field: "body", Original: x.Body})
	}
	translations, err := h.store.ListTranslations(r.Context(), "task_comment", sources)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	for _, x := range xs {
		v := projectBoardComment(x)
		for _, tr := range translations {
			if tr.EntityID == strconv.FormatInt(x.ID, 10) {
				v.BodyKO = tr.Text
				v.BodyKOStale = tr.Stale
			}
		}
		response.Comments = append(response.Comments, v)
	}
	writeBoardJSON(w, response)
}

// createTaskComment is the console's comment write. It takes the same
// authentication, origin, and CSRF path as the other console writes: ServeHTTP
// has already required a verified operator email (service principals are
// refused on non-/ui/api routes), then sameOrigin, ParseForm, validCSRF, and
// one audit line. The author is the verified email; the form carries only
// csrf and body, and any other field — author-like or not — is refused.
func (h *Handler) createTaskComment(w http.ResponseWriter, r *http.Request, email string, taskID int64) {
	outcome := writeOutcome{action: "comment", target: "task#" + strconv.FormatInt(taskID, 10), eventID: "-", result: "invalid"}
	defer func() { h.audit(email, outcome.action, outcome.target, outcome.eventID, outcome.result) }()
	if !sameOrigin(r) {
		outcome.result = "origin_reject"
		writeJSONError(w, http.StatusForbidden, "origin_rejected")
		return
	}
	r.Body = http.MaxBytesReader(w, r.Body, uiCommentFormMax)
	if err := r.ParseForm(); err != nil {
		var tooLarge *http.MaxBytesError
		if errors.As(err, &tooLarge) {
			outcome.result = "too_long"
			writeJSONError(w, http.StatusRequestEntityTooLarge, "comment_too_long")
			return
		}
		writeJSONError(w, http.StatusBadRequest, "invalid_form")
		return
	}
	if !h.validCSRF(r, email) {
		outcome.result = "csrf_reject"
		writeJSONError(w, http.StatusForbidden, "csrf_rejected")
		return
	}
	if r.URL.RawQuery != "" {
		writeJSONError(w, http.StatusBadRequest, "unknown_field")
		return
	}
	for key, values := range r.PostForm {
		switch key {
		case "csrf", "body":
			if len(values) != 1 {
				writeJSONError(w, http.StatusBadRequest, "invalid_form")
				return
			}
		case "author", "created_by":
			outcome.result = "author_reject"
			writeJSONError(w, http.StatusBadRequest, "author_not_accepted")
			return
		default:
			writeJSONError(w, http.StatusBadRequest, "unknown_field")
			return
		}
	}
	comment, err := h.store.CreateTaskComment(r.Context(), taskID, "operator:"+email, r.PostForm.Get("body"))
	switch {
	case err == nil:
	case errors.Is(err, store.ErrTaskCommentEmpty):
		writeJSONError(w, http.StatusBadRequest, "comment_empty")
		return
	case errors.Is(err, store.ErrTaskCommentTooLong):
		outcome.result = "too_long"
		writeJSONError(w, http.StatusRequestEntityTooLarge, "comment_too_long")
		return
	case errors.Is(err, store.ErrTaskNotFound):
		outcome.result = "not_found"
		writeJSONError(w, http.StatusNotFound, "not_found")
		return
	case errors.Is(err, store.ErrTaskCommentInvalid):
		writeJSONError(w, http.StatusBadRequest, "comment_invalid")
		return
	case errors.Is(err, store.ErrYTCommentUnsendable):
		writeBoardJSONStatus(w, http.StatusBadRequest, map[string]string{
			"error":  "yt_comment_unsendable",
			"reason": ytCommentUnsendableReason(err),
		})
		return
	case isSecretReject(err):
		outcome.result = "secret_reject"
		writeJSONError(w, http.StatusBadRequest, "comment_secret_like")
		return
	default:
		outcome.result = "store_error"
		writeJSONError(w, http.StatusInternalServerError, "unavailable")
		return
	}
	outcome.result = "ok"
	outcome.eventID = "comment-" + strconv.FormatInt(comment.ID, 10)
	writeBoardJSONStatus(w, http.StatusCreated, projectBoardComment(comment))
}

// ytCommentUnsendableReason is the store-authored text after the sentinel
// prefix, the console's second key beside yt_comment_unsendable.
func ytCommentUnsendableReason(err error) string {
	if reason, ok := strings.CutPrefix(err.Error(), store.ErrYTCommentUnsendable.Error()+": "); ok {
		return reason
	}
	return err.Error()
}

func isSecretReject(err error) bool {
	_, ok := guard.SecretPattern(err)
	return ok
}
