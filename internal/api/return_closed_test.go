package api

import (
	"context"
	"fmt"
	"net/http"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/handoffkeep/internal/store"
)

// returnClosedTask creates a claimed task with an implements change for prn.
// With closed set, the change is closed while the task is away from reviewing
// and the task is put back in reviewing so the route has a task to return.
func returnClosedTask(t *testing.T, st *store.Store, prn int, closed bool, title string) store.Task {
	t.Helper()
	ctx := context.Background()
	x := relaneAPITask(t, st, relaneLane(t, "return-closed"), title)
	x, err := st.ClaimTask(ctx, x.ID, "seed-worker", "seed-job", "")
	if err != nil {
		t.Fatal(err)
	}
	pr := fmt.Sprintf("https://github.com/example/app/pull/%d", prn)
	if _, err := st.ApplyTaskSourceEvent(ctx, store.TaskSourceEvent{Source: store.SourceMergewakePR, SourceRef: pr, TaskID: x.ID, PR: pr}); err != nil {
		t.Fatal(err)
	}
	if !closed {
		return x
	}
	if _, err := st.TransitionTask(ctx, x.ID, store.StateDeveloping, "tester", "setup", nil, ""); err != nil {
		t.Fatal(err)
	}
	if _, err := st.ApplyChangeState(ctx, store.ChangeRef{Repo: "example/app", PR: prn}, store.ChangeStateWrite{
		HeadSHA: strings.Repeat("a", 40), State: store.ChangeClosed, ObservedAt: time.Now().UTC(), Source: "poll",
	}); err != nil {
		t.Fatal(err)
	}
	x, err = st.TransitionTask(ctx, x.ID, store.StateReviewing, "tester", "ready for review", nil, "")
	if err != nil {
		t.Fatal(err)
	}
	return x
}

// TestTaskReturnClosedAPI (hk 9492 acceptance 1, 2): a reviewing task with only
// closed implements changes returns to unstarted with its claim cleared and
// the reason in the transition note; an open implements change or a task not
// in reviewing stays unchanged with returned:false, an empty reason is 400
// invalid_context and an unknown task is 404 not_found.
func TestTaskReturnClosedAPI(t *testing.T) {
	h, st := relaneAPIServer(t)
	ctx := context.Background()

	closed := returnClosedTask(t, st, 9421, true, "closed PR task")
	const reason = "PR closed unmerged"
	code, out := projectRequest(t, h.URL, http.MethodPost, fmt.Sprintf("/v1/tasks/%d/return-closed", closed.ID), "tok", map[string]any{"reason": reason})
	if code != http.StatusOK || out["returned"] != true {
		t.Fatalf("closing return: code=%d body=%v", code, out)
	}
	got, ok, err := st.GetTask(ctx, closed.ID)
	if err != nil || !ok {
		t.Fatalf("reread returned task: ok=%t err=%v", ok, err)
	}
	if got.State != store.StateUnstarted || got.ClaimedBy != "" || got.Refs.JobID != "" || len(got.Events) == 0 {
		t.Fatalf("returned task: state=%s claim=%q refs=%+v events=%d", got.State, got.ClaimedBy, got.Refs, len(got.Events))
	}
	last := got.Events[len(got.Events)-1]
	if last.From != store.StateReviewing || last.To != store.StateUnstarted || last.By != "tester" || !strings.Contains(last.Note, reason) {
		t.Fatalf("return event: from=%q to=%q by=%q note=%q", last.From, last.To, last.By, last.Note)
	}
	bodyTask, _ := out["task"].(map[string]any)
	bodyClaim, _ := bodyTask["claimed_by"].(string)
	if bodyTask == nil || bodyTask["state"] != store.StateUnstarted || bodyClaim != "" {
		t.Fatalf("response task: %v", bodyTask)
	}

	open := returnClosedTask(t, st, 9422, false, "open PR task")
	before, _, err := st.GetTask(ctx, open.ID)
	if err != nil {
		t.Fatal(err)
	}
	code, out = projectRequest(t, h.URL, http.MethodPost, fmt.Sprintf("/v1/tasks/%d/return-closed", open.ID), "tok", map[string]any{"reason": reason})
	if code != http.StatusOK || out["returned"] != false {
		t.Fatalf("open change return: code=%d body=%v", code, out)
	}
	after, _, err := st.GetTask(ctx, open.ID)
	if err != nil {
		t.Fatal(err)
	}
	if after.State != store.StateReviewing || after.ClaimedBy != before.ClaimedBy || len(after.Events) != len(before.Events) {
		t.Fatalf("open change task moved: state=%s claim=%q events %d -> %d", after.State, after.ClaimedBy, len(before.Events), len(after.Events))
	}

	notReviewing := relaneAPITask(t, st, relaneLane(t, "return-closed"), "not reviewing")
	beforeOther, _, err := st.GetTask(ctx, notReviewing.ID)
	if err != nil {
		t.Fatal(err)
	}
	code, out = projectRequest(t, h.URL, http.MethodPost, fmt.Sprintf("/v1/tasks/%d/return-closed", notReviewing.ID), "tok", map[string]any{"reason": reason})
	if code != http.StatusOK || out["returned"] != false {
		t.Fatalf("not reviewing return: code=%d body=%v", code, out)
	}
	if reread, _, err := st.GetTask(ctx, notReviewing.ID); err != nil || reread.State != beforeOther.State || len(reread.Events) != len(beforeOther.Events) {
		t.Fatalf("not reviewing task changed: state=%s err=%v", reread.State, err)
	}

	for _, body := range []map[string]any{{}, {"reason": ""}, {"reason": "  \n"}} {
		code, out = projectRequest(t, h.URL, http.MethodPost, fmt.Sprintf("/v1/tasks/%d/return-closed", closed.ID), "tok", body)
		if code != http.StatusBadRequest || out["error"] != "invalid_context" {
			t.Fatalf("empty reason %v: code=%d body=%v", body, code, out)
		}
	}
	code, out = projectRequest(t, h.URL, http.MethodPost, "/v1/tasks/999999999999/return-closed", "tok", map[string]any{"reason": reason})
	if code != http.StatusNotFound || out["error"] != "not_found" {
		t.Fatalf("unknown task: code=%d body=%v", code, out)
	}
}
