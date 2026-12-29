package store

import (
	"fmt"
	"strings"
	"testing"
)

// dotsNoteMySQLStore, set by dots_note_mysql_test.go under -tags=mysql, opens
// a MySQL store for the MySQL leg of each dots-note test. Without the tag the
// leg does not exist, so CI's PostgreSQL shards never need a MySQL URL.
var dotsNoteMySQLStore func(t *testing.T) *Store

// forEachDotsNoteDialect runs one dots-note scenario on PostgreSQL and, when
// the build provides it, on MySQL. Each leg gets its own fresh store.
func forEachDotsNoteDialect(t *testing.T, fn func(t *testing.T, s *Store)) {
	t.Helper()
	t.Run("postgres", func(t *testing.T) { fn(t, schemaStore(t, "dotsnote")) })
	if dotsNoteMySQLStore != nil {
		t.Run("mysql", func(t *testing.T) { fn(t, dotsNoteMySQLStore(t)) })
	}
}

type dotsNoteRow struct {
	Kind, Lane, EventID, Text string
}

// dotsNoteRows reads every dots_note outbox row, in insertion order.
func dotsNoteRows(t *testing.T, s *Store) []dotsNoteRow {
	t.Helper()
	rows, err := s.db().Query(t.Context(), `SELECT kind,target_lane,event_id,text FROM notification_outbox WHERE kind='dots_note' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer rows.Close()
	var out []dotsNoteRow
	for rows.Next() {
		var r dotsNoteRow
		if err := rows.Scan(&r.Kind, &r.Lane, &r.EventID, &r.Text); err != nil {
			t.Fatal(err)
		}
		out = append(out, r)
	}
	if err := rows.Err(); err != nil {
		t.Fatal(err)
	}
	return out
}

// dotsNoteProject seeds a project; a non-empty designLane is its design lane,
// and an empty one leaves the project with no design lane.
func dotsNoteProject(t *testing.T, s *Store, project, designLane string) {
	t.Helper()
	ctx := t.Context()
	if _, err := s.AddTaskProject(ctx, project, "tester"); err != nil {
		t.Fatal(err)
	}
	if designLane != "" {
		if _, err := s.SetProjectDesignLane(ctx, project, designLane, "tester", "dots note test"); err != nil {
			t.Fatal(err)
		}
	}
}

// dotsNoteTask creates one backlog task in lane for project.
func dotsNoteTask(t *testing.T, s *Store, lane, project, title string) Task {
	t.Helper()
	p := project
	x, err := s.CreateTask(t.Context(), Task{Lane: lane, Title: title, Kind: "ops", Project: &p, Priority: 3, CreatedBy: "tester"})
	if err != nil {
		t.Fatal(err)
	}
	return x
}

// dotsNoteMCPComment writes one comment through the MCP path with an explicit service.
func dotsNoteMCPComment(t *testing.T, s *Store, taskID int64, author, service, key, body string) (TaskComment, bool) {
	t.Helper()
	out, replayed, err := s.CreateMCPTaskCommentProjected(t.Context(), taskID, body, MCPWrite{
		Tool: "task_comment", Actor: "chatgpt:tester", Channel: "chatgpt", Author: author, Service: service, Key: key,
	})
	if err != nil {
		t.Fatal(err)
	}
	return out.TaskComment, replayed
}

// dotsNoteIntake files one intake through the dots path.
func dotsNoteIntake(t *testing.T, s *Store, project, sourceRef, title string) (Task, bool) {
	t.Helper()
	p := project
	x, created, err := s.IntakeServiceTask(t.Context(), MCPServiceDots, IntakeInput{Source: "chatgpt", SourceRef: sourceRef, Title: title, Project: &p, CreatedBy: DotsLabel})
	if err != nil {
		t.Fatal(err)
	}
	return x, created
}

// TestDotsNoteOnDesignLaneTask: a dots comment on a task in the design lane
// queues one dots_note to that lane, with the exact text.
func TestDotsNoteOnDesignLaneTask(t *testing.T) {
	forEachDotsNoteDialect(t, func(t *testing.T, s *Store) {
		dotsNoteProject(t, s, "dn-proj", "dn-design")
		task := dotsNoteTask(t, s, "dn-design", "dn-proj", "design lane task")
		c, replayed := dotsNoteMCPComment(t, s, task.ID, DotsLabel, MCPServiceDots, "dn-design-1", "first line of the note\nsecond line")
		if replayed {
			t.Fatal("first comment reported as replayed")
		}
		rows := dotsNoteRows(t, s)
		if len(rows) != 1 {
			t.Fatalf("dots_note rows = %d, want 1: %+v", len(rows), rows)
		}
		got := rows[0]
		if got.Kind != "dots_note" || got.Lane != "dn-design" || got.EventID != fmt.Sprintf("dots-comment-%d", c.ID) {
			t.Fatalf("row = %+v", got)
		}
		want := fmt.Sprintf(`[hk] dots note on hk %d "design lane task" (%s) comment #%d: first line of the note | a dots opinion for the design session to sort, not an order | read: handoffkeep tasks comments %d --after-id %d`,
			task.ID, task.State, c.ID, task.ID, c.ID-1)
		if got.Text != want {
			t.Fatalf("text =\n%q\nwant\n%q", got.Text, want)
		}
	})
}

