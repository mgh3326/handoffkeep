package ui

import (
	"encoding/json"
	"fmt"
	"io"
	"log"
	"mime"
	"net/http"
	"path"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mgh3326/handoffkeep/internal/store"
	"github.com/mgh3326/handoffkeep/internal/youtrack"
)

var boardNameRE = regexp.MustCompile(`^[A-Za-z0-9._-]{1,128}$`)
var boardAttachmentsPathRE = regexp.MustCompile(`^/ui/api/board/tasks/([1-9][0-9]{0,14})/attachments$`)
var boardReferencedAttachmentsPathRE = regexp.MustCompile(`^/ui/api/board/tasks/([1-9][0-9]{0,14})/referenced-attachments$`)

var boardStates = func() map[string]bool {
	out := make(map[string]bool, len(taskStates))
	for _, state := range taskStates {
		out[state] = true
	}
	return out
}()

// Board endpoints serve the React queue board. They are read-only, same-origin
// BFF routes: the browser never sees hub, bearer, or database credentials.
const (
	boardTasksDefaultLimit = 200
	boardTasksPageLimit    = 500
	boardDetailRepsLimit   = 500
)

type boardAttachment struct {
	SHA256    string    `json:"sha256"`
	Name      string    `json:"original_name"`
	Size      int64     `json:"size_bytes"`
	MIME      string    `json:"mime"`
	CreatedAt time.Time `json:"created_at"`
	CreatedBy string    `json:"created_by"`
	// ArchivedAt and ArchiveLocation name the Drive copy once hk has recorded
	// it. The console shows such a file as 보관됨 and does not inline it.
	ArchivedAt      *time.Time `json:"archived_at"`
	ArchiveLocation string     `json:"archive_location"`
}

type boardAttachmentsResponse struct {
	Attachments []boardAttachment `json:"attachments"`
	Truncated   bool              `json:"truncated"`
}

func (h *Handler) boardTaskAttachments(w http.ResponseWriter, r *http.Request, taskID int64) {
	if _, found, err := h.store.GetTask(r.Context(), taskID); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "internal_error")
		return
	} else if !found {
		writeJSONError(w, http.StatusNotFound, "not_found")
		return
	}
	h.writeBoardAttachments(w, r, "task", strconv.FormatInt(taskID, 10))
}

func (h *Handler) boardDocumentAttachments(w http.ResponseWriter, r *http.Request) {
	key := r.URL.Query().Get("key")
	if !validDocumentKey(key) {
		writeJSONError(w, http.StatusBadRequest, "invalid_context")
		return
	}
	if _, found, err := h.store.GetDocument(r.Context(), key); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "internal_error")
		return
	} else if !found {
		writeJSONError(w, http.StatusNotFound, "not_found")
		return
	}
	h.writeBoardAttachments(w, r, "document", key)
}

func (h *Handler) writeBoardAttachments(w http.ResponseWriter, r *http.Request, kind, ref string) {
	rows, err := h.store.ListAttachments(r.Context(), kind, ref, 101)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	truncated := len(rows) > 100
	if truncated {
		rows = rows[:100]
	}
	out := make([]boardAttachment, 0, len(rows))
	for _, row := range rows {
		out = append(out, boardAttachmentOf(row))
	}
	writeBoardJSON(w, boardAttachmentsResponse{Attachments: out, Truncated: truncated})
}

func boardAttachmentOf(row store.Attachment) boardAttachment {
	return boardAttachment{SHA256: row.SHA256, Name: row.OriginalName, Size: row.SizeBytes, MIME: row.MIME, CreatedAt: row.CreatedAt.UTC(), CreatedBy: row.CreatedBy, ArchivedAt: row.ArchivedAt, ArchiveLocation: row.ArchiveLocation}
}

// The files a service request points at, grouped by the task holding them
// (store.ReferencedAttachments).
type boardReferencedAttachment struct {
	boardAttachment
	Cited bool `json:"cited"`
}

type boardReferencedGroup struct {
	TaskID      int64                       `json:"task_id"`
	Title       string                      `json:"title"`
	Attachments []boardReferencedAttachment `json:"attachments"`
	Truncated   bool                        `json:"truncated"`
}

type boardReferencedResponse struct {
	Groups    []boardReferencedGroup `json:"groups"`
	Truncated bool                   `json:"truncated"`
}

func (h *Handler) boardTaskReferencedAttachments(w http.ResponseWriter, r *http.Request, taskID int64) {
	task, found, err := h.store.GetTask(r.Context(), taskID)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if !found {
		writeJSONError(w, http.StatusNotFound, "not_found")
		return
	}
	files, err := h.store.ReferencedAttachments(r.Context(), task)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	out := boardReferencedResponse{Groups: make([]boardReferencedGroup, 0, len(files.Groups)), Truncated: files.Truncated}
	for _, group := range files.Groups {
		list := make([]boardReferencedAttachment, 0, len(group.Attachments))
		for _, a := range group.Attachments {
			list = append(list, boardReferencedAttachment{boardAttachment: boardAttachmentOf(a.Attachment), Cited: a.Cited})
		}
		out.Groups = append(out.Groups, boardReferencedGroup{TaskID: group.TaskID, Title: group.Title, Attachments: list, Truncated: group.Truncated})
	}
	writeBoardJSON(w, out)
}

