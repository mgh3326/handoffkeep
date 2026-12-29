package store

import (
	"cmp"
	"encoding/json"
	"errors"
	"fmt"
	"slices"
	"strconv"
	"testing"
	"time"
)

// One lane holds every request that names its agent; a request that names none
// stays dots' in lane dots until hk 11632 (hk 11631). Each case runs on
// PostgreSQL and MySQL.
func init() {
	registerTaskAreaCase("dots/agent_requests_one_lane", agentRequestsOneLane)
	registerTaskAreaCase("dots/agent_requests_previous_release_writes", agentRequestsPreviousReleaseWrites)
	registerTaskAreaCase("dots/agent_requests_relane", agentRequestsRelane)
	registerTaskAreaCase("dots/agent_requests_notes_and_attachments", agentRequestsNotesAndAttachments)
	registerTaskAreaCase("dots/agent_requests_migration", agentRequestsMigration)
	registerTaskAreaCase("dots/agent_requests_migration_keeps_requests", agentRequestsMigrationKeepsRequests)
}

// A request is prepared with the target its caller named: none stays none, the
// value the previous release compares a retry with (hk 11631 Amendment 1).
func TestDotsRequestPreparedWithTheNamedTarget(t *testing.T) {
	for _, target := range []string{"", MCPServiceDots, MCPServiceDuet} {
		got, err := prepareDotsRequest("requester", "requester", DotsRequestInput{Title: "Review", Body: "Review the work", TargetService: target}, true)
		if err != nil || got.input.TargetService != target {
			t.Fatalf("target %q: prepared %q, err=%v", target, got.input.TargetService, err)
		}
	}
}

// previousReleaseRow rewrites a request as the previous release stores it: in
// lane, with target, or with no target when target is empty. updated_at is left
// alone, as a migration leaves it.
func previousReleaseRow(t *testing.T, s *Store, id int64, lane, target string) Task {
	t.Helper()
	claimedOpenUpdate(t, t.Context(), s,
		`UPDATE tasks SET lane=$1,target_service=$2 WHERE id=$3`,
		`UPDATE tasks SET lane=?,target_service=? WHERE id=?`, lane, nullIfEmpty(target), id)
	x, found, err := s.GetTask(t.Context(), id)
	if err != nil || !found {
		t.Fatalf("task %d found=%v err=%v", id, found, err)
	}
	return x
}

