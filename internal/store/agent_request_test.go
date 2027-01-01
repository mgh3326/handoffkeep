package store

import (
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"
)

func agentRequestWrite(service, key string) MCPWrite {
	return MCPWrite{
		Tool: "agent_send", Actor: "operator:agentreq@example.com", Channel: "chatgpt",
		Author: service, Service: service, Key: key,
	}
}

func agentRequestInput(project, title, key string) DotsRequestInput {
	return DotsRequestInput{
		Title: title, Body: "Please handle this request.", Project: project,
		TargetService: MCPServiceDuet, IdempotencyKey: key,
	}
}

func TestAgentRequestRecordsSenderNoticeAndAudit(t *testing.T) {
	s := mysqlSchemaStore(t)
	ctx := t.Context()
	project, design := "agentreq-proj-a", "agentreq-design-a"
	dotsNoteProject(t, s, project, design)
	in := agentRequestInput(project, "Check the request", "agentreq-key-a")
	task, replayed, err := s.CreateAgentRequest(ctx, MCPServiceDots, in, agentRequestWrite(MCPServiceDots, in.IdempotencyKey))
	if err != nil {
		t.Fatal(err)
	}
	if replayed {
		t.Fatal("first request reported as replayed")
	}
	if task.Lane != LaneAgentRequests || task.ParentLane != design || task.Source != "dots" || !strings.HasPrefix(task.SourceRef, "hk-") {
		t.Fatalf("task = %+v", task)
	}
	if task.TargetService == nil || *task.TargetService != MCPServiceDuet {
		t.Fatalf("target_service = %+v, want duet", task.TargetService)
	}
	if task.CreatedBy != "agent:dots" || AgentSendService(task.CreatedBy) != MCPServiceDots {
		t.Fatalf("created_by = %q, want agent:dots", task.CreatedBy)
	}
	doc, found, err := s.GetDocument(ctx, task.BodyDoc)
	if err != nil || !found || doc.Body != in.Body {
		t.Fatalf("body document found=%v err=%v body=%q", found, err, doc.Body)
	}

	eventID := fmt.Sprintf("agent-send-%d", task.ID)
	var kind, lane, text string
	if err := s.db().QueryRow(ctx, `SELECT kind,target_lane,text FROM notification_outbox WHERE event_id=?`, eventID).Scan(&kind, &lane, &text); err != nil {
		t.Fatal(err)
	}
	wantText := fmt.Sprintf(`[hk] dots sent a request to duet: hk %d "Check the request" | duet starts it itself; the design session may look, not an order | read: handoffkeep tasks show %d`, task.ID, task.ID)
	if kind != "dots_note" || lane != design || text != wantText {
		t.Fatalf("outbox kind=%q lane=%q text=%q, want lane %q text %q", kind, lane, text, design, wantText)
	}

	var tool, author, actor, key string
	var auditTask int64
	if err := s.db().QueryRow(ctx, `SELECT tool,author,actor,task_id,idempotency_key FROM mcp_write_audit WHERE task_id=?`, task.ID).Scan(&tool, &author, &actor, &auditTask, &key); err != nil {
		t.Fatal(err)
	}
	if tool != "agent_send" || author != MCPServiceDots || actor != "operator:agentreq@example.com" || auditTask != task.ID || key != agentSendAuditKey(MCPServiceDots, in.IdempotencyKey) {
		t.Fatalf("audit tool=%q author=%q actor=%q task=%d key=%q", tool, author, actor, auditTask, key)
	}

	targetInbox, err := s.DotsInbox(ctx, MCPServiceDuet, 0, 20)
	if err != nil || len(targetInbox) != 1 || targetInbox[0].ID != task.ID {
		t.Fatalf("target inbox = %+v err=%v, want only task %d", targetInbox, err, task.ID)
	}
	senderInbox, err := s.DotsInbox(ctx, MCPServiceDots, 0, 20)
	if err != nil || len(senderInbox) != 0 {
		t.Fatalf("sender inbox = %+v err=%v, want empty", senderInbox, err)
	}
}

func TestAgentRequestWithoutDesignLaneUsesOperatorDesk(t *testing.T) {
	s := mysqlSchemaStore(t)
	ctx := t.Context()
	project := "agentreq-proj-b"
	dotsNoteProject(t, s, project, "")
	in := agentRequestInput(project, "Project without design lane", "agentreq-key-b")
	task, replayed, err := s.CreateAgentRequest(ctx, MCPServiceDots, in, agentRequestWrite(MCPServiceDots, in.IdempotencyKey))
	if err != nil || replayed {
		t.Fatalf("replayed=%v err=%v", replayed, err)
	}
	if task.ParentLane != OperatorDeskLane || task.CreatedBy != "agent:dots" || AgentSendService(task.CreatedBy) != MCPServiceDots {
		t.Fatalf("parent_lane=%q created_by=%q, want operator-desk and agent:dots", task.ParentLane, task.CreatedBy)
	}
	var lane string
	if err := s.db().QueryRow(ctx, `SELECT target_lane FROM notification_outbox WHERE event_id=?`, fmt.Sprintf("agent-send-%d", task.ID)).Scan(&lane); err != nil {
		t.Fatal(err)
	}
	if lane != OperatorDeskLane {
		t.Fatalf("outbox lane=%q, want %q", lane, OperatorDeskLane)
	}
}