// TestDotsNoteOnWorkerClaimedTask: a task a worker in another lane has
// claimed still notes the project's design lane, and the text names the claim.
func TestDotsNoteOnWorkerClaimedTask(t *testing.T) {
	forEachDotsNoteDialect(t, func(t *testing.T, s *Store) {
		dotsNoteProject(t, s, "dn-proj", "dn-design")
		task := dotsNoteTask(t, s, "dn-worker-lane", "dn-proj", "claimed task")
		claimed, err := s.ClaimTask(t.Context(), task.ID, "dn-worker", "job-dn-claim", "")
		if err != nil {
			t.Fatal(err)
		}
		c, _ := dotsNoteMCPComment(t, s, task.ID, DotsLabel, MCPServiceDots, "dn-claimed-1", "a note on claimed work")
		rows := dotsNoteRows(t, s)
		if len(rows) != 1 || rows[0].Lane != "dn-design" {
			t.Fatalf("dots_note rows = %+v, want one to dn-design", rows)
		}
		want := fmt.Sprintf(`[hk] dots note on hk %d "claimed task" (%s, claimed by dn-worker) comment #%d: a note on claimed work | a dots opinion for the design session to sort, not an order | read: handoffkeep tasks comments %d --after-id %d`,
			task.ID, claimed.State, c.ID, task.ID, c.ID-1)
		if rows[0].Text != want {
			t.Fatalf("text =\n%q\nwant\n%q", rows[0].Text, want)
		}
	})
}

// TestDotsNoteOnIntakeInTriage: a dots intake lands in triage, and its note
// goes to the project's design lane, not to triage.
func TestDotsNoteOnIntakeInTriage(t *testing.T) {
	forEachDotsNoteDialect(t, func(t *testing.T, s *Store) {
		dotsNoteProject(t, s, "dn-proj", "dn-design")
		task, created := dotsNoteIntake(t, s, "dn-proj", "dn-intake-1", "dots intake title")
		if !created || task.Lane != IntakeLane {
			t.Fatalf("intake created=%v lane=%q, want created in %q", created, task.Lane, IntakeLane)
		}
		rows := dotsNoteRows(t, s)
		if len(rows) != 1 {
			t.Fatalf("dots_note rows = %d, want 1: %+v", len(rows), rows)
		}
		if rows[0].Lane != "dn-design" || rows[0].Lane == IntakeLane {
			t.Fatalf("note lane = %q, want dn-design", rows[0].Lane)
		}
		if rows[0].EventID != fmt.Sprintf("dots-intake-%d", task.ID) {
			t.Fatalf("event id = %q", rows[0].EventID)
		}
		want := fmt.Sprintf(`[hk] dots filed intake hk %d "dots intake title" (%s) | a dots proposal for the design session to sort, not an order | read: handoffkeep tasks show %d`,
			task.ID, task.State, task.ID)
		if rows[0].Text != want {
			t.Fatalf("text =\n%q\nwant\n%q", rows[0].Text, want)
		}
	})
}

