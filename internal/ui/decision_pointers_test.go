package ui

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/handoffkeep/internal/cfaccess"
	"github.com/mgh3326/handoffkeep/internal/store"
	"github.com/mgh3326/handoffkeep/internal/testdb"
)

func TestParseDecisionPointer(t *testing.T) {
	sha := strings.Repeat("ab", 32)
	commit := strings.Repeat("ab", 20)
	for line, want := range map[string]string{
		"hk 12":                      "task:12",
		"hk #12":                     "task:12",
		"HK 12":                      "task:12",
		"hk:12":                      "task:12",
		"hk=12":                      "task:12",
		"hk task 12":                 "task:12",
		"hk:task/12":                 "task:12",
		"hk 12 comment 34":           "task:12",
		"hk 12 comment 2026-01-02":   "task:12",
		"hk 12 #2, hk 13 P2, hk 12":  "task:12 task:13",
		"demo@1a2b3c main.go (hk 7)": "task:7",
		"hk 12의 답":                   "task:12",

		"hk doc notes/demo/plan":            "document:notes/demo/plan",
		"hk:doc notes/demo/plan":            "document:notes/demo/plan",
		"hk:doc/notes/demo/plan":            "document:notes/demo/plan",
		"hk:doc notes/demo/hk12-plan.md.":   "document:notes/demo/hk12-plan.md",
		"hk 12, hk:doc notes/a, see hk 13.": "task:12 document:notes/a task:13",
		"notes/demo/plan":                   "document?:notes/demo/plan",
		" notes/demo/plan ":                 "document?:notes/demo/plan",
		"notes/demo/plan#둘째-절":              "document?:notes/demo/plan#둘째-절",
		"see hk:doc notes/demo/plan#two.":   "document:notes/demo/plan#two",
		"hk:doc notes/a#one hk:doc notes/a": "document:notes/a#one document:notes/a",

		"hk:attachment/" + sha:       "attachment:" + sha,
		sha:                          "attachment?:" + sha,
		"sound a.wav sha256 " + sha:  "attachment?:" + sha,
		"sound a.wav sha256:" + sha:  "attachment?:" + sha,
		"sound a.wav sha256 abababa": "",

		"https://console.example/ui/tasks/12":           "task:12",
		"https://console.example/ui/tasks/12?tab=files": "task:12",
		"(https://console.example/ui/doc/notes/plan)":   "document:notes/plan",
		"https://console.example/ui/files/" + sha:       "attachment:" + sha,
		"hk:12 https://console.example/ui/tasks/12":     "task:12",

		// These name none of the three.
		"https://other.example/ui/tasks/12":       "",
		"https://code.example/demo/pull/12":       "",
		"https://code.example/hk:12/" + sha:       "",
		"commit " + commit:                        "",
		"demo PR #12":                             "",
		"demo run 12345":                          "",
		"demo@1a2b3c docs/hk 12-plan.md":          "",
		"migration 20260102_hk12_demo":            "",
		"hk 0":                                    "",
		"hk 123456789012345678901":                "",
		"hk 2026-01-02":                           "",
		"xhk 12":                                  "",
		"hk:doc ../secret":                        "",
		"code:web/demo/views.ts (needs a reader)": "",
		"": "",
	} {
		got := []string{}
		for _, target := range parseDecisionPointer(line, "console.example") {
			kind := target.kind
			if !target.explicit {
				kind += "?"
			}
			ref := target.ref
			if target.section != "" {
				ref += "#" + target.section
			}
			got = append(got, kind+":"+ref)
		}
		if strings.Join(got, " ") != want {
			t.Errorf("%q: got %q, want %q", line, strings.Join(got, " "), want)
		}
	}
	many := strings.Builder{}
	for i := 1; i <= 40; i++ {
		many.WriteString("hk " + strconv.Itoa(i) + ", ")
	}
	if got := len(parseDecisionPointer(many.String(), "")); got != decisionPointerMaxLinks {
		t.Errorf("one line gave %d links, want %d", got, decisionPointerMaxLinks)
	}
}

