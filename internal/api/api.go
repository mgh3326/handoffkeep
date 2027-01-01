// Package api is the one application core used by HTTP, CLI proxies, and MCP.
package api

import (
	"bytes"
	"context"
	"crypto/rand"
	"crypto/sha256"
	"crypto/subtle"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"os"
	"reflect"
	"regexp"
	"runtime/debug"
	"strconv"
	"strings"
	"time"

	"github.com/mgh3326/handoffkeep/internal/attachments"
	"github.com/mgh3326/handoffkeep/internal/filelink"
	"github.com/mgh3326/handoffkeep/internal/guard"
	"github.com/mgh3326/handoffkeep/internal/store"
	"github.com/mgh3326/handoffkeep/internal/telemetry"
	"github.com/mgh3326/handoffkeep/internal/youtrack"
)

type Service struct {
	Store       *store.Store
	Attachments *attachments.Manager
	// FileLinks is the serve process's in-memory short-link table. Nil keeps
	// attachment_get_url on the object-store URL and leaves /f/ unregistered.
	FileLinks *filelink.Links
	// Dots backs the /v1/dots/results routes; nil uses Store.
	Dots DotsResultStore
	// ArchiveLinks backs the /v1/attachments/archive-links routes; nil uses
	// Store.
	ArchiveLinks ArchiveLinkStore
	// Probe answers GET /readyz instead of Store when set (tests use it).
	Probe ConnectionProber
	// YouTrack answers /v1/search from YouTrack when SearchBackend is
	// "youtrack". Nil returns ErrSearchUnavailable when SearchBackend is "youtrack".
	YouTrack *youtrack.Service
	// SearchBackend is "youtrack" to answer /v1/search from YouTrack exclusively
	// (no PostgreSQL fallback; returns ErrSearchUnavailable if YouTrack is nil).
	// When unset or "postgres", /v1/search uses Store.Search.
	// Scope "ctx" always searches Store.SearchCtx.
	SearchBackend string
}

// DotsResultStore lists dots results and records their adoption.
type DotsResultStore interface {
	ListDotsResults(ctx context.Context, taskID int64, issue string, limit int) ([]store.DotsResult, error)
	SetDotsAdoption(ctx context.Context, id int64, by string, in store.DotsAdoptionInput) (store.DotsResult, bool, error)
	ListDotsResultsWithoutUse(ctx context.Context, lane string) ([]store.DotsResultUse, error)
}

func (s Service) dotsResults() DotsResultStore {
	if s.Dots != nil {
		return s.Dots
	}
	return s.Store
}

var decisionResolverRE = regexp.MustCompile(`^[A-Za-z0-9._-]{1,64}$`)
var decodeFieldRE = regexp.MustCompile(`^[A-Za-z0-9_]{1,64}$`)

// DecisionResolveInput records an answer made outside the web console and
// closes the matching open decision. It is shared by the HTTP route and the
// authenticated remote client payload.
type DecisionResolveInput struct {
	Type     string `json:"type"`
	ID       int64  `json:"id"`
	By       string `json:"by"`
	Answer   string `json:"answer"`
	Note     string `json:"note,omitempty"`
	NoInject bool   `json:"no_inject,omitempty"`
	// NoJob is the caller-stated reason recorded when the resolve lands a
	// task without claimed_by + refs.job_id back in claimed.
	NoJob string `json:"no_job,omitempty"`
}

func validDecisionResolveText(value string, required bool) bool {
	if required && strings.TrimSpace(value) == "" {
		return false
	}
	if value == "" {
		return true
	}
	for _, r := range value {
		if r <= 0x1f || (r >= 0x7f && r <= 0x9f) {
			return false
		}
	}
	return true
}

func decisionEventID(prefix string) (string, error) {
	b := make([]byte, 4)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return prefix + hex.EncodeToString(b), nil
}

// ResolveDecision writes a lane event before transitioning a task, preserving
// the same durable ordering as the web decision-answer route.
func (s Service) ResolveDecision(ctx context.Context, input DecisionResolveInput) (store.RelayEvent, error) {
	if (input.Type != "task" && input.Type != "escalation" && input.Type != "lane") || input.ID < 1 || !decisionResolverRE.MatchString(input.By) || !validDecisionResolveText(input.Answer, true) || !validDecisionResolveText(input.Note, false) || !validDecisionResolveText(input.NoJob, false) {
		return store.RelayEvent{}, errors.New("invalid decision resolve")
	}

	lane := ""
	if input.Type == "task" {
		task, found, err := s.Store.GetTask(ctx, input.ID)
		if err != nil {
			return store.RelayEvent{}, err
		}
		if !found {
			return store.RelayEvent{}, store.ErrTaskNotFound
		}
		// Disposition items are answered only by the operator's Access-authenticated
		// web route; a bearer token identifies a machine, not the operator, and
		// By is a free string. Refuse before any lane event is written.
		if task.Refs.Disposition != nil {
			return store.RelayEvent{}, store.ErrDispositionOperatorOnly
		}
		if !task.AwaitingDecision {
			return store.RelayEvent{}, store.ErrTaskConflict
		}
		// An open structured request is closed with tasks decision-resolve,
		// which records the answer on that request_id. Resolving it here
		// would unblock the task and leave the request open.
		if task.Refs.DecisionRequest != nil && task.Refs.DecisionRequest.Status == store.DecisionRequestOpen {
			return store.RelayEvent{}, store.ErrDecisionRequestOpen
		}
		// Validate the no-job reason before the lane event below commits:
		// a reason the transition would reject (secret-looking content)
		// must not leave a resolved answer queued behind a refused task.
		if _, err = store.CheckTaskNoJob(input.NoJob); err != nil {
			return store.RelayEvent{}, err
		}
		lane = task.Lane
	} else {
		var events []store.RelayEvent
		var err error
		if input.Type == "escalation" {
			events, err = s.Store.ListOpenEscalations(ctx, 1000)
		} else {
			events, err = s.Store.ListOpenLaneDecisions(ctx, 1000)
		}
		if err != nil {
			return store.RelayEvent{}, err
		}
		for _, event := range events {
			if event.ID == input.ID {
				lane = event.OwnerLane
				break
			}
		}
		if lane == "" {
			return store.RelayEvent{}, store.ErrTaskConflict
		}
	}

	prefix := "[decision]"
	if input.Type == "lane" {
		prefix = "[decision-answered]"
	}
	text := fmt.Sprintf("%s #%d: %s (from %s)", prefix, input.ID, input.Answer, input.By)
	if input.Note != "" {
		text += " — " + input.Note
	}
	if !validDecisionResolveText(text, true) {
		return store.RelayEvent{}, errors.New("invalid decision response")
	}
	eventID, err := decisionEventID(fmt.Sprintf("cli-decision-%s-%d-", input.Type, input.ID))
	if err != nil {
		return store.RelayEvent{}, err
	}
	event, _, err := s.Store.AppendRelayEvent(ctx, store.RelayEvent{Kind: "lane.event", OwnerLane: lane, EventID: eventID, Text: text})
	if err != nil {
		return store.RelayEvent{}, err
	}
	if input.NoInject {
		event, err = s.Store.MarkRelayEventDelivered(ctx, event.ID, "resolve", input.By)
		if err != nil {
			return store.RelayEvent{}, err
		}
	}
	if input.Type == "task" {
		note := input.Answer
		if input.Note != "" {
			note += " — " + input.Note
		}
		note += " — resolved by " + input.By
		// The answer clears the awaiting_decision flag and keeps the work
		// state, so resuming enters no started state and needs no job link.
		// noJob was already validated before the lane event was written.
		if _, err := s.Store.ClearAwaitingDecision(ctx, input.ID, input.By, note); err != nil {
			return store.RelayEvent{}, err
		}
	}
	return event, nil
}

func (s Service) PutDocument(ctx context.Context, client string, x store.Document) (store.Document, bool, error) {
	x.CreatedBy = client
	return s.Store.PutDocument(ctx, x)
}
func (s Service) GetDocument(ctx context.Context, key string) (store.Document, bool, error) {
	return s.Store.GetDocument(ctx, key)
}
func (s Service) GetDocumentByID(ctx context.Context, id int64) (store.Document, bool, error) {
	return s.Store.GetDocumentByID(ctx, id)
}
func (s Service) ListDocuments(ctx context.Context, prefix, kind, session string, task int64, afterID *int64, limit int) ([]store.Document, *int64, error) {
	xs, err := s.Store.ListDocuments(ctx, prefix, kind, session, task, afterID, limit)
	if err != nil {
		return nil, nil, err
	}
	var last int64
	if len(xs) > 0 {
		last = xs[len(xs)-1].ID
	}
	return xs, nextAfterID(afterID, len(xs), limit, last), nil
}
func (s Service) Search(ctx context.Context, q, scope, session string, limit int) ([]store.SearchResult, error) {
	page, err := s.SearchPage(ctx, q, scope, session, limit)
	return page.Results, err
}

// SearchPage is Search with the page-level deadline state, which /v1/search and
// the MCP search tool report beside the rows.
func (s Service) SearchPage(ctx context.Context, q, scope, session string, limit int) (store.SearchPage, error) {
	if scope == "ctx" {
		rows, err := s.Store.SearchCtx(ctx, q, session, limit)
		return store.SearchPage{Results: rows}, err
	}
	if s.SearchBackend == youtrackSearchBackend || s.YouTrack != nil {
		if s.YouTrack == nil {
			return store.SearchPage{}, store.ErrSearchUnavailable
		}
		return s.YouTrack.SearchPage(ctx, q, scope, session, limit)
	}
	rows, err := s.Store.Search(ctx, q, scope, session, limit)
	return storeSearchPage(rows), err
}

// storeSearchPage is the page of the hk search's rows: a row marked partial or
// timed out marks the page.
func storeSearchPage(rows []store.SearchResult) store.SearchPage {
	page := store.SearchPage{Results: rows}
	for _, row := range rows {
		page.Partial = page.Partial || row.Partial
		page.TimedOut = page.TimedOut || row.TimedOut
	}
	return page
}

// SearchBody is the /v1/search response. partial and timed_out appear only
// when part of the search missed the deadline, so an incomplete page reads
// differently from a complete one; rows keep their own fields.
func SearchBody(page store.SearchPage) map[string]any {
	body := map[string]any{"results": page.Results}
	if page.Partial {
		body["partial"] = true
	}
	if page.TimedOut {
		body["timed_out"] = true
	}
	return body
}

// youtrackSearchBackend is the HANDOFFKEEP_SEARCH_BACKEND value that selects
// the YouTrack search backend.
const youtrackSearchBackend = "youtrack"

// AllowedAttachmentTypes lists the types this server accepts now, for the MCP
// tool descriptions. It is empty when attachments are off.
func (s Service) AllowedAttachmentTypes() []string {
	if s.Attachments == nil || !s.Attachments.Enabled {
		return nil
	}
	return s.Attachments.Config.AllowedMIMETypes()
}

func (s Service) PutAttachment(ctx context.Context, client, name, mime, ref string, body []byte) (store.Attachment, bool, error) {
	if s.Attachments == nil {
		return store.Attachment{}, false, attachments.ErrDisabled
	}
	return s.Attachments.Put(ctx, client, name, mime, ref, body)
}
func (s Service) GetAttachment(ctx context.Context, sha string) (store.Attachment, io.ReadCloser, error) {
	if s.Attachments == nil {
		return store.Attachment{}, nil, attachments.ErrDisabled
	}
	return s.Attachments.Get(ctx, sha)
}
func (s Service) AttachmentURL(ctx context.Context, sha string) (string, error) {
	if s.Attachments == nil {
		return "", attachments.ErrDisabled
	}
	return s.Attachments.Presign(ctx, sha)
}

// FileLinksEnabled reports whether this serve process mints short download
// links. /v1 intentionally keeps AttachmentURL's object-store answer either
// way; the MCP tool uses AttachmentToolURL.
func (s Service) FileLinksEnabled() bool {
	return s.FileLinks != nil
}

// AttachmentToolURL is attachment_get_url's URL. With short links configured
// it validates the row, then mints an in-memory link; a full table falls back
// to the ordinary object-store URL, exactly as the attachment contract says.
// The boolean says whether url is a short link.
func (s Service) AttachmentToolURL(ctx context.Context, sha string) (string, bool, error) {
	if s.Attachments == nil {
		return "", false, attachments.ErrDisabled
	}
	if s.FileLinks == nil {
		u, err := s.AttachmentURL(ctx, sha)
		return u, false, err
	}
	if _, err := s.Attachments.Attachment(ctx, sha); err != nil {
		return "", false, err
	}
	u, short, err := s.FileLinks.Create(sha)
	if err != nil {
		return "", false, err
	}
	if !short {
		u, err = s.AttachmentURL(ctx, sha)
		return u, false, err
	}
	return u, true, nil
}

// AttachmentArchiveCandidates pages the blobs the archiver may copy out. It
// answers in mode off too: the dry run that must precede the canary reads it.
func (s Service) AttachmentArchiveCandidates(ctx context.Context, limit int, after string) ([]store.AttachmentArchiveCandidate, string, error) {
	if s.Attachments == nil {
		return nil, "", attachments.ErrDisabled
	}
	return s.Attachments.Candidates(ctx, limit, after)
}

