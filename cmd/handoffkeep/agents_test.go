package main

import (
	"bytes"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"reflect"
	"strings"
	"testing"

	"github.com/mgh3326/handoffkeep/internal/store"
)

// agentServer answers every route with one body that each subcommand can
// print, and records each request, so equal inputs can be compared on the wire
// and on stdout.
func agentServer(t *testing.T) (*httptest.Server, *[]intakeRequest) {
	t.Helper()
	var seen []intakeRequest
	h := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		x := intakeRequest{Method: r.Method, Path: r.URL.RequestURI()}
		_ = json.NewDecoder(r.Body).Decode(&x.Body)
		seen = append(seen, x)
		w.Header().Set("Content-Type", "application/json")
		if r.URL.Path == "/v1/tasks/projects/owners" {
			_, _ = io.WriteString(w, `{"projects":[{"name":"experiment","design_lane":"desk","effective_owner":"desk"}]}`)
			return
		}
		if r.Method == http.MethodPost {
			w.WriteHeader(http.StatusCreated)
		}
		_, _ = io.WriteString(w, `{"task":{"id":5,"lane":"dots"},"results":[],"result":{"id":7},"changed":true}`)
	}))
	t.Cleanup(h.Close)
	return h, &seen
}

// runAgainstStderr is runAgainst that also returns what the command wrote to
// stderr.
func runAgainstStderr(h *httptest.Server, args ...string) (string, string, error) {
	var out, errOut bytes.Buffer
	err := run(append(args, "--url", h.URL, "--token", "tok"), &out, &errOut)
	return out.String(), errOut.String(), err
}

func TestAgentsSendTheSameRequestAsDots(t *testing.T) {
	pairs := []struct {
		name         string
		dots, agents []string
	}{
		{
			name:   "request",
			dots:   []string{"dots", "request", "--target-service", "duet", "--work", "research", "--needs", "none", "--title", "Research", "--body", "Please investigate", "--requester-lane", "desk", "--project", "experiment", "--idempotency-key", "k1"},
			agents: []string{"agents", "request", "--agent", "duet", "--work", "research", "--needs", "none", "--title", "Research", "--body", "Please investigate", "--requester-lane", "desk", "--project", "experiment", "--idempotency-key", "k1"},
		},
		{
			name:   "results",
			dots:   []string{"dots", "results", "--task", "5"},
			agents: []string{"agents", "results", "--task", "5"},
		},
		{
			name:   "reads",
			dots:   []string{"dots", "reads", "--since", "2026-12-01T00:00:00Z", "--limit", "3"},
			agents: []string{"agents", "reads", "--since", "2026-12-01T00:00:00Z", "--limit", "3"},
		},
		{
			name:   "adopt",
			dots:   []string{"dots", "adopt", "7", "--state", "accepted", "--ref", "hk:task/5"},
			agents: []string{"agents", "adopt", "7", "--state", "accepted", "--ref", "hk:task/5"},
		},
		{
			name:   "answer",
			dots:   []string{"dots", "answer", "5", "--text", "ok", "--requester-lane", "desk"},
			agents: []string{"agents", "answer", "5", "--text", "ok", "--requester-lane", "desk"},
		},
		{
			name:   "cancel",
			dots:   []string{"dots", "cancel", "5", "--reason", "no longer needed", "--requester-lane", "desk"},
			agents: []string{"agents", "cancel", "5", "--reason", "no longer needed", "--requester-lane", "desk"},
		},
	}
	// Each run gets its own server: the remote client caches /v1/capabilities
	// per origin for the whole process, so a shared origin would hide the
	// capabilities request on the second run.
	for _, p := range pairs {
		t.Run(p.name, func(t *testing.T) {
			hd, seenD := agentServer(t)
			dotsOut, _, dotsErr := runAgainstStderr(hd, p.dots...)
			dotsReqs := append([]intakeRequest(nil), *seenD...)
			ha, seenA := agentServer(t)
			agentsOut, _, agentsErr := runAgainstStderr(ha, p.agents...)
			agentsReqs := append([]intakeRequest(nil), *seenA...)
			if dotsErr != nil || agentsErr != nil {
				t.Fatalf("dots err=%v agents err=%v", dotsErr, agentsErr)
			}
			if len(dotsReqs) == 0 || !reflect.DeepEqual(dotsReqs, agentsReqs) {
				t.Fatalf("requests differ:\ndots   %+v\nagents %+v", dotsReqs, agentsReqs)
			}
			if dotsOut != agentsOut {
				t.Fatalf("stdout differs:\ndots   %s\nagents %s", dotsOut, agentsOut)
			}
		})
	}
}

