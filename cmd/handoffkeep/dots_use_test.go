package main

import (
	"context"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/handoffkeep/internal/api"
	"github.com/mgh3326/handoffkeep/internal/store"
)

type requestAnswer struct {
	Task    store.Task          `json:"task"`
	Without *[]resultWithoutUse `json:"results_without_use"`
}

func decodeRequestAnswer(t *testing.T, out string) requestAnswer {
	t.Helper()
	var answer requestAnswer
	if err := json.Unmarshal([]byte(out), &answer); err != nil {
		t.Fatalf("output is not JSON: %v: %s", err, out)
	}
	return answer
}

// agents request lists the requester lane's results that are older than a day,
// younger than 30 and have no recorded use, and agents adopt records one.
func TestAgentsRequestListsResultsWithoutUse(t *testing.T) {
	url := databases.Database(t)
	ctx := context.Background()
	st, err := store.Open(ctx, url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	db := openTestDB(t, url)
	h := httptest.NewServer(api.Server{Service: api.Service{Store: st}, Tokens: api.Tokens{"desk": "tok"}}.Handler())
	t.Cleanup(h.Close)

	result := func(lane string, age time.Duration) int64 {
		t.Helper()
		request, err := st.CreateDotsRequest(ctx, "caller", store.DotsRequestInput{Title: "Research", Body: "Investigate.", RequesterLane: lane, TargetService: "duet"})
		if err != nil {
			t.Fatal(err)
		}
		in := store.DotsReplyInput{TaskID: request.ID, Kind: "START", Body: "starting", IdempotencyKey: "start", ExpectedUpdatedAt: &request.UpdatedAt}
		started, err := st.ReplyDots(ctx, "operator:test@example.com", "chatgpt", "duet", in)
		if err != nil {
			t.Fatal(err)
		}
		in = store.DotsReplyInput{TaskID: request.ID, Kind: "RESULT", Body: "done", IdempotencyKey: "result", RunToken: started.RunToken}
		if _, err := st.ReplyDots(ctx, "operator:test@example.com", "chatgpt", "duet", in); err != nil {
			t.Fatal(err)
		}
		results, err := st.ListDotsResults(ctx, request.ID, "", 0)
		if err != nil || len(results) != 1 {
			t.Fatalf("results = %+v err=%v", results, err)
		}
		// The age of a result is not something a caller can set.
		if _, err := db.ExecContext(ctx, `UPDATE dots_results SET created_at=? WHERE id=?`, time.Now().UTC().Add(-age), results[0].ID); err != nil {
			t.Fatal(err)
		}
		return results[0].ID
	}
	day := 24 * time.Hour
	var due []int64
	for i := range 6 {
		due = append(due, result("desk", time.Duration(10-i)*day))
	}
	result("desk", time.Hour)
	result("desk", 31*day)
	result("other", 2*day)

	request := func() []resultWithoutUse {
		t.Helper()
		out, err := runAgainst(h, "agents", "request", "--agent", "duet", "--work", "research", "--needs", "none", "--title", "Next", "--body", "Please investigate", "--requester-lane", "desk")
		if err != nil {
			t.Fatal(err)
		}
		answer := decodeRequestAnswer(t, out)
		if answer.Task.ID == 0 || answer.Without == nil {
			t.Fatalf("output = %s", out)
		}
		return *answer.Without
	}
	rows := request()
	if len(rows) != 5 {
		t.Fatalf("results_without_use = %+v, want 5", rows)
	}
	// Newest first: the oldest of the six is the one left out.
	for i, row := range rows {
		want := due[5-i]
		command := "handoffkeep agents adopt " + strconv.FormatInt(want, 10) + " --state <accepted|partially_used|rejected> --ref <ref> --note <note>"
		if row.ResultID != want || row.Record != command || row.State != store.DotsAdoptionPending || row.TaskID == 0 {
			t.Fatalf("row %d = %+v, want result %d", i, row, want)
		}
	}
	for _, id := range due {
		if _, err := runAgainst(h, "agents", "adopt", strconv.FormatInt(id, 10), "--state", "rejected", "--note", "범위 밖이었습니다"); err != nil {
			t.Fatal(err)
		}
	}
	if rows := request(); len(rows) != 0 {
		t.Fatalf("results_without_use after recording = %+v", rows)
	}
}

// A server without the query still takes the request; the field is left out.
func TestAgentsRequestWithoutTheResultsQuery(t *testing.T) {
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Content-Type", "application/json")
		if r.Method == http.MethodGet {
			w.WriteHeader(http.StatusBadRequest)
			_, _ = io.WriteString(w, `{"error":"invalid_context"}`)
			return
		}
		w.WriteHeader(http.StatusCreated)
		_, _ = io.WriteString(w, `{"task":{"id":5,"lane":"dots"}}`)
	}))
	t.Cleanup(h.Close)
	out, err := runAgainst(h, "agents", "request", "--agent", "duet", "--work", "research", "--needs", "none", "--title", "T", "--body", "B", "--requester-lane", "desk", "--project", "p")
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(out, `"id":5`) || strings.Contains(out, "results_without_use") {
		t.Fatalf("output = %s", out)
	}
}

func TestAgentsAdoptSendsTheNote(t *testing.T) {
	h, seen := agentServer(t)
	if _, err := runAgainst(h, "agents", "adopt", "7", "--note", "한 건만 사용", "--state", "rejected"); err != nil {
		t.Fatal(err)
	}
	if _, err := runAgainst(h, "agents", "adopt", "7", "--state", "rejected"); err != nil {
		t.Fatal(err)
	}
	if len(*seen) != 2 || string((*seen)[0].Body["note"]) != `"한 건만 사용"` {
		t.Fatalf("requests = %+v", *seen)
	}
	if _, present := (*seen)[1].Body["note"]; present {
		t.Fatalf("no --note still sent one: %+v", (*seen)[1].Body)
	}
}
