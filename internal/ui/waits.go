package ui

import (
	"log"
	"net/http"
	"time"

	"github.com/mgh3326/handoffkeep/internal/cfaccess"
)

// waits serves GET /ui/api/waits?section=<key>: the waits sections and the
// ordinary backlog at the read time (hk 5128). It is read-only; the page has no
// action that writes a wait or answers a decision.
func (h *Handler) waits(w http.ResponseWriter, r *http.Request, identity cfaccess.Identity) {
	if identity.ServiceName != "" {
		writeJSONError(w, http.StatusForbidden, "forbidden")
		return
	}
	view, err := h.store.ListWaits(r.Context(), time.Now().UTC(), r.URL.Query().Get("section"))
	if err != nil {
		if writeStoreError(w, r, err) {
			log.Printf("ui.waits_error err=%q", err)
		}
		return
	}
	writeBoardJSON(w, view)
}
