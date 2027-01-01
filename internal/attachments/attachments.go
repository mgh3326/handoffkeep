// Package attachments provides the S3-compatible, content-addressed attachment core.
package attachments

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"errors"
	"fmt"
	"io"
	"mime"
	"net/http"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/mgh3326/handoffkeep/internal/guard"
	"github.com/mgh3326/handoffkeep/internal/store"
	"github.com/mgh3326/handoffkeep/internal/telemetry"
	"github.com/minio/minio-go/v7"
	"github.com/minio/minio-go/v7/pkg/credentials"
)

const (
	// OCI Object Storage accepts a single PutObject up to 50 GiB. Direct
	// uploads use that path; multipart is unnecessary at the service ceiling.
	DefaultMaxBytes int64 = 50 << 30
	// BufferedCompletionMaxBytes bounds the completion path that holds the
	// verified object in memory: every buffered Put, and the direct-upload
	// completion of a text type, whose secret scan needs the whole body.
	// Larger non-text uploads complete by streaming (hk 4466): size and
	// sha256 are checked while the staged object is copied to a private
	// holding object, then promoted to the content key without the body
	// entering memory.
	BufferedCompletionMaxBytes int64 = 256 << 20
	// DefaultStorageCap is the storage fuse: the most attachment bytes the
	// object store may hold (hot copies only; archived and hot-deleted
	// bytes do not count, hk 6570). It sits under OCI's allowance for this
	// tenancy, which refused puts with StorageLimitExceeded at about 10.1 GB
	// on 2026-11-19 (hk 5328) and is not confirmed beyond that; Oracle gives
	// a paid or Free Trial tenancy 10 GB of Standard storage. 9 GB is the
	// fallback operator decision 516 set (hk 6571). The bucket's tenancy
	// holds other buckets too, so the fuse alone does not keep OCI from
	// refusing. HK_ATTACH_STORAGE_CAP_BYTES replaces it.
	DefaultStorageCap int64 = 9_000_000_000
	DefaultPutCap     int64 = 800000
	DefaultGetCap     int64 = 8000000
	// Staging pending bytes count against the storage fuse at begin, so the
	// staging budget can never admit more than could commit. The global cap
	// is that fuse; the per-client cap is a quarter of it, so several clients
	// can hold pending uploads at once and none can monopolize the budget.
	DefaultStagingCap       int64 = DefaultStorageCap
	DefaultStagingClientCap int64 = DefaultStorageCap / 4
)

// DefaultMIMEAllow is the MIME allowlist used when HK_ATTACH_MIME_ALLOW is
// unset. The MCP tools state the running server's own list, not this one.
// Entries use the names canonicalMIME gives. image/webp is sniffed by net/http
// as image/webp (RIFF....WEBP), which the image rule requires to match the
// declared type.
const DefaultMIMEAllow = "image/png,image/jpeg,image/gif,image/webp,text/html,text/plain,text/markdown,application/json,application/pdf,text/csv,application/x-ndjson,text/x-log,audio/wav,audio/mpeg"

var (
	ErrDisabled         = errors.New("attachments_disabled")
	ErrTooLarge         = errors.New("attachment_too_large")
	ErrMIME             = errors.New("attachment_mime_rejected")
	ErrExtension        = errors.New("attachment_extension_rejected")
	ErrObjectStore      = errors.New("attachment_object_store_unavailable")
	ErrObjectNotFound   = errors.New("attachment_object_not_found")
	ErrChecksumMismatch = errors.New("attachment_checksum_mismatch")
)

type Config struct {
	MaxBytes, StorageCap, PutCap, GetCap                         int64
	Allow                                                        map[string]bool
	Endpoint, Region, Bucket, AccessKey, SecretKey, BucketLookup string
	// StagingCap bounds the declared bytes of direct uploads still charged to the
	// budget (their staging objects may exist). StagingClientCap bounds one
	// creator's share of it, so one client cannot hold the whole budget.
	StagingCap, StagingClientCap int64
	// DirectUpload enables presigned direct upload. It is off unless
	// HK_ATTACH_DIRECT_UPLOAD is 1 or true: the size bound on a presigned PUT
	// depends on the store verifying signed headers, which is confirmed only by
	// the real-bucket negative test (an oversized PUT is refused).
	DirectUpload bool
}

func envBool(name string) bool {
	v := strings.ToLower(strings.TrimSpace(os.Getenv(name)))
	return v == "1" || v == "true"
}

func envInt(name string, def int64) (int64, error) {
	v := os.Getenv(name)
	if v == "" {
		return def, nil
	}
	n, e := strconv.ParseInt(v, 10, 64)
	if e != nil || n <= 0 {
		return 0, fmt.Errorf("%s must be a positive integer", name)
	}
	return n, nil
}
func ConfigFromEnv() (Config, bool, error) { return ConfigFromPrefix("HK") }

