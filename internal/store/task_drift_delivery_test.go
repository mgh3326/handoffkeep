package store

import (
	"encoding/json"
	"errors"
	"strconv"
	"strings"
	"testing"
	"time"
)

func init() {
	registerTaskAreaCase("drift/legacy-discussion-owner", driftCaseLegacyDiscussionOwner)
}

// driftTask builds one TaskDriftTask for grouping tests.
func driftTask(id int64, lane, title string, since time.Time) TaskDriftTask {
	return TaskDriftTask{ID: id, Lane: lane, Title: title, Kind: "implement", State: "reviewing", Since: since}
}

// TestGroupDriftForDelivery is the per-lane grouping: rows keep class order
// under their lane, lanes sort, and merged_without_deploy is a count only.
func TestGroupDriftForDelivery(t *testing.T) {
	since := time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC)
	drift := TaskDrift{
		SettledOpenDecision: TaskDriftClass{Count: 1, Tasks: []TaskDriftTask{driftTask(1, "lane-b", "settled", since)}},
		MergedPRNotMerged:   TaskDriftClass{Count: 2, Tasks: []TaskDriftTask{driftTask(2, "lane-a", "merged", since), driftTask(3, "lane-a", "merged too", since)}},
		IdleStarted:         TaskDriftClass{Count: 1, Tasks: []TaskDriftTask{driftTask(4, "lane-a", "idle", since)}},
		ExplicitAllSettled:  TaskDriftClass{Count: 1, Tasks: []TaskDriftTask{driftTask(5, "lane-b", "by hand", since)}},
		MergedWithoutDeploy: TaskDriftClass{Count: 3, Tasks: []TaskDriftTask{
			driftTask(6, "lane-a", "old merge", since),
			driftTask(7, "lane-a", "old merge 2", since),
			driftTask(8, "lane-c", "old merge 3", since),
		}},
	}
	got := GroupDriftForDelivery(drift, nil)
	if len(got) != 3 || got[0].Lane != "lane-a" || got[1].Lane != "lane-b" || got[2].Lane != "lane-c" {
		t.Fatalf("lanes = %+v", got)
	}
	a := got[0]
	if len(a.Rows) != 3 || a.Rows[0].Class != "merged_pr_not_merged" || a.Rows[2].Class != "idle_started" {
		t.Fatalf("lane-a rows = %+v", a.Rows)
	}
	if a.MergedWithoutDeploy != 2 || got[2].MergedWithoutDeploy != 1 || len(got[2].Rows) != 0 {
		t.Fatalf("merged_without_deploy counts = %+v", got)
	}
	b := got[1]
	if len(b.Rows) != 2 || b.Rows[0].Class != "settled_open_decision" || b.Rows[1].Class != "explicit_all_settled" {
		t.Fatalf("lane-b rows = %+v", b.Rows)
	}
	text := DriftLaneNoticeText("2026-11-18", a)
	for _, want := range []string{"merged_pr_not_merged #2", "idle_started #4", "merged_without_deploy", "since=2026-11-10"} {
		if !strings.Contains(text, want) {
			t.Errorf("lane text %q lacks %q", text, want)
		}
	}
	if strings.Contains(text, "old merge") {
		t.Errorf("lane text lists a merged_without_deploy row:\n%s", text)
	}
	summary := DriftSummaryText("2026-11-18", got, drift, TaskHygieneReport{})
	for _, want := range []string{"summary: 3 lanes", "merged_pr_not_merged: 2 (lane-a:2)", "merged_without_deploy: 3 (lane-a:2 lane-c:1)", "explicit_all_settled: 1 (lane-b:1)"} {
		if !strings.Contains(summary, want) {
			t.Errorf("summary %q lacks %q", summary, want)
		}
	}
}

