package ui

import (
	"log"
	"net/http"
	"net/url"
	"strconv"
	"time"

	"github.com/mgh3326/handoffkeep/internal/cfaccess"
	"github.com/mgh3326/handoffkeep/internal/store"
)

const (
	workStatusBacklogDefaultLimit = 50
	workStatusBacklogMaxLimit     = 200
)

// workStatusSummaryResponse is the view=summary document: the same
// generated_at and summary as the full work status, without the lists.
type workStatusSummaryResponse struct {
	GeneratedAt time.Time               `json:"generated_at"`
	Summary     store.WorkStatusSummary `json:"summary"`
}

// workStatusStatusResponse is the view=status document: the full work status
// without the backlog rows, plus the unfiltered backlog count for the console's
// project select. The rows load in pages from /ui/api/work-status/backlog.
type workStatusStatusResponse struct {
	store.WorkStatus
	BacklogTotal int `json:"backlog_total"`
}

// workStatusBacklogResponse is one page of the backlog list in the full
// document's order; next_offset is nil when no rows follow.
type workStatusBacklogResponse struct {
	GeneratedAt time.Time                     `json:"generated_at"`
	Total       int                           `json:"total"`
	Offset      int                           `json:"offset"`
	Tasks       []store.WorkStatusBacklogTask `json:"tasks"`
	NextOffset  *int                          `json:"next_offset"`
}

// workStatus serves GET /ui/api/work-status: open task counts per project and state group,
// in-work and backlog lists, movement over today and the last 7 days, and deploy-waiting tasks.
// view=summary returns only generated_at and summary; view=status leaves backlog empty and
// adds backlog_total.
func (h *Handler) workStatus(w http.ResponseWriter, r *http.Request, identity cfaccess.Identity) {
	if identity.ServiceName != "" {
		writeJSONError(w, http.StatusForbidden, "forbidden")
		return
	}
	view := r.URL.Query().Get("view")
	if view != "" && view != "summary" && view != "status" {
		writeJSONError(w, http.StatusBadRequest, "invalid_context")
		return
	}
	now := time.Now().UTC()
	status, ok := h.readWorkStatus(w, r, now)
	if !ok {
		return
	}
	writeWorkStatus(w, status, view)
}

// workStatusBacklog serves GET /ui/api/work-status/backlog: the backlog list
// filtered by project or unassigned and sliced by offset/limit.
func (h *Handler) workStatusBacklog(w http.ResponseWriter, r *http.Request, identity cfaccess.Identity) {
	if identity.ServiceName != "" {
		writeJSONError(w, http.StatusForbidden, "forbidden")
		return
	}
	project, unassigned, offset, limit, ok := parseWorkStatusBacklogQuery(r.URL.Query())
	if !ok {
		writeJSONError(w, http.StatusBadRequest, "invalid_context")
		return
	}
	now := time.Now().UTC()
	status, ok := h.readWorkStatus(w, r, now)
	if !ok {
		return
	}
	writeBoardJSON(w, workStatusBacklogPage(status, project, unassigned, offset, limit))
}

// parseWorkStatusBacklogQuery validates the backlog page query: empty project
// is all, unassigned=true is tasks without a project, any other non-empty
// project is a board name (including "_none"); offset is a non-negative
// integer and limit is 1..200. unassigned may only be "true" and cannot be
// combined with project.
func parseWorkStatusBacklogQuery(q url.Values) (project string, unassigned bool, offset, limit int, ok bool) {
	project = q.Get("project")
	for _, value := range q["project"] {
		if value != "" && !boardNameRE.MatchString(value) {
			return "", false, 0, 0, false
		}
	}
	if values, present := q["unassigned"]; present {
		if len(values) != 1 || values[0] != "true" {
			return "", false, 0, 0, false
		}
		unassigned = true
	}
	if unassigned {
		for _, value := range q["project"] {
			if value != "" {
				return "", false, 0, 0, false
			}
		}
	}
	if raw := q.Get("offset"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 0 {
			return "", false, 0, 0, false
		}
		offset = parsed
	}
	limit = workStatusBacklogDefaultLimit
	if raw := q.Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > workStatusBacklogMaxLimit {
			return "", false, 0, 0, false
		}
		limit = parsed
	}
	return project, unassigned, offset, limit, true
}

// workStatusBacklogPage filters the document's backlog in its existing order
// and slices the requested page.
func workStatusBacklogPage(status *store.WorkStatus, project string, unassigned bool, offset, limit int) workStatusBacklogResponse {
	filtered := make([]store.WorkStatusBacklogTask, 0, len(status.Backlog))
	for _, task := range status.Backlog {
		switch {
		case unassigned:
			if task.Project == nil || *task.Project == "" {
				filtered = append(filtered, task)
			}
		case project == "":
			filtered = append(filtered, task)
		default:
			if task.Project != nil && *task.Project == project {
				filtered = append(filtered, task)
			}
		}
	}
	total := len(filtered)
	tasks := []store.WorkStatusBacklogTask{}
	var nextOffset *int
	if offset < total {
		end := offset + limit
		if end > total {
			end = total
		}
		tasks = filtered[offset:end]
		if end < total {
			next := end
			nextOffset = &next
		}
	}
	return workStatusBacklogResponse{
		GeneratedAt: status.GeneratedAt,
		Total:       total,
		Offset:      offset,
		Tasks:       tasks,
		NextOffset:  nextOffset,
	}
}

// readWorkStatus builds the work status document from the configured source
// (hk or YouTrack) and writes the failure response when it cannot.
func (h *Handler) readWorkStatus(w http.ResponseWriter, r *http.Request, now time.Time) (*store.WorkStatus, bool) {
	if h.ytTasks != nil {
		status, err := h.workStatusYouTrack(r, now)
		if err != nil {
			youTrackReadFailed(w, r, err)
			return nil, false
		}
		return status, true
	}
	status, err := h.store.ReadWorkStatus(r.Context(), now)
	if err != nil {
		log.Printf("ui.work_status_error err=%q", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error")
		return nil, false
	}
	return status, true
}

func writeWorkStatus(w http.ResponseWriter, status *store.WorkStatus, view string) {
	switch view {
	case "summary":
		writeBoardJSON(w, workStatusSummaryResponse{GeneratedAt: status.GeneratedAt, Summary: status.Summary})
	case "status":
		page := *status
		page.Backlog = []store.WorkStatusBacklogTask{}
		writeBoardJSON(w, workStatusStatusResponse{WorkStatus: page, BacklogTotal: len(status.Backlog)})
	default:
		writeBoardJSON(w, status)
	}
}

// workStatusYouTrack builds the work status from YouTrack's task issues and
// YouTrack's state changes (state entry and close times) and hk's overlay
// (jobs, hosts, PRs, bundle parents, deploy records, queued spawns) for the
// tasks the page lists.
func (h *Handler) workStatusYouTrack(r *http.Request, now time.Time) (*store.WorkStatus, error) {
	snap, err := h.ytTasks.snapshot(r.Context())
	if err != nil {
		return nil, err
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
		return nil, err
	}
	overlay, err := h.store.ReadWorkStatusOverlay(r.Context(), ids)
	if err != nil {
		return nil, err
	}
	return youTrackWorkStatus(now, snap, hist, overlay), nil
}