func TestAgentRequestReplayWritesNothing(t *testing.T) {
	s := mysqlSchemaStore(t)
	ctx := t.Context()
	project, design := "agentreq-proj-c", "agentreq-design-c"
	dotsNoteProject(t, s, project, design)
	in := agentRequestInput(project, "Replay this request", "agentreq-key-c")
	first, replayed, err := s.CreateAgentRequest(ctx, MCPServiceDots, in, agentRequestWrite(MCPServiceDots, in.IdempotencyKey))
	if err != nil || replayed {
		t.Fatalf("first replayed=%v err=%v", replayed, err)
	}
	if first.ParentLane != design || first.Lane != LaneAgentRequests || first.CreatedBy != "agent:dots" || AgentSendService(first.CreatedBy) != MCPServiceDots {
		t.Fatalf("first task = %+v", first)
	}
	count := func() (tasks, notes, audits int) {
		t.Helper()
		if err := s.db().QueryRow(ctx, `SELECT COUNT(*) FROM tasks WHERE project=?`, project).Scan(&tasks); err != nil {
			t.Fatal(err)
		}
		if err := s.db().QueryRow(ctx, `SELECT COUNT(*) FROM notification_outbox WHERE target_lane=?`, design).Scan(&notes); err != nil {
			t.Fatal(err)
		}
		if err := s.db().QueryRow(ctx, `SELECT COUNT(*) FROM mcp_write_audit WHERE actor=?`, "operator:agentreq@example.com").Scan(&audits); err != nil {
			t.Fatal(err)
		}
		return tasks, notes, audits
	}
	tasks, notes, audits := count()
	if tasks != 1 || notes != 1 || audits != 1 {
		t.Fatalf("after create tasks=%d notes=%d audits=%d, want 1 each", tasks, notes, audits)
	}
	again, replayed, err := s.CreateAgentRequest(ctx, MCPServiceDots, in, agentRequestWrite(MCPServiceDots, in.IdempotencyKey))
	if err != nil || !replayed || again.ID != first.ID {
		t.Fatalf("replay replayed=%v id=%d want %d err=%v", replayed, again.ID, first.ID, err)
	}
	if again.CreatedBy != "agent:dots" || AgentSendService(again.CreatedBy) != MCPServiceDots || again.ParentLane != design {
		t.Fatalf("replay task=%+v", again)
	}
	if tasks, notes, audits = count(); tasks != 1 || notes != 1 || audits != 1 {
		t.Fatalf("after replay tasks=%d notes=%d audits=%d, want 1 each", tasks, notes, audits)
	}

	// The cap is checked after the replay: with ten open requests the first
	// key still replays instead of answering agent_send_limit.
	for i := 1; i < agentSendOpenLimit; i++ {
		next := agentRequestInput(project, fmt.Sprintf("Open request %d", i), fmt.Sprintf("agentreq-key-c-%d", i))
		if _, replayed, err := s.CreateAgentRequest(ctx, MCPServiceDots, next, agentRequestWrite(MCPServiceDots, next.IdempotencyKey)); err != nil || replayed {
			t.Fatalf("open request %d replayed=%v err=%v", i, replayed, err)
		}
	}
	if again, replayed, err := s.CreateAgentRequest(ctx, MCPServiceDots, in, agentRequestWrite(MCPServiceDots, in.IdempotencyKey)); err != nil || !replayed || again.ID != first.ID {
		t.Fatalf("replay at the cap replayed=%v id=%d want %d err=%v", replayed, again.ID, first.ID, err)
	}
	if _, _, err := s.CreateAgentRequest(ctx, MCPServiceDots,
		agentRequestInput(project, "Eleventh open request", "agentreq-key-c-10"),
		agentRequestWrite(MCPServiceDots, "agentreq-key-c-10")); !errors.Is(err, ErrDotsRequestInvalid) || !strings.HasPrefix(err.Error(), ErrDotsRequestInvalid.Error()+": agent_send_limit:") {
		t.Fatalf("eleventh request err=%v, want agent_send_limit", err)
	}
}

func TestAgentRequestChangedInputSameKeyRefused(t *testing.T) {
	s := mysqlSchemaStore(t)
	ctx := t.Context()
	project, design := "agentreq-proj-d", "agentreq-design-d"
	dotsNoteProject(t, s, project, design)
	in := agentRequestInput(project, "Original request", "agentreq-key-d")
	first, _, err := s.CreateAgentRequest(ctx, MCPServiceDots, in, agentRequestWrite(MCPServiceDots, in.IdempotencyKey))
	if err != nil {
		t.Fatal(err)
	}
	changed := in
	changed.Body = "A different body."
	_, _, err = s.CreateAgentRequest(ctx, MCPServiceDots, changed, agentRequestWrite(MCPServiceDots, changed.IdempotencyKey))
	if !errors.Is(err, ErrDotsRequestInvalid) || err.Error() != ErrDotsRequestInvalid.Error()+": idempotency key was already used with different input" {
		t.Fatalf("changed body err=%v", err)
	}
	retargeted := in
	retargeted.TargetService = MCPServiceMuse
	_, _, err = s.CreateAgentRequest(ctx, MCPServiceDots, retargeted, agentRequestWrite(MCPServiceDots, retargeted.IdempotencyKey))
	if !errors.Is(err, ErrDotsRequestInvalid) || err.Error() != ErrDotsRequestInvalid.Error()+": idempotency key was already used with different input" {
		t.Fatalf("changed target err=%v", err)
	}
	var tasks, notes, audits int
	if err := s.db().QueryRow(ctx, `SELECT COUNT(*) FROM tasks WHERE project=?`, project).Scan(&tasks); err != nil {
		t.Fatal(err)
	}
	if err := s.db().QueryRow(ctx, `SELECT COUNT(*) FROM notification_outbox WHERE target_lane=?`, design).Scan(&notes); err != nil {
		t.Fatal(err)
	}
	if err := s.db().QueryRow(ctx, `SELECT COUNT(*) FROM mcp_write_audit WHERE task_id=?`, first.ID).Scan(&audits); err != nil {
		t.Fatal(err)
	}
	if tasks != 1 || notes != 1 || audits != 1 {
		t.Fatalf("after refusals tasks=%d notes=%d audits=%d, want 1 each", tasks, notes, audits)
	}
}

