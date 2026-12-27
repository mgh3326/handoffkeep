package attachmentarchive

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"log"
	"net/http"
	"os"
	"path"
	"strconv"
	"strings"
	"time"

	"github.com/mgh3326/handoffkeep/client"
)

// RestoreFailure reasons are stable operator-facing summary codes.
const (
	RestoreNotFound        = "not_found"
	RestoreLookupFailed    = "lookup_failed"
	RestoreLocationRefused = "location_refused"
	RestoreManifestFailed  = "manifest_failed"
	RestoreFileMismatch    = "file_mismatch"
	RestoreReadFailed      = "read_failed"
	RestoreReadTimeout     = "read_timeout"
	RestoreRefused         = "restore_refused"
)

// RestoreAPI is the attachment API used to find and restore archived bytes.
type RestoreAPI interface {
	GetAttachment(ctx context.Context, sha string) (client.Attachment, io.ReadCloser, error)
	PutAttachment(ctx context.Context, name, mime, ref string, body []byte) (client.Attachment, bool, error)
}

// RestoreOptions configures one digest-ordered restore pass.
type RestoreOptions struct {
	Root        string
	TaskID      int64
	Digests     []string
	Apply       bool
	ReadTimeout time.Duration
}

// RestoreSummary is the single JSON result of a restore pass.
type RestoreSummary struct {
	DryRun     bool             `json:"dry_run"`
	Requested  int              `json:"requested"`
	Restored   int              `json:"restored"`
	AlreadyHot int              `json:"already_hot"`
	Planned    []string         `json:"planned,omitempty"`
	Failed     []RestoreFailure `json:"failed"`
}

// RestoreFailure describes one digest that could not be restored.
type RestoreFailure struct {
	SHA256 string `json:"sha256"`
	Reason string `json:"reason"`
	Detail string `json:"detail,omitempty"`
}

// ValidAttachmentDigest reports whether sha is a lowercase SHA-256 digest.
func ValidAttachmentDigest(sha string) bool { return validSHA(sha) }

// Restore checks each requested digest against the archive and optionally
// uploads verified bytes. It never writes to the archive tree.
func Restore(ctx context.Context, api RestoreAPI, opts RestoreOptions) (RestoreSummary, error) {
	sum := RestoreSummary{DryRun: !opts.Apply, Requested: len(opts.Digests), Failed: []RestoreFailure{}}
	if err := checkRoot(opts.Root); err != nil {
		return sum, err
	}
	if opts.TaskID <= 0 || opts.ReadTimeout <= 0 {
		return sum, errors.New("invalid restore options")
	}
	root, err := os.OpenRoot(opts.Root)
	if err != nil {
		return sum, fmt.Errorf("archive_root_unusable: %v", err)
	}
	defer root.Close()
	for _, sha := range opts.Digests {
		restoreOne(ctx, api, root, opts, &sum, sha)
	}
	return sum, nil
}

func restoreOne(ctx context.Context, api RestoreAPI, root *os.Root, opts RestoreOptions, sum *RestoreSummary, sha string) {
	_, body, err := api.GetAttachment(ctx, sha)
	if err == nil {
		if body != nil {
			_ = body.Close()
		}
		sum.AlreadyHot++
		log.Printf("attachment_restore.already_hot sha256=%s task_id=%d", sha, opts.TaskID)
		return
	}
	var archived *client.AttachmentArchivedError
	if errors.As(err, &archived) {
		if archived.SHA256 != sha {
			restoreFail(sum, opts.TaskID, sha, RestoreLocationRefused, "archived digest does not match request")
			return
		}
		restoreArchived(ctx, api, root, opts, sum, sha, archived.Location)
		return
	}
	var httpErr *client.HTTPError
	if errors.As(err, &httpErr) && httpErr.Status == http.StatusNotFound {
		restoreFail(sum, opts.TaskID, sha, RestoreNotFound, httpErr.Code)
		return
	}
	restoreFail(sum, opts.TaskID, sha, RestoreLookupFailed, client.ErrorCode(err))
}

