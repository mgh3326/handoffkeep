package mcp

import (
	"context"
	"encoding/json"
	"fmt"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/mgh3326/handoffkeep/internal/api"
	"github.com/mgh3326/handoffkeep/internal/store"
	gmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

type decisionAnswerBatchItemOut struct {
	RequestID string `json:"request_id"`
	OK        bool   `json:"ok"`
	Result    string `json:"result"`
	Task      struct {
		ID         int64  `json:"id"`
		State      string `json:"state"`
		ConsoleURL string `json:"console_url"`
	} `json:"task"`
	Error string `json:"error"`
}

type decisionAnswerBatchOut struct {
	Results  []decisionAnswerBatchItemOut `json:"results"`
	Answered int                          `json:"answered"`
	Refused  int                          `json:"refused"`
}

func taskIDInClause(ids []int64) (string, []any) {
	if len(ids) == 0 {
		return "1=0", nil
	}
	marks := strings.TrimSuffix(strings.Repeat("?,", len(ids)), ",")
	args := make([]any, len(ids))
	for i, id := range ids {
		args[i] = id
	}
	return "task_id IN (" + marks + ")", args
}

func batchDecisionRequest(t *testing.T, st *store.Store, title string, humanOnly bool) (store.Task, store.DecisionRequestResult) {
	t.Helper()
	task := newOperatorTask(t, st, title)
	res, err := st.RecordDecisionRequest(context.Background(), task.ID, "desk", store.DecisionRequestInput{
		Question: title + "?",
		Options: store.DecisionOptions{Options: []store.DecisionOption{
			{Key: "A", Label: "first", Recommended: true},
			{Key: "B", Label: "second"},
		}},
		DefaultAction: "hold", HumanOnly: humanOnly,
	})
	if err != nil {
		t.Fatal(err)
	}
	return task, res
}

func openBatchSession(t *testing.T, st *store.Store) *httptest.Server {
	t.Helper()
	srv := httptest.NewServer(HTTPHandler(api.Service{Store: st}, api.Tokens{"tester": "bearer-secret"}, nil, nil))
	t.Cleanup(srv.Close)
	return srv
}

// Three open requests are answered by one batch call in input order, each
// writing one mcp_write_audit row under tool decision_answer with key K/R.
func TestDecisionAnswerBatchAnswersOpenRequests(t *testing.T) {
	st, pool := newOperatorStoreWithPool(t)
	ctx := context.Background()
	var tasks []store.Task
	var ids []string
	for i := range 3 {
		task, res := batchDecisionRequest(t, st, fmt.Sprintf("batch open fixture %d", i), false)
		tasks = append(tasks, task)
		ids = append(ids, res.Request.ID)
	}
	srv := openBatchSession(t, st)
	session := connectMCP(t, srv.URL, map[string]string{"Authorization": "Bearer bearer-secret"})

	const batchKey = "batch-open-1"
	out := callTool[decisionAnswerBatchOut](t, session, "decision_answer_batch", map[string]any{
		"request_ids": ids, "option": "A", "note": "from batch", "idempotency_key": batchKey,
	})
	if out.Answered != 3 || out.Refused != 0 || len(out.Results) != 3 {
		t.Fatalf("batch out=%+v", out)
	}
	taskIDs := make([]int64, 0, len(tasks))
	for i, task := range tasks {
		taskIDs = append(taskIDs, task.ID)
		item := out.Results[i]
		if item.RequestID != ids[i] || !item.OK || item.Result != store.DecisionResultAnswered || item.Error != "" {
			t.Fatalf("item %d=%+v, want request_id %s", i, item, ids[i])
		}
		if item.Task.ID != task.ID || item.Task.ConsoleURL != taskURL(task.ID) {
			t.Fatalf("item %d task=%+v, want id %d", i, item.Task, task.ID)
		}
		got, found, err := st.GetTask(ctx, task.ID)
		if err != nil || !found {
			t.Fatalf("read task %d: found=%v err=%v", task.ID, found, err)
		}
		if item.Task.State != got.State {
			t.Fatalf("item %d state=%q, task state=%q", i, item.Task.State, got.State)
		}
		closed := got.Refs.DecisionRequest
		if closed == nil || closed.ID != ids[i] || closed.Status != store.DecisionRequestAnswered || closed.Resolution == nil || closed.Resolution.Option != "A" {
			t.Fatalf("task %d request=%+v", task.ID, closed)
		}
		var audits int
		key := batchKey + "/" + ids[i]
		if err := pool.QueryRowContext(ctx, `SELECT count(*) FROM mcp_write_audit WHERE tool='decision_answer' AND task_id=? AND idempotency_key=?`, task.ID, key).Scan(&audits); err != nil || audits != 1 {
			t.Fatalf("audit rows for task %d key %q=%d err=%v, want 1", task.ID, key, audits, err)
		}
	}
	var total int
	clause, args := taskIDInClause(taskIDs)
	if err := pool.QueryRowContext(ctx, `SELECT count(*) FROM mcp_write_audit WHERE tool='decision_answer' AND `+clause, args...).Scan(&total); err != nil || total != 3 {
		t.Fatalf("audit rows for batch tasks=%d err=%v, want 3", total, err)
	}
}

// A batch mixing an operator_only request, an already answered request and an
// open request returns one ok and two refused entries in input order, with the
// same error codes the single tool returns without provenance. The open one
// closes and the other two keep their state; the operator_only refusal is
// recorded as a dots attempt and the request stays open.
func TestDecisionAnswerBatchMixedOutcomesIndependent(t *testing.T) {
	st, pool := newOperatorStoreWithPool(t)
	ctx := context.Background()
	operatorTask, operatorReq := batchDecisionRequest(t, st, "batch mixed operator only", true)
	answeredTask, answeredReq := batchDecisionRequest(t, st, "batch mixed answered", false)
	openTask, openReq := batchDecisionRequest(t, st, "batch mixed open", false)
	session := writesSession(t, st)

	answer := callTool[answerOut](t, session, "decision_answer", map[string]any{"request_id": answeredReq.Request.ID, "option": "A"})
	if answer.Result != store.DecisionResultAnswered {
		t.Fatalf("setup answer=%+v", answer)
	}
	answeredText, answeredErr := toolText(t, session, "decision_answer", map[string]any{"request_id": answeredReq.Request.ID, "option": "B"})
	if !answeredErr || strings.TrimSpace(answeredText) == "" {
		t.Fatalf("single already-answered answer: isError=%v text=%q", answeredErr, answeredText)
	}
	operatorText, operatorErr := toolText(t, session, "decision_answer", map[string]any{"request_id": operatorReq.Request.ID, "option": "B"})
	if !operatorErr || !strings.Contains(operatorText, "operator_only_decision") {
		t.Fatalf("single operator-only answer: isError=%v text=%q", operatorErr, operatorText)
	}

	const mixedKey = "batch-mixed-1"
	ids := []string{operatorReq.Request.ID, answeredReq.Request.ID, openReq.Request.ID}
	batch := callTool[decisionAnswerBatchOut](t, session, "decision_answer_batch", map[string]any{
		"request_ids": ids, "option": "B", "idempotency_key": mixedKey,
	})
	if batch.Answered != 1 || batch.Refused != 2 || len(batch.Results) != 3 {
		t.Fatalf("batch out=%+v", batch)
	}
	if got := batch.Results[0]; got.RequestID != ids[0] || got.OK || got.Error != "operator_only_decision" || got.Error != strings.TrimSpace(operatorText) {
		t.Fatalf("operator_only item=%+v, single error=%q", got, operatorText)
	}
	if got := batch.Results[1]; got.RequestID != ids[1] || got.OK || got.Error != "decision_request_resolved" || got.Error != strings.TrimSpace(answeredText) {
		t.Fatalf("already-answered item=%+v, single error=%q", got, answeredText)
	}
	openItem := batch.Results[2]
	if openItem.RequestID != ids[2] || !openItem.OK || openItem.Result != store.DecisionResultAnswered || openItem.Task.ID != openTask.ID {
		t.Fatalf("open item=%+v", openItem)
	}

	gotOpen, found, err := st.GetTask(ctx, openTask.ID)
	if err != nil || !found {
		t.Fatalf("read open task: found=%v err=%v", found, err)
	}
	if req := gotOpen.Refs.DecisionRequest; req == nil || req.Status != store.DecisionRequestAnswered || req.Resolution == nil || req.Resolution.Option != "B" {
		t.Fatalf("open task request=%+v", gotOpen.Refs.DecisionRequest)
	}
	gotAnswered, found, err := st.GetTask(ctx, answeredTask.ID)
	if err != nil || !found {
		t.Fatalf("read answered task: found=%v err=%v", found, err)
	}
	if req := gotAnswered.Refs.DecisionRequest; req == nil || req.Status != store.DecisionRequestAnswered || req.Resolution == nil || req.Resolution.Option != "A" {
		t.Fatalf("answered task request=%+v", gotAnswered.Refs.DecisionRequest)
	}
	gotOperator, found, err := st.GetTask(ctx, operatorTask.ID)
	if err != nil || !found {
		t.Fatalf("read operator_only task: found=%v err=%v", found, err)
	}
	if req := gotOperator.Refs.DecisionRequest; req == nil || req.Status != store.DecisionRequestOpen || req.Resolution != nil {
		t.Fatalf("operator_only task request=%+v", gotOperator.Refs.DecisionRequest)
	}
	attempts, err := st.ListDecisionAttempts(ctx, operatorTask.ID, 10)
	if err != nil || len(attempts) != 2 {
		t.Fatalf("operator_only attempts=%+v err=%v, want the single and batch refusals", attempts, err)
	}
	for _, attempt := range attempts {
		if attempt.Result != "refused" || attempt.Channel != store.DecisionChannelDots {
			t.Fatalf("operator_only attempt=%+v", attempt)
		}
	}
	// The batch wrote one audit row per item, including its refusals, under
	// tool decision_answer and the per-request key.
	for _, id := range []string{operatorReq.Request.ID, answeredReq.Request.ID, openReq.Request.ID} {
		var audits int
		if err := pool.QueryRowContext(ctx, `SELECT count(*) FROM mcp_write_audit WHERE tool='decision_answer' AND idempotency_key=?`, mixedKey+"/"+id).Scan(&audits); err != nil || audits != 1 {
			t.Fatalf("audit rows for key %q=%d err=%v, want 1", mixedKey+"/"+id, audits, err)
		}
	}
}

// A batch retried with the same idempotency key returns the same results and
// writes no new audit rows.
func TestDecisionAnswerBatchRetryReplaysWithoutNewAudits(t *testing.T) {
	st, pool := newOperatorStoreWithPool(t)
	ctx := context.Background()
	task1, req1 := batchDecisionRequest(t, st, "batch replay fixture 1", false)
	task2, req2 := batchDecisionRequest(t, st, "batch replay fixture 2", false)
	srv := openBatchSession(t, st)
	session := connectMCP(t, srv.URL, map[string]string{"Authorization": "Bearer bearer-secret"})

	ids := []string{req1.Request.ID, req2.Request.ID}
	args := map[string]any{"request_ids": ids, "option": "A", "idempotency_key": "batch-retry-1"}
	first := callTool[decisionAnswerBatchOut](t, session, "decision_answer_batch", args)
	if first.Answered != 2 || first.Refused != 0 || len(first.Results) != 2 {
		t.Fatalf("first batch=%+v", first)
	}
	taskIDs := []int64{task1.ID, task2.ID}
	countAudits := func() int {
		t.Helper()
		var n int
		clause, args := taskIDInClause(taskIDs)
		if err := pool.QueryRowContext(ctx, `SELECT count(*) FROM mcp_write_audit WHERE tool='decision_answer' AND `+clause, args...).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	if n := countAudits(); n != 2 {
		t.Fatalf("audit rows after the first batch=%d, want 2", n)
	}
	second := callTool[decisionAnswerBatchOut](t, session, "decision_answer_batch", args)
	if !reflect.DeepEqual(first, second) {
		t.Fatalf("retry differs:\nfirst=%+v\nsecond=%+v", first, second)
	}
	if n := countAudits(); n != 2 {
		t.Fatalf("audit rows after the retry=%d, want 2", n)
	}
}

// 21 request ids or a duplicate id are refused before any write.
func TestDecisionAnswerBatchRefusesInvalidRequestIDs(t *testing.T) {
	st, pool := newOperatorStoreWithPool(t)
	ctx := context.Background()
	task, req := batchDecisionRequest(t, st, "batch invalid fixture", false)
	srv := openBatchSession(t, st)
	session := connectMCP(t, srv.URL, map[string]string{"Authorization": "Bearer bearer-secret"})

	tooMany := []string{req.Request.ID}
	for i := range 20 {
		tooMany = append(tooMany, fmt.Sprintf("dr-999999-%d", i+1))
	}
	for _, tc := range []struct {
		name string
		ids  []string
	}{
		{"twenty-one ids", tooMany},
		{"duplicate id", []string{req.Request.ID, req.Request.ID}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text, isError := toolText(t, session, "decision_answer_batch", map[string]any{"request_ids": tc.ids, "option": "A"})
			if !isError || strings.TrimSpace(text) == "" {
				t.Fatalf("invalid batch: isError=%v text=%q", isError, text)
			}
			got, found, err := st.GetTask(ctx, task.ID)
			if err != nil || !found {
				t.Fatalf("read task: found=%v err=%v", found, err)
			}
			if r := got.Refs.DecisionRequest; r == nil || r.Status != store.DecisionRequestOpen || r.Resolution != nil {
				t.Fatalf("request after refusal=%+v", got.Refs.DecisionRequest)
			}
			attempts, err := st.ListDecisionAttempts(ctx, task.ID, 10)
			if err != nil || len(attempts) != 0 {
				t.Fatalf("attempts after refusal=%+v err=%v", attempts, err)
			}
			var audits int
			if err := pool.QueryRowContext(ctx, `SELECT count(*) FROM mcp_write_audit WHERE tool='decision_answer' AND task_id=?`, task.ID).Scan(&audits); err != nil || audits != 0 {
				t.Fatalf("audit rows after refusal=%d err=%v", audits, err)
			}
		})
	}
}

func inMemoryOperatorSession(t *testing.T) *gmcp.ClientSession {
	t.Helper()
	s := newServer(&spyBackend{}, "batch-schema-test", true)
	registerOperatorTools(s, api.Service{Store: &store.Store{}}, principal{})
	a, b := gmcp.NewInMemoryTransports()
	ss, err := s.Connect(t.Context(), a, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = ss.Close() })
	cs, err := gmcp.NewClient(&gmcp.Implementation{Name: "test", Version: "v0"}, nil).Connect(t.Context(), b, nil)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { _ = cs.Close() })
	return cs
}

