package mcp

import (
	"context"
	"encoding/base64"
	"fmt"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/golang-jwt/jwt/v5"
	"github.com/mgh3326/handoffkeep/internal/api"
	"github.com/mgh3326/handoffkeep/internal/attachments"
	"github.com/mgh3326/handoffkeep/internal/store"
	gmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

type mcpTaskUpdateOut struct {
	Changed      []string  `json:"changed"`
	Revision     time.Time `json:"revision"`
	Replayed     bool      `json:"replayed"`
	Actor        string    `json:"actor"`
	Channel      string    `json:"channel"`
	Author       string    `json:"author"`
	YouTrackSync string    `json:"youtrack_sync"`
}

func TestAccessAndBearerActorMCPWrites(t *testing.T) {
	st := newOperatorStore(t)
	db := &memAttachmentDB{rows: map[string]store.Attachment{}}
	objects := &memObjects{objects: map[string][]byte{}}
	allow := map[string]bool{}
	for _, mime := range strings.Split(attachments.DefaultMIMEAllow, ",") {
		allow[mime] = true
	}
	manager := &attachments.Manager{Store: db, Objects: objects, Enabled: true, Config: attachments.Config{
		MaxBytes: 50 << 20, StorageCap: 1 << 30, PutCap: 1000, GetCap: 1000, Allow: allow,
	}}
	fixture := newAccessFixtureWithAllowedEmails(t, "someone@example.com")
	srv := httptest.NewServer(HTTPHandler(api.Service{Store: st, Attachments: manager}, api.Tokens{"bearer-client": "bearer-secret"}, fixture.verifier, fixture.services))
	t.Cleanup(srv.Close)
	accessSession := connectMCP(t, srv.URL, map[string]string{"Cf-Access-Jwt-Assertion": fixture.token(t, jwt.MapClaims{"email": "someone@example.com"})})
	bearerSession := connectMCP(t, srv.URL, map[string]string{"Authorization": "Bearer bearer-secret"})
	const operator = "operator:someone@example.com"

	for _, tc := range []struct {
		name    string
		session *gmcp.ClientSession
		actor   string
	}{
		{"access", accessSession, operator},
		{"bearer", bearerSession, "bearer-client"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			suffix := tc.name
			document := callTool[struct {
				Document store.Document `json:"document"`
			}](t, tc.session, "put_document", map[string]any{"key": "actor-test/" + suffix, "kind": "note", "body": "document"})
			if document.Document.CreatedBy != tc.actor {
				t.Fatalf("document created_by=%q", document.Document.CreatedBy)
			}

			_, err := attachmentCall(t, tc.session, "attachment_put", map[string]any{"name": suffix + ".txt", "mime": "text/plain", "content_base64": base64.StdEncoding.EncodeToString([]byte("attachment-" + suffix))})
			if err != nil {
				t.Fatal(err)
			}
			foundAttachment := false
			for _, row := range db.rows {
				if row.OriginalName == suffix+".txt" {
					foundAttachment = true
					if row.CreatedBy != tc.actor {
						t.Fatalf("attachment created_by=%q, want %q", row.CreatedBy, tc.actor)
					}
				}
			}
			if !foundAttachment {
				t.Fatal("attachment row was not stored")
			}
		})
	}
}

type mcpDecisionAskOut struct {
	RequestID string `json:"request_id"`
	Duplicate bool   `json:"duplicate"`
	Replayed  bool   `json:"replayed"`
}

// writesSession serves the operator tools to an Access (ChatGPT-channel)
// principal, the path dots writes through.
func writesSession(t *testing.T, st *store.Store) *gmcp.ClientSession {
	t.Helper()
	fixture := newAccessFixture(t)
	srv := httptest.NewServer(HTTPHandler(api.Service{Store: st}, api.Tokens{"tester": "bearer-secret"}, fixture.verifier, fixture.services))
	t.Cleanup(srv.Close)
	assertion := fixture.token(t, jwt.MapClaims{"email": "operator@example.com"})
	return connectMCP(t, srv.URL, map[string]string{"Cf-Access-Jwt-Assertion": assertion})
}

