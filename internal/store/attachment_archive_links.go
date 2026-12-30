package store

import (
	"context"
	"errors"
	"regexp"
	"strings"
	"time"
)

// The Drive link of an archived attachment (hk 11935). hk keeps the Drive file
// id of the archived copy beside its archive record, never a URL.

var archiveFileIDRE = regexp.MustCompile(`^[A-Za-z0-9_-]{20,100}$`)

// ValidArchiveFileID reports whether id is a Google Drive file id. Drive for
// desktop gives a file that is not uploaded yet a placeholder that starts with
// "local"; that is not an id.
func ValidArchiveFileID(id string) bool {
	return archiveFileIDRE.MatchString(id) && !strings.HasPrefix(id, "local")
}

// ArchiveDriveURL is the page where Google Drive shows the file id names, or ""
// when id is not a file id.
func ArchiveDriveURL(id string) string {
	if !ValidArchiveFileID(id) {
		return ""
	}
	return "https://drive.google.com/file/d/" + id + "/view"
}

// setArchiveURL fills ArchiveURL from the row's Drive file id. The caller has
// already scanned ArchivedAt: a row that is not archived has no link, whatever
// the column holds, because the previous release's restore leaves the id.
func (x *Attachment) setArchiveURL(fileID string) {
	x.ArchiveURL = ""
	if x.ArchivedAt != nil {
		x.ArchiveURL = ArchiveDriveURL(fileID)
	}
}

// ArchiveLinksLimit caps one page of rows without an id and one batch of links.
const ArchiveLinksLimit = 500

// The reasons one link is refused.
const (
	ArchiveLinkNotFound         = "not_found"
	ArchiveLinkNotArchived      = "not_archived"
	ArchiveLinkLocationMismatch = "location_mismatch"
	ArchiveLinkInvalidFileID    = "invalid_file_id"
)

// ArchivedLocation is one archived attachment and where its copy is, relative
// to the archive root.
type ArchivedLocation struct {
	SHA256   string `json:"sha256"`
	Location string `json:"location"`
}

// ArchiveLink names the Drive file id of the copy at Location.
type ArchiveLink struct {
	SHA256   string `json:"sha256"`
	Location string `json:"location"`
	FileID   string `json:"file_id"`
}

// ArchiveLinkRefusal is one link that was not recorded.
type ArchiveLinkRefusal struct {
	SHA256 string `json:"sha256"`
	Reason string `json:"reason"`
}

// ArchiveLinksResult counts one batch of links.
type ArchiveLinksResult struct {
	Recorded  int                  `json:"recorded"`
	Unchanged int                  `json:"unchanged"`
	Refused   []ArchiveLinkRefusal `json:"refused"`
}

// ListAttachmentsMissingArchiveLink pages the archived attachments that have no
// Drive file id, in sha order. after is the last sha of the previous page, ""
// for the first.
func (s *Store) ListAttachmentsMissingArchiveLink(ctx context.Context, after string, limit int) ([]ArchivedLocation, error) {
	if after != "" && !ValidSHA256(after) {
		return nil, errors.New("invalid attachment archive cursor")
	}
	if limit < 1 || limit > ArchiveLinksLimit {
		limit = ArchiveLinksLimit
	}
	rows, err := s.db().Query(ctx, s.q(
		`SELECT sha256,archive_location FROM attachments WHERE archived_at IS NOT NULL AND archive_file_id IS NULL AND sha256>$1 ORDER BY sha256 LIMIT $2`,
		`SELECT sha256,archive_location FROM attachments WHERE archived_at IS NOT NULL AND archive_file_id IS NULL AND sha256>? ORDER BY sha256 LIMIT ?`),
		after, limit)
	if err != nil {
		return nil, err
	}
	defer rows.Close()
	out := []ArchivedLocation{}
	for rows.Next() {
		var x ArchivedLocation
		if err := rows.Scan(&x.SHA256, &x.Location); err != nil {
			return nil, err
		}
		out = append(out, x)
	}
	return out, rows.Err()
}

// RecordAttachmentArchiveLinks records the Drive file ids of archived copies.
// Each link is its own transaction, so a refused one does not stop the others.
// A link is accepted only while the row is archived at the location the link
// names: an id belongs to one archive record.
func (s *Store) RecordAttachmentArchiveLinks(ctx context.Context, links []ArchiveLink) (ArchiveLinksResult, error) {
	out := ArchiveLinksResult{Refused: []ArchiveLinkRefusal{}}
	if len(links) == 0 || len(links) > ArchiveLinksLimit {
		return out, errors.New("invalid attachment archive links")
	}
	for _, link := range links {
		var reason string
		var changed bool
		err := s.retryTx(ctx, func() error {
			var err error
			changed, reason, err = s.recordArchiveLinkOnce(ctx, link)
			return err
		})
		if err != nil {
			return out, err
		}
		switch {
		case reason != "":
			out.Refused = append(out.Refused, ArchiveLinkRefusal{SHA256: link.SHA256, Reason: reason})
		case changed:
			out.Recorded++
		default:
			out.Unchanged++
		}
	}
	return out, nil
}

// recordArchiveLinkOnce is one attempt at one link. reason is "" unless the
// link is refused; changed is false when the row already holds this id.
func (s *Store) recordArchiveLinkOnce(ctx context.Context, link ArchiveLink) (changed bool, reason string, err error) {
	if !ValidArchiveFileID(link.FileID) {
		return false, ArchiveLinkInvalidFileID, nil
	}
	if !ValidSHA256(link.SHA256) {
		return false, ArchiveLinkNotFound, nil
	}
	tx, release, err := s.begin(ctx)
	if err != nil {
		return false, "", err
	}
	defer release()
	defer tx.Rollback(ctx)
	var archivedAt *time.Time
	var location, fileID string
	err = tx.QueryRow(ctx, s.q(`SELECT archived_at,archive_location,COALESCE(archive_file_id,'') FROM attachments WHERE sha256=$1 FOR UPDATE`, `SELECT archived_at,archive_location,COALESCE(archive_file_id,'') FROM attachments WHERE sha256=? FOR UPDATE`), link.SHA256).Scan(&archivedAt, &location, &fileID)
	switch {
	case errors.Is(err, ErrNoRows):
		return false, ArchiveLinkNotFound, nil
	case err != nil:
		return false, "", err
	case archivedAt == nil:
		return false, ArchiveLinkNotArchived, nil
	case location != link.Location:
		return false, ArchiveLinkLocationMismatch, nil
	case fileID == link.FileID:
		return false, "", nil
	}
	query, args := `UPDATE attachments SET archive_file_id=$2 WHERE sha256=$1`, []any{link.SHA256, link.FileID}
	if s.dialect == mysqlDialect {
		query, args = `UPDATE attachments SET archive_file_id=? WHERE sha256=?`, []any{link.FileID, link.SHA256}
	}
	if _, err := tx.Exec(ctx, query, args...); err != nil {
		return false, "", err
	}
	if err := tx.Commit(ctx); err != nil {
		return false, "", err
	}
	return true, "", nil
}