func restoreArchived(ctx context.Context, api RestoreAPI, root *os.Root, opts RestoreOptions, sum *RestoreSummary, sha, location string) {
	if !validRestoreLocation(location, opts.TaskID, sha) {
		restoreFail(sum, opts.TaskID, sha, RestoreLocationRefused, "server location is not a clean path for this task and digest")
		return
	}
	taskDir := path.Join(ArchiveDir, "tasks", strconv.FormatInt(opts.TaskID, 10))
	manifestFile, err := root.Open(path.Join(taskDir, ManifestName))
	if err != nil {
		restoreFail(sum, opts.TaskID, sha, RestoreManifestFailed, err.Error())
		return
	}
	var manifest Manifest
	err = json.NewDecoder(manifestFile).Decode(&manifest)
	_ = manifestFile.Close()
	if err != nil {
		restoreFail(sum, opts.TaskID, sha, RestoreManifestFailed, err.Error())
		return
	}
	var entry *ManifestEntry
	for i := range manifest.Attachments {
		if manifest.Attachments[i].SHA256 == sha {
			entry = &manifest.Attachments[i]
			break
		}
	}
	if entry == nil || entry.Path != location || entry.Size < 0 {
		restoreFail(sum, opts.TaskID, sha, RestoreManifestFailed, "manifest has no matching usable entry")
		return
	}
	readCtx, cancel := context.WithTimeout(ctx, opts.ReadTimeout)
	defer cancel()
	type readResult struct {
		data []byte
		err  error
	}
	result := make(chan readResult, 1)
	opened := make(chan *os.File, 1)
	go func() {
		f, openErr := root.Open(location)
		if openErr != nil {
			result <- readResult{err: openErr}
			return
		}
		if readCtx.Err() != nil {
			_ = f.Close()
			return
		}
		select {
		case opened <- f:
		case <-readCtx.Done():
			_ = f.Close()
			return
		}
		data, readErr := io.ReadAll(f)
		_ = f.Close()
		result <- readResult{data: data, err: readErr}
	}()
	var data []byte
	select {
	case <-readCtx.Done():
		select {
		case f := <-opened:
			_ = f.Close()
		default:
		}
		restoreFail(sum, opts.TaskID, sha, RestoreReadTimeout, readCtx.Err().Error())
		return
	case f := <-opened:
		select {
		case <-readCtx.Done():
			_ = f.Close()
			restoreFail(sum, opts.TaskID, sha, RestoreReadTimeout, readCtx.Err().Error())
			return
		case got := <-result:
			if got.err != nil {
				recordRestoreReadError(sum, opts.TaskID, sha, got.err)
				return
			}
			data = got.data
		}
	case got := <-result:
		if got.err != nil {
			recordRestoreReadError(sum, opts.TaskID, sha, got.err)
			return
		}
		data = got.data
	}
	h := sha256.Sum256(data)
	if int64(len(data)) != entry.Size || hex.EncodeToString(h[:]) != sha {
		restoreFail(sum, opts.TaskID, sha, RestoreFileMismatch, "archived bytes do not match manifest size and digest")
		return
	}
	if !opts.Apply {
		sum.Planned = append(sum.Planned, sha)
		log.Printf("attachment_restore.planned sha256=%s task_id=%d", sha, opts.TaskID)
		return
	}
	_, _, err = api.PutAttachment(ctx, entry.OriginalName, entry.MIME, "task:"+strconv.FormatInt(opts.TaskID, 10), data)
	if err != nil {
		detail := client.ErrorCode(err)
		if detail == "" {
			detail = "request_failed"
		}
		restoreFail(sum, opts.TaskID, sha, RestoreRefused, detail)
		return
	}
	sum.Restored++
	log.Printf("attachment_restore.restored sha256=%s task_id=%d", sha, opts.TaskID)
}

func recordRestoreReadError(sum *RestoreSummary, taskID int64, sha string, err error) {
	if errors.Is(err, fs.ErrPermission) || os.IsPermission(err) || strings.Contains(err.Error(), "path escapes from parent") {
		restoreFail(sum, taskID, sha, RestoreLocationRefused, "archive path escapes the root")
		return
	}
	restoreFail(sum, taskID, sha, RestoreReadFailed, err.Error())
}

func validRestoreLocation(location string, taskID int64, sha string) bool {
	if location == "" || path.IsAbs(location) || path.Clean(location) != location || strings.Contains(location, "\\") {
		return false
	}
	parts := strings.Split(location, "/")
	if len(parts) != 6 || parts[0] != "fleet-artifacts" || parts[1] != "archive" || parts[2] != "tasks" || parts[3] != strconv.FormatInt(taskID, 10) || parts[4] != "attachments" {
		return false
	}
	return strings.HasPrefix(parts[5], sha+"-") && len(parts[5]) > len(sha)+1
}

func restoreFail(sum *RestoreSummary, taskID int64, sha, reason, detail string) {
	sum.Failed = append(sum.Failed, RestoreFailure{SHA256: sha, Reason: reason, Detail: detail})
	switch reason {
	case RestoreNotFound:
		log.Printf("attachment_restore.not_found_failed sha256=%s task_id=%d detail=%q", sha, taskID, detail)
	case RestoreLookupFailed:
		log.Printf("attachment_restore.lookup_failed sha256=%s task_id=%d detail=%q", sha, taskID, detail)
	case RestoreLocationRefused:
		log.Printf("attachment_restore.location_refused_failed sha256=%s task_id=%d detail=%q", sha, taskID, detail)
	case RestoreManifestFailed:
		log.Printf("attachment_restore.manifest_failed sha256=%s task_id=%d detail=%q", sha, taskID, detail)
	case RestoreFileMismatch:
		log.Printf("attachment_restore.file_mismatch_failed sha256=%s task_id=%d detail=%q", sha, taskID, detail)
	case RestoreReadFailed:
		log.Printf("attachment_restore.read_failed sha256=%s task_id=%d detail=%q", sha, taskID, detail)
	case RestoreReadTimeout:
		log.Printf("attachment_restore.read_timeout_failed sha256=%s task_id=%d detail=%q", sha, taskID, detail)
	case RestoreRefused:
		log.Printf("attachment_restore.restore_refused_failed sha256=%s task_id=%d detail=%q", sha, taskID, detail)
	}
}