// RecordAttachmentArchive records one verified archive copy, and in mode on
// deletes the hot object.
func (s Service) RecordAttachmentArchive(ctx context.Context, sha, location string, size int64) (store.AttachmentArchive, error) {
	if s.Attachments == nil {
		return store.AttachmentArchive{}, attachments.ErrDisabled
	}
	return s.Attachments.Archive(ctx, sha, location, size)
}
func (s Service) ListAttachments(ctx context.Context, ref string, limit int) ([]store.Attachment, error) {
	if s.Attachments == nil {
		return nil, attachments.ErrDisabled
	}
	return s.Attachments.List(ctx, ref, limit)
}
func (s Service) AttachmentUsage(ctx context.Context) (store.AttachmentUsage, error) {
	if s.Attachments == nil {
		return store.AttachmentUsage{}, attachments.ErrDisabled
	}
	return s.Attachments.Usage(ctx)
}
func (s Service) BeginAttachmentUpload(ctx context.Context, client, name, mime string, size int64, sha, ref string) (attachments.UploadTicket, error) {
	if s.Attachments == nil {
		return attachments.UploadTicket{}, attachments.ErrDisabled
	}
	return s.Attachments.BeginUpload(ctx, client, name, mime, size, sha, ref)
}
func (s Service) CompleteAttachmentUpload(ctx context.Context, client, id string) (store.Attachment, bool, error) {
	if s.Attachments == nil {
		return store.Attachment{}, false, attachments.ErrDisabled
	}
	return s.Attachments.CompleteUpload(ctx, client, id)
}
func (s Service) CreateTask(ctx context.Context, client string, x store.Task, check store.DuplicateCheck) (store.Task, error) {
	x.CreatedBy = client
	return s.Store.CreateTaskChecked(ctx, x, check)
}
func (s Service) ClaimTask(ctx context.Context, id int64, by, jobID, noJob string) (store.Task, error) {
	return s.Store.ClaimTask(ctx, id, by, jobID, noJob)
}

func (s Service) RebindTaskJob(ctx context.Context, id int64, fromJob, toJob, by, reason string) (store.Task, error) {
	return s.Store.RebindTaskJob(ctx, id, fromJob, toJob, by, reason)
}

func (s Service) CreateDisposition(ctx context.Context, client string, x store.DispositionInput) (store.Task, bool, error) {
	x.CreatedBy = client
	return s.Store.CreateDisposition(ctx, x)
}
func (s Service) DispositionSummary(ctx context.Context, asOf time.Time) (store.DispositionSummary, error) {
	return s.Store.DispositionSummary(ctx, asOf)
}
func (s Service) ApplyDisposition(ctx context.Context, id int64, client, note string) (store.Task, error) {
	return s.Store.ApplyDisposition(ctx, id, client, note)
}
func (s Service) ReopenTask(ctx context.Context, id int64, client, reason string) (store.Task, error) {
	return s.Store.ReopenTask(ctx, id, client, reason)
}
func (s Service) ReturnTaskFromClosedChanges(ctx context.Context, id int64, client, reason string) (store.Task, bool, error) {
	return s.Store.ReturnTaskFromClosedChanges(ctx, id, client, reason)
}
func (s Service) TransitionTask(ctx context.Context, id int64, to, client, note string, refs *store.TaskRefs, noJob string) (store.Task, error) {
	return s.TransitionTaskWith(ctx, id, client, store.TransitionInput{To: to, Note: note, Refs: refs, NoJob: noJob})
}

// TransitionTaskWith is TransitionTask with the options a plain call cannot
// carry, such as the duplicate_of target.
func (s Service) TransitionTaskWith(ctx context.Context, id int64, client string, in store.TransitionInput) (store.Task, error) {
	in.By = client
	return s.Store.TransitionTaskWith(ctx, id, in)
}

// SetTaskParent sets or clears a task's parent.
func (s Service) SetTaskParent(ctx context.Context, id int64, parent *int64, client string) (store.Task, bool, error) {
	return s.Store.SetTaskParent(ctx, id, parent, client)
}

// AddTaskRelation adds an edge from the task to another.
func (s Service) AddTaskRelation(ctx context.Context, id int64, kind string, other int64, client string) (bool, error) {
	return s.Store.AddTaskRelation(ctx, id, kind, other, client)
}

// RemoveTaskRelation archives an edge.
func (s Service) RemoveTaskRelation(ctx context.Context, id int64, kind string, other int64, client string) (bool, error) {
	return s.Store.RemoveTaskRelation(ctx, id, kind, other, client)
}
func (s Service) RelaneTask(ctx context.Context, id int64, to, client, note string, allowNewLane bool) (store.Task, bool, error) {
	return s.Store.RelaneTask(ctx, id, to, client, note, allowNewLane)
}
func (s Service) SetTaskProject(ctx context.Context, id int64, project, client, note string) (store.Task, bool, error) {
	return s.Store.SetTaskProject(ctx, id, project, client, note)
}
func (s Service) SetTaskArea(ctx context.Context, id int64, area *string, client, note string) (store.Task, bool, error) {
	return s.Store.SetTaskArea(ctx, id, area, client, note)
}
func (s Service) SetTaskPriority(ctx context.Context, id int64, priority int, client, note string) (store.Task, bool, error) {
	return s.Store.SetTaskPriorityDirect(ctx, id, priority, client, note)
}

// SetTaskCloseRule sets a task's close rule, auto or explicit (hk 5112).
func (s Service) SetTaskCloseRule(ctx context.Context, id int64, rule, client, note string) (store.Task, bool, error) {
	return s.Store.SetTaskCloseRule(ctx, id, rule, client, note)
}
func (s Service) ListTaskProjects(ctx context.Context) ([]string, error) {
	return s.Store.ListTaskProjects(ctx)
}
func (s Service) AddTaskProject(ctx context.Context, client, name string) (bool, string, error) {
	created, err := s.Store.AddTaskProject(ctx, name, client)
	if err != nil {
		return false, "", err
	}
	youtrack, err := s.Store.TaskProjectYouTrackState(ctx, name)
	if err != nil {
		return false, "", err
	}
	return created, youtrack, nil
}
func (s Service) ListTasks(ctx context.Context, lane, state, parentLane string, project, area *string, limit int) ([]store.Task, error) {
	return s.Store.ListTasks(ctx, lane, state, parentLane, project, area, limit)
}
func (s Service) ListTasksPage(ctx context.Context, lane, state, parentLane string, project, area *string, afterID int64, limit int) ([]store.Task, error) {
	return s.Store.ListTasksPage(ctx, lane, state, parentLane, project, area, afterID, limit)
}

// ExportTasks returns a consistent task snapshot and stamps the serving
// build's VCS revision into the source object. The revision is the binary's
// embedded stamp; "unknown" is emitted rather than invented when it is absent.
func (s Service) ExportTasks(ctx context.Context, lane, state, parentLane string, project *string, limit int) (store.TaskExport, error) {
	out, err := s.Store.ExportTasks(ctx, lane, state, parentLane, project, limit)
	if err != nil {
		return out, err
	}
	out.Source = store.TaskExportSource{VCSRevision: "unknown"}
	if info, ok := readBuildInfo(); ok {
		for _, setting := range info.Settings {
			if setting.Key == "vcs.revision" {
				out.Source.VCSRevision = setting.Value
			}
		}
	}
	return out, nil
}
func (s Service) GetTask(ctx context.Context, id int64) (store.Task, bool, error) {
	return s.Store.GetTask(ctx, id)
}
func (s Service) AppendRelayEvent(ctx context.Context, x store.RelayEvent) (store.RelayEvent, bool, error) {
	return s.Store.AppendRelayEvent(ctx, x)
}
func (s Service) MarkRelayEventDelivered(ctx context.Context, id int64, machine, pane string) (store.RelayEvent, error) {
	return s.Store.MarkRelayEventDelivered(ctx, id, machine, pane)
}
func (s Service) ListRelayEvents(ctx context.Context, lane, kind string, undelivered bool, afterID int64, limit int) ([]store.RelayEvent, error) {
	return s.Store.ListRelayEventsPage(ctx, lane, kind, undelivered, afterID, limit)
}
func (s Service) ListBenchReps(ctx context.Context, profile, grade, effort string, afterID *int64, limit int) ([]store.BenchRep, error) {
	return s.Store.ListBenchReps(ctx, profile, grade, effort, afterID, limit)
}
func (s Service) UpsertBenchReps(ctx context.Context, client string, xs []store.BenchRep) ([]int64, error) {
	for i := range xs {
		xs[i].CreatedBy = client
	}
	return s.Store.UpsertBenchReps(ctx, xs)
}
func (s Service) PatchBenchRepOutcome(ctx context.Context, id int64, p store.BenchRepOutcomePatch) (store.BenchRep, error) {
	return s.Store.PatchBenchRepOutcome(ctx, id, p)
}
func (s Service) ListBenchGrades(ctx context.Context) ([]store.BenchGrade, error) {
	return s.Store.ListBenchGrades(ctx)
}
func (s Service) UpsertBenchGrades(ctx context.Context, client string, xs []store.BenchGrade) (int, error) {
	for i := range xs {
		xs[i].DecidedBy = client
	}
	return s.Store.UpsertBenchGrades(ctx, xs)
}
func (s Service) ListBenchCatalog(ctx context.Context, pool string, includeRetired bool) ([]store.BenchCatalogEntry, error) {
	return s.Store.ListBenchCatalog(ctx, pool, includeRetired)
}

// UpsertBenchCatalog deliberately does not overwrite DecidedBy with the
// authenticated client: the field records which decision produced the row,
// and the caller is always the operator anyway.
func (s Service) UpsertBenchCatalog(ctx context.Context, xs []store.BenchCatalogEntry) (int, error) {
	return s.Store.UpsertBenchCatalog(ctx, xs)
}

type Tokens map[string]string

// QuotaAccounts maps an authenticated client id to the quota account keys it
// may write: publish observations, lease and release. A client absent from
// the map, or a key absent from its scope, is refused with 403. The mapping
// lives in the server auth file: optional HANDOFFKEEP_QUOTA_<CLIENT> lines
// hold a comma-separated grant list next to the client's
// HANDOFFKEEP_TOKEN_<CLIENT> credential. Each entry is an exact account key
// ("pool:fingerprint"), a bare pool name granting every account key of that
// pool, or "*" granting every account key. Reads are not scoped by it.
type QuotaAccounts map[string]map[string]bool

func LoadTokens(path string) (Tokens, QuotaAccounts, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, nil, err
	}
	out := Tokens{}
	grants := QuotaAccounts{}
	var retiredImportGrants []string
	for _, line := range strings.Split(string(b), "\n") {
		line = strings.TrimSpace(line)
		if line == "" || strings.HasPrefix(line, "#") {
			continue
		}
		k, v, ok := strings.Cut(line, "=")
		if id, isQuota := strings.CutPrefix(k, "HANDOFFKEEP_QUOTA_"); isQuota {
			// A bad quota line is loud but never fatal: an auth-file typo
			// must not stop the server. Token lines stay strict. This runs
			// before the generic guard so an empty value or a missing '='
			// is also a skipped grant, not a startup failure.
			var keys []string
			valid := ok && v != "" && id != ""
			for _, key := range strings.Split(v, ",") {
				if !valid {
					break
				}
				key = strings.TrimSpace(key)
				if key != "*" && !store.ValidQuotaKey(key) && !store.ValidQuotaPool(key) {
					valid = false
					break
				}
				keys = append(keys, key)
			}
			if !valid {
				fmt.Fprintf(os.Stderr, "handoffkeep: ignoring invalid quota grant line %q\n", line)
				continue
			}
			set := grants[id]
			if set == nil {
				set = map[string]bool{}
				grants[id] = set
			}
			for _, key := range keys {
				set[key] = true
			}
			continue
		}
		// Host grant lines are parsed by LoadHostGrants, which logs and
		// skips a bad one; they are never a token and never fatal here.
		if strings.HasPrefix(k, hostGrantPrefix) {
			continue
		}
		// Job-owner grant lines are parsed by LoadJobOwnerGrants (hk 7169); a
		// bad one is logged and skipped there, never a token error here.
		if strings.HasPrefix(k, jobOwnerGrantPrefix) {
			continue
		}
		// Import read grants (HANDOFFKEEP_IMPORT_READONLY_*) were removed with
		// the /v1/import feed. A grant still naming a live token would widen
		// that token to every route, so it is checked once the tokens are
		// known below; a grant for no live token is ignored.
		if id, isGrant := strings.CutPrefix(k, "HANDOFFKEEP_IMPORT_READONLY_"); isGrant {
			retiredImportGrants = append(retiredImportGrants, id)
			continue
		}
		if !ok || v == "" {
			return nil, nil, errors.New("invalid HANDOFFKEEP_AUTH_FILE")
		}
		id, isToken := strings.CutPrefix(k, "HANDOFFKEEP_TOKEN_")
		if !isToken {
			return nil, nil, errors.New("invalid HANDOFFKEEP_AUTH_FILE")
		}
		if id == "" {
			return nil, nil, errors.New("invalid token client id")
		}
		if _, duplicate := out[id]; duplicate {
			return nil, nil, errors.New("ambiguous auth identity")
		}
		digest := sha256.Sum256([]byte(v))
		for _, existing := range out {
			other := sha256.Sum256([]byte(existing))
			if subtle.ConstantTimeCompare(digest[:], other[:]) == 1 {
				return nil, nil, errors.New("ambiguous auth identity")
			}
		}
		out[id] = v
	}
	if len(out) == 0 {
		return nil, nil, errors.New("HANDOFFKEEP_AUTH_FILE contains no tokens")
	}
	// Refuse to start rather than silently turn an import-only client into a
	// full bearer credential. The operator deletes the grant and the token.
	for _, id := range retiredImportGrants {
		if _, live := out[id]; live {
			return nil, nil, fmt.Errorf("HANDOFFKEEP_IMPORT_READONLY_%s is retired (the /v1/import feed was removed): delete that line and revoke HANDOFFKEEP_TOKEN_%s; it would otherwise grant full access", id, id)
		}
	}
	for id := range grants {
		if _, ok := out[id]; !ok {
			fmt.Fprintf(os.Stderr, "handoffkeep: ignoring HANDOFFKEEP_QUOTA_ grants for unknown client %q\n", id)
			delete(grants, id)
		}
	}
	return out, grants, nil
}

func (t Tokens) Client(r *http.Request) (string, bool) {
	header := r.Header.Get("Authorization")
	if !strings.HasPrefix(header, "Bearer ") || len(header) == len("Bearer ") {
		return "", false
	}
	digest := sha256.Sum256([]byte(strings.TrimPrefix(header, "Bearer ")))
	client := ""
	for id, want := range t {
		other := sha256.Sum256([]byte(want))
		if subtle.ConstantTimeCompare(digest[:], other[:]) == 1 {
			client = id
		}
	}
	return client, client != ""
}

