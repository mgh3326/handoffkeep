package mcp

import (
	"bytes"
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/mgh3326/handoffkeep/internal/api"
	"github.com/mgh3326/handoffkeep/internal/store"
	gmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

// The console origin every task result links to. The design session runs the
// console at this hostname; the MCP host has no separate base-URL setting.
const consoleBaseURL = "https://console.robinco.dev"

const (
	taskSearchDefaultLimit   = 20
	taskSearchMaxLimit       = 50
	taskListDefaultLimit     = 20
	taskListMaxLimit         = 100
	taskShowCommentLimit     = 20
	taskShowEventLimit       = 10
	decisionsPendingLimit    = 100
	duplicateCandidateLimit  = 5
	duplicateCandidateWindow = 10
)

type operatorTools struct {
	service   api.Service
	principal principal
}

// registerOperatorTools adds the triage and decision tools to an HTTP MCP
// server. Both credential kinds reach them; the principal fixes attribution.
func registerOperatorTools(s *gmcp.Server, service api.Service, p principal) {
	o := operatorTools{service: service, principal: p}
	gmcp.AddTool(s, &gmcp.Tool{
		Name:        "task_search",
		Description: "Search hk tasks by words in the title, body or a comment, also in their Korean translations; words may be in any order, all in one of those, and more than 8 words are matched as one phrase. Optional state, lane and project filters narrow the result. Returns JSON task summaries with console_url and the YouTrack id when the task is mirrored.",
		Annotations: readOnlyAnnotations(),
	}, o.taskSearch)
	gmcp.AddTool(s, &gmcp.Tool{
		Name:        "task_show",
		Description: "Show one hk task: title with its Korean translation when present, state, priority, lane, project, refs.pr, the last 20 comments and the last 10 events. Returns JSON with console_url and the YouTrack id when the task is mirrored.",
		Annotations: readOnlyAnnotations(),
	}, o.taskShow)
	gmcp.AddTool(s, &gmcp.Tool{
		Name:        "task_get",
		Description: "Read one hk task in full: body text (from its hk document), state, priority, kind, lane, project, area, claimed_by, refs, parent, children, relations and blockers, the project's design owner, translations, open_orders (the operator's orders still waiting on their lane; acknowledge one with task_order_ack), the task's jobs (up to 20, oldest claim first; each with a readable Korean run summary: what ran, why that model and host were chosen, the other candidates, and the result), YouTrack link, created_at/updated_at/closed_at and console_url. field_sources names the canonical system for every returned task data field: hk owns the work record (including state, priority, lane, refs and comments by agents); YouTrack owns operator comments, translations/Korean display text and the mirror. Comments and events are a short preview only; page them with task_comments and task_events.",
		Annotations: readOnlyAnnotations(),
	}, o.taskGet)
	gmcp.AddTool(s, &gmcp.Tool{
		Name:        "task_list",
		Description: "List hk tasks with optional state, lane, project and milestone_id filters, up to 100. Pass cursor (an empty string for the first page) for deterministic pages ordered by updated_at then id, and follow next_cursor until it is empty; updated_since (RFC3339) starts at tasks updated at or after that time. Without cursor or updated_since this is the previous unpaged list. Returns JSON task summaries with console_url and the YouTrack id when a task is mirrored.",
		Annotations: readOnlyAnnotations(),
	}, o.taskList)
	gmcp.AddTool(s, &gmcp.Tool{
		Name:        "task_comments",
		Description: "Page one hk task's comments oldest to newest, up to 100 per page. Pass id and an opaque cursor (empty for the first page) and follow next_cursor until has_more is false.",
		Annotations: readOnlyAnnotations(),
	}, o.taskComments)
	gmcp.AddTool(s, &gmcp.Tool{
		Name:        "task_events",
		Description: "Page one hk task's events oldest to newest, up to 100 per page. Pass id and an opaque cursor (empty for the first page) and follow next_cursor until has_more is false.",
		Annotations: readOnlyAnnotations(),
	}, o.taskEvents)
	gmcp.AddTool(s, &gmcp.Tool{
		Name:        "changes_since",
		Description: "Read the hk change feed across all tasks: task created/updated/deleted, comment, decision and document rows, oldest first, each with a monotonic sync_id and an opaque per-item cursor. A state transition is a task_updated row; task_current is the task's summary when the feed is read, not the state at that historical row, so use task_events for the ordered transition history. Start with no cursor (or an RFC3339 since) and follow next_cursor; each change appears exactly once. max_cursor is the feed's current end. A cursor older than the server's sync retention answers reset:true with min_cursor, the position before the oldest retained row.",
		Annotations: readOnlyAnnotations(),
	}, o.changesSince)
	gmcp.AddTool(s, &gmcp.Tool{
		Name:        "decisions_pending",
		Description: "List the open structured decision requests. decisions holds needs_answer items (the task is open; reason is awaiting_answer or overdue). needs_cleanup holds requests still open on a merged or dropped task (reason task_closed): cleanup to close, not a question to answer. Each item has its question, options, Korean translations when present, and operator_only: true when the request closes only on the operator's own words (a verified operator answer, or a dots answer naming operator_decided provenance, the verbatim quote and this exact request id). Answer a needs_answer item with decision_answer.",
		Annotations: readOnlyAnnotations(),
	}, o.decisionsPending)
	gmcp.AddTool(s, &gmcp.Tool{
		Name:        "decisions_history",
		Description: "Read closed structured decision requests and chat-settled decision records. Task requests are newest task update first, up to 100 per page; pass cursor and follow next_cursor. Session decisions appear in session_decisions with the reading, verbatim quote, decision time and ground links.",
		Annotations: readOnlyAnnotations(),
	}, o.decisionsHistory)
	gmcp.AddTool(s, &gmcp.Tool{
		Name:        "operator_attention",
		Description: "Read the operator attention inbox: bounded lists and counts of open decisions and tasks awaiting a decision or stalled. Includes read and snooze-woken state; it does not change inbox state.",
		Annotations: readOnlyAnnotations(),
	}, o.operatorAttention)
	gmcp.AddTool(s, &gmcp.Tool{
		Name:        "decision_answer",
		Description: "Answer one open hk decision request by request id, with an option key or free text and an optional note. Uses the same store path and validation as the console answer. The answer is recorded with the channel it came through (mcp, or dots for the chatgpt channel). Pass idempotency_key to make a retry safe: the same key with the same answer returns the first result. A request that is operator_only refuses a dots answer with operator_only_decision unless the answer names the operator: provenance operator_decided, operator_quote with the operator's verbatim words, and decision_ref with the exact request_id. A quote bound to another request or revision is refused with provenance_ref_mismatch. Those refusals are kept as attempts and the request stays open. A non-dots caller on an operator_only request gets decision_operator_only and its attempt waits for the operator. An already answered or stale request returns the store's error code.",
		Annotations: writeAnnotations(),
	}, o.decisionAnswer)
	gmcp.AddTool(s, &gmcp.Tool{
		Name:        "decision_answer_batch",
		Description: "Answer one to twenty open hk decision requests in one call. request_ids holds 1 to 20 distinct non-empty request ids; option or text applies to every request, with an optional note. Each request is answered in input order through the same store path and validation as decision_answer, and each item is independent: a refusal does not stop or roll back the other items. Returns results in input order with answered and refused counts; each ok item carries its result and task {id, state, console_url}, and each refused item carries its error. Pass idempotency_key to make a retry safe: request R uses key <idempotency_key>/<R>, so a retry replays each item's first result and an item that failed before can be retried. An idempotency_key is accepted only when <idempotency_key>/<request id> is at most 128 bytes for every request id; otherwise the whole call is refused before any item is answered. Each item writes its own mcp_write_audit row under tool decision_answer. Provenance fields (provenance, operator_quote, decision_ref) are not accepted: an operator_only request gets the same refusal as decision_answer without provenance and stays open, so answer it with decision_answer and the operator's words.",
		Annotations: writeAnnotations(),
	}, o.decisionAnswerBatch)
	gmcp.AddTool(s, &gmcp.Tool{
		Name:        "task_comment",
		Description: "hk 작업에 댓글 하나를 추가합니다. 댓글은 데이터이며 상태, 우선순위, 레인을 바꾸지 않습니다. 작성자는 인증된 주체입니다. 에이전트 댓글은 작업 레인이 dots 또는 discussion인 경우를 제외하고 소유 레인 dots_note를 큐에 넣습니다.",
		Annotations: writeAnnotations(),
	}, o.taskComment)
	gmcp.AddTool(s, &gmcp.Tool{
		Name:        "task_intake",
		Description: "새 hk 작업을 triage에 접수합니다. 만든 작업 또는 같은 접수로 이미 기록된 작업을 반환하며, 있으면 접수 전 찾은 중복 후보도 반환합니다. 선택 필드 idempotency_key를 쓰면 제목이 달라져도 같은 키로 처음 접수한 작업을 반환합니다. 선택 필드 discussion=true는 레인을 discussion으로 설정하고 접수 소유 레인 dots_note를 억제합니다. 생략하거나 false면 기존 동작을 유지합니다.",
		Annotations: writeAnnotations(),
	}, o.taskIntake)
	gmcp.AddTool(s, &gmcp.Tool{
		Name:        "task_update",
		Description: "Change one hk task's state, lane, priority or close_rule (auto or explicit) in one call (any of them). expected_updated_at is the updated_at you read from task_show or task_get; a task that changed since answers revision_conflict and nothing is written. idempotency_key is required; a repeat returns the first call's result. Returns the changed fields, the new revision, console_url and youtrack_sync (sync_pending for a mirrored task).",
		Annotations: writeAnnotations(),
	}, o.taskUpdate)
	gmcp.AddTool(s, &gmcp.Tool{
		Name:        "decision_ask",
		Description: "Ask the operator a structured decision on one hk task, recorded the same way as tasks decision-request. grounds is a list of one-line facts the recommendation rests on; lane names the asking lane (its answer notice also goes there when it differs from the task's lane). new_task true files a kind=decide task in project on lane, titled with the question, and records the request on it (no task_id); such a call is not replayed, so a retry is refused as a similar open task. idempotency_key is required; a repeat returns the first result. The operator answers with decision_answer; a request marked operator-only (answer_policy operator_direct) closes only on the operator's own words.",
		Annotations: writeAnnotations(),
	}, o.decisionAsk)
	gmcp.AddTool(s, &gmcp.Tool{
		Name:        "decision_record",
		Description: "Record a new decision settled in a session chat as a closed decision request. Only a verified Cloudflare Access operator may record it; bearer callers receive operator_required. Supply a stable key, settling lane, reading, the operator's exact quote, decision time and ground links. Reusing the key with the same values returns the original record; changed values are refused. Existing decision documents are not imported.",
		Annotations: writeAnnotations(),
	}, o.decisionRecord)
	registerTaskOrderTools(s, o)
	registerMetaTools(s, o)
	registerTaskContextTool(s, o)
	registerTaskWaitTools(s, o)
	registerLaneCheckTools(s, o)
	registerWebBuildTools(s, o)
}

func readOnlyAnnotations() *gmcp.ToolAnnotations {
	return &gmcp.ToolAnnotations{ReadOnlyHint: true}
}

func writeAnnotations() *gmcp.ToolAnnotations {
	no := false
	return &gmcp.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: &no}
}