func TestAgentsRequestSendsTheNamedAgent(t *testing.T) {
	h, seen := agentServer(t)
	for _, name := range store.MCPServices() {
		*seen = nil
		if _, _, err := runAgainstStderr(h, "agents", "request", "--agent", name, "--work", "research", "--title", "T", "--body", "B", "--requester-lane", "desk", "--project", "experiment"); err != nil {
			t.Fatalf("--agent %s: %v", name, err)
		}
		if len(*seen) != 2 || string((*seen)[0].Body["target_service"]) != `"`+name+`"` {
			t.Fatalf("--agent %s sent %+v", name, *seen)
		}
	}
}

func TestAgentsRequestNeedsAKnownAgent(t *testing.T) {
	h, seen := agentServer(t)
	tail := []string{"--title", "T", "--body", "B", "--requester-lane", "desk"}
	cases := []struct {
		name        string
		args        []string
		listsAgents bool // the usage error names every known agent
	}{
		{"missing agent", append([]string{"agents", "request"}, tail...), true},
		{"unknown agent", append([]string{"agents", "request", "--agent", "claude"}, tail...), true},
		{"old target flag", append([]string{"agents", "request", "--target-service", "duet"}, tail...), false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			*seen = nil
			_, err := runAgainst(h, tc.args...)
			if err == nil {
				t.Fatal("expected a usage error")
			}
			if len(*seen) != 0 {
				t.Fatalf("%s: sent %+v on a refused request", tc.name, *seen)
			}
			if tc.listsAgents {
				for _, agent := range store.MCPServices() {
					if !strings.Contains(err.Error(), agent) {
						t.Fatalf("%s: usage error %q does not list agent %s", tc.name, err, agent)
					}
				}
			}
		})
	}
}

// agents request must name its kind of work; dots keeps sending without one.
func TestAgentsRequestNeedsWork(t *testing.T) {
	h, seen := agentServer(t)
	tail := []string{"--title", "T", "--body", "B", "--requester-lane", "desk", "--project", "experiment"}
	_, err := runAgainst(h, append([]string{"agents", "request", "--agent", "duet"}, tail...)...)
	if err == nil || !strings.Contains(err.Error(), "--work draw|try|research|opinion") || len(*seen) != 0 {
		t.Fatalf("err=%v sent=%+v", err, *seen)
	}
	if _, _, err := runAgainstStderr(h, append([]string{"dots", "request"}, tail...)...); err != nil {
		t.Fatal(err)
	}
	if len(*seen) == 0 || (*seen)[0].Method != http.MethodPost || (*seen)[0].Body["work"] != nil {
		t.Fatalf("dots request without work sent %+v", *seen)
	}
}

func TestAgentsRequestSendsTheWorkFields(t *testing.T) {
	h, seen := agentServer(t)
	a, b := strings.Repeat("a", 64), strings.Repeat("b", 64)
	if _, _, err := runAgainstStderr(h, "agents", "request", "--agent", "duet", "--title", "T", "--body", "B",
		"--requester-lane", "desk", "--project", "experiment", "--work", "draw",
		"--attachment", a, "--attachment", b, "--screen-commit", "9f14c82", "--screen-date", "2027-01-01",
		"--keep", "colors", "--may-change", "layout", "--address", "https://example.test/build",
		"--needs", "operator", "--needs", "mac"); err != nil {
		t.Fatal(err)
	}
	// The request is first; a read of results without a recorded use follows.
	if len(*seen) == 0 || (*seen)[0].Method != http.MethodPost {
		t.Fatalf("sent %+v", *seen)
	}
	for field, want := range map[string]string{
		"work": `"draw"`, "attachments": `["` + a + `","` + b + `"]`, "screen_commit": `"9f14c82"`, "screen_date": `"2027-01-01"`,
		"keep": `"colors"`, "may_change": `"layout"`, "address": `"https://example.test/build"`, "needs": `["operator","mac"]`,
	} {
		if got := string((*seen)[0].Body[field]); got != want {
			t.Errorf("%s = %s, want %s", field, got, want)
		}
	}
}

