package ui

import (
	"log"
	"net/http"
	"net/http/httptest"
	"regexp"
	"strings"
	"testing"
	"time"
)

func TestBoardTasksServerTiming(t *testing.T) {
	fixture := newYTRouteFixture(t)
	task := fixture.task(t, "timed task")
	entries := regexp.MustCompile(`^[a-z]+;dur=[0-9]+\.[0-9]$`)
	check := func(t *testing.T, h *Handler, path string, want []string) {
		t.Helper()
		rec := httptest.NewRecorder()
		h.boardTasks(rec, httptest.NewRequest(http.MethodGet, path, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		values := rec.Header().Values("Server-Timing")
		if len(values) != 1 {
			t.Fatalf("Server-Timing = %q, want one header", values)
		}
		got := strings.Split(values[0], ", ")
		if len(got) != len(want) {
			t.Fatalf("Server-Timing = %q, want entries %v", values[0], want)
		}
		for i, entry := range got {
			if !entries.MatchString(entry) {
				t.Fatalf("Server-Timing entry = %q, want one decimal ms", entry)
			}
			if name := strings.SplitN(entry, ";", 2)[0]; name != want[i] {
				t.Fatalf("Server-Timing[%d] = %q, want %q", i, entry, want[i])
			}
		}
	}

	hkHandler := &Handler{store: fixture.st}
	check(t, hkHandler, "/ui/api/board/tasks?project=experiment", []string{"tasks", "boards", "jobs", "tr", "total"})

	check(t, fixture.h, "/ui/api/board/tasks", []string{"yt", "boards", "jobs", "tr", "total"})

	fixture.fake.set(ytIssue("2-1", task.ID, "timed yt task", "developing", "handoffkeep", 0))
	check(t, fixture.h, "/ui/api/board/tasks", []string{"yt", "tasks", "boards", "jobs", "tr", "total"})
}

func TestBoardTasksSlowLogHandler(t *testing.T) {
	fixture := newYTRouteFixture(t)
	fixture.task(t, "slow task")
	stepping := func(step time.Duration) func() time.Time {
		now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
		return func() time.Time {
			current := now
			now = now.Add(step)
			return current
		}
	}
	var logs strings.Builder
	oldOutput := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(oldOutput) })
	call := func(step time.Duration) {
		t.Helper()
		h := &Handler{store: fixture.st, boardNow: stepping(step)}
		rec := httptest.NewRecorder()
		h.boardTasks(rec, httptest.NewRequest(http.MethodGet, "/ui/api/board/tasks?project=experiment", nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
	}
	call(time.Millisecond)
	if got := logs.String(); got != "" {
		t.Fatalf("below threshold logged %q", got)
	}
	call(200 * time.Millisecond)
	output := strings.TrimSpace(logs.String())
	lines := strings.Split(output, "\n")
	if len(lines) != 1 || !strings.Contains(lines[0], "ui.board_tasks_slow ") {
		t.Fatalf("slow log = %q, want one ui.board_tasks_slow line", output)
	}
	for _, field := range []string{"total_ms=", "yt_ms=", "tasks_ms=", "boards_ms=", "jobs_ms=", "tr_ms=", `rows=1 project="experiment"`} {
		if !strings.Contains(lines[0], field) {
			t.Fatalf("slow log %q missing %q", lines[0], field)
		}
	}
	if strings.Contains(lines[0], "failed=") {
		t.Fatalf("success slow log %q has failed field", lines[0])
	}
}

func TestBoardTasksSlowLogFailure(t *testing.T) {
	fixture := newYTRouteFixture(t)
	fixture.fake.setFail(true)
	stepping := func(step time.Duration) func() time.Time {
		now := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
		return func() time.Time {
			current := now
			now = now.Add(step)
			return current
		}
	}
	var logs strings.Builder
	oldOutput := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(oldOutput) })
	call := func(step time.Duration) {
		t.Helper()
		h := &Handler{store: fixture.st, ytTasks: fixture.h.ytTasks, boardNow: stepping(step)}
		rec := httptest.NewRecorder()
		h.boardTasks(rec, httptest.NewRequest(http.MethodGet, "/ui/api/board/tasks", nil))
		if rec.Code != http.StatusBadGateway {
			t.Fatalf("status=%d body=%s", rec.Code, rec.Body.String())
		}
		if got := rec.Header().Values("Server-Timing"); len(got) != 0 {
			t.Fatalf("failed request Server-Timing = %q, want none", got)
		}
	}
	slowLines := func() []string {
		var out []string
		for _, line := range strings.Split(strings.TrimSpace(logs.String()), "\n") {
			if strings.Contains(line, "ui.board_tasks_slow ") {
				out = append(out, line)
			}
		}
		return out
	}
	call(200 * time.Millisecond)
	if got := slowLines(); len(got) != 0 {
		t.Fatalf("fast failure logged slow line %q (all logs %q)", got, logs.String())
	}
	logs.Reset()
	call(500 * time.Millisecond)
	slow := slowLines()
	if len(slow) != 1 {
		t.Fatalf("slow failure logs = %q, want one ui.board_tasks_slow line", logs.String())
	}
	line := slow[0]
	for _, field := range []string{"total_ms=1500.0", "yt_ms=500.0", "tasks_ms=-", "boards_ms=0.0", "jobs_ms=0.0", "tr_ms=0.0", "rows=0", "failed=true"} {
		if !strings.Contains(line, field) {
			t.Fatalf("slow failure log %q missing %q", line, field)
		}
	}
}

