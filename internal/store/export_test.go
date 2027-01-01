package store

import (
	"context"
	"errors"
	"fmt"
	"testing"
	"time"
)

// testExportStore leases a database of its own. The export tests compare
// whole-table counts, so sharing one with other tests would make them flaky:
// any concurrent writer fails the comparison.
func testExportStore(t *testing.T) *Store { return mysqlSchemaStore(t) }

// docsAgeTask is the tasks area's ageTask on MySQL.
func docsAgeTask(t *testing.T, s *Store, id int64, at time.Time) {
	t.Helper()
	var events, comments int
	if err := s.db().QueryRow(t.Context(), `SELECT (SELECT count(*) FROM task_events WHERE task_id=?),(SELECT count(*) FROM task_comments WHERE task_id=?)`, id, id).Scan(&events, &comments); err != nil {
		t.Fatal(err)
	}
	if events != 0 || comments != 0 {
		t.Fatalf("docsAgeTask: task %d already has %d events and %d comments", id, events, comments)
	}
	mysqlSetupExec(t, s, `UPDATE tasks SET created_at=? WHERE id=?`, at, id)
	mysqlSetupExec(t, s, `UPDATE jobs SET updated_at=? WHERE task_id=?`, at, id)
}

func exportLane(t *testing.T) string {
	t.Helper()
	return fmt.Sprintf("export-%d", time.Now().UnixNano())
}

func exportTask(t *testing.T, st *Store, lane, title string) Task {
	t.Helper()
	task, err := st.CreateTask(t.Context(), Task{Lane: lane, Title: title, Kind: "implement", CreatedBy: "export-test", Project: projectPtr(testProjectName)})
	if err != nil {
		t.Fatal(err)
	}
	return task
}

type exportTableCount struct {
	Tasks, TaskEvents, RelayEvents, Documents int64
}

func exportTableCounts(t *testing.T, st *Store) exportTableCount {
	t.Helper()
	var c exportTableCount
	err := st.db().QueryRow(t.Context(), `SELECT (SELECT COUNT(*) FROM tasks),(SELECT COUNT(*) FROM task_events),(SELECT COUNT(*) FROM relay_events),(SELECT COUNT(*) FROM documents)`).Scan(&c.Tasks, &c.TaskEvents, &c.RelayEvents, &c.Documents)
	if err != nil {
		t.Fatal(err)
	}
	return c
}

// TestExportTasksSingleSnapshot commits a task claim (row update plus
// task_event insert, committed atomically by ClaimTask) and a second task
// create from other pool connections while the export transaction is held
// open between its metadata/count reads and its row scan. Every field of the
// export must then describe the one pre-change snapshot — never a mixture —
// and a second export must describe the post-change snapshot just as
// uniformly. This is the deterministic C3/T4 proof.
func TestExportTasksSingleSnapshot(t *testing.T) {
	s := testExportStore(t)
	lane := exportLane(t)
	task := exportTask(t, s, lane, "snapshot probe")
	var baseTaskEventMax int64
	if err := s.db().QueryRow(t.Context(), `SELECT COALESCE(MAX(id),0) FROM task_events`).Scan(&baseTaskEventMax); err != nil {
		t.Fatal(err)
	}

	entered := make(chan struct{})
	release := make(chan struct{})
	exportSeam = func(ctx context.Context) {
		close(entered)
		<-release
	}
	defer func() { exportSeam = nil }()

	type exportResult struct {
		out TaskExport
		err error
	}
	done := make(chan exportResult, 1)
	go func() {
		out, err := s.ExportTasks(t.Context(), lane, "", "", nil, 100)
		done <- exportResult{out, err}
	}()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("export seam not reached")
	}
	// These commits land after the export's repeatable-read snapshot was
	// fixed but before its row scan runs.
	claimed, err := s.ClaimTask(t.Context(), task.ID, "captain", "job-1", "")
	if err != nil {
		t.Fatal(err)
	}
	extra := exportTask(t, s, lane, "post-snapshot create")
	close(release)
	var res exportResult
	select {
	case res = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("export did not finish")
	}
	exportSeam = nil
	if res.err != nil {
		t.Fatal(res.err)
	}
	shown, found, err := s.GetTask(t.Context(), task.ID)
	if err != nil || !found || len(shown.Events) != 1 {
		t.Fatalf("shown=%+v found=%v err=%v", shown, found, err)
	}
	claimEventID := shown.Events[0].ID
	out := res.out

	// The in-flight export is the pre-change snapshot: one backlog row, no
	// claimed task, the pre-claim event watermark.
	if len(out.Tasks) != 1 || out.Tasks[0].ID != task.ID || out.Tasks[0].State != "backlog" {
		t.Fatalf("tasks=%+v", out.Tasks)
	}
	if out.Counts.Total != 1 || out.Counts.ByState["backlog"] != 1 || out.Counts.ByState["developing"] != 0 {
		t.Fatalf("counts=%+v", out.Counts)
	}
	if out.Watermark.TaskEventMaxID != baseTaskEventMax || out.Watermark.TaskEventMaxID >= claimEventID {
		t.Fatalf("watermark=%+v claimEvent=%d", out.Watermark, claimEventID)
	}
	if !out.Complete || out.Truncated || out.RowsReturned != 1 || out.SnapshotID == "" {
		t.Fatalf("export=%+v", out)
	}
	// The claim's row update and task_event are one atomic commit; the row
	// state and the event watermark can only be observed together.
	rowState, watermark := out.Tasks[0].State, out.Watermark.TaskEventMaxID
	consistent := (rowState == "backlog" && watermark < claimEventID) || (rowState == "developing" && watermark >= claimEventID)
	if !consistent {
		t.Fatalf("row-state/event-watermark mixture: state=%s watermark=%d claimEvent=%d", rowState, watermark, claimEventID)
	}

	// A second export is an independent post-change snapshot: two rows in
	// ascending ID order, the claim visible with its event watermark.
	after, err := s.ExportTasks(t.Context(), lane, "", "", nil, 100)
	if err != nil {
		t.Fatal(err)
	}
	if len(after.Tasks) != 2 || after.Tasks[0].ID != task.ID || after.Tasks[0].State != "developing" || after.Tasks[1].ID != extra.ID || after.Tasks[1].State != "backlog" {
		t.Fatalf("after tasks=%+v", after.Tasks)
	}
	if after.Counts.Total != 2 || after.Counts.ByState["backlog"] != 1 || after.Counts.ByState["developing"] != 1 {
		t.Fatalf("after counts=%+v", after.Counts)
	}
	if after.Watermark.TaskEventMaxID < claimEventID {
		t.Fatalf("after watermark=%+v claimEvent=%d", after.Watermark, claimEventID)
	}
	rowState, watermark = after.Tasks[0].State, after.Watermark.TaskEventMaxID
	consistent = (rowState == "backlog" && watermark < claimEventID) || (rowState == "developing" && watermark >= claimEventID)
	if !consistent {
		t.Fatalf("row-state/event-watermark mixture: state=%s watermark=%d claimEvent=%d", rowState, watermark, claimEventID)
	}
	if claimed.State != "developing" {
		t.Fatalf("claimed=%+v", claimed)
	}
}

