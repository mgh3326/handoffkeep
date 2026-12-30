package attachmentarchive

import (
	"context"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"os"
	"path"
	"path/filepath"
	"strings"
	"syscall"

	"github.com/mgh3326/handoffkeep/client"
	"github.com/mgh3326/handoffkeep/internal/store"
)

// DriveIDAttribute is the extended attribute in which Drive for desktop keeps
// a file's Drive id. Reading it does not open the file, so nothing is
// downloaded (hk 11935).
const DriveIDAttribute = "com.google.drivefs.item-id#S"

// linkPageSize is the most rows one list call asks for and one record call
// sends.
const linkPageSize = store.ArchiveLinksLimit

// LinkLocationRefused is the refusal of a location this command will not
// follow: not a clean path inside the root, or one that goes through a symlink.
const LinkLocationRefused = "location_refused"

var (
	// ErrNoAttribute means the file does not have the attribute.
	ErrNoAttribute = errors.New("no such extended attribute")
	// ErrAttributesUnsupported means this system, or the filesystem under the
	// root, cannot read the attribute at all.
	ErrAttributesUnsupported = errors.New("this system cannot read the Drive file id attribute; run on the Mac where Drive for desktop mounts the archive root")
)

// AttributeReader reads one extended attribute of the file at name without
// opening it. A missing file is fs.ErrNotExist, a missing attribute
// ErrNoAttribute.
type AttributeReader interface {
	ReadAttribute(name, attribute string) (string, error)
}

// LinksAPI is the hk calls one drive-links run makes. *client.Client
// implements it.
type LinksAPI interface {
	ArchiveLinksMissing(ctx context.Context, after string, limit int) ([]client.ArchivedLocation, error)
	RecordArchiveLinks(ctx context.Context, links []client.ArchiveLink) (client.ArchiveLinksResult, error)
}

// LinksOptions is one drive-links run's inputs.
type LinksOptions struct {
	// Root is the Drive mount that holds MarkerFile.
	Root string
	// Apply records the ids. False is a dry run.
	Apply bool
	// Limit is the most rows to look at; 0 means every row without an id.
	Limit int
}

// LinksSummary is one drive-links run's JSON answer. Missing counts the rows
// looked at, Found those whose file has a usable id.
type LinksSummary struct {
	DryRun    bool                        `json:"dry_run"`
	Missing   int                         `json:"missing"`
	Found     int                         `json:"found"`
	Recorded  int                         `json:"recorded"`
	Unchanged int                         `json:"unchanged"`
	NoFile    int                         `json:"no_file"`
	NoID      int                         `json:"no_id"`
	Refused   []client.ArchiveLinkRefusal `json:"refused"`
}

// DriveLinks reads the Drive file id of each archived copy hk has none for and,
// with Apply, records it. A missing file, a missing attribute or an id that is
// not one yet is counted and left for the next run.
func DriveLinks(ctx context.Context, api LinksAPI, attrs AttributeReader, opts LinksOptions) (LinksSummary, error) {
	sum := LinksSummary{DryRun: !opts.Apply, Refused: []client.ArchiveLinkRefusal{}}
	if err := checkRoot(opts.Root); err != nil {
		return sum, err
	}
	root, err := os.OpenRoot(opts.Root)
	if err != nil {
		return sum, fmt.Errorf("archive_root_unusable: %v", err)
	}
	defer root.Close()
	after, unread := "", 0
	for {
		size := linkPageSize
		if opts.Limit > 0 {
			size = min(size, opts.Limit-sum.Missing)
		}
		if size <= 0 {
			break
		}
		page, err := api.ArchiveLinksMissing(ctx, after, size)
		if err != nil {
			return sum, fmt.Errorf("archive_links_failed: %w", err)
		}
		links := []client.ArchiveLink{}
		for _, row := range page {
			sum.Missing++
			if !linkLocationAllowed(root, row.Location) {
				sum.Refused = append(sum.Refused, client.ArchiveLinkRefusal{SHA256: row.SHA256, Reason: LinkLocationRefused})
				log.Printf("attachment_archive.link_location_failed sha256=%s location=%q", row.SHA256, row.Location)
				continue
			}
			id, err := attrs.ReadAttribute(filepath.Join(opts.Root, filepath.FromSlash(row.Location)), DriveIDAttribute)
			switch {
			case errors.Is(err, ErrAttributesUnsupported):
				return sum, err
			case errors.Is(err, fs.ErrNotExist), errors.Is(err, syscall.ENOTDIR):
				sum.NoFile++
				log.Printf("attachment_archive.link_skipped sha256=%s reason=no_file", row.SHA256)
			case errors.Is(err, ErrNoAttribute), err == nil && !store.ValidArchiveFileID(id):
				sum.NoID++
				log.Printf("attachment_archive.link_skipped sha256=%s reason=no_id", row.SHA256)
			case err != nil:
				unread++
				log.Printf("attachment_archive.link_read_failed sha256=%s err=%q", row.SHA256, err)
			default:
				sum.Found++
				links = append(links, client.ArchiveLink{SHA256: row.SHA256, Location: row.Location, FileID: id})
			}
		}
		if opts.Apply && len(links) > 0 {
			out, err := api.RecordArchiveLinks(ctx, links)
			if err != nil {
				return sum, fmt.Errorf("record_archive_links_failed: %w", err)
			}
			sum.Recorded += out.Recorded
			sum.Unchanged += out.Unchanged
			for _, x := range out.Refused {
				sum.Refused = append(sum.Refused, x)
				log.Printf("attachment_archive.link_record_failed sha256=%s reason=%q", x.SHA256, x.Reason)
			}
		}
		// The cursor is the last sha, so a recorded row leaving the list does
		// not move it. A page that does not advance it ends the run.
		if len(page) < size || page[len(page)-1].SHA256 <= after {
			break
		}
		after = page[len(page)-1].SHA256
	}
	if unread > 0 {
		return sum, fmt.Errorf("attribute_read_failed: %d files", unread)
	}
	return sum, nil
}

// linkLocationAllowed reports whether location is a clean path that stays
// inside the root, with no symlink on the way. It opens no content file.
func linkLocationAllowed(root *os.Root, location string) bool {
	return location != "" && path.Clean(location) == location && !strings.Contains(location, "\\") &&
		filepath.IsLocal(filepath.FromSlash(location)) && !restorePathHasSymlink(root, location)
}
