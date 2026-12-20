package mcp

import (
	"context"
	"encoding/base64"
	"encoding/json"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"time"

	"github.com/mgh3326/handoffkeep/internal/store"
	gmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	taskGetPreviewLimit      = 5
	taskGetJobsLimit         = 20
	taskGetAttachmentsLimit  = 50
	taskCommentsDefaultLimit = 50
	taskCommentsMaxLimit     = 100
	taskEventsDefaultLimit   = 50
	taskEventsMaxLimit       = 100
	changesSinceDefaultLimit = 50
	changesSinceMaxLimit     = 100
	// maxOpaqueCursorBytes bounds a cursor before it is decoded. A cursor is
	// one small JSON object in base64url; anything larger is a client error.
	maxOpaqueCursorBytes = 2048
)

// taskFieldSources names the canonical system for each task field (hk:doc
// design/2026-11-07/youtrack-first-operator-ui, hk 3461). "hk" is the hk
// Postgres record the agents write; "youtrack" is the operator's system of
// record. It is served with task_get so a reader never has to guess which
// side owns a value it is about to act on.
//
// Every task data field task_get returns has an entry. The three conceptual
// entries (comments_by_agents, operator_comments, korean_display_text) restate
// the design rule; response metadata such as comments_more and events_more is
// not a task field and is not listed.
var taskFieldSources = map[string]string{
	"id":               "hk",
	"title":            "hk",
	"body":             "hk",
	"body_doc":         "hk",
	"state":            "hk",
	"priority":         "hk",
	"kind":             "hk",
	"lane":             "hk",
	"project":          "hk",
	"area":             "hk",
	"claimed_by":       "hk",
	"created_by":       "hk",
	"refs":             "hk",
	"created_at":       "hk",
	"updated_at":       "hk",
	"started_at":       "hk",
	"completed_at":     "hk",
	"canceled_at":      "hk",
	"closed_at":        "hk",
	"parent":           "hk",
	"children":         "hk",
	"relations":        "hk",
	"blockers":         "hk",
	"project_owner":    "hk",
	"comments_preview": "hk",
	"events_preview":   "hk",
	"console_url":      "hk",
	"jobs":             "hk",
	"open_orders":      "hk",
	"attachments":      "hk",
	"external_links":   "hk",
	"field_sync":       "hk",
	// The ownership rule the design doc states.
	"comments_by_agents":  "hk",
	"operator_comments":   "youtrack",
	"korean_display_text": "youtrack",
	// The YouTrack mirror and the Korean display text come from YouTrack.
	"translations": "youtrack",
	"youtrack":     "youtrack",
}

// youTrackOwnedFields are the task_get fields whose sync time field_sync
// reports. The mirror's synced_at is the one watermark for the whole link, so
// every field here shares it.
var youTrackOwnedFields = []string{"operator_comments", "korean_display_text", "translations", "youtrack"}

// cursorKind tags an opaque cursor so a cursor from one tool cannot be
// replayed against another.
type cursorKind string

const (
	cursorTaskList   cursorKind = "task_list"
	cursorComments   cursorKind = "task_comments"
	cursorTaskEvents cursorKind = "task_events"
	cursorChanges    cursorKind = "changes_since"
	cursorDecisions  cursorKind = "decisions_history"
)

var errInvalidCursor = errors.New("invalid cursor")

// mcpCursor is the decoded form of every cursor these tools hand out. Time
// carries the (updated_at,id) keyset position for task_list and the task
// position for decisions_history; ID carries the after-id position for
// comments and events; Sync carries the sync_log position for changes_since.
// SessionTime, SessionID and SessionDone carry the session_decisions position
// for decisions_history.
type mcpCursor struct {
	Kind        string `json:"k"`
	Time        string `json:"t,omitempty"`
	ID          int64  `json:"i,omitempty"`
	Sync        int64  `json:"s,omitempty"`
	SessionTime string `json:"st,omitempty"`
	SessionID   int64  `json:"si,omitempty"`
	SessionDone bool   `json:"sd,omitempty"`
}

func encodeCursor(c mcpCursor) string {
	b, _ := json.Marshal(c)
	return base64.RawURLEncoding.EncodeToString(b)
}

func decodeCursor(raw string, kind cursorKind, c *mcpCursor) error {
	if raw == "" || len(raw) > maxOpaqueCursorBytes {
		return errInvalidCursor
	}
	b, err := base64.RawURLEncoding.DecodeString(raw)
	if err != nil || len(b) > maxOpaqueCursorBytes {
		return errInvalidCursor
	}
	if err := json.Unmarshal(b, c); err != nil || c.Kind != string(kind) {
		return errInvalidCursor
	}
	return nil
}

const (
	decisionsHistoryDefaultLimit = 20
	decisionsHistoryMaxLimit     = 100
)

