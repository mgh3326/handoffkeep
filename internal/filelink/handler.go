package filelink

import (
	"context"
	"encoding/json"
	"errors"
	"log"
	"net/http"
	"strconv"

	"github.com/mgh3326/handoffkeep/internal/attachments"
	"github.com/mgh3326/handoffkeep/internal/store"
)

// Backend is the attachment surface the link route needs. HEAD reads only the
// row; GET reads the row again through the signing call before redirecting.
type Backend interface {
	Attachment(context.Context, string) (store.Attachment, error)
	PresignDownload(context.Context, string, string) (string, error)
}

// Handler serves /f/{token} without a credential. The token itself is the
// credential, so it is never written to a log, body or telemetry value.
func (l *Links) Handler(backend Backend) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		l.serve(w, r, backend)
	})
}

func (l *Links) serve(w http.ResponseWriter, r *http.Request, backend Backend) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Referrer-Policy", "no-referrer")
	w.Header().Set("X-Robots-Tag", "noindex")

	outcome := "internal_error"
	shaLog := ""
	defer func() {
		log.Printf("file_link.read method=%s outcome=%s sha256=%s", r.Method, outcome, shaLog)
	}()

	if r.Method != http.MethodGet && r.Method != http.MethodHead {
		outcome = "method_not_allowed"
		writeLinkJSON(w, http.StatusMethodNotAllowed, map[string]any{"error": "method_not_allowed"})
		return
	}

	sha, result := l.Lookup(r.PathValue("token"))
	if result == LookupChanged {
		outcome = "changed"
		writeLinkJSON(w, http.StatusNotFound, map[string]any{
			"error":   "file_link_changed",
			"message": "Copy the link again exactly.",
		})
		return
	}
	if result == LookupExpired {
		outcome = "expired"
		writeLinkJSON(w, http.StatusNotFound, map[string]any{
			"error":   "file_link_expired",
			"message": "Call attachment_get_url again.",
		})
		return
	}
	shaLog = shortSHA(sha)
	if backend == nil {
		writeLinkJSON(w, http.StatusInternalServerError, map[string]any{"error": "internal_error"})
		return
	}

	attachment, err := backend.Attachment(r.Context(), sha)
	if err != nil {
		outcome = writeAttachmentFailure(w, err)
		return
	}

	if r.Method == http.MethodHead {
		w.Header().Set("Content-Type", attachment.MIME)
		w.Header().Set("Content-Length", strconv.FormatInt(attachment.SizeBytes, 10))
		w.WriteHeader(http.StatusOK)
		outcome = "head"
		return
	}

	disposition := attachments.FormatDisposition("attachment", attachment.OriginalName)
	location, err := backend.PresignDownload(r.Context(), sha, disposition)
	if err != nil {
		outcome = writeAttachmentFailure(w, err)
		return
	}
	// Write the redirect explicitly: net/http's Redirect helper would also put
	// the signed URL in a small HTML body, and this route never needs that copy.
	w.Header().Set("Location", location)
	w.WriteHeader(http.StatusFound)
	outcome = "redirect"
}

// writeAttachmentFailure answers the public states in the vocabulary /v1
// uses. Internal errors stay one fixed code: the wrapped object-store error
// may name configuration or a URL and is never echoed.
func writeAttachmentFailure(w http.ResponseWriter, err error) string {
	if errors.Is(err, store.ErrAttachmentNotFound) {
		writeLinkJSON(w, http.StatusNotFound, map[string]any{"error": "not_found"})
		return "not_found"
	}
	var archived *attachments.ArchivedError
	if errors.As(err, &archived) {
		body := map[string]any{"error": "attachment_archived", "sha256": archived.SHA256, "location": archived.Location}
		if archived.DriveURL != "" {
			body["drive_url"] = archived.DriveURL
		}
		writeLinkJSON(w, http.StatusGone, body)
		return "archived"
	}
	if errors.Is(err, attachments.ErrDisabled) {
		writeLinkJSON(w, http.StatusServiceUnavailable, map[string]any{"error": "attachments_disabled"})
		return "attachments_disabled"
	}
	if errors.Is(err, attachments.ErrObjectStore) {
		writeLinkJSON(w, http.StatusBadGateway, map[string]any{"error": "attachment_object_store_unavailable"})
		return "object_store_unavailable"
	}
	writeLinkJSON(w, http.StatusInternalServerError, map[string]any{"error": "internal_error"})
	return "internal_error"
}

func writeLinkJSON(w http.ResponseWriter, status int, body map[string]any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	_ = json.NewEncoder(w).Encode(body)
}

func shortSHA(sha string) string {
	if len(sha) > 12 {
		return sha[:12]
	}
	return sha
}