// TestDecisionDetailPointers reads a request through the console API: every
// line keeps its text, a named target becomes a link with its title, a target
// that is not there says so, and refs is returned as stored.
func TestDecisionDetailPointers(t *testing.T) {
	ctx := context.Background()
	_, dbURL := testdb.Schema(t, "decision_pointers")
	st, err := store.Open(ctx, dbURL)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	h := &Handler{store: st}
	project := "experiment"
	create := func(title string) store.Task {
		t.Helper()
		task, err := st.CreateTask(ctx, store.Task{Lane: "pointers", Title: title, Kind: "implement", CreatedBy: "pointer-test", Project: &project})
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	asked, named := create("the question"), create("the material")
	for _, key := range []string{"notes/demo/plan", "notes/demo/bare"} {
		if _, _, err := st.PutDocument(ctx, store.Document{Key: key, Kind: "note", Body: "demo", CreatedBy: "pointer-test"}); err != nil {
			t.Fatal(err)
		}
	}
	sha := strings.Repeat("c", 64)
	if _, _, err := st.PutAttachment(ctx, store.Attachment{SHA256: sha, SizeBytes: 42, MIME: "audio/wav", OriginalName: "door.wav", CreatedBy: "pointer-test", RefKind: "none"}, 1<<20, 1<<20); err != nil {
		t.Fatal(err)
	}
	namedID := strconv.FormatInt(named.ID, 10)
	refs := []string{"hk " + namedID, "hk:doc notes/demo/bare", "notes/demo/bare", "hk:attachment/" + sha, "hk 999999", "notes/not/there", "demo PR #7"}
	if _, err := st.ClaimTask(ctx, asked.ID, "pointer-test", "job-1", ""); err != nil {
		t.Fatal(err)
	}
	if _, err := st.RecordDecisionRequest(ctx, asked.ID, "pointer-test", store.DecisionRequestInput{
		Question:      "Which one?",
		Options:       store.DecisionOptions{Options: []store.DecisionOption{{Key: "A", Label: "first"}, {Key: "B", Label: "second"}}},
		DefaultAction: "wait",
		Doc:           "notes/demo/plan#둘째",
		Refs:          refs,
	}); err != nil {
		t.Fatal(err)
	}
	list, err := st.ListDecisionTab(ctx, "open", time.Now().UTC(), 10)
	if err != nil || len(list.Items) != 1 {
		t.Fatalf("list: %v %+v", err, list.Items)
	}
	w := httptest.NewRecorder()
	r := httptest.NewRequest(http.MethodGet, "http://console.example/ui/api/decisions/"+strconv.FormatInt(list.Items[0].ID, 10), nil)
	h.decisionsAPI(w, r, cfaccess.Identity{Email: "operator@example.com"})
	var got struct {
		Request struct {
			Refs     []string          `json:"refs"`
			Pointers []decisionPointer `json:"pointers"`
		} `json:"request"`
	}
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil || w.Code != http.StatusOK {
		t.Fatalf("status %d err %v body %s", w.Code, err, w.Body)
	}
	if strings.Join(got.Request.Refs, "|") != strings.Join(refs, "|") {
		t.Fatalf("refs changed: %q", got.Request.Refs)
	}
	bare := []decisionPointerLink{{Kind: "document", Ref: "notes/demo/bare", URL: "/ui/doc/notes/demo/bare"}}
	want := []decisionPointer{
		{"notes/demo/plan#둘째", []decisionPointerLink{{Kind: "document", Ref: "notes/demo/plan", URL: "/ui/doc/notes/demo/plan#%EB%91%98%EC%A7%B8"}}},
		{refs[0], []decisionPointerLink{{Kind: "task", Ref: namedID, URL: "/ui/tasks/" + namedID, Title: "the material", State: named.State}}},
		{refs[1], bare},
		{refs[2], bare},
		{refs[3], []decisionPointerLink{{Kind: "attachment", Ref: sha, URL: "/ui/files/" + sha, Title: "door.wav", MIME: "audio/wav", SizeBytes: 42}}},
		{refs[4], []decisionPointerLink{{Kind: "task", Ref: "999999", Missing: true}}},
		{refs[5], []decisionPointerLink{}},
		{refs[6], []decisionPointerLink{}},
	}
	gotJSON, _ := json.Marshal(got.Request.Pointers)
	wantJSON, _ := json.Marshal(want)
	if string(gotJSON) != string(wantJSON) {
		t.Fatalf("pointers:\n got %s\nwant %s", gotJSON, wantJSON)
	}
}
