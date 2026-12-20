package mcp

import (
	"bytes"
	"context"
	"log"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"

	"github.com/golang-jwt/jwt/v5"
	"github.com/jackc/pgx/v5/pgxpool"
	"github.com/mgh3326/handoffkeep/internal/api"
	"github.com/mgh3326/handoffkeep/internal/store"
	"github.com/mgh3326/handoffkeep/internal/testdb"
	gmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

// The label is the request's own self-report: its first User-Agent product
// token, trimmed, at most 64 bytes of [A-Za-z0-9._-].
func TestClientLabel(t *testing.T) {
	for _, tc := range []struct {
		name string
		ua   string
		want string
	}{
		{"product and version", "openai-mcp/1.0.0", "openai-mcp"},
		{"comment after a space", "Claude-User (claude.ai)", "Claude-User"},
		{"empty header", "", ""},
		{"empty product", "/1.0.0", ""},
		{"65-byte token", strings.Repeat("a", 65), ""},
		{"64-byte token", strings.Repeat("a", 64), strings.Repeat("a", 64)},
		{"semicolon", "foo;bar", ""},
		{"version after a slash", "curl/8.0;x", "curl"},
		{"non-ASCII product", "café/1.0", ""},
		{"github token", "ghp_" + strings.Repeat("a", 36), ""},
		{"underscore and dot", "my_client.v2/3", "my_client.v2"},
		{"only a space", " ", ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			request := httptest.NewRequest(http.MethodPost, "/mcp", nil)
			if tc.ua != "" {
				request.Header.Set("User-Agent", tc.ua)
			}
			if got := clientLabel(request); got != tc.want {
				t.Fatalf("clientLabel(%q)=%q want %q", tc.ua, got, tc.want)
			}
		})
	}
}

type clientCommentOut struct {
	Comment      store.TaskComment `json:"comment"`
	Actor        string            `json:"actor"`
	Channel      string            `json:"channel"`
	Author       string            `json:"author"`
	Client       string            `json:"client"`
	ClientSource string            `json:"client_source"`
}

type clientIntakeOut struct {
	Created bool `json:"created"`
	Task    struct {
		ID int64 `json:"id"`
	} `json:"task"`
	Actor   string `json:"actor"`
	Channel string `json:"channel"`
	Author  string `json:"author"`
	Client  string `json:"client"`
}