// TestDriftDayKST pins the delivery day to KST: the run is due on the first
// tick at or after 09:00 KST, and the marker carries the KST date.
func TestDriftDayKST(t *testing.T) {
	kstAt := func(h, min int) time.Time {
		return time.Date(2026, 11, 18, h, min, 0, 0, time.FixedZone("KST", 9*3600)).UTC()
	}
	if got := DriftDayOf(kstAt(8, 59)); got != "2026-11-18" {
		t.Fatalf("day at 08:59 KST = %q", got)
	}
	if DriftDue(kstAt(8, 59)) {
		t.Fatal("due before 09:00 KST")
	}
	if !DriftDue(kstAt(9, 0)) {
		t.Fatal("not due at 09:00 KST")
	}
	if got := DriftDayOf(kstAt(0, 0)); got != "2026-11-18" {
		t.Fatalf("day at KST midnight = %q", got)
	}
	if DriftNoticeEventID("lane-a", "2026-11-18") != "drift-lane-a-2026-11-18" {
		t.Fatalf("event id = %q", DriftNoticeEventID("lane-a", "2026-11-18"))
	}
	if DriftMetricsDocKey("2026-11-18") != "metrics/waits/2026-11-18" {
		t.Fatalf("metrics key = %q", DriftMetricsDocKey("2026-11-18"))
	}
}

// TestDriftSummaryEventIDNeverCollidesWithLaneIDs pins the operator-desk
// collision (mergewake #497 r4609810952, r4609806917): the summary id must
// differ from every lane notice id, operator-desk's own included, or the
// summary insert hits ON CONFLICT DO NOTHING and the day's summary is
// silently dropped.
func TestDriftSummaryEventIDNeverCollidesWithLaneIDs(t *testing.T) {
	day := "2026-11-18"
	summary := DriftSummaryEventID(day)
	for _, lane := range []string{"lane-a", "operator-desk", "handoffkeep-design", "summary-operator-desk"} {
		if id := DriftNoticeEventID(lane, day); id == summary {
			t.Fatalf("summary id %q equals lane %q notice id", summary, lane)
		}
		for part := 2; part <= 3; part++ {
			if id := DriftNoticePartEventID(lane, day, part); id == summary {
				t.Fatalf("summary id %q equals lane %q part %d id", summary, lane, part)
			}
		}
	}
}

// longDriftRows builds n idle_started rows of one lane whose titles make the
// whole notice several times the forwarder limit.
func longDriftRows(lane string, n int, since time.Time) []DriftDeliveryRow {
	rows := make([]DriftDeliveryRow, 0, n)
	for i := 1; i <= n; i++ {
		title := strings.Repeat("long split title ", 12) + strconv.Itoa(i)
		rows = append(rows, DriftDeliveryRow{Class: "idle_started", Task: driftTask(int64(7000+i), lane, title, since)})
	}
	return rows
}

// TestDriftNoticePartsFitTheLimit: a delivery longer than the relay limit
// renders as several parts, each within the limit, carrying every row once and
// in order, with deterministic part ids and headers that name the part.
func TestDriftNoticePartsFitTheLimit(t *testing.T) {
	day := "2026-11-18"
	since := time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC)
	rows := longDriftRows("lane-p", 40, since)
	d := DriftLaneDelivery{Lane: "lane-p", Rows: rows}
	if n := len(DriftLaneNoticeText(day, d)); n <= LaneTextMaxBytes {
		t.Fatalf("fixture is %d bytes, want more than the limit %d", n, LaneTextMaxBytes)
	}
	parts := driftNoticeParts(day, d, LaneTextMaxBytes)
	if len(parts) < 2 {
		t.Fatalf("parts = %d, want several", len(parts))
	}
	next := 0
	for n, text := range parts {
		if len(text) > LaneTextMaxBytes {
			t.Fatalf("part %d is %d bytes, limit %d", n+1, len(text), LaneTextMaxBytes)
		}
		lines := strings.Split(text, "\n")
		want := "[hk drift " + day + "] lane-p: part " + strconv.Itoa(n+1) + "/" + strconv.Itoa(len(parts)) + ", 40 rows"
		if lines[0] != want {
			t.Fatalf("part %d header = %q, want %q", n+1, lines[0], want)
		}
		for _, line := range lines[1:] {
			if next >= len(rows) || !strings.HasPrefix(line, "idle_started #"+strconv.FormatInt(rows[next].Task.ID, 10)+" ") {
				t.Fatalf("part %d line %d = %q, want row %d in order", n+1, next, line, next)
			}
			next++
		}
	}
	if next != len(rows) {
		t.Fatalf("parts carry %d rows, want %d", next, len(rows))
	}
	if got := DriftNoticePartEventID("lane-p", day, 1); got != "drift-lane-p-2026-11-18" {
		t.Fatalf("part 1 id = %q", got)
	}
	if got := DriftNoticePartEventID("lane-p", day, 2); got != "drift-lane-p-2026-11-18-p2" {
		t.Fatalf("part 2 id = %q", got)
	}
}