// ConfigFromPrefix reads PREFIX_S3_* variables, allowing migration between two
// independently configured object stores without copying credentials into flags.
func ConfigFromPrefix(prefix string) (Config, bool, error) {
	prefix = strings.TrimSuffix(strings.TrimSpace(prefix), "_")
	if prefix == "" || strings.ContainsAny(prefix, "= \t\n") {
		return Config{}, false, errors.New("invalid object-store environment prefix")
	}
	c := Config{}
	fields := []*string{&c.Endpoint, &c.Region, &c.Bucket, &c.AccessKey, &c.SecretKey, &c.BucketLookup}
	names := []string{prefix + "_S3_ENDPOINT", prefix + "_S3_REGION", prefix + "_S3_BUCKET", prefix + "_S3_ACCESS_KEY_ID", prefix + "_S3_SECRET_ACCESS_KEY", prefix + "_S3_BUCKET_LOOKUP"}
	found := 0
	for i, n := range names {
		*fields[i] = os.Getenv(n)
		if i != 1 && i != 5 && *fields[i] != "" {
			found++
		}
	}
	if found == 0 {
		return c, false, nil
	}
	if found != 4 {
		// A partial deployment must not take down the text API. Treat it as the
		// same disabled state as an intentionally unconfigured instance.
		return c, false, nil
	}
	if c.Region == "" {
		c.Region = "auto"
	}
	if c.BucketLookup == "" {
		c.BucketLookup = "path"
	}
	if c.BucketLookup != "path" && c.BucketLookup != "virtual" {
		return c, false, fmt.Errorf("%s_S3_BUCKET_LOOKUP must be path or virtual", prefix)
	}
	if strings.Contains(strings.ToLower(c.Endpoint), "compat.objectstorage.") {
		if c.Region == "auto" {
			return c, false, fmt.Errorf("%s_S3_REGION is required for OCI Object Storage", prefix)
		}
		// The namespace endpoint serves path-style requests only.
		if c.BucketLookup != "path" {
			return c, false, fmt.Errorf("%s_S3_BUCKET_LOOKUP must be path for OCI Object Storage", prefix)
		}
	}
	var e error
	if c.MaxBytes, e = envInt("HK_ATTACH_MAX_BYTES", DefaultMaxBytes); e != nil {
		return c, false, e
	}
	if c.MaxBytes > DefaultMaxBytes {
		return c, false, fmt.Errorf("HK_ATTACH_MAX_BYTES cannot exceed OCI PutObject's 50 GiB limit")
	}
	if c.StorageCap, e = envInt("HK_ATTACH_STORAGE_CAP_BYTES", DefaultStorageCap); e != nil {
		return c, false, e
	}
	if c.PutCap, e = envInt("HK_ATTACH_MONTHLY_PUT_CAP", DefaultPutCap); e != nil {
		return c, false, e
	}
	if c.GetCap, e = envInt("HK_ATTACH_MONTHLY_GET_CAP", DefaultGetCap); e != nil {
		return c, false, e
	}
	if c.StagingCap, e = envInt("HK_ATTACH_STAGING_CAP_BYTES", DefaultStagingCap); e != nil {
		return c, false, e
	}
	if c.StagingClientCap, e = envInt("HK_ATTACH_STAGING_CLIENT_CAP_BYTES", DefaultStagingClientCap); e != nil {
		return c, false, e
	}
	c.DirectUpload = envBool("HK_ATTACH_DIRECT_UPLOAD")
	allow := os.Getenv("HK_ATTACH_MIME_ALLOW")
	if allow == "" {
		allow = DefaultMIMEAllow
	}
	c.Allow = map[string]bool{}
	for _, x := range strings.Split(allow, ",") {
		x = canonicalMIME(x)
		if x != "" {
			c.Allow[x] = true
		}
	}
	if len(c.Allow) == 0 {
		return c, false, errors.New("HK_ATTACH_MIME_ALLOW is empty")
	}
	return c, true, nil
}

// ErrObjectNotFound (declared above) is returned by Head when the object does
// not exist. Any other Head error means the object's state is unknown.

// ObjectInfo is an object's size and last-modified time, from HEAD or a listing.
type ObjectInfo struct {
	Key      string
	Size     int64
	Modified time.Time
}