// destructiveWriteAnnotations marks a write that cannot be undone, such as
// web_build_set_state with down, which erases a stored address.
func destructiveWriteAnnotations() *gmcp.ToolAnnotations {
	yes := true
	return &gmcp.ToolAnnotations{ReadOnlyHint: false, DestructiveHint: &yes}
}

// marshalToolJSON is the JSON form every MCP tool text uses. The encoder is
// the one place HTML escaping is controlled: a URL or text value keeps its
// &, < and > characters instead of their \u0026-style JSON escapes.
func marshalToolJSON(v any) ([]byte, error) {
	var b bytes.Buffer
	encoder := json.NewEncoder(&b)
	encoder.SetEscapeHTML(false)
	if err := encoder.Encode(v); err != nil {
		return nil, err
	}
	return bytes.TrimSuffix(b.Bytes(), []byte("\n")), nil
}

func jsonResult(v any) (*gmcp.CallToolResult, any, error) {
	b, err := marshalToolJSON(v)
	if err != nil {
		return nil, nil, err
	}
	return &gmcp.CallToolResult{Content: []gmcp.Content{&gmcp.TextContent{Text: string(b)}}}, nil, nil
}

func clampLimit(value, fallback, max int) int {
	if value < 1 {
		return fallback
	}
	if value > max {
		return max
	}
	return value
}

func taskURL(id int64) string {
	return consoleBaseURL + "/ui/tasks/" + strconv.FormatInt(id, 10)
}

type youTrackRef struct {
	ID  string `json:"id"`
	URL string `json:"url,omitempty"`
}

type taskSummary struct {
	ID         int64        `json:"id"`
	Title      string       `json:"title"`
	Snippet    string       `json:"snippet,omitempty"`
	State      string       `json:"state"`
	Priority   int          `json:"priority"`
	Lane       string       `json:"lane"`
	Project    *string      `json:"project"`
	PR         string       `json:"pr,omitempty"`
	UpdatedAt  time.Time    `json:"updated_at"`
	ConsoleURL string       `json:"console_url"`
	YouTrack   *youTrackRef `json:"youtrack,omitempty"`
	// Spawn is the task's panewire spawn request, when one was recorded (hk 4377).
	Spawn *store.TaskSpawn `json:"spawn,omitempty"`
}

func taskSummaryOf(task store.Task, mirror store.YouTrackMirror, mirrored bool) taskSummary {
	out := taskSummary{
		ID: task.ID, Title: task.Title, State: task.State, Priority: task.Priority,
		Lane: task.Lane, Project: task.Project, PR: task.Refs.PR, UpdatedAt: task.UpdatedAt,
		ConsoleURL: taskURL(task.ID), Spawn: task.Spawn,
	}
	if mirrored && mirror.DisplayRef != "" {
		out.YouTrack = &youTrackRef{ID: mirror.DisplayRef, URL: mirror.URL}
	}
	return out
}

