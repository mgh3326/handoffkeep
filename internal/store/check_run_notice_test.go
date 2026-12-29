package store

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"
)

func TestCheckRunNoticeDecision(t *testing.T) {
	rule := CheckRunDue{DueMerges: 8, DueHours: 14, NotifiedRun: 1}
	for _, tc := range []struct {
		name        string
		run, merges int64
		elapsed     time.Duration
		want        bool
	}{
		{"no run", 0, 8, 14 * time.Hour, false},
		{"already sent", 1, 8, 14 * time.Hour, false},
		{"no merge", 2, 0, 24 * time.Hour, false},
		{"merge threshold", 2, 8, time.Minute, true},
		{"hour threshold", 2, 1, 14 * time.Hour, true},
		{"below both", 2, 7, 14*time.Hour - time.Second, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := rule.due(tc.run, tc.merges, int64(tc.elapsed/time.Hour)); got != tc.want {
				t.Fatalf("due=%t, want %t", got, tc.want)
			}
		})
	}
}

func TestCheckRunNoticeText(t *testing.T) {
	n := CheckRunNotice{Project: "road", Run: 4, Merges: 8}
	got := n.text(time.Date(2026, 12, 30, 2, 47, 0, 0, time.UTC), 3, CheckRunDue{DueMerges: 8, DueHours: 14})
	const want = "[check-run] road: 점검 실행 시기 | 4차 실행(12-30 11:47) 이후 PR 8개 머지, 3시간 지남 | 기준: PR 8개 또는 14시간 | 미뤄도 됩니다. 기록: handoffkeep tasks check-run add --project road --file <파일>"
	if got != want {
		t.Fatalf("notice=%q, want %q", got, want)
	}
}

func init() {
	registerTaskAreaCase("check-run/count-and-rearm", caseCheckRunCount)
	registerTaskAreaCase("check-run/replay", caseCheckRunReplay)
	registerTaskAreaCase("check-run/rollback", caseCheckRunRollback)
}

func checkNoticeProject(t *testing.T, s *Store, project, lane string, merges int64) Task {
	t.Helper()
	dotsNoteProject(t, s, project, lane)
	_, err := s.SetCheckRunDue(t.Context(), project, CheckRunRule{Merges: merges, Hours: 14}, "tester")
	flowMust(t, err)
	return dotsNoteTask(t, s, "game", project, "check run")
}

func checkNoticeEvent(t *testing.T, s *Store, e taskEventInput) {
	t.Helper()
	ctx := t.Context()
	tx, release, err := s.begin(ctx)
	flowMust(t, err)
	defer release()
	defer tx.Rollback(ctx)
	e.From, e.By, e.SourceRef = StateReviewing, "tester", flowCaseName("event")
	id, _, err := insertEvent(ctx, tx, e)
	flowMust(t, err)
	if id == 0 {
		t.Fatal("missing event")
	}
	flowMust(t, tx.Commit(ctx))
}

func checkMerge(id int64, at time.Time, pr string) taskEventInput {
	return taskEventInput{TaskID: id, At: at, To: StateMerged, Source: SourceMergewakeMerge, Refs: TaskRefs{PR: pr}}
}

func checkNoticePass(t *testing.T, s *Store, now time.Time, want ...CheckRunNotice) {
	t.Helper()
	got, err := s.NotifyDueCheckRuns(t.Context(), now)
	flowMust(t, err)
	if !slices.Equal(got, want) {
		t.Fatalf("notices=%+v, want %+v", got, want)
	}
}

func checkNoticeRows(t *testing.T, s *Store, want int) []NotificationOutbox {
	t.Helper()
	rows, err := s.ListUnsentNotifications(t.Context(), 1000, time.Time{})
	flowMust(t, err)
	var notices []NotificationOutbox
	for _, r := range rows {
		if strings.HasPrefix(r.EventID, "check-run-due:") {
			notices = append(notices, r)
		}
	}
	if len(notices) != want {
		t.Fatalf("outbox=%+v, want %d rows", notices, want)
	}
	return notices
}