func TestTaskUpdateRevisionReplayAndAuthor(t *testing.T) {
	st := newOperatorStore(t)
	ctx := context.Background()
	task := newOperatorTask(t, st, "task update fixture")
	session := writesSession(t, st)
	const operator = "operator:operator@example.com"

	read := func() store.Task {
		t.Helper()
		x, found, err := st.GetTask(ctx, task.ID)
		if err != nil || !found {
			t.Fatalf("read task: found=%v err=%v", found, err)
		}
		return x
	}
	before := read()

	// A revision the caller did not read is a conflict: nothing is written.
	stale := before.UpdatedAt.Add(-time.Hour).UTC().Format(time.RFC3339Nano)
	text, isError := toolText(t, session, "task_update", map[string]any{
		"id": task.ID, "expected_updated_at": stale, "idempotency_key": "upd-stale", "priority": 1,
	})
	if !isError || !strings.Contains(text, "revision_conflict") {
		t.Fatalf("stale revision: isError=%v text=%q", isError, text)
	}
	if read().Priority != before.Priority {
		t.Fatal("a conflicting task_update wrote the priority")
	}

	expected := before.UpdatedAt.UTC().Format(time.RFC3339Nano)
	args := map[string]any{
		"id": task.ID, "expected_updated_at": expected, "idempotency_key": "upd-1", "priority": 1, "note": "raise",
	}
	first := callTool[mcpTaskUpdateOut](t, session, "task_update", args)
	if first.Replayed || len(first.Changed) != 1 || first.Changed[0] != "priority" {
		t.Fatalf("first update=%+v", first)
	}
	if first.Actor != operator || first.Channel != ChannelChatGPT || first.Author != "dots" {
		t.Fatalf("first update attribution=%+v", first)
	}
	if first.YouTrackSync != "applied" {
		t.Fatalf("youtrack_sync=%q for an unmirrored task", first.YouTrackSync)
	}
	after := read()
	if after.Priority != 1 {
		t.Fatalf("priority=%d after update", after.Priority)
	}
	// The event carries the author label, so the console shows dots.
	foundDots := false
	for _, event := range after.Events {
		if event.Field == "priority" && event.By == "dots" {
			foundDots = true
		}
	}
	if !foundDots {
		t.Fatalf("no priority event by dots in %+v", after.Events)
	}

	// The same key replays the first result even though the revision is now
	// stale, and writes nothing.
	replay := callTool[mcpTaskUpdateOut](t, session, "task_update", args)
	if !replay.Replayed || !replay.Revision.Equal(first.Revision) {
		t.Fatalf("replay=%+v first=%+v", replay, first)
	}
	if !read().UpdatedAt.Equal(after.UpdatedAt) {
		t.Fatal("a replayed task_update changed the task")
	}
}

