package api

import (
	"context"
	"net/http"

	"github.com/mgh3326/handoffkeep/internal/store"
)

// bodyArchiveLinks bounds one batch: store.ArchiveLinksLimit links, each with
// a location of up to 2048 bytes.
const bodyArchiveLinks = 2 << 20

// ArchiveLinkStore keeps the Drive file ids of archived attachments.
type ArchiveLinkStore interface {
	ListAttachmentsMissingArchiveLink(ctx context.Context, after string, limit int) ([]store.ArchivedLocation, error)
	RecordAttachmentArchiveLinks(ctx context.Context, links []store.ArchiveLink) (store.ArchiveLinksResult, error)
}

func (s Service) archiveLinks() ArchiveLinkStore {
	if s.ArchiveLinks != nil {
		return s.ArchiveLinks
	}
	return s.Store
}

// attachmentArchiveLinks pages the archived attachments with no Drive file id,
// in sha order. missing=1 is the one list the route answers.
func (s Server) attachmentArchiveLinks(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.auth(w, r); !ok {
		return
	}
	after := r.URL.Query().Get("after")
	if r.URL.Query().Get("missing") != "1" || (after != "" && !store.ValidSHA256(after)) {
		writeError(w, http.StatusBadRequest, "invalid_context")
		return
	}
	n, e := queryLimit(r, store.ArchiveLinksLimit, store.ArchiveLinksLimit)
	if e != nil {
		appErr(w, r, e)
		return
	}
	xs, e := s.Service.archiveLinks().ListAttachmentsMissingArchiveLink(r.Context(), after, n)
	if e != nil {
		appErr(w, r, e)
		return
	}
	jsonOut(w, http.StatusOK, map[string]any{"attachments": xs})
}

// attachmentArchiveLinksRecord records a batch of Drive file ids and answers
// what each came to; a refused item does not stop the others.
func (s Server) attachmentArchiveLinksRecord(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.auth(w, r); !ok {
		return
	}
	defer r.Body.Close()
	var in struct {
		Links []store.ArchiveLink `json:"links"`
	}
	if err := decode(r, &in, bodyArchiveLinks); err != nil {
		appErr(w, r, err)
		return
	}
	if len(in.Links) == 0 || len(in.Links) > store.ArchiveLinksLimit {
		writeError(w, http.StatusBadRequest, "invalid_context")
		return
	}
	out, e := s.Service.archiveLinks().RecordAttachmentArchiveLinks(r.Context(), in.Links)
	if e != nil {
		appErr(w, r, e)
		return
	}
	jsonOut(w, http.StatusOK, out)
}