func caseCheckRunCount(t *testing.T, s *Store) {
	ctx := t.Context()
	const project = "road"
	x := checkNoticeProject(t, s, project, "road-design", 2)
	dotsNoteProject(t, s, "other-road", "")
	other := dotsNoteTask(t, s, "game", "other-road", "other task")
	in := sampleCheckRun()
	start := in.StartedAt.Add(123456 * time.Microsecond)
	in.StartedAt = start
	now := start.Add(14 * time.Hour)
	checkNoticePass(t, s, now)
	_, err := s.AddCheckRun(ctx, project, nil, in, "tester")
	flowMust(t, err)
	base := checkMerge(x.ID, start, "repo#1")
	ignored := checkMerge(x.ID, start, "repo#2")
	ignored.NotApplied = true
	wrong := checkMerge(x.ID, start, "repo#3")
	wrong.Source = "manual"
	metadata := checkMerge(x.ID, start, "repo#4")
	metadata.Kind = "metadata"
	for _, e := range []taskEventInput{base, base, ignored, wrong, metadata, checkMerge(x.ID, start, ""), checkMerge(other.ID, start, "repo#5"), checkMerge(x.ID, start.Add(-time.Microsecond), "repo#6")} {
		checkNoticeEvent(t, s, e)
	}
	checkNoticePass(t, s, now.Add(-time.Second))
	checkNoticeRows(t, s, 0)
	first := CheckRunNotice{Project: project, Run: 1, Merges: 1}
	checkNoticePass(t, s, now, first)
	checkNoticePass(t, s, now)
	in.Note = "changed"
	_, err = s.ReplaceCheckRun(ctx, project, 1, in, "tester")
	flowMust(t, err)
	checkNoticePass(t, s, now)
	_, err = s.SetCheckRunDue(ctx, project, CheckRunRule{Off: true}, "tester")
	flowMust(t, err)
	_, err = s.SetCheckRunDue(ctx, project, CheckRunRule{Merges: 2, Hours: 14}, "tester")
	flowMust(t, err)
	checkNoticePass(t, s, now)
	d, err := s.GetCheckRunDue(ctx, project)
	if err != nil || d.NotifiedRun != 1 {
		t.Fatalf("restored marker=%+v err=%v", d, err)
	}
	in.StartedAt = now
	_, err = s.AddCheckRun(ctx, project, nil, in, "tester")
	flowMust(t, err)
	checkNoticePass(t, s, now.Add(14*time.Hour))
	checkNoticeEvent(t, s, checkMerge(x.ID, now, "repo#7"))
	checkNoticePass(t, s, now.Add(14*time.Hour), CheckRunNotice{Project: project, Run: 2, Merges: 1})
	for i, r := range checkNoticeRows(t, s, 2) {
		if r.Kind != OutboxKindTaskDrift || r.TargetLane != "road-design" || r.EventID != fmt.Sprintf("check-run-due:road:%d", i+1) {
			t.Fatalf("notice %+v", r)
		}
	}
}

func caseCheckRunReplay(t *testing.T, s *Store) {
	x := checkNoticeProject(t, s, "replay", "", 8)
	in := sampleCheckRun()
	_, err := s.AddCheckRun(t.Context(), "replay", nil, in, "tester")
	flowMust(t, err)
	for i := 1; i <= 26; i++ {
		at := in.StartedAt.Add(time.Duration(i) * 5 * time.Minute)
		checkNoticeEvent(t, s, checkMerge(x.ID, at, fmt.Sprintf("repo#%d", i)))
		if i == 8 {
			checkNoticePass(t, s, at, CheckRunNotice{Project: "replay", Run: 1, Merges: 8})
		} else {
			checkNoticePass(t, s, at)
		}
	}
	in.StartedAt = in.StartedAt.Add(3 * time.Hour)
	_, err = s.AddCheckRun(t.Context(), "replay", nil, in, "tester")
	flowMust(t, err)
	checkNoticePass(t, s, in.StartedAt)
	r := checkNoticeRows(t, s, 1)[0]
	if r.TargetLane != "operator-desk" || r.EventID != "check-run-due:replay:1" {
		t.Fatalf("notice %+v", r)
	}
}

func caseCheckRunRollback(t *testing.T, s *Store) {
	ctx := t.Context()
	in := sampleCheckRun()
	for i, project := range []string{"bad-road", "good-road"} {
		x := checkNoticeProject(t, s, project, "", 1)
		seed := int64(i + 1)
		_, err := s.AddCheckRun(ctx, project, &seed, in, "tester")
		flowMust(t, err)
		checkNoticeEvent(t, s, checkMerge(x.ID, in.StartedAt, "repo#1"))
	}
	// Refuse the first project's marker after its outbox insert.
	_, err := s.db().Exec(ctx, "ALTER TABLE check_run_due ADD CONSTRAINT reject_first CHECK (notified_run <> 1)")
	flowMust(t, err)
	got, err := s.NotifyDueCheckRuns(ctx, in.StartedAt)
	if err == nil || !strings.Contains(err.Error(), "bad-road") || len(got) != 1 || got[0].Project != "good-road" {
		t.Fatalf("pass=%+v err=%v", got, err)
	}
	if row := checkNoticeRows(t, s, 1)[0]; row.EventID != "check-run-due:good-road:2" {
		t.Fatalf("notice %+v", row)
	}
	for project, want := range map[string]int64{"bad-road": 0, "good-road": 2} {
		d, err := s.GetCheckRunDue(ctx, project)
		if err != nil || d.NotifiedRun != want {
			t.Fatalf("%s marker=%+v err=%v", project, d, err)
		}
	}
}