// TestDriftNoticeFittingDeliveryIsOneNotice: a delivery within the limit is
// one notice with the old id and the old text shape.
func TestDriftNoticeFittingDeliveryIsOneNotice(t *testing.T) {
	day := "2026-11-18"
	since := time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC)
	d := DriftLaneDelivery{Lane: "lane-s", Rows: longDriftRows("lane-s", 2, since)}
	parts := driftNoticeParts(day, d, LaneTextMaxBytes)
	if len(parts) != 1 || parts[0] != DriftLaneNoticeText(day, d) {
		t.Fatalf("fitting delivery parts = %d; want one notice equal to the whole text", len(parts))
	}
	if !strings.HasPrefix(parts[0], "[hk drift 2026-11-18] lane-s: 2 rows\n") {
		t.Fatalf("old header lost:\n%s", parts[0])
	}
}

// TestDriftNoticeOversizeRowStaysWhole: a single row longer than the limit is
// one part; the forwarder cuts it, and no row is split here.
func TestDriftNoticeOversizeRowStaysWhole(t *testing.T) {
	since := time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC)
	huge := driftTask(9001, "lane-h", strings.Repeat("x", LaneTextMaxBytes+100), since)
	d := DriftLaneDelivery{Lane: "lane-h", Rows: []DriftDeliveryRow{{Class: "idle_started", Task: huge}}}
	parts := driftNoticeParts("2026-11-18", d, LaneTextMaxBytes)
	if len(parts) != 1 || !strings.Contains(parts[0], huge.Title) {
		t.Fatalf("oversize row parts = %d; want one part holding the whole row", len(parts))
	}
}

// TestDriftOutboxKindWideningKeepsKinds pins the expand-only widening: the new
// CHECK admits task_drift and every kind the previous release writes.
func TestDriftOutboxKindWideningKeepsKinds(t *testing.T) {
	prior := []string{"decision_answered", "chat_answer", "dots_report", "dots_decision", "dots_blocked", "dots_followup", "yt_write_op", "decision_denied", "disposition_answered", "deploy_result", "deploy_lag", "task_order"}
	pg := strings.Join(driftOutboxKindStatements, "\n")
	for _, kind := range append(prior, OutboxKindTaskDrift) {
		if !strings.Contains(pg, "'"+kind+"'") {
			t.Errorf("PostgreSQL widening lacks %q", kind)
		}
		if !strings.Contains(mysqlOutboxKindsV3, "'"+kind+"'") {
			t.Errorf("MySQL widening lacks %q", kind)
		}
	}
	if OutboxKindTaskDrift != "task_drift" {
		t.Fatalf("kind = %q", OutboxKindTaskDrift)
	}
}