// decisionHistoryFieldSources names the canonical system for each field of a
// decisions_history item. A closed request is hk's record; YouTrack mirrors
// nothing here.
var decisionHistoryFieldSources = map[string]string{
	"request_id": "hk", "task_id": "hk", "task_title": "hk", "question": "hk",
	"status": "hk", "operator_only": "hk", "options": "hk", "recommended_option": "hk",
	"chosen_option": "hk", "text": "hk", "receipt": "hk", "rationale": "hk",
	"recommendation_reason": "hk", "unverified": "hk", "one_fix": "hk",
	"decider": "hk", "responder": "hk", "provenance": "hk", "decided_at": "hk",
	"console_url": "hk", "record_id": "hk", "key": "hk", "lane": "hk",
	"reading": "hk", "quote": "hk", "recorded_by": "hk", "grounds": "hk",
}

type decisionsHistoryInput struct {
	Cursor string `json:"cursor,omitempty" jsonschema:"Optional. Opaque pagination cursor returned as next_cursor by the previous page, covering both closed requests and session decisions; empty starts at the newest. Never construct or parse one. Example: eyJrIjoiZGVjaXNpb25zX2hpc3RvcnkiLCJ0IjoiMjAyNi0xMi0yMFQwOTozMDowMFoiLCJpIjo0Miwic2QiOnRydWV9."`
	Limit  int    `json:"limit,omitempty" jsonschema:"Optional. Maximum items per list per page; values below 1 use the default of 20 and values above 100 are clamped to 100."`
}

// decisionHistoryView is one closed structured request: the question and its
// options as asked, the recommendation, what was chosen and by whom, and the
// task it belongs to.
type decisionHistoryView struct {
	RequestID         string               `json:"request_id"`
	TaskID            int64                `json:"task_id"`
	TaskTitle         string               `json:"task_title"`
	Question          string               `json:"question"`
	Status            string               `json:"status"`
	OperatorOnly      bool                 `json:"operator_only"`
	Options           []decisionOptionView `json:"options"`
	RecommendedOption string               `json:"recommended_option,omitempty"`
	ChosenOption      string               `json:"chosen_option,omitempty"`
	Text              string               `json:"text,omitempty"`
	Receipt           string               `json:"receipt,omitempty"`
	Rationale         string               `json:"rationale,omitempty"`
	// RecommendationReason, Unverified and OneFix are what the requester
	// said about its recommendation, its limits and its one suggested fix.
	RecommendationReason string   `json:"recommendation_reason,omitempty"`
	Unverified           []string `json:"unverified,omitempty"`
	OneFix               string   `json:"one_fix,omitempty"`
	// Grounds are the facts the recommendation rests on.
	Grounds    []string  `json:"grounds,omitempty"`
	Decider    string    `json:"decider,omitempty"`
	Responder  string    `json:"responder,omitempty"`
	Provenance string    `json:"provenance,omitempty"`
	DecidedAt  time.Time `json:"decided_at"`
	ConsoleURL string    `json:"console_url"`
}

