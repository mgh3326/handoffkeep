package store

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/handoffkeep/internal/guard"
)

func runValue(x float64) *float64 { return &x }

func sampleCheckRun() CheckRunInput {
	return CheckRunInput{StartedAt: time.Date(2026, 12, 30, 2, 47, 0, 0, time.UTC), Where: "test-mac", Head: "main 9defbfd44", Drives: []CheckDrive{{Name: "road", Verdict: "pass"}}}
}

func TestCheckRunValidation(t *testing.T) {
	secret := "ghp_" + strings.Repeat("a", 36)
	for _, tc := range []struct {
		field  string
		change func(*CheckRunInput)
	}{
		{"started_at", func(in *CheckRunInput) { in.StartedAt = time.Time{} }},
		{"ended_at", func(in *CheckRunInput) { end := in.StartedAt.Add(-time.Second); in.EndedAt = &end }},
		{"where", func(in *CheckRunInput) { in.Where = " " }},
		{"head", func(in *CheckRunInput) { in.Head = "" }},
		{"drives", func(in *CheckRunInput) { in.Drives = nil }},
		{"drives", func(in *CheckRunInput) { in.Drives = make([]CheckDrive, 51) }},
		{"findings", func(in *CheckRunInput) { in.Findings = make([]CheckFinding, 51) }},
		{"figures", func(in *CheckRunInput) { in.Figures = make([]CheckFigure, 51) }},
		{"drives[0].name", func(in *CheckRunInput) { in.Drives[0].Name = "" }},
		{"drives[0].verdict", func(in *CheckRunInput) { in.Drives[0].Verdict = "PASS" }},
		{"drives[0].minutes", func(in *CheckRunInput) { in.Drives[0].Minutes = runValue(-1) }},
		{"findings[0].task", func(in *CheckRunInput) { in.Findings = []CheckFinding{{Note: "fault"}} }},
		{"findings[0].note", func(in *CheckRunInput) { in.Findings = []CheckFinding{{Task: 1}} }},
		{"figures[0].name", func(in *CheckRunInput) { in.Figures = []CheckFigure{{Value: runValue(1)}} }},
		{"figures[0].value", func(in *CheckRunInput) { in.Figures = []CheckFigure{{Name: "draws"}} }},
		{"figures[1].name", func(in *CheckRunInput) {
			f := CheckFigure{Name: "draws", Value: runValue(0)}
			in.Figures = []CheckFigure{f, f}
		}},
		{"note", func(in *CheckRunInput) { in.Note = strings.Repeat("x", MaxBytes+1) }},
		{"drives[0].note", func(in *CheckRunInput) { in.Drives[0].Note = secret }},
	} {
		in := sampleCheckRun()
		tc.change(&in)
		err := in.validate()
		if err == nil || !strings.Contains(err.Error(), tc.field) {
			t.Errorf("%s: %v", tc.field, err)
		}
		if tc.field == "drives[0].note" {
			if _, ok := guard.SecretPattern(err); !ok {
				t.Errorf("secret: %v", err)
			}
		}
	}
}

func TestCheckRunFigures(t *testing.T) {
	for _, tc := range []struct {
		name string
		gap  int
		unit string
		want bool
	}{
		{"previous", 1, "ms", true}, {"older", 3, "ms", true}, {"boundary", 200, "ms", true}, {"outside", 201, "ms", false}, {"never", 0, "ms", false}, {"unit changed", 1, "s", false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			runs := make([]CheckRun, tc.gap+1)
			runs[0].CheckRunInput.Figures = []CheckFigure{{Name: "mean", Value: runValue(33.39), Unit: "ms"}}
			if tc.gap > 0 {
				runs[tc.gap].Number = 4
				runs[tc.gap].CheckRunInput.Figures = []CheckFigure{{Name: "mean", Value: runValue(33.38), Unit: tc.unit}}
			}
			compareCheckFigures(runs, 1)
			f := runs[0].Figures[0]
			if tc.want {
				if f.Previous == nil || *f.Previous != 33.38 || f.PreviousRun != 4 || f.Change == nil || *f.Change != 0.01 {
					t.Fatalf("%+v", f)
				}
			} else if f.Previous != nil || f.PreviousRun != 0 || f.Change != nil {
				t.Fatalf("%+v", f)
			}
		})
	}
}