func operatorStoreAndPool(t *testing.T) (*store.Store, *pgxpool.Pool) {
	t.Helper()
	_, url := testdb.Schema(t, "mcp_client")
	st, err := store.Open(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	pool, err := pgxpool.New(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	return st, pool
}

type auditRow struct {
	Client  string
	Author  string
	Channel string
	TaskID  *int64
}

func auditRows(t *testing.T, pool *pgxpool.Pool, tool string) []auditRow {
	t.Helper()
	rows, err := pool.Query(context.Background(), `SELECT client, author, channel, task_id FROM mcp_write_audit WHERE tool=$1 ORDER BY id`, tool)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []auditRow
	for rows.Next() {
		var row auditRow
		if err := rows.Scan(&row.Client, &row.Author, &row.Channel, &row.TaskID); err != nil {
			t.Fatal(err)
		}
		out = append(out, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// Two clients report different User-Agents and get the same attribution: the
// label is recorded, and only the label differs. Nothing branches on it.
func TestTaskCommentRecordsSelfReportedClient(t *testing.T) {
	st, pool := operatorStoreAndPool(t)
	task := newOperatorTask(t, st, "client label comment fixture")
	fixture := newAccessFixture(t)
	srv := httptest.NewServer(HTTPHandler(api.Service{Store: st}, api.Tokens{"tester": "bearer-secret"}, fixture.verifier, fixture.services))
	t.Cleanup(srv.Close)
	assertion := fixture.token(t, jwt.MapClaims{"email": "operator@example.com"})
	claude := connectMCP(t, srv.URL, map[string]string{"Cf-Access-Jwt-Assertion": assertion, "User-Agent": "Claude-User"})
	openai := connectMCP(t, srv.URL, map[string]string{"Cf-Access-Jwt-Assertion": assertion, "User-Agent": "openai-mcp/1.0.0"})

	claudeOut := callTool[clientCommentOut](t, claude, "task_comment", map[string]any{"id": task.ID, "body": "same body", "idempotency_key": "client-claude"})
	openaiOut := callTool[clientCommentOut](t, openai, "task_comment", map[string]any{"id": task.ID, "body": "same body", "idempotency_key": "client-openai"})
	if claudeOut.Client != "Claude-User" || openaiOut.Client != "openai-mcp" {
		t.Fatalf("response labels claude=%q openai=%q", claudeOut.Client, openaiOut.Client)
	}
	for _, out := range []clientCommentOut{claudeOut, openaiOut} {
		if out.Author != "dots" || out.Channel != ChannelChatGPT || out.Actor != "operator:operator@example.com" {
			t.Fatalf("attribution=%+v", out)
		}
		if out.ClientSource != "self-reported user-agent, not authenticated" {
			t.Fatalf("client_source=%q", out.ClientSource)
		}
	}

	rows := auditRows(t, pool, "task_comment")
	if len(rows) != 2 {
		t.Fatalf("audit rows=%d want 2", len(rows))
	}
	if rows[0].Client != "Claude-User" || rows[1].Client != "openai-mcp" {
		t.Fatalf("stored labels=%q,%q", rows[0].Client, rows[1].Client)
	}
	for _, row := range rows {
		if row.Author != "dots" || row.Channel != "chatgpt" || row.TaskID == nil || *row.TaskID != task.ID {
			t.Fatalf("audit row=%+v", row)
		}
	}
}

// A dots intake carries the label in its audit row and its note, and a repeat
// intake adds neither a second row nor a second note.
func TestTaskIntakeRecordsClientAndNote(t *testing.T) {
	st, pool := operatorStoreAndPool(t)
	if _, err := st.AddTaskProject(context.Background(), "mcp-project", "tester"); err != nil {
		t.Fatal(err)
	}
	session := writesSessionWithUserAgent(t, st, "Claude-User")
	args := map[string]any{
		"title": "client label intake fixture", "body": "filed once", "project": "mcp-project",
		"idempotency_key": "client-intake",
	}
	first := callTool[clientIntakeOut](t, session, "task_intake", args)
	if !first.Created || first.Client != "Claude-User" || first.Author != "dots" || first.Channel != ChannelChatGPT {
		t.Fatalf("first intake=%+v", first)
	}
	again := callTool[clientIntakeOut](t, session, "task_intake", args)
	if again.Created || again.Task.ID != first.Task.ID {
		t.Fatalf("repeat intake=%+v first=%+v", again, first)
	}

	rows := auditRows(t, pool, "task_intake")
	if len(rows) != 1 || rows[0].Client != "Claude-User" || rows[0].TaskID == nil || *rows[0].TaskID != first.Task.ID {
		t.Fatalf("intake audit rows=%+v", rows)
	}
	var notes int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM notification_outbox WHERE event_id=$1`, "dots-intake-"+strconv.FormatInt(first.Task.ID, 10)).Scan(&notes); err != nil {
		t.Fatal(err)
	}
	if notes != 1 {
		t.Fatalf("intake notes=%d want 1", notes)
	}
	var text string
	if err := pool.QueryRow(context.Background(), `SELECT text FROM notification_outbox WHERE event_id=$1`, "dots-intake-"+strconv.FormatInt(first.Task.ID, 10)).Scan(&text); err != nil {
		t.Fatal(err)
	}
	if !strings.HasSuffix(text, " (client Claude-User, self-reported)") {
		t.Fatalf("note text=%q", text)
	}
}

func TestDiscussionIntakeAndCommentsSuppressOwnerLaneNotes(t *testing.T) {
	st, pool := operatorStoreAndPool(t)
	if _, err := st.AddTaskProject(context.Background(), "mcp-project", "tester"); err != nil {
		t.Fatal(err)
	}
	if _, err := st.SetProjectDesignLane(context.Background(), "mcp-project", "mcp-design", "tester", "discussion note test"); err != nil {
		t.Fatal(err)
	}
	fixture := newAccessFixtureForServices(t, "operator@example.com", map[string]string{testDuetAUD: store.MCPServiceDuet})
	srv := httptest.NewServer(HTTPHandler(api.Service{Store: st}, api.Tokens{"tester": "bearer-secret"}, fixture.verifier, fixture.services))
	t.Cleanup(srv.Close)
	assertion := fixture.token(t, jwt.MapClaims{"email": "operator@example.com", "aud": testDuetAUD})
	session := connectMCP(t, srv.URL, map[string]string{"Cf-Access-Jwt-Assertion": assertion})

	type intakeTaskOut struct {
		ID    int64  `json:"id"`
		Lane  string `json:"lane"`
		State string `json:"state"`
	}
	type intakeOut struct {
		Created bool          `json:"created"`
		Task    intakeTaskOut `json:"task"`
	}
	callIntake := func(key string, discussion any) intakeOut {
		t.Helper()
		args := map[string]any{"title": "Discussion fixture " + key, "body": "Keep this body as filed.", "project": "mcp-project", "idempotency_key": key}
		if discussion != nil {
			args["discussion"] = discussion
		}
		return callTool[intakeOut](t, session, "task_intake", args)
	}

	discussion := callIntake("discussion-intake", true)
	if !discussion.Created || discussion.Task.Lane != store.LaneDiscussion || discussion.Task.State != store.StateTriage {
		t.Fatalf("discussion intake=%+v", discussion)
	}
	stored, found, err := st.GetTask(context.Background(), discussion.Task.ID)
	if err != nil || !found || stored.Title != "Discussion fixture discussion-intake" || stored.BodyDoc == "" || stored.CreatedBy != store.MCPServiceDuet {
		t.Fatalf("discussion task=%+v found=%v err=%v", stored, found, err)
	}
	doc, found, err := st.GetDocument(context.Background(), stored.BodyDoc)
	if err != nil || !found || doc.Body != "Keep this body as filed." {
		t.Fatalf("discussion body doc=%+v found=%v err=%v", doc, found, err)
	}

	comment := callTool[clientCommentOut](t, session, "task_comment", map[string]any{
		"id": discussion.Task.ID, "body": "discussion comment", "idempotency_key": "discussion-comment",
	})
	if comment.Comment.Author != store.MCPServiceDuet {
		t.Fatalf("discussion comment author=%q want %q", comment.Comment.Author, store.MCPServiceDuet)
	}
	var discussionNotes int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM notification_outbox WHERE event_id IN ($1,$2)`,
		"dots-intake-"+strconv.FormatInt(discussion.Task.ID, 10), "dots-comment-"+strconv.FormatInt(comment.Comment.ID, 10)).Scan(&discussionNotes); err != nil {
		t.Fatal(err)
	}
	if discussionNotes != 0 {
		t.Fatalf("discussion notification rows=%d want 0", discussionNotes)
	}

	ordinary := callIntake("ordinary-intake", nil)
	ordinaryFalse := callIntake("ordinary-false-intake", false)
	if ordinary.Task.Lane == store.LaneDiscussion || ordinaryFalse.Task.Lane == store.LaneDiscussion {
		t.Fatalf("ordinary lanes = %q, %q", ordinary.Task.Lane, ordinaryFalse.Task.Lane)
	}
	for _, id := range []int64{ordinary.Task.ID, ordinaryFalse.Task.ID} {
		var count int
		if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM notification_outbox WHERE event_id=$1`, "dots-intake-"+strconv.FormatInt(id, 10)).Scan(&count); err != nil {
			t.Fatal(err)
		}
		if count != 1 {
			t.Fatalf("ordinary intake %d notes=%d want 1", id, count)
		}
	}

	ordinaryComment := callTool[clientCommentOut](t, session, "task_comment", map[string]any{
		"id": ordinary.Task.ID, "body": "ordinary comment", "idempotency_key": "ordinary-comment",
	})
	if ordinaryComment.Comment.Author != store.MCPServiceDuet {
		t.Fatalf("ordinary comment author=%q want %q", ordinaryComment.Comment.Author, store.MCPServiceDuet)
	}
	var ordinaryCommentNotes int
	if err := pool.QueryRow(context.Background(), `SELECT count(*) FROM notification_outbox WHERE event_id=$1 AND target_lane='mcp-design'`,
		"dots-comment-"+strconv.FormatInt(ordinaryComment.Comment.ID, 10)).Scan(&ordinaryCommentNotes); err != nil {
		t.Fatal(err)
	}
	if ordinaryCommentNotes != 1 {
		t.Fatalf("ordinary comment notes=%d want 1 to mcp-design", ordinaryCommentNotes)
	}
}

// The intake's audit row commits with the task: a key the audit table already
// holds for another task refuses the intake, and no task or note is left
// behind. On the previous head the task committed and the later audit insert
// was a no-op, so an unaudited task could land.
func TestTaskIntakeAuditCommitsWithTheTask(t *testing.T) {
	st, pool := operatorStoreAndPool(t)
	ctx := context.Background()
	if _, err := st.AddTaskProject(ctx, "mcp-project", "tester"); err != nil {
		t.Fatal(err)
	}
	const actor = "operator:operator@example.com"
	if _, err := pool.Exec(ctx, `INSERT INTO mcp_write_audit(tool,actor,channel,author,client,task_id,idempotency_key,result,at) VALUES('task_intake',$1,'chatgpt','dots','Claude-User',999,'conflict-intake','{}'::jsonb,now())`, actor); err != nil {
		t.Fatal(err)
	}
	session := writesSessionWithUserAgent(t, st, "openai-mcp")
	text, isError := toolText(t, session, "task_intake", map[string]any{
		"title": "audit conflict intake", "body": "must not file", "project": "mcp-project", "idempotency_key": "conflict-intake",
	})
	if !isError || !strings.Contains(text, "idempotency_key_reused") {
		t.Fatalf("conflicting intake: isError=%v text=%q", isError, text)
	}
	var tasks, notes int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM tasks WHERE source_ref=$1`, intakeSourceRef(actor, "conflict-intake")).Scan(&tasks); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM notification_outbox WHERE event_id LIKE 'dots-intake-%' AND text LIKE '%audit conflict intake%'`).Scan(&notes); err != nil {
		t.Fatal(err)
	}
	if tasks != 0 || notes != 0 {
		t.Fatalf("refused intake left tasks=%d notes=%d", tasks, notes)
	}
}

func writesSessionWithUserAgent(t *testing.T, st *store.Store, ua string) *gmcp.ClientSession {
	t.Helper()
	fixture := newAccessFixture(t)
	srv := httptest.NewServer(HTTPHandler(api.Service{Store: st}, api.Tokens{"tester": "bearer-secret"}, fixture.verifier, fixture.services))
	t.Cleanup(srv.Close)
	assertion := fixture.token(t, jwt.MapClaims{"email": "operator@example.com"})
	return connectMCP(t, srv.URL, map[string]string{"Cf-Access-Jwt-Assertion": assertion, "User-Agent": ua})
}

// The initialize request logs the clientInfo and the User-Agent label on the
// Access channel, and logs nothing for a bearer request.
func TestInitializeLogsClientInfoOnAccessOnly(t *testing.T) {
	fixture := newAccessFixture(t)
	var buf bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&buf)
	t.Cleanup(func() { log.SetOutput(previous) })
	handler := HTTPHandler(api.Service{}, api.Tokens{"tester": "bearer-secret"}, fixture.verifier, fixture.services)
	assertion := fixture.token(t, jwt.MapClaims{"email": "operator@example.com"})

	access := initialize(handler, func(r *http.Request) {
		r.Header.Set("Cf-Access-Jwt-Assertion", assertion)
		r.Header.Set("User-Agent", "Claude-User (claude.ai)")
	})
	if access.Code != http.StatusOK {
		t.Fatalf("access initialize status=%d body=%s", access.Code, access.Body.String())
	}
	if got := strings.Count(buf.String(), "mcp.client_initialize"); got != 1 {
		t.Fatalf("access initialize logged %d lines: %q", got, buf.String())
	}
	if want := `mcp.client_initialize client_name="test" client_version="1" ua_label="Claude-User"`; !strings.Contains(buf.String(), want) {
		t.Fatalf("log %q does not contain %q", buf.String(), want)
	}

	buf.Reset()
	bearer := initialize(handler, func(r *http.Request) {
		r.Header.Set("Authorization", "Bearer bearer-secret")
		r.Header.Set("User-Agent", "openai-mcp/1.0.0")
	})
	if bearer.Code != http.StatusOK {
		t.Fatalf("bearer initialize status=%d body=%s", bearer.Code, bearer.Body.String())
	}
	if strings.Contains(buf.String(), "mcp.client_initialize") {
		t.Fatalf("bearer initialize logged a client line: %q", buf.String())
	}
}