// youtrack_sync is sync_pending for a change only when the change reaches the
// task's YouTrack issue: the task-fields mode is on and the task is bound. A
// mirror row alone does not carry it; with every mode off the answer is the
// one a task without an issue gets.
func TestTaskUpdateYouTrackSyncFollowsFieldsMode(t *testing.T) {
	st, pool := newPostgresOperatorStoreWithPool(t)
	ctx := context.Background()
	task := newOperatorTask(t, st, "task update sync fixture")
	if _, err := st.UpsertYouTrackMirror(ctx, store.YouTrackMirrorInput{
		TaskID: task.ID, IssueID: "yt-sync-1", DisplayRef: "HK-SYNC-1",
		URL: "https://youtrack.example/issue/HK-SYNC-1", Tenant: "test", Role: "mirror",
	}); err != nil {
		t.Fatal(err)
	}
	session := writesSession(t, st)
	update := func(key string, priority int) string {
		t.Helper()
		x, found, err := st.GetTask(ctx, task.ID)
		if err != nil || !found {
			t.Fatalf("read task: found=%v err=%v", found, err)
		}
		out := callTool[mcpTaskUpdateOut](t, session, "task_update", map[string]any{
			"id": task.ID, "expected_updated_at": x.UpdatedAt.UTC().Format(time.RFC3339Nano),
			"idempotency_key": key, "priority": priority,
		})
		if len(out.Changed) != 1 {
			t.Fatalf("update %s changed %v, want priority", key, out.Changed)
		}
		return out.YouTrackSync
	}

	if got := update("mirror-all-off", 1); got != "applied" {
		t.Fatalf("all modes off, mirror only: youtrack_sync=%q, want applied", got)
	}
	st.SetYTFieldsMode(store.YTFieldsOn, "test")
	if got := update("mirror-unbound", 2); got != "applied" {
		t.Fatalf("fields mode on, mirror without binding: youtrack_sync=%q, want applied", got)
	}
	if _, err := pool.Exec(ctx, `INSERT INTO yt_task_bindings(task_id, tenant, issue_id, bound_by, bound_at)
		VALUES ($1, 'test', 'yt-sync-1', 'test', now())`, task.ID); err != nil {
		t.Fatal(err)
	}
	if got := update("bound-on", 3); got != "sync_pending" {
		t.Fatalf("fields mode on, bound: youtrack_sync=%q, want sync_pending", got)
	}
	st.SetYTFieldsMode(store.YTFieldsOff, "")
	if got := update("bound-off", 4); got != "applied" {
		t.Fatalf("fields mode off again: youtrack_sync=%q, want applied", got)
	}
}

func TestYouTrackSyncStatusNeedsACarriedChange(t *testing.T) {
	for _, c := range []struct {
		carried bool
		changed int
		want    string
	}{
		{true, 1, "sync_pending"},
		{false, 1, "applied"},
		{true, 0, "applied"},
		{false, 0, "applied"},
	} {
		if got := youTrackSyncStatus(c.carried, c.changed); got != c.want {
			t.Errorf("carried=%v changed=%d: %q, want %q", c.carried, c.changed, got, c.want)
		}
	}
}

func TestTaskUpdateRefusesIncompleteInput(t *testing.T) {
	st := newOperatorStore(t)
	task := newOperatorTask(t, st, "task update refusal fixture")
	session := writesSession(t, st)
	expected := task.UpdatedAt.UTC().Format(time.RFC3339Nano)

	// The input schema declares idempotency_key required, so a call without it
	// is refused before the handler runs, and the refusal names the key.
	text, isError := toolText(t, session, "task_update", map[string]any{
		"id": task.ID, "expected_updated_at": expected, "priority": 1,
	})
	if !isError || !strings.Contains(text, "required") || !strings.Contains(text, `"idempotency_key"`) {
		t.Fatalf("missing key: isError=%v text=%q", isError, text)
	}
	// A blank key passes the schema; the handler refuses it by name.
	text, isError = toolText(t, session, "task_update", map[string]any{
		"id": task.ID, "expected_updated_at": expected, "idempotency_key": "  ", "priority": 1,
	})
	if !isError || !strings.Contains(text, "idempotency_key is required") {
		t.Fatalf("blank key: isError=%v text=%q", isError, text)
	}
	text, isError = toolText(t, session, "task_update", map[string]any{
		"id": task.ID, "expected_updated_at": expected, "idempotency_key": "upd-empty",
	})
	if !isError || !strings.Contains(text, "invalid_task_update") {
		t.Fatalf("no field: isError=%v text=%q", isError, text)
	}
}