// decisionsHistory pages closed structured requests newest task update first,
// keyset on (updated_at,id), and session-settled records newest record first,
// keyset on (created_at,id). A task touched after a page was read moves ahead
// of the cursor, as it does in task_list. One cursor carries both positions:
// next_cursor is empty only when both lists are exhausted.
func (o operatorTools) decisionsHistory(ctx context.Context, _ *gmcp.CallToolRequest, in decisionsHistoryInput) (*gmcp.CallToolResult, any, error) {
	limit := clampLimit(in.Limit, decisionsHistoryDefaultLimit, decisionsHistoryMaxLimit)
	var before *store.DecisionListPosition
	var sessionBefore *store.DecisionListPosition
	sessionDone := false
	if in.Cursor != "" {
		var cur mcpCursor
		if err := decodeCursor(in.Cursor, cursorDecisions, &cur); err != nil {
			return nil, nil, err
		}
		if cur.Time != "" {
			at, err := time.Parse(time.RFC3339Nano, cur.Time)
			if err != nil || cur.ID < 1 {
				return nil, nil, errInvalidCursor
			}
			before = &store.DecisionListPosition{UpdatedAt: at, ID: cur.ID}
		} else if cur.SessionTime == "" && !cur.SessionDone {
			return nil, nil, errInvalidCursor
		}
		switch {
		case cur.SessionDone:
			sessionDone = true
		case cur.SessionTime != "":
			at, err := time.Parse(time.RFC3339Nano, cur.SessionTime)
			if err != nil || cur.SessionID < 1 {
				return nil, nil, errInvalidCursor
			}
			sessionBefore = &store.DecisionListPosition{UpdatedAt: at, ID: cur.SessionID}
		}
	}
	now := time.Now().UTC()
	tasks, err := o.service.Store.ListClosedDecisionRequests(ctx, before, limit+1)
	if err != nil {
		return nil, nil, err
	}
	var sessionRecords []store.DecisionRecord
	if !sessionDone {
		f := store.DecisionRecordFilter{
			Status: store.DecisionStatusAnswered, Source: store.DecisionSourceSessionChat, Limit: limit + 1, NewestFirst: true,
		}
		if sessionBefore != nil {
			f.BeforeCreatedAt = &sessionBefore.UpdatedAt
			f.BeforeID = sessionBefore.ID
		}
		sessionRecords, err = o.service.Store.ListDecisionRecords(ctx, f, now)
		if err != nil {
			return nil, nil, err
		}
	}
	hasMore := len(tasks) > limit
	if hasMore {
		tasks = tasks[:limit]
	}
	sessionHasMore := len(sessionRecords) > limit
	if sessionHasMore {
		sessionRecords = sessionRecords[:limit]
	}
	truncated := hasMore || sessionHasMore
	next := ""
	if truncated {
		cur := mcpCursor{Kind: string(cursorDecisions), SessionDone: true}
		if hasMore || len(tasks) > 0 || before != nil {
			var pos store.DecisionListPosition
			switch {
			case len(tasks) > 0:
				last := tasks[len(tasks)-1]
				pos = store.DecisionListPosition{UpdatedAt: last.UpdatedAt, ID: last.ID}
			default:
				pos = *before
			}
			cur.Time = pos.UpdatedAt.UTC().Format(time.RFC3339Nano)
			cur.ID = pos.ID
		}
		if sessionHasMore && len(sessionRecords) > 0 {
			last := sessionRecords[len(sessionRecords)-1]
			cur.SessionDone = false
			cur.SessionTime = last.CreatedAt.UTC().Format(time.RFC3339Nano)
			cur.SessionID = last.ID
		}
		next = encodeCursor(cur)
	}
	items := make([]decisionHistoryView, 0, len(tasks))
	for _, task := range tasks {
		request := task.Refs.DecisionRequest
		if request == nil {
			continue
		}
		item := decisionHistoryView{
			RequestID: request.ID, TaskID: task.ID, TaskTitle: task.Title, Question: request.Question,
			Status: request.Status, OperatorOnly: decisionOperatorOnly(task, *request),
			Options: []decisionOptionView{}, Rationale: request.Reason, ConsoleURL: taskURL(task.ID),
			RecommendationReason: request.RecommendationReason, Unverified: request.Unverified, OneFix: request.OneFix, Grounds: request.Grounds,
		}
		if task.Refs.DecisionOptions != nil {
			item.Options = decisionOptionViews(task.Refs.DecisionOptions.Options)
			for _, option := range task.Refs.DecisionOptions.Options {
				if option.Recommended {
					item.RecommendedOption = option.Key
					break
				}
			}
		}
		if res := request.Resolution; res != nil {
			item.ChosenOption = res.Option
			item.Text = res.Text
			item.Receipt = res.Receipt
			item.Decider = res.By
			item.Responder = res.Responder
			item.Provenance = res.Provenance
			item.DecidedAt = res.At
		}
		items = append(items, item)
	}
	optionGroups := make([][]decisionOptionView, 0, len(items))
	for _, item := range items {
		optionGroups = append(optionGroups, item.Options)
	}
	if err := o.decisionMedia(ctx, optionGroups...); err != nil {
		return nil, nil, err
	}
	sessionDecisions := make([]map[string]any, 0, len(sessionRecords))
	for _, x := range sessionRecords {
		sessionDecisions = append(sessionDecisions, map[string]any{
			"record_id": x.ID, "key": x.SourceRef, "lane": x.Lane,
			"reading": x.Reading, "quote": x.Answer, "decided_at": x.AnsweredAt,
			"recorded_by": x.AnsweredBy, "grounds": x.Grounds,
		})
	}
	return jsonResult(map[string]any{
		"decisions": items, "session_decisions": sessionDecisions, "truncated": truncated, "next_cursor": next,
		"as_of": now, "field_sources": decisionHistoryFieldSources,
	})
}

func parseRFC3339(name, value string) (time.Time, error) {
	t, err := time.Parse(time.RFC3339, value)
	if err != nil {
		return time.Time{}, fmt.Errorf("%s must be an RFC3339 timestamp", name)
	}
	return t.UTC(), nil
}

func taskEventViews(events []store.TaskEvent) []taskEventView {
	out := make([]taskEventView, 0, len(events))
	for _, event := range events {
		out = append(out, taskEventView{
			ID: event.ID, Kind: event.Kind, From: event.From, To: event.To, By: event.By,
			Note: event.Note, Field: event.Field, FromValue: event.FromValue, ToValue: event.ToValue,
			Source: event.Source, At: event.At,
		})
	}
	return out
}

type translationView struct {
	Text  string `json:"text"`
	Stale bool   `json:"stale"`
}