type ObjectStore interface {
	Stat(context.Context, string) error
	Put(context.Context, string, io.Reader, int64, string) error
	Get(context.Context, string) (io.ReadCloser, error)
	Presign(context.Context, string, time.Duration) (string, error)
	// PresignPut returns a URL that accepts one PUT of the object key with
	// exactly size bytes: the Content-Length is part of the signature where the
	// store honours signed headers.
	PresignPut(context.Context, string, time.Duration, int64) (string, error)
	Head(context.Context, string) (ObjectInfo, error)
	Delete(context.Context, string) error
	List(context.Context, string) ([]ObjectInfo, error)
	// Copy publishes src to dst server-side, so dst appears atomically with
	// the bytes src held when the copy ran. Callers verify src before copying.
	Copy(context.Context, string, string) error
}
type minioStore struct {
	client *minio.Client
	bucket string
}

func (m minioStore) Stat(ctx context.Context, key string) error {
	_, e := m.client.StatObject(ctx, m.bucket, key, minio.StatObjectOptions{})
	return e
}
func (m minioStore) Put(ctx context.Context, key string, r io.Reader, size int64, mime string) error {
	_, e := m.client.PutObject(ctx, m.bucket, key, r, size, minio.PutObjectOptions{ContentType: mime})
	return e
}
func (m minioStore) Get(ctx context.Context, key string) (io.ReadCloser, error) {
	o, e := m.client.GetObject(ctx, m.bucket, key, minio.GetObjectOptions{})
	if e != nil {
		return nil, e
	}
	if _, e = o.Stat(); e != nil {
		_ = o.Close()
		return nil, e
	}
	return o, nil
}
func (m minioStore) Presign(ctx context.Context, key string, ttl time.Duration) (string, error) {
	u, e := m.client.PresignedGetObject(ctx, m.bucket, key, ttl, url.Values{})
	return u.String(), e
}
func (m minioStore) PresignDownload(ctx context.Context, key string, ttl time.Duration, disposition string) (string, error) {
	u, e := m.client.PresignedGetObject(ctx, m.bucket, key, ttl, url.Values{"response-content-disposition": {disposition}})
	return u.String(), e
}
func (m minioStore) PresignPut(ctx context.Context, key string, ttl time.Duration, size int64) (string, error) {
	// Content-Length is signed (SigV4 SignedHeaders), so the URL accepts one
	// body of exactly size bytes; a PUT of any other length fails signature
	// validation on stores that check signed headers.
	h := http.Header{}
	h.Set("Content-Length", strconv.FormatInt(size, 10))
	u, e := m.client.PresignHeader(ctx, http.MethodPut, m.bucket, key, ttl, nil, h)
	if e != nil {
		return "", e
	}
	return u.String(), nil
}
func (m minioStore) Head(ctx context.Context, key string) (ObjectInfo, error) {
	o, e := m.client.StatObject(ctx, m.bucket, key, minio.StatObjectOptions{})
	if e != nil {
		if minio.ToErrorResponse(e).Code == "NoSuchKey" {
			return ObjectInfo{}, ErrObjectNotFound
		}
		return ObjectInfo{}, e
	}
	return ObjectInfo{Key: key, Size: o.Size, Modified: o.LastModified}, nil
}
func (m minioStore) Delete(ctx context.Context, key string) error {
	return m.client.RemoveObject(ctx, m.bucket, key, minio.RemoveObjectOptions{})
}
func (m minioStore) Copy(ctx context.Context, src, dst string) error {
	// ComposeObject delegates to a single CopyObject at or below 5 GiB and
	// switches to UploadPartCopy above it, so promotion works across the whole
	// DefaultMaxBytes range; a single-request CopyObject would fail past 5 GiB.
	_, err := m.client.ComposeObject(ctx, minio.CopyDestOptions{Bucket: m.bucket, Object: dst}, minio.CopySrcOptions{Bucket: m.bucket, Object: src})
	return err
}
func (m minioStore) List(ctx context.Context, prefix string) ([]ObjectInfo, error) {
	lctx, cancel := context.WithCancel(ctx)
	defer cancel()
	var out []ObjectInfo
	for o := range m.client.ListObjects(lctx, m.bucket, minio.ListObjectsOptions{Prefix: prefix, Recursive: true}) {
		if o.Err != nil {
			return nil, o.Err
		}
		out = append(out, ObjectInfo{Key: o.Key, Size: o.Size, Modified: o.LastModified})
	}
	return out, nil
}

func NewS3(cfg Config) (ObjectStore, error) {
	return newS3(cfg, nil)
}

func newS3(cfg Config, transport http.RoundTripper) (ObjectStore, error) {
	endpoint := strings.TrimPrefix(strings.TrimPrefix(cfg.Endpoint, "https://"), "http://")
	lookup := minio.BucketLookupPath
	if cfg.BucketLookup == "virtual" {
		lookup = minio.BucketLookupDNS
	}
	region := cfg.Region
	if region == "" {
		region = "auto"
	}
	c, e := minio.New(endpoint, &minio.Options{Creds: credentials.NewStaticV4(cfg.AccessKey, cfg.SecretKey, ""), Secure: !strings.HasPrefix(cfg.Endpoint, "http://"), Region: region, BucketLookup: lookup, Transport: transport})
	if e != nil {
		return nil, e
	}
	return minioStore{c, cfg.Bucket}, nil
}

