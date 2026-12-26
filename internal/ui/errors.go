package ui

import (
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"

	"github.com/mgh3326/handoffkeep/internal/api"
	"github.com/mgh3326/handoffkeep/internal/store"
)

// consoleErrorRules names the store sentinels that only the console answers by
// a code of their own; /v1 has no route for them, or folds them into
// invalid_context. Every other sentinel belongs in internal/api's errorRules,
// which both surfaces read, and TestConsoleErrorRulesAddOnlyWhatV1Lacks fails
// on a row that is in both.
var consoleErrorRules = []struct {
	err    error
	status int
	code   string
}{
	{store.ErrTaskLaneUnknown, http.StatusBadRequest, "unknown_lane"},
	{store.ErrInvalidInboxItem, http.StatusBadRequest, "invalid_inbox_item"},
	{store.ErrInvalidInboxSnooze, http.StatusBadRequest, "invalid_inbox_snooze"},
	{store.ErrInvalidInboxWrite, http.StatusBadRequest, "invalid_inbox_write"},
	{store.ErrTaskCommentEmpty, http.StatusBadRequest, "comment_empty"},
	{store.ErrTaskCommentTooLong, http.StatusRequestEntityTooLarge, "comment_too_long"},
	{store.ErrTaskCommentInvalid, http.StatusBadRequest, "invalid_comment"},
}

// storeAnswer sorts an error returned by the store as /v1 does
// (api.AnswerError). They differ in one case: an error nothing names is a
// server fault here, because the console sends no input that the store would
// refuse without a sentinel.
func storeAnswer(r *http.Request, err error) api.ErrorAnswer {
	for _, rule := range consoleErrorRules {
		if errors.Is(err, rule.err) {
			return api.ErrorAnswer{Status: rule.status, Body: map[string]any{"error": rule.code}}
		}
	}
	if answer, known := api.AnswerError(r, err); known {
		return answer
	}
	return api.ErrorAnswer{Status: http.StatusInternalServerError, Body: map[string]any{"error": "internal_error"}, Internal: true}
}

// writeStoreError answers a /ui/api request whose store call failed. It
// reports whether the failure is the server's own, which the caller must log
// under its event name.
func writeStoreError(w http.ResponseWriter, r *http.Request, err error) (internal bool) {
	answer := storeAnswer(r, err)
	if answer.Retryable {
		w.Header().Set("Retry-After", "1")
	}
	writeBoardJSONStatus(w, answer.Status, answer.Body)
	return answer.Internal
}

// readFailed answers and logs a failed store read of a route that has no log
// event of its own.
func readFailed(w http.ResponseWriter, r *http.Request, err error) {
	if writeStoreError(w, r, err) {
		log.Printf("ui.read_failed path=%q err=%q", r.URL.Path, err)
	}
}

// decodeStrict reads one JSON value of at most limit bytes into v. An unknown
// field, trailing data or an oversized body is 400 invalid_request.
func decodeStrict(w http.ResponseWriter, r *http.Request, v any, limit int64) bool {
	r.Body = http.MaxBytesReader(w, r.Body, limit)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	if err := decoder.Decode(v); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_request")
		return false
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		writeJSONError(w, http.StatusBadRequest, "invalid_request")
		return false
	}
	return true
}