type Server struct {
	Service Service
	Tokens  Tokens
	// QuotaAccounts scopes quota writes; a nil map refuses every account.
	QuotaAccounts QuotaAccounts
	// HostGrants binds a client to the host ids it may act for. A client with
	// no entry may act for no host (see HostGrants.Allows).
	HostGrants HostGrants
	// JobOwners lets a client write the owner fence of a job on a host it has
	// no host grant for (see jobUpdateAllowed). A nil map grants no one.
	JobOwners JobOwnerGrants
	// UI is independently authenticated by Cloudflare Access. A nil UI leaves
	// the route unregistered so deployments without complete Access settings
	// fail closed with the standard ServeMux 404.
	UI http.Handler
	// ClientRevisions records each authenticated client's CLI revision from
	// its User-Agent and reports it on GET /metrics. Nil records nothing.
	ClientRevisions *ClientRevisions
	// RequestMetrics holds the process-memory HTTP request series written after
	// the existing series on /metrics. Nil writes none.
	RequestMetrics *telemetry.RequestMetrics
}

func (s Server) Handler() http.Handler {
	m := http.NewServeMux()
	m.HandleFunc("GET /healthz", healthz)
	ready := newReadyzCheck(s.Service)
	m.HandleFunc("GET /readyz", ready.serve)
	m.HandleFunc("GET /v1/search", s.search)
	m.HandleFunc("PUT /v1/translations", s.translationsPut)
	m.HandleFunc("GET /v1/translations/missing", s.translationsMissing)
	m.HandleFunc("GET /v1/sync/delta", s.syncDelta)
	m.HandleFunc("GET /v1/ledger", s.ledger)
	m.HandleFunc("POST /v1/ledger/ack", s.ledgerAck)
	m.HandleFunc("GET /v1/documents", s.documents)
	m.HandleFunc("GET /v1/yt/ops", s.ytOps)
	m.HandleFunc("POST /v1/yt/ops/{id}/resolve", s.ytOpsResolve)
	m.HandleFunc("GET /v1/yt/authority", s.ytAuthority)
	m.HandleFunc("POST /v1/yt/authority", s.ytAuthoritySet)
	m.HandleFunc("GET /v1/yt/links/status", s.ytLinksStatus)
	m.HandleFunc("POST /v1/documents/prune", s.docPrune)
	m.HandleFunc("/v1/documents/{key...}", s.document)
	m.HandleFunc("PUT /v1/attachments", s.attachmentPut)
	m.HandleFunc("GET /v1/attachments", s.attachments)
	m.HandleFunc("GET /v1/attachments/archive-candidates", s.attachmentArchiveCandidates)
	m.HandleFunc("GET /v1/attachments/archive-links", s.attachmentArchiveLinks)
	m.HandleFunc("POST /v1/attachments/archive-links", s.attachmentArchiveLinksRecord)
	m.HandleFunc("GET /v1/attachments/{sha}", s.attachment)
	m.HandleFunc("POST /v1/attachments/{sha}/archive", s.attachmentArchive)
	m.HandleFunc("POST /v1/attachments/uploads", s.attachmentUploadBegin)
	m.HandleFunc("POST /v1/attachments/uploads/{id}/complete", s.attachmentUploadComplete)
	m.HandleFunc("GET /v1/usage", s.usage)
	m.HandleFunc("GET /v1/capabilities", s.capabilityList)
	m.HandleFunc("GET /metrics", s.metrics)
	m.HandleFunc("POST /v1/tasks", s.tasksCreate)
	m.HandleFunc("POST /v1/intake", s.intake)
	m.HandleFunc("POST /v1/ticket-sets", s.ticketSetsCreate)
	m.HandleFunc("GET /v1/triage", s.triageList)
	m.HandleFunc("GET /v1/tasks", s.tasksList)
	m.HandleFunc("GET /v1/tasks/search", s.tasksSearch)
	m.HandleFunc("GET /v1/tasks/export", s.tasksExport)
	m.HandleFunc("GET /v1/tasks/sweep", s.tasksSweepPreview)
	m.HandleFunc("GET /v1/tasks/drift", s.tasksDrift)
	m.HandleFunc("POST /v1/tasks/settle-merged", s.tasksSettleMerged)
	m.HandleFunc("POST /v1/tasks/hygiene", s.tasksHygiene)
	m.HandleFunc("POST /v1/task-events", s.taskEvents)
	m.HandleFunc("GET /v1/projects/{name}/frontier", s.projectFrontier)
	m.HandleFunc("GET /v1/changes", s.changesList)
	m.HandleFunc("POST /v1/changes/{id}/merge-flow", s.changeMergeFlow)
	m.HandleFunc("POST /v1/changes/verifications", s.changeVerification)
	m.HandleFunc("PUT /v1/changes/state", s.changeStatePut)
	m.HandleFunc("PUT /v1/changes/checks", s.changeChecksPut)
	m.HandleFunc("PUT /v1/changes/threads", s.changeThreadsPut)
	m.HandleFunc("PUT /v1/changes/findings", s.changeFindingsPut)
	m.HandleFunc("PUT /v1/changes/gate", s.changeGatePut)
	m.HandleFunc("POST /v1/changes/batch", s.changeBatch)
	m.HandleFunc("GET /v1/changes/one", s.changeOne)
	m.HandleFunc("GET /v1/changes/unreconciled", s.changeUnreconciled)
	m.HandleFunc("GET /v1/deploy-services", s.deployServicesList)
	m.HandleFunc("PUT /v1/deploy-services/{name}", s.deployServiceWrite)
	m.HandleFunc("POST /v1/deploy-services/{name}/deactivate", s.deployServiceWrite)
	m.HandleFunc("GET /v1/tasks/projects", s.taskProjectsList)
	m.HandleFunc("POST /v1/tasks/projects", s.taskProjectsCreate)
	m.HandleFunc("GET /v1/tasks/projects/owners", s.projectOwnersList)
	m.HandleFunc("GET /v1/tasks/projects/{project}/owner", s.projectOwner)
	m.HandleFunc("PUT /v1/tasks/projects/{project}/owner", s.projectOwner)
	m.HandleFunc("GET /v1/tasks/projects/{project}/metadata", s.projectMetadata)
	m.HandleFunc("PUT /v1/tasks/projects/{project}/metadata", s.projectMetadata)
	m.HandleFunc("PATCH /v1/tasks/projects/{project}/metadata", s.projectMetadata)
	m.HandleFunc("GET /v1/check-runs", s.checkRuns)
	m.HandleFunc("POST /v1/check-runs", s.checkRuns)
	m.HandleFunc("GET /v1/check-runs/{number}", s.checkRuns)
	m.HandleFunc("PUT /v1/check-runs/{number}", s.checkRuns)
	m.HandleFunc("GET /v1/check-runs/due", s.checkRunDue)
	m.HandleFunc("PUT /v1/check-runs/due", s.checkRunDue)
	m.HandleFunc("POST /v1/web-builds", s.webBuildsAdd)
	m.HandleFunc("GET /v1/web-builds", s.webBuildsList)
	m.HandleFunc("GET /v1/web-builds/{id}", s.webBuildGet)
	m.HandleFunc("PUT /v1/web-builds/{id}/state", s.webBuildState)
	m.HandleFunc("PUT /v1/web-builds/{id}/address", s.webBuildAddress)
	m.HandleFunc("GET /v1/milestones", s.milestonesList)
	m.HandleFunc("POST /v1/milestones", s.milestoneCreate)
	m.HandleFunc("PATCH /v1/milestones/{milestone}", s.milestonePatch)
	m.HandleFunc("GET /v1/tasks/states", s.taskStates)
	m.HandleFunc("GET /v1/tasks/states/snapshot", s.taskStatesSnapshot)
	m.HandleFunc("PUT /v1/tasks/{id}/spawn", s.taskSpawnPut)
	m.HandleFunc("POST /v1/tasks/{id}/waits", s.taskWaitAdd)
	m.HandleFunc("POST /v1/tasks/{id}/waits/{wait}/clear", s.taskWaitClear)
	m.HandleFunc("GET /v1/waits", s.waitsList)
	m.HandleFunc("POST /v1/lanes/{lane}/looks", s.laneLook)
	m.HandleFunc("GET /v1/tasks/{id}", s.task)
	m.HandleFunc("POST /v1/tasks/{id}/claim", s.taskClaim)
	m.HandleFunc("POST /v1/tasks/{id}/rebind", s.taskRebind)
	m.HandleFunc("POST /v1/tasks/{id}/transition", s.taskTransition)
	m.HandleFunc("POST /v1/tasks/{id}/parent", s.taskParent)
	m.HandleFunc("POST /v1/tasks/{id}/relations", s.taskRelationAdd)
	m.HandleFunc("POST /v1/tasks/{id}/relations/remove", s.taskRelationRemove)
	m.HandleFunc("GET /v1/dots/results", s.dotsResultsList)
	m.HandleFunc("GET /v1/dots/inbox-reads", s.dotsInboxReads)
	m.HandleFunc("POST /v1/dots/requests", s.dotsRequestCreate)
	m.HandleFunc("POST /v1/dots/requests/{id}/cancel", s.dotsRequestCancel)
	m.HandleFunc("POST /v1/dots/results/{id}/adoption", s.dotsAdoption)
	m.HandleFunc("POST /v1/dots/answer", s.dotsAnswer)
	m.HandleFunc("POST /v1/tasks/{id}/reopen", s.taskReopen)
	m.HandleFunc("POST /v1/tasks/{id}/return-closed", s.taskReturnClosed)
	m.HandleFunc("POST /v1/tasks/{id}/project", s.taskProject)
	m.HandleFunc("POST /v1/tasks/{id}/area", s.taskArea)
	m.HandleFunc("POST /v1/tasks/{id}/priority", s.taskPriority)
	m.HandleFunc("POST /v1/tasks/{id}/close-rule", s.taskCloseRule)
	m.HandleFunc("POST /v1/tasks/{id}/milestone", s.taskMilestone)
	m.HandleFunc("GET /v1/task-areas", s.taskAreasList)
	m.HandleFunc("POST /v1/tasks/relane", s.tasksRelane)
	m.HandleFunc("POST /v1/tasks/{id}/decision-request", s.taskDecisionRequest)
	m.HandleFunc("POST /v1/tasks/{id}/decision-request/resolve", s.taskDecisionResolve)
	m.HandleFunc("POST /v1/decision-requests/new-task", s.newTaskDecisionRequest)
	m.HandleFunc("POST /v1/tasks/{id}/orders", s.taskOrderCreate)
	m.HandleFunc("GET /v1/tasks/{id}/orders", s.taskOrdersList)
	m.HandleFunc("POST /v1/task-orders/{order}/ack", s.taskOrderAck)
	m.HandleFunc("POST /v1/task-orders/{order}/request", s.taskOrderRequest)
	m.HandleFunc("POST /v1/task-orders/{order}/withdraw", s.taskOrderWithdraw)
	m.HandleFunc("POST /v1/tasks/dispositions", s.dispositionCreate)
	m.HandleFunc("GET /v1/tasks/dispositions/summary", s.dispositionSummary)
	m.HandleFunc("POST /v1/tasks/dispositions/{id}/apply", s.dispositionApply)
	m.HandleFunc("GET /v1/tasks/{id}/comments", s.taskCommentsList)
	m.HandleFunc("POST /v1/tasks/{id}/comments", s.taskCommentCreate)
	m.HandleFunc("GET /v1/tasks/{id}/doc-refs", s.taskDocRefsList)
	m.HandleFunc("POST /v1/tasks/{id}/doc-refs", s.taskDocRefAdd)
	m.HandleFunc("DELETE /v1/tasks/{id}/doc-refs", s.taskDocRefRemove)
	m.HandleFunc("POST /v1/decisions/resolve", s.decisionResolve)
	m.HandleFunc("POST /v1/decisions/record", s.decisionRecordSession)
	m.HandleFunc("GET /v1/decisions/deliveries/hygiene", s.decisionDeliveryHygiene)
	m.HandleFunc("GET /v1/decision-requests", s.decisionRecordsList)
	m.HandleFunc("GET /v1/decision-requests/sources", s.decisionSources)
	m.HandleFunc("POST /v1/decision-requests/{id}/snooze", s.decisionRecordSnooze)
	m.HandleFunc("POST /v1/relay/events", s.relayEventsCreate)
	m.HandleFunc("POST /v1/relay/events/{id}/delivered", s.relayEventDelivered)
	m.HandleFunc("GET /v1/relay/events", s.relayEventsList)
	m.HandleFunc("POST /v1/placements", s.placementCreate)
	m.HandleFunc("GET /v1/placements", s.placementsList)
	m.HandleFunc("POST /v1/jobs", s.jobClaim)
	m.HandleFunc("GET /v1/jobs", s.jobsList)
	m.HandleFunc("GET /v1/job-skills", s.jobSkillsReport)
	m.HandleFunc("GET /v1/jobs/{job}", s.jobGet)
	m.HandleFunc("PUT /v1/jobs/{job}", s.jobUpdate)
	m.HandleFunc("GET /v1/quota/accounts/{key}/latest", s.quotaLatest)
	m.HandleFunc("GET /v1/quota/accounts/{key}/observations", s.quotaObservationHistory)
	m.HandleFunc("PUT /v1/quota/accounts/{key}/observation", s.quotaPut)
	m.HandleFunc("POST /v1/quota/accounts/{key}/lease", s.quotaLease)
	m.HandleFunc("DELETE /v1/quota/accounts/{key}/lease", s.quotaRelease)
	m.HandleFunc("GET /v1/quota/presence", s.quotaPresenceList)
	m.HandleFunc("PUT /v1/quota/presence", s.quotaPresencePut)
	m.HandleFunc("GET /v1/bench/reps", s.benchRepsList)
	m.HandleFunc("PUT /v1/bench/reps", s.benchRepsPut)
	m.HandleFunc("PATCH /v1/bench/reps/{id}", s.benchRepPatch)
	m.HandleFunc("GET /v1/bench/grades", s.benchGradesList)
	m.HandleFunc("PUT /v1/bench/grades", s.benchGradesPut)
	m.HandleFunc("GET /v1/bench/catalog", s.benchCatalogList)
	m.HandleFunc("PUT /v1/bench/catalog", s.benchCatalogPut)
	m.HandleFunc("PUT /v1/chat/questions/{id}", s.chatQuestionPut)
	m.HandleFunc("GET /v1/chat/questions/{id}", s.chatQuestionGet)
	m.HandleFunc("POST /v1/chat/questions", s.chatQuestionPost)
	m.HandleFunc("POST /v1/chat/questions/{id}/transition", s.chatQuestionTransition)
	m.HandleFunc("GET /v1/chat/questions", s.chatQuestionsList)
	m.HandleFunc("POST /v1/chat/messages", s.chatMessageCreate)
	m.HandleFunc("GET /v1/chat/messages", s.chatMessagesList)
	m.HandleFunc("POST /v1/chat/messages/{id}/delivered", s.chatMessageDelivered)
	m.HandleFunc("POST /v1/chat/messages/{id}/failed", s.chatMessageFailed)
	m.HandleFunc("POST /v1/assistant/outbox/applied", s.assistantOutboxApplied)
	if s.UI != nil {
		m.Handle("/ui", s.UI)
		m.Handle("/ui/", s.UI)
		m.Handle("/{$}", s.UI)
	}
	return v1Handler{mux: m}
}