func ObjectLocation(cfg Config) string {
	return strings.TrimRight(cfg.Endpoint, "/") + "/" + cfg.Bucket
}

type Manager struct {
	Store   AttachmentDB
	Objects ObjectStore
	Config  Config
	Enabled bool
	// ArchiveMode is HANDOFFKEEP_ATTACH_ARCHIVE_MODE, read at serve start.
	// The zero value is off.
	ArchiveMode ArchiveMode
	// Now is the clock for upload expiry and the staging sweep; nil means the
	// wall clock. Tests inject it.
	Now func() time.Time
	// SizeCheckTimeout bounds one ObjectSizes call; zero means
	// DefaultSizeCheckTimeout. Tests shorten it.
	SizeCheckTimeout time.Duration
}

func (m *Manager) now() time.Time {
	if m.Now != nil {
		return m.Now().UTC()
	}
	return time.Now().UTC()
}

// AttachmentDB keeps the object transport testable without a live S3 account.
type AttachmentDB interface {
	GetAttachment(context.Context, string) (store.Attachment, bool, error)
	CheckAttachmentCapacity(context.Context, int64, int64, int64, string) error
	PutAttachment(context.Context, store.Attachment, int64, int64) (store.Attachment, bool, error)
	// FinalizeAttachmentUpload commits a completing upload's verified bytes in
	// one transaction: metadata, refs, fuse charge and the done transition
	// that consumes its reservation.
	FinalizeAttachmentUpload(context.Context, string, string, store.Attachment, int64, int64) (store.Attachment, bool, error)
	RecordAttachmentGet(context.Context, string, int64) error
	ListAttachments(context.Context, string, string, int) ([]store.Attachment, error)
	AttachmentUsage(context.Context) (store.AttachmentUsage, error)
	ReserveAttachmentUpload(ctx context.Context, u store.AttachmentUpload, stagingCap, clientCap, storageCap int64) error
	ListUnreleasedAttachmentUploads(ctx context.Context, createdBefore time.Time, limit int) ([]store.AttachmentUpload, error)
	MarkAttachmentUploadStagingDeleted(ctx context.Context, id string, now time.Time) error
	GetAttachmentUpload(context.Context, string) (store.AttachmentUpload, bool, error)
	// RecordAttachmentArchive stores the verified archive location and
	// MarkAttachmentHotDeleted runs the delete under the row lock.
	RecordAttachmentArchive(context.Context, string, string, int64, time.Time) (store.AttachmentArchive, error)
	MarkAttachmentHotDeleted(context.Context, string, string, time.Time, time.Time, func(context.Context) error) (bool, error)
	ListAttachmentArchiveCandidates(context.Context, int, string, time.Time) ([]store.AttachmentArchiveCandidate, string, error)
	TransitionAttachmentUpload(ctx context.Context, id, from, to, reason string, now time.Time) (bool, error)
	ClaimAttachmentUpload(ctx context.Context, id, nonce string, now time.Time) (bool, error)
	TransitionAttachmentUploadClaim(ctx context.Context, id, nonce, to, reason string, now time.Time) (bool, error)
	TouchAttachmentUploadClaim(ctx context.Context, id, nonce string, now time.Time) (bool, error)
}

type MigrationDB interface {
	ListAttachmentObjects(context.Context) ([]store.Attachment, error)
	SetAttachmentObjectLocation(context.Context, string, string) error
}

type MigrationResult struct {
	Objects int64 `json:"objects"`
	Bytes   int64 `json:"bytes"`
	// SkippedHotDeleted counts rows with hot_deleted_at set. Migrate leaves
	// them alone: the hot-bytes fuse counts only hot rows, so a copy written
	// for one would sit outside the fuse.
	SkippedHotDeleted int64 `json:"skipped_hot_deleted"`
}

