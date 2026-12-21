package mcp

import (
	"context"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/golang-jwt/jwt/v5"
	"github.com/mgh3326/handoffkeep/internal/api"
	"github.com/mgh3326/handoffkeep/internal/store"
	gmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

func discussionTurnTask(t *testing.T, st *store.Store, project, ref string, discussion bool) store.Task {
	t.Helper()
	lane := "ordinary"
	if discussion {
		lane = store.LaneDiscussion
	}
	task, _, err := st.IntakeServiceTask(context.Background(), store.MCPServiceDots, store.IntakeInput{
		Source: "chatgpt", SourceRef: ref, Title: "Discussion turn " + ref, Body: "Discussion turn fixture.",
		Project: &project, Kind: "implement", CreatedBy: "tester", Lane: lane, Discussion: discussion,
	})
	if err != nil {
		t.Fatal(err)
	}
	return task
}

func TestDiscussionTurnCreatesOneCommentAndInboxClearsPerService(t *testing.T) {
	st, pool := operatorStoreAndPool(t)
	ctx := context.Background()
	project := "discussion-turn-e2e"
	if _, err := st.AddTaskProject(ctx, project, "tester"); err != nil {
		t.Fatal(err)
	}
	task := discussionTurnTask(t, st, project, "discussion-turn-e2e", true)
	access := newAccessFixtureForServices(t, "operator@example.com", map[string]string{
		testDuetAUD: store.MCPServiceDuet, "muse-fixture": store.MCPServiceMuse, "pickle-fixture": store.MCPServicePickle,
	})
	srv := httptest.NewServer(HTTPHandler(api.Service{Store: st}, nil, access.verifier, access.services))
	t.Cleanup(srv.Close)
	connect := func(aud string) *gmcp.ClientSession {
		t.Helper()
		claims := jwt.MapClaims{"email": access.email}
		if aud != "" {
			claims["aud"] = aud
		}
		return connectMCP(t, srv.URL, map[string]string{"Cf-Access-Jwt-Assertion": access.token(t, claims)})
	}
	dots := connect("")
	duet := connect(testDuetAUD)
	muse := connect("muse-fixture")
	unlisted := connect("pickle-fixture")
	defer dots.Close()
	defer duet.Close()
	defer muse.Close()
	defer unlisted.Close()
	countBefore := func(query string, args ...any) int {
		t.Helper()
		var count int
		if err := pool.QueryRow(ctx, query, args...).Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	tasksBefore := countBefore(`SELECT count(*) FROM tasks WHERE project=$1`, project)
	requestsBefore := countBefore(`SELECT count(*) FROM tasks WHERE project=$1 AND source='dots' AND source_ref LIKE 'hk-%'`, project)
	issuesBefore := countBefore(`SELECT count(*) FROM yt_issue_intents`)
	ytWritesBefore := countBefore(`SELECT count(*) FROM yt_write_ops`)
	notesBefore := countBefore(`SELECT count(*) FROM notification_outbox WHERE event_id LIKE 'dots-comment-%'`)

	args := map[string]any{"task_id": task.ID, "round": 1, "participants": []string{"duet", "muse", "dots"}, "note": "Please review this turn."}
	first := callTool[discussionTurnOut](t, dots, "discussion_turn", args)
	if first.TaskID != task.ID || first.Round != 1 || first.CommentID < 1 {
		t.Fatalf("discussion_turn result=%+v", first)
	}
	comments, err := st.ListTaskComments(ctx, task.ID, 0, 10)
	if err != nil || len(comments) != 1 {
		t.Fatalf("comments=%+v err=%v, want exactly one", comments, err)
	}
	if want := "Discussion-Turn: round=1 participants=duet,muse,dots\nPlease review this turn."; comments[0].Body != want || comments[0].Author != store.MCPServiceDots {
		t.Fatalf("comment body=%q author=%q, want header and authenticated moderator", comments[0].Body, comments[0].Author)
	}
	if tasks := countBefore(`SELECT count(*) FROM tasks WHERE project=$1`, project); tasks != tasksBefore {
		t.Fatalf("task count changed from %d to %d", tasksBefore, tasks)
	}
	if requests := countBefore(`SELECT count(*) FROM tasks WHERE project=$1 AND source='dots' AND source_ref LIKE 'hk-%'`, project); requests != requestsBefore {
		t.Fatalf("request count changed from %d to %d", requestsBefore, requests)
	}
	if issues := countBefore(`SELECT count(*) FROM yt_issue_intents`); issues != issuesBefore {
		t.Fatalf("YouTrack issue intent count changed from %d to %d", issuesBefore, issues)
	}
	if writes := countBefore(`SELECT count(*) FROM yt_write_ops`); writes != ytWritesBefore {
		t.Fatalf("YouTrack write count changed from %d to %d", ytWritesBefore, writes)
	}
	if notes := countBefore(`SELECT count(*) FROM notification_outbox WHERE event_id LIKE 'dots-comment-%'`); notes != notesBefore {
		t.Fatalf("dots_note count changed from %d to %d", notesBefore, notes)
	}
	for name, session := range map[string]*gmcp.ClientSession{"duet": duet, "muse": muse, "dots": dots} {
		inbox := callTool[dotsInboxOut](t, session, "agent_inbox", map[string]any{})
		if len(inbox.DiscussionTurns) != 1 || inbox.DiscussionTurns[0].TaskID != task.ID || inbox.DiscussionTurns[0].Kind != "discussion_turn" || inbox.DiscussionTurns[0].Round != 1 || inbox.DiscussionTurns[0].Moderator != store.MCPServiceDots || inbox.DiscussionTurns[0].CommentID != first.CommentID {
			t.Fatalf("%s inbox discussion_turns=%+v", name, inbox.DiscussionTurns)
		}
	}
	if inbox := callTool[dotsInboxOut](t, unlisted, "agent_inbox", map[string]any{}); len(inbox.DiscussionTurns) != 0 {
		t.Fatalf("unnamed service inbox=%+v", inbox.DiscussionTurns)
	}
	callTool[clientCommentOut](t, duet, "task_comment", map[string]any{"id": task.ID, "body": "Discussion-Turn: round=3 participants=muse", "idempotency_key": "discussion-turn-duet-comment"})
	if inbox := callTool[dotsInboxOut](t, duet, "agent_inbox", map[string]any{}); len(inbox.DiscussionTurns) != 0 {
		t.Fatalf("duet turn remained after comment: %+v", inbox.DiscussionTurns)
	}
	for name, session := range map[string]*gmcp.ClientSession{"muse": muse, "dots": dots} {
		if inbox := callTool[dotsInboxOut](t, session, "agent_inbox", map[string]any{}); len(inbox.DiscussionTurns) != 1 {
			t.Fatalf("%s item cleared by another service's comment: %+v", name, inbox.DiscussionTurns)
		}
	}
	args["round"] = 2
	second := callTool[discussionTurnOut](t, dots, "discussion_turn", args)
	if second.CommentID <= first.CommentID {
		t.Fatalf("round 2 comment id=%d, previous=%d", second.CommentID, first.CommentID)
	}
	for name, session := range map[string]*gmcp.ClientSession{"duet": duet, "muse": muse, "dots": dots} {
		inbox := callTool[dotsInboxOut](t, session, "agent_inbox", map[string]any{})
		if len(inbox.DiscussionTurns) != 1 || inbox.DiscussionTurns[0].Round != 2 || inbox.DiscussionTurns[0].CommentID != second.CommentID {
			t.Fatalf("%s inbox did not replace round 1: %+v", name, inbox.DiscussionTurns)
		}
	}
	var commentsCount, notesCount, requestsCount, intentsCount int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM task_comments WHERE task_id=$1`, task.ID).Scan(&commentsCount); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM notification_outbox WHERE event_id LIKE $1`, "dots-comment-%").Scan(&notesCount); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM tasks WHERE project=$1 AND source='dots' AND source_ref LIKE 'hk-%'`, project).Scan(&requestsCount); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM yt_issue_intents WHERE task_id=$1`, task.ID).Scan(&intentsCount); err != nil {
		t.Fatal(err)
	}
	if commentsCount != 3 || notesCount != 0 || requestsCount != 0 || intentsCount != 0 {
		t.Fatalf("scope counts comments=%d dots_notes=%d requests=%d YouTrack_issue_intents=%d", commentsCount, notesCount, requestsCount, intentsCount)
	}
}

