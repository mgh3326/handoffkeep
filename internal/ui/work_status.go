package ui

import (
	"log"
	"net/http"
	"time"

	"github.com/mgh3326/handoffkeep/internal/cfaccess"
	"github.com/mgh3326/handoffkeep/internal/store"
)

// workStatusSummaryResponse is the view=summary document: the same
// generated_at and summary as the full work status, without the lists.
type workStatusSummaryResponse struct {
	GeneratedAt time.Time               `json:"generated_at"`
	Summary     store.WorkStatusSummary `json:"summary"`
}

// workStatus serves GET /ui/api/work-status: open task counts per project and state group,
// in-work and backlog lists, movement over today and the last 7 days, and deploy-waiting tasks.
// view=summary returns only generated_at and summary.
func (h *Handler) workStatus(w http.ResponseWriter, r *http.Request, identity cfaccess.Identity) {
	if identity.ServiceName != "" {
		writeJSONError(w, http.StatusForbidden, "forbidden")
		return
	}
	view := r.URL.Query().Get("view")
	if view != "" && view != "summary" {
		writeJSONError(w, http.StatusBadRequest, "invalid_context")
		return
	}
	now := time.Now().UTC()
	if h.ytTasks != nil {
		h.workStatusYouTrack(w, r, now, view)
		return
	}
	status, err := h.store.ReadWorkStatus(r.Context(), now)
	if err != nil {
		log.Printf("ui.work_status_error err=%q", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error")
		return
	}

	writeWorkStatus(w, status, view)
}

func writeWorkStatus(w http.ResponseWriter, status *store.WorkStatus, view string) {
	if view == "summary" {
		writeBoardJSON(w, workStatusSummaryResponse{GeneratedAt: status.GeneratedAt, Summary: status.Summary})
		return
	}
	writeBoardJSON(w, status)
}

// workStatusYouTrack builds the work status from YouTrack's task issues and
// YouTrack's state changes (state entry and close times) and hk's overlay
// (jobs, hosts, PRs, bundle parents, deploy records, queued spawns) for the
// tasks the page lists.
func (h *Handler) workStatusYouTrack(w http.ResponseWriter, r *http.Request, now time.Time, view string) {
	snap, err := h.ytTasks.snapshot(r.Context())
	if err != nil {
		youTrackReadFailed(w, r, err)
		return
	}
	listed := map[string]bool{}
	for _, state := range store.WorkStatusStates {
		listed[state] = true
	}
	ids := []int64{}
	for _, t := range snap.Tasks {
		if t.StateKnown && listed[t.State] {
			ids = append(ids, t.TaskID)
		}
	}
	hist, err := h.ytTasks.history(r.Context())
	if err != nil {
		youTrackReadFailed(w, r, err)
		return
	}
	overlay, err := h.store.ReadWorkStatusOverlay(r.Context(), ids)
	if err != nil {
		youTrackReadFailed(w, r, err)
		return
	}
	writeWorkStatus(w, youTrackWorkStatus(now, snap, hist, overlay), view)
}