func TestAgentRequestRefusalsWriteNothing(t *testing.T) {
	for _, tc := range []struct {
		name   string
		run    func(t *testing.T, s *Store) error
		prefix string
	}{
		{
			name: "service required",
			run: func(t *testing.T, s *Store) error {
				in := agentRequestInput("agentreq-proj-e", "No service", "agentreq-e-service")
				_, _, err := s.CreateAgentRequest(t.Context(), "", in, agentRequestWrite(MCPServiceDots, in.IdempotencyKey))
				return err
			},
			prefix: ErrServiceRequired.Error(),
		},
		{
			name: "self send",
			run: func(t *testing.T, s *Store) error {
				dotsNoteProject(t, s, "agentreq-proj-e", "agentreq-design-e")
				in := agentRequestInput("agentreq-proj-e", "Self send", "agentreq-e-self")
				in.TargetService = MCPServiceDots
				_, _, err := s.CreateAgentRequest(t.Context(), MCPServiceDots, in, agentRequestWrite(MCPServiceDots, in.IdempotencyKey))
				return err
			},
			prefix: ErrDotsRequestInvalid.Error() + ": agent_send_self:",
		},
		{
			name: "unknown project",
			run: func(t *testing.T, s *Store) error {
				in := agentRequestInput("agentreq-proj-missing", "Unknown project", "agentreq-e-unknown")
				_, _, err := s.CreateAgentRequest(t.Context(), MCPServiceDots, in, agentRequestWrite(MCPServiceDots, in.IdempotencyKey))
				return err
			},
			prefix: ErrDotsRequestInvalid.Error() + ": agent_send_unknown_project:",
		},
		{
			name: "invalid target",
			run: func(t *testing.T, s *Store) error {
				dotsNoteProject(t, s, "agentreq-proj-e", "agentreq-design-e")
				in := agentRequestInput("agentreq-proj-e", "Bad target", "agentreq-e-target")
				in.TargetService = "not-a-service"
				_, _, err := s.CreateAgentRequest(t.Context(), MCPServiceDots, in, agentRequestWrite(MCPServiceDots, in.IdempotencyKey))
				return err
			},
			prefix: ErrDotsRequestInvalid.Error() + ": invalid target service",
		},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s := mysqlSchemaStore(t)
			ctx := t.Context()
			err := tc.run(t, s)
			if err == nil || !strings.HasPrefix(err.Error(), tc.prefix) {
				t.Fatalf("err=%v, want prefix %q", err, tc.prefix)
			}
			var tasks, notes, audits int
			if err := s.db().QueryRow(ctx, `SELECT COUNT(*) FROM tasks WHERE source='dots' AND source_ref LIKE 'hk-%'`).Scan(&tasks); err != nil {
				t.Fatal(err)
			}
			if err := s.db().QueryRow(ctx, `SELECT COUNT(*) FROM notification_outbox`).Scan(&notes); err != nil {
				t.Fatal(err)
			}
			if err := s.db().QueryRow(ctx, `SELECT COUNT(*) FROM mcp_write_audit`).Scan(&audits); err != nil {
				t.Fatal(err)
			}
			if tasks != 0 || notes != 0 || audits != 0 {
				t.Fatalf("refusal wrote tasks=%d notes=%d audits=%d", tasks, notes, audits)
			}
		})
	}
}