// TestDriftEnqueueIsIdempotentPerLaneAndDay proves the marker: repeating the
// enqueue for one day writes nothing new. The operator-desk lane keeps its
// own notice and the summary still goes out (mergewake #497 r4609810952,
// r4609806917): their event ids differ.
func TestDriftEnqueueIsIdempotentPerLaneAndDay(t *testing.T) {
	s, _ := searchTestStore(t)
	ctx := t.Context()
	now := time.Date(2026, 11, 18, 1, 0, 0, 0, time.UTC)
	since := time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC)
	drift := TaskDrift{
		MergedPRNotMerged: TaskDriftClass{Count: 2, Tasks: []TaskDriftTask{
			driftTask(41, "lane-a", "merged", since),
			driftTask(42, "operator-desk", "owned merge", since),
		}},
	}
	if n, err := s.EnqueueDriftNotices(ctx, now, drift, TaskHygieneReport{}); err != nil || n != 3 {
		t.Fatalf("enqueue = %d, %v; want 3 (two lanes + summary)", n, err)
	}
	if n, err := s.EnqueueDriftNotices(ctx, now.Add(5*time.Minute), drift, TaskHygieneReport{}); err != nil || n != 0 {
		t.Fatalf("repeat enqueue = %d, %v; want 0", n, err)
	}
	var count int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM notification_outbox WHERE kind='task_drift'`).Scan(&count); err != nil || count != 3 {
		t.Fatalf("task_drift rows = %d, %v; want 3", count, err)
	}
	var event, text string
	if err := s.pool.QueryRow(ctx, `SELECT event_id,text FROM notification_outbox WHERE target_lane='lane-a'`).Scan(&event, &text); err != nil {
		t.Fatal(err)
	}
	if event != "drift-lane-a-2026-11-18" {
		t.Fatalf("event id = %q", event)
	}
	for _, want := range []string{"merged_pr_not_merged #41", "merged"} {
		if !strings.Contains(text, want) {
			t.Errorf("lane text %q lacks %q", text, want)
		}
	}
	var summary string
	if err := s.pool.QueryRow(ctx, `SELECT text FROM notification_outbox WHERE event_id='drift-operator-desk-2026-11-18-summary'`).Scan(&summary); err != nil {
		t.Fatalf("summary row missing alongside the operator-desk lane notice: %v", err)
	}
	if !strings.Contains(summary, "summary:") {
		t.Fatalf("summary row is not the summary:\n%s", summary)
	}
}

// TestDriftEnqueueWritesSummaryOnEmptyDays: with no lane rows the summary
// still goes out, so the day's delivery is visible.
func TestDriftEnqueueWritesSummaryOnEmptyDays(t *testing.T) {
	s, _ := searchTestStore(t)
	ctx := t.Context()
	now := time.Date(2026, 11, 18, 1, 0, 0, 0, time.UTC)
	if n, err := s.EnqueueDriftNotices(ctx, now, TaskDrift{}, TaskHygieneReport{}); err != nil || n != 1 {
		t.Fatalf("empty enqueue = %d, %v; want 1 (summary)", n, err)
	}
	var event, lane string
	if err := s.pool.QueryRow(ctx, `SELECT event_id,target_lane FROM notification_outbox WHERE kind='task_drift'`).Scan(&event, &lane); err != nil {
		t.Fatal(err)
	}
	if event != "drift-operator-desk-2026-11-18-summary" || lane != "operator-desk" {
		t.Fatalf("summary row = %q to %q", event, lane)
	}
}

// TestDriftDeliveryRunsOncePerDayAcrossRedeploys proves one day runs once: the
// metrics document is the marker, so a second run — a redeploy's first tick —
// writes nothing.
func TestDriftDeliveryRunsOncePerDayAcrossRedeploys(t *testing.T) {
	s, _ := searchTestStore(t)
	ctx := t.Context()
	at := time.Date(2026, 11, 18, 1, 0, 0, 0, time.UTC)
	ran, err := s.RunDriftDelivery(ctx, at)
	if err != nil || !ran {
		t.Fatalf("first run = %v, %v; want true", ran, err)
	}
	if _, found, err := s.GetDocument(ctx, DriftMetricsDocKey("2026-11-18")); err != nil || !found {
		t.Fatalf("metrics doc found=%v err=%v", found, err)
	}
	var outbox int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM notification_outbox WHERE kind='task_drift'`).Scan(&outbox); err != nil {
		t.Fatal(err)
	}
	ran, err = s.RunDriftDelivery(ctx, at.Add(5*time.Minute))
	if err != nil || ran {
		t.Fatalf("second run = %v, %v; want false", ran, err)
	}
	var again int
	if err := s.pool.QueryRow(ctx, `SELECT count(*) FROM notification_outbox WHERE kind='task_drift'`).Scan(&again); err != nil || again != outbox {
		t.Fatalf("outbox %d -> %d, %v; a repeat must write nothing", outbox, again, err)
	}
	ran, err = s.RunDriftDelivery(ctx, at.Add(24*time.Hour))
	if err != nil || !ran {
		t.Fatalf("next day run = %v, %v; want true", ran, err)
	}
}