// Work-board fields are an allowlist: placement account keys, candidate
// telemetry, pane identifiers and raw verdict text never enter the browser.
type boardWorkSession struct {
	JobID  string    `json:"job_id"`
	Host   string    `json:"host"`
	Family string    `json:"family"`
	Model  string    `json:"model"`
	Role   string    `json:"role"`
	Active bool      `json:"active"`
	At     time.Time `json:"at"`
}
type boardWorkBoard struct {
	PrimaryJobID string             `json:"primary_job_id"`
	PR           string             `json:"pr"`
	HeadSHA      string             `json:"head_sha"`
	Sessions     []boardWorkSession `json:"sessions"`
}

func projectWorkBoard(board store.TaskWorkBoard) *boardWorkBoard {
	if len(board.Sessions) == 0 && board.PR == "" && board.HeadSHA == "" {
		return nil
	}
	view := &boardWorkBoard{PrimaryJobID: board.PrimaryJob(), PR: board.PR, HeadSHA: board.HeadSHA, Sessions: make([]boardWorkSession, 0, len(board.Sessions))}
	for _, session := range board.Sessions {
		if !session.Active && session.JobID != view.PrimaryJobID {
			continue
		}
		view.Sessions = append(view.Sessions, boardWorkSession{JobID: session.JobID, Host: session.Host, Family: session.Family, Model: session.Model, Role: session.Role, Active: session.Active, At: session.At.UTC()})
	}
	return view
}

type boardTask struct {
	ActiveJob    *store.ActiveJobSummary `json:"active_job,omitempty"`
	WorkBoard    *boardWorkBoard         `json:"work_board,omitempty"`
	ID           int64                   `json:"id"`
	Lane         string                  `json:"lane"`
	ParentLane   string                  `json:"parent_lane,omitempty"`
	Title        string                  `json:"title"`
	TitleKO      string                  `json:"title_ko,omitempty"`
	TitleKOStale bool                    `json:"title_ko_stale,omitempty"`
	Kind         string                  `json:"kind"`
	State        string                  `json:"state"`
	// Category is derived from State; AwaitingDecision is the flag that
	// replaced the needs_decision state. Both feed the console's views.
	Category         string `json:"category"`
	AwaitingDecision bool   `json:"awaiting_decision"`
	Stalled          bool   `json:"stalled"`
	ParentID         *int64 `json:"parent_id"`
	// Lifecycle timestamps, null until the task first reaches the stage.
	StartedAt   *time.Time     `json:"started_at"`
	CompletedAt *time.Time     `json:"completed_at"`
	CanceledAt  *time.Time     `json:"canceled_at"`
	TriagedAt   *time.Time     `json:"triaged_at"`
	Priority    int            `json:"priority"`
	ClaimedBy   string         `json:"claimed_by,omitempty"`
	CreatedBy   string         `json:"created_by"`
	CreatedAt   time.Time      `json:"created_at"`
	UpdatedAt   time.Time      `json:"updated_at"`
	Refs        store.TaskRefs `json:"refs"`
	BodyDoc     string         `json:"body_doc,omitempty"`
	// Project is null for legacy rows predating the field and for the
	// (rare) unclassified row — the console groups them as "no project".
	Project *string `json:"project"`
	// Area is the task's routing tag from the closed area vocabulary, null
	// when unset. The console shows it as a read-only label.
	Area *string `json:"area"`
	// Issue, Grade and Tier are the YouTrack issue and its 등급/티어 values,
	// set on the YouTrack-backed board only (hk 4430).
	Issue string `json:"youtrack_issue,omitempty"`
	Grade string `json:"grade,omitempty"`
	Tier  string `json:"tier,omitempty"`

	TargetService *string `json:"target_service,omitempty"`
}

type boardTasksResponse struct {
	GeneratedAt time.Time   `json:"generated_at"`
	States      []string    `json:"states"`
	Tasks       []boardTask `json:"tasks"`
	NextAfterID int64       `json:"next_after_id,omitempty"`
	Truncated   bool        `json:"truncated"`
	// Source is "youtrack" when the tasks were read from YouTrack (hk 4430).
	Source string `json:"source,omitempty"`
}

func projectBoardTask(task store.Task) boardTask {
	return boardTask{
		ID:               task.ID,
		Lane:             task.Lane,
		ParentLane:       task.ParentLane,
		TargetService:    task.TargetService,
		Title:            task.Title,
		Kind:             task.Kind,
		State:            task.State,
		Category:         task.Category,
		AwaitingDecision: task.AwaitingDecision,
		Stalled:          task.Stalled,
		ParentID:         task.ParentID,
		StartedAt:        task.StartedAt,
		CompletedAt:      task.CompletedAt,
		CanceledAt:       task.CanceledAt,
		TriagedAt:        task.TriagedAt,
		Priority:         task.Priority,
		ClaimedBy:        task.ClaimedBy,
		CreatedBy:        task.CreatedBy,
		CreatedAt:        task.CreatedAt.UTC(),
		UpdatedAt:        task.UpdatedAt.UTC(),
		Refs:             task.Refs,
		BodyDoc:          task.BodyDoc,
		Project:          task.Project,
		Area:             task.Area,
	}
}

