package api

import (
	"net/http"
	"time"

	"github.com/mgh3326/handoffkeep/internal/store"
)

// The /v1 routes of the web build register (hk 12134). No answer here carries
// an address: store.WebBuild never writes it.

func (s Server) webBuildsAdd(w http.ResponseWriter, r *http.Request) {
	by, ok := s.auth(w, r)
	if !ok {
		return
	}
	var input store.WebBuildInput
	if err := decode(r, &input, bodySmall); err != nil {
		appErr(w, r, err)
		return
	}
	result, err := s.Service.Store.AddWebBuild(r.Context(), input, by, time.Now().UTC())
	if err != nil {
		appErr(w, r, err)
		return
	}
	jsonOut(w, http.StatusOK, result)
}

func (s Server) webBuildsList(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.auth(w, r); !ok {
		return
	}
	q := r.URL.Query()
	limit, err := queryLimit(r, 50, 100)
	if err != nil {
		writeError(w, http.StatusBadRequest, "invalid_context")
		return
	}
	after, err := queryCursor(r, "after")
	latest := q.Get("latest")
	if err != nil || latest != "" && latest != "0" && latest != "1" {
		writeError(w, http.StatusBadRequest, "invalid_context")
		return
	}
	page, err := s.Service.Store.ListWebBuilds(r.Context(), store.WebBuildFilter{
		Game: q.Get("game"), State: q.Get("state"), Latest: latest == "1", Limit: limit, After: after,
	}, time.Now().UTC())
	if err != nil {
		appErr(w, r, err)
		return
	}
	jsonOut(w, http.StatusOK, page)
}

// webBuildID authenticates a route that names one build and reads its id.
func (s Server) webBuildID(w http.ResponseWriter, r *http.Request) (string, int64, bool) {
	by, ok := s.auth(w, r)
	if !ok {
		return "", 0, false
	}
	id, err := pathID(r, "id")
	if err != nil || id < 1 {
		writeError(w, http.StatusBadRequest, "invalid_context")
		return "", 0, false
	}
	return by, id, true
}

func (s Server) webBuildGet(w http.ResponseWriter, r *http.Request) {
	_, id, ok := s.webBuildID(w, r)
	if !ok {
		return
	}
	build, err := s.Service.Store.GetWebBuild(r.Context(), id, time.Now().UTC())
	if err != nil {
		appErr(w, r, err)
		return
	}
	jsonOut(w, http.StatusOK, build)
}

func (s Server) webBuildState(w http.ResponseWriter, r *http.Request) {
	by, id, ok := s.webBuildID(w, r)
	if !ok {
		return
	}
	var input struct {
		State string `json:"state"`
	}
	if err := decode(r, &input, bodyTiny); err != nil {
		appErr(w, r, err)
		return
	}
	build, err := s.Service.Store.SetWebBuildState(r.Context(), id, input.State, by, time.Now().UTC())
	if err != nil {
		appErr(w, r, err)
		return
	}
	jsonOut(w, http.StatusOK, build)
}

func (s Server) webBuildAddress(w http.ResponseWriter, r *http.Request) {
	by, id, ok := s.webBuildID(w, r)
	if !ok {
		return
	}
	var input store.WebBuildRenewal
	if err := decode(r, &input, bodySmall); err != nil {
		appErr(w, r, err)
		return
	}
	build, err := s.Service.Store.RenewWebBuild(r.Context(), id, input, by, time.Now().UTC())
	if err != nil {
		appErr(w, r, err)
		return
	}
	jsonOut(w, http.StatusOK, build)
}
