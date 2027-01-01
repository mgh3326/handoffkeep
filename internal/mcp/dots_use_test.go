package mcp

import (
	"bytes"
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/handoffkeep/internal/api"
	"github.com/mgh3326/handoffkeep/internal/store"
	sdktrace "go.opentelemetry.io/otel/sdk/trace"
	"go.opentelemetry.io/otel/sdk/trace/tracetest"
)

// dotsUseResult files one request for service, starts it, asks a plain
// question and sends its RESULT, which completes the request.
func dotsUseResult(t *testing.T, st *store.Store, service, title string) (store.Task, store.DotsResult) {
	t.Helper()
	ctx := context.Background()
	request, err := st.CreateDotsRequest(ctx, "caller", store.DotsRequestInput{Title: title, Body: "Investigate.", RequesterLane: "requester", TargetService: service})
	if err != nil {
		t.Fatal(err)
	}
	reply := func(in store.DotsReplyInput) store.DotsReplyResult {
		t.Helper()
		in.TaskID = request.ID
		out, err := st.ReplyDots(ctx, "operator:test@example.com", "chatgpt", service, in)
		if err != nil {
			t.Fatalf("%s %s: %v", service, in.Kind, err)
		}
		return out
	}
	started := reply(store.DotsReplyInput{Kind: "START", Body: "starting", IdempotencyKey: "start", ExpectedUpdatedAt: &request.UpdatedAt})
	reply(store.DotsReplyInput{Kind: "QUESTION", Body: "which one?", IdempotencyKey: "question", RunToken: started.RunToken})
	reply(store.DotsReplyInput{Kind: "RESULT", Body: "done", IdempotencyKey: "result", RunToken: started.RunToken})
	task, found, err := st.GetTask(ctx, request.ID)
	if err != nil || !found || task.State != store.StateCompleted {
		t.Fatalf("request = %+v found=%t err=%v, want settled", task, found, err)
	}
	results, err := st.ListDotsResults(ctx, request.ID, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range results {
		if r.Kind == "RESULT" {
			return task, r
		}
	}
	t.Fatalf("no RESULT row in %+v", results)
	return store.Task{}, store.DotsResult{}
}

// dotsUseQuiet is what recording a use must leave alone.
func dotsUseQuiet(t *testing.T, db *sql.DB, st *store.Store, taskID int64) string {
	t.Helper()
	task, _, err := st.GetTask(context.Background(), taskID)
	if err != nil {
		t.Fatal(err)
	}
	var open, notices, events int
	if err := db.QueryRowContext(t.Context(), `SELECT
		(SELECT COUNT(*) FROM dots_results WHERE task_id=? AND kind='QUESTION' AND answered_at IS NULL),
		(SELECT COUNT(*) FROM notification_outbox),
		(SELECT COUNT(*) FROM task_events WHERE task_id=?)`, taskID, taskID).Scan(&open, &notices, &events); err != nil {
		t.Fatal(err)
	}
	return fmt.Sprintf("state=%s updated=%s claimed=%s awaiting=%t open=%d notices=%d events=%d",
		task.State, task.UpdatedAt.UTC().Format(time.RFC3339Nano), task.ClaimedBy, task.AwaitingDecision, open, notices, events)
}

// dotsUseLines are the use lines on a task, oldest first, as author: body.
func dotsUseLines(t *testing.T, st *store.Store, taskID int64) []string {
	t.Helper()
	comments, err := st.ListTaskComments(context.Background(), taskID, 0, store.TaskCommentListMax)
	if err != nil {
		t.Fatal(err)
	}
	out := []string{}
	for _, c := range comments {
		if strings.HasPrefix(c.Body, "[사용 결과]") {
			out = append(out, c.Author+": "+c.Body)
		}
	}
	return out
}

func dotsRecent(t *testing.T, st *store.Store, ctx context.Context, service string) []store.DotsResultUse {
	t.Helper()
	o := operatorTools{service: api.Service{Store: st}, principal: principal{Service: service}}
	var out struct {
		Recent []store.DotsResultUse `json:"recent_results"`
	}
	if err := json.Unmarshal([]byte(dotsInboxText(t, o, ctx, dotsInboxInput{})), &out); err != nil {
		t.Fatal(err)
	}
	return out.Recent
}

func TestDotsAdoptionWritesOneLinePerState(t *testing.T) {
	st, db := newOperatorStoreWithPool(t)
	ctx := context.Background()
	_, other := dotsUseResult(t, st, "dots", "replacement")
	pr := "https://github.com/example/repo/pull/1"
	for _, tc := range []struct {
		in   store.DotsAdoptionInput
		want string
	}{
		{store.DotsAdoptionInput{State: store.DotsAdoptionAccepted, Ref: pr, Note: "표를 그대로 옮겼습니다"}, "[사용 결과] 사용함 · " + pr + " · 표를 그대로 옮겼습니다"},
		{store.DotsAdoptionInput{State: store.DotsAdoptionPartial, Ref: "hk:task/1"}, "[사용 결과] 일부 사용 · hk:task/1"},
		{store.DotsAdoptionInput{State: store.DotsAdoptionRejected, Note: "범위가 달랐습니다"}, "[사용 결과] 사용 안 함 · 범위가 달랐습니다"},
		{store.DotsAdoptionInput{State: store.DotsAdoptionSuperseded, SupersededBy: other.ID}, "[사용 결과] 다른 결과로 대체"},
	} {
		task, result := dotsUseResult(t, st, "dots", tc.in.State)
		before := dotsUseQuiet(t, db, st, task.ID)
		if !strings.Contains(before, "open=1 ") {
			t.Fatalf("no open question to leave alone: %s", before)
		}
		if _, changed, err := st.SetDotsAdoption(ctx, result.ID, "reviewer", tc.in); err != nil || !changed {
			t.Fatalf("%s: changed=%t err=%v", tc.in.State, changed, err)
		}
		if got := dotsUseLines(t, st, task.ID); len(got) != 1 || got[0] != "reviewer: "+tc.want {
			t.Fatalf("%s lines = %q, want %q", tc.in.State, got, tc.want)
		}
		if after := dotsUseQuiet(t, db, st, task.ID); after != before {
			t.Fatalf("%s changed the request:\nbefore %s\nafter  %s", tc.in.State, before, after)
		}
	}
}

func TestDotsAdoptionRepeatAndChangedNote(t *testing.T) {
	st := newOperatorStore(t)
	ctx := context.Background()
	task, result := dotsUseResult(t, st, "dots", "repeat")
	in := store.DotsAdoptionInput{State: store.DotsAdoptionAccepted, Ref: "hk:task/1", Note: "first"}
	record := func(in store.DotsAdoptionInput, wantChanged bool, wantLines int) {
		t.Helper()
		_, changed, err := st.SetDotsAdoption(ctx, result.ID, "reviewer", in)
		if err != nil || changed != wantChanged {
			t.Fatalf("%+v: changed=%t err=%v, want changed=%t", in, changed, err, wantChanged)
		}
		if got := dotsUseLines(t, st, task.ID); len(got) != wantLines {
			t.Fatalf("%+v: lines = %q, want %d", in, got, wantLines)
		}
	}
	record(in, true, 1)
	record(in, false, 1)
	silent := in
	silent.Note = ""
	record(silent, false, 1)
	in.Note = "second"
	record(in, true, 2)
	record(in, false, 2)

	recent := dotsRecent(t, st, ctx, "dots")
	if len(recent) != 1 {
		t.Fatalf("recent = %+v", recent)
	}
	got := recent[0]
	if got.TaskID != task.ID || got.Title != "repeat" || got.ResultID != result.ID || !got.CreatedAt.Equal(result.CreatedAt) ||
		got.State != store.DotsAdoptionAccepted || got.Ref != "hk:task/1" || got.Line != "[사용 결과] 사용함 · hk:task/1 · second" || got.RecordedAt == nil {
		t.Fatalf("recent = %+v", got)
	}
	// The comment id in the request's refs survives a later read of the task
	// and names the newest line.
	stored, _, err := st.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	comments, err := st.ListTaskComments(ctx, task.ID, 0, store.TaskCommentListMax)
	if err != nil {
		t.Fatal(err)
	}
	if want := comments[len(comments)-1].ID; len(stored.Refs.DotsUse) != 1 || stored.Refs.DotsUse[result.ID] != want {
		t.Fatalf("refs.dots_use = %v, want %d:%d", stored.Refs.DotsUse, result.ID, want)
	}
}

// Each result of one request keeps its own comment id.
func TestDotsAdoptionKeepsOneCommentPerResult(t *testing.T) {
	st := newOperatorStore(t)
	ctx := context.Background()
	task, result := dotsUseResult(t, st, "dots", "two rows")
	results, err := st.ListDotsResults(ctx, task.ID, "", 0)
	if err != nil || len(results) != 2 {
		t.Fatalf("results = %+v err=%v", results, err)
	}
	for _, r := range results {
		if _, _, err := st.SetDotsAdoption(ctx, r.ID, "reviewer", store.DotsAdoptionInput{State: store.DotsAdoptionRejected, Note: r.Kind}); err != nil {
			t.Fatal(err)
		}
	}
	stored, _, err := st.GetTask(ctx, task.ID)
	if err != nil {
		t.Fatal(err)
	}
	if len(stored.Refs.DotsUse) != 2 || stored.Refs.DotsUse[result.ID] == 0 {
		t.Fatalf("refs.dots_use = %v", stored.Refs.DotsUse)
	}
	if recent := dotsRecent(t, st, ctx, "dots"); len(recent) != 1 || recent[0].Line != "[사용 결과] 사용 안 함 · RESULT" {
		t.Fatalf("recent = %+v", recent)
	}
}

func TestAgentInboxRecentResultsAreTheServicesOwn(t *testing.T) {
	st := newOperatorStore(t)
	ctx := context.Background()
	_, dots := dotsUseResult(t, st, "dots", "for dots")
	_, duet := dotsUseResult(t, st, "duet", "for duet")
	if _, _, err := st.SetDotsAdoption(ctx, duet.ID, "reviewer", store.DotsAdoptionInput{State: store.DotsAdoptionRejected}); err != nil {
		t.Fatal(err)
	}
	for service, want := range map[string]int64{"dots": dots.ID, "duet": duet.ID} {
		if got := dotsRecent(t, st, ctx, service); len(got) != 1 || got[0].ResultID != want {
			t.Fatalf("%s sees %+v, want only result %d", service, got, want)
		}
	}
	if got := dotsRecent(t, st, ctx, "muse"); len(got) != 0 {
		t.Fatalf("muse sees %+v", got)
	}
}

func TestDotsAdoptionNoteRefusals(t *testing.T) {
	st := newOperatorStore(t)
	ctx := context.Background()
	task, result := dotsUseResult(t, st, "dots", "notes")
	srv := httptest.NewServer(api.Server{Service: api.Service{Store: st}, Tokens: api.Tokens{"reviewer": "rev-token"}}.Handler())
	defer srv.Close()
	post := func(body map[string]any) (int, string) {
		t.Helper()
		raw, err := json.Marshal(body)
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodPost, srv.URL+"/v1/dots/results/"+strconv.FormatInt(result.ID, 10)+"/adoption", bytes.NewReader(raw))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer rev-token")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		defer res.Body.Close()
		out, err := io.ReadAll(res.Body)
		if err != nil {
			t.Fatal(err)
		}
		return res.StatusCode, string(out)
	}
	for name, tc := range map[string]struct{ note, code string }{
		"301 characters": {strings.Repeat("가", 301), "invalid_context"},
		"line break":     {"one\ntwo", "invalid_context"},
		"line separator": {"one\u2028two", "invalid_context"},
		"secret":         {"ghp_" + strings.Repeat("a", 36), "secret_like_content"},
	} {
		status, body := post(map[string]any{"state": "rejected", "note": tc.note})
		if status != http.StatusBadRequest || !strings.Contains(body, `"error":"`+tc.code+`"`) {
			t.Fatalf("%s: status=%d body=%s", name, status, body)
		}
	}
	results, err := st.ListDotsResults(ctx, task.ID, "", 0)
	if err != nil {
		t.Fatal(err)
	}
	for _, r := range results {
		if r.AdoptionState != store.DotsAdoptionPending {
			t.Fatalf("a refused note recorded the use: %+v", r)
		}
	}
	if got := dotsUseLines(t, st, task.ID); len(got) != 0 {
		t.Fatalf("a refused note wrote %q", got)
	}
	// An old client sends no note and gets the line without one.
	if status, body := post(map[string]any{"state": "rejected"}); status != http.StatusOK || !strings.Contains(body, `"changed":true`) {
		t.Fatalf("no note: status=%d body=%s", status, body)
	}
	long := strings.Repeat("가", 300)
	if status, body := post(map[string]any{"state": "rejected", "note": long}); status != http.StatusOK {
		t.Fatalf("300 characters: status=%d body=%s", status, body)
	}
	want := []string{"reviewer: [사용 결과] 사용 안 함", "reviewer: [사용 결과] 사용 안 함 · " + long}
	if got := dotsUseLines(t, st, task.ID); len(got) != 2 || got[0] != want[0] || got[1] != want[1] {
		t.Fatalf("lines = %q", got)
	}
}