func TestCheckRunWire(t *testing.T) {
	// Input-only lists must not hide the enriched output or vice versa.
	r := CheckRun{CheckRunInput: sampleCheckRun(), Number: 4, Findings: []RunFinding{{CheckFinding: CheckFinding{Task: 1, Note: "fix"}, Title: "live", State: "open"}}, Figures: []RunFigure{{CheckFigure: CheckFigure{Name: "fps", Value: runValue(0)}, Previous: runValue(0), PreviousRun: 3, Change: runValue(0)}}}
	body, err := json.Marshal(r)
	if err != nil {
		t.Fatal(err)
	}
	var got CheckRun
	if err = json.Unmarshal(body, &got); err != nil || len(got.Findings) != 1 || got.Findings[0].Title != "live" || len(got.Figures) != 1 || got.Figures[0].Change == nil || *got.Figures[0].Change != 0 || got.StartedAt.IsZero() {
		t.Fatalf("%s: %v", body, err)
	}
}

func TestCheckRuns(t *testing.T) { exerciseCheckRuns(t, schemaStore(t, "checkruns")) }

func exerciseCheckRuns(t *testing.T, s *Store) {
	ctx := t.Context()
	project := "experiment"
	task, err := s.CreateTask(ctx, Task{Lane: "game", Project: projectPtr("handoffkeep"), Title: "draw calls", Kind: "implement", CreatedBy: "tester"})
	if err != nil {
		t.Fatal(err)
	}
	// report/2026-12-29/milestone-run-1 and report/2026-12-30/milestone-run-{2,3}.
	// Use the fixture's task id for hk 11649.
	for i, doc := range []struct {
		start, end, head string
		draws, road      float64
		note             string
	}{
		{"2026-12-29T12:35:13+09:00", "2026-12-29T14:08:19+09:00", "main 635d15426", 791, 8, "mirror markers"},
		{"2026-12-30T00:33:00+09:00", "2026-12-30T00:59:00+09:00", "main a48622ce3", 732, 4, "wipers red"},
		{"2026-12-30T02:47:00+09:00", "2026-12-30T03:19:00+09:00", "main 9defbfd44 + #1593 + #1590", 731, 0, "wipers green"},
	} {
		start, _ := time.Parse(time.RFC3339, doc.start)
		end, _ := time.Parse(time.RFC3339, doc.end)
		in := CheckRunInput{StartedAt: start, EndedAt: &end, Head: doc.head, Where: "test-mac", Note: doc.note,
			Drives:   []CheckDrive{{Name: "road test", Verdict: "pass", Minutes: &doc.road}, {Name: "northern avenue", Verdict: "fail", Note: "draws"}},
			Findings: []CheckFinding{{Task: task.ID, Note: "draws over 700"}},
			Figures:  []CheckFigure{{Name: "worst", Value: &doc.draws, Unit: "draws", Limit: runValue(700), Note: "leg 1"}}}
		var number *int64
		first := int64(4)
		if i == 0 {
			number = &first
		}
		got, err := s.AddCheckRun(ctx, project, number, in, "game")
		if err != nil || !got.Created || got.Run.Number != int64(i+4) {
			t.Fatalf("add %d: %+v %v", i, got, err)
		}
		repeat, err := s.AddCheckRun(ctx, project, number, in, "other")
		if err != nil || repeat.Created || repeat.Run.Number != got.Run.Number || repeat.Run.UpdatedBy != "game" {
			t.Fatalf("repeat %+v %v", repeat, err)
		}
	}
	runs, err := s.ListCheckRuns(ctx, project, 0, 20)
	if err != nil || len(runs) != 3 {
		t.Fatalf("%+v %v", runs, err)
	}
	for i, r := range runs {
		if r.Number != int64(6-i) || r.Where != "test-mac" || r.Head == "" || r.EndedAt == nil || r.StartedAt.IsZero() || r.Note == "" || len(r.Drives) != 2 || r.Drives[0].Minutes == nil || r.Drives[1].Verdict != "fail" || r.Findings[0].Title != task.Title || r.Findings[0].State != task.State || r.Findings[0].Note == "" || *r.Figures[0].Limit != 700 || r.Figures[0].Note == "" {
			t.Fatalf("%+v", r)
		}
	}
	if *runs[0].Figures[0].Change != -1 || runs[0].Figures[0].PreviousRun != 5 {
		t.Fatal(runs[0])
	}
	in := runs[1].CheckRunInput
	in.Figures[0].Value = runValue(730)
	if _, err = s.AddCheckRun(ctx, project, nil, in, "test"); !errors.Is(err, ErrCheckRunConflict) || !strings.Contains(err.Error(), "5") {
		t.Fatalf("conflict %v", err)
	}
	replaced, err := s.ReplaceCheckRun(ctx, project, 5, in, "fix")
	if err != nil || replaced.Run.Number != 5 || replaced.Run.UpdatedBy != "fix" || !replaced.Run.UpdatedAt.After(runs[1].UpdatedAt) {
		t.Fatalf("replace %+v %v", replaced, err)
	}
	runs, err = s.ListCheckRuns(ctx, project, 6, 1)
	if err != nil || len(runs) != 1 || *runs[0].Figures[0].Change != 1 {
		t.Fatalf("after replace %+v %v", runs, err)
	}
	in = sampleCheckRun()
	n := int64(9)
	if _, err = s.AddCheckRun(ctx, project, &n, in, "test"); !errors.Is(err, ErrCheckRunInvalid) {
		t.Fatal(err)
	}
	if _, err = s.AddCheckRun(ctx, "unknown-project", nil, in, "test"); !errors.Is(err, ErrProjectNotFound) {
		t.Fatal(err)
	}
	if _, err = s.ReplaceCheckRun(ctx, project, 9, in, "test"); !errors.Is(err, ErrCheckRunNotFound) {
		t.Fatal(err)
	}
	in.Findings = []CheckFinding{{Task: 999999999, Note: "missing"}}
	if _, err = s.AddCheckRun(ctx, project, nil, in, "test"); !errors.Is(err, ErrFindingTaskNotFound) {
		t.Fatal(err)
	}
	results := make(chan int64, 2)
	for i := range 2 {
		go func() {
			input := sampleCheckRun()
			input.StartedAt = input.StartedAt.Add(time.Duration(i) * time.Second)
			result, e := s.AddCheckRun(ctx, project, nil, input, "test")
			if e != nil {
				t.Error(e)
			}
			results <- result.Run.Number
		}()
	}
	a, b := <-results, <-results
	if min(a, b) != 7 || max(a, b) != 8 {
		t.Fatalf("numbers %d %d", a, b)
	}
	for _, rule := range []CheckRunRule{{Merges: 3, Hours: 6}, {Merges: 1, Hours: 4}, {Off: true}} {
		got, err := s.SetCheckRunDue(ctx, project, rule, "tester")
		if err != nil || got.DueMerges != rule.Merges || got.DueHours != rule.Hours || got.NotifiedRun != 0 {
			t.Fatalf("set %+v %v", got, err)
		}
		read, err := s.GetCheckRunDue(ctx, project)
		if err != nil || read != got {
			t.Fatalf("read %+v %v", read, err)
		}
	}
	for _, rule := range []CheckRunRule{{Hours: 1}, {Merges: -1, Hours: 1}, {Merges: 1}, {Merges: 1, Hours: -1}} {
		if _, err = s.SetCheckRunDue(ctx, project, rule, "tester"); !errors.Is(err, ErrCheckRunInvalid) {
			t.Fatal(err)
		}
	}
}
