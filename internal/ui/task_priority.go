package ui

import (
	"log"
	"net/http"
	"regexp"
	"strconv"

	"github.com/mgh3326/handoffkeep/internal/cfaccess"
)

var taskPriorityPathRE = regexp.MustCompile(`^/ui/api/tasks/([1-9][0-9]{0,14})/priority$`)

func (h *Handler) taskPriority(w http.ResponseWriter, r *http.Request, identity cfaccess.Identity) {
	outcome := writeOutcome{action: "task-priority", target: "-", eventID: "-", result: "invalid"}
	defer func() {
		h.audit(apiIdentity(identity), outcome.action, outcome.target, outcome.eventID, outcome.result)
	}()
	var input struct {
		Priority *int   `json:"priority"`
		Reason   string `json:"reason"`
		EventKey string `json:"event_key"`
	}
	if !h.decodeOperatorWrite(w, r, identity, &outcome, &input, &input.EventKey) {
		return
	}
	if input.Priority == nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	id, ok := pathTaskID(taskPriorityPathRE, r.URL.Path)
	if !ok {
		writeJSONError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	outcome.target = strconv.FormatInt(id, 10)
	// PG is the execution value. The YouTrack export is queued after the
	// write, so a YouTrack outage never blocks the priority change.
	result, err := h.store.SetTaskPriority(r.Context(), id, *input.Priority, apiIdentity(identity), input.Reason, input.EventKey)
	if err != nil {
		if writeStoreError(w, r, err) {
			log.Printf("ui.task_priority_failed err=%q", err)
			outcome.result = "error"
		}
		return
	}
	outcome.result = "ok"
	writeBoardJSON(w, result)
}