// TestDotsNoteOnDotsLaneTask: a dots comment on a task in lane dots queues one
// note like any other task. Only a discussion task is quiet.
func TestDotsNoteOnDotsLaneTask(t *testing.T) {
	forEachDotsNoteDialect(t, func(t *testing.T, s *Store) {
		dotsNoteProject(t, s, "dn-proj", "dn-design")
		x, created, err := s.IntakeTask(t.Context(), IntakeInput{Source: "dots", SourceRef: "dn-dots-lane", Title: "dots lane request", Lane: "dots", Project: strPtr("dn-proj"), CreatedBy: "caller"})
		if err != nil || !created {
			t.Fatalf("dots lane task created=%v err=%v", created, err)
		}
		c, _ := dotsNoteMCPComment(t, s, x.ID, DotsLabel, MCPServiceDots, "dn-dots-lane-1", "a comment in the dots lane")
		rows := dotsNoteRows(t, s)
		if len(rows) != 1 || rows[0].Lane != "dn-design" || rows[0].EventID != fmt.Sprintf("dots-comment-%d", c.ID) {
			t.Fatalf("dots_note rows = %+v, want one to dn-design for comment %d", rows, c.ID)
		}
	})
}

// TestDotsNoteOnEachServiceRequest: a comment by each of the five services on
// its own request queues exactly one note to the project's design lane, and
// the text names that service.
func TestDotsNoteOnEachServiceRequest(t *testing.T) {
	forEachDotsNoteDialect(t, func(t *testing.T, s *Store) {
		dotsNoteProject(t, s, "dn-req-proj", "dn-req-design")
		for _, service := range MCPServices() {
			request, err := s.CreateDotsRequest(t.Context(), "caller", DotsRequestInput{
				Title: "request for " + service, Body: "Please look at this.", RequesterLane: "caller",
				Project: "dn-req-proj", TargetService: service, IdempotencyKey: "dn-req-" + service,
			})
			if err != nil {
				t.Fatal(err)
			}
			before := len(dotsNoteRows(t, s))
			c, _ := dotsNoteMCPComment(t, s, request.ID, service, service, "dn-req-comment-"+service, "a comment on my own request")
			rows := dotsNoteRows(t, s)
			if len(rows) != before+1 {
				t.Fatalf("%s comment on its request: dots_note rows %d -> %d, want one more: %+v", service, before, len(rows), rows)
			}
			got := rows[len(rows)-1]
			wantPrefix := fmt.Sprintf("[hk] %s note on hk %d ", service, request.ID)
			if got.Lane != "dn-req-design" || got.EventID != fmt.Sprintf("dots-comment-%d", c.ID) || !strings.HasPrefix(got.Text, wantPrefix) {
				t.Fatalf("%s note = %+v, want lane dn-req-design and text starting %q", service, got, wantPrefix)
			}
		}
	})
}

// TestDotsNoteNoneForDiscussionTask: a comment by each of the five services on
// a discussion task queues nothing.
func TestDotsNoteNoneForDiscussionTask(t *testing.T) {
	forEachDotsNoteDialect(t, func(t *testing.T, s *Store) {
		dotsNoteProject(t, s, "dn-disc-proj", "dn-disc-design")
		x, created, err := s.IntakeTask(t.Context(), IntakeInput{Source: "chatgpt", SourceRef: "dn-discussion", Title: "discussion task", Lane: LaneDiscussion, Discussion: true, Project: strPtr("dn-disc-proj"), CreatedBy: "caller"})
		if err != nil || !created || x.Lane != LaneDiscussion {
			t.Fatalf("discussion task lane=%q created=%v err=%v", x.Lane, created, err)
		}
		for _, service := range MCPServices() {
			dotsNoteMCPComment(t, s, x.ID, service, service, "dn-disc-comment-"+service, "a comment on discussion")
		}
		if rows := dotsNoteRows(t, s); len(rows) != 0 {
			t.Fatalf("dots_note rows = %+v, want none", rows)
		}
	})
}