// boardTasksTiming records each step of one board page read. The clock is
// injectable so tests can drive step durations without sleeping.
type boardTasksTiming struct {
	now      func() time.Time
	start    time.Time
	ytRan    bool
	tasksRan bool
	failed   bool
	finished bool
	yt       time.Duration
	tasks    time.Duration
	boards   time.Duration
	jobs     time.Duration
	tr       time.Duration
	total    time.Duration
	rows     int
	project  string
}

func newBoardTasksTiming(now func() time.Time) *boardTasksTiming {
	if now == nil {
		now = time.Now
	}
	return &boardTasksTiming{now: now, start: now()}
}

func (t *boardTasksTiming) stepStart() time.Time { return t.now() }
func (t *boardTasksTiming) stepSince(started time.Time) time.Duration {
	return t.now().Sub(started)
}

func (t *boardTasksTiming) finish(rows int, project string) {
	t.total = t.now().Sub(t.start)
	t.rows = rows
	t.project = project
	t.finished = true
}

func boardTasksMillis(d time.Duration) float64 {
	return float64(d) / float64(time.Millisecond)
}

// serverTiming renders one entry per step that ran, in step order. Only the
// step name and its duration leave the server; never response data values.
func (t *boardTasksTiming) serverTiming() string {
	entries := make([]string, 0, 6)
	add := func(name string, d time.Duration) {
		entries = append(entries, fmt.Sprintf("%s;dur=%.1f", name, boardTasksMillis(d)))
	}
	if t.ytRan {
		add("yt", t.yt)
	}
	if t.tasksRan {
		add("tasks", t.tasks)
	}
	add("boards", t.boards)
	add("jobs", t.jobs)
	add("tr", t.tr)
	add("total", t.total)
	return strings.Join(entries, ", ")
}

// logSlow emits one line when the whole read took at least one second.
func (t *boardTasksTiming) logSlow() {
	if t.total < time.Second {
		return
	}
	tasksMS := "-"
	if t.tasksRan {
		tasksMS = fmt.Sprintf("%.1f", boardTasksMillis(t.tasks))
	}
	failed := ""
	if t.failed {
		failed = " failed=true"
	}
	log.Printf("ui.board_tasks_slow total_ms=%.1f yt_ms=%.1f tasks_ms=%s boards_ms=%.1f jobs_ms=%.1f tr_ms=%.1f rows=%d project=%q%s",
		boardTasksMillis(t.total), boardTasksMillis(t.yt), tasksMS, boardTasksMillis(t.boards), boardTasksMillis(t.jobs), boardTasksMillis(t.tr), t.rows, t.project, failed)
}

// boardTasks pages the complete task set in stable id order. The client owns
// state grouping and priority ordering; the page size is bounded while the
// after_id cursor lets the client traverse the complete set.
func (h *Handler) boardTasks(w http.ResponseWriter, r *http.Request) {
	timing := newBoardTasksTiming(h.boardNow)
	var project string
	defer func() {
		if !timing.finished {
			timing.failed = true
			timing.finish(0, project)
		}
		timing.logSlow()
	}()
	q := r.URL.Query()
	lane := strings.TrimSpace(q.Get("lane"))
	project = strings.TrimSpace(q.Get("project"))
	state := strings.TrimSpace(q.Get("state"))
	parentLane := strings.TrimSpace(q.Get("parent_lane"))
	set, setOK := boardTaskSet(q["set"])
	var afterID int64
	if raw := strings.TrimSpace(q.Get("after_id")); raw != "" {
		parsed, err := strconv.ParseInt(raw, 10, 64)
		if err != nil || parsed < 1 {
			http.Error(w, "invalid board query", http.StatusBadRequest)
			return
		}
		afterID = parsed
	}
	limit := boardTasksDefaultLimit
	if raw := strings.TrimSpace(q.Get("limit")); raw != "" {
		parsed, err := strconv.Atoi(raw)
		if err != nil || parsed < 1 || parsed > boardTasksPageLimit {
			http.Error(w, "invalid board query", http.StatusBadRequest)
			return
		}
		limit = parsed
	}
	if project != "" && !boardNameRE.MatchString(project) {
		writeJSONError(w, http.StatusBadRequest, "invalid_context")
		return
	}
	if (lane != "" && !boardNameRE.MatchString(lane)) || (parentLane != "" && !boardNameRE.MatchString(parentLane)) || (state != "" && !boardStates[state]) || !setOK {
		http.Error(w, "invalid board query", http.StatusBadRequest)
		return
	}
	if h.ytTasks != nil {
		h.boardTasksYouTrack(w, r, timing, lane, state, parentLane, project, set, afterID, limit)
		return
	}
	var projectFilter *string
	if project != "" {
		projectFilter = &project
	}
	// One extra row distinguishes "page is full" from "result set is complete".
	timing.tasksRan = true
	stepStart := timing.stepStart()
	tasks, err := h.store.ListTasksFiltered(r.Context(), store.TaskQuery{Lane: lane, State: state, ParentLane: parentLane, Project: projectFilter, Set: set, AfterID: &afterID, Limit: limit + 1})
	timing.tasks = timing.stepSince(stepStart)
	if err != nil {
		http.Error(w, "fleet console unavailable", http.StatusInternalServerError)
		return
	}
	truncated := len(tasks) > limit
	if truncated {
		tasks = tasks[:limit]
	}
	h.writeBoardTasks(w, r, timing, tasks, truncated, project, nil)
}