// jobView is one job of task_get: the identifying fields plus the same
// readable run summary the console shows (hk 3516). The raw selection record
// is not served; run.why and run.others carry what it says.
type jobView struct {
	JobID     string       `json:"job_id"`
	State     string       `json:"state"`
	Role      string       `json:"role"`
	Host      string       `json:"host"`
	Family    string       `json:"family"`
	Profile   string       `json:"profile"`
	Model     string       `json:"model"`
	Harness   *string      `json:"harness"`
	Effort    *string      `json:"effort"`
	Pool      string       `json:"pool"`
	ReportDoc string       `json:"report_doc"`
	SpawnedAt *time.Time   `json:"spawned_at"`
	EndedAt   *time.Time   `json:"ended_at"`
	EndReason *string      `json:"end_reason"`
	Run       store.JobRun `json:"run"`
}

type blockerView struct {
	RelationID int64            `json:"relation_id"`
	Task       *store.TaskChild `json:"task,omitempty"`
}

type taskGetInput struct {
	ID     int64 `json:"id,omitempty" jsonschema:"Optional; one of id or task_id is required. hk task id to read in full; when both id and task_id are given they must be equal. Example: 9406."`
	TaskID int64 `json:"task_id,omitempty" jsonschema:"Optional alias for id; one of id or task_id is required. Same hk task id; both given must be equal or the call is refused with id and task_id differ."`
}

// taskGet is the complete single-task read: everything a reader needs to act
// on a task without a second round trip, except unbounded comment and event
// threads, which have their own paging tools.
func (o operatorTools) taskGet(ctx context.Context, _ *gmcp.CallToolRequest, in taskGetInput) (*gmcp.CallToolResult, any, error) {
	taskID, err := taskIDArg(in.ID, in.TaskID)
	if err != nil {
		return nil, nil, err
	}
	if taskID < 1 {
		return nil, nil, errors.New("id must be positive")
	}
	view, err := o.taskGetView(ctx, taskID)
	if err != nil {
		return nil, nil, err
	}
	return jsonResult(view)
}