func TestBoardTasksSlowLogThreshold(t *testing.T) {
	base := time.Date(2026, 12, 21, 12, 0, 0, 0, time.UTC)
	stamp := func(ms int) time.Time { return base.Add(time.Duration(ms) * time.Millisecond) }
	script := func(finishMS int) []time.Time {
		return []time.Time{
			stamp(0),
			stamp(0), stamp(12),
			stamp(12), stamp(32),
			stamp(32), stamp(62),
			stamp(62), stamp(102),
			stamp(102), stamp(152),
			stamp(finishMS),
		}
	}
	cases := []struct {
		name      string
		finishMS  int
		tasksRan  bool
		failed    bool
		wantLines int
		wantLog   string
	}{
		{name: "at threshold logs once", finishMS: 1000, tasksRan: true, wantLines: 1, wantLog: `ui.board_tasks_slow total_ms=1000.0 yt_ms=12.0 tasks_ms=20.0 boards_ms=30.0 jobs_ms=40.0 tr_ms=50.0 rows=3 project="example"`},
		{name: "below threshold logs nothing", finishMS: 999, tasksRan: true, wantLines: 0},
		{name: "no task lookup failure logs dash and failed", finishMS: 1000, tasksRan: false, failed: true, wantLines: 1, wantLog: `ui.board_tasks_slow total_ms=1000.0 yt_ms=12.0 tasks_ms=- boards_ms=30.0 jobs_ms=40.0 tr_ms=50.0 rows=3 project="example" failed=true`},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			times := script(tc.finishMS)
			next := 0
			clock := func() time.Time {
				if next >= len(times) {
					t.Fatal("board timing clock called beyond script")
				}
				now := times[next]
				next++
				return now
			}
			timing := newBoardTasksTiming(clock)
			timing.failed = tc.failed
			start := timing.stepStart()
			timing.yt = timing.stepSince(start)
			timing.ytRan = true
			timing.tasksRan = tc.tasksRan
			start = timing.stepStart()
			timing.tasks = timing.stepSince(start)
			start = timing.stepStart()
			timing.boards = timing.stepSince(start)
			start = timing.stepStart()
			timing.jobs = timing.stepSince(start)
			start = timing.stepStart()
			timing.tr = timing.stepSince(start)
			timing.finish(3, "example")
			if next != len(times) {
				t.Fatalf("clock calls = %d, want %d", next, len(times))
			}

			var logs strings.Builder
			oldOutput := log.Writer()
			log.SetOutput(&logs)
			defer log.SetOutput(oldOutput)
			timing.logSlow()
			output := strings.TrimSpace(logs.String())
			lines := 0
			if output != "" {
				lines = len(strings.Split(output, "\n"))
			}
			if lines != tc.wantLines {
				t.Fatalf("log lines = %d, want %d: %q", lines, tc.wantLines, output)
			}
			if tc.wantLines > 0 && !strings.Contains(output, tc.wantLog) {
				t.Fatalf("slow log = %q, want %q", output, tc.wantLog)
			}
			if strings.Contains(timing.serverTiming(), "yt;dur=12.0") == false {
				t.Fatalf("server timing = %q", timing.serverTiming())
			}
		})
	}
}