// TestDriftMetricsEmptyDayShape pins §6's shape on a day with no data: the
// §6 channels are present, the counts are zero and no wait field is written.
func TestDriftMetricsEmptyDayShape(t *testing.T) {
	s, _ := searchTestStore(t)
	ctx := t.Context()
	m, err := s.BuildDriftMetrics(ctx, "2026-11-18", TaskDrift{}, TaskHygieneReport{})
	if err != nil {
		t.Fatal(err)
	}
	raw, err := json.Marshal(m)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(raw), "operator_wait") {
		t.Fatalf("the document must not carry operator-wait fields: %s", raw)
	}
	for _, ch := range []string{DecisionChannelConsole, DecisionChannelDots, DecisionChannelSession, DecisionChannelCLI} {
		if _, ok := m.DecisionAnswers[ch]; !ok {
			t.Fatalf("decision answers lack channel %q: %v", ch, m.DecisionAnswers)
		}
	}
	if m.OrdersCreated != 0 || m.OrdersAcked != 0 || m.OrderAckP50S != nil {
		t.Fatalf("empty day orders = %+v", m)
	}
}

// TestDriftDeliverySkipsExplicitTasks pins the explicit-task skip (hk 5112
// track B-2) inside the delivery: an explicit task with a merged change is a
// reminder for its owner (explicit_all_settled), never a mechanical row, and
// hygiene proposes no close for it.
func TestDriftDeliverySkipsExplicitTasks(t *testing.T) {
	s, pool := searchTestStore(t)
	ctx := t.Context()
	explicit := flowTask(t, s, pool, "implement", StateDeveloping, true)
	auto := flowTask(t, s, pool, "implement", StateDeveloping, true)
	if _, _, err := s.SetTaskCloseRule(ctx, explicit.ID, CloseRuleExplicit, "tester", "programme task"); err != nil {
		t.Fatal(err)
	}
	send(t, s, TaskSourceEvent{Source: SourceMergewakePR, SourceRef: testPR(5112301), TaskID: explicit.ID})
	send(t, s, TaskSourceEvent{Source: SourceMergewakePR, SourceRef: testPR(5112302), TaskID: auto.ID})
	if _, err := pool.Exec(ctx, `UPDATE changes SET state='merged' WHERE repo='example/app' AND pr_number IN (5112301,5112302)`); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	drift := driftAt(t, s, now, DriftDefaultMergedDays)
	if ids := driftIDs(drift.MergedPRNotMerged); ids[explicit.ID] || !ids[auto.ID] {
		t.Fatalf("merged_pr_not_merged ids %v, want the auto task only", ids)
	}
	if ids := driftIDs(drift.ExplicitAllSettled); !ids[explicit.ID] {
		t.Fatalf("explicit_all_settled ids %v, want the explicit task", ids)
	}
	rep, err := s.TaskHygiene(ctx, now, "", true)
	if err != nil {
		t.Fatal(err)
	}
	for _, c := range rep.MechanicalCloses {
		if c.TaskID == explicit.ID {
			t.Fatalf("hygiene proposes a close for explicit task %d: %+v", explicit.ID, c)
		}
	}
	ds := GroupDriftForDelivery(drift, nil)
	var lane *DriftLaneDelivery
	for i := range ds {
		for _, r := range ds[i].Rows {
			if r.Task.ID == explicit.ID {
				if r.Class != "explicit_all_settled" {
					t.Fatalf("explicit task listed as %q, want explicit_all_settled", r.Class)
				}
				lane = &ds[i]
			}
		}
	}
	if lane == nil {
		t.Fatalf("delivery has no reminder row for explicit task %d", explicit.ID)
	}
	text := DriftLaneNoticeText(DriftDayOf(now), *lane)
	want := "explicit_all_settled #" + strconv.FormatInt(explicit.ID, 10)
	if !strings.Contains(text, want) {
		t.Fatalf("lane text lacks %q:\n%s", want, text)
	}
	if strings.Contains(text, "merged_pr_not_merged #"+strconv.FormatInt(explicit.ID, 10)) {
		t.Fatalf("lane text lists the explicit task as mechanical:\n%s", text)
	}
}