// Migrate copies and verifies all content-addressed objects before recording
// each target location. It never deletes a source object; dry runs only inspect
// attachment metadata. An object already verified at the target is not read
// from the source, so a rerun after the cutover (when new rows exist only at
// the target) completes and picks up rows added after an earlier run's snapshot.
// A row whose hot copy was archived (hot_deleted_at set) is skipped entirely:
// no copy, no location update, and it never stops the run. The fuse counts only
// hot rows, so a migrated copy of one would escape the hot-bytes fuse.
func Migrate(ctx context.Context, db MigrationDB, source, target ObjectStore, targetLocation string, apply bool) (MigrationResult, error) {
	rows, err := db.ListAttachmentObjects(ctx)
	if err != nil {
		return MigrationResult{}, err
	}
	result := MigrationResult{Objects: int64(len(rows))}
	for _, x := range rows {
		result.Bytes += x.SizeBytes
		if x.HotDeletedAt != nil {
			result.SkippedHotDeleted++
		}
	}
	if !apply {
		return result, nil
	}
	for _, x := range rows {
		if x.HotDeletedAt != nil {
			continue
		}
		objectKey := key(x.SHA256)
		if _, err := readVerified(ctx, target, objectKey, x.SHA256, x.SizeBytes); err != nil {
			if !objectNotFound(err) {
				return result, fmt.Errorf("target %s: %w", x.SHA256, err)
			}
			body, err := readVerified(ctx, source, objectKey, x.SHA256, x.SizeBytes)
			if err != nil {
				return result, fmt.Errorf("source %s: %w", x.SHA256, err)
			}
			if err = target.Put(ctx, objectKey, bytes.NewReader(body), int64(len(body)), x.MIME); err != nil {
				return result, fmt.Errorf("target put %s: %w", x.SHA256, err)
			}
			if _, err = readVerified(ctx, target, objectKey, x.SHA256, x.SizeBytes); err != nil {
				return result, fmt.Errorf("target %s: %w", x.SHA256, err)
			}
		}
		if x.ObjectLocation == targetLocation {
			continue
		}
		if err := db.SetAttachmentObjectLocation(ctx, x.SHA256, targetLocation); err != nil {
			return result, fmt.Errorf("record target location %s: %w", x.SHA256, err)
		}
	}
	return result, nil
}

func readVerified(ctx context.Context, objects ObjectStore, objectKey, sha string, size int64) ([]byte, error) {
	r, err := objects.Get(ctx, objectKey)
	if err != nil {
		return nil, err
	}
	defer r.Close()
	body, err := io.ReadAll(r)
	if err != nil {
		return nil, err
	}
	sum := sha256.Sum256(body)
	if int64(len(body)) != size || hex.EncodeToString(sum[:]) != sha {
		return nil, ErrChecksumMismatch
	}
	return body, nil
}

func objectNotFound(err error) bool {
	if errors.Is(err, ErrObjectNotFound) {
		return true
	}
	response := minio.ToErrorResponse(err)
	return response.Code == "NoSuchKey" || response.Code == "NotFound"
}

func NewFromEnv(s *store.Store) (*Manager, error) {
	cfg, on, e := ConfigFromEnv()
	if e != nil {
		return nil, e
	}
	mode, e := ArchiveModeFromEnv()
	if e != nil {
		return nil, e
	}
	grace, e := ArchiveGraceFromEnv()
	if e != nil {
		return nil, e
	}
	store.SetAttachmentArchiveGrace(grace)
	m := &Manager{Store: s, Config: cfg, Enabled: on, ArchiveMode: mode}
	if !on {
		return m, nil
	}
	m.Objects, e = NewS3(cfg)
	return m, e
}
func key(sha string) string { return "hk/" + sha[:2] + "/" + sha }
func isText(m string) bool {
	return strings.HasPrefix(m, "text/") || m == "application/json" || m == "application/x-ndjson"
}
func isImage(m string) bool { return strings.HasPrefix(m, "image/") }
func textSniffAllowed(m string) bool {
	return m == "text/plain" || m == "text/html" || m == "application/json" || m == "application/x-ndjson"
}
func hasNULPrefix(body []byte) bool {
	if len(body) > 8<<10 {
		body = body[:8<<10]
	}
	return bytes.IndexByte(body, 0) >= 0
}

// checkName refuses a file name that is empty, too long, holds a NUL, or has an
// archive or dump extension. It is the part of validate that needs no bytes, so
// a direct upload can refuse a bad declaration before anything is staged.
func checkName(name string) error {
	if name == "" || len(name) > 512 || strings.ContainsRune(name, 0) {
		return errors.New("invalid attachment name")
	}
	ext := strings.ToLower(filepath.Ext(name))
	for _, bad := range []string{".dump", ".sql", ".tar", ".tgz", ".zip", ".gz"} {
		if ext == bad {
			return ErrExtension
		}
	}
	return nil
}

func validate(c Config, name, declared string, body []byte) (string, error) {
	if int64(len(body)) > c.MaxBytes {
		return "", ErrTooLarge
	}
	if err := checkName(name); err != nil {
		return "", err
	}
	sniff := sniffMIME(body)
	declared = canonicalMIME(declared)
	if declared == "" {
		declared = sniff
	}
	if !c.Allow[declared] {
		return "", ErrMIME
	}
	// Go's sniffer intentionally labels most UTF-8 formats as text/plain. For
	// allowlisted text subtypes the declared type is authoritative, but only when
	// the sniff itself is a known textual type and its first 8 KiB has no NUL.
	if isText(declared) {
		if !textSniffAllowed(sniff) || hasNULPrefix(body) {
			return "", ErrMIME
		}
	} else if isImage(declared) || declared == "application/pdf" {
		if sniff != declared {
			return "", ErrMIME
		}
	} else if sniff != declared {
		return "", ErrMIME
	}
	if isText(declared) {
		if e := guard.Reject(string(body)); e != nil {
			return "", e
		}
	}
	return declared, nil
}