// taskGetView builds the task_get payload. task_context embeds it under
// "task" so the bundle and the single-task read never drift apart.
func (o operatorTools) taskGetView(ctx context.Context, id int64) (map[string]any, error) {
	task, found, err := o.service.GetTask(ctx, id)
	if err != nil {
		return nil, err
	}
	if !found {
		return nil, errors.New("not_found")
	}
	body := ""
	bodyKey := task.BodyDoc
	if key, _, hasSection := strings.Cut(task.BodyDoc, "#"); hasSection {
		bodyKey = key
	}
	if bodyKey != "" {
		doc, ok, err := o.service.GetDocument(ctx, bodyKey)
		if err != nil {
			return nil, err
		}
		if ok {
			body = doc.Body
		}
	}
	mirrors, err := o.service.Store.ListYouTrackMirrors(ctx, []int64{task.ID})
	if err != nil {
		return nil, err
	}
	mirror, mirrored := mirrors[task.ID]
	summary := taskSummaryOf(task, mirror, mirrored)

	var owner *store.ProjectOwner
	if task.Project != nil && *task.Project != "" {
		projectOwner, err := o.service.Store.GetProjectOwner(ctx, *task.Project)
		if err != nil && !errors.Is(err, store.ErrProjectNotFound) {
			return nil, err
		}
		if err == nil {
			owner = &projectOwner
		}
	}

	translations := map[string]translationView{}
	sources := []store.TranslationSource{{
		EntityID: strconv.FormatInt(task.ID, 10), Field: "title", Original: task.Title,
	}}
	if body != "" {
		sources = append(sources, store.TranslationSource{
			EntityID: strconv.FormatInt(task.ID, 10), Field: "body", Original: body,
		})
	}
	translated, err := o.service.Store.ListTranslations(ctx, "task", sources)
	if err != nil {
		return nil, err
	}
	for _, row := range translated {
		translations[row.Field] = translationView{Text: row.Text, Stale: row.Stale}
	}

	briefIDs := []int64{}
	if task.ParentID != nil {
		briefIDs = append(briefIDs, *task.ParentID)
	}
	for _, relation := range task.Relations {
		if relation.Kind == store.RelationBlocks && relation.DstID == task.ID {
			briefIDs = append(briefIDs, relation.SrcID)
		}
	}
	briefs, err := o.service.Store.TaskBriefs(ctx, briefIDs)
	if err != nil {
		return nil, err
	}
	var parent *store.TaskChild
	if task.ParentID != nil {
		child := store.TaskChild{ID: *task.ParentID}
		if brief, ok := briefs[*task.ParentID]; ok {
			child = brief
		}
		parent = &child
	}
	blockers := make([]blockerView, 0)
	for _, relation := range task.Relations {
		if relation.Kind != store.RelationBlocks || relation.DstID != task.ID {
			continue
		}
		blocker := blockerView{RelationID: relation.ID}
		if brief, ok := briefs[relation.SrcID]; ok {
			blocker.Task = &brief
		}
		blockers = append(blockers, blocker)
	}

	comments, err := o.service.Store.RecentTaskComments(ctx, task.ID, taskGetPreviewLimit+1)
	if err != nil {
		return nil, err
	}
	commentsMore := len(comments) > taskGetPreviewLimit
	if commentsMore {
		comments = comments[len(comments)-taskGetPreviewLimit:]
	}
	events := task.Events
	eventsMore := len(events) > taskGetPreviewLimit
	if eventsMore {
		events = events[len(events)-taskGetPreviewLimit:]
	}

	jobRows, err := o.service.Store.ListJobsByTask(ctx, task.ID, taskGetJobsLimit+1)
	if err != nil {
		return nil, err
	}
	jobsMore := len(jobRows) > taskGetJobsLimit
	if jobsMore {
		jobRows = jobRows[:taskGetJobsLimit]
	}
	jobs := make([]jobView, 0, len(jobRows))
	for _, j := range jobRows {
		jobs = append(jobs, jobView{
			JobID: j.JobID, State: j.State, Role: j.Role, Host: j.Host, Family: j.Family, Profile: j.Profile,
			Model: j.Model, Harness: j.Harness, Effort: j.Effort, Pool: j.Pool, ReportDoc: j.ReportDoc,
			SpawnedAt: j.SpawnedAt, EndedAt: j.EndedAt, EndReason: j.EndReason, Run: j.Explain(),
		})
	}

	openOrders, err := o.service.Store.ListTaskOrders(ctx, task.ID, true)
	if err != nil {
		return nil, err
	}

	attachmentRows := []store.Attachment{}
	if bodyKey != "" {
		attachmentRows, err = o.service.Store.ListAttachments(ctx, "document", bodyKey, taskGetAttachmentsLimit+1)
		if err != nil {
			return nil, err
		}
	}
	attachmentsMore := len(attachmentRows) > taskGetAttachmentsLimit
	if attachmentsMore {
		attachmentRows = attachmentRows[:taskGetAttachmentsLimit]
	}
	attachments := make([]attachmentView, 0, len(attachmentRows))
	for _, a := range attachmentRows {
		attachments = append(attachments, attachmentView{
			SHA256: a.SHA256, SizeBytes: a.SizeBytes, MIME: a.MIME, OriginalName: a.OriginalName, CreatedAt: a.CreatedAt,
		})
	}

	var closedAt *time.Time
	switch {
	case task.CompletedAt != nil:
		closedAt = task.CompletedAt
	case task.CanceledAt != nil:
		closedAt = task.CanceledAt
	}

	return map[string]any{
		"id":               summary.ID,
		"title":            summary.Title,
		"body":             body,
		"body_doc":         task.BodyDoc,
		"state":            summary.State,
		"priority":         summary.Priority,
		"kind":             task.Kind,
		"lane":             summary.Lane,
		"project":          summary.Project,
		"area":             task.Area,
		"claimed_by":       task.ClaimedBy,
		"created_by":       task.CreatedBy,
		"refs":             task.Refs,
		"created_at":       task.CreatedAt,
		"updated_at":       summary.UpdatedAt,
		"started_at":       task.StartedAt,
		"completed_at":     task.CompletedAt,
		"canceled_at":      task.CanceledAt,
		"closed_at":        closedAt,
		"parent":           parent,
		"children":         task.Children,
		"relations":        task.Relations,
		"spawn":            task.Spawn,
		"blockers":         blockers,
		"project_owner":    owner,
		"translations":     translations,
		"comments_preview": comments,
		"comments_more":    commentsMore,
		"events_preview":   taskEventViews(events),
		"events_more":      eventsMore,
		"jobs":             jobs,
		"jobs_more":        jobsMore,
		"open_orders":      openOrders,
		"attachments":      attachments,
		"attachments_more": attachmentsMore,
		"external_links":   externalLinksOf(task, mirror, mirrored),
		"field_sync":       fieldSyncOf(mirror, mirrored),
		"youtrack":         summary.YouTrack,
		"console_url":      summary.ConsoleURL,
		"field_sources":    taskFieldSources,
	}, nil
}

// attachmentView is one attachment listed on a task, bound through its body
// document or its task ref. The private object URL is not served here;
// attachment_get_url mints it.
type attachmentView struct {
	SHA256       string    `json:"sha256"`
	SizeBytes    int64     `json:"size_bytes"`
	MIME         string    `json:"mime"`
	OriginalName string    `json:"original_name"`
	CreatedAt    time.Time `json:"created_at"`
}

// externalLinkView is one link from a task to a system outside its row. Ref is
// the stored value; URL is set only when that value is an https link. Access
// keeps "link stored" and "access verified" separate (hk 3475): "stored" means
// hk holds the reference; nothing verifies it is reachable from the reader's
// side yet, so "verified" and "unreachable" are reserved for a checker.
type externalLinkView struct {
	Kind   string  `json:"kind"`
	Source string  `json:"source"`
	Ref    string  `json:"ref"`
	URL    *string `json:"url"`
	Access string  `json:"access"`
}