// TestMetricsPrefixExcludedFromMirror pins the metrics/ exclusion from the
// YouTrack article mirror (hk 5112 track B-3, design §6): counted, not
// mirrored.
func TestMetricsPrefixExcludedFromMirror(t *testing.T) {
	if !YTArticleExcluded("metrics/waits/2026-11-18", 0) {
		t.Fatal("metrics/waits/2026-11-18 should be excluded")
	}
	if YTArticleExcluded("design/2026-11-18/hk5112-track-b", 0) {
		t.Fatal("design docs must still mirror")
	}
}

// TestGroupDriftForDelivery_DeliveryLaneMap: a listed task whose id is in the
// delivery map goes to that lane, in every class it appears in; an unmapped
// task keeps its own lane.
func TestGroupDriftForDelivery_DeliveryLaneMap(t *testing.T) {
	since := time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC)
	drift := TaskDrift{
		IdleStarted:         TaskDriftClass{Count: 2, Tasks: []TaskDriftTask{driftTask(1, "builder-x", "mapped", since), driftTask(2, "builder-y", "unmapped", since)}},
		MergedWithoutDeploy: TaskDriftClass{Count: 1, Tasks: []TaskDriftTask{driftTask(1, "builder-x", "mapped merge", since)}},
	}
	got := GroupDriftForDelivery(drift, map[int64]string{1: "d-lane"})
	if len(got) != 2 || got[0].Lane != "builder-y" || got[1].Lane != "d-lane" {
		t.Fatalf("lanes = %+v", got)
	}
	if len(got[1].Rows) != 1 || got[1].Rows[0].Task.ID != 1 || got[1].MergedWithoutDeploy != 1 {
		t.Fatalf("d-lane delivery = %+v", got[1])
	}
	if len(got[0].Rows) != 1 || got[0].Rows[0].Task.ID != 2 {
		t.Fatalf("builder-y delivery = %+v", got[0])
	}
	for _, d := range got {
		if d.Lane == "builder-x" {
			t.Fatalf("drift still goes to the task lane: %+v", got)
		}
	}
	if text := DriftLaneNoticeText("2026-11-18", got[1]); !strings.Contains(text, "lane=builder-x") || strings.Contains(text, "lane=d-lane") {
		t.Fatalf("design-lane notice must name the task lane once, in the row:\n%s", text)
	}
}

