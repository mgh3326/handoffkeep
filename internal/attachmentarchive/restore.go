package attachmentarchive

import (
	"bytes"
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
	"syscall"
	"time"

	"github.com/mgh3326/handoffkeep/client"
)

var errRestoreLocationRefused = errors.New("restore location refused")

const (
	// restoreMaxBytes matches PUT /v1/attachments' 64 MiB body limit.
	restoreMaxBytes int64 = 64 << 20
	// maxRestoreManifestBytes bounds metadata buffering before JSON decoding.
	maxRestoreManifestBytes int64 = 16 << 20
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
	RestoreFileTooLarge    = "file_too_large"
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
	storageTaskID, validLocation := restoreLocationTaskID(location, sha)
	if !validLocation {
		restoreFail(sum, opts.TaskID, sha, RestoreLocationRefused, "server location is not a clean path for this task and digest")
		return
	}
	taskDir := path.Join(ArchiveDir, "tasks", strconv.FormatInt(storageTaskID, 10))
	manifest, timedOut, err := loadRestoreManifest(ctx, root, path.Join(taskDir, ManifestName), opts.ReadTimeout)
	if timedOut {
		restoreFail(sum, opts.TaskID, sha, RestoreReadTimeout, "manifest read exceeded --read-timeout")
		return
	}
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
	if !restoreSizeWithinLimit(entry.Size) {
		restoreFail(sum, opts.TaskID, sha, RestoreFileTooLarge, "manifest size exceeds the 64 MiB PUT limit")
		return
	}
	var temp *os.File
	var destination io.Writer = io.Discard
	if opts.Apply {
		temp, err = os.CreateTemp("", "hk-attachment-restore-*")
		if err != nil {
			restoreFail(sum, opts.TaskID, sha, RestoreReadFailed, err.Error())
			return
		}
		defer func() {
			_ = temp.Close()
			_ = os.Remove(temp.Name())
		}()
		destination = temp
	}
	h := sha256.New()
	readLimit := entry.Size + 1
	count, timedOut, err := readRootFile(ctx, root, location, opts.ReadTimeout, readLimit, io.MultiWriter(h, destination))
	if timedOut {
		restoreFail(sum, opts.TaskID, sha, RestoreReadTimeout, "attachment read exceeded --read-timeout")
		return
	}
	if err != nil {
		recordRestoreReadError(sum, opts.TaskID, sha, err)
		return
	}
	if count != entry.Size || hex.EncodeToString(h.Sum(nil)) != sha {
		restoreFail(sum, opts.TaskID, sha, RestoreFileMismatch, "archived bytes do not match manifest size and digest")
		return
	}
	if !opts.Apply {
		sum.Planned = append(sum.Planned, sha)
		log.Printf("attachment_restore.planned sha256=%s task_id=%d", sha, opts.TaskID)
		return
	}
	if _, err := temp.Seek(0, io.SeekStart); err != nil {
		restoreFail(sum, opts.TaskID, sha, RestoreReadFailed, err.Error())
		return
	}
	data, err := io.ReadAll(io.LimitReader(temp, restoreMaxBytes))
	if err != nil || int64(len(data)) != entry.Size {
		if err == nil {
			err = errors.New("verified spool size changed")
		}
		restoreFail(sum, opts.TaskID, sha, RestoreReadFailed, err.Error())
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
	if errors.Is(err, errRestoreLocationRefused) || errors.Is(err, fs.ErrPermission) || os.IsPermission(err) {
		restoreFail(sum, taskID, sha, RestoreLocationRefused, "archive path escapes the root")
		return
	}
	restoreFail(sum, taskID, sha, RestoreReadFailed, err.Error())
}

func loadRestoreManifest(ctx context.Context, root *os.Root, rel string, timeout time.Duration) (Manifest, bool, error) {
	timedCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	type result struct {
		manifest Manifest
		err      error
	}
	completed := make(chan result, 1)
	go func() {
		var content bytes.Buffer
		n, timedOut, err := readRootFile(timedCtx, root, rel, timeout, maxRestoreManifestBytes+1, &content)
		if timedOut {
			completed <- result{err: context.DeadlineExceeded}
			return
		}
		if err == nil && n > maxRestoreManifestBytes {
			err = errors.New("manifest exceeds the 16 MiB read limit")
		}
		var manifest Manifest
		if err == nil {
			err = json.Unmarshal(content.Bytes(), &manifest)
		}
		completed <- result{manifest: manifest, err: err}
	}()
	select {
	case <-timedCtx.Done():
		return Manifest{}, true, nil
	case got := <-completed:
		if errors.Is(got.err, context.DeadlineExceeded) {
			return Manifest{}, true, nil
		}
		return got.manifest, false, got.err
	}
}

// readRootFile bounds opening and reading a rooted file. The copy stops at
// limit bytes, allowing callers to detect a size+1 overflow without loading
// an untrusted file into memory.
func readRootFile(ctx context.Context, root *os.Root, rel string, timeout time.Duration, limit int64, dst io.Writer) (int64, bool, error) {
	readCtx, cancel := context.WithTimeout(ctx, timeout)
	defer cancel()
	type result struct {
		count int64
		err   error
	}
	completed := make(chan result, 1)
	opened := make(chan *os.File)
	go func() {
		if restorePathHasSymlink(root, rel) {
			completed <- result{err: errRestoreLocationRefused}
			return
		}
		f, err := root.OpenFile(rel, os.O_RDONLY|syscall.O_NONBLOCK, 0)
		if err != nil {
			if os.IsPermission(err) {
				err = fmt.Errorf("%w: %v", errRestoreLocationRefused, err)
			}
			completed <- result{err: err}
			return
		}
		info, err := f.Stat()
		if err != nil || (!info.Mode().IsRegular() && !info.IsDir() && info.Mode()&os.ModeNamedPipe == 0) {
			_ = f.Close()
			if err == nil {
				err = errRestoreLocationRefused
			}
			completed <- result{err: err}
			return
		}
		select {
		case opened <- f:
		case <-readCtx.Done():
			_ = f.Close()
			return
		}
		count, copyErr := io.Copy(dst, io.LimitReader(notReadyWaiter{ctx: readCtx, r: f}, limit))
		closeErr := f.Close()
		if copyErr == nil {
			copyErr = closeErr
		}
		completed <- result{count: count, err: copyErr}
	}()
	select {
	case <-readCtx.Done():
		return 0, true, nil
	case f := <-opened:
		select {
		case <-readCtx.Done():
			_ = f.Close()
			return 0, true, nil
		case got := <-completed:
			if errors.Is(got.err, context.DeadlineExceeded) {
				return got.count, true, nil
			}
			return got.count, false, got.err
		}
	case got := <-completed:
		if errors.Is(got.err, context.DeadlineExceeded) {
			return got.count, true, nil
		}
		return got.count, false, got.err
	}
}

// restoreNotReadyPoll is how often a read that is not ready is retried.
const restoreNotReadyPoll = 10 * time.Millisecond

// notReadyWaiter turns a not-ready read (EAGAIN or EDEADLK) into a wait.
// Darwin does not poll FIFOs (Go issue 24164), so a non-blocking read of a
// FIFO with no data yet fails with EAGAIN instead of waiting; the same
// happens for a file that is not ready yet, such as an online-only one on a
// synced drive. The wait ends with the read's context, so the caller's
// --read-timeout decides, not the first not-ready answer.
type notReadyWaiter struct {
	ctx context.Context
	r   io.Reader
}

func (w notReadyWaiter) Read(p []byte) (int, error) {
	for {
		n, err := w.r.Read(p)
		if !notReadyError(err) {
			return n, err
		}
		timer := time.NewTimer(restoreNotReadyPoll)
		select {
		case <-w.ctx.Done():
			timer.Stop()
			return 0, w.ctx.Err()
		case <-timer.C:
		}
	}
}

func restorePathHasSymlink(root *os.Root, rel string) bool {
	current := ""
	for _, component := range strings.Split(rel, "/") {
		current = path.Join(current, component)
		info, err := root.Lstat(current)
		if err != nil {
			return false
		}
		if info.Mode()&os.ModeSymlink != 0 {
			return true
		}
	}
	return false
}

func restoreLocationTaskID(location, sha string) (int64, bool) {
	if location == "" || path.IsAbs(location) || path.Clean(location) != location || strings.Contains(location, "\\") {
		return 0, false
	}
	parts := strings.Split(location, "/")
	if len(parts) != 6 || parts[0] != "fleet-artifacts" || parts[1] != "archive" || parts[2] != "tasks" || parts[4] != "attachments" {
		return 0, false
	}
	taskID, err := strconv.ParseInt(parts[3], 10, 64)
	if err != nil || taskID <= 0 || strconv.FormatInt(taskID, 10) != parts[3] {
		return 0, false
	}
	if !strings.HasPrefix(parts[5], sha+"-") || len(parts[5]) <= len(sha)+1 {
		return 0, false
	}
	return taskID, true
}

func restoreSizeWithinLimit(size int64) bool { return size >= 0 && size <= restoreMaxBytes }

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
	case RestoreFileTooLarge:
		log.Printf("attachment_restore.file_too_large_failed sha256=%s task_id=%d detail=%q", sha, taskID, detail)
	case RestoreRefused:
		log.Printf("attachment_restore.restore_refused_failed sha256=%s task_id=%d detail=%q", sha, taskID, detail)
	}
}
