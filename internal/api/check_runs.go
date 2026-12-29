package api

import (
	"net/http"
	"strconv"

	"github.com/mgh3326/handoffkeep/internal/store"
)

func (s Server) checkRuns(w http.ResponseWriter, r *http.Request) {
	by, ok := s.auth(w, r)
	if !ok {
		return
	}
	q := r.URL.Query()
	project := q.Get("project")
	var number int64
	if r.PathValue("number") != "" {
		var err error
		number, err = pathID(r, "number")
		if err != nil || number < 1 {
			writeError(w, http.StatusBadRequest, "invalid_context")
			return
		}
	}
	if r.Method == http.MethodGet || r.Method == http.MethodHead {
		limit, err := queryLimit(r, 20, 100)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid_context")
			return
		}
		runs, err := s.Service.Store.ListCheckRuns(r.Context(), project, number, limit)
		if err != nil {
			appErr(w, r, err)
			return
		}
		if number > 0 {
			jsonOut(w, http.StatusOK, runs[0])
			return
		}
		jsonOut(w, http.StatusOK, map[string]any{"runs": runs})
		return
	}
	var input store.CheckRunFile
	if err := decode(r, &input, store.DocumentWireMaxBytes); err != nil {
		appErr(w, r, err)
		return
	}
	in := store.CheckRunInput(input)
	var result store.CheckRunResult
	var err error
	if r.Method == http.MethodPut {
		result, err = s.Service.Store.ReplaceCheckRun(r.Context(), project, number, in, by)
	} else if r.Method == http.MethodPost {
		var first *int64
		if q.Has("number") {
			n, e := strconv.ParseInt(q.Get("number"), 10, 64)
			if e != nil {
				writeError(w, http.StatusBadRequest, "invalid_context")
				return
			}
			first = &n
		}
		result, err = s.Service.Store.AddCheckRun(r.Context(), project, first, in, by)
	}
	if err != nil {
		appErr(w, r, err)
		return
	}
	jsonOut(w, http.StatusOK, result)
}

func (s Server) checkRunDue(w http.ResponseWriter, r *http.Request) {
	by, ok := s.auth(w, r)
	if !ok {
		return
	}
	project := r.URL.Query().Get("project")
	var out store.CheckRunDue
	var err error
	if r.Method == http.MethodPut {
		var rule store.CheckRunRule
		if err = decode(r, &rule, bodySmall); err == nil {
			out, err = s.Service.Store.SetCheckRunDue(r.Context(), project, rule, by)
		}
	} else {
		out, err = s.Service.Store.GetCheckRunDue(r.Context(), project)
	}
	if err != nil {
		appErr(w, r, err)
		return
	}
	jsonOut(w, http.StatusOK, out)
}