// TestDotsNoteNoneForSessionComment: a comment by anyone but dots queues no
// note, on the MCP path or through CreateTaskComment.
func TestDotsNoteNoneForSessionComment(t *testing.T) {
	forEachDotsNoteDialect(t, func(t *testing.T, s *Store) {
		dotsNoteProject(t, s, "dn-proj", "dn-design")
		task := dotsNoteTask(t, s, "dn-design", "dn-proj", "session comment task")
		dotsNoteMCPComment(t, s, task.ID, "dn-session", "", "dn-session-1", "a session comment on MCP")
		if _, err := s.CreateTaskComment(t.Context(), task.ID, "dn-session", "a session comment"); err != nil {
			t.Fatal(err)
		}
		if rows := dotsNoteRows(t, s); len(rows) != 0 {
			t.Fatalf("dots_note rows = %+v, want none", rows)
		}
	})
}

// TestDotsNoteReplayQueuesOnce: replaying the same MCP comment and retrying
// the same intake each leave one note.
func TestDotsNoteReplayQueuesOnce(t *testing.T) {
	forEachDotsNoteDialect(t, func(t *testing.T, s *Store) {
		dotsNoteProject(t, s, "dn-proj", "dn-design")
		task := dotsNoteTask(t, s, "dn-design", "dn-proj", "replay task")
		first, replayed := dotsNoteMCPComment(t, s, task.ID, DotsLabel, MCPServiceDots, "dn-replay-1", "a comment to replay")
		again, replayed2 := dotsNoteMCPComment(t, s, task.ID, DotsLabel, MCPServiceDots, "dn-replay-1", "a comment to replay")
		if replayed || !replayed2 || again.ID != first.ID {
			t.Fatalf("replay: first replayed=%v, again replayed=%v id %d vs %d", replayed, replayed2, first.ID, again.ID)
		}
		intake, created := dotsNoteIntake(t, s, "dn-proj", "dn-replay-intake", "replayed intake")
		intakeAgain, createdAgain := dotsNoteIntake(t, s, "dn-proj", "dn-replay-intake", "replayed intake")
		if !created || createdAgain || intakeAgain.ID != intake.ID {
			t.Fatalf("intake retry: created=%v again=%v id %d vs %d", created, createdAgain, intake.ID, intakeAgain.ID)
		}
		rows := dotsNoteRows(t, s)
		if len(rows) != 2 {
			t.Fatalf("dots_note rows = %d, want 2 (one comment, one intake): %+v", len(rows), rows)
		}
	})
}

// TestDotsNoteNoDesignLaneGoesToOwnerRule: a project with no design lane
// sends its note to operator-desk, the owner rule's fallback.
func TestDotsNoteNoDesignLaneGoesToOwnerRule(t *testing.T) {
	forEachDotsNoteDialect(t, func(t *testing.T, s *Store) {
		dotsNoteProject(t, s, "dn-nolane", "")
		task := dotsNoteTask(t, s, "dn-worker-lane", "dn-nolane", "no design lane task")
		dotsNoteMCPComment(t, s, task.ID, DotsLabel, MCPServiceDots, "dn-nolane-1", "a note with no design lane")
		rows := dotsNoteRows(t, s)
		if len(rows) != 1 || rows[0].Lane != OperatorDeskLane {
			t.Fatalf("dots_note rows = %+v, want one to %s", rows, OperatorDeskLane)
		}
	})
}

