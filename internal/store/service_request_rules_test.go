package store

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
)

func init() {
	registerTaskAreaCase("dots/service_inbox_and_general_mutations", serviceRequestInboxAndMutations)
	registerTaskAreaCase("dots/service_replies", serviceRequestReplies)
	registerTaskAreaCase("dots/relaned_run", serviceRequestRelanedRun)
	registerTaskAreaCase("dots/legacy_relane_refused", serviceRequestLegacyRelaneRefused)
	registerTaskAreaCase("dots/legacy_relane_rules", serviceRequestLegacyRelaneRules)
}

func serviceRequestFixture(t *testing.T, s *Store, service, key string) (Task, DotsRequestInput) {
	t.Helper()
	in := DotsRequestInput{Title: "Review", Body: "Review the work", RequesterLane: "requester", TargetService: service, IdempotencyKey: key}
	x, err := s.CreateDotsRequest(t.Context(), "requester", in)
	if err != nil {
		t.Fatal(err)
	}
	return x, in
}

func serviceRequestInboxAndMutations(t *testing.T, s *Store) {
	ctx := t.Context()
	legacy, _ := serviceRequestFixture(t, s, "", "legacy")
	legacy = previousReleaseRow(t, s, legacy.ID, "dots", "")
	duet, in := serviceRequestFixture(t, s, "duet", "duet")
	explicit, _ := serviceRequestFixture(t, s, "dots", "dots")

	page := func(service string, after int64, want ...int64) {
		t.Helper()
		rows, err := s.DotsInbox(ctx, service, after, 1)
		if err != nil || len(rows) != len(want) || (len(want) != 0 && rows[0].ID != want[0]) {
			t.Fatalf("%s after %d: rows=%+v err=%v want=%v", service, after, rows, err, want)
		}
	}
	page("dots", 0, legacy.ID)
	page("dots", legacy.ID, explicit.ID)
	page("dots", explicit.ID)
	page("duet", 0, duet.ID)
	page("duet", duet.ID)
	for service, other := range map[string]int64{"dots": duet.ID, "duet": legacy.ID} {
		_, missing := s.DotsInbox(ctx, service, explicit.ID+1000, 1)
		_, wrong := s.DotsInbox(ctx, service, other, 1)
		if missing == nil || wrong == nil || missing.Error() != wrong.Error() {
			t.Fatalf("%s: missing=%v wrong=%v", service, missing, wrong)
		}
	}

	for i, task := range []Task{legacy, explicit, duet} {
		file := attachmentFor(i + 1)
		file.RefKind, file.RefID = "task", strconv.FormatInt(task.ID, 10)
		if _, _, err := s.PutAttachment(ctx, file, 100, 10); err != nil {
			t.Fatal(err)
		}
	}
	ids := []int64{legacy.ID, explicit.ID, duet.ID}
	for service, want := range map[string]int{"dots": 2, "duet": 1} {
		files, err := s.ListDotsInboxAttachments(ctx, service, ids, 1)
		if err != nil || len(files) != want {
			t.Fatalf("%s attachments=%+v err=%v", service, files, err)
		}
		for _, file := range files {
			if (file.RefID == strconv.FormatInt(duet.ID, 10)) != (service == "duet") {
				t.Fatalf("%s saw wrong attachment: %+v", service, file)
			}
		}
	}

	events, err := s.ListTaskEvents(ctx, duet.ID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	if _, _, err := s.RelaneTask(ctx, duet.ID, "other", "worker", "move", true); !errors.Is(err, ErrServiceRequestConflict) {
		t.Fatalf("relane: %v", err)
	}
	if _, err := s.ClaimTask(ctx, duet.ID, "worker", "job", ""); !errors.Is(err, ErrServiceRequestConflict) {
		t.Fatalf("claim: %v", err)
	}
	if _, err := s.TransitionTask(ctx, duet.ID, StateDeveloping, "worker", "start", nil, "standalone"); !errors.Is(err, ErrServiceRequestConflict) {
		t.Fatalf("transition: %v", err)
	}
	after, err := s.ListTaskEvents(ctx, duet.ID, 0, 100)
	if err != nil || len(after) != len(events) {
		t.Fatalf("events before=%d after=%d err=%v", len(events), len(after), err)
	}
	read, found, err := s.GetTask(ctx, duet.ID)
	if err != nil || !found || read.Lane != duet.Lane || read.State != duet.State || !read.UpdatedAt.Equal(duet.UpdatedAt) {
		t.Fatalf("targeted task was changed: %+v found=%v err=%v", read, found, err)
	}
	retry, err := s.CreateDotsRequest(ctx, "requester", in)
	if err != nil || retry.ID != duet.ID {
		t.Fatalf("request retry: %+v err=%v", retry, err)
	}
	for _, task := range []Task{read, retry} {
		body, err := json.Marshal(task)
		if err != nil || !strings.Contains(string(body), `"target_service":"duet"`) {
			t.Fatalf("target is missing: %s err=%v", body, err)
		}
	}
	if _, err := s.CancelDotsRequest(ctx, legacy.ID, "requester", DotsCancelInput{RequesterLane: "requester", Reason: "withdraw"}); err != nil {
		t.Fatal(err)
	}
	page("dots", legacy.ID, explicit.ID)
	// A request filed with no target is dots', so no one else claims it; the
	// previous release's row has no target and stays claimable.
	untargeted, _ := serviceRequestFixture(t, s, "", "untargeted")
	if _, err := s.ClaimTask(ctx, untargeted.ID, "worker", "job", ""); !errors.Is(err, ErrServiceRequestConflict) {
		t.Fatalf("claim of a request filed with no target: %v", err)
	}
	legacy, _ = serviceRequestFixture(t, s, "", "legacy-general")
	legacy = previousReleaseRow(t, s, legacy.ID, "dots", "")
	claimed, err := s.ClaimTask(ctx, legacy.ID, "worker", "job", "")
	if err != nil || claimed.ClaimedBy != "worker" {
		t.Fatalf("legacy claim: %+v err=%v", claimed, err)
	}
	moveLegacyServiceRequestFixture(t, s, legacy.ID)
	moved, found, err := s.GetTask(ctx, legacy.ID)
	if err != nil || !found || moved.Lane != "other" {
		t.Fatalf("legacy fixture: %+v found=%v err=%v", moved, found, err)
	}
	body, err := json.Marshal(moved)
	if err != nil || strings.Contains(string(body), `"target_service"`) {
		t.Fatalf("legacy relane JSON: %s err=%v", body, err)
	}
}

func serviceRequestReplies(t *testing.T, s *Store) {
	ctx := t.Context()
	x, _ := serviceRequestFixture(t, s, "dots", "dots")
	reply := func(service string, in DotsReplyInput) DotsReplyResult {
		t.Helper()
		out, err := s.ReplyDots(ctx, "operator", "chatgpt", service, in)
		if service != "dots" {
			if err == nil || err.Error() != "invalid dots request task" {
				t.Fatalf("%s %s takeover=%v: %v", service, in.Kind, in.Takeover, err)
			}
		} else if err != nil {
			t.Fatal(err)
		}
		return out
	}
	start := DotsReplyInput{TaskID: x.ID, Kind: "START", Body: "Starting", IdempotencyKey: "start", ExpectedUpdatedAt: &x.UpdatedAt}
	reply("duet", start)
	run := reply("dots", start)
	reply("duet", start)
	reply("", start)
	current, found, err := s.GetTask(ctx, x.ID)
	if err != nil || !found {
		t.Fatalf("task found=%v err=%v", found, err)
	}
	takeover := DotsReplyInput{TaskID: x.ID, Kind: "START", Body: "Taking over", IdempotencyKey: "takeover", ExpectedUpdatedAt: &current.UpdatedAt, Takeover: true}
	reply("duet", takeover)
	question := DotsReplyInput{TaskID: x.ID, Kind: "QUESTION", Body: "Which direction?", IdempotencyKey: "question", RunToken: run.RunToken}
	reply("duet", question)
	result := DotsReplyInput{TaskID: x.ID, Kind: "RESULT", Body: "Finished", IdempotencyKey: "result", RunToken: run.RunToken}
	reply("duet", result)
	first := reply("dots", result)

	counts := func() [3]int {
		t.Helper()
		var count [3]int
		for i, table := range []string{"task_comments", "notification_outbox", "dots_run_tokens"} {
			if err := s.db().QueryRow(ctx, "SELECT COUNT(*) FROM "+table).Scan(&count[i]); err != nil {
				t.Fatal(err)
			}
		}
		return count
	}
	before := counts()
	replayedStart := reply("dots", start)
	replayedResult := reply("dots", result)
	if !replayedStart.Duplicate || replayedStart.RunToken != run.RunToken ||
		!replayedResult.Duplicate || replayedResult.DocumentKey != first.DocumentKey || replayedResult.State != first.State || counts() != before {
		t.Fatalf("replay start=%+v result=%+v counts=%v, originally %v", replayedStart, replayedResult, counts(), before)
	}

	duet, _ := serviceRequestFixture(t, s, "duet", "duet")
	duetRun, err := s.ReplyDots(ctx, "operator", "chatgpt", "duet", DotsReplyInput{
		TaskID: duet.ID, Kind: "START", Body: "Starting", IdempotencyKey: "start", ExpectedUpdatedAt: &duet.UpdatedAt,
	})
	if err != nil || duetRun.RunToken == "" {
		t.Fatalf("duet start: %+v err=%v", duetRun, err)
	}
	if _, err := s.ReplyDots(ctx, "operator", "chatgpt", "duet", DotsReplyInput{
		TaskID: duet.ID, Kind: "QUESTION", Body: "Which direction?", IdempotencyKey: "question", RunToken: duetRun.RunToken,
	}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.AnswerDotsQuestion(ctx, duet.ID, "requester", DotsAnswerInput{RequesterLane: "requester", Text: "Continue"}); err != nil {
		t.Fatal(err)
	}
	if canceled, err := s.CancelDotsRequest(ctx, duet.ID, "requester", DotsCancelInput{RequesterLane: "requester", Reason: "withdraw"}); err != nil || canceled.State != StateDropped {
		t.Fatalf("cancel: %+v err=%v", canceled, err)
	}
}

func TestServiceRequestTarget(t *testing.T) {
	dots, duet := "dots", "duet"
	for _, tc := range []struct {
		name string
		task Task
		want string
	}{
		{"legacy", Task{Lane: "dots", Source: "dots", SourceRef: "hk-one"}, dots},
		{"explicit dots", Task{Lane: "dots", Source: "dots", SourceRef: "hk-two", TargetService: &dots}, dots},
		{"explicit duet", Task{Lane: "service-requests", Source: "dots", SourceRef: "hk-three", TargetService: &duet}, duet},
		{"relaned legacy", Task{Lane: "other", Source: "dots", SourceRef: "hk-four"}, ""},
		{"foreign source ref", Task{Lane: "dots", Source: "dots", SourceRef: "yt-five"}, ""},
		{"foreign source", Task{Lane: "dots", Source: "intake", SourceRef: "hk-six"}, ""},
	} {
		t.Run(tc.name, func(t *testing.T) {
			got, request := serviceRequestTarget(tc.task)
			if got != tc.want || request != (tc.want != "") {
				t.Fatalf("target=%q request=%v, want %q", got, request, tc.want)
			}
		})
	}
}

func serviceRequestRelanedRun(t *testing.T, s *Store) {
	ctx := t.Context()
	x, _ := serviceRequestFixture(t, s, "", "legacy")
	x = previousReleaseRow(t, s, x.ID, "dots", "")
	start := DotsReplyInput{TaskID: x.ID, Kind: "START", Body: "Starting", IdempotencyKey: "start", ExpectedUpdatedAt: &x.UpdatedAt}
	run, err := s.ReplyDots(ctx, "operator", "chatgpt", "dots", start)
	if err != nil {
		t.Fatal(err)
	}
	progress := DotsReplyInput{TaskID: x.ID, Kind: "PROGRESS", Body: "Found a lead", IdempotencyKey: "progress", RunToken: run.RunToken}
	if _, err := s.ReplyDots(ctx, "operator", "chatgpt", "dots", progress); err != nil {
		t.Fatal(err)
	}
	moveLegacyServiceRequestFixture(t, s, x.ID)
	if out, err := s.ReplyDots(ctx, "operator", "chatgpt", "dots", start); err != nil || !out.Duplicate || out.RunToken != run.RunToken {
		t.Fatalf("relaned legacy START replay=%+v err=%v", out, err)
	}
	if out, err := s.ReplyDots(ctx, "operator", "chatgpt", "dots", progress); err != nil || !out.Duplicate {
		t.Fatalf("relaned legacy PROGRESS replay=%+v err=%v", out, err)
	}
	if _, err := s.ReplyDots(ctx, "operator", "chatgpt", "duet", start); err == nil || err.Error() != "invalid dots request task" {
		t.Fatalf("cross-service replay: %v", err)
	}
	progress.IdempotencyKey = "new-progress"
	if _, err := s.ReplyDots(ctx, "operator", "chatgpt", "dots", progress); err == nil || err.Error() != "invalid dots request task" {
		t.Fatalf("new reply after relane: %v", err)
	}
	if _, err := s.TransitionTaskWith(ctx, x.ID, TransitionInput{To: StateCompleted, By: "operator", Evidence: "Work completed"}); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReopenTask(ctx, x.ID, "operator", "reopen"); err != nil {
		t.Fatal(err)
	}
	if _, changed, err := s.RelaneTask(ctx, x.ID, "dots", "operator", "return", true); err != nil || !changed {
		t.Fatalf("return changed=%v err=%v", changed, err)
	}
	if _, err := s.ClaimTask(ctx, x.ID, "worker", "job", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ReplyDots(ctx, "operator", "chatgpt", "dots", progress); !errors.Is(err, ErrDotsRunTokenMismatch) {
		t.Fatalf("old run after reopening and reclaim: %v", err)
	}
}

// previousReleaseRow rewrites a request as the previous release stores it: in
// lane, with target, or with no target when target is empty. updated_at is left
// alone, as a migration leaves it.
func previousReleaseRow(t *testing.T, s *Store, id int64, lane, target string) Task {
	t.Helper()
	ctx := t.Context()
	// The store transaction assigns sync IDs to the rows created by MySQL triggers.
	tx, release, err := s.begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	defer tx.Rollback(ctx)
	if _, err := tx.Exec(ctx, s.q(
		`UPDATE tasks SET lane=$1,target_service=$2 WHERE id=$3`,
		`UPDATE tasks SET lane=?,target_service=? WHERE id=?`), lane, nullIfEmpty(target), id); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
	x, found, err := s.GetTask(ctx, id)
	if err != nil || !found {
		t.Fatalf("task %d found=%v err=%v", id, found, err)
	}
	return x
}

// moveLegacyServiceRequestFixture represents a row moved before relane refused legacy requests.
func moveLegacyServiceRequestFixture(t *testing.T, s *Store, id int64) {
	t.Helper()
	ctx := t.Context()
	// The store transaction assigns sync IDs to the rows created by MySQL triggers.
	tx, release, err := s.begin(ctx)
	if err != nil {
		t.Fatal(err)
	}
	defer release()
	defer tx.Rollback(ctx)

	if _, err := tx.Exec(ctx, s.q(
		`UPDATE tasks SET lane='other',target_service=NULL WHERE id=$1`,
		`UPDATE tasks SET lane='other',target_service=NULL WHERE id=?`), id); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(ctx); err != nil {
		t.Fatal(err)
	}
}

func serviceRequestLegacyRelaneRefused(t *testing.T, s *Store) {
	ctx := t.Context()
	task, _ := serviceRequestFixture(t, s, "", "legacy")
	previousReleaseRow(t, s, task.ID, "dots", "")
	before, found, err := s.GetTask(ctx, task.ID)
	if err != nil || !found {
		t.Fatalf("legacy task found=%v err=%v", found, err)
	}
	events, err := s.ListTaskEvents(ctx, task.ID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}

	if _, changed, err := s.RelaneTask(ctx, task.ID, "other", "operator", "move", true); changed || !errors.Is(err, ErrServiceRequestConflict) {
		t.Fatalf("legacy relane changed=%v err=%v, want %v", changed, err, ErrServiceRequestConflict)
	}

	after, found, err := s.GetTask(ctx, task.ID)
	if err != nil || !found || after.Lane != before.Lane || !after.UpdatedAt.Equal(before.UpdatedAt) {
		t.Fatalf("legacy task changed: before lane=%q updated_at=%v, after lane=%q updated_at=%v found=%v err=%v",
			before.Lane, before.UpdatedAt, after.Lane, after.UpdatedAt, found, err)
	}
	afterEvents, err := s.ListTaskEvents(ctx, task.ID, 0, 100)
	if err != nil || len(afterEvents) != len(events) {
		t.Fatalf("events before=%d after=%d err=%v", len(events), len(afterEvents), err)
	}
}

func serviceRequestLegacyRelaneRules(t *testing.T, s *Store) {
	ctx := t.Context()

	// A legacy open request relaned to dots stays in dots and writes nothing.
	open, _ := serviceRequestFixture(t, s, "", "legacy-open-same")
	previousReleaseRow(t, s, open.ID, "dots", "")
	before, found, err := s.GetTask(ctx, open.ID)
	if err != nil || !found {
		t.Fatalf("legacy open found=%v err=%v", found, err)
	}
	events, err := s.ListTaskEvents(ctx, open.ID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	got, changed, err := s.RelaneTask(ctx, open.ID, "dots", "operator", "same lane", true)
	if err != nil || changed || got.Lane != "dots" {
		t.Fatalf("legacy relane to dots=%+v changed=%v err=%v", got, changed, err)
	}
	after, found, err := s.GetTask(ctx, open.ID)
	if err != nil || !found || after.Lane != before.Lane || !after.UpdatedAt.Equal(before.UpdatedAt) {
		t.Fatalf("legacy open changed: before lane=%q updated_at=%v after lane=%q updated_at=%v found=%v err=%v",
			before.Lane, before.UpdatedAt, after.Lane, after.UpdatedAt, found, err)
	}
	afterEvents, err := s.ListTaskEvents(ctx, open.ID, 0, 100)
	if err != nil || len(afterEvents) != len(events) {
		t.Fatalf("events before=%d after=%d err=%v", len(events), len(afterEvents), err)
	}

	// A legacy settled request relaned to dots is terminal.
	settled, _ := serviceRequestFixture(t, s, "", "legacy-settled-same")
	previousReleaseRow(t, s, settled.ID, "dots", "")
	if _, err := s.CancelDotsRequest(ctx, settled.ID, "requester", DotsCancelInput{RequesterLane: "requester", Reason: "withdraw"}); err != nil {
		t.Fatal(err)
	}
	if _, changed, err := s.RelaneTask(ctx, settled.ID, "dots", "operator", "same lane", true); changed || !errors.Is(err, ErrTaskTerminal) {
		t.Fatalf("legacy settled relane changed=%v err=%v, want %v", changed, err, ErrTaskTerminal)
	}

	// A pre-#673 moved legacy row outside dots relaned back to its lane is unchanged.
	moved, _ := serviceRequestFixture(t, s, "", "legacy-moved-other")
	moveLegacyServiceRequestFixture(t, s, moved.ID)
	beforeMoved, found, err := s.GetTask(ctx, moved.ID)
	if err != nil || !found || beforeMoved.Lane != "other" {
		t.Fatalf("moved fixture=%+v found=%v err=%v", beforeMoved, found, err)
	}
	movedEvents, err := s.ListTaskEvents(ctx, moved.ID, 0, 100)
	if err != nil {
		t.Fatal(err)
	}
	if got, changed, err := s.RelaneTask(ctx, moved.ID, "other", "operator", "same lane", true); err != nil || changed || got.Lane != "other" {
		t.Fatalf("moved relane to current lane=%+v changed=%v err=%v", got, changed, err)
	}
	afterMoved, found, err := s.GetTask(ctx, moved.ID)
	if err != nil || !found || afterMoved.Lane != beforeMoved.Lane || !afterMoved.UpdatedAt.Equal(beforeMoved.UpdatedAt) {
		t.Fatalf("moved row changed: before lane=%q updated_at=%v after lane=%q updated_at=%v found=%v err=%v",
			beforeMoved.Lane, beforeMoved.UpdatedAt, afterMoved.Lane, afterMoved.UpdatedAt, found, err)
	}
	afterMovedEvents, err := s.ListTaskEvents(ctx, moved.ID, 0, 100)
	if err != nil || len(afterMovedEvents) != len(movedEvents) {
		t.Fatalf("moved events before=%d after=%d err=%v", len(movedEvents), len(afterMovedEvents), err)
	}

	// A targeted request relaned to its own lane is still refused first.
	targeted, _ := serviceRequestFixture(t, s, "duet", "targeted-own-lane")
	if _, changed, err := s.RelaneTask(ctx, targeted.ID, targeted.Lane, "operator", "same lane", true); changed || !errors.Is(err, ErrServiceRequestConflict) {
		t.Fatalf("targeted own-lane relane changed=%v err=%v, want %v", changed, err, ErrServiceRequestConflict)
	}
}