// v1Handler serves the /v1 surface. Its Handler method reports the route a
// request dispatches to without serving it, the way *http.ServeMux does, so
// telemetry can key the head sampling decision on the route before the request
// starts (telemetry.routePattern follows any value with this method).
type v1Handler struct {
	mux *http.ServeMux
}

func (h v1Handler) ServeHTTP(w http.ResponseWriter, r *http.Request) {
	h.mux.ServeHTTP(w, r)
}

// Handler reports the route ServeHTTP would dispatch to, without serving it.
func (h v1Handler) Handler(r *http.Request) (http.Handler, string) {
	return h.mux.Handler(r)
}

// readBuildInfo is a variable so tests can stamp a VCS-tagged build info.
var readBuildInfo = debug.ReadBuildInfo

// healthz is the unauthenticated liveness probe. Beyond "status":"ok" it
// reports the binary's embedded VCS stamp so a deploy can verify which commit
// is serving without shelling out to `strings` on the binary. The vcs_* keys
// are absent when the binary was built without VCS stamping (e.g. from a
// source export or with -buildvcs=false).
func healthz(w http.ResponseWriter, r *http.Request) {
	out := map[string]string{"status": "ok"}
	if info, ok := readBuildInfo(); ok {
		for _, setting := range info.Settings {
			switch setting.Key {
			case "vcs.revision":
				out["vcs_revision"] = setting.Value
			case "vcs.time":
				out["vcs_time"] = setting.Value
			case "vcs.modified":
				out["vcs_modified"] = setting.Value
			}
		}
	}
	jsonOut(w, http.StatusOK, out)
}

// clientKey carries the authenticated client id on a request context so logs
// on the error path can name the caller.
type clientKey struct{}

func withClient(ctx context.Context, id string) context.Context {
	return context.WithValue(ctx, clientKey{}, id)
}

// clientOf returns the client id auth stored on ctx, or "" before auth ran.
func clientOf(ctx context.Context) string {
	id, _ := ctx.Value(clientKey{}).(string)
	return id
}

func (s Server) auth(w http.ResponseWriter, r *http.Request) (string, bool) {
	id, ok := s.Tokens.Client(r)
	if !ok {
		writeError(w, http.StatusUnauthorized, "unauthorized")
	}
	if ok {
		*r = *r.WithContext(withClient(r.Context(), id))
		s.ClientRevisions.observe(id, r.UserAgent())
	}
	return id, ok
}

// pathID parses the int64 path value named key. It is the one id parser for
// routes; callers decide what range is valid.
func pathID(r *http.Request, key string) (int64, error) {
	return strconv.ParseInt(r.PathValue(key), 10, 64)
}

func (s Server) tasksCreate(w http.ResponseWriter, r *http.Request) {
	client, ok := s.auth(w, r)
	if !ok {
		return
	}
	defer r.Body.Close()
	// link and new answer the duplicate check; see store.CreateTaskChecked.
	var input struct {
		store.Task
		Link int64 `json:"link,omitempty"`
		New  bool  `json:"new,omitempty"`
	}
	if err := decode(r, &input, store.MaxBytes); err != nil {
		appErr(w, r, err)
		return
	}
	if err := store.CheckTaskArea(input.Area); err != nil {
		appErr(w, r, err)
		return
	}
	x, err := s.Service.CreateTask(r.Context(), client, input.Task, store.DuplicateCheck{Link: input.Link, New: input.New})
	if err != nil {
		appErr(w, r, err)
		return
	}
	jsonOut(w, http.StatusCreated, x)
}

func (s Server) tasksList(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.auth(w, r); !ok {
		return
	}
	limit, ok := taskLimit(w, r, 20, 1000, "invalid_context")
	if !ok {
		return
	}
	if r.URL.Query().Has("change") {
		// change is exclusive: any other filter next to it is a mistake, not
		// an intersection.
		changeID, parseErr := strconv.ParseInt(r.URL.Query().Get("change"), 10, 64)
		if parseErr != nil || changeID < 1 {
			writeParamError(w, http.StatusBadRequest, "invalid_context", "change", "a positive integer")
			return
		}
		for _, other := range []string{"lane", "state", "parent_lane", "project", "area", "stalled", "after_id", "milestone"} {
			if r.URL.Query().Has(other) {
				writeParamError(w, http.StatusBadRequest, "invalid_context", "change", "change only, no other filters")
				return
			}
		}
		xs, err := s.Service.ListTasksFiltered(r.Context(), store.TaskQuery{ChangeID: &changeID, Limit: limit})
		if err != nil {
			appErr(w, r, err)
			return
		}
		// Echoed like project: an old server that drops the parameter would
		// answer with every task.
		jsonOut(w, http.StatusOK, map[string]any{"tasks": xs, "change": changeID})
		return
	}
	lane, state, parentLane := r.URL.Query().Get("lane"), r.URL.Query().Get("state"), r.URL.Query().Get("parent_lane")
	if lane != "" && !store.ValidProjectName(lane) {
		writeParamError(w, http.StatusBadRequest, "invalid_context", "lane", paramAllowedNames)
		return
	}
	if state != "" {
		if _, ok := store.ParseStateFilter(state); !ok {
			writeParamError(w, http.StatusBadRequest, "invalid_context", "state", store.AcceptedStateNames())
			return
		}
	}
	if parentLane != "" && !store.ValidProjectName(parentLane) {
		writeParamError(w, http.StatusBadRequest, "invalid_context", "parent_lane", paramAllowedNames)
		return
	}
	var project *string
	if r.URL.Query().Has("project") {
		v := r.URL.Query().Get("project")
		project = &v
		if v != "" && !store.ValidProjectName(v) {
			writeParamError(w, http.StatusBadRequest, "invalid_context", "project", paramAllowedNames)
			return
		}
	}
	var area *string
	if r.URL.Query().Has("area") {
		v := r.URL.Query().Get("area")
		area = &v
	}
	// Refuse an unknown area before the store is consulted, so the 400 does
	// not depend on a database round trip.
	if area != nil && *area != "" {
		if err := store.CheckTaskArea(area); err != nil {
			reason, _ := strings.CutPrefix(err.Error(), store.ErrTaskAreaUnknown.Error()+": ")
			writeParamError(w, http.StatusBadRequest, "invalid_request", "area", store.TaskAreas(), reason)
			return
		}
	}
	var stalled bool
	if r.URL.Query().Has("stalled") {
		v, err := strconv.ParseBool(r.URL.Query().Get("stalled"))
		if err != nil {
			writeParamError(w, http.StatusBadRequest, "invalid_context", "stalled", "true,false")
			return
		}
		stalled = v
	}
	var milestone *int64
	if r.URL.Query().Has("milestone") {
		id, parseErr := strconv.ParseInt(r.URL.Query().Get("milestone"), 10, 64)
		if parseErr != nil || id < 1 {
			writeParamError(w, http.StatusBadRequest, "invalid_context", "milestone", "a positive integer")
			return
		}
		milestone = &id
	}
	var xs []store.Task
	var err error
	switch {
	case stalled || milestone != nil:
		q := store.TaskQuery{Lane: lane, State: state, ParentLane: parentLane, Project: project, Area: area, Stalled: stalled, MilestoneID: milestone, Limit: limit}
		if r.URL.Query().Has("after_id") {
			afterID, ok := taskCursor(w, r, "after_id", "invalid_context")
			if !ok {
				return
			}
			q.AfterID = &afterID
		}
		xs, err = s.Service.ListTasksFiltered(r.Context(), q)
	case r.URL.Query().Has("after_id"):
		afterID, ok := taskCursor(w, r, "after_id", "invalid_context")
		if !ok {
			return
		}
		xs, err = s.Service.ListTasksPage(r.Context(), lane, state, parentLane, project, area, afterID, limit)
	default:
		xs, err = s.Service.ListTasks(r.Context(), lane, state, parentLane, project, area, limit)
	}
	if err != nil {
		appErr(w, r, err)
		return
	}
	body := map[string]any{"tasks": xs}
	if project != nil {
		// Echo the requested filter so new clients can tell a filtered
		// answer from an old server that silently dropped the parameter.
		body["project"] = *project
	}
	if area != nil {
		// Same echo as project: a server that predates the filter cannot
		// echo it, which is how a client tells it from an empty result.
		body["area"] = *area
	}
	if stalled {
		// Same echo again: an old server ignores stalled=true and would
		// answer with every task.
		body["stalled"] = true
	}
	if milestone != nil {
		// And again: an old server ignores ?milestone and answers with every task.
		body["milestone"] = *milestone
	}
	jsonOut(w, http.StatusOK, body)
}

// tasksExport serves one consistent task snapshot. It reuses the existing
// bearer authentication and filter validation; it adds no credential class.
// Error bodies carry only a stable code — never task content or scope data.
func (s Server) tasksExport(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	if _, ok := s.auth(w, r); !ok {
		return
	}
	limit, ok := taskLimit(w, r, 1000, store.ExportLimitMax, "invalid_export_query")
	if !ok {
		return
	}
	lane, state, parentLane := r.URL.Query().Get("lane"), r.URL.Query().Get("state"), r.URL.Query().Get("parent_lane")
	if lane != "" && !store.ValidProjectName(lane) {
		writeParamError(w, http.StatusBadRequest, "invalid_export_query", "lane", paramAllowedNames)
		return
	}
	if state != "" {
		if _, ok := store.ParseStateFilter(state); !ok {
			writeParamError(w, http.StatusBadRequest, "invalid_export_query", "state", store.AcceptedStateNames())
			return
		}
	}
	if parentLane != "" && !store.ValidProjectName(parentLane) {
		writeParamError(w, http.StatusBadRequest, "invalid_export_query", "parent_lane", paramAllowedNames)
		return
	}
	var project *string
	if r.URL.Query().Has("project") {
		v := r.URL.Query().Get("project")
		project = &v
		if v != "" && !store.ValidProjectName(v) {
			writeParamError(w, http.StatusBadRequest, "invalid_export_query", "project", paramAllowedNames)
			return
		}
	}
	out, err := s.Service.ExportTasks(r.Context(), lane, state, parentLane, project, limit)
	if err != nil {
		if errors.Is(err, store.ErrInvalidExportQuery) {
			writeError(w, http.StatusBadRequest, "invalid_export_query")
			return
		}
		writeError(w, http.StatusInternalServerError, "export_unavailable")
		return
	}
	jsonOut(w, http.StatusOK, out)
}

func (s Server) task(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.auth(w, r); !ok {
		return
	}
	id, err := pathID(r, "id")
	if err != nil || id < 1 {
		writeError(w, http.StatusBadRequest, "invalid_context")
		return
	}
	x, found, err := s.Service.GetTask(r.Context(), id)
	if err != nil {
		appErr(w, r, err)
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "not_found")
		return
	}
	jsonOut(w, http.StatusOK, x)
}

type taskClaimInput struct {
	ClaimedBy string `json:"claimed_by"`
	JobID     string `json:"job_id"`
	// NoJob records why a claim without job_id is allowed; the claim event
	// keeps it. An empty reason is refused with task_job_required.
	NoJob string `json:"no_job,omitempty"`
}

// taskProjectsList answers the server-configured project vocabulary — the
// set tasks add --project accepts. The list is data, not code: operators
// extend it through taskProjectsCreate.
func (s Server) taskProjectsList(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.auth(w, r); !ok {
		return
	}
	names, err := s.Service.ListTaskProjects(r.Context())
	if err != nil {
		appErr(w, r, err)
		return
	}
	jsonOut(w, http.StatusOK, map[string]any{"projects": names})
}