// Both tools refuse an answer with neither option nor text and the single
// tool refuses an empty request_id, before reaching the store.
func TestDecisionAnswerBatchRequiresAnswerChoice(t *testing.T) {
	cs := inMemoryOperatorSession(t)
	for _, tc := range []struct {
		name string
		tool string
		args map[string]any
		want string
	}{
		{"single empty request id", "decision_answer", map[string]any{"request_id": "", "option": "A"}, "request_id is required"},
		{"single no option or text", "decision_answer", map[string]any{"request_id": "dr-1-1"}, "an option or text is required"},
		{"batch no option or text", "decision_answer_batch", map[string]any{"request_ids": []string{"dr-1-1"}}, "an option or text is required"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			text, isError := toolText(t, cs, tc.tool, tc.args)
			if !isError || text != tc.want {
				t.Fatalf("%s: isError=%v text=%q, want %q", tc.tool, isError, text, tc.want)
			}
		})
	}
}

// The batch input schema has no provenance fields, carries descriptions on
// every property and is annotated as a write tool.
func TestDecisionAnswerBatchSchemaHasDescriptionsAndNoProvenance(t *testing.T) {
	cs := inMemoryOperatorSession(t)
	tools, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var tool *gmcp.Tool
	for _, candidate := range tools.Tools {
		if candidate.Name == "decision_answer_batch" {
			tool = candidate
			break
		}
	}
	if tool == nil {
		t.Fatal("decision_answer_batch is not registered")
	}
	if tool.Annotations == nil || tool.Annotations.ReadOnlyHint {
		t.Fatalf("annotations=%+v, want a write tool", tool.Annotations)
	}
	raw, err := json.Marshal(tool.InputSchema)
	if err != nil {
		t.Fatal(err)
	}
	var schema struct {
		Properties map[string]struct {
			Description string `json:"description"`
		} `json:"properties"`
	}
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatal(err)
	}
	for _, banned := range []string{"provenance", "operator_quote", "decision_ref"} {
		if _, ok := schema.Properties[banned]; ok {
			t.Errorf("batch schema exposes %q: %s", banned, raw)
		}
	}
	for _, name := range []string{"request_ids", "option", "text", "note", "idempotency_key"} {
		prop, ok := schema.Properties[name]
		if !ok {
			t.Errorf("batch schema lacks property %q: %s", name, raw)
			continue
		}
		if strings.TrimSpace(prop.Description) == "" {
			t.Errorf("property %q has no description: %s", name, raw)
		}
	}
}