// fieldSyncView says when a YouTrack-owned field was last synced and where it
// comes from. Status is "unknown" with a null time when no watermark exists
// (an hk task not mirrored, or a link adopted before its first push).
type fieldSyncView struct {
	Source       string     `json:"source"`
	Status       string     `json:"status"`
	LastSyncedAt *time.Time `json:"last_synced_at"`
	SourceURL    *string    `json:"source_url"`
}

func httpsOrNil(value string) *string {
	if strings.HasPrefix(value, "https://") {
		return &value
	}
	return nil
}

// externalLinksOf lists the task's links to pull requests, reports, documents,
// and YouTrack, in a fixed order.
func externalLinksOf(task store.Task, mirror store.YouTrackMirror, mirrored bool) []externalLinkView {
	links := []externalLinkView{}
	add := func(kind, source, ref string) {
		if ref != "" {
			links = append(links, externalLinkView{Kind: kind, Source: source, Ref: ref, URL: httpsOrNil(ref), Access: "stored"})
		}
	}
	add("pr", "hk", task.Refs.PR)
	add("origin_pr", "hk", task.Refs.OriginPR)
	add("revert_pr", "hk", task.Refs.RevertPR)
	add("report", "hk", task.Refs.ReportPath)
	add("document", "hk", task.BodyDoc)
	if mirrored && mirror.DisplayRef != "" {
		links = append(links, externalLinkView{Kind: "youtrack", Source: "youtrack", Ref: mirror.DisplayRef, URL: httpsOrNil(mirror.URL), Access: "stored"})
	}
	return links
}

// fieldSyncOf gives every YouTrack-owned field the mirror's watermark.
func fieldSyncOf(mirror store.YouTrackMirror, mirrored bool) map[string]fieldSyncView {
	out := make(map[string]fieldSyncView, len(youTrackOwnedFields))
	for _, field := range youTrackOwnedFields {
		view := fieldSyncView{Source: "youtrack", Status: "unknown"}
		if mirrored {
			view.SourceURL = httpsOrNil(mirror.URL)
			if mirror.SyncedAt != nil {
				at := *mirror.SyncedAt
				view.Status = "synced"
				view.LastSyncedAt = &at
			}
		}
		out[field] = view
	}
	return out
}

type taskCommentsInput struct {
	ID     int64   `json:"id,omitempty" jsonschema:"Optional; one of id or task_id is required. hk task id whose comments to page; when both id and task_id are given they must be equal. Example: 9406."`
	TaskID int64   `json:"task_id,omitempty" jsonschema:"Optional alias for id; one of id or task_id is required. Same hk task id; both given must be equal or the call is refused with id and task_id differ."`
	Cursor *string `json:"cursor,omitempty" jsonschema:"Optional. Opaque pagination cursor returned as next_cursor by the previous page; send an empty string for the first page. Never construct or parse one. Example: eyJrIjoidGFza19jb21tZW50cyIsImkiOjEyfQ."`
	Limit  int     `json:"limit,omitempty" jsonschema:"Optional. Maximum comments per page; values below 1 use the default of 50 and values above 100 are clamped to 100."`
}

// taskComments pages a task's comments oldest to newest. The cursor is opaque;
// an empty cursor starts at the oldest comment.
func (o operatorTools) taskComments(ctx context.Context, _ *gmcp.CallToolRequest, in taskCommentsInput) (*gmcp.CallToolResult, any, error) {
	taskID, err := taskIDArg(in.ID, in.TaskID)
	if err != nil {
		return nil, nil, err
	}
	if taskID < 1 {
		return nil, nil, errors.New("id must be positive")
	}
	limit := clampLimit(in.Limit, taskCommentsDefaultLimit, taskCommentsMaxLimit)
	var after int64
	if in.Cursor != nil && *in.Cursor != "" {
		var cur mcpCursor
		if err := decodeCursor(*in.Cursor, cursorComments, &cur); err != nil {
			return nil, nil, err
		}
		if cur.ID < 0 {
			return nil, nil, errInvalidCursor
		}
		after = cur.ID
	}
	rows, err := o.service.ListTaskComments(ctx, taskID, after, limit+1)
	if errors.Is(err, store.ErrTaskNotFound) {
		return nil, nil, errors.New("not_found")
	}
	if err != nil {
		return nil, nil, err
	}
	hasMore := len(rows) > limit
	if hasMore {
		rows = rows[:limit]
	}
	next := ""
	if hasMore && len(rows) > 0 {
		next = encodeCursor(mcpCursor{Kind: string(cursorComments), ID: rows[len(rows)-1].ID})
	}
	return jsonResult(map[string]any{"comments": rows, "next_cursor": next, "has_more": hasMore})
}