func TestTaskCommentReplaysByKey(t *testing.T) {
	st := newOperatorStore(t)
	ctx := context.Background()
	task := newOperatorTask(t, st, "comment replay fixture")
	session := writesSession(t, st)
	args := map[string]any{"id": task.ID, "body": "dots note", "idempotency_key": "cmt-1"}

	first := callTool[commentOut](t, session, "task_comment", args)
	if first.Comment.Author != "dots" {
		t.Fatalf("author=%q", first.Comment.Author)
	}
	again := callTool[commentOut](t, session, "task_comment", args)
	if again.Comment.ID != first.Comment.ID {
		t.Fatalf("replay wrote comment %d, first was %d", again.Comment.ID, first.Comment.ID)
	}
	comments, err := st.ListTaskComments(ctx, task.ID, 0, store.TaskCommentListMax)
	if err != nil {
		t.Fatal(err)
	}
	if len(comments) != 1 {
		t.Fatalf("comments=%d after a replayed key, want 1", len(comments))
	}
}

func TestTaskIntakeKeyNamesTheFiledTask(t *testing.T) {
	st := newOperatorStore(t)
	ctx := context.Background()
	if _, err := st.AddTaskProject(ctx, "mcp-project", "tester"); err != nil {
		t.Fatal(err)
	}
	session := writesSession(t, st)
	first := callTool[intakeOut](t, session, "task_intake", map[string]any{
		"title": "keyed intake first title", "body": "filed once", "project": "mcp-project", "idempotency_key": "intake-1",
	})
	if !first.Created {
		t.Fatalf("first intake not created: %+v", first)
	}
	// A changed title with the same key is still the same filing.
	again := callTool[intakeOut](t, session, "task_intake", map[string]any{
		"title": "keyed intake retitled", "body": "different body", "project": "mcp-project", "idempotency_key": "intake-1",
	})
	if again.Created || again.Task.ID != first.Task.ID {
		t.Fatalf("repeat key filed again: created=%v task=%d first=%d", again.Created, again.Task.ID, first.Task.ID)
	}
	recorded, found, err := st.GetTask(ctx, first.Task.ID)
	if err != nil || !found {
		t.Fatalf("read intake: found=%v err=%v", found, err)
	}
	if recorded.CreatedBy != "dots" {
		t.Fatalf("created_by=%q", recorded.CreatedBy)
	}
}