// tasksByID reads the named tasks in one batch, keyed by id; an id with no
// task is absent from the map. A search's hits go through it, so a result list
// costs the same statements at any length.
func (o operatorTools) tasksByID(ctx context.Context, ids []int64) (map[int64]store.Task, error) {
	tasks, err := o.service.Store.TasksWithSpawns(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make(map[int64]store.Task, len(tasks))
	for _, task := range tasks {
		out[task.ID] = task
	}
	return out, nil
}

func (o operatorTools) summaries(ctx context.Context, tasks []store.Task) ([]taskSummary, error) {
	ids := make([]int64, 0, len(tasks))
	for _, task := range tasks {
		ids = append(ids, task.ID)
	}
	mirrors, err := o.service.Store.ListYouTrackMirrors(ctx, ids)
	if err != nil {
		return nil, err
	}
	out := make([]taskSummary, 0, len(tasks))
	for _, task := range tasks {
		mirror, mirrored := mirrors[task.ID]
		out = append(out, taskSummaryOf(task, mirror, mirrored))
	}
	return out, nil
}

func parseStateFilter(value string) (store.StateFilter, bool) {
	if value == "" {
		return store.StateFilter{}, true
	}
	return store.ParseStateFilter(value)
}

func stateMatches(task store.Task, filter store.StateFilter) bool {
	if filter.Awaiting {
		return task.AwaitingDecision
	}
	if len(filter.States) == 0 {
		return true
	}
	for _, state := range filter.States {
		if task.State == state {
			return true
		}
	}
	return false
}

type taskSearchInput struct {
	Query   string `json:"query" jsonschema:"Required. Words to search in task titles, bodies, comments and Korean translations, in any order; blank is refused. Example: inbox."`
	State   string `json:"state,omitempty" jsonschema:"Optional. State filter; allowed values: triage, backlog, unstarted, researching, developing, reviewing, merged, deployed, completed, dropped, duplicate, icebox; legacy aliases claimed, in_progress, verifying, join, hold, needs_decision and reopened are accepted; empty means every state. Example: backlog."`
	Lane    string `json:"lane,omitempty" jsonschema:"Optional. Restrict to tasks in this lane; empty means every lane. Example: agent-requests."`
	Project string `json:"project,omitempty" jsonschema:"Optional. Restrict to tasks in this project name; empty means every project. Example: handoffkeep."`
	Limit   int    `json:"limit,omitempty" jsonschema:"Optional. Maximum results to return; values below 1 use the default of 20 and values above 50 are clamped to 50."`
}

func (o operatorTools) taskSearch(ctx context.Context, _ *gmcp.CallToolRequest, in taskSearchInput) (*gmcp.CallToolResult, any, error) {
	query := strings.TrimSpace(in.Query)
	if query == "" {
		return nil, nil, errors.New("query is required")
	}
	stateFilter, ok := parseStateFilter(strings.TrimSpace(in.State))
	if !ok {
		return nil, nil, fmt.Errorf("unknown state %q", in.State)
	}
	limit := clampLimit(in.Limit, taskSearchDefaultLimit, taskSearchMaxLimit)
	// Filters run after the store's text search, so a filtered request must
	// read the whole search window before it limits; otherwise hits that do
	// not match a filter hide matching hits ranked just after them.
	searchLimit := limit
	if len(stateFilter.States) > 0 || stateFilter.Awaiting || in.Project != "" {
		searchLimit = taskSearchMaxLimit
	}
	results, err := o.service.Search(ctx, query, "tasks", strings.TrimSpace(in.Lane), searchLimit)
	if err != nil {
		return nil, nil, err
	}
	type hit struct {
		task    store.Task
		snippet string
	}
	// The hits are read in one batch, in search order (hk 5058): a GetTask per
	// hit ran about six statements for each of up to 50 hits.
	ids := make([]int64, 0, len(results))
	snippets := make([]string, 0, len(results))
	searchTruncated := false
	for _, result := range results {
		if result.Truncated {
			searchTruncated = true
		}
		id, err := strconv.ParseInt(result.Key, 10, 64)
		if err != nil {
			continue
		}
		ids = append(ids, id)
		snippets = append(snippets, result.Snippet)
	}
	byID, err := o.tasksByID(ctx, ids)
	if err != nil {
		return nil, nil, err
	}
	hits := make([]hit, 0, len(ids))
	for i, id := range ids {
		task, found := byID[id]
		if !found || !stateMatches(task, stateFilter) {
			continue
		}
		if in.Project != "" && (task.Project == nil || *task.Project != in.Project) {
			continue
		}
		hits = append(hits, hit{task: task, snippet: snippets[i]})
	}
	// A cut search window stays truncated even when the filtered page is
	// full: matches may exist beyond the window, so a full filtered page is
	// not proof that the result is complete.
	truncated := searchTruncated
	if len(hits) > limit {
		hits = hits[:limit]
		truncated = true
	}
	tasks := make([]store.Task, 0, len(hits))
	for _, h := range hits {
		tasks = append(tasks, h.task)
	}
	summaries, err := o.summaries(ctx, tasks)
	if err != nil {
		return nil, nil, err
	}
	for i := range summaries {
		summaries[i].Snippet = hits[i].snippet
	}
	return jsonResult(map[string]any{"query": query, "results": summaries, "truncated": truncated})
}

type taskShowInput struct {
	ID     int64 `json:"id,omitempty" jsonschema:"Optional; one of id or task_id is required. hk task id to show; when both id and task_id are given they must be equal. Example: 9406."`
	TaskID int64 `json:"task_id,omitempty" jsonschema:"Optional alias for id; one of id or task_id is required. Same hk task id; both given must be equal or the call is refused with id and task_id differ."`
}

type taskEventView struct {
	ID        int64     `json:"id"`
	Kind      string    `json:"kind"`
	From      string    `json:"from,omitempty"`
	To        string    `json:"to,omitempty"`
	By        string    `json:"by"`
	Note      string    `json:"note,omitempty"`
	Field     string    `json:"field,omitempty"`
	FromValue string    `json:"from_value,omitempty"`
	ToValue   string    `json:"to_value,omitempty"`
	Source    string    `json:"source,omitempty"`
	At        time.Time `json:"at"`
}

func (o operatorTools) taskShow(ctx context.Context, _ *gmcp.CallToolRequest, in taskShowInput) (*gmcp.CallToolResult, any, error) {
	taskID, err := taskIDArg(in.ID, in.TaskID)
	if err != nil {
		return nil, nil, err
	}
	if taskID < 1 {
		return nil, nil, errors.New("id must be positive")
	}
	task, found, err := o.service.GetTask(ctx, taskID)
	if err != nil {
		return nil, nil, err
	}
	if !found {
		return nil, nil, errors.New("not_found")
	}
	mirrors, err := o.service.Store.ListYouTrackMirrors(ctx, []int64{task.ID})
	if err != nil {
		return nil, nil, err
	}
	mirror, mirrored := mirrors[task.ID]
	summary := taskSummaryOf(task, mirror, mirrored)
	comments, err := o.lastComments(ctx, task.ID, taskShowCommentLimit)
	if err != nil {
		return nil, nil, err
	}
	events := task.Events
	if len(events) > taskShowEventLimit {
		events = events[len(events)-taskShowEventLimit:]
	}
	eventViews := taskEventViews(events)
	titleKO, titleKOStale, err := o.taskTitleKO(ctx, task)
	if err != nil {
		return nil, nil, err
	}
	return jsonResult(map[string]any{
		"id":                summary.ID,
		"title":             summary.Title,
		"title_ko":          titleKO,
		"title_ko_stale":    titleKOStale,
		"state":             summary.State,
		"priority":          summary.Priority,
		"lane":              summary.Lane,
		"project":           summary.Project,
		"refs":              map[string]any{"pr": task.Refs.PR},
		"awaiting_decision": task.AwaitingDecision,
		"updated_at":        summary.UpdatedAt,
		"console_url":       summary.ConsoleURL,
		"youtrack":          summary.YouTrack,
		"comments":          comments,
		"events":            eventViews,
	})
}

func (o operatorTools) taskTitleKO(ctx context.Context, task store.Task) (string, bool, error) {
	rows, err := o.service.Store.ListTranslations(ctx, "task", []store.TranslationSource{{
		EntityID: strconv.FormatInt(task.ID, 10),
		Field:    "title",
		Original: task.Title,
	}})
	if err != nil {
		return "", false, err
	}
	if len(rows) == 0 {
		return "", false, nil
	}
	return rows[0].Text, rows[0].Stale, nil
}

// lastComments reads the newest comments. The store pages forward only, so a
// full page is followed until a short page arrives; then the tail is taken.
func (o operatorTools) lastComments(ctx context.Context, taskID int64, limit int) ([]store.TaskComment, error) {
	all := []store.TaskComment{}
	var after int64
	for page := 0; page < 100; page++ {
		rows, err := o.service.ListTaskComments(ctx, taskID, after, store.TaskCommentListMax)
		if err != nil {
			return nil, err
		}
		if len(rows) == 0 {
			break
		}
		all = append(all, rows...)
		after = rows[len(rows)-1].ID
		if len(rows) < store.TaskCommentListMax {
			break
		}
	}
	if len(all) > limit {
		all = all[len(all)-limit:]
	}
	return all, nil
}

type taskListInput struct {
	State        string  `json:"state,omitempty" jsonschema:"Optional. State filter; allowed values: triage, backlog, unstarted, researching, developing, reviewing, merged, deployed, completed, dropped, duplicate, icebox; legacy aliases claimed, in_progress, verifying, join, hold, needs_decision and reopened are accepted; empty means every state. Example: developing."`
	Lane         string  `json:"lane,omitempty" jsonschema:"Optional. Restrict to tasks in this lane; empty means every lane. Example: agent-requests."`
	Project      string  `json:"project,omitempty" jsonschema:"Optional. Restrict to tasks in this project name; empty means every project. Example: handoffkeep."`
	Limit        int     `json:"limit,omitempty" jsonschema:"Optional. Maximum tasks per page; values below 1 use the default of 20 and values above 100 are clamped to 100."`
	Cursor       *string `json:"cursor,omitempty" jsonschema:"Optional. Opaque pagination cursor returned as next_cursor by the previous page; send an empty string for the first page. Never construct or parse one. Example: eyJrIjoidGFza19saXN0IiwidCI6IjIwMjYtMTItMjBUMDk6MzA6MDBaIiwiaSI6NDJ9."`
	UpdatedSince string  `json:"updated_since,omitempty" jsonschema:"Optional. RFC3339 timestamp with a timezone offset; returns tasks updated at or after it. Example: 2026-12-20T09:30:00Z."`
	MilestoneID  *int64  `json:"milestone_id,omitempty" jsonschema:"Optional. Restrict to tasks in this milestone id; an id no milestone has is an error, and a value below 1 is refused. Example: 4."`
}

func (o operatorTools) taskList(ctx context.Context, _ *gmcp.CallToolRequest, in taskListInput) (*gmcp.CallToolResult, any, error) {
	// A request naming neither cursor nor updated_since is the previous
	// unpaged list; its output stays exactly what it was, so an existing
	// client sees no change.
	if in.Cursor == nil && strings.TrimSpace(in.UpdatedSince) == "" {
		return o.taskListUnpaged(ctx, in)
	}
	return o.taskListPaged(ctx, in)
}

func (o operatorTools) taskListUnpaged(ctx context.Context, in taskListInput) (*gmcp.CallToolResult, any, error) {
	limit := clampLimit(in.Limit, taskListDefaultLimit, taskListMaxLimit)
	query := store.TaskQuery{Lane: strings.TrimSpace(in.Lane), State: strings.TrimSpace(in.State), MilestoneID: in.MilestoneID, Limit: limit + 1}
	if in.Project != "" {
		project := in.Project
		query.Project = &project
	}
	tasks, err := o.service.ListTasksFiltered(ctx, query)
	if err != nil {
		return nil, nil, err
	}
	truncated := len(tasks) > limit
	if truncated {
		tasks = tasks[:limit]
	}
	summaries, err := o.summaries(ctx, tasks)
	if err != nil {
		return nil, nil, err
	}
	return jsonResult(map[string]any{"tasks": summaries, "truncated": truncated})
}

// taskListPaged orders by (updated_at,id), oldest first, and pages with an
// opaque keyset cursor. A task updated between two pages moves ahead of the
// cursor; the changes_since feed is the exactly-once view for a watcher.
func (o operatorTools) taskListPaged(ctx context.Context, in taskListInput) (*gmcp.CallToolResult, any, error) {
	limit := clampLimit(in.Limit, taskListDefaultLimit, taskListMaxLimit)
	query := store.TaskQuery{Lane: strings.TrimSpace(in.Lane), State: strings.TrimSpace(in.State), MilestoneID: in.MilestoneID, Limit: limit + 1}
	if in.Project != "" {
		project := in.Project
		query.Project = &project
	}
	if value := strings.TrimSpace(in.UpdatedSince); value != "" {
		since, err := parseRFC3339("updated_since", value)
		if err != nil {
			return nil, nil, err
		}
		query.UpdatedSince = &since
	}
	if in.Cursor != nil && *in.Cursor != "" {
		var cur mcpCursor
		if err := decodeCursor(*in.Cursor, cursorTaskList, &cur); err != nil {
			return nil, nil, err
		}
		at, err := time.Parse(time.RFC3339Nano, cur.Time)
		if err != nil || cur.ID < 0 {
			return nil, nil, errInvalidCursor
		}
		query.AfterUpdatedAt = &at
		afterID := cur.ID
		query.AfterID = &afterID
	}
	if query.UpdatedSince == nil && query.AfterUpdatedAt == nil {
		// An empty cursor is the first page: start the keyset at the epoch so
		// the store orders it by (updated_at,id) like every later page.
		epoch := time.Unix(0, 0).UTC()
		query.UpdatedSince = &epoch
	}
	tasks, err := o.service.ListTasksFiltered(ctx, query)
	if err != nil {
		return nil, nil, err
	}
	hasMore := len(tasks) > limit
	if hasMore {
		tasks = tasks[:limit]
	}
	next := ""
	if hasMore && len(tasks) > 0 {
		last := tasks[len(tasks)-1]
		next = encodeCursor(mcpCursor{Kind: string(cursorTaskList), Time: last.UpdatedAt.UTC().Format(time.RFC3339Nano), ID: last.ID})
	}
	summaries, err := o.summaries(ctx, tasks)
	if err != nil {
		return nil, nil, err
	}
	return jsonResult(map[string]any{"tasks": summaries, "truncated": hasMore, "next_cursor": next})
}

// decisionOptionAttachmentView is one picture or video an option is shown
// with. The content address and caption are the stored record; mime and
// original_name are read from the attachments table for this answer, so dots
// can tell a picture from a video without downloading it.
type decisionOptionAttachmentView struct {
	SHA256       string `json:"sha256"`
	Caption      string `json:"caption,omitempty"`
	MIME         string `json:"mime,omitempty"`
	OriginalName string `json:"original_name,omitempty"`
}

type decisionOptionView struct {
	Key         string                         `json:"key"`
	Label       string                         `json:"label"`
	Recommended bool                           `json:"recommended,omitempty"`
	Attachments []decisionOptionAttachmentView `json:"attachments,omitempty"`
}

type decisionView struct {
	RequestID       string               `json:"request_id"`
	TaskID          int64                `json:"task_id"`
	TaskTitle       string               `json:"task_title"`
	TaskTitleKO     string               `json:"task_title_ko,omitempty"`
	Question        string               `json:"question"`
	QuestionKO      string               `json:"question_ko,omitempty"`
	QuestionKOStale bool                 `json:"question_ko_stale,omitempty"`
	Options         []decisionOptionView `json:"options"`
	OptionsKO       []decisionOptionView `json:"options_ko,omitempty"`
	OptionsKOStale  bool                 `json:"options_ko_stale,omitempty"`
	AllowFree       bool                 `json:"allow_free"`
	State           string               `json:"state"`
	Reason          string               `json:"reason"`
	// RecommendationReason, Unverified and OneFix are the requester's longer
	// account of its recommendation, what it could not check, and its one
	// suggested fix — what the operator reads on the console's decision page.
	RecommendationReason string     `json:"recommendation_reason,omitempty"`
	Unverified           []string   `json:"unverified,omitempty"`
	OneFix               string     `json:"one_fix,omitempty"`
	TaskState            string     `json:"task_state"`
	OperatorOnly         bool       `json:"operator_only"`
	DefaultAction        string     `json:"default_action"`
	RequestedBy          string     `json:"requested_by"`
	RequestedAt          time.Time  `json:"requested_at"`
	DueAt                *time.Time `json:"due_at,omitempty"`
	ConsoleURL           string     `json:"console_url"`
}

func decisionOptionViews(options []store.DecisionOption) []decisionOptionView {
	out := make([]decisionOptionView, 0, len(options))
	for _, option := range options {
		view := decisionOptionView{Key: option.Key, Label: option.Label, Recommended: option.Recommended}
		for _, attachment := range option.Attachments {
			view.Attachments = append(view.Attachments, decisionOptionAttachmentView{SHA256: attachment.SHA256, Caption: attachment.Caption})
		}
		out = append(out, view)
	}
	return out
}

// decisionOptionKOViews is what options_ko carries: each option's key and
// translated label, nothing else. The media and the recommendation belong to
// the option itself (options[]), so a translated payload can never name a
// picture the option does not carry or flip a recommendation.
func decisionOptionKOViews(options []store.DecisionOption) []decisionOptionView {
	out := make([]decisionOptionView, 0, len(options))
	for _, option := range options {
		out = append(out, decisionOptionView{Key: option.Key, Label: option.Label})
	}
	return out
}

// decisionMedia fills every attachment's MIME type and original name in one
// lookup over the options of a page.
func (o operatorTools) decisionMedia(ctx context.Context, groups ...[]decisionOptionView) error {
	shas := []string{}
	seen := map[string]bool{}
	for _, group := range groups {
		for _, option := range group {
			for _, attachment := range option.Attachments {
				if !seen[attachment.SHA256] {
					seen[attachment.SHA256] = true
					shas = append(shas, attachment.SHA256)
				}
			}
		}
	}
	if len(shas) == 0 {
		return nil
	}
	stored, err := o.service.Store.AttachmentsBySHA(ctx, shas)
	if err != nil {
		return err
	}
	for _, group := range groups {
		for i := range group {
			for k := range group[i].Attachments {
				attachment := &group[i].Attachments[k]
				if x, ok := stored[attachment.SHA256]; ok {
					attachment.MIME = x.MIME
					attachment.OriginalName = x.OriginalName
				}
			}
		}
	}
	return nil
}

func (o operatorTools) decisionsPending(ctx context.Context, _ *gmcp.CallToolRequest, _ struct{}) (*gmcp.CallToolResult, any, error) {
	tasks, err := o.service.Store.ListOpenDecisionRequests(ctx, decisionsPendingLimit+1)
	if err != nil {
		return nil, nil, err
	}
	truncated := len(tasks) > decisionsPendingLimit
	if truncated {
		tasks = tasks[:decisionsPendingLimit]
	}
	now := time.Now().UTC()
	items := make([]decisionView, 0, len(tasks))
	sources := make([]store.TranslationSource, 0, len(tasks)*2)
	taskSources := make([]store.TranslationSource, 0, len(tasks))
	for _, task := range tasks {
		request := task.Refs.DecisionRequest
		if request == nil || request.Status != store.DecisionRequestOpen {
			continue
		}
		state := store.DecisionRequestState(*request, task.State, false, now)
		item := decisionView{
			RequestID: request.ID, TaskID: task.ID, TaskTitle: task.Title,
			Question: request.Question, Options: []decisionOptionView{}, State: state,
			Reason: decisionPendingReason(state), TaskState: task.State, OperatorOnly: decisionOperatorOnly(task, *request),
			RecommendationReason: request.RecommendationReason, Unverified: request.Unverified, OneFix: request.OneFix,
			DefaultAction: request.DefaultAction, RequestedBy: request.RequestedBy, RequestedAt: request.RequestedAt,
			DueAt: request.DueAt, ConsoleURL: taskURL(task.ID),
		}
		if task.Refs.DecisionOptions != nil {
			item.Options = decisionOptionViews(task.Refs.DecisionOptions.Options)
			item.AllowFree = task.Refs.DecisionOptions.AllowFree
		}
		taskSources = append(taskSources, store.TranslationSource{
			EntityID: strconv.FormatInt(task.ID, 10), Field: "title", Original: task.Title,
		})
		sources = append(sources, store.TranslationSource{EntityID: request.ID, Field: "question", Original: request.Question})
		if len(item.Options) > 0 {
			raw, err := json.Marshal(store.DecisionOptions{Options: task.Refs.DecisionOptions.Options, AllowFree: task.Refs.DecisionOptions.AllowFree})
			if err != nil {
				return nil, nil, err
			}
			sources = append(sources, store.TranslationSource{EntityID: request.ID, Field: "options", Original: string(raw)})
		}
		if rendered, ok := store.RenderDecisionTemplate(*request, task.Refs.DecisionOptions); ok {
			item.Options = decisionOptionViews(rendered.Options.Options)
			for i := range item.Options {
				item.Options[i].Label = task.Refs.DecisionOptions.Options[i].Label
			}
		}
		items = append(items, item)
	}
	taskTranslations, err := o.service.Store.ListTranslations(ctx, "task", taskSources)
	if err != nil {
		return nil, nil, err
	}
	titleKO := map[int64]string{}
	for _, translation := range taskTranslations {
		id, err := strconv.ParseInt(translation.EntityID, 10, 64)
		if err == nil {
			titleKO[id] = translation.Text
		}
	}
	for i := range items {
		items[i].TaskTitleKO = titleKO[items[i].TaskID]
	}
	translations, err := o.service.Store.ListTranslations(ctx, "decision_request", sources)
	if err != nil {
		return nil, nil, err
	}
	byEntity := map[string]map[string]store.Translation{}
	for _, translation := range translations {
		if byEntity[translation.EntityID] == nil {
			byEntity[translation.EntityID] = map[string]store.Translation{}
		}
		byEntity[translation.EntityID][translation.Field] = translation
	}
	for i := range items {
		found := byEntity[items[i].RequestID]
		if question, ok := found["question"]; ok {
			items[i].QuestionKO = question.Text
			items[i].QuestionKOStale = question.Stale
		}
		if translated, ok := found["options"]; ok {
			var options store.DecisionOptions
			if json.Unmarshal([]byte(translated.Text), &options) == nil && sameOptionKeys(items[i].Options, options.Options) {
				if translated.Stale {
					items[i].OptionsKOStale = true
				} else {
					items[i].OptionsKO = decisionOptionKOViews(options.Options)
				}
			} else {
				items[i].OptionsKOStale = true
			}
		}
	}
	decisions := make([]decisionView, 0, len(items))
	cleanup := make([]decisionView, 0)
	for _, item := range items {
		if item.State == store.DecisionViewUncleaned {
			cleanup = append(cleanup, item)
			continue
		}
		decisions = append(decisions, item)
	}
	optionGroups := make([][]decisionOptionView, 0, len(decisions)+len(cleanup))
	for _, item := range decisions {
		optionGroups = append(optionGroups, item.Options)
	}
	for _, item := range cleanup {
		optionGroups = append(optionGroups, item.Options)
	}
	if err := o.decisionMedia(ctx, optionGroups...); err != nil {
		return nil, nil, err
	}
	return jsonResult(map[string]any{"decisions": decisions, "needs_cleanup": cleanup, "truncated": truncated})
}

func (o operatorTools) operatorAttention(ctx context.Context, _ *gmcp.CallToolRequest, _ struct{}) (*gmcp.CallToolResult, any, error) {
	now := time.Now().UTC()
	attention, err := o.service.Store.Attention(ctx, now)
	if err != nil {
		return nil, nil, err
	}
	decisions := make([]map[string]any, 0, len(attention.Decisions.Items))
	for _, x := range attention.Decisions.Items {
		decisions = append(decisions, map[string]any{
			"key": x.Key, "source": x.Source, "source_ref": x.SourceRef, "id": x.ID,
			"lane": x.Lane, "question": x.Question, "created_at": x.CreatedAt,
			"due_at": x.DueAt, "overdue": x.Overdue, "read": x.Read, "woken": x.Woken,
		})
	}
	tasks := make([]map[string]any, 0, len(attention.Tasks.Items))
	for _, x := range attention.Tasks.Items {
		tasks = append(tasks, map[string]any{
			"key": x.Key, "id": x.ID, "title": x.Title, "lane": x.Lane,
			"state": x.State, "priority": x.Priority, "reason": x.Reason,
			"since": x.Since, "read": x.Read, "woken": x.Woken,
		})
	}
	return jsonResult(map[string]any{
		"decisions": map[string]any{"count": attention.Decisions.Count, "overdue": attention.Decisions.Overdue, "items": decisions},
		"tasks":     map[string]any{"count": attention.Tasks.Count, "awaiting_decision": attention.Tasks.AwaitingDecision, "stalled": attention.Tasks.Stalled, "items": tasks},
		"as_of":     now,
	})
}

// decisionPendingReason says why an open request is listed. An uncleaned
// request (its task merged or dropped) is cleanup, not an answer to give.
func decisionPendingReason(state string) string {
	switch state {
	case store.DecisionViewUncleaned:
		return "task_closed"
	case store.DecisionViewOverdue:
		return "overdue"
	}
	return "awaiting_answer"
}

// decisionOperatorOnly reports whether the request closes only on a verified
// operator path. It reads the store's effective policy, the rule ResolveDecision
// enforces, rather than restating it.
func decisionOperatorOnly(task store.Task, request store.DecisionRequest) bool {
	return request.EffectivePolicy(task.Refs.Disposition != nil) == store.DecisionPolicyOperatorDirect
}

func sameOptionKeys(a []decisionOptionView, b []store.DecisionOption) bool {
	if len(a) != len(b) {
		return false
	}
	for i := range a {
		if a[i].Key != b[i].Key {
			return false
		}
	}
	return true
}

type decisionAnswerInput struct {
	RequestID string `json:"request_id" jsonschema:"Required. Open decision request id in the form dr-<task>-<revision>. Example: dr-9406-1."`
	Option    string `json:"option,omitempty" jsonschema:"Optional; one of option or text is required. Chosen option key, a single letter A through F from the request options. Example: A."`
	Text      string `json:"text,omitempty" jsonschema:"Optional; one of option or text is required. Free-text answer, valid text within the server decision answer limit."`
	Note      string `json:"note,omitempty" jsonschema:"Optional. Note appended to text, or used as text when text is empty."`
	// On the dots channel, a request marked operator_only (operator_direct)
	// closes only as the operator's own answer: provenance operator_decided,
	// operator_quote with the operator's verbatim words, and decision_ref with
	// the exact request id. Absent, the answer is dots' own judgement and the
	// request refuses it. Any other channel refuses a claim.
	Provenance     string `json:"provenance,omitempty" jsonschema:"Optional. Who decided; allowed values: operator_decided or assistant_judgement; empty means assistant_judgement. Use operator_decided only with the operator's words for an operator_only request. Example: operator_decided."`
	OperatorQuote  string `json:"operator_quote,omitempty" jsonschema:"Optional. The operator's verbatim words; required with provenance operator_decided for an operator_only request and refused otherwise; at most 2000 bytes."`
	DecisionRef    string `json:"decision_ref,omitempty" jsonschema:"Optional. Exact request id the operator quote answers, in the form dr-<task>-<revision>; required with provenance operator_decided for an operator_only request. Example: dr-9406-1."`
	IdempotencyKey string `json:"idempotency_key,omitempty" jsonschema:"Optional. Client-chosen idempotency key of at most 128 bytes with no NUL byte; the same key and answer returns the first result, a different answer is refused. Example: answer-1."`
}

func (o operatorTools) decisionAnswer(ctx context.Context, _ *gmcp.CallToolRequest, in decisionAnswerInput) (*gmcp.CallToolResult, any, error) {
	out, err := o.answerDecision(ctx, in)
	if err != nil {
		return nil, nil, err
	}
	return jsonResult(out)
}

// decisionAnswerChoice merges the note into the answer text and refuses an
// answer with neither an option nor text. It is the one validation rule for
// decision_answer and decision_answer_batch.
func decisionAnswerChoice(option, text, note string) (string, string, error) {
	option = strings.TrimSpace(option)
	text = strings.TrimSpace(text)
	if note = strings.TrimSpace(note); note != "" {
		if text == "" {
			text = note
		} else {
			text += "\n\n" + note
		}
	}
	if option == "" && text == "" {
		return "", "", errors.New("an option or text is required")
	}
	return option, text, nil
}

// answerDecision is the single decision_answer write path. decision_answer
// returns its map as the tool result; decision_answer_batch calls it once per
// request so each item has the same validation, idempotency and audit row.
func (o operatorTools) answerDecision(ctx context.Context, in decisionAnswerInput) (map[string]any, error) {
	requestID := strings.TrimSpace(in.RequestID)
	if requestID == "" {
		return nil, errors.New("request_id is required")
	}
	option, text, err := decisionAnswerChoice(in.Option, in.Text, in.Note)
	if err != nil {
		return nil, err
	}
	// The write is keyed by the caller's idempotency key (optional): a repeat
	// with the same key and answer replays the first result, and every answer
	// writes its mcp_write_audit row in the same transaction.
	write, err := o.write(toolDecisionAnswer, strings.TrimSpace(in.IdempotencyKey))
	if err != nil {
		return nil, err
	}
	eventKey := ""
	if write.Key != "" {
		eventKey = store.MCPDecisionEventKey(o.principal.Actor, write.Key)
	}
	// On the dots (ChatGPT) channel a request marked operator_only closes only
	// as the operator's own words bound to this request; the store refuses
	// every other dots answer under the task lock and keeps the refusal as an
	// attempt (operator decision 399, hk 5132).
	out, err := o.service.Store.ResolveDecision(ctx, store.ResolveDecisionInput{
		RequestID: requestID, Kind: store.DecisionRequestAnswered, Option: option, Text: text,
		Channel: o.principal.decisionChannel(), Actor: o.principal.Actor, Verified: o.principal.Access,
		Provenance: strings.TrimSpace(in.Provenance), OperatorQuote: in.OperatorQuote, DecisionRef: strings.TrimSpace(in.DecisionRef),
		EventKey: eventKey, Audit: &write, Service: o.principal.Service, ViaMCP: true,
	})
	if err != nil {
		return nil, err
	}
	if out.Refusal != nil {
		return nil, out.Refusal
	}
	if out.Result == store.DecisionResultPendingConfirmation {
		// ResolveDecision recorded this attempt and left the request open: only
		// a verified operator path or a dots answer with the operator's words
		// closes an operator-only request. Refuse with the code rather than
		// report a success-shaped result.
		return nil, fmt.Errorf("%s: attempt %d waits for a verified operator answer", decisionOperatorOnlyCode, out.AttemptID)
	}
	return map[string]any{
		"result":        out.Result,
		"request":       out.Request,
		"actor":         o.principal.Actor,
		"channel":       o.principal.Channel,
		"author":        writeAuthor(o.principal),
		"client":        o.principal.Client,
		"client_source": clientSourceText,
		"console_url":   taskURL(out.Task.ID),
		"task":          map[string]any{"id": out.Task.ID, "state": out.Task.State, "console_url": taskURL(out.Task.ID)},
	}, nil
}

// decisionAnswerBatchMax is the most request ids one decision_answer_batch
// call answers.
const decisionAnswerBatchMax = 20

type decisionAnswerBatchInput struct {
	RequestIDs     []string `json:"request_ids" jsonschema:"One to twenty distinct non-empty decision request ids to answer, in the order the results come back; example dr-12-1, dr-13-1. Required."`
	Option         string   `json:"option,omitempty" jsonschema:"Option key applied to every request, one of the request's option keys (A to F); example A. Optional when text is given; one of option or text is required."`
	Text           string   `json:"text,omitempty" jsonschema:"Free-text answer applied to every request; example A로 진행해. Optional when option is given; one of option or text is required."`
	Note           string   `json:"note,omitempty" jsonschema:"Optional note appended to the answer text after a blank line on every request, the same as decision_answer's note."`
	IdempotencyKey string   `json:"idempotency_key,omitempty" jsonschema:"Optional idempotency key for a safe retry; request R uses the key <idempotency_key>/<R>, so a retry replays each item's first result and an item that failed before can be retried. <idempotency_key>/<request id> must be at most 128 bytes for every request id, or the whole call is refused before any item is answered; example batch-1."`
}

func (o operatorTools) decisionAnswerBatch(ctx context.Context, _ *gmcp.CallToolRequest, in decisionAnswerBatchInput) (*gmcp.CallToolResult, any, error) {
	if len(in.RequestIDs) == 0 || len(in.RequestIDs) > decisionAnswerBatchMax {
		return nil, nil, fmt.Errorf("request_ids must contain 1 to %d distinct non-empty ids", decisionAnswerBatchMax)
	}
	ids := make([]string, 0, len(in.RequestIDs))
	seen := make(map[string]struct{}, len(in.RequestIDs))
	for _, raw := range in.RequestIDs {
		id := strings.TrimSpace(raw)
		if id == "" {
			return nil, nil, errors.New("request_ids must contain non-empty ids")
		}
		if _, dup := seen[id]; dup {
			return nil, nil, fmt.Errorf("request_ids contains duplicate id %s", id)
		}
		seen[id] = struct{}{}
		ids = append(ids, id)
	}
	option, text, err := decisionAnswerChoice(in.Option, in.Text, in.Note)
	if err != nil {
		return nil, nil, err
	}
	key := strings.TrimSpace(in.IdempotencyKey)
	if key != "" {
		if strings.ContainsRune(key, 0) {
			return nil, nil, errors.New("idempotency_key must contain no NUL byte")
		}
		for _, id := range ids {
			itemKey := key + "/" + id
			if len(itemKey) > store.MaxIdempotencyKeyBytes {
				return nil, nil, fmt.Errorf("idempotency_key is too long for this batch: %s must be at most %d bytes for every request id", itemKey, store.MaxIdempotencyKeyBytes)
			}
		}
	}
	results := make([]map[string]any, 0, len(ids))
	answered, refused := 0, 0
	for _, id := range ids {
		itemKey := ""
		if key != "" {
			itemKey = key + "/" + id
		}
		out, err := o.answerDecision(ctx, decisionAnswerInput{RequestID: id, Option: option, Text: text, IdempotencyKey: itemKey})
		if err != nil {
			results = append(results, map[string]any{"request_id": id, "ok": false, "error": err.Error()})
			refused++
			continue
		}
		results = append(results, map[string]any{
			"request_id": id, "ok": true, "result": out["result"], "task": out["task"],
		})
		answered++
	}
	return jsonResult(map[string]any{"results": results, "answered": answered, "refused": refused})
}

// decisionOperatorOnlyCode is the refusal a non-operator caller gets on an
// operator_only request; the text after it names the attempt that waits.
const decisionOperatorOnlyCode = "decision_operator_only"

type taskCommentInput struct {
	ID             int64  `json:"id,omitempty" jsonschema:"Optional; one of id or task_id is required. hk task id to comment on; when both id and task_id are given they must be equal. Example: 9406."`
	TaskID         int64  `json:"task_id,omitempty" jsonschema:"Optional alias for id; one of id or task_id is required. Same hk task id; both given must be equal or the call is refused with id and task_id differ."`
	Body           string `json:"body" jsonschema:"Required. Comment body; nonblank, valid UTF-8, no NUL byte, within YouTrack's text bound, and not secret-like."`
	IdempotencyKey string `json:"idempotency_key,omitempty" jsonschema:"Optional. Client-chosen idempotency key of at most 128 bytes with no NUL byte; the same key returns the first comment with replayed true. Example: comment-1."`
}

func (o operatorTools) taskComment(ctx context.Context, _ *gmcp.CallToolRequest, in taskCommentInput) (*gmcp.CallToolResult, any, error) {
	taskID, err := taskIDArg(in.ID, in.TaskID)
	if err != nil {
		return nil, nil, err
	}
	if taskID < 1 {
		return nil, nil, errors.New("id must be positive")
	}
	if err := store.CheckTaskCommentBody(in.Body); err != nil {
		return nil, nil, err
	}
	write, err := o.write(toolTaskComment, strings.TrimSpace(in.IdempotencyKey))
	if err != nil {
		return nil, nil, err
	}
	comment, replayed, err := o.service.Store.CreateMCPTaskCommentProjected(ctx, taskID, in.Body, write)
	if err != nil {
		return nil, nil, err
	}
	return jsonResult(map[string]any{
		"comment": comment.TaskComment, "replayed": replayed, "actor": o.principal.Actor, "channel": o.principal.Channel,
		"author": writeAuthor(o.principal), "client": o.principal.Client, "client_source": clientSourceText,
		"console_url":         taskURL(taskID),
		"youtrack_projection": comment.YouTrackProjection,
	})
}

type taskIntakeInput struct {
	Title          string `json:"title" jsonschema:"Required. New task title; nonblank valid text. Example: MCP tool surface follow-up."`
	Body           string `json:"body" jsonschema:"Required. New task body text; valid UTF-8 without a NUL byte. Example: Describe the task body and acceptance here."`
	Project        string `json:"project" jsonschema:"Required. Existing hk project name to file the task into. Example: handoffkeep."`
	Lane           string `json:"lane,omitempty" jsonschema:"Optional. Lane name for the new task; empty uses the store intake lane triage. Example: handoffkeep-design."`
	Discussion     bool   `json:"discussion,omitempty" jsonschema:"선택 항목. true이면 triage 작업을 discussion 레인에 만들고 접수 및 댓글 소유 레인 알림을 억제합니다."`
	IdempotencyKey string `json:"idempotency_key,omitempty" jsonschema:"Optional. Client-chosen idempotency key of at most 128 bytes with no NUL byte; a repeat returns the task that key filed. Example: intake-1."`
}

func (o operatorTools) taskIntake(ctx context.Context, _ *gmcp.CallToolRequest, in taskIntakeInput) (*gmcp.CallToolResult, any, error) {
	title := strings.TrimSpace(in.Title)
	if title == "" {
		return nil, nil, errors.New("title is required")
	}
	project := strings.TrimSpace(in.Project)
	if project == "" {
		return nil, nil, errors.New("project is required")
	}
	lane := strings.TrimSpace(in.Lane)
	if in.Discussion {
		lane = store.LaneDiscussion
	}
	write, err := o.write(toolTaskIntake, strings.TrimSpace(in.IdempotencyKey))
	if err != nil {
		return nil, nil, err
	}
	// A caller's idempotency key names the task it filed, so a repeat with a
	// changed title still returns that task; without a key the content hash
	// keeps the existing identical-intake behaviour.
	sourceRef := chatgptSourceRef(title, in.Body, project)
	if write.Key != "" {
		sourceRef = intakeSourceRef(o.principal.Actor, write.Key)
	}
	intake := store.IntakeInput{
		Source: "chatgpt", SourceRef: sourceRef,
		Title: title, Body: in.Body, Project: &project, Lane: lane,
		Discussion: in.Discussion,
		CreatedBy:  intakeActor(principal{Actor: write.Author}), Client: o.principal.Client, Audit: &write,
	}
	// Refuse the intake before the duplicate search reads its title, so text the
	// store cannot hold (a NUL byte, a second line) never reaches PostgreSQL.
	if err := store.CheckIntake(intake); err != nil {
		return nil, nil, err
	}
	candidates, err := o.duplicateCandidates(ctx, title, lane)
	if err != nil {
		return nil, nil, err
	}
	var task store.Task
	var created bool
	if write.Service != "" {
		// A service intake queues its design-lane note in the same transaction
		// as the task (hk 6307); a repeat queues nothing.
		task, created, err = o.service.Store.IntakeServiceTask(ctx, write.Service, intake)
	} else {
		task, created, err = o.service.IntakeTask(ctx, intakeActor(principal{Actor: write.Author}), intake)
	}
	if err != nil {
		return nil, nil, err
	}
	mirrors, err := o.service.Store.ListYouTrackMirrors(ctx, []int64{task.ID})
	if err != nil {
		return nil, nil, err
	}
	mirror, mirrored := mirrors[task.ID]
	out := map[string]any{
		"created":              created,
		"task":                 taskSummaryOf(task, mirror, mirrored),
		"duplicate_candidates": candidates,
		"actor":                o.principal.Actor,
		"channel":              o.principal.Channel,
		"author":               write.Author,
		"client":               o.principal.Client,
		"client_source":        clientSourceText,
	}
	// The audit row commits with the task (store.IntakeInput.Audit), so a task
	// never lands without it and a repeat writes nothing.
	return jsonResult(out)
}

// duplicateCandidates reuses the console search to show likely duplicates
// before filing. The store search requires every query word, so extra words in
// the new title can hide an existing shorter title; try a few progressively
// shorter prefixes. The intake path itself stays the existing idempotent one:
// the same (source, source_ref) returns the task already recorded.
func (o operatorTools) duplicateCandidates(ctx context.Context, title, lane string) ([]taskSummary, error) {
	words := strings.Fields(title)
	tasks := make([]store.Task, 0, duplicateCandidateLimit)
	seen := map[int64]bool{}
	for attempt := 0; attempt < 5 && len(words) > 0 && len(tasks) < duplicateCandidateLimit; attempt++ {
		query := strings.Join(words, " ")
		if len(query) > 512 {
			query = strings.ToValidUTF8(query[:512], "")
		}
		results, err := o.service.Search(ctx, query, "tasks", lane, duplicateCandidateWindow)
		if err != nil {
			return nil, err
		}
		ids := make([]int64, 0, len(results))
		for _, result := range results {
			id, err := strconv.ParseInt(result.Key, 10, 64)
			if err != nil || seen[id] {
				continue
			}
			seen[id] = true
			ids = append(ids, id)
		}
		byID, err := o.tasksByID(ctx, ids)
		if err != nil {
			return nil, err
		}
		for _, id := range ids {
			if len(tasks) == duplicateCandidateLimit {
				break
			}
			task, found := byID[id]
			if !found || !duplicateCandidateState(task.State) {
				continue
			}
			tasks = append(tasks, task)
		}
		if len(words) == 1 {
			break
		}
		words = words[:len(words)-1]
	}
	return o.summaries(ctx, tasks)
}

func duplicateCandidateState(state string) bool {
	return state == store.StateBacklog || state == store.StateUnstarted || store.IsStartedState(state)
}

func chatgptSourceRef(title, body, project string) string {
	sum := sha256.Sum256([]byte(title + "\n" + body + "\n" + project))
	return "chatgpt-" + hex.EncodeToString(sum[:])
}

// intakeActor fits a principal into the store's name alphabet: IntakeTask
// records created_by as a name, and "operator:<email>" is not one. Comments
// and decisions keep the exact operator:<email> actor.
func intakeActor(p principal) string {
	name := strings.Map(func(r rune) rune {
		switch {
		case r >= 'a' && r <= 'z', r >= 'A' && r <= 'Z', r >= '0' && r <= '9', r == '.', r == '_', r == '-':
			return r
		}
		return '-'
	}, p.Actor)
	name = strings.Trim(name, "-")
	if len(name) > 128 {
		name = name[:128]
	}
	if name == "" {
		return "operator-chatgpt"
	}
	return name
}