// validateStreamed is validate for a body that stays in the object store:
// the same name, allowlist and sniff rules over the captured head, without
// the size bound (the stream counted it) and without the secret scan, which
// only text types need — a text upload above BufferedCompletionMaxBytes is
// refused before it is streamed, so isText here is unreachable and refused
// as a mime mismatch rather than scanned.
func validateStreamed(c Config, name, declared string, head []byte) (string, error) {
	if err := checkName(name); err != nil {
		return "", err
	}
	sniff := sniffMIME(head)
	declared = canonicalMIME(declared)
	if declared == "" {
		declared = sniff
	}
	// Every non-text allowlisted type requires the sniff to equal the
	// declaration (validate's image/pdf and fallthrough branches agree).
	if !c.Allow[declared] || isText(declared) || sniff != declared {
		return "", ErrMIME
	}
	return declared, nil
}
func (m *Manager) Put(ctx context.Context, client, name, mime, ref string, body []byte) (store.Attachment, bool, error) {
	if !m.Enabled {
		return store.Attachment{}, false, ErrDisabled
	}
	return m.putBytes(ctx, client, name, mime, ref, body)
}

// putBytes is the buffered store path for a body: validate, then putVerified.
func (m *Manager) putBytes(ctx context.Context, client, name, mime, ref string, body []byte) (store.Attachment, bool, error) {
	mime, e := validate(m.Config, name, mime, body)
	if e != nil {
		return store.Attachment{}, false, e
	}
	_, endHash := telemetry.Span(ctx, "attachment.hash")
	sum := sha256.Sum256(body)
	endHash(int64(len(body)), false)
	sha := hex.EncodeToString(sum[:])
	k := key(sha)
	return m.putVerified(ctx, client, name, mime, ref, sha, int64(len(body)), "", false, nil, func(ctx context.Context) error {
		return m.Objects.Put(ctx, k, bytes.NewReader(body), int64(len(body)), mime)
	})
}