func TestDecisionAskReplayAndOperatorOnlyRefusal(t *testing.T) {
	st := newOperatorStore(t)
	ctx := context.Background()
	task := newOperatorTask(t, st, "decision ask fixture")
	session := writesSession(t, st)
	options := []map[string]any{{"key": "A", "label": "yes"}, {"key": "B", "label": "no"}}

	operatorOnly := callTool[mcpDecisionAskOut](t, session, "decision_ask", map[string]any{
		"task_id": task.ID, "idempotency_key": "ask-1", "question": "Merge it?", "options": options,
		"default_action": "hold", "human_only": true, "answer_policy": "operator_direct",
	})
	if operatorOnly.RequestID == "" || operatorOnly.Replayed {
		t.Fatalf("decision_ask=%+v", operatorOnly)
	}
	replay := callTool[mcpDecisionAskOut](t, session, "decision_ask", map[string]any{
		"task_id": task.ID, "idempotency_key": "ask-1", "question": "Merge it?", "options": options,
		"default_action": "hold", "human_only": true, "answer_policy": "operator_direct",
	})
	if !replay.Replayed || replay.RequestID != operatorOnly.RequestID {
		t.Fatalf("replay=%+v first=%+v", replay, operatorOnly)
	}

	// dots cannot answer an operator-only request without the operator's words;
	// the refusal names its code and keeps the refused attempt (hk 5132).
	text, isError := toolText(t, session, "decision_answer", map[string]any{
		"request_id": operatorOnly.RequestID, "option": "A",
	})
	if !isError || !strings.Contains(text, "operator_only_decision") {
		t.Fatalf("operator-only answer: isError=%v text=%q", isError, text)
	}
	attempts, err := st.ListDecisionAttempts(ctx, task.ID, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(attempts) != 1 || attempts[0].Result != "refused" || attempts[0].Channel != store.DecisionChannelDots {
		t.Fatalf("refused answer attempts=%+v", attempts)
	}
	if open, _, err := st.GetTask(ctx, task.ID); err != nil || open.Refs.DecisionRequest.Status != store.DecisionRequestOpen {
		t.Fatalf("request after the refusal=%+v err=%v", open.Refs.DecisionRequest, err)
	}

	// A request without the operator-only policy is answered as before. It goes
	// on another task: the operator-only request stays open on the first, and a
	// task holds one open request unless the new one supersedes it.
	project := "mcp-project"
	other, err := st.CreateTask(ctx, store.Task{
		Lane: "mcp-lane", Title: "decision ask answerable fixture", Kind: "implement", Project: &project, CreatedBy: "tester",
	})
	if err != nil {
		t.Fatal(err)
	}
	open := callTool[mcpDecisionAskOut](t, session, "decision_ask", map[string]any{
		"task_id": other.ID, "idempotency_key": "ask-2", "question": "Ship docs?", "options": options,
		"default_action": "hold",
	})
	answer := callTool[answerOut](t, session, "decision_answer", map[string]any{"request_id": open.RequestID, "option": "A"})
	if answer.Result != store.DecisionResultAnswered {
		t.Fatalf("answer=%+v", answer)
	}
}

// A lane change with no note is valid: the store supplies the event note.
func TestTaskUpdateLaneWithoutNote(t *testing.T) {
	st := newOperatorStore(t)
	ctx := context.Background()
	task := newOperatorTask(t, st, "task update lane fixture")
	project := "mcp-project"
	if _, err := st.CreateTask(ctx, store.Task{
		Lane: "mcp-other", Title: "lane target fixture", Kind: "implement", Project: &project, CreatedBy: "tester",
	}); err != nil {
		t.Fatal(err)
	}
	session := writesSession(t, st)
	before, found, err := st.GetTask(ctx, task.ID)
	if err != nil || !found {
		t.Fatalf("read task: found=%v err=%v", found, err)
	}
	out := callTool[mcpTaskUpdateOut](t, session, "task_update", map[string]any{
		"id": task.ID, "expected_updated_at": before.UpdatedAt.UTC().Format(time.RFC3339Nano),
		"idempotency_key": "lane-no-note", "lane": "mcp-other",
	})
	if len(out.Changed) != 1 || out.Changed[0] != "lane" {
		t.Fatalf("lane update=%+v", out)
	}
	after, _, err := st.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.Lane != "mcp-other" {
		t.Fatalf("lane=%q", after.Lane)
	}
}

// One call that changes priority and labels records an event for each change;
// the events do not collide on a shared source ref.
func TestTaskUpdateRecordsEveryFieldEvent(t *testing.T) {
	st := newOperatorStore(t)
	ctx := context.Background()
	task := newOperatorTask(t, st, "task update events fixture")
	session := writesSession(t, st)
	before, _, err := st.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	out := callTool[mcpTaskUpdateOut](t, session, "task_update", map[string]any{
		"id": task.ID, "expected_updated_at": before.UpdatedAt.UTC().Format(time.RFC3339Nano),
		"idempotency_key": "events-1", "priority": 2,
	})
	if len(out.Changed) != 1 {
		t.Fatalf("changed=%v", out.Changed)
	}
	after, _, err := st.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	var sawPriority bool
	for _, event := range after.Events {
		if event.Field == "priority" && event.By == "dots" {
			sawPriority = true
		}
	}
	if !sawPriority {
		t.Fatalf("priority event missing: events=%+v", after.Events)
	}
}

// An idempotency key carrying a NUL byte can never be stored in a text column.
// Every keyed write refuses it as invalid input that names the key, before it
// writes anything, rather than failing in the database with an encoding error.
func TestMCPWritesRefuseNULIdempotencyKey(t *testing.T) {
	st := newOperatorStore(t)
	ctx := context.Background()
	task := newOperatorTask(t, st, "nul key fixture")
	session := writesSession(t, st)
	const key = "nul\x00key"
	countTasks := func() int {
		t.Helper()
		tasks, err := st.ListTasks(ctx, "", "", "", nil, nil, 100)
		if err != nil {
			t.Fatal(err)
		}
		return len(tasks)
	}
	tasksBefore := countTasks()
	options := []map[string]any{{"key": "A", "label": "yes"}, {"key": "B", "label": "no"}}
	calls := []struct {
		tool string
		args map[string]any
	}{
		{"task_comment", map[string]any{"id": task.ID, "body": "nul key comment", "idempotency_key": key}},
		{"task_intake", map[string]any{"title": "nul key intake", "body": "filed with a nul key", "project": "mcp-project", "idempotency_key": key}},
		{"decision_ask", map[string]any{"task_id": task.ID, "idempotency_key": key, "question": "Merge it?", "options": options, "default_action": "hold"}},
		{"task_update", map[string]any{"id": task.ID, "expected_updated_at": task.UpdatedAt.UTC().Format(time.RFC3339Nano), "idempotency_key": key, "priority": 1}},
	}
	for _, call := range calls {
		text, isError := toolText(t, session, call.tool, call.args)
		if !isError || !strings.Contains(text, "idempotency_key") || strings.Contains(text, "SQLSTATE") {
			t.Errorf("%s with a NUL key: isError=%v text=%q", call.tool, isError, text)
		}
	}
	if got := countTasks(); got != tasksBefore {
		t.Errorf("tasks=%d after refused writes, want %d", got, tasksBefore)
	}
	comments, err := st.ListTaskComments(ctx, task.ID, 0, store.TaskCommentListMax)
	if err != nil {
		t.Fatal(err)
	}
	if len(comments) != 0 {
		t.Errorf("comments=%d after a refused task_comment", len(comments))
	}
	after, found, err := st.GetTask(ctx, task.ID)
	if err != nil || !found {
		t.Fatalf("read task: found=%v err=%v", found, err)
	}
	if !after.UpdatedAt.Equal(task.UpdatedAt) || after.Priority != task.Priority {
		t.Errorf("refused writes changed the task: before=%v/%d after=%v/%d", task.UpdatedAt, task.Priority, after.UpdatedAt, after.Priority)
	}
}

type mcpTaskOrderOut struct {
	Order     store.TaskOrder `json:"order"`
	Duplicate bool            `json:"duplicate"`
}

// TestTaskOrderMCP: an Access operator (dots) orders with the operator's
// words and the order is recorded as relayed, an unrelated bearer is refused,
// the operator bearer is the verified path, and a lane acknowledges.
func TestTaskOrderMCP(t *testing.T) {
	st := newOperatorStore(t)
	ctx := context.Background()
	task := newOperatorTask(t, st, "order over mcp")
	fixture := newAccessFixture(t)
	srv := httptest.NewServer(HTTPHandler(api.Service{Store: st}, api.Tokens{"lane-session": "lane-secret", "operator": "operator-secret"}, fixture.verifier, fixture.services))
	t.Cleanup(srv.Close)
	dots := connectMCP(t, srv.URL, map[string]string{"Cf-Access-Jwt-Assertion": fixture.token(t, jwt.MapClaims{"email": "operator@example.com"})})
	lane := connectMCP(t, srv.URL, map[string]string{"Authorization": "Bearer lane-secret"})
	bearerOperator := connectMCP(t, srv.URL, map[string]string{"Authorization": "Bearer operator-secret"})

	args := map[string]any{"task_id": task.ID, "words": "진행시켜", "idempotency_key": "mcp-order-1"}
	first := callTool[mcpTaskOrderOut](t, dots, "task_order", args)
	o := first.Order
	if first.Duplicate || o.Channel != store.TaskOrderChannelDots || o.Verified || o.Actor != "operator:operator@example.com" || o.Words != "진행시켜" || !o.Open {
		t.Fatalf("dots order: %+v", first)
	}
	if again := callTool[mcpTaskOrderOut](t, dots, "task_order", args); !again.Duplicate || again.Order.ID != o.ID {
		t.Fatalf("replay: %+v", again)
	}
	args["words"] = "다른 말"
	if text, isError := toolText(t, dots, "task_order", args); !isError || !strings.Contains(text, "order_key_conflict") {
		t.Fatalf("other words: isError=%v text=%q", isError, text)
	}
	// A lane's own token is no operator principal.
	if text, isError := toolText(t, lane, "task_order", map[string]any{"task_id": task.ID, "words": "go", "idempotency_key": "mcp-lane"}); !isError || !strings.Contains(text, "operator_required") {
		t.Fatalf("lane order: isError=%v text=%q", isError, text)
	}
	if orders, err := st.ListTaskOrders(ctx, task.ID, false); err != nil || len(orders) != 1 {
		t.Fatalf("orders after a refused caller: %+v err=%v", orders, err)
	}
	// The operator bearer is the verified path.
	other := newOperatorTask(t, st, "order by the operator bearer")
	bearer := callTool[mcpTaskOrderOut](t, bearerOperator, "task_order", map[string]any{"task_id": other.ID, "words": "go", "idempotency_key": "mcp-bearer"})
	if !bearer.Order.Verified || bearer.Order.Channel != store.TaskOrderChannelCLI {
		t.Fatalf("bearer order: %+v", bearer)
	}

	targeted := callTool[mcpTaskOrderOut](t, dots, "task_order", map[string]any{
		"task_id": other.ID, "words": "진행시켜", "idempotency_key": "targeted", "target_service": "duet",
	})
	if targeted.Order.TargetService == nil || *targeted.Order.TargetService != "duet" ||
		targeted.Order.Verified || targeted.Order.Channel != store.TaskOrderChannelDots {
		t.Fatalf("targeted dots order: %+v", targeted)
	}

	// task_get lists the open order; the lane acknowledges it and it closes.
	view := callTool[struct {
		OpenOrders []store.TaskOrder `json:"open_orders"`
	}](t, lane, "task_get", map[string]any{"id": task.ID})
	if len(view.OpenOrders) != 1 || view.OpenOrders[0].ID != o.ID || view.OpenOrders[0].WaitsOnLane == "" {
		t.Fatalf("task_get open_orders: %+v", view.OpenOrders)
	}
	acked := callTool[mcpTaskOrderOut](t, lane, "task_order_ack", map[string]any{"order_id": o.ID, "comment": "읽었음"})
	if acked.Order.AckedBy == nil || *acked.Order.AckedBy != "lane-session" || acked.Order.Open {
		t.Fatalf("ack: %+v", acked)
	}
	if text, isError := toolText(t, lane, "task_order_ack", map[string]any{"order_id": o.ID, "comment": ""}); !isError {
		t.Fatalf("ack without a comment: %q", text)
	}
	view = callTool[struct {
		OpenOrders []store.TaskOrder `json:"open_orders"`
	}](t, lane, "task_get", map[string]any{"id": task.ID})
	if len(view.OpenOrders) != 0 {
		t.Fatalf("open_orders after ack: %+v", view.OpenOrders)
	}
}

func TestServiceCommentAndIntakeNotes(t *testing.T) {
	bearer := t.Name()
	st, pool := newOperatorStoreWithPool(t)
	task := newOperatorTask(t, st, "service note fixture")
	fixture := newAccessFixtureForServices(t, "operator", map[string]string{testDuetAUD: store.MCPServiceDuet, testGeminiAUD: store.MCPServiceGemini})
	srv := httptest.NewServer(HTTPHandler(api.Service{Store: st}, api.Tokens{store.MCPServiceDots: bearer}, fixture.verifier, fixture.services))
	t.Cleanup(srv.Close)

	for _, tc := range []struct {
		author, aud, channel string
	}{
		{store.MCPServiceDots, testAccessAUD, ChannelChatGPT},
		{store.MCPServiceDuet, testDuetAUD, ChannelChatGPT},
		{store.MCPServiceGemini, testGeminiAUD, ChannelChatGPT},
		{store.MCPServiceDots, "", ChannelBearer},
	} {
		t.Run(tc.channel+"/"+tc.author, func(t *testing.T) {
			headers := map[string]string{}
			if tc.aud == "" {
				headers["Authorization"] = "Bearer " + bearer
			} else {
				headers["Cf-Access-Jwt-Assertion"] = fixture.token(t, jwt.MapClaims{"email": fixture.email, "aud": tc.aud})
			}
			session := connectMCP(t, srv.URL, headers)
			const body = "first line of the note"
			args := map[string]any{"id": task.ID, "body": body, "idempotency_key": "service-" + tc.channel + "-" + tc.author}
			first := callTool[commentOut](t, session, "task_comment", args)
			if first.Comment.Author != tc.author || first.Channel != tc.channel {
				t.Fatalf("comment=%+v channel=%q", first.Comment, first.Channel)
			}
			wantNote := ""
			if tc.aud != "" {
				wantNote = fmt.Sprintf(`[hk] %s note on hk %d "%s" (%s) comment #%d: %s | a %s opinion for the design session to sort, not an order | read: handoffkeep tasks comments %d --after-id %d`,
					tc.author, task.ID, task.Title, task.State, first.Comment.ID, body, tc.author, task.ID, first.Comment.ID-1)
			}
			checkNote := func() {
				t.Helper()
				var count int
				var note string
				if err := pool.QueryRowContext(t.Context(), `SELECT count(*), COALESCE(min(text), '') FROM notification_outbox WHERE kind=? AND event_id=?`,
					store.OutboxKindDotsNote, fmt.Sprintf("dots-comment-%d", first.Comment.ID)).Scan(&count, &note); err != nil {
					t.Fatal(err)
				}
				wantCount := 0
				if wantNote != "" {
					wantCount = 1
				}
				if count != wantCount || note != wantNote {
					t.Fatalf("notes=%d text=%q, want %d %q", count, note, wantCount, wantNote)
				}
			}
			checkNote()
			replay := callTool[commentOut](t, session, "task_comment", args)
			if replay.Comment.ID != first.Comment.ID {
				t.Fatalf("replay comment ID=%d, want %d", replay.Comment.ID, first.Comment.ID)
			}
			checkNote()

			intake := callTool[clientIntakeOut](t, session, "task_intake", map[string]any{
				"title": "service intake " + tc.channel + " " + tc.author, "project": *task.Project,
				"body":            "filed through MCP",
				"idempotency_key": "intake-" + tc.channel + "-" + tc.author,
			})
			if !intake.Created || intake.Author != tc.author || intake.Channel != tc.channel {
				t.Fatalf("intake=%+v", intake)
			}
			var count int
			var note string
			if err := pool.QueryRowContext(t.Context(), `SELECT count(*), COALESCE(min(text), '') FROM notification_outbox WHERE kind=? AND event_id=?`,
				store.OutboxKindDotsNote, fmt.Sprintf("dots-intake-%d", intake.Task.ID)).Scan(&count, &note); err != nil {
				t.Fatal(err)
			}
			if tc.aud == "" {
				if count != 0 {
					t.Fatalf("bearer intake notes=%d text=%q, want none", count, note)
				}
			} else if count != 1 || !strings.HasPrefix(note, fmt.Sprintf("[hk] %s filed intake hk %d ", tc.author, intake.Task.ID)) {
				t.Fatalf("service intake notes=%d text=%q, want one %s note", count, note, tc.author)
			}
		})
	}
}