func TestAgentRequestAuditKeyScopedToService(t *testing.T) {
	s := mysqlSchemaStore(t)
	ctx := t.Context()
	project, design := "agentreq-proj-audit", "agentreq-design-audit"
	dotsNoteProject(t, s, project, design)
	dotsIn := agentRequestInput(project, "Dots sends first", "agentreq-shared-key")
	dotsIn.TargetService = MCPServiceDuet
	first, _, err := s.CreateAgentRequest(ctx, MCPServiceDots, dotsIn, agentRequestWrite(MCPServiceDots, dotsIn.IdempotencyKey))
	if err != nil {
		t.Fatal(err)
	}
	duetIn := agentRequestInput(project, "Duet sends second", "agentreq-shared-key")
	duetIn.TargetService = MCPServiceDots
	second, _, err := s.CreateAgentRequest(ctx, MCPServiceDuet, duetIn, agentRequestWrite(MCPServiceDuet, duetIn.IdempotencyKey))
	if err != nil {
		t.Fatal(err)
	}
	if first.ID == second.ID {
		t.Fatalf("same raw key on two services returned one task %d", first.ID)
	}
	rows, err := s.db().Query(ctx, `SELECT author,idempotency_key,task_id FROM mcp_write_audit WHERE actor=? ORDER BY id`, "operator:agentreq@example.com")
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	type auditKeyRow struct {
		author, key string
		taskID      int64
	}
	var got []auditKeyRow
	for rows.Next() {
		var row auditKeyRow
		if err := rows.Scan(&row.author, &row.key, &row.taskID); err != nil {
			t.Fatal(err)
		}
		got = append(got, row)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(got) != 2 {
		t.Fatalf("audit rows = %+v, want 2", got)
	}
	wantDots, wantDuet := agentSendAuditKey(MCPServiceDots, "agentreq-shared-key"), agentSendAuditKey(MCPServiceDuet, "agentreq-shared-key")
	if got[0].author != MCPServiceDots || got[0].taskID != first.ID || got[0].key != wantDots ||
		got[1].author != MCPServiceDuet || got[1].taskID != second.ID || got[1].key != wantDuet || wantDots == wantDuet {
		t.Fatalf("audit rows = %+v, want dots key %q then duet key %q", got, wantDots, wantDuet)
	}
}

func TestAgentRequestReplayAfterOwnerLaneChange(t *testing.T) {
	s := mysqlSchemaStore(t)
	ctx := t.Context()
	project, oldLane, newLane := "agentreq-proj-lane", "agentreq-design-old", "agentreq-design-new"
	dotsNoteProject(t, s, project, oldLane)
	in := agentRequestInput(project, "Owner lane replay", "agentreq-lane-replay")
	first, replayed, err := s.CreateAgentRequest(ctx, MCPServiceDots, in, agentRequestWrite(MCPServiceDots, in.IdempotencyKey))
	if err != nil || replayed {
		t.Fatalf("first replayed=%v err=%v", replayed, err)
	}
	if _, err := s.SetProjectDesignLane(ctx, project, newLane, "tester", "owner lane changed"); err != nil {
		t.Fatal(err)
	}
	again, replayed, err := s.CreateAgentRequest(ctx, MCPServiceDots, in, agentRequestWrite(MCPServiceDots, in.IdempotencyKey))
	if err != nil || !replayed || again.ID != first.ID || again.ParentLane != oldLane {
		t.Fatalf("replay after owner lane change replayed=%v task=%+v want id %d parent %s err=%v", replayed, again, first.ID, oldLane, err)
	}
}

func TestAgentRequestReplayAfterProjectRemoved(t *testing.T) {
	s := mysqlSchemaStore(t)
	ctx := t.Context()
	project := "agentreq-proj-removed"
	dotsNoteProject(t, s, project, "")
	in := agentRequestInput(project, "Project removed replay", "agentreq-removed-replay")
	first, replayed, err := s.CreateAgentRequest(ctx, MCPServiceDots, in, agentRequestWrite(MCPServiceDots, in.IdempotencyKey))
	if err != nil || replayed {
		t.Fatalf("first replayed=%v err=%v", replayed, err)
	}
	mysqlSetupExec(t, s, `DELETE FROM task_projects WHERE name=?`, project)
	again, replayed, err := s.CreateAgentRequest(ctx, MCPServiceDots, in, agentRequestWrite(MCPServiceDots, in.IdempotencyKey))
	if err != nil || !replayed || again.ID != first.ID || again.CreatedBy != "agent:dots" {
		t.Fatalf("replay after project removal replayed=%v task=%+v want id %d err=%v", replayed, again, first.ID, err)
	}
}

// TestAgentRequestTransitionPreservesCreatorAndCap proves the blue-green fix
// for finding r4991574713: the sending service lives in tasks.created_by as
// agent:<service>, so the ordinary transition path (which rewrites refs) leaves
// created_by, the replayed requester_service and the cap count unchanged.
func TestAgentRequestTransitionPreservesCreatorAndCap(t *testing.T) {
	s := mysqlSchemaStore(t)
	ctx := t.Context()
	project, design := "agentreq-proj-transition", "agentreq-design-transition"
	dotsNoteProject(t, s, project, design)
	var first Task
	for i := range agentSendOpenLimit {
		in := agentRequestInput(project, fmt.Sprintf("Open request %d", i), fmt.Sprintf("agentreq-transition-%d", i))
		task, replayed, err := s.CreateAgentRequest(ctx, MCPServiceDots, in, agentRequestWrite(MCPServiceDots, in.IdempotencyKey))
		if err != nil || replayed {
			t.Fatalf("request %d replayed=%v err=%v", i, replayed, err)
		}
		if i == 0 {
			first = task
		}
	}
	countOpen := func() int {
		t.Helper()
		var count int
		if err := s.db().QueryRow(ctx,
			`SELECT COUNT(*) FROM tasks WHERE source='dots' AND source_ref LIKE 'hk-%' AND state NOT IN (`+settledStatesSQL+`) AND created_by=?`,
			"agent:dots").Scan(&count); err != nil {
			t.Fatal(err)
		}
		return count
	}
	before := countOpen()
	if before != agentSendOpenLimit {
		t.Fatalf("open cap count before transition = %d, want %d", before, agentSendOpenLimit)
	}
	// Ordinary transition path: writeTaskTx rewrites the task's refs JSON.
	// icebox stays counted as open for the cap, so the count must not move.
	if _, err := s.TransitionTask(ctx, first.ID, StateIcebox, "tester", "park for the transition test", nil, ""); err != nil {
		t.Fatal(err)
	}
	moved, found, err := s.GetTask(ctx, first.ID)
	if err != nil || !found || moved.State != StateIcebox {
		t.Fatalf("transitioned task found=%v state=%q err=%v", found, moved.State, err)
	}
	if moved.CreatedBy != "agent:dots" || AgentSendService(moved.CreatedBy) != MCPServiceDots || moved.ParentLane != design {
		t.Fatalf("after transition created_by=%q parent_lane=%q, want agent:dots and %q", moved.CreatedBy, moved.ParentLane, design)
	}
	var eventBy string
	if err := s.db().QueryRow(ctx,
		"SELECT `by` FROM task_events WHERE task_id=? AND kind='source_event' AND source='dots-request'", first.ID).Scan(&eventBy); err != nil {
		t.Fatal(err)
	}
	if eventBy != "agent:dots" {
		t.Fatalf("source_event by=%q, want agent:dots", eventBy)
	}
	if after := countOpen(); after != before {
		t.Fatalf("open cap count after transition = %d, want %d", after, before)
	}
	replayIn := agentRequestInput(project, "Open request 0", "agentreq-transition-0")
	again, replayed, err := s.CreateAgentRequest(ctx, MCPServiceDots, replayIn, agentRequestWrite(MCPServiceDots, replayIn.IdempotencyKey))
	if err != nil || !replayed || again.ID != first.ID || AgentSendService(again.CreatedBy) != MCPServiceDots {
		t.Fatalf("replay after transition replayed=%v task=%+v want id %d requester_service dots err=%v", replayed, again, first.ID, err)
	}
	eleventh := agentRequestInput(project, "After transition eleventh", "agentreq-transition-10")
	if _, _, err := s.CreateAgentRequest(ctx, MCPServiceDots, eleventh, agentRequestWrite(MCPServiceDots, eleventh.IdempotencyKey)); !errors.Is(err, ErrDotsRequestInvalid) || !strings.HasPrefix(err.Error(), ErrDotsRequestInvalid.Error()+": agent_send_limit:") {
		t.Fatalf("eleventh request after transition err=%v, want agent_send_limit", err)
	}
}

func TestAgentRequestSettledDoesNotCountTowardCap(t *testing.T) {
	s := mysqlSchemaStore(t)
	ctx := t.Context()
	project, design := "agentreq-proj-f", "agentreq-design-f"
	dotsNoteProject(t, s, project, design)
	var first Task
	for i := range agentSendOpenLimit {
		in := agentRequestInput(project, fmt.Sprintf("Open request %d", i), fmt.Sprintf("agentreq-key-f-%d", i))
		task, replayed, err := s.CreateAgentRequest(ctx, MCPServiceDots, in, agentRequestWrite(MCPServiceDots, in.IdempotencyKey))
		if err != nil || replayed {
			t.Fatalf("open request %d replayed=%v err=%v", i, replayed, err)
		}
		if i == 0 {
			first = task
		}
	}
	if _, err := s.TransitionTask(ctx, first.ID, StateDropped, "tester", "settled for the cap test", nil, ""); err != nil {
		t.Fatal(err)
	}
	settled, found, err := s.GetTask(ctx, first.ID)
	if err != nil || !found || settled.State != StateDropped || settled.CreatedBy != "agent:dots" {
		t.Fatalf("settled task found=%v err=%v task=%+v", found, err, settled)
	}
	next := agentRequestInput(project, "After one settled", "agentreq-key-f-10")
	task, replayed, err := s.CreateAgentRequest(ctx, MCPServiceDots, next, agentRequestWrite(MCPServiceDots, next.IdempotencyKey))
	if err != nil || replayed || task.ID == 0 {
		t.Fatalf("request after settle replayed=%v task=%+v err=%v", replayed, task, err)
	}
}

// agentRequestStart starts task as service through the ordinary START reply.
func agentRequestStart(t *testing.T, s *Store, service string, taskID int64, key string) {
	t.Helper()
	current, found, err := s.GetTask(t.Context(), taskID)
	if err != nil || !found {
		t.Fatalf("task %d for START found=%v err=%v", taskID, found, err)
	}
	revision := current.UpdatedAt
	if _, err := s.ReplyDots(t.Context(), "operator:agentreq@example.com", "chatgpt", service, DotsReplyInput{
		TaskID: taskID, Kind: "START", Body: "Starting", IdempotencyKey: key, ExpectedUpdatedAt: &revision,
	}); err != nil {
		t.Fatalf("START task %d as %s: %v", taskID, service, err)
	}
}

// TestAgentRequestHopLimit proves a service holding a started open request
// another agent sent it cannot send one of its own until that request settles;
// an unstarted incoming request does not block it.
func TestAgentRequestHopLimit(t *testing.T) {
	s := mysqlSchemaStore(t)
	ctx := t.Context()
	project, design := "agentreq-hop-proj", "agentreq-hop-design"
	dotsNoteProject(t, s, project, design)

	incomingIn := agentRequestInput(project, "Incoming to duet", "agentreq-hop-in")
	incoming, replayed, err := s.CreateAgentRequest(ctx, MCPServiceDots, incomingIn, agentRequestWrite(MCPServiceDots, incomingIn.IdempotencyKey))
	if err != nil || replayed {
		t.Fatalf("incoming replayed=%v err=%v", replayed, err)
	}

	duetIn := agentRequestInput(project, "Duet before start", "agentreq-hop-duet-first")
	duetIn.TargetService = MCPServiceDots
	first, replayed, err := s.CreateAgentRequest(ctx, MCPServiceDuet, duetIn, agentRequestWrite(MCPServiceDuet, duetIn.IdempotencyKey))
	if err != nil || replayed {
		t.Fatalf("duet send before START replayed=%v err=%v", replayed, err)
	}

	agentRequestStart(t, s, MCPServiceDuet, incoming.ID, "agentreq-hop-start")

	blockedIn := agentRequestInput(project, "Duet while started", "agentreq-hop-duet-blocked")
	blockedIn.TargetService = MCPServiceDots
	if _, _, err := s.CreateAgentRequest(ctx, MCPServiceDuet, blockedIn, agentRequestWrite(MCPServiceDuet, blockedIn.IdempotencyKey)); !errors.Is(err, ErrDotsRequestInvalid) || !strings.HasPrefix(err.Error(), ErrDotsRequestInvalid.Error()+": agent_send_hop_limit:") {
		t.Fatalf("duet send while incoming is started err=%v, want agent_send_hop_limit", err)
	}
	var tasks int
	if err := s.db().QueryRow(ctx, `SELECT COUNT(*) FROM tasks WHERE project=?`, project).Scan(&tasks); err != nil {
		t.Fatal(err)
	}
	if tasks != 2 {
		t.Fatalf("tasks after hop refusal = %d, want 2 (incoming and duet's first send)", tasks)
	}

	if _, err := s.TransitionTask(ctx, incoming.ID, StateDropped, "tester", "settled for hop test", nil, ""); err != nil {
		t.Fatal(err)
	}
	afterIn := agentRequestInput(project, "Duet after settle", "agentreq-hop-duet-after")
	afterIn.TargetService = MCPServiceDots
	after, replayed, err := s.CreateAgentRequest(ctx, MCPServiceDuet, afterIn, agentRequestWrite(MCPServiceDuet, afterIn.IdempotencyKey))
	if err != nil || replayed || after.ID == 0 || after.CreatedBy != "agent:duet" {
		t.Fatalf("duet send after settle replayed=%v task=%+v err=%v", replayed, after, err)
	}
	if after.ID == first.ID {
		t.Fatalf("send after settle returned first task %d", first.ID)
	}
}

// TestAgentRequestHopLimitSessionDoesNotBlock proves a started open request a
// session filed does not block the target service from sending.
func TestAgentRequestHopLimitSessionDoesNotBlock(t *testing.T) {
	s := mysqlSchemaStore(t)
	ctx := t.Context()
	project, design := "agentreq-hopsess-proj", "agentreq-hopsess-design"
	dotsNoteProject(t, s, project, design)

	sessionIn := DotsRequestInput{
		Title: "Session request to duet", Body: "Please handle this request.", Project: project,
		RequesterLane: design, TargetService: MCPServiceDuet, IdempotencyKey: "agentreq-hopsess-in",
	}
	sessionTask, err := s.CreateDotsRequest(ctx, "operator:agentreq-session@example.com", sessionIn)
	if err != nil {
		t.Fatal(err)
	}
	if sessionTask.CreatedBy != "operator:agentreq-session@example.com" || sessionTask.TargetService == nil || *sessionTask.TargetService != MCPServiceDuet {
		t.Fatalf("session task = %+v", sessionTask)
	}
	agentRequestStart(t, s, MCPServiceDuet, sessionTask.ID, "agentreq-hopsess-start")

	duetIn := agentRequestInput(project, "Duet after session start", "agentreq-hopsess-duet")
	duetIn.TargetService = MCPServiceDots
	task, replayed, err := s.CreateAgentRequest(ctx, MCPServiceDuet, duetIn, agentRequestWrite(MCPServiceDuet, duetIn.IdempotencyKey))
	if err != nil || replayed || task.ID == 0 || task.CreatedBy != "agent:duet" {
		t.Fatalf("duet send after started session request replayed=%v task=%+v err=%v", replayed, task, err)
	}
}

// agentRequestRateLimitOtherService runs muse up to the rate limit in project:
// the 21st send is refused, and a send after the window succeeds.
func agentRequestRateLimitOtherService(t *testing.T, s *Store, project string) {
	t.Helper()
	ctx := t.Context()
	send := func(title, key string) (Task, bool, error) {
		in := agentRequestInput(project, title, key)
		in.TargetService = MCPServicePickle
		return s.CreateAgentRequest(ctx, MCPServiceMuse, in, agentRequestWrite(MCPServiceMuse, in.IdempotencyKey))
	}
	for i := range agentSendRateLimit {
		task, replayed, err := send(fmt.Sprintf("Muse rate request %d", i), fmt.Sprintf("agentreq-muse-rate-%d", i))
		if err != nil || replayed {
			t.Fatalf("muse rate request %d replayed=%v err=%v", i, replayed, err)
		}
		if _, err := s.TransitionTask(ctx, task.ID, StateDropped, "tester", "settled for muse rate test", nil, ""); err != nil {
			t.Fatalf("settle muse rate request %d: %v", i, err)
		}
	}
	if _, _, err := send("Muse rate request 20", "agentreq-muse-rate-20"); !errors.Is(err, ErrDotsRequestInvalid) || !strings.HasPrefix(err.Error(), ErrDotsRequestInvalid.Error()+": agent_send_rate_limit:") {
		t.Fatalf("muse 21st send err=%v, want agent_send_rate_limit", err)
	}
	mysqlSetupExec(t, s, `UPDATE tasks SET created_at=? WHERE created_by=?`,
		time.Now().UTC().Add(-(agentSendRateWindow + time.Hour)), agentSendCreator(MCPServiceMuse))
	if task, replayed, err := send("Muse rate request after window", "agentreq-muse-rate-after"); err != nil || replayed || task.ID == 0 {
		t.Fatalf("muse send after window replayed=%v task=%+v err=%v", replayed, task, err)
	}
}

// TestAgentRequestRateLimit proves the 21st send in a rolling 24 hours is
// refused, a replay of an earlier key still returns the first task at the
// limit, and a send after the window succeeds.
func TestAgentRequestRateLimit(t *testing.T) {
	s := mysqlSchemaStore(t)
	ctx := t.Context()
	project, design := "agentreq-rate-proj", "agentreq-rate-design"
	dotsNoteProject(t, s, project, design)
	// Another service's send does not count toward dots's limit, and that
	// service is limited and released by the window as dots is.
	otherProject := "agentreq-rate-other-proj"
	dotsNoteProject(t, s, otherProject, "agentreq-rate-other-design")
	agentRequestRateLimitOtherService(t, s, otherProject)

	var first Task
	var firstInput DotsRequestInput
	for i := range agentSendRateLimit {
		in := agentRequestInput(project, fmt.Sprintf("Rate request %d", i), fmt.Sprintf("agentreq-rate-%d", i))
		task, replayed, err := s.CreateAgentRequest(ctx, MCPServiceDots, in, agentRequestWrite(MCPServiceDots, in.IdempotencyKey))
		if err != nil || replayed {
			t.Fatalf("rate request %d replayed=%v err=%v", i, replayed, err)
		}
		if i == 0 {
			first, firstInput = task, in
		}
		// Settle each request so the open-request cap never triggers.
		if _, err := s.TransitionTask(ctx, task.ID, StateDropped, "tester", "settled for rate test", nil, ""); err != nil {
			t.Fatalf("settle rate request %d: %v", i, err)
		}
	}

	blockedIn := agentRequestInput(project, "Rate request 20", "agentreq-rate-20")
	if _, _, err := s.CreateAgentRequest(ctx, MCPServiceDots, blockedIn, agentRequestWrite(MCPServiceDots, blockedIn.IdempotencyKey)); !errors.Is(err, ErrDotsRequestInvalid) || !strings.HasPrefix(err.Error(), ErrDotsRequestInvalid.Error()+": agent_send_rate_limit:") {
		t.Fatalf("21st send err=%v, want agent_send_rate_limit", err)
	}
	var tasks, audits int
	if err := s.db().QueryRow(ctx, `SELECT COUNT(*) FROM tasks WHERE project=?`, project).Scan(&tasks); err != nil {
		t.Fatal(err)
	}
	if err := s.db().QueryRow(ctx, `SELECT COUNT(*) FROM mcp_write_audit WHERE author=?`, MCPServiceDots).Scan(&audits); err != nil {
		t.Fatal(err)
	}
	if tasks != agentSendRateLimit || audits != agentSendRateLimit {
		t.Fatalf("after refused 21st send tasks=%d audits=%d, want %d each", tasks, audits, agentSendRateLimit)
	}

	replayed, wasReplay, err := s.CreateAgentRequest(ctx, MCPServiceDots, firstInput, agentRequestWrite(MCPServiceDots, firstInput.IdempotencyKey))
	if err != nil || !wasReplay || replayed.ID != first.ID {
		t.Fatalf("replay at rate limit wasReplay=%v task=%+v want id %d err=%v", wasReplay, replayed, first.ID, err)
	}

	// Rows older than the rolling window no longer count.
	mysqlSetupExec(t, s, `UPDATE tasks SET created_at=? WHERE created_by=?`,
		time.Now().UTC().Add(-(agentSendRateWindow + time.Hour)), agentSendCreator(MCPServiceDots))
	afterIn := agentRequestInput(project, "Rate request after window", "agentreq-rate-after")
	after, wasReplay, err := s.CreateAgentRequest(ctx, MCPServiceDots, afterIn, agentRequestWrite(MCPServiceDots, afterIn.IdempotencyKey))
	if err != nil || wasReplay || after.ID == 0 {
		t.Fatalf("send after rate window wasReplay=%v task=%+v err=%v", wasReplay, after, err)
	}
}

// TestAgentRequestReplayAtLimits proves a replay is answered before the
// second-hop limit and returns the first task without writing anything.
func TestAgentRequestReplayAtLimits(t *testing.T) {
	s := mysqlSchemaStore(t)
	ctx := t.Context()
	project, design := "agentreq-replay-limits-proj", "agentreq-replay-limits-design"
	dotsNoteProject(t, s, project, design)

	incomingIn := agentRequestInput(project, "Hop incoming", "agentreq-replay-hop-in")
	incoming, replayed, err := s.CreateAgentRequest(ctx, MCPServiceDots, incomingIn, agentRequestWrite(MCPServiceDots, incomingIn.IdempotencyKey))
	if err != nil || replayed {
		t.Fatalf("incoming replayed=%v err=%v", replayed, err)
	}
	duetIn := agentRequestInput(project, "Duet first send", "agentreq-replay-hop-duet")
	duetIn.TargetService = MCPServiceDots
	first, replayed, err := s.CreateAgentRequest(ctx, MCPServiceDuet, duetIn, agentRequestWrite(MCPServiceDuet, duetIn.IdempotencyKey))
	if err != nil || replayed {
		t.Fatalf("duet first send replayed=%v err=%v", replayed, err)
	}
	agentRequestStart(t, s, MCPServiceDuet, incoming.ID, "agentreq-replay-hop-start")

	newIn := agentRequestInput(project, "Duet blocked", "agentreq-replay-hop-new")
	newIn.TargetService = MCPServiceDots
	if _, _, err := s.CreateAgentRequest(ctx, MCPServiceDuet, newIn, agentRequestWrite(MCPServiceDuet, newIn.IdempotencyKey)); !errors.Is(err, ErrDotsRequestInvalid) || !strings.HasPrefix(err.Error(), ErrDotsRequestInvalid.Error()+": agent_send_hop_limit:") {
		t.Fatalf("duet new send at hop limit err=%v, want agent_send_hop_limit", err)
	}
	again, wasReplay, err := s.CreateAgentRequest(ctx, MCPServiceDuet, duetIn, agentRequestWrite(MCPServiceDuet, duetIn.IdempotencyKey))
	if err != nil || !wasReplay || again.ID != first.ID {
		t.Fatalf("hop replay wasReplay=%v task=%+v want id %d err=%v", wasReplay, again, first.ID, err)
	}
	var tasks, audits int
	if err := s.db().QueryRow(ctx, `SELECT COUNT(*) FROM tasks WHERE project=?`, project).Scan(&tasks); err != nil {
		t.Fatal(err)
	}
	if err := s.db().QueryRow(ctx, `SELECT COUNT(*) FROM mcp_write_audit WHERE author IN (?,?)`, MCPServiceDots, MCPServiceDuet).Scan(&audits); err != nil {
		t.Fatal(err)
	}
	if tasks != 2 || audits != 2 {
		t.Fatalf("after hop replay tasks=%d audits=%d, want 2 each", tasks, audits)
	}
}

// TestAgentRequestReplayAtRateLimit proves a replay at the rate limit returns
// the first task and writes nothing.
func TestAgentRequestReplayAtRateLimit(t *testing.T) {
	s := mysqlSchemaStore(t)
	ctx := t.Context()
	project, design := "agentreq-replay-rate-proj", "agentreq-replay-rate-design"
	dotsNoteProject(t, s, project, design)

	var first Task
	var firstInput DotsRequestInput
	for i := range agentSendRateLimit {
		in := agentRequestInput(project, fmt.Sprintf("Replay rate request %d", i), fmt.Sprintf("agentreq-replay-rate-%d", i))
		task, replayed, err := s.CreateAgentRequest(ctx, MCPServiceDots, in, agentRequestWrite(MCPServiceDots, in.IdempotencyKey))
		if err != nil || replayed {
			t.Fatalf("rate request %d replayed=%v err=%v", i, replayed, err)
		}
		if i == 0 {
			first, firstInput = task, in
		}
		if _, err := s.TransitionTask(ctx, task.ID, StateDropped, "tester", "settled for replay rate test", nil, ""); err != nil {
			t.Fatalf("settle rate request %d: %v", i, err)
		}
	}
	blockedIn := agentRequestInput(project, "Replay rate request 20", "agentreq-replay-rate-20")
	if _, _, err := s.CreateAgentRequest(ctx, MCPServiceDots, blockedIn, agentRequestWrite(MCPServiceDots, blockedIn.IdempotencyKey)); !errors.Is(err, ErrDotsRequestInvalid) || !strings.HasPrefix(err.Error(), ErrDotsRequestInvalid.Error()+": agent_send_rate_limit:") {
		t.Fatalf("21st send err=%v, want agent_send_rate_limit", err)
	}
	again, wasReplay, err := s.CreateAgentRequest(ctx, MCPServiceDots, firstInput, agentRequestWrite(MCPServiceDots, firstInput.IdempotencyKey))
	if err != nil || !wasReplay || again.ID != first.ID {
		t.Fatalf("rate replay wasReplay=%v task=%+v want id %d err=%v", wasReplay, again, first.ID, err)
	}
	var tasks, audits int
	if err := s.db().QueryRow(ctx, `SELECT COUNT(*) FROM tasks WHERE project=?`, project).Scan(&tasks); err != nil {
		t.Fatal(err)
	}
	if err := s.db().QueryRow(ctx, `SELECT COUNT(*) FROM mcp_write_audit WHERE author=?`, MCPServiceDots).Scan(&audits); err != nil {
		t.Fatal(err)
	}
	if tasks != agentSendRateLimit || audits != agentSendRateLimit {
		t.Fatalf("after rate replay tasks=%d audits=%d, want %d each", tasks, audits, agentSendRateLimit)
	}
}
