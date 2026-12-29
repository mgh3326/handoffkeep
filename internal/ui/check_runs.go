package ui

import (
	"net/http"
	"net/url"
	"strconv"
	"strings"
	"time"

	"github.com/mgh3326/handoffkeep/internal/cfaccess"
	"github.com/mgh3326/handoffkeep/internal/store"
)

const checkRunListLimit = 20

type checkRunsResponse struct {
	AsOf     time.Time        `json:"as_of"`
	Projects []string         `json:"projects"`
	Project  string           `json:"project"`
	Runs     []store.CheckRun `json:"runs"`
}

type checkRunDetailResponse struct {
	AsOf time.Time      `json:"as_of"`
	Run  store.CheckRun `json:"run"`
}

func (h *Handler) checkRuns(w http.ResponseWriter, r *http.Request, identity cfaccess.Identity) {
	if identity.ServiceName != "" {
		writeJSONError(w, http.StatusForbidden, "forbidden")
		return
	}
	projects, err := h.store.ListCheckRunProjects(r.Context())
	if err != nil {
		readFailed(w, r, err)
		return
	}
	names := make([]string, len(projects))
	for i, project := range projects {
		names[i] = project.Name
	}
	project := r.URL.Query().Get("project")
	if project == "" && len(projects) > 0 {
		project = projects[0].Name
	}
	runs := []store.CheckRun{}
	if project != "" {
		known := false
		for _, name := range names {
			if name == project {
				known = true
				break
			}
		}
		if !known {
			writeJSONError(w, http.StatusNotFound, "not_found")
			return
		}
		runs, err = h.store.ListCheckRuns(r.Context(), project, 0, checkRunListLimit)
		if err != nil {
			readFailed(w, r, err)
			return
		}
	}
	writeBoardJSON(w, checkRunsResponse{AsOf: time.Now().UTC(), Projects: names, Project: project, Runs: runs})
}

func (h *Handler) checkRunDetail(w http.ResponseWriter, r *http.Request, identity cfaccess.Identity, raw string) {
	if identity.ServiceName != "" {
		writeJSONError(w, http.StatusForbidden, "forbidden")
		return
	}
	parts := strings.Split(raw, "/")
	if len(parts) != 2 || parts[0] == "" {
		writeJSONError(w, http.StatusNotFound, "not_found")
		return
	}
	project, err := url.PathUnescape(parts[0])
	if err != nil || project == "" {
		writeJSONError(w, http.StatusNotFound, "not_found")
		return
	}
	if !taskIDPattern.MatchString(parts[1]) {
		writeJSONError(w, http.StatusBadRequest, "invalid_context")
		return
	}
	number, err := strconv.ParseInt(parts[1], 10, 64)
	if err != nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_context")
		return
	}
	now := time.Now().UTC()
	runs, err := h.store.ListCheckRuns(r.Context(), project, number, 1)
	if err != nil {
		readFailed(w, r, err)
		return
	}
	writeBoardJSON(w, checkRunDetailResponse{AsOf: now, Run: runs[0]})
}