// An over-long derived key refuses the whole batch before any item reaches
// the store, naming the first request id that misses the limit.
func TestDecisionAnswerBatchRefusesLongKeyBeforeStore(t *testing.T) {
	cs := inMemoryOperatorSession(t)
	ids := []string{"dr-1-1", "dr-22-1", "dr-333-1"}
	key := strings.Repeat("k", store.MaxIdempotencyKeyBytes-len(ids[len(ids)-1]))
	longest := ids[len(ids)-1]
	if got := len(key + "/" + longest); got != store.MaxIdempotencyKeyBytes+1 {
		t.Fatalf("derived key length=%d, want %d", got, store.MaxIdempotencyKeyBytes+1)
	}
	want := fmt.Sprintf("idempotency_key is too long for this batch: %s must be at most %d bytes for every request id", key+"/"+longest, store.MaxIdempotencyKeyBytes)
	text, isError := toolText(t, cs, "decision_answer_batch", map[string]any{
		"request_ids": ids, "option": "A", "idempotency_key": key,
	})
	if !isError || text != want {
		t.Fatalf("batch error: isError=%v text=%q, want %q", isError, text, want)
	}
}

// A NUL byte in the caller's idempotency_key itself refuses the whole call
// before any item reaches the store, with its own message.
func TestDecisionAnswerBatchRefusesNULKeyBeforeStore(t *testing.T) {
	cs := inMemoryOperatorSession(t)
	text, isError := toolText(t, cs, "decision_answer_batch", map[string]any{
		"request_ids": []string{"dr-1-1", "dr-22-1"}, "option": "A", "idempotency_key": "batch\x00key",
	})
	const want = "idempotency_key must contain no NUL byte"
	if !isError || text != want {
		t.Fatalf("batch error: isError=%v text=%q, want %q", isError, text, want)
	}
}