// TestDotsNoteTextSamples pins the two note texts without a database: the
// title and the comment's first line are cut by runes, and the note stays
// under the forwarder's 2,048-byte cap.
func TestDotsNoteTextSamples(t *testing.T) {
	long := strings.Repeat("가", 120) // 120 runes, 360 bytes
	comment := dotsNoteCommentText(MCPServiceDots, 7, long, "backlog", "lane-x", 42, "\n\n  first line  \nsecond")
	wantComment := fmt.Sprintf(`[hk] dots note on hk 7 "%s" (backlog, claimed by lane-x) comment #42: first line | a dots opinion for the design session to sort, not an order | read: handoffkeep tasks comments 7 --after-id 41`, strings.Repeat("가", 80))
	if comment != wantComment {
		t.Fatalf("comment text =\n%q\nwant\n%q", comment, wantComment)
	}
	intake := dotsNoteIntakeText(MCPServiceDots, 9, long, "triage", "")
	wantIntake := fmt.Sprintf(`[hk] dots filed intake hk 9 "%s" (triage) | a dots proposal for the design session to sort, not an order | read: handoffkeep tasks show 9`, strings.Repeat("가", 80))
	if intake != wantIntake {
		t.Fatalf("intake text =\n%q\nwant\n%q", intake, wantIntake)
	}
	labelled := dotsNoteIntakeText(MCPServiceDots, 9, "Example intake", "triage", "Claude-User")
	if want := ` (client Claude-User, self-reported)`; !strings.HasSuffix(labelled, want) {
		t.Fatalf("labelled intake text = %q, want suffix %q", labelled, want)
	}
	huge := strings.Repeat("나", 5000)
	if n := len(dotsNoteCommentText(MCPServiceDots, 1, huge, "backlog", "", 1, huge)); n >= 2048 {
		t.Fatalf("comment note is %d bytes, want under 2048", n)
	}
	t.Logf("sample comment note:\n%s", dotsNoteCommentText(MCPServiceDots, 7, "Example task", "developing", "worker-1", 42, "Please check the lock order here."))
	t.Logf("sample intake note:\n%s", dotsNoteIntakeText(MCPServiceDots, 9, "Example intake", "triage", ""))
}

func TestDotsNoteDuetComment(t *testing.T) {
	forEachDotsNoteDialect(t, func(t *testing.T, s *Store) {
		dotsNoteProject(t, s, "dn-proj", "dn-design")
		task := dotsNoteTask(t, s, "dn-design", "dn-proj", "duet comment task")
		dotsNoteMCPComment(t, s, task.ID, "duet", MCPServiceDuet, "dn-duet-comment", "a note from duet")
		rows := dotsNoteRows(t, s)
		if len(rows) != 1 || !strings.HasPrefix(rows[0].Text, "[hk] duet note on hk ") ||
			!strings.Contains(rows[0].Text, " | a duet opinion for the design session to sort, not an order | ") {
			t.Fatalf("dots_note rows = %+v, want one duet comment note", rows)
		}
	})
}

func TestDotsNoteDuetIntake(t *testing.T) {
	forEachDotsNoteDialect(t, func(t *testing.T, s *Store) {
		dotsNoteProject(t, s, "dn-proj", "dn-design")
		_, created, err := s.IntakeServiceTask(t.Context(), "duet", IntakeInput{
			Source: "chatgpt", SourceRef: "dn-duet-intake", Title: "duet intake title",
			Project: strPtr("dn-proj"), CreatedBy: "duet",
		})
		if err != nil || !created {
			t.Fatalf("duet intake created=%v err=%v", created, err)
		}
		rows := dotsNoteRows(t, s)
		if len(rows) != 1 || !strings.HasPrefix(rows[0].Text, "[hk] duet filed intake hk ") ||
			!strings.Contains(rows[0].Text, " | a duet proposal for the design session to sort, not an order | ") {
			t.Fatalf("dots_note rows = %+v, want one duet intake note", rows)
		}
	})
}

func TestDotsNoteNoneForBearerComment(t *testing.T) {
	forEachDotsNoteDialect(t, func(t *testing.T, s *Store) {
		dotsNoteProject(t, s, "dn-proj", "dn-design")
		task := dotsNoteTask(t, s, "dn-design", "dn-proj", "bearer comment task")
		comment, replayed, err := s.CreateMCPTaskCommentProjected(t.Context(), task.ID, "a bearer comment", MCPWrite{
			Tool: "task_comment", Actor: DotsLabel, Channel: "bearer", Author: DotsLabel, Key: "dn-bearer-comment",
		})
		if err != nil {
			t.Fatal(err)
		}
		if replayed || comment.ID == 0 || comment.Author != DotsLabel {
			t.Fatalf("comment=%+v replayed=%v", comment, replayed)
		}
		if rows := dotsNoteRows(t, s); len(rows) != 0 {
			t.Fatalf("dots_note rows = %+v, want none", rows)
		}
	})
}