type taskEventsInput struct {
	ID     int64   `json:"id,omitempty" jsonschema:"Optional; one of id or task_id is required. hk task id whose events to page; when both id and task_id are given they must be equal. Example: 9406."`
	TaskID int64   `json:"task_id,omitempty" jsonschema:"Optional alias for id; one of id or task_id is required. Same hk task id; both given must be equal or the call is refused with id and task_id differ."`
	Cursor *string `json:"cursor,omitempty" jsonschema:"Optional. Opaque pagination cursor returned as next_cursor by the previous page; send an empty string for the first page. Never construct or parse one. Example: eyJrIjoidGFza19ldmVudHMiLCJpIjoxMn0."`
	Limit  int     `json:"limit,omitempty" jsonschema:"Optional. Maximum events per page; values below 1 use the default of 50 and values above 100 are clamped to 100."`
}

// taskEvents pages a task's events oldest to newest. An event id is issued in
// append order, so an after-id cursor never repeats or skips a row.
func (o operatorTools) taskEvents(ctx context.Context, _ *gmcp.CallToolRequest, in taskEventsInput) (*gmcp.CallToolResult, any, error) {
	taskID, err := taskIDArg(in.ID, in.TaskID)
	if err != nil {
		return nil, nil, err
	}
	if taskID < 1 {
		return nil, nil, errors.New("id must be positive")
	}
	limit := clampLimit(in.Limit, taskEventsDefaultLimit, taskEventsMaxLimit)
	var after int64
	if in.Cursor != nil && *in.Cursor != "" {
		var cur mcpCursor
		if err := decodeCursor(*in.Cursor, cursorTaskEvents, &cur); err != nil {
			return nil, nil, err
		}
		if cur.ID < 0 {
			return nil, nil, errInvalidCursor
		}
		after = cur.ID
	}
	rows, err := o.service.Store.ListTaskEvents(ctx, taskID, after, limit+1)
	if errors.Is(err, store.ErrTaskNotFound) {
		return nil, nil, errors.New("not_found")
	}
	if err != nil {
		return nil, nil, err
	}
	hasMore := len(rows) > limit
	if hasMore {
		rows = rows[:limit]
	}
	next := ""
	if hasMore && len(rows) > 0 {
		next = encodeCursor(mcpCursor{Kind: string(cursorTaskEvents), ID: rows[len(rows)-1].ID})
	}
	return jsonResult(map[string]any{"events": rows, "next_cursor": next, "has_more": hasMore})
}

type changeItem struct {
	SyncID  int64  `json:"sync_id"`
	Cursor  string `json:"cursor"`
	Kind    string `json:"kind"`
	Model   string `json:"model"`
	ModelID string `json:"model_id"`
	Action  string `json:"action"`
	TaskID  *int64 `json:"task_id,omitempty"`
	// TaskCurrent is the task's summary when the feed is read, not the state
	// at this historical row. A task with several rows in one page repeats the
	// same current summary on each; task_events is the ordered history.
	TaskCurrent *taskSummary `json:"task_current,omitempty"`
	At          time.Time    `json:"at"`
}

type changesSinceInput struct {
	Cursor *string `json:"cursor,omitempty" jsonschema:"Optional. Opaque change-feed cursor returned as next_cursor; send an empty string to start at the beginning; cannot be combined with since. Never construct or parse one. Example: eyJrIjoiY2hhbmdlc19zaW5jZSIsInMiOjE0Mn0."`
	Since  string  `json:"since,omitempty" jsonschema:"Optional. RFC3339 timestamp with a timezone offset to start the feed at; cannot be combined with cursor. Example: 2026-12-20T09:30:00Z."`
	Limit  int     `json:"limit,omitempty" jsonschema:"Optional. Maximum items per page; values below 1 use the default of 50 and values above 100 are clamped to 100."`
}

// changeKind names a feed row for a watcher. A task row is created, updated
// (a transition is an update whose task state changed) or deleted; comments
// and the other synced models keep their own names.
func changeKind(model, action string) string {
	switch model {
	case "task":
		switch action {
		case "I":
			return "task_created"
		case "D":
			return "task_deleted"
		}
		return "task_updated"
	case "task_comment":
		return "task_commented"
	case "decision":
		return "decision_changed"
	case "document":
		return "document_changed"
	}
	return model + "_changed"
}

func changeTaskID(model, modelID string) int64 {
	id, err := strconv.ParseInt(modelID, 10, 64)
	if err != nil || id < 1 {
		return 0
	}
	if model != "task" {
		return 0
	}
	return id
}