func TestDotsWritesTheRetiredNoticeAndAgentsDoesNot(t *testing.T) {
	h, _ := agentServer(t)
	dotsOut, dotsErr, err := runAgainstStderr(h, "dots", "results", "--task", "5")
	if err != nil {
		t.Fatal(err)
	}
	if dotsErr != dotsNotice+"\n" {
		t.Fatalf("dots stderr = %q", dotsErr)
	}
	agentsOut, agentsErr, err := runAgainstStderr(h, "agents", "results", "--task", "5")
	if err != nil {
		t.Fatal(err)
	}
	if agentsErr != "" {
		t.Fatalf("agents stderr = %q", agentsErr)
	}
	if dotsOut != agentsOut {
		t.Fatalf("agents results stdout differs from dots: dots=%q agents=%q", dotsOut, agentsOut)
	}
	if !strings.Contains(dotsOut, `"results"`) {
		t.Fatalf("results stdout lacks the \"results\" key: %q", dotsOut)
	}
}

func TestAgentsUsageSaysOutsideAgent(t *testing.T) {
	for _, want := range []string{"agent_inbox", "outside agent", "--agent <dots|duet|muse|pickle|gemini>"} {
		if !strings.Contains(agentsUsage, want) {
			t.Fatalf("agentsUsage lacks %q", want)
		}
	}
	for _, not := range []string{"dots_inbox", "dots request", "dots answer", "dots cancel", "dots results"} {
		if strings.Contains(agentsUsage, not) {
			t.Fatalf("agentsUsage still names %q", not)
		}
	}
	h, _ := agentServer(t)
	_, err := runAgainst(h, "agents")
	if err == nil || err.Error() != agentsUsage {
		t.Fatalf("bare agents error = %v", err)
	}
}

// The screen exception for a CREATE_ASSET made from source material is named in
// the usage, so a sender does not take the draw's screen rule for every asset.
func TestAgentsUsageNamesCreateAssetException(t *testing.T) {
	for _, want := range []string{"except a --type CREATE_ASSET draw", "[입력]", "needs no screen"} {
		if !strings.Contains(agentsUsage, want) {
			t.Fatalf("agentsUsage lacks %q", want)
		}
	}
}

func TestTopLevelUsageListsAgents(t *testing.T) {
	err := run([]string{"nope"}, io.Discard, io.Discard)
	if err == nil || !strings.Contains(err.Error(), "dots|agents|services") {
		t.Fatalf("top-level usage = %v", err)
	}
}

// TestAgentRefusalsKeepTheirMessages pins the usage refusals that moved into
// agentCmd: each names its own command word and sends nothing, for both words.
func TestAgentRefusalsKeepTheirMessages(t *testing.T) {
	t.Setenv("PANEWIRE_LANE", "")
	h, seen := agentServer(t)
	cases := []struct {
		sub  string
		args []string
		want string
	}{
		{"results", []string{"results"}, "results takes exactly one of --task N or --issue ID"},
		{"reads", []string{"reads", "extra"}, "reads takes no arguments"},
		{"reads", []string{"reads", "--limit=-1"}, "reads --limit must be positive"},
		{"reads", []string{"reads", "--since", "yesterday"}, "reads --since must be an RFC3339 time"},
		{"adopt", []string{"adopt", "7"}, "adopt requires --state"},
		{"adopt", []string{"adopt", "--state", "accepted"}, "adopt requires a result id"},
		{"answer", []string{"answer", "5"}, "answer requires --text"},
		{"answer", []string{"answer", "--text", "ok"}, "answer requires a task id"},
		{"cancel", []string{"cancel", "5"}, "cancel requires --reason"},
		{"cancel", []string{"cancel", "5", "--reason", "r"}, "cancel requires --requester-lane or PANEWIRE_LANE"},
	}
	// The request names its agent with a flag that differs by word: dots takes
	// --target-service, agents takes --agent.
	requests := map[string][]string{
		"dots":   {"request", "--target-service", "duet", "--title", "T", "--body", "B"},
		"agents": {"request", "--agent", "duet", "--work", "research", "--title", "T", "--body", "B"},
	}
	for _, word := range []string{"dots", "agents"} {
		for _, c := range append(cases, struct {
			sub  string
			args []string
			want string
		}{"request", requests[word], "request requires --requester-lane or PANEWIRE_LANE"}) {
			*seen = nil
			args := append([]string{word}, c.args...)
			_, err := runAgainst(h, args...)
			if err == nil || !strings.Contains(err.Error(), word+" "+c.want) {
				t.Fatalf("%v: err=%v, want %q", args, err, word+" "+c.want)
			}
			if len(*seen) != 0 {
				t.Fatalf("%v sent %+v", args, *seen)
			}
		}
	}
}