func TestDotsNoteNoneForBearerIntake(t *testing.T) {
	forEachDotsNoteDialect(t, func(t *testing.T, s *Store) {
		dotsNoteProject(t, s, "dn-proj", "dn-design")
		write := MCPWrite{Tool: "task_intake", Actor: DotsLabel, Channel: "bearer", Author: DotsLabel, Key: "dn-bearer-intake"}
		task, created, err := s.IntakeTask(t.Context(), IntakeInput{
			Source: "chatgpt", SourceRef: write.Key, Title: "bearer intake task",
			Project: strPtr("dn-proj"), CreatedBy: DotsLabel, Audit: &write,
		})
		if err != nil || !created || task.CreatedBy != DotsLabel {
			t.Fatalf("task=%+v created=%v err=%v", task, created, err)
		}
		if rows := dotsNoteRows(t, s); len(rows) != 0 {
			t.Fatalf("dots_note rows = %+v, want none", rows)
		}
	})
}

// startRequestAs starts a request run as service, the target the request names.
func startRequestAs(t *testing.T, s *Store, taskID int64, service, key string) DotsReplyResult {
	t.Helper()
	current, found, err := s.GetTask(t.Context(), taskID)
	if err != nil || !found {
		t.Fatalf("task found=%v err=%v", found, err)
	}
	revision := current.UpdatedAt
	got, err := s.ReplyDots(t.Context(), "operator:test@example.com", "chatgpt", service, DotsReplyInput{TaskID: taskID, Kind: "START", Body: "Starting", IdempotencyKey: key, ExpectedUpdatedAt: &revision})
	if err != nil || got.RunToken == "" {
		t.Fatalf("start as %s: result=%+v err=%v", service, got, err)
	}
	return got
}

// TestAgentReplyNotifiesByKindOnEachServiceRequest: an agent_reply of each kind
// on each service's own request queues the notice of that kind to the requester,
// as TestDotsReplyNotifiesRequesterByKind pins for dots, and no dots_note.
func TestAgentReplyNotifiesByKindOnEachServiceRequest(t *testing.T) {
	for _, tc := range []struct {
		kind, outbox string
	}{
		{"RESULT", OutboxKindDotsReport},
		{"QUESTION", OutboxKindDotsDecision},
		{"BLOCKED", OutboxKindDotsBlocked},
		{"PROGRESS", ""},
	} {
		for _, service := range MCPServices() {
			t.Run(tc.kind+"/"+service, func(t *testing.T) {
				s := schemaStore(t, "agent_reply_request")
				task, err := s.CreateDotsRequest(t.Context(), "caller", DotsRequestInput{Title: "Research " + service, Body: "Investigate", RequesterLane: "requester", TargetService: service, IdempotencyKey: "agent-reply-" + service})
				if err != nil {
					t.Fatal(err)
				}
				started := startRequestAs(t, s, task.ID, service, "start-"+service)
				notesBefore := notifyRows(t, s, "", OutboxKindDotsNote)
				if _, err := s.ReplyDots(t.Context(), "operator:test@example.com", "chatgpt", service, DotsReplyInput{TaskID: task.ID, Kind: tc.kind, Body: "Need an answer", IdempotencyKey: "reply-key", RunToken: started.RunToken}); err != nil {
					t.Fatal(err)
				}
				if notes := notifyRows(t, s, "", OutboxKindDotsNote); notes != notesBefore {
					t.Fatalf("%s reply by %s queued %d dots_note rows, want none", tc.kind, service, notes-notesBefore)
				}
				if tc.outbox == "" {
					if n := notifyRows(t, s, "requester", ""); n != 0 {
						t.Fatalf("%s by %s sent %d lane events", tc.kind, service, n)
					}
					return
				}
				if n := notifyRows(t, s, "requester", tc.outbox); n != 1 {
					t.Fatalf("%s by %s: %s rows=%d", tc.kind, service, tc.outbox, n)
				}
				if n := notifyRows(t, s, "requester", ""); n != 1 {
					t.Fatalf("%s by %s: requester lane got %d events, want exactly one", tc.kind, service, n)
				}
			})
		}
	}
}