// putVerified is the one store path for content whose bytes are already
// verified: dedupe, the capacity preflight, the content-key write (skipped
// when the object already exists unless restoring or alwaysWrite), then the metadata
// commit. write performs the object put for key(sha); a completed direct
// upload streams its verified holding object through it instead of holding
// the body, and passes alwaysWrite so a retry re-publishes and re-verifies
// rather than Stat-adopting whatever a failed attempt left behind.
// exceptUpload names the completing upload being committed so its
// reservation is not counted twice; commit is the metadata write —
// PutAttachment for a plain buffered put (nil selects it),
// FinalizeAttachmentUpload for a direct upload.
func (m *Manager) putVerified(ctx context.Context, client, name, mime, ref, sha string, size int64, exceptUpload string, alwaysWrite bool, commit func(store.Attachment) (store.Attachment, bool, error), write func(context.Context) error) (store.Attachment, bool, error) {
	if !store.ValidActor(client) {
		return store.Attachment{}, false, errors.New("invalid attachment created_by")
	}
	kind, id, e := ParseRef(ref)
	if e != nil {
		return store.Attachment{}, false, e
	}
	if commit == nil {
		commit = func(x store.Attachment) (store.Attachment, bool, error) {
			return m.Store.PutAttachment(ctx, x, m.Config.StorageCap, m.Config.PutCap)
		}
	}
	// The metadata write is one db_write span however the caller commits it.
	commitSpanned := func(x store.Attachment) (store.Attachment, bool, error) {
		_, endCommit := telemetry.Span(ctx, "attachment.db_write")
		y, created, e := commit(x)
		endCommit(size, e != nil)
		return y, created, e
	}
	lookupCtx, endLookup := telemetry.Span(ctx, "attachment.db_read")
	old, ok, e := m.Store.GetAttachment(lookupCtx, sha)
	endLookup(size, e != nil)
	if e != nil {
		return old, false, e
	}
	generation := old.RestoreGeneration()
	restore := ok && generation != nil
	if ok && !restore {
		if old.ArchivedAt != nil || old.ArchiveLocation != "" {
			return old, false, store.ErrAttachmentArchived
		}
		old.RefKind, old.RefID = kind, id
		return commitSpanned(old)
	}
	if restore {
		// Only buffered writers restore from bytes already verified in memory.
		// Streamed completion verifies the shared key after publishing it.
		if alwaysWrite {
			return old, false, store.ErrAttachmentArchived
		}
		if old.SizeBytes != size {
			return old, false, store.ErrAttachmentArchiveMismatch
		}
	}
	capCtx, endCap := telemetry.Span(ctx, "attachment.db_capacity")
	e = m.Store.CheckAttachmentCapacity(capCtx, size, m.Config.StorageCap, m.Config.PutCap, exceptUpload)
	endCap(size, e != nil)
	if e != nil {
		// The last free slot may now belong to this very sha. A hot
		// dedup needs neither a new put nor additional bytes. Commit
		// through the original closure so a completion still checks its
		// claim and consumes the reservation under lock.
		if restore && (errors.Is(e, store.ErrAttachmentStorageCap) || errors.Is(e, store.ErrAttachmentPutCap)) {
			current, found, err := m.Store.GetAttachment(ctx, sha)
			if err != nil {
				return store.Attachment{}, false, err
			}
			if found && current.ArchivedAt == nil && current.HotDeletedAt == nil && current.ArchiveLocation == "" {
				current.RefKind, current.RefID = kind, id
				return commitSpanned(current)
			}
		}
		return store.Attachment{}, false, e
	}
	// Restores always overwrite: a failed commit may have left bytes behind.
	// Only a new buffered object can be adopted on a Stat hit.
	objCtx, endObject := telemetry.Span(ctx, "attachment.object_put")
	if restore || alwaysWrite || m.Objects.Stat(objCtx, key(sha)) != nil {
		e = write(objCtx)
	} else {
		e = nil
	}
	endObject(size, e != nil)
	if e != nil {
		return store.Attachment{}, false, fmt.Errorf("%w: %v", ErrObjectStore, e)
	}
	x := store.Attachment{SHA256: sha, SizeBytes: size, MIME: mime, OriginalName: name, CreatedBy: client, RefKind: kind, RefID: id, ObjectLocation: ObjectLocation(m.Config)}
	if restore {
		x.Restore = generation
	}
	return commitSpanned(x)
}
func (m *Manager) Get(ctx context.Context, sha string) (store.Attachment, io.ReadCloser, error) {
	if !m.Enabled {
		return store.Attachment{}, nil, ErrDisabled
	}
	x, ok, e := m.Store.GetAttachment(ctx, sha)
	if e != nil {
		return x, nil, e
	}
	if !ok {
		return x, nil, store.ErrAttachmentNotFound
	}
	if e = archived(x); e != nil {
		return x, nil, e
	}
	r, e := m.Objects.Get(ctx, key(sha))
	if e != nil {
		return x, nil, fmt.Errorf("%w: %v", ErrObjectStore, e)
	}
	if e = m.Store.RecordAttachmentGet(ctx, sha, m.Config.GetCap); e != nil {
		_ = r.Close()
		return x, nil, e
	}
	return x, r, nil
}
func (m *Manager) Presign(ctx context.Context, sha string) (string, error) {
	if !m.Enabled {
		return "", ErrDisabled
	}
	x, ok, e := m.Store.GetAttachment(ctx, sha)
	if e != nil {
		return "", e
	} else if !ok {
		return "", store.ErrAttachmentNotFound
	}
	if e = archived(x); e != nil {
		return "", e
	}
	u, e := m.Objects.Presign(ctx, key(sha), 10*time.Minute)
	if e != nil {
		return "", fmt.Errorf("%w: %v", ErrObjectStore, e)
	}
	return u, nil
}

// FormatDisposition renders one Content-Disposition value with its filename,
// falling back to the RFC 5987 form when the quoted-string form cannot carry
// the name.
func FormatDisposition(kind, filename string) string {
	disposition := mime.FormatMediaType(kind, map[string]string{"filename": filename})
	if disposition == "" {
		disposition = kind + "; filename*=UTF-8''" + url.PathEscape(filename)
	}
	return disposition
}

// DefaultSizeCheckTimeout bounds one ObjectSizes call. It is well under the
// CLI's 20 seconds for a request, so a silent store is answered by name.
const DefaultSizeCheckTimeout = 8 * time.Second

