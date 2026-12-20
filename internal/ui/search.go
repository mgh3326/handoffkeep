package ui

import (
	"context"
	"log"
	"net/http"
	"strconv"

	"github.com/mgh3326/handoffkeep/internal/cfaccess"
	"github.com/mgh3326/handoffkeep/internal/store"
)

const (
	searchDefaultLimit = 20
	searchMaxLimit     = 50
)

// searchResponse is the console's global search answer. Truncated and Partial
// are page-level flags so the dialog can say more results exist or a source
// timed out even when the page itself is empty.
type searchResponse struct {
	Results   []store.SearchResult `json:"results"`
	Truncated bool                 `json:"truncated"`
	Partial   bool                 `json:"partial"`
}

// search serves GET /ui/api/search: the console's global task and document
// search over Store.Search. scope is all (default), tasks or docs; ctx is
// refused because the console has no ctx view. q and limit go through the
// store's own CheckSearch refusal; session is always empty so the whole fleet
// is searched, not one lane.
func (h *Handler) search(w http.ResponseWriter, r *http.Request, identity cfaccess.Identity) {
	if identity.ServiceName != "" {
		writeJSONError(w, http.StatusForbidden, "forbidden")
		return
	}
	query := r.URL.Query()
	q := query.Get("q")
	scope := query.Get("scope")
	if scope == "" {
		scope = "all"
	}
	if scope != "all" && scope != "tasks" && scope != "docs" {
		writeJSONError(w, http.StatusBadRequest, "invalid_context")
		return
	}
	if err := store.CheckSearch(q, scope, ""); err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_context")
		return
	}
	limit := searchDefaultLimit
	if raw := query.Get("limit"); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > searchMaxLimit {
			writeJSONError(w, http.StatusBadRequest, "invalid_context")
			return
		}
		limit = parsed
	}
	rows, err := h.searchRows(r.Context(), q, scope, limit)
	if err != nil {
		log.Printf("ui.search_error err=%q", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	writeBoardJSON(w, searchResponseFor(rows))
}

// searchRows runs Store.Search for one scope. Store.Search's all scope on the
// database backend returns documents only (TestSearchTasksLaneFilterAndOtherScopes
// holds that contract), so the console's all scope searches tasks and documents,
// interleaves them so neither scope starves the other, and applies the page
// limit once to the merged page.
func (h *Handler) searchRows(ctx context.Context, q, scope string, limit int) ([]store.SearchResult, error) {
	if scope != "all" {
		return h.store.Search(ctx, q, scope, "", limit)
	}
	tasks, err := h.store.Search(ctx, q, "tasks", "", limit)
	if err != nil {
		return nil, err
	}
	docs, err := h.store.Search(ctx, q, "docs", "", limit)
	if err != nil {
		return nil, err
	}
	rows := make([]store.SearchResult, 0, len(tasks)+len(docs))
	for i := 0; i < len(tasks) || i < len(docs); i++ {
		if i < len(tasks) {
			rows = append(rows, tasks[i])
		}
		if i < len(docs) {
			rows = append(rows, docs[i])
		}
	}
	if len(rows) > limit {
		rows = rows[:limit]
		for i := range rows {
			rows[i].Truncated = true
		}
	}
	return rows, nil
}

// searchResponseFor derives the page flags from the rows: any row marked
// truncated or partial/timed-out sets its flag. An empty page keeps a JSON
// array, never null.
func searchResponseFor(rows []store.SearchResult) searchResponse {
	response := searchResponse{Results: rows}
	if response.Results == nil {
		response.Results = []store.SearchResult{}
	}
	for _, row := range rows {
		if row.Truncated {
			response.Truncated = true
		}
		if row.Partial || row.TimedOut {
			response.Partial = true
		}
	}
	return response
}
