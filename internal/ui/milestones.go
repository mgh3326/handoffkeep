package ui

import (
	"net/http"
	"strconv"
	"time"

	"github.com/mgh3326/handoffkeep/internal/cfaccess"
	"github.com/mgh3326/handoffkeep/internal/store"
)

// milestoneTaskLimit caps the tasks one milestone detail answer carries; the
// answer says truncated when the milestone holds more.
const milestoneTaskLimit = 500

// milestonesResponse is GET /ui/api/milestones?project=<name>: the milestones of
// every project, or of one, in the store's order, with their task counts.
type milestonesResponse struct {
	AsOf       time.Time                `json:"as_of"`
	Milestones []store.MilestoneSummary `json:"milestones"`
}

// milestoneDetailResponse is GET /ui/api/milestones/{id}.
type milestoneDetailResponse struct {
	AsOf      time.Time              `json:"as_of"`
	Milestone store.MilestoneSummary `json:"milestone"`
	Tasks     []milestoneTaskView    `json:"tasks"`
	Truncated bool                   `json:"truncated"`
}

// milestoneTaskView is one task of a milestone detail. BlockedBy lists the ids
// of its open blockers; it is an empty array when nothing blocks the task.
type milestoneTaskView struct {
	ID               int64     `json:"id"`
	Title            string    `json:"title"`
	TitleKO          string    `json:"title_ko,omitempty"`
	TitleKOStale     bool      `json:"title_ko_stale,omitempty"`
	State            string    `json:"state"`
	AwaitingDecision bool      `json:"awaiting_decision"`
	Stalled          bool      `json:"stalled"`
	UpdatedAt        time.Time `json:"updated_at"`
	BlockedBy        []int64   `json:"blocked_by"`
}

// milestones serves GET /ui/api/milestones. Read-only; service identities are
// refused as the waits route refuses them.
func (h *Handler) milestones(w http.ResponseWriter, r *http.Request, identity cfaccess.Identity) {
	if identity.ServiceName != "" {
		writeJSONError(w, http.StatusForbidden, "forbidden")
		return
	}
	list, err := h.store.ListMilestones(r.Context(), r.URL.Query().Get("project"))
	if err != nil {
		readFailed(w, r, err)
		return
	}
	writeBoardJSON(w, milestonesResponse{AsOf: time.Now().UTC(), Milestones: list})
}

// milestoneDetail serves GET /ui/api/milestones/{id}. raw is the path's id
// segment: anything but a positive id is a 400, an unknown id a 404 with the
// store's code.
func (h *Handler) milestoneDetail(w http.ResponseWriter, r *http.Request, identity cfaccess.Identity, raw string) {
	if identity.ServiceName != "" {
		writeJSONError(w, http.StatusForbidden, "forbidden")
		return
	}
	if !taskIDPattern.MatchString(raw) {
		writeJSONError(w, http.StatusBadRequest, "invalid_context")
		return
	}
	id, err := strconv.ParseInt(raw, 10, 64)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_context")
		return
	}
	now := time.Now().UTC()
	detail, err := h.store.MilestoneWithTasks(r.Context(), id, milestoneTaskLimit, now)
	if err != nil {
		readFailed(w, r, err)
		return
	}
	sources := make([]store.TranslationSource, 0, len(detail.Tasks))
	for _, x := range detail.Tasks {
		sources = append(sources, store.TranslationSource{EntityID: strconv.FormatInt(x.ID, 10), Field: "title", Original: x.Title})
	}
	translations, err := h.store.ListTranslations(r.Context(), "task", sources)
	if err != nil {
		readFailed(w, r, err)
		return
	}
	byID := make(map[string]store.Translation, len(translations))
	for _, tr := range translations {
		byID[tr.EntityID] = tr
	}
	tasks := make([]milestoneTaskView, 0, len(detail.Tasks))
	for _, x := range detail.Tasks {
		view := milestoneTaskView{
			ID:               x.ID,
			Title:            x.Title,
			State:            x.State,
			AwaitingDecision: x.AwaitingDecision,
			Stalled:          x.Stalled,
			UpdatedAt:        x.UpdatedAt,
			BlockedBy:        x.BlockedBy,
		}
		if tr, ok := byID[strconv.FormatInt(x.ID, 10)]; ok {
			view.TitleKO, view.TitleKOStale = tr.Text, tr.Stale
		}
		tasks = append(tasks, view)
	}
	writeBoardJSON(w, milestoneDetailResponse{AsOf: now, Milestone: detail.Milestone, Tasks: tasks, Truncated: detail.Truncated})
}
