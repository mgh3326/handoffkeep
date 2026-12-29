package mcp

import (
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/handoffkeep/internal/store"
)

func TestCheckRunsListRefusesInvalidInput(t *testing.T) {
	session := newMetaSession(t, nil)
	for _, args := range []map[string]any{{"project": ""}, {"project": "game", "number": -1}, {"project": "game", "limit": 101}} {
		if _, failed := toolText(t, session, "check_runs_list", args); !failed {
			t.Fatalf("accepted %v", args)
		}
	}
}

func TestCheckRunsListExplicitZero(t *testing.T) {
	session := newMetaSession(t, nil)
	// An empty project keeps this refusal test independent of a database.
	text, failed := toolText(t, session, "check_runs_list", map[string]any{"project": "", "number": 0})
	if !failed || !strings.Contains(text, "number") {
		t.Fatalf("%v %s", failed, text)
	}
}

func TestCheckRunsList(t *testing.T) {
	st := newOperatorStore(t)
	ctx := t.Context()
	for i := range 2 {
		in := store.CheckRunInput{StartedAt: time.Now().UTC().Add(time.Duration(i) * time.Hour), Where: "test-mac", Head: "main", Drives: []store.CheckDrive{{Name: "road", Verdict: "pass"}}}
		if _, err := st.AddCheckRun(ctx, "experiment", nil, in, "tester"); err != nil {
			t.Fatal(err)
		}
	}
	session := newMetaSession(t, st)
	if _, bad := toolText(t, session, "check_runs_list", map[string]any{"project": "experiment", "number": 0}); !bad {
		t.Fatal("zero listed history")
	}
	type result struct {
		Runs []store.CheckRun `json:"runs"`
	}
	for _, tc := range []struct {
		args map[string]any
		want int64
	}{
		{map[string]any{"project": "experiment", "limit": 1}, 2},
		{map[string]any{"project": "experiment", "number": 1}, 1},
	} {
		got := callTool[result](t, session, "check_runs_list", tc.args)
		if len(got.Runs) != 1 || got.Runs[0].Number != tc.want {
			t.Fatalf("%+v", got)
		}
	}
	if _, failed := toolText(t, session, "check_runs_list", map[string]any{"project": "experiment", "number": 3}); !failed {
		t.Fatal("unknown number accepted")
	}
}