// A result with no task has nowhere to write a line and is recorded as before.
func TestDotsAdoptionWithoutTask(t *testing.T) {
	st, db := newOperatorStoreWithPool(t)
	ctx := context.Background()
	res, err := db.ExecContext(ctx, `INSERT INTO dots_results(document_key,comment_id,issue_uuid,issue_identifier,kind,artefact_sha256,routed_lane,created_at,updated_at)
		VALUES('k','c','u','ZZZ-1','RESULT',?,'lane',UTC_TIMESTAMP(6),UTC_TIMESTAMP(6))`, strings.Repeat("0", 64))
	if err != nil {
		t.Fatal(err)
	}
	id, err := res.LastInsertId()
	if err != nil {
		t.Fatal(err)
	}
	in := store.DotsAdoptionInput{State: store.DotsAdoptionRejected}
	if _, changed, err := st.SetDotsAdoption(ctx, id, "reviewer", in); err != nil || !changed {
		t.Fatalf("changed=%t err=%v", changed, err)
	}
	in.Note = "nowhere to keep this"
	if _, changed, err := st.SetDotsAdoption(ctx, id, "reviewer", in); err != nil || changed {
		t.Fatalf("repeat with a note: changed=%t err=%v", changed, err)
	}
	var comments int
	if err := db.QueryRowContext(ctx, `SELECT COUNT(*) FROM task_comments`).Scan(&comments); err != nil || comments != 0 {
		t.Fatalf("comments = %d err=%v", comments, err)
	}
	if _, _, err := st.SetDotsAdoption(ctx, id+1, "reviewer", in); !errors.Is(err, store.ErrDotsResultNotFound) {
		t.Fatalf("missing result: %v", err)
	}
}