// A NUL byte in one request id is refused by the per-item write path, not the
// whole-batch pre-check; this checks that path without the store.
func TestDecisionAnswerBatchNULIdRefusedPerItem(t *testing.T) {
	cs := inMemoryOperatorSession(t)
	out := callTool[decisionAnswerBatchOut](t, cs, "decision_answer_batch", map[string]any{
		"request_ids": []string{"dr-9419-\x00"}, "option": "A", "idempotency_key": "batch-nul-id",
	})
	if out.Answered != 0 || out.Refused != 1 || len(out.Results) != 1 {
		t.Fatalf("batch out=%+v", out)
	}
	item := out.Results[0]
	if item.RequestID != "dr-9419-\x00" || item.OK || !strings.Contains(item.Error, "idempotency_key") {
		t.Fatalf("nul item=%+v, want refused by the per-item write path", item)
	}
}

// A NUL byte in one request id is refused by the per-item write path; the
// other items in the same batch are answered.
func TestDecisionAnswerBatchRefusesNULIdPerItem(t *testing.T) {
	st, pool := newOperatorStoreWithPool(t)
	ctx := context.Background()
	task1, req1 := batchDecisionRequest(t, st, "batch nul id fixture 1", false)
	task2, req2 := batchDecisionRequest(t, st, "batch nul id fixture 2", false)
	srv := openBatchSession(t, st)
	session := connectMCP(t, srv.URL, map[string]string{"Authorization": "Bearer bearer-secret"})

	const nulID = "dr-9419-\x00"
	const batchKey = "batch-nul-id"
	ids := []string{req1.Request.ID, nulID, req2.Request.ID}
	out := callTool[decisionAnswerBatchOut](t, session, "decision_answer_batch", map[string]any{
		"request_ids": ids, "option": "A", "idempotency_key": batchKey,
	})
	if out.Answered != 2 || out.Refused != 1 || len(out.Results) != 3 {
		t.Fatalf("batch out=%+v", out)
	}
	for _, idx := range []int{0, 2} {
		item := out.Results[idx]
		if item.RequestID != ids[idx] || !item.OK || item.Result != store.DecisionResultAnswered || item.Error != "" {
			t.Fatalf("item %d=%+v, want request_id %q answered", idx, item, ids[idx])
		}
	}
	nulItem := out.Results[1]
	if nulItem.RequestID != nulID || nulItem.OK || !strings.Contains(nulItem.Error, "idempotency_key") {
		t.Fatalf("nul item=%+v, want refused with an idempotency_key error", nulItem)
	}
	for i, task := range []store.Task{task1, task2} {
		got, found, err := st.GetTask(ctx, task.ID)
		if err != nil || !found {
			t.Fatalf("read task %d: found=%v err=%v", task.ID, found, err)
		}
		id := []string{req1.Request.ID, req2.Request.ID}[i]
		req := got.Refs.DecisionRequest
		if req == nil || req.ID != id || req.Status != store.DecisionRequestAnswered || req.Resolution == nil {
			t.Fatalf("task %d request=%+v, want answered %s", task.ID, req, id)
		}
	}
	var audits int
	clause, args := taskIDInClause([]int64{task1.ID, task2.ID})
	if err := pool.QueryRowContext(ctx, `SELECT count(*) FROM mcp_write_audit WHERE tool='decision_answer' AND `+clause, args...).Scan(&audits); err != nil || audits != 2 {
		t.Fatalf("audit rows=%d err=%v, want 2", audits, err)
	}
}