// boardTaskSet reads the set parameter's values: empty ones count as absent,
// open and closed select the board's partition, and a repeated different
// value is invalid like the handler's other query values.
func boardTaskSet(values []string) (string, bool) {
	set := ""
	for _, raw := range values {
		v := strings.TrimSpace(raw)
		if v == "" {
			continue
		}
		if set != "" && v != set {
			return "", false
		}
		set = v
	}
	return set, set == "" || set == store.TaskSetOpen || set == store.TaskSetClosed
}

// boardTaskInSet reports whether a joined board task belongs to set: closed
// is a settled state that does not await a decision, open is every other
// task. It reads the state the response shows and the hk row's
// awaiting_decision, so the YouTrack path agrees with the hk one.
func boardTaskInSet(task store.Task, set string) bool {
	closed := store.IsSettledState(task.State) && !task.AwaitingDecision
	switch set {
	case store.TaskSetClosed:
		return closed
	case store.TaskSetOpen:
		return !closed
	}
	return true
}

// boardTaskChunk is how many YouTrack tasks one hk read joins; TasksByIDs
// takes at most 1000 ids.
const boardTaskChunk = 500

// boardTasksYouTrack pages the YouTrack task issues in task id order with the
// same filters and cursor as the hk read. Lane, state and project filter on
// YouTrack's values; parent_lane is hk's, and set is decided on the joined
// row. An issue whose task hk does not know is left out: its hk-only fields
// cannot be joined.
func (h *Handler) boardTasksYouTrack(w http.ResponseWriter, r *http.Request, timing *boardTasksTiming, lane, state, parentLane, project, set string, afterID int64, limit int) {
	stepStart := timing.stepStart()
	snap, err := h.ytTasks.snapshot(r.Context())
	timing.yt = timing.stepSince(stepStart)
	if err != nil {
		youTrackReadFailed(w, r, err)
		return
	}
	timing.ytRan = true
	var candidates []youtrack.TaskIssue
	for _, t := range snap.Tasks {
		if t.TaskID <= afterID || (lane != "" && t.Lane != lane) || (state != "" && t.State != state) || (project != "" && t.Project != project) {
			continue
		}
		candidates = append(candidates, t)
	}
	tasks := make([]store.Task, 0, limit+1)
	issues := map[int64]youtrack.TaskIssue{}
	for start := 0; start < len(candidates) && len(tasks) <= limit; start += boardTaskChunk {
		chunk := candidates[start:min(start+boardTaskChunk, len(candidates))]
		ids := make([]int64, 0, len(chunk))
		for _, t := range chunk {
			ids = append(ids, t.TaskID)
		}
		fetchStart := timing.stepStart()
		timing.tasksRan = true
		rows, err := h.store.TasksByIDs(r.Context(), ids)
		timing.tasks += timing.stepSince(fetchStart)
		if err != nil {
			youTrackReadFailed(w, r, err)
			return
		}
		byID := make(map[int64]store.Task, len(rows))
		for _, row := range rows {
			byID[row.ID] = row
		}
		for _, t := range chunk {
			row, ok := byID[t.TaskID]
			if !ok || (parentLane != "" && row.ParentLane != parentLane) {
				continue
			}
			joined := withYouTrackFields(row, t)
			if !boardTaskInSet(joined, set) {
				continue
			}
			tasks = append(tasks, joined)
			issues[t.TaskID] = t
			if len(tasks) > limit {
				break
			}
		}
	}
	truncated := len(tasks) > limit
	if truncated {
		tasks = tasks[:limit]
	}
	if err := h.store.MarkTasksStalled(r.Context(), tasks); err != nil {
		log.Printf("ui.board_stalled_failed err=%q", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	h.writeBoardTasks(w, r, timing, tasks, truncated, project, issues)
}

// writeBoardTasks joins hk's work board, active job and title translation to
// each task and writes the page. issues is the YouTrack issue of each task on
// the YouTrack-backed board, nil on the hk one.
func (h *Handler) writeBoardTasks(w http.ResponseWriter, r *http.Request, timing *boardTasksTiming, tasks []store.Task, truncated bool, project string, issues map[int64]youtrack.TaskIssue) {
	response := boardTasksResponse{
		GeneratedAt: time.Now().UTC(),
		States:      taskStates,
		Tasks:       make([]boardTask, 0, len(tasks)),
		Truncated:   truncated,
	}
	if issues != nil {
		response.Source = taskSourceYouTrack
	}
	stepStart := timing.stepStart()
	workBoards, err := h.store.ReadTaskWorkBoards(r.Context(), tasks)
	timing.boards = timing.stepSince(stepStart)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	ids := make([]int64, 0, len(tasks))
	for _, task := range tasks {
		ids = append(ids, task.ID)
	}
	stepStart = timing.stepStart()
	activeJobs, err := h.store.ReadActiveJobs(r.Context(), ids)
	timing.jobs = timing.stepSince(stepStart)
	if err != nil {
		log.Printf("ui.board_jobs_failed err=%q", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	titleSources := make([]store.TranslationSource, 0, len(tasks))
	for _, task := range tasks {
		titleSources = append(titleSources, store.TranslationSource{EntityID: strconv.FormatInt(task.ID, 10), Field: "title", Original: task.Title})
	}
	stepStart = timing.stepStart()
	translations, err := h.store.ListTranslations(r.Context(), "task", titleSources)
	timing.tr = timing.stepSince(stepStart)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	translatedTitles := make(map[string]store.Translation, len(translations))
	for _, translation := range translations {
		translatedTitles[translation.EntityID] = translation
	}
	for _, task := range tasks {
		row := projectBoardTask(task)
		if translation, ok := translatedTitles[strconv.FormatInt(task.ID, 10)]; ok {
			row.TitleKO = translation.Text
			row.TitleKOStale = translation.Stale
		}
		row.WorkBoard = projectWorkBoard(workBoards[task.ID])
		if job, ok := activeJobs[task.ID]; ok {
			row.ActiveJob = &job
		}
		if issue, ok := issues[task.ID]; ok {
			row.Issue, row.Grade, row.Tier = issue.IssueReadable, issue.Grade, issue.Tier
		}
		response.Tasks = append(response.Tasks, row)
		response.NextAfterID = task.ID
	}
	timing.finish(len(tasks), project)
	w.Header().Set("Server-Timing", timing.serverTiming())
	writeBoardJSON(w, response)
}

func (h *Handler) boardProjects(w http.ResponseWriter, r *http.Request) {
	projects, err := h.store.ListTaskProjects(r.Context())
	if err != nil {
		log.Printf("ui.board_projects_failed err=%q", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	owners, err := h.store.ListProjectOwners(r.Context())
	if err != nil {
		log.Printf("ui.board_projects_failed err=%q", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	// projects keeps its string array so existing readers are unchanged; owners
	// is the additive read-only view of which design session owns each project.
	writeBoardJSON(w, struct {
		Projects []string             `json:"projects"`
		Owners   []store.ProjectOwner `json:"owners"`
	}{projects, owners})
}

// boardLanes lists the lanes a relane may target: the same known set the
// store trusts for a console relane.
func (h *Handler) boardLanes(w http.ResponseWriter, r *http.Request) {
	lanes, err := h.store.ListKnownTaskLanes(r.Context())
	if err != nil {
		log.Printf("ui.board_lanes_failed err=%q", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	writeBoardJSON(w, struct {
		Lanes []string `json:"lanes"`
	}{lanes})
}

type boardJob struct {
	JobID           string             `json:"job_id"`
	Role            string             `json:"role"`
	State           string             `json:"state"`
	Host            string             `json:"host"`
	Family          string             `json:"family"`
	Profile         string             `json:"profile"`
	Model           string             `json:"model"`
	Harness         *string            `json:"harness"`
	Effort          *string            `json:"effort"`
	Skills          []store.JobSkill   `json:"skills"`
	SkillsSupported *bool              `json:"skills_supported"`
	ClaimedAt       *time.Time         `json:"claimed_at"`
	SpawnedAt       *time.Time         `json:"spawned_at"`
	ReadyAt         *time.Time         `json:"ready_at"`
	EndedAt         *time.Time         `json:"ended_at"`
	EndReason       *string            `json:"end_reason"`
	DiffStat        *store.JobDiffStat `json:"diff_stat"`
	ReportDoc       string             `json:"report_doc"`
	// Run is the readable summary of the job: what ran, why, the other
	// candidates and the result (hk 3516).
	Run store.JobRun `json:"run"`
}

type boardEvent struct {
	ID        int64           `json:"id"`
	Kind      string          `json:"kind"`
	From      string          `json:"from"`
	To        string          `json:"to"`
	By        string          `json:"by"`
	Note      string          `json:"note,omitempty"`
	NoJob     string          `json:"no_job,omitempty"`
	Field     string          `json:"field,omitempty"`
	FromValue string          `json:"from_value,omitempty"`
	ToValue   string          `json:"to_value,omitempty"`
	Refs      *store.TaskRefs `json:"refs,omitempty"`
	At        time.Time       `json:"at"`
}

type dwellSegment struct {
	State   string `json:"state"`
	Seconds int64  `json:"seconds"`
	Open    bool   `json:"open"`
}

type participantSegment struct {
	Role          *string `json:"role"`
	ModelID       *string `json:"model_id"`
	Reps          int     `json:"reps"`
	Rounds        *int    `json:"rounds"`
	BlockersFound *int    `json:"blockers_found"`
	Completed     *int    `json:"completed"`
	InputTokens   *int64  `json:"input_tokens"`
	OutputTokens  *int64  `json:"output_tokens"`
}

// boardParticipants is the exact task_ref telemetry projection. Coverage is
// an explicit state, never a guessed attribution: no reps means
// "not_collected", and an unrecorded model or role stays null rather than
// being inferred from task events, job names, or the last writer. When the
// rep query hits its bound, truncated is set and the segment totals are
// explicitly partial — they never masquerade as a complete sum.
type boardParticipants struct {
	TaskRef   string               `json:"task_ref"`
	Coverage  string               `json:"coverage"`
	Truncated bool                 `json:"truncated,omitempty"`
	Segments  []participantSegment `json:"segments"`
}

type boardDocument struct {
	Key         string `json:"key"`
	Kind        string `json:"kind"`
	OriginClass string `json:"origin_class"`
}

type boardTaskOrder struct {
	ID            string  `json:"id"`
	Words         string  `json:"words"`
	TargetService *string `json:"target_service,omitempty"`
}

type boardDetailResponse struct {
	Orders             []boardTaskOrder   `json:"orders,omitempty"`
	Documents          []boardDocument    `json:"documents"`
	DocumentsTruncated bool               `json:"documents_truncated"`
	DocRefs            []boardDocument    `json:"doc_refs"`
	DocRefsTruncated   bool               `json:"doc_refs_truncated"`
	Origins            []store.TaskOrigin `json:"origins"`
	Changes            []store.Change     `json:"changes"`
	Jobs               []boardJob         `json:"jobs"`
	OriginsTruncated   bool               `json:"origins_truncated"`
	ChangesTruncated   bool               `json:"changes_truncated"`
	JobsTruncated      bool               `json:"jobs_truncated"`
	Task               boardTask          `json:"task"`
	Body               string             `json:"body,omitempty"`
	BodyKO             string             `json:"body_ko,omitempty"`
	BodyKOStale        bool               `json:"body_ko_stale,omitempty"`
	Events             []boardEvent       `json:"events"`
	Dwell              []dwellSegment     `json:"dwell"`
	Participants       boardParticipants  `json:"participants"`
	// DecisionRequests is every structured request of the task, newest
	// first, with its derived display state (#618). Always present (possibly
	// empty) so a client can tell "none recorded" from an older server.
	DecisionRequests []decisionRequestView `json:"decision_requests"`
	DecisionLegacy   *legacyDecisionView   `json:"decision_legacy,omitempty"`
	// Children and Relations come from GetTask; absent when none.
	Children  []store.TaskChild    `json:"children,omitempty"`
	Relations []store.TaskRelation `json:"relations,omitempty"`
	// Spawn is the task's panewire spawn request record (hk 4377); absent when none.
	Spawn *store.TaskSpawn `json:"spawn,omitempty"`
}

func taskRef(id int64) string {
	return "hk:task/" + strconv.FormatInt(id, 10)
}

// taskDwell totals the time spent in each canonical state. Relane, project
// and area events carry classification names, not states, and decision
// events record a request without a state change, so all four are
// excluded — none may end the open dwell segment. The final segment stays
// open: its seconds run from the last transition to now.
func taskDwell(task store.Task, now time.Time) []dwellSegment {
	totals := map[string]int64{}
	current, start := "backlog", task.CreatedAt
	for _, event := range task.Events {
		if event.Kind != store.TaskEventTransition && event.Kind != store.TaskEventStateMigration {
			continue
		}
		if event.At.After(start) {
			totals[current] += int64(event.At.Sub(start).Seconds())
		}
		current, start = event.To, event.At
	}
	if now.After(start) {
		totals[current] += int64(now.Sub(start).Seconds())
	}
	out := make([]dwellSegment, 0, len(totals))
	for _, state := range dwellStates {
		seconds, ok := totals[state]
		if !ok {
			continue
		}
		out = append(out, dwellSegment{State: state, Seconds: seconds, Open: state == current})
	}
	return out
}

func projectParticipants(taskID int64, reps []store.BenchRep) boardParticipants {
	view := boardParticipants{TaskRef: taskRef(taskID), Coverage: "not_collected", Segments: []participantSegment{}}
	if len(reps) == 0 {
		return view
	}
	view.Coverage = "collected"
	type segmentKey struct{ role, model string }
	index := map[segmentKey]int{}
	keys := []segmentKey{}
	for _, rep := range reps {
		var role, model string
		if rep.Role != nil {
			role = *rep.Role
		}
		if rep.ModelID != nil {
			model = *rep.ModelID
		}
		key := segmentKey{role: role, model: model}
		at, ok := index[key]
		if !ok {
			at = len(view.Segments)
			index[key] = at
			keys = append(keys, key)
			view.Segments = append(view.Segments, participantSegment{Role: rep.Role, ModelID: rep.ModelID})
		}
		segment := &view.Segments[at]
		segment.Reps++
		segment.Rounds = sumInt(segment.Rounds, rep.Rounds)
		segment.BlockersFound = sumInt(segment.BlockersFound, rep.BlockersFound)
		segment.Completed = sumInt(segment.Completed, rep.Completed)
		segment.InputTokens = sumInt64(segment.InputTokens, rep.InputTokens)
		segment.OutputTokens = sumInt64(segment.OutputTokens, rep.OutputTokens)
	}
	sort.Slice(keys, func(i, j int) bool {
		if keys[i].role != keys[j].role {
			return keys[i].role < keys[j].role
		}
		return keys[i].model < keys[j].model
	})
	ordered := make([]participantSegment, 0, len(view.Segments))
	for _, key := range keys {
		ordered = append(ordered, view.Segments[index[key]])
	}
	view.Segments = ordered
	return view
}

func sumInt(total *int, value *int) *int {
	if value == nil {
		return total
	}
	if total == nil {
		out := *value
		return &out
	}
	*total += *value
	return total
}

func sumInt64(total *int64, value *int64) *int64 {
	if value == nil {
		return total
	}
	if total == nil {
		out := *value
		return &out
	}
	*total += *value
	return total
}

func (h *Handler) boardTaskDetail(w http.ResponseWriter, r *http.Request) {
	rawID := strings.TrimPrefix(r.URL.Path, "/ui/api/board/tasks/")
	id, err := strconv.ParseInt(rawID, 10, 64)
	if err != nil || id < 1 {
		http.Error(w, "invalid task id", http.StatusBadRequest)
		return
	}
	task, found, err := h.store.GetTask(r.Context(), id)
	if err != nil {
		http.Error(w, "fleet console unavailable", http.StatusInternalServerError)
		return
	}
	if !found {
		http.NotFound(w, r)
		return
	}
	overlay := []store.Task{task}
	task = overlay[0]
	origins, err := h.store.ListTaskOriginsPage(r.Context(), id, 101)
	if err != nil {
		log.Printf("ui.board_detail_error err=%q", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	changes, err := h.store.ListChangesByTask(r.Context(), id, nil, 101)
	if err != nil {
		log.Printf("ui.board_detail_error err=%q", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	jobs, err := h.store.ListJobsByTask(r.Context(), id, 101)
	if err != nil {
		log.Printf("ui.board_detail_error err=%q", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	documents, err := h.store.ListDocuments(r.Context(), "", "", "", id, nil, 101)
	if err != nil {
		log.Printf("ui.board_detail_error err=%q", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	documentsTruncated := len(documents) > 100
	if documentsTruncated {
		documents = documents[:100]
	}
	projectedDocuments := make([]boardDocument, 0, len(documents))
	for _, document := range documents {
		projectedDocuments = append(projectedDocuments, boardDocument{Key: document.Key, Kind: document.Kind, OriginClass: document.OriginClass})
	}
	// References (hk 6125) are listed apart from the bindings above.
	docRefs, err := h.store.ListTaskDocRefs(r.Context(), id)
	if err != nil {
		log.Printf("ui.board_detail_error err=%q", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	docRefsTruncated := len(docRefs) > 100
	if docRefsTruncated {
		docRefs = docRefs[:100]
	}
	projectedDocRefs := make([]boardDocument, 0, len(docRefs))
	for _, ref := range docRefs {
		projectedDocRefs = append(projectedDocRefs, boardDocument{Key: ref.Key, Kind: ref.Kind})
	}
	originsTruncated, changesTruncated, jobsTruncated := len(origins) > 100, len(changes) > 100, len(jobs) > 100
	if originsTruncated {
		origins = origins[:100]
	}
	if changesTruncated {
		changes = changes[:100]
	}
	if jobsTruncated {
		jobs = jobs[:100]
	}
	if origins == nil {
		origins = []store.TaskOrigin{}
	}
	if changes == nil {
		changes = []store.Change{}
	}
	projectedJobs := make([]boardJob, 0, len(jobs))
	for _, j := range jobs {
		projectedJobs = append(projectedJobs, boardJob{j.JobID, j.Role, j.State, j.Host, j.Family, j.Profile, j.Model, j.Harness, j.Effort, j.Skills, j.SkillsSupported, j.ClaimedAt, j.SpawnedAt, j.ReadyAt, j.EndedAt, j.EndReason, j.DiffStat, j.ReportDoc, j.Explain()})
	}
	orders, err := h.store.ListTaskOrders(r.Context(), id, false)
	if err != nil {
		log.Printf("ui.board_task_orders_failed task_id=%d err=%q", id, err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	projectedOrders := make([]boardTaskOrder, 0, len(orders))
	for _, order := range orders {
		projectedOrders = append(projectedOrders, boardTaskOrder{ID: order.ID, Words: order.Words, TargetService: order.TargetService})
	}
	now := time.Now().UTC()
	response := boardDetailResponse{
		Orders:    projectedOrders,
		Spawn:     task.Spawn,
		Documents: projectedDocuments, DocumentsTruncated: documentsTruncated,
		DocRefs: projectedDocRefs, DocRefsTruncated: docRefsTruncated,
		Origins: origins, Changes: changes, Jobs: projectedJobs, OriginsTruncated: originsTruncated, ChangesTruncated: changesTruncated, JobsTruncated: jobsTruncated,
		Task:      projectBoardTask(task),
		Events:    make([]boardEvent, 0, len(task.Events)),
		Dwell:     taskDwell(task, now),
		Children:  task.Children,
		Relations: task.Relations,
	}
	workBoards, err := h.store.ReadTaskWorkBoards(r.Context(), []store.Task{task})
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	translations, err := h.store.ListTranslations(r.Context(), "task", []store.TranslationSource{{EntityID: strconv.FormatInt(task.ID, 10), Field: "title", Original: task.Title}})
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if len(translations) > 0 {
		response.Task.TitleKO = translations[0].Text
		response.Task.TitleKOStale = translations[0].Stale
	}
	if task.BodyDoc != "" {
		doc, found, e := h.store.GetDocument(r.Context(), strings.SplitN(task.BodyDoc, "#", 2)[0])
		if e != nil {
			writeJSONError(w, http.StatusInternalServerError, "internal_error")
			return
		}
		if found {
			response.Body = doc.Body
			bodyTranslations, e := h.store.ListTranslations(r.Context(), "task", []store.TranslationSource{{EntityID: strconv.FormatInt(task.ID, 10), Field: "body", Original: doc.Body}})
			if e != nil {
				writeJSONError(w, http.StatusInternalServerError, "internal_error")
				return
			}
			if len(bodyTranslations) > 0 {
				response.BodyKO = bodyTranslations[0].Text
				response.BodyKOStale = bodyTranslations[0].Stale
			}
		}
	}
	response.Task.WorkBoard = projectWorkBoard(workBoards[task.ID])
	response.DecisionRequests, response.DecisionLegacy = taskDecisionViews(task, now)
	if err := h.translateDecisionViews(r.Context(), response.DecisionRequests); err != nil {
		writeJSONError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	for _, event := range task.Events {
		response.Events = append(response.Events, boardEvent{
			ID: event.ID, Kind: event.Kind, From: event.From, To: event.To, By: event.By,
			Note: event.Note, NoJob: event.NoJob, Field: event.Field, FromValue: event.FromValue, ToValue: event.ToValue, Refs: event.Refs, At: event.At.UTC(),
		})
	}
	// One extra row distinguishes "reps are complete" from "the bound was
	// hit". Beyond the bound the totals are partial and must say so.
	reps, err := h.store.ListBenchRepsByTaskRef(r.Context(), taskRef(id), boardDetailRepsLimit+1)
	if err != nil {
		http.Error(w, "fleet console unavailable", http.StatusInternalServerError)
		return
	}
	truncated := len(reps) > boardDetailRepsLimit
	if truncated {
		reps = reps[:boardDetailRepsLimit]
	}
	response.Participants = projectParticipants(id, reps)
	response.Participants.Truncated = truncated
	writeBoardJSON(w, response)
}

// boardDocResponse is the read-only document payload behind the task
// overview's inline body. Format tells the console whether it may hand the
// body to the markdown renderer; anything else is shown only as raw text.
type boardDocResponse struct {
	Key       string    `json:"key"`
	Kind      string    `json:"kind"`
	SHA256    string    `json:"sha256"`
	UpdatedAt time.Time `json:"updated_at"`
	Bytes     int       `json:"bytes"`
	Format    string    `json:"format"`
	Reason    string    `json:"reason,omitempty"`
	Body      string    `json:"body"`
}

// boardDocFormat classifies a document body for inline rendering. Only
// UTF-8 text that is not a JSON value is markdown.
func boardDocFormat(body string) (string, string) {
	switch {
	case !utf8.ValidString(body):
		return "unsupported", "not_text"
	}
	trimmed := strings.TrimSpace(body)
	if (strings.HasPrefix(trimmed, "{") || strings.HasPrefix(trimmed, "[")) && json.Valid([]byte(trimmed)) {
		return "unsupported", "json"
	}
	return "markdown", ""
}

// boardDoc serves one hk document by exact key for the task overview. It
// reads documents only: the key is shape-checked like /ui/doc, never joined
// to a filesystem path, and report_path is never resolved here.
func (h *Handler) boardDoc(w http.ResponseWriter, r *http.Request) {
	key := r.URL.Query().Get("key")
	if !validDocumentKey(key) {
		http.Error(w, "invalid document key", http.StatusBadRequest)
		return
	}
	document, found, err := h.store.GetDocument(r.Context(), key)
	if err != nil {
		http.Error(w, "fleet console unavailable", http.StatusInternalServerError)
		return
	}
	if !found {
		http.NotFound(w, r)
		return
	}
	format, reason := boardDocFormat(document.Body)
	writeBoardJSON(w, boardDocResponse{
		Key:       document.Key,
		Kind:      document.Kind,
		SHA256:    document.SHA256,
		UpdatedAt: document.UpdatedAt.UTC(),
		Bytes:     len(document.Body),
		Format:    format,
		Reason:    reason,
		Body:      strings.ToValidUTF8(document.Body, "\uFFFD"),
	})
}

// boardDocDownload serves one document's current body as a JSON attachment:
// the console's download control for a JSON document, such as a tbls
// schema.json beside its doc. The key is shape-checked like boardDoc, and the
// stored bytes go out unchanged.
func (h *Handler) boardDocDownload(w http.ResponseWriter, r *http.Request) {
	key := r.URL.Query().Get("key")
	if !validDocumentKey(key) {
		writeJSONError(w, http.StatusBadRequest, "invalid_context")
		return
	}
	document, found, err := h.store.GetDocument(r.Context(), key)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if !found {
		writeJSONError(w, http.StatusNotFound, "not_found")
		return
	}
	writeDocumentDownload(w, key, document.Body)
}

// writeDocumentDownload answers with the body as application/json and an
// attachment whose filename is the key's last segment.
func writeDocumentDownload(w http.ResponseWriter, key, body string) {
	disposition := mime.FormatMediaType("attachment", map[string]string{"filename": path.Base(key)})
	if disposition == "" {
		disposition = "attachment"
	}
	w.Header().Set("Content-Type", "application/json")
	w.Header().Set("Content-Disposition", disposition)
	w.Header().Set("X-Content-Type-Options", "nosniff")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(http.StatusOK)
	_, _ = io.WriteString(w, body)
}

type policyManifest struct {
	Release string `json:"release"`
	Items   []struct {
		Key   string `json:"key"`
		Title string `json:"title"`
	} `json:"items"`
}

func writeBoardJSON(w http.ResponseWriter, response any) {
	writeBoardJSONStatus(w, http.StatusOK, response)
}

// writeJSONError writes the console's JSON error body, {"error": code}, the
// same shape the /v1 API uses.
func writeJSONError(w http.ResponseWriter, status int, code string) {
	writeBoardJSONStatus(w, status, map[string]string{"error": code})
}

// writeBoardJSONStatus is the one JSON writer for console API responses.
func writeBoardJSONStatus(w http.ResponseWriter, status int, response any) {
	body, err := json.Marshal(response)
	if err != nil {
		http.Error(w, "fleet console unavailable", http.StatusInternalServerError)
		return
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.WriteHeader(status)
	_, _ = w.Write(body)
}