// taskProjectsCreate extends the project vocabulary by one name. Re-adding
// an existing name is an idempotent 200 rather than a conflict. The answer
// names whether the exact youtrack_projects row has a project id and short
// name: youtrack is "mapped" or "unmapped".
func (s Server) taskProjectsCreate(w http.ResponseWriter, r *http.Request) {
	client, ok := s.auth(w, r)
	if !ok {
		return
	}
	defer r.Body.Close()
	var input struct {
		Name string `json:"name"`
	}
	if err := decode(r, &input, bodySmall); err != nil {
		appErr(w, r, err)
		return
	}
	created, youtrack, err := s.Service.AddTaskProject(r.Context(), client, input.Name)
	if err != nil {
		appErr(w, r, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	jsonOut(w, status, map[string]any{"name": input.Name, "created": created, "youtrack": youtrack})
}

// taskProject reclassifies one task inside the configured vocabulary and
// records the move as a kind='project' event — the relane-like audit trail
// for the field.
func (s Server) taskProject(w http.ResponseWriter, r *http.Request) {
	client, ok := s.auth(w, r)
	if !ok {
		return
	}
	id, err := pathID(r, "id")
	if err != nil || id < 1 {
		writeError(w, http.StatusBadRequest, "invalid_context")
		return
	}
	defer r.Body.Close()
	var input struct {
		Project  string                      `json:"project"`
		Note     string                      `json:"note"`
		Metadata *store.ProjectMetadataPatch `json:"metadata,omitempty"`
	}
	if err := decode(r, &input, bodySmall); err != nil {
		appErr(w, r, err)
		return
	}
	x, _, err := s.Service.Store.SetTaskProjectWithMetadata(r.Context(), id, input.Project, client, input.Note, input.Metadata)
	if err != nil {
		appErr(w, r, err)
		return
	}
	jsonOut(w, http.StatusOK, x)
}

// taskAreasList answers the closed area vocabulary in its code order — the
// set tasks add --area accepts. It is read only: the list changes with the
// code, never through a route.
func (s Server) taskAreasList(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.auth(w, r); !ok {
		return
	}
	jsonOut(w, http.StatusOK, map[string]any{"areas": store.TaskAreas()})
}

// taskArea tags or clears one task's area and records the change as a
// kind='area' event. The body must carry the area key: an explicit null
// clears, an absent key is a malformed request rather than a clear.
func (s Server) taskArea(w http.ResponseWriter, r *http.Request) {
	client, ok := s.auth(w, r)
	if !ok {
		return
	}
	id, err := pathID(r, "id")
	if err != nil || id < 1 {
		writeError(w, http.StatusBadRequest, "invalid_context")
		return
	}
	defer r.Body.Close()
	var input struct {
		Area json.RawMessage `json:"area"`
		Note string          `json:"note"`
	}
	if err := decode(r, &input, bodySmall); err != nil {
		appErr(w, r, err)
		return
	}
	var area *string
	switch {
	case len(input.Area) == 0:
		writeError(w, http.StatusBadRequest, "invalid_context")
		return
	case string(input.Area) != "null":
		var v string
		if err := json.Unmarshal(input.Area, &v); err != nil {
			writeError(w, http.StatusBadRequest, "invalid_context")
			return
		}
		area = &v
		if err := store.CheckTaskArea(area); err != nil {
			appErr(w, r, err)
			return
		}
	}
	x, _, err := s.Service.SetTaskArea(r.Context(), id, area, client, input.Note)
	if err != nil {
		appErr(w, r, err)
		return
	}
	jsonOut(w, http.StatusOK, x)
}

// taskPriority sets a task's priority and records the change as a metadata event (hk 3219).
func (s Server) taskPriority(w http.ResponseWriter, r *http.Request) {
	client, ok := s.auth(w, r)
	if !ok {
		return
	}
	id, err := pathID(r, "id")
	if err != nil || id < 1 {
		writeError(w, http.StatusBadRequest, "invalid_context")
		return
	}
	defer r.Body.Close()
	var input struct {
		Priority *int   `json:"priority"`
		Note     string `json:"note"`
		Reason   string `json:"reason"`
	}
	if err := decode(r, &input, bodySmall); err != nil {
		appErr(w, r, err)
		return
	}
	if input.Priority == nil {
		writeError(w, http.StatusBadRequest, "invalid_context")
		return
	}
	note := input.Note
	if note == "" {
		note = input.Reason
	}
	x, _, err := s.Service.SetTaskPriority(r.Context(), id, *input.Priority, client, note)
	if err != nil {
		appErr(w, r, err)
		return
	}
	jsonOut(w, http.StatusOK, x)
}

// taskCloseRule sets a task's close rule, auto or explicit (hk 5112). The
// store refuses any other value with invalid_close_rule.
func (s Server) taskCloseRule(w http.ResponseWriter, r *http.Request) {
	client, ok := s.auth(w, r)
	if !ok {
		return
	}
	id, err := pathID(r, "id")
	if err != nil || id < 1 {
		writeError(w, http.StatusBadRequest, "invalid_context")
		return
	}
	defer r.Body.Close()
	var input struct {
		CloseRule string `json:"close_rule"`
		Note      string `json:"note"`
	}
	if err := decode(r, &input, bodySmall); err != nil {
		appErr(w, r, err)
		return
	}
	x, _, err := s.Service.SetTaskCloseRule(r.Context(), id, input.CloseRule, client, input.Note)
	if err != nil {
		appErr(w, r, err)
		return
	}
	jsonOut(w, http.StatusOK, x)
}

func (s Server) taskClaim(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.auth(w, r); !ok {
		return
	}
	id, err := pathID(r, "id")
	if err != nil || id < 1 {
		writeError(w, http.StatusBadRequest, "invalid_context")
		return
	}
	defer r.Body.Close()
	var input taskClaimInput
	if err := decode(r, &input, bodySmall); err != nil {
		appErr(w, r, err)
		return
	}
	x, err := s.Service.ClaimTask(r.Context(), id, input.ClaimedBy, input.JobID, input.NoJob)
	if err != nil {
		appErr(w, r, err)
		return
	}
	jsonOut(w, http.StatusOK, x)
}

type taskRebindInput struct {
	FromJob string `json:"from_job"`
	ToJob   string `json:"to_job"`
	By      string `json:"by"`
	Reason  string `json:"reason"`
}

func (s Server) taskRebind(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.auth(w, r); !ok {
		return
	}
	id, err := pathID(r, "id")
	if err != nil || id < 1 {
		writeError(w, http.StatusBadRequest, "invalid_context")
		return
	}
	defer r.Body.Close()
	var input taskRebindInput
	if err := decode(r, &input, bodySmall); err != nil {
		appErr(w, r, err)
		return
	}
	x, err := s.Service.RebindTaskJob(r.Context(), id, input.FromJob, input.ToJob, input.By, input.Reason)
	if err != nil {
		appErr(w, r, err)
		return
	}
	jsonOut(w, http.StatusOK, x)
}

type taskTransitionInput struct {
	Closure  string          `json:"closure,omitempty"`
	Evidence string          `json:"evidence,omitempty"`
	To       string          `json:"to"`
	Note     string          `json:"note"`
	Refs     *store.TaskRefs `json:"refs,omitempty"`
	// NoJob records the caller-stated reason a transition may land in
	// claimed/in_progress without claimed_by + refs.job_id. Without linkage
	// an empty reason is refused with task_job_required.
	NoJob string `json:"no_job,omitempty"`
	// DuplicateOf names the task a duplicate transition points at. The
	// duplicate_of relation and the duplicate state are written together.
	DuplicateOf int64 `json:"duplicate_of,omitempty"`
	// Priority, Kind and Project set the values a task leaves triage with;
	// Set applies the triage exit to its children still in triage.
	Priority *int    `json:"priority,omitempty"`
	Kind     string  `json:"kind,omitempty"`
	Project  *string `json:"project,omitempty"`
	Set      bool    `json:"set,omitempty"`
}

func (s Server) taskTransition(w http.ResponseWriter, r *http.Request) {
	client, ok := s.auth(w, r)
	if !ok {
		return
	}
	id, err := pathID(r, "id")
	if err != nil || id < 1 {
		writeError(w, http.StatusBadRequest, "invalid_context")
		return
	}
	defer r.Body.Close()
	var input taskTransitionInput
	if err := decode(r, &input, store.MaxBytes); err != nil {
		appErr(w, r, err)
		return
	}
	x, err := s.Service.TransitionTaskWith(r.Context(), id, client, store.TransitionInput{To: input.To, Closure: input.Closure, Evidence: input.Evidence, Note: input.Note, Refs: input.Refs, NoJob: input.NoJob, DuplicateOf: input.DuplicateOf, Priority: input.Priority, Kind: input.Kind, Project: input.Project, Set: input.Set})
	if err != nil {
		appErr(w, r, err)
		return
	}
	jsonOut(w, http.StatusOK, x)
}

// taskParent sets (parent_id) or clears (null) a task's single parent. The
// link is acyclic; setting the current value changes nothing.
func (s Server) taskParent(w http.ResponseWriter, r *http.Request) {
	client, ok := s.auth(w, r)
	if !ok {
		return
	}
	id, err := pathID(r, "id")
	if err != nil || id < 1 {
		writeError(w, http.StatusBadRequest, "invalid_context")
		return
	}
	defer r.Body.Close()
	var input struct {
		ParentID *int64 `json:"parent_id"`
	}
	if err := decode(r, &input, bodySmall); err != nil {
		appErr(w, r, err)
		return
	}
	x, _, err := s.Service.SetTaskParent(r.Context(), id, input.ParentID, client)
	if err != nil {
		appErr(w, r, err)
		return
	}
	jsonOut(w, http.StatusOK, x)
}

type taskRelationInput struct {
	Kind string `json:"kind"`
	// Other is the task at the other end: the one this task blocks, is a
	// duplicate of, or relates to.
	Other int64 `json:"other"`
}

// taskRelationAdd adds a relation edge. Adding a live edge again changes
// nothing, and adding a duplicate_of edge also moves the task to duplicate.
func (s Server) taskRelationAdd(w http.ResponseWriter, r *http.Request) {
	s.taskRelationWrite(w, r, true)
}

// taskRelationRemove archives a relation edge; removing an absent one changes
// nothing.
func (s Server) taskRelationRemove(w http.ResponseWriter, r *http.Request) {
	s.taskRelationWrite(w, r, false)
}

func (s Server) taskRelationWrite(w http.ResponseWriter, r *http.Request, add bool) {
	client, ok := s.auth(w, r)
	if !ok {
		return
	}
	id, err := pathID(r, "id")
	if err != nil || id < 1 {
		writeError(w, http.StatusBadRequest, "invalid_context")
		return
	}
	defer r.Body.Close()
	var input taskRelationInput
	if err := decode(r, &input, bodySmall); err != nil {
		appErr(w, r, err)
		return
	}
	var changed bool
	if add {
		changed, err = s.Service.AddTaskRelation(r.Context(), id, input.Kind, input.Other, client)
	} else {
		changed, err = s.Service.RemoveTaskRelation(r.Context(), id, input.Kind, input.Other, client)
	}
	if err != nil {
		appErr(w, r, err)
		return
	}
	x, found, err := s.Service.GetTask(r.Context(), id)
	if err != nil {
		appErr(w, r, err)
		return
	}
	if !found {
		writeError(w, http.StatusNotFound, "not_found")
		return
	}
	jsonOut(w, http.StatusOK, map[string]any{"changed": changed, "task": x})
}

// taskDecisionRequest records a structured decision request (#618). The
// requester is the authenticated client. 201 is a new record, 200 a
// duplicate re-send returning the already recorded request_id.
func (s Server) taskDecisionRequest(w http.ResponseWriter, r *http.Request) {
	client, ok := s.auth(w, r)
	if !ok {
		return
	}
	id, err := pathID(r, "id")
	if err != nil || id < 1 {
		writeError(w, http.StatusBadRequest, "invalid_context")
		return
	}
	defer r.Body.Close()
	var input store.DecisionRequestInput
	if err := decode(r, &input, store.MaxBytes); err != nil {
		appErr(w, r, err)
		return
	}
	x, err := s.Service.Store.RecordDecisionRequest(r.Context(), id, client, input)
	if err != nil {
		appErr(w, r, err)
		return
	}
	status := http.StatusCreated
	if x.Duplicate {
		status = http.StatusOK
	}
	jsonOut(w, status, x)
}

// newTaskDecisionRequest files a decide task and records its request on it
// (`decisions ask --new-task`). A refused request files nothing; a similar
// open task refuses the whole call (see RecordDecisionRequestNewTask).
func (s Server) newTaskDecisionRequest(w http.ResponseWriter, r *http.Request) {
	client, ok := s.auth(w, r)
	if !ok {
		return
	}
	defer r.Body.Close()
	var input store.NewTaskDecisionInput
	if err := decode(r, &input, store.MaxBytes); err != nil {
		appErr(w, r, err)
		return
	}
	x, err := s.Service.Store.RecordDecisionRequestNewTask(r.Context(), client, input)
	if err != nil {
		appErr(w, r, err)
		return
	}
	jsonOut(w, http.StatusCreated, x)
}

// DecisionResolveResponse maps one ResolveDecision outcome to the HTTP status
// and body every answer route shares (hk 3061; R2 result enum):
//
//	answered              200 (a re-send also carries duplicate:true)
//	pending_confirmation  202, the request stays open
//	denied                200, the operator denied a pending attempt; the
//	                      request stays open
//	stale_revision        409 decision_request_stale
//	superseded            409 decision_request_stale, or decision_request_resolved
//	                      for a withdrawn request
//	conflict, expired     409 decision_request_resolved
//
// A 200 or 202 body is the DecisionRequestResult with its result key; a 409
// body is {"error": code, "result": result}.
func DecisionResolveResponse(out store.ResolveDecisionOutcome) (int, any) {
	switch {
	case out.Refusal != nil:
		code := "decision_request_resolved"
		if errors.Is(out.Refusal, store.ErrDecisionRequestStale) {
			code = "decision_request_stale"
		}
		return http.StatusConflict, map[string]string{"error": code, "result": out.Result}
	case out.Result == store.DecisionResultPendingConfirmation:
		return http.StatusAccepted, decisionRequestResult(out)
	}
	return http.StatusOK, decisionRequestResult(out)
}

func decisionRequestResult(out store.ResolveDecisionOutcome) store.DecisionRequestResult {
	return store.DecisionRequestResult{Task: out.Task, Request: out.Request, Duplicate: out.Duplicate, Result: out.Result, ResolutionID: out.ResolutionID, AttemptID: out.AttemptID}
}

// taskDecisionResolveInput is the bearer resolve body: the shared resolve
// input plus the session channel's claim. Channel is "" or "cli" (today's
// path) or "session" (an operator session recording the operator's words).
type taskDecisionResolveInput struct {
	store.DecisionResolveInput
	Channel       string `json:"channel,omitempty"`
	Provenance    string `json:"provenance,omitempty"`
	OperatorQuote string `json:"operator_quote,omitempty"`
	DecisionRef   string `json:"decision_ref,omitempty"`
}

// taskDecisionResolve closes the current request (answered, default_applied
// with a receipt, or withdrawn). It never changes the task state. Only the
// bearer client "operator" on the cli channel is a verified operator path;
// every other client, and the session channel, is a relay (R1).
func (s Server) taskDecisionResolve(w http.ResponseWriter, r *http.Request) {
	client, ok := s.auth(w, r)
	if !ok {
		return
	}
	id, err := pathID(r, "id")
	if err != nil || id < 1 {
		writeError(w, http.StatusBadRequest, "invalid_context")
		return
	}
	defer r.Body.Close()
	var input taskDecisionResolveInput
	if err := decode(r, &input, store.MaxBytes); err != nil {
		appErr(w, r, err)
		return
	}
	// RecordingLane is client-reported, not server-verified. A bearer client
	// is per host, not per lane, so no server-known binding ties a client to
	// the lane it names; a lane grant per client cannot verify it either.
	// Accepted risk (hk 5747, operator answer C): the only effect is that the
	// asker's notice may be suppressed for a session answer naming that lane.
	// The answer is still recorded and no state changes; the worst case is a
	// missed notice. Revisit if a lane binding ever exists.
	in := store.ResolveDecisionInput{
		TaskID: id, RequestID: input.RequestID, Kind: input.Kind, Option: input.Option, Text: input.Text,
		Receipt: input.Receipt, Responder: input.Responder, EventKey: input.EventKey,
		Provenance: input.Provenance, OperatorQuote: input.OperatorQuote, DecisionRef: input.DecisionRef,
		Actor: client, RecordingLane: input.RecordingLane,
	}
	switch input.Channel {
	case "", store.DecisionChannelCLI:
		in.Channel, in.Verified = store.DecisionChannelCLI, client == operatorClientID
	case store.DecisionChannelSession:
		in.Channel = store.DecisionChannelSession
	default:
		writeError(w, http.StatusBadRequest, "invalid_context")
		return
	}
	out, err := s.Service.Store.ResolveDecision(r.Context(), in)
	if err != nil {
		appErr(w, r, err)
		return
	}
	status, body := DecisionResolveResponse(out)
	jsonOut(w, status, body)
}

// TaskRelaneBatchMax bounds one relane request. It comfortably covers the
// triage migrations this route exists for while keeping a mistake bounded.
// Exported so the CLI can refuse an oversized batch before sending.
const TaskRelaneBatchMax = 500

type taskRelaneInput struct {
	IDs          []int64 `json:"ids"`
	To           string  `json:"to"`
	Note         string  `json:"note"`
	AllowNewLane bool    `json:"allow_new_lane,omitempty"`
}

// taskRelaneResult is one item's outcome. A failed item carries a stable
// error code; the request keeps processing the rest of the batch.
type taskRelaneResult struct {
	ID      int64       `json:"id"`
	OK      bool        `json:"ok"`
	Changed bool        `json:"changed"`
	Task    *store.Task `json:"task,omitempty"`
	Error   string      `json:"error,omitempty"`
}

// relaneErrorCode maps a store failure to the closed error vocabulary items
// report. Validation errors collapse to invalid_task_relane; unrecognized
// errors (driver faults, cancelled contexts) report internal_error rather
// than leaking internals or posing as a retry-safe validation failure.
func relaneErrorCode(err error) string {
	switch {
	case errors.Is(err, store.ErrTaskNotFound):
		return "not_found"
	case errors.Is(err, store.ErrTaskTerminal):
		return "task_terminal"
	case errors.Is(err, store.ErrTaskLaneUnknown):
		return "unknown_lane"
	case errors.Is(err, store.ErrServiceRequestConflict):
		return "service_request_conflict"
	case errors.Is(err, store.ErrTaskConflict):
		return "task_conflict"
	case errors.Is(err, youtrack.ErrUnavailable):
		return "youtrack_unavailable"
	}
	if _, ok := guard.SecretPattern(err); ok {
		return "secret_like_content"
	}
	if errors.Is(err, store.ErrInvalidTaskRelane) {
		return "invalid_task_relane"
	}
	return "internal_error"
}

// tasksRelane moves one or more tasks between lanes. It reuses the existing
// bearer write authentication — no new credential class — and each id runs in
// its own store transaction so one failure never rolls back the batch's
// other items.
func (s Server) tasksRelane(w http.ResponseWriter, r *http.Request) {
	client, ok := s.auth(w, r)
	if !ok {
		return
	}
	defer r.Body.Close()
	var input taskRelaneInput
	if err := decode(r, &input, store.MaxBytes); err != nil {
		appErr(w, r, err)
		return
	}
	if len(input.IDs) < 1 || len(input.IDs) > TaskRelaneBatchMax || strings.TrimSpace(input.To) == "" || strings.TrimSpace(input.Note) == "" {
		writeError(w, http.StatusBadRequest, "invalid_task_relane")
		return
	}
	for _, id := range input.IDs {
		if id < 1 {
			writeError(w, http.StatusBadRequest, "invalid_task_relane")
			return
		}
	}
	results := make([]taskRelaneResult, 0, len(input.IDs))
	moved, unchanged, failed, serviceConflicts := 0, 0, 0, 0
	for _, id := range input.IDs {
		task, changed, err := s.Service.RelaneTask(r.Context(), id, input.To, client, input.Note, input.AllowNewLane)
		item := taskRelaneResult{ID: id}
		if err != nil {
			if errors.Is(err, store.ErrServiceRequestConflict) {
				serviceConflicts++
			}
			item.Error = relaneErrorCode(err)
			failed++
		} else {
			item.OK = true
			item.Changed = changed
			item.Task = &task
			if changed {
				moved++
			} else {
				unchanged++
			}
		}
		results = append(results, item)
	}
	status := http.StatusOK
	if serviceConflicts == len(results) {
		status = http.StatusConflict
	}
	body := map[string]any{"results": results, "moved": moved, "unchanged": unchanged, "failed": failed}
	if status == http.StatusConflict {
		body["error"] = "service_request_conflict"
	}
	jsonOut(w, status, body)
}

func (s Server) dispositionCreate(w http.ResponseWriter, r *http.Request) {
	client, ok := s.auth(w, r)
	if !ok {
		return
	}
	defer r.Body.Close()
	var input store.DispositionInput
	if err := decode(r, &input, store.MaxBytes); err != nil {
		appErr(w, r, err)
		return
	}
	x, created, err := s.Service.CreateDisposition(r.Context(), client, input)
	if err != nil {
		appErr(w, r, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	jsonOut(w, status, map[string]any{"task": x, "created": created})
}

func (s Server) dispositionSummary(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.auth(w, r); !ok {
		return
	}
	asOf := time.Now().UTC()
	if raw := strings.TrimSpace(r.URL.Query().Get("as_of")); raw != "" {
		parsed, err := time.Parse(time.RFC3339, raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid as_of")
			return
		}
		asOf = parsed
	}
	summary, err := s.Service.DispositionSummary(r.Context(), asOf)
	if err != nil {
		appErr(w, r, err)
		return
	}
	jsonOut(w, http.StatusOK, summary)
}

func (s Server) dispositionApply(w http.ResponseWriter, r *http.Request) {
	client, ok := s.auth(w, r)
	if !ok {
		return
	}
	id, err := pathID(r, "id")
	if err != nil || id < 1 {
		writeError(w, http.StatusBadRequest, "invalid id")
		return
	}
	defer r.Body.Close()
	var input struct {
		Note string `json:"note"`
	}
	if err := decode(r, &input, store.MaxBytes); err != nil {
		appErr(w, r, err)
		return
	}
	x, err := s.Service.ApplyDisposition(r.Context(), id, client, input.Note)
	if err != nil {
		appErr(w, r, err)
		return
	}
	jsonOut(w, http.StatusOK, x)
}

func (s Server) decisionResolve(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.auth(w, r); !ok {
		return
	}
	defer r.Body.Close()
	var input DecisionResolveInput
	if err := decode(r, &input, store.MaxBytes); err != nil {
		appErr(w, r, err)
		return
	}
	event, err := s.Service.ResolveDecision(r.Context(), input)
	if err != nil {
		appErr(w, r, err)
		return
	}
	jsonOut(w, http.StatusOK, map[string]any{"event": event})
}

func (s Server) relayEventsCreate(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.auth(w, r); !ok {
		return
	}
	defer r.Body.Close()
	var x store.RelayEvent
	if err := decode(r, &x, store.MaxBytes); err != nil {
		appErr(w, r, err)
		return
	}
	x, created, err := s.Service.AppendRelayEvent(r.Context(), x)
	if err != nil {
		appErr(w, r, err)
		return
	}
	status := http.StatusOK
	if created {
		status = http.StatusCreated
	}
	jsonOut(w, status, x)
}

type relayEventDeliveryInput struct {
	Machine string `json:"machine"`
	Pane    string `json:"pane"`
}

func (s Server) relayEventDelivered(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.auth(w, r); !ok {
		return
	}
	id, err := pathID(r, "id")
	if err != nil || id < 1 {
		writeError(w, http.StatusBadRequest, "invalid_context")
		return
	}
	defer r.Body.Close()
	var input relayEventDeliveryInput
	if err := decode(r, &input, store.MaxBytes); err != nil {
		appErr(w, r, err)
		return
	}
	x, err := s.Service.MarkRelayEventDelivered(r.Context(), id, input.Machine, input.Pane)
	if err != nil {
		appErr(w, r, err)
		return
	}
	jsonOut(w, http.StatusOK, x)
}

func relayEventsLimit(r *http.Request) (int, error) {
	v := r.URL.Query().Get("limit")
	if v == "" {
		return 0, nil
	}
	limit, err := strconv.Atoi(v)
	if err != nil {
		return 0, errors.New("limit")
	}
	return limit, nil
}

// queryCursor parses the non-negative int64 cursor query parameter name
// ("after_id", "after"); absent is 0. It is the one cursor parser.
func queryCursor(r *http.Request, name string) (int64, error) {
	v := r.URL.Query().Get(name)
	if v == "" {
		return 0, nil
	}
	cursor, err := strconv.ParseInt(v, 10, 64)
	if err != nil || cursor < 0 {
		return 0, errors.New(name)
	}
	return cursor, nil
}

// nextAfterID is the cursor after one page: the last row's id when the page is
// full, nil when it is short (the end) or no cursor was requested.
func nextAfterID(afterID *int64, n, limit int, lastID int64) *int64 {
	if afterID == nil || n != limit {
		return nil
	}
	id := lastID
	return &id
}

// listBody is a list answer's body. With a cursor (afterID set) it carries
// next_after_id — the next page's cursor, null at the end, the same field
// ytOps returns — so a reader can ask for the next page. Without one the body
// is only rows: the answer an existing caller already gets.
func listBody(field string, rows any, afterID, next *int64) map[string]any {
	body := map[string]any{field: rows}
	if afterID != nil {
		body["next_after_id"] = next
	}
	return body
}

func (s Server) relayEventsList(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.auth(w, r); !ok {
		return
	}
	limit, err := relayEventsLimit(r)
	if err != nil {
		appErr(w, r, err)
		return
	}
	afterID, err := queryCursor(r, "after_id")
	if err != nil {
		appErr(w, r, err)
		return
	}
	undeliveredValue := r.URL.Query().Get("undelivered")
	undelivered := undeliveredValue == "1" || undeliveredValue == "true"
	xs, err := s.Service.ListRelayEvents(r.Context(), r.URL.Query().Get("lane"), r.URL.Query().Get("kind"), undelivered, afterID, limit)
	if err != nil {
		appErr(w, r, err)
		return
	}
	jsonOut(w, http.StatusOK, map[string]any{"events": xs})
}

const benchRequestMaxBytes = 8 << 20

type benchRepsInput struct {
	Reps []store.BenchRep `json:"reps"`
}

type benchGradesInput struct {
	Grades []store.BenchGrade `json:"grades"`
}

func benchBatchValid(n int) bool {
	return n >= 1 && n <= 1000
}

func (s Server) benchRepsList(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.auth(w, r); !ok {
		return
	}
	limit, err := queryLimit(r, 1000, 5000)
	if err != nil {
		appErr(w, r, err)
		return
	}
	var afterID *int64
	if r.URL.Query().Has("after_id") {
		id, parseErr := queryCursor(r, "after_id")
		if parseErr != nil {
			appErr(w, r, parseErr)
			return
		}
		afterID = &id
	}
	xs, err := s.Service.ListBenchReps(r.Context(), r.URL.Query().Get("profile"), r.URL.Query().Get("grade"), r.URL.Query().Get("effort"), afterID, limit)
	if err != nil {
		appErr(w, r, err)
		return
	}
	var last int64
	if len(xs) > 0 {
		last = xs[len(xs)-1].ID
	}
	jsonOut(w, http.StatusOK, listBody("reps", xs, afterID, nextAfterID(afterID, len(xs), limit, last)))
}

func (s Server) benchRepsPut(w http.ResponseWriter, r *http.Request) {
	client, ok := s.auth(w, r)
	if !ok {
		return
	}
	defer r.Body.Close()
	var input benchRepsInput
	if err := decode(r, &input, benchRequestMaxBytes); err != nil || !benchBatchValid(len(input.Reps)) {
		if err == nil {
			err = errors.New("invalid bench reps")
		}
		appErr(w, r, err)
		return
	}
	ids, err := s.Service.UpsertBenchReps(r.Context(), client, input.Reps)
	if err != nil {
		var repConflict *store.BenchRepConflictError
		if errors.As(err, &repConflict) {
			for _, c := range repConflict.Conflicts {
				log.Printf("bench_rep_conflict created_by=%s index=%d origin_id=%d conflict_server_id=%d", client, c.Index, c.OriginID, c.ServerID)
			}
		}
		appErr(w, r, err)
		return
	}
	jsonOut(w, http.StatusOK, map[string]any{"upserted": len(ids), "ids": ids})
}

// benchRepPatch fills a stored rep's outcome columns that are still unknown
// (store.PatchBenchRepOutcome). Any node token may patch.
func (s Server) benchRepPatch(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.auth(w, r); !ok {
		return
	}
	id, err := pathID(r, "id")
	if err != nil || id < 1 {
		writeError(w, http.StatusBadRequest, "invalid_context")
		return
	}
	defer r.Body.Close()
	var p store.BenchRepOutcomePatch
	if err := decode(r, &p, benchRequestMaxBytes); err != nil {
		appErr(w, r, err)
		return
	}
	x, err := s.Service.PatchBenchRepOutcome(r.Context(), id, p)
	if err != nil {
		appErr(w, r, err)
		return
	}
	jsonOut(w, http.StatusOK, x)
}

func (s Server) benchGradesList(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.auth(w, r); !ok {
		return
	}
	xs, err := s.Service.ListBenchGrades(r.Context())
	if err != nil {
		appErr(w, r, err)
		return
	}
	jsonOut(w, http.StatusOK, map[string]any{"grades": xs})
}

func (s Server) benchGradesPut(w http.ResponseWriter, r *http.Request) {
	client, ok := s.auth(w, r)
	if !ok {
		return
	}
	defer r.Body.Close()
	var input benchGradesInput
	if err := decode(r, &input, benchRequestMaxBytes); err != nil || !benchBatchValid(len(input.Grades)) {
		if err == nil {
			err = errors.New("invalid bench grades")
		}
		appErr(w, r, err)
		return
	}
	n, err := s.Service.UpsertBenchGrades(r.Context(), client, input.Grades)
	if err != nil {
		appErr(w, r, err)
		return
	}
	jsonOut(w, http.StatusOK, map[string]int{"upserted": n})
}

// operatorClientID is the reserved auth-file client id carrying the operator
// credential (HANDOFFKEEP_TOKEN_operator), the same convention panewire #68
// established with HUB_TOKEN_operator. Deployments without the entry fail
// closed: every PUT /v1/bench/catalog gets 403.
const operatorClientID = "operator"

// operatorDeskClientID is the operator-desk session's client id. It records
// the operator's catalog decisions on the operator's behalf, so it may write
// the bench catalog too (operator 2026-11-01). Every other
// client still gets operator_required.
const operatorDeskClientID = "operator-desk"

// panewireDesignClientID is the panewire design session's client id. It owns
// the bench catalog, so it writes the catalog under its
// own id instead of going through operator-desk (decision
// hk:doc decision/2026-11-08/panewire-design-catalog-writer). It gains no other
// right: quota grants, host grants and task writes are unchanged.
const panewireDesignClientID = "panewire-design"

// fleetPolicyClientID is the fleet-policy design session's catalog writer,
// admitted by routing-policy decision 21. Its token is provisioned separately.
const fleetPolicyClientID = "fleet-policy"

// benchCatalogWriter reports whether client may write the bench catalog.
func benchCatalogWriter(client string) bool {
	return client == operatorClientID || client == operatorDeskClientID || client == panewireDesignClientID || client == fleetPolicyClientID
}

type benchCatalogInput struct {
	Catalog []store.BenchCatalogEntry `json:"catalog"`
}

func (s Server) benchCatalogList(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.auth(w, r); !ok {
		return
	}
	q := r.URL.Query()
	includeRetired := q.Get("include_retired") == "1" || q.Get("include_retired") == "true"
	xs, err := s.Service.ListBenchCatalog(r.Context(), q.Get("pool"), includeRetired)
	if err != nil {
		appErr(w, r, err)
		return
	}
	jsonOut(w, http.StatusOK, map[string]any{"catalog": xs})
}

func (s Server) benchCatalogPut(w http.ResponseWriter, r *http.Request) {
	client, ok := s.auth(w, r)
	if !ok {
		return
	}
	if !benchCatalogWriter(client) {
		writeError(w, http.StatusForbidden, "operator_required")
		return
	}
	defer r.Body.Close()
	// The body is buffered so a decode failure can be re-walked to name the
	// field that failed (benchCatalogDecodeDetail); the limit matches decode().
	body, err := io.ReadAll(io.LimitReader(r.Body, int64(benchRequestMaxBytes+4096)))
	if err != nil {
		appErr(w, r, err)
		return
	}
	var input benchCatalogInput
	de := json.NewDecoder(bytes.NewReader(body))
	de.DisallowUnknownFields()
	if err := de.Decode(&input); err != nil {
		jsonOut(w, http.StatusBadRequest, map[string]string{"error": "invalid_bench_catalog_json", "detail": benchCatalogDecodeDetail(body, err)})
		return
	}
	if !benchBatchValid(len(input.Catalog)) {
		writeError(w, http.StatusBadRequest, "invalid_context")
		return
	}
	n, err := s.Service.UpsertBenchCatalog(r.Context(), input.Catalog)
	if err != nil {
		appErr(w, r, err)
		return
	}
	jsonOut(w, http.StatusOK, map[string]int{"upserted": n})
}

// benchRowFieldTypes maps each JSON field name of T to its Go type so a
// decode failure can be re-walked field by field.
func benchRowFieldTypes[T any]() map[string]reflect.Type {
	t := reflect.TypeOf(*new(T))
	m := make(map[string]reflect.Type, t.NumField())
	for i := 0; i < t.NumField(); i++ {
		if name, _, _ := strings.Cut(t.Field(i).Tag.Get("json"), ","); name != "" && name != "-" {
			m[name] = t.Field(i).Type
		}
	}
	return m
}

var benchCatalogEntryFieldTypes = benchRowFieldTypes[store.BenchCatalogEntry]()

// benchListDecodeDetail renders a bench-list PUT decode failure for the
// operator. When the decoder's own message already names the field (unknown
// fields, type mismatches) it is returned as-is; when it does not — for
// example a time.ParseError from a non-RFC3339 decided_at — the buffered
// body is re-walked to find the first field that fails. Only the field name
// and the decoder's message are reported, never row contents.
func benchListDecodeDetail[T any](body []byte, listKey string, fieldTypes map[string]reflect.Type, cause error) string {
	var typeErr *json.UnmarshalTypeError
	if errors.As(cause, &typeErr) || strings.HasPrefix(cause.Error(), "json: unknown field") {
		return cause.Error()
	}
	var raw map[string][]json.RawMessage
	if err := json.Unmarshal(body, &raw); err != nil {
		return cause.Error()
	}
	for i, row := range raw[listKey] {
		var entry T
		de := json.NewDecoder(bytes.NewReader(row))
		de.DisallowUnknownFields()
		if err := de.Decode(&entry); err != nil {
			if field := benchRowErrorField(row, fieldTypes); field != "" {
				return fmt.Sprintf("%s[%d] field %s", listKey, i, field)
			}
			return fmt.Sprintf("%s[%d]: %v", listKey, i, err)
		}
	}
	return cause.Error()
}

// benchCatalogDecodeDetail renders a catalog PUT decode failure via
// benchListDecodeDetail with the catalog envelope key.
func benchCatalogDecodeDetail(body []byte, cause error) string {
	return benchListDecodeDetail[store.BenchCatalogEntry](body, "catalog", benchCatalogEntryFieldTypes, cause)
}

// benchRowErrorField re-decodes one bench list row field by field, in
// document order, and returns `"name": <decoder message>` for the first
// field that fails against its Go type in fieldTypes. It returns "" when no
// single field explains the failure — unknown fields and type errors are
// already named by the decoder's own message.
func benchRowErrorField(row []byte, fieldTypes map[string]reflect.Type) string {
	de := json.NewDecoder(bytes.NewReader(row))
	tok, err := de.Token()
	if err != nil {
		return ""
	}
	if d, ok := tok.(json.Delim); !ok || d != '{' {
		return ""
	}
	for de.More() {
		key, err := de.Token()
		if err != nil {
			return ""
		}
		var value json.RawMessage
		if err := de.Decode(&value); err != nil {
			return ""
		}
		name, _ := key.(string)
		fieldType, ok := fieldTypes[name]
		if !ok {
			continue
		}
		if err := json.Unmarshal(value, reflect.New(fieldType).Interface()); err != nil {
			return fmt.Sprintf("%q: %v", name, err)
		}
	}
	return ""
}

// Payload caps for decode, by what the body carries. A route picks one of
// these or a store-owned limit (store.MaxBytes, benchRequestMaxBytes, ...).
const (
	bodyTiny    = 1 << 10  // an id or two and a short reason
	bodySmall   = 4 << 10  // one entity's short fields
	bodyEvent   = 16 << 10 // one external event with its references (16 review items fill ~11 KiB)
	bodyLarge   = 64 << 10 // free text or a list: descriptions, candidates
	bodyPRState = 2 << 20  // one PR-state write: ~200 checks, 100 threads and a pass of findings (hk 3198)
)

// DecodeFieldError carries the validated field name when a JSON request body
// is refused for an unknown field or a type mismatch.
type DecodeFieldError struct {
	Field string
	Err   error
}

func (e *DecodeFieldError) Error() string { return e.Err.Error() }
func (e *DecodeFieldError) Unwrap() error { return e.Err }

// decode reads one JSON request body into v. max is the payload's own byte
// cap; 4 KiB of slack covers the envelope keys around it.
func decode(r *http.Request, v any, max int) error {
	// Every route chooses one bound for this buffered decode; the extra space
	// is a fixed JSON-envelope allowance within the route's request budget.
	return decodeLimited(r.Body, v, int64(max+4096))
}

// decodeLimited is the one JSON body decoder: at most limit bytes, unknown
// fields rejected, and exactly one value with nothing after it.
func decodeLimited(body io.ReadCloser, v any, limit int64) error {
	de := json.NewDecoder(http.MaxBytesReader(nil, body, limit))
	de.DisallowUnknownFields()
	if err := de.Decode(v); err != nil {
		return decodeError(err)
	}
	if de.Decode(new(json.RawMessage)) != io.EOF {
		return errors.New("trailing data after JSON body")
	}
	return nil
}

func decodeError(err error) error {
	var field string
	const prefix = "json: unknown field "
	if strings.HasPrefix(err.Error(), prefix) {
		raw := strings.TrimPrefix(err.Error(), prefix)
		if unquoted, uerr := strconv.Unquote(raw); uerr == nil {
			field = unquoted
		} else {
			field = strings.Trim(raw, `"`)
		}
	} else {
		var typeErr *json.UnmarshalTypeError
		if errors.As(err, &typeErr) {
			field = typeErr.Field
			if idx := strings.LastIndex(field, "."); idx >= 0 {
				field = field[idx+1:]
			}
		}
	}
	if decodeFieldRE.MatchString(field) {
		return &DecodeFieldError{Field: field, Err: err}
	}
	return err
}

// paramAllowedNames is the "allowed" value for lane, parent-lane and project
// filters: they share the store's validName alphabet.
const paramAllowedNames = "1..128 chars of A-Za-z0-9._-"

// taskLimit parses ?limit= for the task routes that name their parameter on
// refusal (hk 6479). Absent means def; a non-numeric or out-of-range value
// answers code with param "limit" and allowed "1..<max>". It reports whether
// the caller may continue.
func taskLimit(w http.ResponseWriter, r *http.Request, def, max int, code string) (int, bool) {
	raw := r.URL.Query().Get("limit")
	if raw == "" {
		return def, true
	}
	n, err := strconv.Atoi(raw)
	if err != nil || n < 1 || n > max {
		writeParamError(w, http.StatusBadRequest, code, "limit", "1.."+strconv.Itoa(max))
		return 0, false
	}
	return n, true
}

// taskCursor parses the non-negative int64 cursor query parameter name for
// the task routes that name their parameter on refusal. Absent is 0.
func taskCursor(w http.ResponseWriter, r *http.Request, name, code string) (int64, bool) {
	raw := r.URL.Query().Get(name)
	if raw == "" {
		return 0, true
	}
	n, err := strconv.ParseInt(raw, 10, 64)
	if err != nil || n < 0 {
		writeParamError(w, http.StatusBadRequest, code, name, "integer >= 0")
		return 0, false
	}
	return n, true
}

func queryLimit(r *http.Request, def, max int) (int, error) {
	x := def
	if v := r.URL.Query().Get("limit"); v != "" {
		var e error
		x, e = strconv.Atoi(v)
		if e != nil || x < 1 || x > max {
			return 0, errors.New("limit")
		}
	}
	return x, nil
}
func (s Server) search(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.auth(w, r); !ok {
		return
	}
	n, e := queryLimit(r, 20, 100)
	if e != nil {
		appErr(w, r, e)
		return
	}
	page, e := s.Service.SearchPage(r.Context(), r.URL.Query().Get("q"), defaultString(r.URL.Query().Get("scope"), "all"), r.URL.Query().Get("session"), n)
	if e != nil {
		appErr(w, r, e)
		return
	}
	jsonOut(w, http.StatusOK, SearchBody(page))
}
func (s Server) documents(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.auth(w, r); !ok {
		return
	}
	// ?id=<n> fetches one document by numeric id (#551): key is the public
	// handle but callers often only have the id. A document id is never a
	// valid key, so the {key...} wildcard route cannot express this lookup.
	if r.URL.Query().Has("id") {
		raw := r.URL.Query().Get("id")
		id, e := strconv.ParseInt(raw, 10, 64)
		if e != nil || id < 1 {
			writeError(w, http.StatusBadRequest, "invalid_document_id")
			return
		}
		x, found, e := s.Service.GetDocumentByID(r.Context(), id)
		if e != nil {
			appErr(w, r, e)
			return
		}
		if !found {
			writeError(w, http.StatusNotFound, "not_found")
			return
		}
		jsonOut(w, http.StatusOK, x)
		return
	}
	n, e := queryLimit(r, 100, 1000)
	if e != nil {
		appErr(w, r, e)
		return
	}
	var task int64
	if raw := r.URL.Query().Get("task"); raw != "" {
		if task, e = strconv.ParseInt(raw, 10, 64); e != nil || task < 1 {
			writeError(w, http.StatusBadRequest, "invalid_context")
			return
		}
	}
	var afterID *int64
	if r.URL.Query().Has("after_id") {
		id, parseErr := queryCursor(r, "after_id")
		if parseErr != nil {
			appErr(w, r, parseErr)
			return
		}
		afterID = &id
	}
	xs, next, e := s.Service.ListDocuments(r.Context(), r.URL.Query().Get("prefix"), r.URL.Query().Get("kind"), r.URL.Query().Get("session"), task, afterID, n)
	if e != nil {
		appErr(w, r, e)
		return
	}
	jsonOut(w, http.StatusOK, listBody("documents", xs, afterID, next))
}
func (s Server) document(w http.ResponseWriter, r *http.Request) {
	client, ok := s.auth(w, r)
	if !ok {
		return
	}
	key := r.PathValue("key")
	if r.Method == http.MethodGet {
		x, found, e := s.Service.GetDocument(r.Context(), key)
		if e != nil {
			appErr(w, r, e)
			return
		}
		if !found {
			writeError(w, http.StatusNotFound, "not_found")
			return
		}
		jsonOut(w, http.StatusOK, x)
		return
	}
	if r.Method == http.MethodPut {
		defer r.Body.Close()
		var x store.Document
		if e := decode(r, &x, store.DocumentWireMaxBytes); e != nil {
			appErr(w, r, e)
			return
		}
		x.Key = key
		x, changed, e := s.Service.PutDocument(r.Context(), client, x)
		if e != nil {
			appErr(w, r, e)
			return
		}
		jsonOut(w, http.StatusOK, map[string]any{"document": x, "changed": changed})
		return
	}
	writeError(w, http.StatusMethodNotAllowed, "method_not_allowed")
}
func defaultString(x, d string) string {
	if x == "" {
		return d
	}
	return x
}
func (s Server) attachmentPut(w http.ResponseWriter, r *http.Request) {
	client, ok := s.auth(w, r)
	if !ok {
		return
	}
	defer r.Body.Close()
	if s.Service.Attachments == nil || !s.Service.Attachments.Enabled {
		appErr(w, r, attachments.ErrDisabled)
		return
	}
	// This buffered route has a 64 MiB server-memory budget; larger OCI-sized
	// files use the direct begin/complete upload endpoints.
	max := min(s.Service.Attachments.Config.MaxBytes, int64(64<<20))
	_, endBody := telemetry.Span(r.Context(), "attachment.body_receive")
	b, e := io.ReadAll(http.MaxBytesReader(w, r.Body, max))
	endBody(int64(len(b)), e != nil)
	if e != nil {
		appErr(w, r, attachments.ErrTooLarge)
		return
	}
	x, new, e := s.Service.PutAttachment(r.Context(), client, r.Header.Get("X-HK-Name"), r.Header.Get("Content-Type"), r.Header.Get("X-HK-Ref"), b)
	if e != nil {
		appErr(w, r, e)
		return
	}
	jsonOut(w, http.StatusCreated, map[string]any{"attachment": x, "created": new, "url": "/v1/attachments/" + x.SHA256})
}

// attachmentUploadBegin declares a direct upload and answers with a presigned
// PUT for its staging object. The bytes never pass through hk.
func (s Server) attachmentUploadBegin(w http.ResponseWriter, r *http.Request) {
	client, ok := s.auth(w, r)
	if !ok {
		return
	}
	defer r.Body.Close()
	var in struct {
		Name   string `json:"name"`
		MIME   string `json:"mime"`
		Size   int64  `json:"size"`
		SHA256 string `json:"sha256"`
		Ref    string `json:"ref,omitempty"`
	}
	if err := decode(r, &in, bodySmall); err != nil {
		appErr(w, r, err)
		return
	}
	if s.Service.Attachments == nil || !s.Service.Attachments.Enabled {
		appErr(w, r, attachments.ErrDisabled)
		return
	}
	t, e := s.Service.BeginAttachmentUpload(r.Context(), client, in.Name, in.MIME, in.Size, in.SHA256, in.Ref)
	if e != nil {
		appErr(w, r, e)
		return
	}
	jsonOut(w, http.StatusCreated, t)
}

// attachmentUploadComplete checks the staged bytes and stores them. The answer
// has the same fields as PUT /v1/attachments.
func (s Server) attachmentUploadComplete(w http.ResponseWriter, r *http.Request) {
	client, ok := s.auth(w, r)
	if !ok {
		return
	}
	defer r.Body.Close()
	if s.Service.Attachments == nil || !s.Service.Attachments.Enabled {
		appErr(w, r, attachments.ErrDisabled)
		return
	}
	x, created, e := s.Service.CompleteAttachmentUpload(r.Context(), client, r.PathValue("id"))
	if e != nil {
		appErr(w, r, e)
		return
	}
	// The answer carries the stable reference only, never a signed URL.
	jsonOut(w, http.StatusOK, map[string]any{"attachment": x, "created": created, "reference": "hk:attachment/" + x.SHA256, "lookup_path": "/v1/attachments/" + x.SHA256})
}
func (s Server) attachments(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.auth(w, r); !ok {
		return
	}
	limit := 100
	if raw := r.URL.Query().Get("limit"); raw != "" {
		n, err := strconv.Atoi(raw)
		if err != nil {
			writeError(w, http.StatusBadRequest, "invalid_context")
			return
		}
		// Unlike queryLimit, a limit below 1 is the default here: released stdio
		// clients send limit=0 today and must keep working. Above the maximum is
		// clamped.
		if n < 1 {
			n = 100
		}
		if n > 1000 {
			n = 1000
		}
		limit = n
	}
	xs, e := s.Service.ListAttachments(r.Context(), r.URL.Query().Get("ref"), limit)
	if e != nil {
		appErr(w, r, e)
		return
	}
	jsonOut(w, http.StatusOK, map[string]any{"attachments": xs})
}
func (s Server) attachment(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.auth(w, r); !ok {
		return
	}
	sha := r.PathValue("sha")
	if r.URL.Query().Get("presign") == "1" {
		u, e := s.Service.AttachmentURL(r.Context(), sha)
		if e != nil {
			if !writeArchivedAnswer(w, e) {
				appErr(w, r, e)
			}
			return
		}
		http.Redirect(w, r, u, http.StatusFound)
		return
	}
	x, body, e := s.Service.GetAttachment(r.Context(), sha)
	if e != nil {
		if errors.Is(e, store.ErrAttachmentNotFound) {
			writeError(w, http.StatusNotFound, "not_found")
			return
		}
		if writeArchivedAnswer(w, e) {
			return
		}
		appErr(w, r, e)
		return
	}
	defer body.Close()
	w.Header().Set("Content-Type", x.MIME)
	w.Header().Set("Content-Disposition", `attachment; filename="`+strings.ReplaceAll(x.OriginalName, "\"", "")+`"`)
	_, _ = io.Copy(w, body)
}

// writeArchivedAnswer answers 410 attachment_archived naming the blob and
// where the archive copy is, with its Drive link when hk knows it. It reports
// whether e was that failure.
func writeArchivedAnswer(w http.ResponseWriter, e error) bool {
	var archived *attachments.ArchivedError
	if !errors.As(e, &archived) {
		return false
	}
	body := map[string]string{"error": "attachment_archived", "sha256": archived.SHA256, "location": archived.Location}
	if archived.DriveURL != "" {
		body["drive_url"] = archived.DriveURL
	}
	jsonOut(w, http.StatusGone, body)
	return true
}

// attachmentArchiveCandidates answers the archivable blobs in sha order.
func (s Server) attachmentArchiveCandidates(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.auth(w, r); !ok {
		return
	}
	n, e := queryLimit(r, 100, 1000)
	if e != nil {
		appErr(w, r, e)
		return
	}
	xs, next, e := s.Service.AttachmentArchiveCandidates(r.Context(), n, r.URL.Query().Get("after"))
	if e != nil {
		appErr(w, r, e)
		return
	}
	jsonOut(w, http.StatusOK, map[string]any{"candidates": xs, "next": next})
}

// attachmentArchive records one archive copy the archiver verified. The body
// names where the copy is, its size and its sha; a repeat with the same
// location answers the recorded result.
func (s Server) attachmentArchive(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.auth(w, r); !ok {
		return
	}
	defer r.Body.Close()
	sha := r.PathValue("sha")
	if !store.ValidSHA256(sha) {
		writeError(w, http.StatusBadRequest, "invalid_context")
		return
	}
	var in struct {
		Location  string `json:"location"`
		SizeBytes int64  `json:"size_bytes"`
		SHA256    string `json:"sha256"`
	}
	if err := decode(r, &in, bodySmall); err != nil {
		appErr(w, r, err)
		return
	}
	// The body's sha names the record the archiver verified; it must be the
	// one in the path, which is the row this answers for.
	if in.SHA256 != sha {
		writeError(w, http.StatusConflict, "attachment_archive_mismatch")
		return
	}
	rec, e := s.Service.RecordAttachmentArchive(r.Context(), sha, in.Location, in.SizeBytes)
	if e != nil {
		appErr(w, r, e)
		return
	}
	jsonOut(w, http.StatusOK, map[string]any{"archived_at": rec.ArchivedAt, "location": rec.Location, "hot_deleted": rec.HotDeleted})
}

func (s Server) usage(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.auth(w, r); !ok {
		return
	}
	if s.Service.Attachments == nil || !s.Service.Attachments.Enabled {
		jsonOut(w, http.StatusOK, map[string]any{"attachments": "disabled"})
		return
	}
	u, e := s.Service.AttachmentUsage(r.Context())
	if e != nil {
		appErr(w, r, e)
		return
	}
	u.CapBytes = s.Service.Attachments.Config.StorageCap
	jsonOut(w, http.StatusOK, map[string]any{"attachments": "enabled", "usage": u, "cap_bytes": s.Service.Attachments.Config.StorageCap, "cap_ratio": float64(u.TotalBytes) / float64(s.Service.Attachments.Config.StorageCap)})
}
func (s Server) metrics(w http.ResponseWriter, r *http.Request) {
	if _, ok := s.auth(w, r); !ok {
		return
	}
	s.WriteMetrics(w, r)
}

// WriteMetrics writes the Prometheus payload without the bearer-token check:
// the authenticated GET /metrics route calls it after auth, and the separate
// metrics listener calls it directly. Existing series come first, then the
// process-memory request series.
func (s Server) WriteMetrics(w http.ResponseWriter, r *http.Request) {
	// The outbox gauges come from the database. A Server with no Store (tests
	// that exercise only the client-revision series) reports none.
	var outbox bytes.Buffer
	if st := s.Service.Store; st != nil {
		o, e := st.YTWriteOutboxStatus(r.Context(), time.Now())
		if e != nil {
			appErr(w, r, e)
			return
		}
		writeYTWriteOutboxMetrics(&outbox, o)
	}
	if s.Service.Attachments == nil || !s.Service.Attachments.Enabled {
		w.Header().Set("Content-Type", "text/plain; version=0.0.4")
		_, _ = w.Write([]byte("handoffkeep_attach_enabled 0\n"))
		_, _ = w.Write(outbox.Bytes())
		s.ClientRevisions.writeMetrics(w)
		if s.RequestMetrics != nil {
			s.RequestMetrics.WriteMetrics(w)
		}
		return
	}
	u, e := s.Service.AttachmentUsage(r.Context())
	if e != nil {
		appErr(w, r, e)
		return
	}
	c := s.Service.Attachments.Config
	objects, e := s.Service.Store.AttachmentObjectCount(r.Context())
	if e != nil {
		appErr(w, r, e)
		return
	}
	w.Header().Set("Content-Type", "text/plain; version=0.0.4")
	fmt.Fprintf(w, "handoffkeep_attach_bytes_total %d\nhandoffkeep_attach_bytes_archived %d\nhandoffkeep_attach_objects %d\nhandoffkeep_attach_puts_month %d\nhandoffkeep_attach_gets_month %d\nhandoffkeep_attach_cap_bytes %d\nhandoffkeep_attach_cap_ratio %.8f\n", u.TotalBytes, u.ArchivedBytes, objects, u.Puts, u.Gets, c.StorageCap, float64(u.TotalBytes)/float64(c.StorageCap))
	_, _ = w.Write(outbox.Bytes())
	s.ClientRevisions.writeMetrics(w)
	if s.RequestMetrics != nil {
		s.RequestMetrics.WriteMetrics(w)
	}
}

// taskReopen preserves the reason and authenticated identity in task history.
func (s Server) taskReopen(w http.ResponseWriter, r *http.Request) {
	client, ok := s.auth(w, r)
	if !ok {
		return
	}
	id, err := pathID(r, "id")
	if err != nil || id < 1 {
		writeError(w, http.StatusBadRequest, "invalid_context")
		return
	}
	defer r.Body.Close()
	var input struct {
		Reason string `json:"reason"`
	}
	if err := decode(r, &input, store.MaxBytes); err != nil {
		appErr(w, r, err)
		return
	}
	x, err := s.Service.ReopenTask(r.Context(), id, client, input.Reason)
	if err != nil {
		appErr(w, r, err)
		return
	}
	jsonOut(w, http.StatusOK, x)
}

// taskReturnClosed returns a reviewing task whose implements changes all
// closed to unstarted; a task that does not qualify stays unchanged.
func (s Server) taskReturnClosed(w http.ResponseWriter, r *http.Request) {
	client, ok := s.auth(w, r)
	if !ok {
		return
	}
	id, err := pathID(r, "id")
	if err != nil || id < 1 {
		writeError(w, http.StatusBadRequest, "invalid_context")
		return
	}
	defer r.Body.Close()
	var input struct {
		Reason string `json:"reason"`
	}
	if err := decode(r, &input, bodySmall); err != nil {
		appErr(w, r, err)
		return
	}
	reason := strings.TrimSpace(input.Reason)
	if reason == "" {
		writeError(w, http.StatusBadRequest, "invalid_context")
		return
	}
	x, returned, err := s.Service.ReturnTaskFromClosedChanges(r.Context(), id, client, reason)
	if err != nil {
		appErr(w, r, err)
		return
	}
	jsonOut(w, http.StatusOK, map[string]any{"task": x, "returned": returned})
}