// batchKeyBoundaryFixture creates three open requests whose last request id
// is longer than the first two, so a batch key can fit the shorter ids and
// miss the longest by one byte.
func batchKeyBoundaryFixture(t *testing.T, st *store.Store, label string) ([]int64, []string) {
	t.Helper()
	ctx := context.Background()
	taskA, reqA := batchDecisionRequest(t, st, label+" short a", false)
	taskB, reqB := batchDecisionRequest(t, st, label+" short b", false)
	longestShort := len(reqA.Request.ID)
	if len(reqB.Request.ID) > longestShort {
		longestShort = len(reqB.Request.ID)
	}
	var longTask store.Task
	for i := 0; ; i++ {
		if i >= 20 {
			t.Fatal("could not create a task with a longer request id")
		}
		candidate := newOperatorTask(t, st, fmt.Sprintf("%s long %d", label, i))
		if len(decisionRequestIDForTest(candidate.ID)) > longestShort {
			longTask = candidate
			break
		}
	}
	longRes, err := st.RecordDecisionRequest(ctx, longTask.ID, "desk", store.DecisionRequestInput{
		Question: label + " long?",
		Options: store.DecisionOptions{Options: []store.DecisionOption{
			{Key: "A", Label: "first", Recommended: true},
			{Key: "B", Label: "second"},
		}},
		DefaultAction: "hold",
	})
	if err != nil {
		t.Fatal(err)
	}
	return []int64{taskA.ID, taskB.ID, longTask.ID}, []string{reqA.Request.ID, reqB.Request.ID, longRes.Request.ID}
}