type discussionTurnOut struct {
	TaskID    int64 `json:"task_id"`
	Round     int   `json:"round"`
	CommentID int64 `json:"comment_id"`
}

func TestDiscussionTurnRefusesInvalidContext(t *testing.T) {
	st, pool := operatorStoreAndPool(t)
	project := "discussion-turn-refusals"
	if _, err := st.AddTaskProject(context.Background(), project, "tester"); err != nil {
		t.Fatal(err)
	}
	discussion := discussionTurnTask(t, st, project, "discussion-turn-refusal-discussion", true)
	ordinary := discussionTurnTask(t, st, project, "discussion-turn-refusal-ordinary", false)
	closed := discussionTurnTask(t, st, project, "discussion-turn-refusal-closed", true)
	if _, err := pool.Exec(context.Background(), `UPDATE tasks SET state='completed' WHERE id=$1`, closed.ID); err != nil {
		t.Fatal(err)
	}
	access := newAccessFixture(t)
	srv := httptest.NewServer(HTTPHandler(api.Service{Store: st}, nil, access.verifier, access.services))
	t.Cleanup(srv.Close)
	session := connectMCP(t, srv.URL, map[string]string{"Cf-Access-Jwt-Assertion": access.token(t, jwt.MapClaims{"email": access.email})})
	base := map[string]any{"task_id": discussion.ID, "round": 1, "participants": []string{"duet"}}
	cases := []struct {
		name string
		edit func(map[string]any)
	}{
		{"non-discussion", func(in map[string]any) { in["task_id"] = ordinary.ID }},
		{"closed-task", func(in map[string]any) { in["task_id"] = closed.ID }},
		{"round-zero", func(in map[string]any) { in["round"] = 0 }},
		{"round-four", func(in map[string]any) { in["round"] = 4 }},
		{"six-participants", func(in map[string]any) {
			in["participants"] = []string{"dots", "duet", "muse", "pickle", "gemini", "duet"}
		}},
		{"duplicate", func(in map[string]any) { in["participants"] = []string{"duet", "duet"} }},
		{"unknown-service", func(in map[string]any) { in["participants"] = []string{"unknown"} }},
		{"invalid-note", func(in map[string]any) { in["note"] = "bad\x00note" }},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			args := map[string]any{}
			for key, value := range base {
				args[key] = value
			}
			tc.edit(args)
			text, failed := toolText(t, session, "discussion_turn", args)
			if !failed || !strings.Contains(text, "invalid_context") {
				t.Fatalf("discussion_turn failed=%v text=%q, want invalid_context", failed, text)
			}
		})
	}
	comments, err := st.ListTaskComments(context.Background(), discussion.ID, 0, 10)
	if err != nil || len(comments) != 0 {
		t.Fatalf("refusals wrote comments=%+v err=%v", comments, err)
	}
}