// TestDriftNoticesDeliverToProjectDesignLane: a drift row for a task in a
// project with a design lane goes to that lane, not the task lane. A task with
// no project, or in a project with an empty design lane, goes to its own lane.
// The summary's per-lane counts follow the delivery lane.
func TestDriftNoticesDeliverToProjectDesignLane(t *testing.T) {
	s, pool := searchTestStore(t)
	ctx := t.Context()
	dotsNoteProject(t, s, "drift-proj", "d-lane")
	dotsNoteProject(t, s, "drift-plain", "")
	inProject := dotsNoteTask(t, s, "builder-x", "drift-proj", "in design project")
	plain := dotsNoteTask(t, s, "builder-z", "drift-plain", "in plain project")
	// CreateTask requires a project, so the no-project case is a legacy row:
	// create it in a project, then clear its stored project by id.
	unproj := dotsNoteTask(t, s, "builder-w", "drift-plain", "no project")
	if _, err := pool.Exec(ctx, s.q(`UPDATE tasks SET project=NULL WHERE id=$1`, `UPDATE tasks SET project=NULL WHERE id=?`), unproj.ID); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	day := DriftDayOf(now)
	since := now.Add(-48 * time.Hour)
	drift := TaskDrift{IdleStarted: TaskDriftClass{Count: 3, Tasks: []TaskDriftTask{
		{ID: inProject.ID, Lane: "builder-x", Title: inProject.Title, Kind: "ops", State: inProject.State, Since: since},
		{ID: plain.ID, Lane: "builder-z", Title: plain.Title, Kind: "ops", State: plain.State, Since: since},
		{ID: unproj.ID, Lane: "builder-w", Title: unproj.Title, Kind: "ops", State: unproj.State, Since: since},
	}}}
	if _, err := s.EnqueueDriftNotices(ctx, now, drift, TaskHygieneReport{}); err != nil {
		t.Fatal(err)
	}
	// outboxText returns the body of one drift outbox row, or "" when no row
	// has that event id.
	outboxText := func(eventID string) string {
		var text string
		err := pool.QueryRow(ctx, `SELECT text FROM notification_outbox WHERE kind=$1 AND event_id=$2`, OutboxKindTaskDrift, eventID).Scan(&text)
		if errors.Is(err, ErrNoRows) {
			return ""
		}
		if err != nil {
			t.Fatal(err)
		}
		return text
	}
	if text := outboxText(DriftNoticeEventID("d-lane", day)); !strings.Contains(text, "idle_started #"+strconv.FormatInt(inProject.ID, 10)+" ") || !strings.Contains(text, "lane=builder-x") {
		t.Fatalf("d-lane notice lacks the project task:\n%s", text)
	}
	if text := outboxText(DriftNoticeEventID("builder-x", day)); text != "" {
		t.Fatalf("task lane builder-x got a drift notice for a design-lane task:\n%s", text)
	}
	if text := outboxText(DriftNoticeEventID("builder-z", day)); !strings.Contains(text, "idle_started #"+strconv.FormatInt(plain.ID, 10)) {
		t.Fatalf("empty design lane notice lacks its task:\n%s", text)
	}
	if text := outboxText(DriftNoticeEventID("builder-w", day)); !strings.Contains(text, "idle_started #"+strconv.FormatInt(unproj.ID, 10)) {
		t.Fatalf("no-project notice lacks its task:\n%s", text)
	}
	summary := outboxText(DriftSummaryEventID(day))
	if !strings.Contains(summary, "idle_started: 3 (builder-w:1 builder-z:1 d-lane:1)") {
		t.Fatalf("summary counts follow the task lane, not the delivery lane:\n%s", summary)
	}
}