func decisionRequestIDForTest(taskID int64) string {
	return fmt.Sprintf("dr-%d-1", taskID)
}

func longestRequestID(ids []string) string {
	longest := ids[0]
	for _, id := range ids[1:] {
		if len(id) > len(longest) {
			longest = id
		}
	}
	return longest
}

// A batch key whose derived key K/R is exactly 128 bytes for the longest
// request id is accepted. One byte more for that id refuses the whole call
// before any item is answered: every request stays open with no audit row.
// Without a key the same requests are answered.
func TestDecisionAnswerBatchIdempotencyKeyLimit(t *testing.T) {
	t.Run("exactly 128 bytes for the longest id", func(t *testing.T) {
		st, pool := newOperatorStoreWithPool(t)
		ctx := context.Background()
		taskIDs, ids := batchKeyBoundaryFixture(t, st, "batch key 128")
		longest := longestRequestID(ids)
		key := strings.Repeat("k", store.MaxIdempotencyKeyBytes-len(longest)-1)
		if got := len(key + "/" + longest); got != store.MaxIdempotencyKeyBytes {
			t.Fatalf("derived key length=%d, want %d", got, store.MaxIdempotencyKeyBytes)
		}
		srv := openBatchSession(t, st)
		session := connectMCP(t, srv.URL, map[string]string{"Authorization": "Bearer bearer-secret"})

		out := callTool[decisionAnswerBatchOut](t, session, "decision_answer_batch", map[string]any{
			"request_ids": ids, "option": "A", "idempotency_key": key,
		})
		if out.Answered != len(ids) || out.Refused != 0 || len(out.Results) != len(ids) {
			t.Fatalf("batch out=%+v", out)
		}
		for i, id := range ids {
			item := out.Results[i]
			if item.RequestID != id || !item.OK || item.Result != store.DecisionResultAnswered || item.Error != "" {
				t.Fatalf("item %d=%+v, want request_id %s", i, item, id)
			}
		}
		for i, taskID := range taskIDs {
			got, found, err := st.GetTask(ctx, taskID)
			if err != nil || !found {
				t.Fatalf("read task %d: found=%v err=%v", taskID, found, err)
			}
			req := got.Refs.DecisionRequest
			if req == nil || req.ID != ids[i] || req.Status != store.DecisionRequestAnswered || req.Resolution == nil {
				t.Fatalf("task %d request=%+v, want answered %s", taskID, req, ids[i])
			}
		}
		var audits int
		clause, args := taskIDInClause(taskIDs)
		if err := pool.QueryRowContext(ctx, `SELECT count(*) FROM mcp_write_audit WHERE tool='decision_answer' AND `+clause, args...).Scan(&audits); err != nil || audits != len(ids) {
			t.Fatalf("audit rows=%d err=%v, want %d", audits, err, len(ids))
		}
	})

	t.Run("129 bytes for one id refuses whole batch", func(t *testing.T) {
		st, pool := newOperatorStoreWithPool(t)
		ctx := context.Background()
		taskIDs, ids := batchKeyBoundaryFixture(t, st, "batch key 129")
		longest := longestRequestID(ids)
		key := strings.Repeat("k", store.MaxIdempotencyKeyBytes-len(longest))
		if got := len(key + "/" + longest); got != store.MaxIdempotencyKeyBytes+1 {
			t.Fatalf("derived key length=%d, want %d", got, store.MaxIdempotencyKeyBytes+1)
		}
		for _, id := range ids {
			if id != longest && len(key+"/"+id) > store.MaxIdempotencyKeyBytes {
				t.Fatalf("shorter id %s derived length=%d, want <= %d", id, len(key+"/"+id), store.MaxIdempotencyKeyBytes)
			}
		}
		srv := openBatchSession(t, st)
		session := connectMCP(t, srv.URL, map[string]string{"Authorization": "Bearer bearer-secret"})

		want := fmt.Sprintf("idempotency_key is too long for this batch: %s must be at most %d bytes for every request id", key+"/"+longest, store.MaxIdempotencyKeyBytes)
		text, isError := toolText(t, session, "decision_answer_batch", map[string]any{
			"request_ids": ids, "option": "A", "idempotency_key": key,
		})
		if !isError || text != want {
			t.Fatalf("batch error: isError=%v text=%q, want %q", isError, text, want)
		}
		for i, taskID := range taskIDs {
			got, found, err := st.GetTask(ctx, taskID)
			if err != nil || !found {
				t.Fatalf("read task %d: found=%v err=%v", taskID, found, err)
			}
			req := got.Refs.DecisionRequest
			if req == nil || req.ID != ids[i] || req.Status != store.DecisionRequestOpen || req.Resolution != nil {
				t.Fatalf("task %d request=%+v, want open %s", taskID, req, ids[i])
			}
		}
		var audits int
		clause, args := taskIDInClause(taskIDs)
		if err := pool.QueryRowContext(ctx, `SELECT count(*) FROM mcp_write_audit WHERE tool='decision_answer' AND `+clause, args...).Scan(&audits); err != nil || audits != 0 {
			t.Fatalf("audit rows=%d err=%v, want 0", audits, err)
		}

		out := callTool[decisionAnswerBatchOut](t, session, "decision_answer_batch", map[string]any{
			"request_ids": ids, "option": "B",
		})
		if out.Answered != len(ids) || out.Refused != 0 || len(out.Results) != len(ids) {
			t.Fatalf("batch without key out=%+v", out)
		}
		for i, id := range ids {
			item := out.Results[i]
			if item.RequestID != id || !item.OK || item.Result != store.DecisionResultAnswered || item.Error != "" {
				t.Fatalf("item without key %d=%+v, want request_id %s", i, item, id)
			}
		}
		for i, taskID := range taskIDs {
			got, found, err := st.GetTask(ctx, taskID)
			if err != nil || !found {
				t.Fatalf("read task %d: found=%v err=%v", taskID, found, err)
			}
			req := got.Refs.DecisionRequest
			if req == nil || req.ID != ids[i] || req.Status != store.DecisionRequestAnswered || req.Resolution == nil {
				t.Fatalf("task %d request=%+v, want answered %s", taskID, req, ids[i])
			}
		}
	})
}