// inboxIDs is one service's inbox, checked against its count.
func inboxIDs(t *testing.T, s *Store, service string) []int64 {
	t.Helper()
	rows, err := s.DotsInbox(t.Context(), service, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	var ids []int64
	for _, x := range rows {
		ids = append(ids, x.ID)
	}
	count, err := s.DotsInboxCount(t.Context(), service)
	if err != nil || count != len(ids) {
		t.Fatalf("%s: count=%d err=%v, inbox=%v", service, count, err, ids)
	}
	return ids
}

func agentRequestsOneLane(t *testing.T, s *Store) {
	want := map[string][]int64{}
	for _, target := range append([]string{""}, MCPServices()...) {
		x, _ := serviceRequestFixture(t, s, target, "one-"+target)
		owner, lane := cmp.Or(target, MCPServiceDots), LaneAgentRequests
		if target == "" {
			lane = "dots"
		}
		stored, found, err := s.GetTask(t.Context(), x.ID)
		if err != nil || !found {
			t.Fatalf("task found=%v err=%v", found, err)
		}
		for _, task := range []Task{x, stored} {
			if task.Lane != lane || deref(task.TargetService) != target {
				t.Fatalf("target %q: lane=%q target_service=%q", target, task.Lane, deref(task.TargetService))
			}
		}
		want[owner] = append(want[owner], x.ID)
	}
	for _, service := range MCPServices() {
		if got := inboxIDs(t, s, service); !slices.Equal(got, want[service]) {
			t.Fatalf("%s inbox=%v, want %v", service, got, want[service])
		}
	}
}

// previousReleaseInsert files a request the way the previous release does: into
// lane, then the backlog update that names target, or none.
func previousReleaseInsert(t *testing.T, s *Store, lane, target, ref string) int64 {
	t.Helper()
	ctx := t.Context()
	tx, release, err := s.begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	defer tx.Rollback(ctx)
	x, err := insertTriageTaskTx(ctx, tx, triageItem{Title: "Old release " + ref, Kind: "verify"}, "dots", ref, lane, nil, "caller", time.Now().UTC())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(ctx, s.q(
		`UPDATE tasks SET state=$1,parent_lane='requester',target_service=$2 WHERE id=$3`,
		`UPDATE tasks SET state=?,parent_lane='requester',target_service=? WHERE id=?`), StateBacklog, nullIfEmpty(target), x.ID); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	return x.ID
}

// The CHECK's refusals of a wrong pair are in targetServiceCase.
func agentRequestsPreviousReleaseWrites(t *testing.T, s *Store) {
	legacy := previousReleaseInsert(t, s, "dots", "", "hk-old-null")
	explicit := previousReleaseInsert(t, s, "dots", "dots", "hk-old-dots")
	duet := previousReleaseInsert(t, s, "service-requests", "duet", "hk-old-duet")
	for service, want := range map[string][]int64{MCPServiceDots: {legacy, explicit}, MCPServiceDuet: {duet}, MCPServiceMuse: nil} {
		if got := inboxIDs(t, s, service); !slices.Equal(got, want) {
			t.Fatalf("%s inbox=%v, want %v", service, got, want)
		}
	}

	// No target and 'dots' are the same request: a retry that says the other
	// one finds it. hk 11632 writes 'dots' on rows that have no target.
	for _, tc := range []struct{ filed, retried string }{{"", MCPServiceDots}, {MCPServiceDots, ""}} {
		filed, in := serviceRequestFixture(t, s, tc.filed, "replay-"+tc.filed)
		in.TargetService = tc.retried
		again, err := s.CreateDotsRequest(t.Context(), "requester", in)
		if err != nil || again.ID != filed.ID {
			t.Fatalf("filed %q retried %q: id=%d, want %d, err=%v", tc.filed, tc.retried, again.ID, filed.ID, err)
		}
		in.TargetService = MCPServiceDuet
		if _, err := s.CreateDotsRequest(t.Context(), "requester", in); !errors.Is(err, ErrDotsRequestInvalid) {
			t.Fatalf("filed %q retried duet: %v", tc.filed, err)
		}
	}
}

func agentRequestsRelane(t *testing.T, s *Store) {
	ctx := t.Context()
	refused := func(id int64, to string) {
		t.Helper()
		before, found, err := s.GetTask(ctx, id)
		if err != nil || !found {
			t.Fatalf("task found=%v err=%v", found, err)
		}
		if _, changed, err := s.RelaneTask(ctx, id, to, "operator", "move", true); changed || !errors.Is(err, ErrServiceRequestConflict) {
			t.Fatalf("relane %d from %q to %q: changed=%v err=%v", id, before.Lane, to, changed, err)
		}
		after, found, err := s.GetTask(ctx, id)
		if err != nil || !found || after.Lane != before.Lane || deref(after.TargetService) != deref(before.TargetService) || !after.UpdatedAt.Equal(before.UpdatedAt) {
			t.Fatalf("refused relane wrote: before=%+v after=%+v err=%v", before, after, err)
		}
	}

	for _, target := range []string{MCPServiceDots, MCPServiceDuet} {
		x, _ := serviceRequestFixture(t, s, target, "out-"+target)
		refused(x.ID, "other")
		refused(x.ID, "dots")
	}
	unnamed, _ := serviceRequestFixture(t, s, "", "unnamed")
	refused(unnamed.ID, "other")
	refused(unnamed.ID, LaneAgentRequests)
	// A request without a target that a previous release moved into the lane.
	stray, _ := serviceRequestFixture(t, s, "", "stray")
	previousReleaseRow(t, s, stray.ID, LaneAgentRequests, "")
	refused(stray.ID, "other")

	plain, created, err := s.IntakeTask(ctx, IntakeInput{Source: "intake", SourceRef: "plain", Title: "Ordinary work", Lane: "plain-lane", CreatedBy: "caller"})
	if err != nil || !created {
		t.Fatalf("intake created=%v err=%v", created, err)
	}
	refused(plain.ID, LaneAgentRequests)
	// An ordinary task may be filed into the lane by name, and may leave it.
	filed, created, err := s.IntakeTask(ctx, IntakeInput{Source: "intake", SourceRef: "filed", Title: "Filed by name", Lane: LaneAgentRequests, CreatedBy: "caller"})
	if err != nil || !created {
		t.Fatalf("intake into the lane created=%v err=%v", created, err)
	}
	if moved, changed, err := s.RelaneTask(ctx, filed.ID, "plain-lane", "operator", "move", true); err != nil || !changed || moved.Lane != "plain-lane" {
		t.Fatalf("ordinary task leaving: %+v changed=%v err=%v", moved, changed, err)
	}

	// A request moved by hand before the refusal returns to lane dots, not to
	// the shared lane, and is dots' again there.
	hand, _ := serviceRequestFixture(t, s, "", "hand")
	moveLegacyServiceRequestFixture(t, s, hand.ID)
	refused(hand.ID, LaneAgentRequests)
	back, changed, err := s.RelaneTask(ctx, hand.ID, "dots", "operator", "return", true)
	if err != nil || !changed || back.Lane != "dots" || back.TargetService != nil {
		t.Fatalf("return: %+v changed=%v err=%v", back, changed, err)
	}
	if !slices.Contains(inboxIDs(t, s, MCPServiceDots), hand.ID) {
		t.Fatal("returned request is not in dots' inbox")
	}
}

func agentRequestsNotesAndAttachments(t *testing.T, s *Store) {
	ctx := t.Context()
	filedUnnamed, _ := serviceRequestFixture(t, s, "", "notes-unnamed")
	filedDots, _ := serviceRequestFixture(t, s, MCPServiceDots, "notes-dots")
	filedDuet, _ := serviceRequestFixture(t, s, MCPServiceDuet, "notes-duet")
	oldDots := previousReleaseInsert(t, s, "dots", "", "hk-notes-null")
	oldDuet := previousReleaseInsert(t, s, "service-requests", MCPServiceDuet, "hk-notes-duet")
	ids := []int64{filedUnnamed.ID, filedDots.ID, filedDuet.ID, oldDots, oldDuet}

	// A comment on any request, whatever lane or target holds it, queues one note.
	for i, id := range ids {
		dotsNoteMCPComment(t, s, id, DotsLabel, MCPServiceDots, fmt.Sprintf("notes-%d", i), "a comment on a request")
	}
	if rows := dotsNoteRows(t, s); len(rows) != len(ids) {
		t.Fatalf("dots_note rows on requests = %+v, want one per request (%d)", rows, len(ids))
	}
	// An ordinary task in the same lane is noted as any other task.
	plain, _, err := s.IntakeTask(ctx, IntakeInput{Source: "intake", SourceRef: "notes-plain", Title: "Ordinary work", Lane: LaneAgentRequests, CreatedBy: "caller"})
	if err != nil {
		t.Fatal(err)
	}
	dotsNoteMCPComment(t, s, plain.ID, DotsLabel, MCPServiceDots, "notes-plain", "a comment on ordinary work")
	if rows := dotsNoteRows(t, s); len(rows) != len(ids)+1 {
		t.Fatalf("dots_note rows = %+v, want the requests' %d and the ordinary task's one", rows, len(ids))
	}

	for i, id := range ids {
		file := attachmentFor(i + 1)
		file.RefKind, file.RefID = "task", strconv.FormatInt(id, 10)
		if _, _, err := s.PutAttachment(ctx, file, 100, 10); err != nil {
			t.Fatal(err)
		}
	}
	for service, want := range map[string][]int64{MCPServiceDots: {filedUnnamed.ID, filedDots.ID, oldDots}, MCPServiceDuet: {filedDuet.ID, oldDuet}, MCPServiceMuse: nil} {
		files, err := s.ListDotsInboxAttachments(ctx, service, ids, 1)
		if err != nil {
			t.Fatal(err)
		}
		var got []string
		for _, file := range files {
			got = append(got, file.RefID)
		}
		var wantRefs []string
		for _, id := range want {
			wantRefs = append(wantRefs, strconv.FormatInt(id, 10))
		}
		slices.Sort(got)
		slices.Sort(wantRefs)
		if !slices.Equal(got, wantRefs) {
			t.Fatalf("%s reads attachments of %v, want %v", service, got, wantRefs)
		}
	}
}

// rewindAgentRequestsLane puts the schema back as it was before
// 20261229-agent-requests-lane: the previous CHECK, and the migration
// unrecorded. Adding the old CHECK also proves the rows are old-shaped.
func rewindAgentRequestsLane(t *testing.T, s *Store) {
	t.Helper()
	ctx := t.Context()
	drop := s.q(`ALTER TABLE tasks DROP CONSTRAINT tasks_target_service_check, ADD `, `ALTER TABLE tasks DROP CHECK tasks_target_service_check, ADD `)
	if _, err := s.db().Exec(ctx, drop+tasksTargetServiceGeminiCheck); err != nil {
		t.Fatal(err)
	}
	unrecordAgentRequestsLane(t, s)
}

func unrecordAgentRequestsLane(t *testing.T, s *Store) {
	t.Helper()
	if _, err := s.db().Exec(t.Context(), s.q(`DELETE FROM schema_migrations WHERE id=$1`, `DELETE FROM schema_migrations WHERE id=?`), agentRequestsLaneMigrationID); err != nil {
		t.Fatal(err)
	}
}

// applyAgentRequestsLane runs the migrations as Open does.
func applyAgentRequestsLane(t *testing.T, s *Store) {
	t.Helper()
	var err error
	if s.dialect == mysqlDialect {
		err = migrateMySQL(t.Context(), s.mysqlPool, mysqlMigrations)
	} else {
		err = s.migrate(t.Context())
	}
	if err != nil {
		t.Fatal(err)
	}
}

func agentRequestsMigration(t *testing.T, s *Store) {
	ctx := t.Context()
	type seed struct {
		name, lane, target   string // the old row; an empty target is NULL
		wantLane, wantTarget string
		settled              bool
		id                   int64
	}
	var seeds []*seed
	add := func(name, lane, target, wantLane, wantTarget string, file func(ref string) Task) {
		for _, settled := range []bool{false, true} {
			x := file(fmt.Sprintf("%s-%v", name, settled))
			seeds = append(seeds, &seed{name: name, lane: lane, target: target, wantLane: wantLane, wantTarget: wantTarget, settled: settled, id: x.ID})
		}
	}
	request := func(target string) func(string) Task {
		return func(ref string) Task {
			x, _ := serviceRequestFixture(t, s, target, ref)
			return x
		}
	}
	other := func(source string) func(string) Task {
		return func(ref string) Task {
			if source == "intake" {
				// A foreign source with a request-like reference.
				ref = "hk-" + ref
			}
			// The settled copy is marked completed, which the schema allows only
			// for a task with a kind.
			x, created, err := s.IntakeTask(ctx, IntakeInput{Source: source, SourceRef: ref, Title: "Not a request " + ref, Kind: "verify", CreatedBy: "caller"})
			if err != nil || !created {
				t.Fatalf("intake created=%v err=%v", created, err)
			}
			return x
		}
	}
	// One line per row of the rule table an old row can be.
	add("lane-dots-no-target", "dots", "", "dots", "", request(""))
	add("lane-dots", "dots", "dots", LaneAgentRequests, "dots", request("dots"))
	for _, service := range []string{MCPServiceDuet, MCPServiceMuse, MCPServicePickle, MCPServiceGemini} {
		add("service-"+service, "service-requests", service, LaneAgentRequests, service, request(service))
	}
	add("moved-by-hand", "other", "", "other", "", request(""))
	add("moved-into-service-requests", "service-requests", "", "service-requests", "", request(""))
	add("linear-in-dots", "dots", "", "dots", "", other("dots"))
	add("foreign-in-dots", "dots", "", "dots", "", other("intake"))
	add("foreign-in-service-requests", "service-requests", "", "service-requests", "", other("intake"))

	type row struct {
		lane, target, state string
		updatedAt           time.Time
	}
	read := func() (map[int64]row, int) {
		t.Helper()
		out := map[int64]row{}
		for _, x := range seeds {
			task, found, err := s.GetTask(ctx, x.id)
			if err != nil || !found {
				t.Fatalf("%s: found=%v err=%v", x.name, found, err)
			}
			out[x.id] = row{task.Lane, deref(task.TargetService), task.State, task.UpdatedAt.UTC()}
		}
		var events int
		if err := s.db().QueryRow(ctx, `SELECT COUNT(*) FROM task_events`).Scan(&events); err != nil {
			t.Fatal(err)
		}
		return out, events
	}
	lastSync := func() int64 {
		t.Helper()
		var id int64
		if err := s.db().QueryRow(ctx, `SELECT COALESCE(max(sync_id),0) FROM sync_log`).Scan(&id); err != nil {
			t.Fatal(err)
		}
		return id
	}
	// feedSince is the tasks the change feed names after sync_id id.
	feedSince := func(id int64) []string {
		t.Helper()
		rows, err := s.db().Query(ctx, s.q(`SELECT model_id FROM sync_log WHERE model='task' AND sync_id>$1`, `SELECT model_id FROM sync_log WHERE model='task' AND sync_id>?`), id)
		if err != nil {
			t.Fatal(err)
		}
		defer rows.Close()
		var out []string
		for rows.Next() {
			var model string
			if err := rows.Scan(&model); err != nil {
				t.Fatal(err)
			}
			out = append(out, model)
		}
		if err := rows.Err(); err != nil {
			t.Fatal(err)
		}
		slices.Sort(out)
		return slices.Compact(out)
	}

	// PostgreSQL applies the migration in one transaction. MySQL commits step
	// by step, so it also resumes from each point between steps.
	var steps []string
	if s.dialect == mysqlDialect {
		for _, m := range mysqlMigrations {
			if m.id == agentRequestsLaneMigrationID {
				steps = m.steps
			}
		}
		if len(steps) != 2 {
			t.Fatalf("mysql steps = %d, want 2", len(steps))
		}
	}
	for done := 0; done <= len(steps); done++ {
		for _, x := range seeds {
			previousReleaseRow(t, s, x.id, x.lane, x.target)
			if x.settled {
				claimedOpenUpdate(t, ctx, s, `UPDATE tasks SET state=$1 WHERE id=$2`, `UPDATE tasks SET state=? WHERE id=?`, StateCompleted, x.id)
			}
		}
		rewindAgentRequestsLane(t, s)
		before, events := read()
		since := lastSync()

		if done > 0 {
			conn, err := s.mysqlPool.Conn(ctx)
			if err != nil {
				t.Fatal(err)
			}
			for _, step := range steps[:done] {
				if err := execMySQLStep(ctx, conn, step); err != nil {
					t.Fatal(err)
				}
			}
			if err := conn.Close(); err != nil {
				t.Fatal(err)
			}
		}
		applyAgentRequestsLane(t, s)

		after, eventsAfter := read()
		var moved []string
		for _, x := range seeds {
			got := after[x.id]
			if got.lane != x.wantLane || got.target != x.wantTarget {
				t.Fatalf("%d steps done, %s settled=%v: lane=%q target=%q, want %q %q", done, x.name, x.settled, got.lane, got.target, x.wantLane, x.wantTarget)
			}
			was := before[x.id]
			if !got.updatedAt.Equal(was.updatedAt) || got.state != was.state {
				t.Fatalf("%d steps done, %s: updated_at %v -> %v, state %q -> %q", done, x.name, was.updatedAt, got.updatedAt, was.state, got.state)
			}
			if x.wantLane != x.lane {
				moved = append(moved, strconv.FormatInt(x.id, 10))
			}
		}
		if eventsAfter != events {
			t.Fatalf("%d steps done: task_events %d -> %d", done, events, eventsAfter)
		}
		slices.Sort(moved)
		if got := feedSince(since); !slices.Equal(got, moved) {
			t.Fatalf("%d steps done: change feed names %v, want the moved rows %v", done, got, moved)
		}

		since = lastSync()
		unrecordAgentRequestsLane(t, s)
		applyAgentRequestsLane(t, s)
		again, eventsAgain := read()
		for _, x := range seeds {
			if again[x.id] != after[x.id] {
				t.Fatalf("second run changed %s: %+v -> %+v", x.name, after[x.id], again[x.id])
			}
		}
		if eventsAgain != events || len(feedSince(since)) != 0 {
			t.Fatalf("second run wrote: task_events %d -> %d, feed %v", events, eventsAgain, feedSince(since))
		}
	}
}

// An open request seen before the migration is STARTed after it with the
// updated_at read before, and a retry of its filing finds it. A request filed
// without a target is stored after the migration as it was before, which is
// what the previous release compares a retry with.
func agentRequestsMigrationKeepsRequests(t *testing.T, s *Store) {
	ctx := t.Context()
	cases := []struct{ service, target, oldLane, lane string }{
		{MCPServiceDots, "", "dots", "dots"},
		{MCPServiceDots, MCPServiceDots, "dots", LaneAgentRequests},
		{MCPServiceDuet, MCPServiceDuet, "service-requests", LaneAgentRequests},
	}
	filed := make([]Task, len(cases))
	inputs := make([]DotsRequestInput, len(cases))
	for i, tc := range cases {
		filed[i], inputs[i] = serviceRequestFixture(t, s, tc.target, "keep-"+tc.service+"-"+tc.target)
		previousReleaseRow(t, s, filed[i].ID, tc.oldLane, tc.target)
	}
	rewindAgentRequestsLane(t, s)

	stored := func(id int64) string {
		t.Helper()
		x, found, err := s.GetTask(ctx, id)
		if err != nil || !found {
			t.Fatalf("task %d found=%v err=%v", id, found, err)
		}
		body, err := json.Marshal(x)
		if err != nil {
			t.Fatal(err)
		}
		return string(body)
	}
	inbox := func(service string, id int64) Task {
		t.Helper()
		rows, err := s.DotsInbox(ctx, service, 0, 100)
		if err != nil {
			t.Fatal(err)
		}
		for _, x := range rows {
			if x.ID == id {
				return x
			}
		}
		t.Fatalf("task %d is not in %s's inbox: %+v", id, service, rows)
		return Task{}
	}
	seen := make([]Task, len(cases))
	for i, tc := range cases {
		seen[i] = inbox(tc.service, filed[i].ID)
		if seen[i].Lane != tc.oldLane {
			t.Fatalf("%s lane before = %q", tc.service, seen[i].Lane)
		}
	}
	unnamed := stored(filed[0].ID)
	applyAgentRequestsLane(t, s)
	if got := stored(filed[0].ID); got != unnamed {
		t.Fatalf("request without a target changed:\nbefore %s\nafter  %s", unnamed, got)
	}

	var tasks int
	if err := s.db().QueryRow(ctx, `SELECT COUNT(*) FROM tasks`).Scan(&tasks); err != nil {
		t.Fatal(err)
	}
	for i, tc := range cases {
		replay, err := s.CreateDotsRequest(ctx, "requester", inputs[i])
		if err != nil || replay.ID != filed[i].ID || replay.Lane != tc.lane {
			t.Fatalf("%s replay: %+v err=%v", tc.service, replay, err)
		}
		inbox(tc.service, filed[i].ID)
		key := strconv.Itoa(i)
		run, err := s.ReplyDots(ctx, "operator", "chatgpt", tc.service, DotsReplyInput{
			TaskID: filed[i].ID, Kind: "START", Body: "Starting", IdempotencyKey: "start-" + key, ExpectedUpdatedAt: &seen[i].UpdatedAt,
		})
		if err != nil {
			t.Fatalf("%s start: %v", tc.service, err)
		}
		done, err := s.ReplyDots(ctx, "operator", "chatgpt", tc.service, DotsReplyInput{
			TaskID: filed[i].ID, Kind: "RESULT", Body: "Done", IdempotencyKey: "result-" + key, RunToken: run.RunToken,
		})
		if err != nil || done.State != StateCompleted {
			t.Fatalf("%s result: %+v err=%v", tc.service, done, err)
		}
	}
	var after int
	if err := s.db().QueryRow(ctx, `SELECT COUNT(*) FROM tasks`).Scan(&after); err != nil || after != tasks {
		t.Fatalf("tasks %d -> %d err=%v", tasks, after, err)
	}
}