func TestAgentInboxRecentResultsBoundAndStatements(t *testing.T) {
	st, db := newOperatorStoreWithPool(t)
	ctx := context.Background()
	record := func(id int64) {
		t.Helper()
		if _, _, err := st.SetDotsAdoption(ctx, id, "reviewer", store.DotsAdoptionInput{State: store.DotsAdoptionRejected}); err != nil {
			t.Fatal(err)
		}
	}
	statements := func() (int, []store.DotsResultUse) {
		t.Helper()
		exporter := tracetest.NewInMemoryExporter()
		provider := sdktrace.NewTracerProvider(sdktrace.WithSyncer(exporter))
		spanCtx, span := provider.Tracer("dots-test").Start(ctx, "agent_inbox")
		recent := dotsRecent(t, st, spanCtx, "dots")
		span.End()
		n := 0
		for _, ended := range exporter.GetSpans() {
			for _, attr := range ended.Attributes {
				if attr.Key == "db.query.text" {
					n++
				}
			}
		}
		return n, recent
	}
	var ids []int64
	add := func(n int) {
		t.Helper()
		for range n {
			_, result := dotsUseResult(t, st, "dots", "result "+strconv.Itoa(len(ids)))
			ids = append(ids, result.ID)
		}
	}
	add(1)
	record(ids[0])
	one, recent := statements()
	if len(recent) != 1 || one == 0 {
		t.Fatalf("recent = %+v statements = %d", recent, one)
	}

	add(23)
	// ids[1] is used after ids[2], so it comes first; ids[3] is older than 30
	// days and leaves the list although a use is recorded for it.
	record(ids[3])
	record(ids[2])
	record(ids[1])
	if _, err := db.ExecContext(ctx, `UPDATE dots_results SET created_at=? WHERE id=?`, time.Now().UTC().Add(-31*24*time.Hour), ids[3]); err != nil {
		t.Fatal(err)
	}
	many, recent := statements()
	if many != one {
		t.Fatalf("statements grew with the rows: %d for one, %d for %d", one, many, len(recent))
	}
	if len(recent) != 20 {
		t.Fatalf("len(recent) = %d, want 20", len(recent))
	}
	// Used results first, newest use first; then the rest, newest first.
	want := []int64{ids[1], ids[2], ids[0], ids[23], ids[22]}
	for i, id := range want {
		if recent[i].ResultID != id {
			t.Fatalf("recent[%d] = %d, want %d", i, recent[i].ResultID, id)
		}
	}
	for _, x := range recent {
		used := x.ResultID == ids[0] || x.ResultID == ids[1] || x.ResultID == ids[2]
		if x.ResultID == ids[3] || used != (x.Line != "") || used != (x.RecordedAt != nil) {
			t.Fatalf("entry = %+v", x)
		}
	}
}