func driftCaseLegacyDiscussionOwner(t *testing.T, s *Store) {
	ctx := t.Context()
	task := ordersTask(t, s, "legacy owner drift")
	args := []any{task.project, LaneDiscussion}
	if s.dialect == mysqlDialect {
		args = []any{LaneDiscussion, task.project}
	}
	if _, err := s.db().Exec(ctx, s.q(
		`UPDATE task_projects SET design_lane=$2 WHERE name=$1`,
		`UPDATE task_projects SET design_lane=? WHERE name=?`), args...); err != nil {
		t.Fatal(err)
	}
	now := time.Now().UTC()
	day := DriftDayOf(now)
	drift := TaskDrift{IdleStarted: TaskDriftClass{Count: 1, Tasks: []TaskDriftTask{{
		ID: task.task.ID, Lane: task.task.Lane, Title: task.task.Title, Kind: task.task.Kind, State: task.task.State, Since: now.Add(-48 * time.Hour),
	}}}}
	if _, err := s.EnqueueDriftNotices(ctx, now, drift, TaskHygieneReport{}); err != nil {
		t.Fatal(err)
	}
	var target string
	if err := s.db().QueryRow(ctx, s.q(
		`SELECT target_lane FROM notification_outbox WHERE kind=$1 AND event_id=$2`,
		`SELECT target_lane FROM notification_outbox WHERE kind=? AND event_id=?`),
		OutboxKindTaskDrift, DriftNoticeEventID(OperatorDeskLane, day)).Scan(&target); err != nil {
		t.Fatal(err)
	}
	if target != OperatorDeskLane {
		t.Fatalf("legacy discussion drift notice target = %q, want %q", target, OperatorDeskLane)
	}
	var discussion int
	if err := s.db().QueryRow(ctx, s.q(
		`SELECT count(*) FROM notification_outbox WHERE kind=$1 AND event_id=$2`,
		`SELECT count(*) FROM notification_outbox WHERE kind=? AND event_id=?`),
		OutboxKindTaskDrift, DriftNoticeEventID(LaneDiscussion, day)).Scan(&discussion); err != nil {
		t.Fatal(err)
	}
	if discussion != 0 {
		t.Fatalf("legacy discussion drift notice was also queued for discussion: rows=%d", discussion)
	}
}

// TestDriftEnqueueSplitsLongLaneDelivery: a lane whose delivery is several
// parts writes one outbox row per part, once; a repeat the same day writes
// nothing. The lane name is unique to this test.
func TestDriftEnqueueSplitsLongLaneDelivery(t *testing.T) {
	s, pool := searchTestStore(t)
	ctx := t.Context()
	lane := "split-lane-7223"
	now := time.Date(2026, 11, 18, 1, 0, 0, 0, time.UTC)
	since := time.Date(2026, 11, 10, 0, 0, 0, 0, time.UTC)
	rows := longDriftRows(lane, 40, since)
	drift := TaskDrift{IdleStarted: TaskDriftClass{Count: len(rows)}}
	for _, r := range rows {
		drift.IdleStarted.Tasks = append(drift.IdleStarted.Tasks, r.Task)
	}
	wantParts := len(driftNoticeParts("2026-11-18", DriftLaneDelivery{Lane: lane, Rows: rows}, LaneTextMaxBytes))
	if wantParts < 2 {
		t.Fatalf("fixture makes %d parts, want several", wantParts)
	}
	if n, err := s.EnqueueDriftNotices(ctx, now, drift, TaskHygieneReport{}); err != nil || n != wantParts+1 {
		t.Fatalf("enqueue = %d, %v; want %d (parts + summary)", n, err, wantParts+1)
	}
	if n, err := s.EnqueueDriftNotices(ctx, now.Add(5*time.Minute), drift, TaskHygieneReport{}); err != nil || n != 0 {
		t.Fatalf("repeat enqueue = %d, %v; want 0", n, err)
	}
	laneRows, err := pool.Query(ctx, `SELECT event_id,text FROM notification_outbox WHERE kind='task_drift' AND target_lane='split-lane-7223' ORDER BY id`)
	if err != nil {
		t.Fatal(err)
	}
	defer laneRows.Close()
	var events []string
	for laneRows.Next() {
		var event, text string
		if err := laneRows.Scan(&event, &text); err != nil {
			t.Fatal(err)
		}
		if len(text) > LaneTextMaxBytes {
			t.Fatalf("%s is %d bytes, limit %d", event, len(text), LaneTextMaxBytes)
		}
		events = append(events, event)
	}
	if err := laneRows.Err(); err != nil {
		t.Fatal(err)
	}
	if len(events) != wantParts {
		t.Fatalf("lane rows = %d, want %d: %v", len(events), wantParts, events)
	}
	if events[0] != "drift-split-lane-7223-2026-11-18" || events[1] != "drift-split-lane-7223-2026-11-18-p2" {
		t.Fatalf("event ids = %v", events)
	}
}