// ObjectSizes asks the object store for the size of each content address, one
// HEAD each and all at once: S3 has no call for several. An address the store
// does not hold is absent from the result. Any other failure, and a store that
// has not answered for all of them within the time limit, is an error. No
// object is read.
func (m *Manager) ObjectSizes(ctx context.Context, shas []string) (map[string]int64, error) {
	if !m.Enabled {
		return nil, ErrDisabled
	}
	limit := m.SizeCheckTimeout
	if limit <= 0 {
		limit = DefaultSizeCheckTimeout
	}
	ctx, cancel := context.WithTimeout(ctx, limit)
	defer cancel()
	type answer struct {
		sha  string
		size int64
		err  error
	}
	// Buffered, so a HEAD that outlives the limit never blocks on its answer.
	answers := make(chan answer, len(shas))
	slots := make(chan struct{}, sizeCheckParallel)
	for _, sha := range shas {
		if !store.ValidSHA256(sha) {
			return nil, errors.New("invalid attachment sha")
		}
		go func() {
			select {
			case slots <- struct{}{}:
			case <-ctx.Done():
				answers <- answer{sha: sha, err: ctx.Err()}
				return
			}
			defer func() { <-slots }()
			info, err := m.Objects.Head(ctx, key(sha))
			answers <- answer{sha: sha, size: info.Size, err: err}
		}()
	}
	out := make(map[string]int64, len(shas))
	for range shas {
		select {
		case a := <-answers:
			switch {
			case a.err == nil:
				out[a.sha] = a.size
			case !errors.Is(a.err, ErrObjectNotFound):
				return nil, fmt.Errorf("%w: %v", ErrObjectStore, a.err)
			}
		case <-ctx.Done():
			return nil, fmt.Errorf("%w: %v", ErrObjectStore, ctx.Err())
		}
	}
	return out, nil
}

// sizeCheckParallel caps the HEADs one ObjectSizes call has in flight.
const sizeCheckParallel = 20

// Attachment reads one hot attachment row without opening or signing its
// object. Archived and missing rows keep the same errors as the signing
// paths.
func (m *Manager) Attachment(ctx context.Context, sha string) (store.Attachment, error) {
	if !m.Enabled {
		return store.Attachment{}, ErrDisabled
	}
	x, ok, err := m.Store.GetAttachment(ctx, sha)
	if err != nil {
		return store.Attachment{}, err
	} else if !ok {
		return store.Attachment{}, store.ErrAttachmentNotFound
	}
	if err = archived(x); err != nil {
		return x, err
	}
	return x, nil
}

// PresignDownload signs a hot object URL with the browser's download filename.
// ttl is the object-store URL's own lifetime; callers choose it because a
// short /f/ link must not sign past its remaining seconds while the console
// keeps ten minutes.
func (m *Manager) PresignDownload(ctx context.Context, sha, disposition string, ttl time.Duration) (string, error) {
	if !m.Enabled {
		return "", ErrDisabled
	}
	x, ok, err := m.Store.GetAttachment(ctx, sha)
	if err != nil {
		return "", err
	} else if !ok {
		return "", store.ErrAttachmentNotFound
	}
	if err = archived(x); err != nil {
		return "", err
	}
	objects, ok := m.Objects.(interface {
		PresignDownload(context.Context, string, time.Duration, string) (string, error)
	})
	if !ok {
		return "", errors.New("object store does not support response disposition")
	}
	u, err := objects.PresignDownload(ctx, key(sha), ttl, disposition)
	if err != nil {
		return "", fmt.Errorf("%w: %v", ErrObjectStore, err)
	}
	return u, nil
}
func (m *Manager) List(ctx context.Context, ref string, limit int) ([]store.Attachment, error) {
	if !m.Enabled {
		return nil, ErrDisabled
	}
	if ref == "" {
		return m.Store.ListAttachments(ctx, "", "", limit)
	}
	k, id, e := parseListRef(ref)
	if e != nil {
		return nil, e
	}
	return m.Store.ListAttachments(ctx, k, id, limit)
}
func (m *Manager) Usage(ctx context.Context) (store.AttachmentUsage, error) {
	if !m.Enabled {
		return store.AttachmentUsage{}, ErrDisabled
	}
	return m.Store.AttachmentUsage(ctx)
}

// parseListRef is ParseRef plus the ref kinds only a read may name: the
// previous release still writes ref_kind 'checkpoint' rows during the
// blue-green overlap, and the List filter must keep reading them. Upload paths
// call ParseRef, so a new checkpoint ref is still refused.
func parseListRef(ref string) (string, string, error) {
	if v, ok := strings.CutPrefix(ref, "checkpoint:"); ok {
		return "checkpoint", v, nil
	}
	return ParseRef(ref)
}
func ParseRef(ref string) (string, string, error) {
	if ref == "" || ref == "none" {
		return "none", "", nil
	}
	if v, ok := strings.CutPrefix(ref, "document:"); ok {
		return "document", v, nil
	}
	if v, ok := strings.CutPrefix(ref, "memory:"); ok {
		return "memory", v, nil
	}
	if v, ok := strings.CutPrefix(ref, "task:"); ok {
		if !store.ValidTaskRefID(v) {
			return "", "", errors.New("task ref id must be a positive decimal task id, such as task:12")
		}
		return "task", v, nil
	}
	return "", "", errors.New("ref must be document:<key>, memory:<agent>/<name>, or task:<id>")
}