func TestDiscussionTurnRefusesWhenYouTrackCommentCopyIsUnavailable(t *testing.T) {
	st, pool := operatorStoreAndPool(t)
	ctx := context.Background()
	project := "discussion-turn-youtrack-authority"
	if _, err := st.AddTaskProject(ctx, project, "tester"); err != nil {
		t.Fatal(err)
	}
	task := discussionTurnTask(t, st, project, "discussion-turn-youtrack-authority", true)
	st.SetYTCommentsMode(store.YTCommentsOn)
	if _, _, err := st.SetYTAuthority(ctx, []store.YTAuthorityKind{store.YTAuthorityComments}, store.YTAuthorityYouTrack, "operator", "discussion turn refusal test"); err != nil {
		t.Fatal(err)
	}
	access := newAccessFixture(t)
	srv := httptest.NewServer(HTTPHandler(api.Service{Store: st}, nil, access.verifier, access.services))
	t.Cleanup(srv.Close)
	session := connectMCP(t, srv.URL, map[string]string{"Cf-Access-Jwt-Assertion": access.token(t, jwt.MapClaims{"email": access.email})})

	var commentsBefore, auditBefore, ytWritesBefore, notesBefore int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM task_comments WHERE task_id=$1`, task.ID).Scan(&commentsBefore); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM mcp_write_audit WHERE task_id=$1 AND tool='discussion_turn'`, task.ID).Scan(&auditBefore); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM yt_write_ops`).Scan(&ytWritesBefore); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM notification_outbox WHERE event_id LIKE 'dots-comment-%'`).Scan(&notesBefore); err != nil {
		t.Fatal(err)
	}
	text, failed := toolText(t, session, "discussion_turn", map[string]any{
		"task_id": task.ID, "round": 1, "participants": []string{"duet"},
	})
	const reason = "discussion_turn is unavailable while YouTrack comment authority applies to this task (hk 9581)"
	if !failed || !strings.Contains(text, "invalid_context") || !strings.Contains(text, reason) {
		t.Fatalf("discussion_turn failed=%v text=%q, want invalid_context and store-authored reason", failed, text)
	}
	var commentsAfter, auditAfter, ytWritesAfter, notesAfter int
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM task_comments WHERE task_id=$1`, task.ID).Scan(&commentsAfter); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM mcp_write_audit WHERE task_id=$1 AND tool='discussion_turn'`, task.ID).Scan(&auditAfter); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM yt_write_ops`).Scan(&ytWritesAfter); err != nil {
		t.Fatal(err)
	}
	if err := pool.QueryRow(ctx, `SELECT count(*) FROM notification_outbox WHERE event_id LIKE 'dots-comment-%'`).Scan(&notesAfter); err != nil {
		t.Fatal(err)
	}
	if commentsAfter != commentsBefore || auditAfter != auditBefore || ytWritesAfter != ytWritesBefore || notesAfter != notesBefore {
		t.Fatalf("refusal wrote comment/audit/YouTrack/note counts: %d/%d/%d/%d -> %d/%d/%d/%d",
			commentsBefore, auditBefore, ytWritesBefore, notesBefore, commentsAfter, auditAfter, ytWritesAfter, notesAfter)
	}
}