// changesSince serves the sync_log feed as one stream a watcher can process
// exactly once: each row has a monotonic sync_id, and next_cursor is the last
// row this call returned. The feed is the same one the CLI reads with
// `handoffkeep sync delta`; see docs/mcp.md for its retention.
func (o operatorTools) changesSince(ctx context.Context, _ *gmcp.CallToolRequest, in changesSinceInput) (*gmcp.CallToolResult, any, error) {
	limit := clampLimit(in.Limit, changesSinceDefaultLimit, changesSinceMaxLimit)
	if in.Cursor != nil && *in.Cursor != "" && strings.TrimSpace(in.Since) != "" {
		return nil, nil, errors.New("pass cursor or since, not both")
	}
	var after int64
	switch {
	case in.Cursor != nil && *in.Cursor != "":
		var cur mcpCursor
		if err := decodeCursor(*in.Cursor, cursorChanges, &cur); err != nil {
			return nil, nil, err
		}
		if cur.Sync < 0 {
			return nil, nil, errInvalidCursor
		}
		after = cur.Sync
	case strings.TrimSpace(in.Since) != "":
		since, err := parseRFC3339("since", strings.TrimSpace(in.Since))
		if err != nil {
			return nil, nil, err
		}
		if after, err = o.service.Store.SyncIDAt(ctx, since); err != nil {
			return nil, nil, err
		}
	}
	changes, meta, err := o.service.Store.SyncDelta(ctx, after, limit+1)
	if err != nil {
		var reset *store.SyncReset
		if errors.As(err, &reset) {
			// SyncDelta returns rows with sync_id > after, while MinSyncID is
			// the oldest retained row itself. Resuming at MinSyncID would skip
			// that row; resume one before it.
			resume := reset.MinSyncID
			if resume > 0 {
				resume--
			}
			resumeCursor := encodeCursor(mcpCursor{Kind: string(cursorChanges), Sync: resume})
			return jsonResult(map[string]any{
				"items":                   []changeItem{},
				"next_cursor":             resumeCursor,
				"min_cursor":              resumeCursor,
				"oldest_retained_sync_id": reset.MinSyncID,
				"max_cursor":              encodeCursor(mcpCursor{Kind: string(cursorChanges), Sync: meta.MaxSyncID}),
				"has_more":                false,
				"reset":                   true,
				"message":                 "the cursor predates the server's sync retention; continue from min_cursor (the position before the oldest retained row) and expect a gap",
			})
		}
		if errors.Is(err, store.ErrInvalidSync) {
			return nil, nil, errInvalidCursor
		}
		return nil, nil, err
	}
	hasMore := len(changes) > limit
	if hasMore {
		changes = changes[:limit]
	}
	nextSync := meta.LastSyncID
	if hasMore && len(changes) > 0 {
		nextSync = changes[len(changes)-1].SyncID
	}

	taskIDs := map[int64]bool{}
	commentIDs := []int64{}
	for _, change := range changes {
		switch change.Model {
		case "task":
			if id := changeTaskID(change.Model, change.ModelID); id > 0 {
				taskIDs[id] = true
			}
		case "task_comment":
			if change.Action == "D" {
				continue
			}
			if id, err := strconv.ParseInt(change.ModelID, 10, 64); err == nil && id > 0 {
				commentIDs = append(commentIDs, id)
			}
		}
	}
	commentTasks, err := o.service.Store.TaskIDsForComments(ctx, commentIDs)
	if err != nil {
		return nil, nil, err
	}
	for _, id := range commentTasks {
		taskIDs[id] = true
	}
	ids := make([]int64, 0, len(taskIDs))
	for id := range taskIDs {
		ids = append(ids, id)
	}
	tasks, err := o.service.Store.TasksByIDs(ctx, ids)
	if err != nil {
		return nil, nil, err
	}
	summaries, err := o.summaries(ctx, tasks)
	if err != nil {
		return nil, nil, err
	}
	byID := make(map[int64]taskSummary, len(summaries))
	for _, summary := range summaries {
		byID[summary.ID] = summary
	}

	items := make([]changeItem, 0, len(changes))
	for _, change := range changes {
		item := changeItem{
			SyncID: change.SyncID, Cursor: encodeCursor(mcpCursor{Kind: string(cursorChanges), Sync: change.SyncID}),
			Kind: changeKind(change.Model, change.Action), Model: change.Model, ModelID: change.ModelID,
			Action: change.Action, At: change.At,
		}
		taskID := changeTaskID(change.Model, change.ModelID)
		if taskID == 0 && change.Model == "task_comment" {
			if id, err := strconv.ParseInt(change.ModelID, 10, 64); err == nil {
				taskID = commentTasks[id]
			}
		}
		if taskID > 0 {
			id := taskID
			item.TaskID = &id
			if summary, ok := byID[taskID]; ok {
				item.TaskCurrent = &summary
			}
		}
		items = append(items, item)
	}
	return jsonResult(map[string]any{
		"items":       items,
		"next_cursor": encodeCursor(mcpCursor{Kind: string(cursorChanges), Sync: nextSync}),
		"max_cursor":  encodeCursor(mcpCursor{Kind: string(cursorChanges), Sync: meta.MaxSyncID}),
		"has_more":    hasMore,
		"reset":       false,
	})
}