// TestExportTasksSnapshotFixedBeforeCounts blocks the export transaction
// immediately after its snapshot-establishing query — before the
// total-count, by_state, by_lane, watermark, and row reads — and commits a
// claim plus a create from other pool connections in that gap. Every field
// of the finished export must then equal the pre-commit snapshot exactly: a
// count read outside the transaction (or any read at a weaker isolation)
// would observe the post-commit values and fail these assertions. This is
// the deterministic C3/T2 proof.
func TestExportTasksSnapshotFixedBeforeCounts(t *testing.T) {
	s := testExportStore(t)
	lane := exportLane(t)
	task := exportTask(t, s, lane, "pre-snapshot row")
	var baseTaskEventMax, baseRelayEventMax int64
	if err := s.db().QueryRow(t.Context(), `SELECT COALESCE((SELECT MAX(id) FROM task_events),0),COALESCE((SELECT MAX(id) FROM relay_events),0)`).Scan(&baseTaskEventMax, &baseRelayEventMax); err != nil {
		t.Fatal(err)
	}

	entered := make(chan struct{})
	release := make(chan struct{})
	exportSnapshotSeam = func(ctx context.Context) {
		close(entered)
		<-release
	}
	defer func() { exportSnapshotSeam = nil }()

	type exportResult struct {
		out TaskExport
		err error
	}
	done := make(chan exportResult, 1)
	go func() {
		out, err := s.ExportTasks(t.Context(), lane, "", "", nil, 100)
		done <- exportResult{out, err}
	}()
	select {
	case <-entered:
	case <-time.After(10 * time.Second):
		t.Fatal("export snapshot seam not reached")
	}
	// These commits land after the export's repeatable-read snapshot was
	// fixed but before its first count read: the claim updates the row and
	// inserts a task_event atomically, the create adds a second row.
	if _, err := s.ClaimTask(t.Context(), task.ID, "captain", "job-1", ""); err != nil {
		t.Fatal(err)
	}
	extra := exportTask(t, s, lane, "post-snapshot create")
	shown, found, err := s.GetTask(t.Context(), task.ID)
	if err != nil || !found || len(shown.Events) != 1 {
		t.Fatalf("shown=%+v found=%v err=%v", shown, found, err)
	}
	claimEventID := shown.Events[0].ID
	close(release)
	var res exportResult
	select {
	case res = <-done:
	case <-time.After(10 * time.Second):
		t.Fatal("export did not finish")
	}
	if res.err != nil {
		t.Fatal(res.err)
	}
	out := res.out

	// The whole envelope is the pre-commit snapshot: one backlog row, the
	// claim and the create invisible to counts, rows, and watermarks alike.
	if out.Counts.Total != 1 {
		t.Fatalf("counts.total=%d want pre-commit 1", out.Counts.Total)
	}
	if out.Counts.ByState["backlog"] != 1 || out.Counts.ByState["developing"] != 0 {
		t.Fatalf("by_state=%+v want backlog=1 developing=0", out.Counts.ByState)
	}
	if out.Counts.ByLane[lane] != 1 || len(out.Counts.ByLane) != 1 {
		t.Fatalf("by_lane=%+v want {%s:1}", out.Counts.ByLane, lane)
	}
	if len(out.Tasks) != 1 || out.Tasks[0].ID != task.ID || out.Tasks[0].State != "backlog" {
		t.Fatalf("tasks=%+v want one pre-commit backlog row id=%d", out.Tasks, task.ID)
	}
	if out.Tasks[0].ID == extra.ID {
		t.Fatalf("post-commit task %d present in tasks", extra.ID)
	}
	if out.Watermark.TaskEventMaxID != baseTaskEventMax || out.Watermark.TaskEventMaxID >= claimEventID {
		t.Fatalf("task_event_max_id=%d want pre-commit %d (< claim event %d)", out.Watermark.TaskEventMaxID, baseTaskEventMax, claimEventID)
	}
	if out.Watermark.RelayEventMaxID != baseRelayEventMax {
		t.Fatalf("relay_event_max_id=%d want %d", out.Watermark.RelayEventMaxID, baseRelayEventMax)
	}
	if !out.Complete || out.Truncated || out.RowsReturned != 1 {
		t.Fatalf("complete=%v truncated=%v rows_returned=%d", out.Complete, out.Truncated, out.RowsReturned)
	}
}

