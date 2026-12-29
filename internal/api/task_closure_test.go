package api

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"testing"

	"github.com/mgh3326/handoffkeep/internal/store"
)

func TestTaskTransitionClosureAPI(t *testing.T) {
	h, st := relaneAPIServer(t)
	for _, tc := range []struct {
		kind, body string
		status     int
		code       string
	}{
		{"decide", `{"to":"completed","evidence":"https://example.com/r"}`, http.StatusOK, ""},
		{"decide", `{"to":"completed"}`, http.StatusBadRequest, "closure_invalid"},
		{"fix", `{"to":"completed","evidence":"https://example.com/r"}`, http.StatusOK, ""},
		{"decide", `{"to":"completed","closure":"unknown","evidence":"https://example.com/r"}`, http.StatusBadRequest, "closure_invalid"},
	} {
		x, err := st.CreateTask(t.Context(), store.Task{Lane: relaneLane(t, "closure"), Title: "closure", Kind: tc.kind, CreatedBy: "tester", Project: &apiTestProject})
		if err != nil {
			t.Fatal(err)
		}
		req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, fmt.Sprintf("%s/v1/tasks/%d/transition", h.URL, x.ID), bytes.NewBufferString(tc.body))
		if err != nil {
			t.Fatal(err)
		}
		req.Header.Set("Authorization", "Bearer tok")
		req.Header.Set("Content-Type", "application/json")
		res, err := http.DefaultClient.Do(req)
		if err != nil {
			t.Fatal(err)
		}
		var out struct {
			Error  string         `json:"error"`
			Reason string         `json:"reason"`
			Refs   store.TaskRefs `json:"refs"`
		}
		err = json.NewDecoder(res.Body).Decode(&out)
		res.Body.Close()
		if err != nil {
			t.Fatal(err)
		}
		if res.StatusCode != tc.status || out.Error != tc.code {
			t.Fatalf("status=%d out=%+v", res.StatusCode, out)
		}
		if tc.code == "closure_invalid" && out.Reason == "" {
			t.Fatal("missing reason")
		}
		if tc.status == http.StatusOK && (out.Refs.Closure == nil || out.Refs.Closure.Type != "resolved") {
			t.Fatalf("refs=%+v", out.Refs)
		}
	}
}

func TestTaskTransitionAPICannotMarkTaskCloseAutomatic(t *testing.T) {
	h, st := relaneAPIServer(t)
	x, err := st.CreateTask(t.Context(), store.Task{Lane: relaneLane(t, "auto-source"), Title: "source guard", Kind: "research", CreatedBy: "tester", Project: &apiTestProject})
	if err != nil {
		t.Fatal(err)
	}
	req, err := http.NewRequestWithContext(t.Context(), http.MethodPost, fmt.Sprintf("%s/v1/tasks/%d/transition", h.URL, x.ID), bytes.NewBufferString(`{"to":"completed","evidence":"hk:doc research/source-guard","source":"hk.task_close","source_ref":"job_ended/job-source-guard"}`))
	if err != nil {
		t.Fatal(err)
	}
	req.Header.Set("Authorization", "Bearer tok")
	req.Header.Set("Content-Type", "application/json")
	res, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	res.Body.Close()
	if res.StatusCode != http.StatusBadRequest {
		t.Fatalf("status=%d, want %d for store-only source fields", res.StatusCode, http.StatusBadRequest)
	}
	got, found, err := st.GetTask(t.Context(), x.ID)
	events, eventErr := st.ListTaskEvents(t.Context(), x.ID, 0, 10)
	if err != nil || !found || got.State != store.StateUnstarted || eventErr != nil || len(events) != 0 {
		t.Fatalf("task after rejected automatic-source request = %+v found=%t events=%+v err=%v event_err=%v, want unchanged with no event", got, found, events, err, eventErr)
	}
}