// TestExportTasksReadOnly proves the export writes nothing and that the
// snapshot transaction it runs in refuses writes.
func TestExportTasksReadOnly(t *testing.T) {
	s := testExportStore(t)
	lane := exportLane(t)
	exportTask(t, s, lane, "read only")

	before := exportTableCounts(t, s)
	if _, err := s.ExportTasks(t.Context(), lane, "", "", nil, 10); err != nil {
		t.Fatal(err)
	}
	if _, err := s.ExportTasks(t.Context(), "", "", "", nil, ExportLimitMax); err != nil {
		t.Fatal(err)
	}
	if after := exportTableCounts(t, s); after != before {
		t.Fatalf("export changed rows: before=%+v after=%+v", before, after)
	}

	tx, err := s.beginSnapshotA5(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	defer tx.Rollback(t.Context())
	if _, err := tx.Exec(t.Context(), `UPDATE tasks SET title='mutated' WHERE id=?`, int64(1)); err == nil {
		t.Fatal("write inside the export transaction succeeded")
	}
}

func TestExportTasksValidation(t *testing.T) {
	s := testExportStore(t)
	lane := exportLane(t)
	for _, args := range []struct {
		lane, state, parentLane string
		limit                   int
	}{
		{"bad lane", "", "", 10},
		{"", "bogus", "", 10},
		{"", "", "bad lane", 10},
		{"", "", "", 0},
		{"", "", "", -1},
		{"", "", "", ExportLimitMax + 1},
	} {
		if _, err := s.ExportTasks(t.Context(), args.lane, args.state, args.parentLane, nil, args.limit); !errors.Is(err, ErrInvalidExportQuery) {
			t.Fatalf("args=%+v err=%v", args, err)
		}
	}
	out, err := s.ExportTasks(t.Context(), lane, "", "", nil, 10)
	if err != nil {
		t.Fatal(err)
	}
	if out.Tasks == nil || len(out.Tasks) != 0 || out.Counts.Total != 0 || out.RowsReturned != 0 || !out.Complete || out.Truncated {
		t.Fatalf("empty export=%+v", out)
	}
	const emptySHA256 = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	if out.IDsSHA256 != emptySHA256 || out.RowsSHA256 != emptySHA256 {
		t.Fatalf("digests=%s %s", out.IDsSHA256, out.RowsSHA256)
	}
	if out.Watermark.TaskEventMaxID < 0 || out.Watermark.RelayEventMaxID < 0 {
		t.Fatalf("watermark=%+v", out.Watermark)
	}
	for state := range taskStates {
		if _, ok := out.Counts.ByState[state]; !ok {
			t.Fatalf("by_state missing %q: %+v", state, out.Counts.ByState)
		}
	}

	// hk 3921: tasks export returns the computed stalled flag.
	stalledTask := docsFlowTask(t, s, "implement", StateDeveloping, true)
	docsAgeTask(t, s, stalledTask.ID, time.Now().UTC().Add(-72*time.Hour))
	exp, err := s.ExportTasks(t.Context(), stalledTask.Lane, "", "", nil, 100)
	if err != nil {
		t.Fatal(err)
	}
	found := false
	for _, task := range exp.Tasks {
		if task.ID == stalledTask.ID {
			found = true
			if !task.Stalled {
				t.Fatalf("task %d stalled=%t, want true", task.ID, task.Stalled)
			}
		}
	}
	if !found {
		t.Fatalf("task %d not found in export", stalledTask.ID)
	}
}
