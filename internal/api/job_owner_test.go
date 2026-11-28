package api

import (
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/handoffkeep/internal/store"
	"github.com/mgh3326/handoffkeep/internal/testdb"
)

// The job-owner grant (hk 7169) is parsed beside the host grants: a bad line is
// logged and skipped, and only a line for a client with a token counts.
func TestJobOwnerGrantFile(t *testing.T) {
	logs := captureLog(t)
	p := writeAuthFile(t, strings.Join([]string{
		"HANDOFFKEEP_TOKEN_hub=x",
		"HANDOFFKEEP_TOKEN_other=y",
		"HANDOFFKEEP_JOB_OWNER_hub=1",
		"HANDOFFKEEP_JOB_OWNER_other=yes",
		"HANDOFFKEEP_JOB_OWNER_ghost=1",
		"HANDOFFKEEP_JOB_OWNER_=1",
		"HANDOFFKEEP_JOB_OWNER_other",
		"",
	}, "\n"))
	// The owner lines must not break token loading: LoadTokens skips them.
	tokens, _, err := LoadTokens(p)
	if err != nil {
		t.Fatalf("job-owner line refused startup: %v", err)
	}
	grants, err := LoadJobOwnerGrants(p, tokens)
	if err != nil {
		t.Fatal(err)
	}
	if !grants.Allows("hub") {
		t.Error("valid owner line not granted")
	}
	if grants.Allows("other") {
		t.Error("a value other than 1 granted the owner write")
	}
	if grants.Allows("ghost") {
		t.Error("a client without a token was granted")
	}
	out := logs.String()
	for _, reason := range []string{"reason=invalid_line", "reason=unknown_client"} {
		if !strings.Contains(out, "api.job_owner_grants_skipped") || !strings.Contains(out, reason) {
			t.Errorf("skip reason %s not logged: %q", reason, out)
		}
	}
}

// jobUpdateAllowed decides before the store is reached, so it runs without a
// database: a host grant writes anything on its host; the owner grant writes
// only the owner pair on any other host.
func TestJobUpdateAllowed(t *testing.T) {
	s := Server{
		HostGrants: HostGrants{"granted": {"host-a": true}, "both": {"host-a": true}},
		JobOwners:  JobOwnerGrants{"hub": true, "both": true},
	}
	label := "x"
	usage := &store.JobUsage{}
	owner := &store.JobOwner{Node: "node-1", Epoch: 1}
	expected := &store.JobOwner{Node: "", Epoch: 0}
	for _, tc := range []struct {
		name   string
		client string
		host   string
		update store.JobUpdate
		want   bool
	}{
		{"host grant, any field", "granted", "host-a", store.JobUpdate{Label: &label}, true},
		{"host grant, owner pair", "granted", "host-a", store.JobUpdate{Owner: owner, ExpectedOwner: expected}, true},
		{"owner grant, ungranted host, owner pair", "hub", "host-b", store.JobUpdate{Owner: owner, ExpectedOwner: expected}, true},
		{"owner grant, owner without expected_owner", "hub", "host-b", store.JobUpdate{Owner: owner}, false},
		{"owner grant, expected_owner only", "hub", "host-b", store.JobUpdate{ExpectedOwner: expected}, false},
		{"owner grant, owner pair plus label", "hub", "host-b", store.JobUpdate{Owner: owner, ExpectedOwner: expected, Label: &label}, false},
		{"owner grant, owner pair plus usage", "hub", "host-b", store.JobUpdate{Owner: owner, ExpectedOwner: expected, Usage: usage}, false},
		{"owner grant, label alone", "hub", "host-b", store.JobUpdate{Label: &label}, false},
		{"owner grant, empty update", "hub", "host-b", store.JobUpdate{}, false},
		{"neither grant, owner pair", "nobody", "host-b", store.JobUpdate{Owner: owner, ExpectedOwner: expected}, false},
		{"owner grant on a granted host, label", "both", "host-a", store.JobUpdate{Label: &label}, true},
		{"owner grant on a host it is not granted, label", "hub", "host-a", store.JobUpdate{Label: &label}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			if got := s.jobUpdateAllowed(tc.client, tc.host, tc.update); got != tc.want {
				t.Fatalf("jobUpdateAllowed(%s, %s) = %v; want %v", tc.client, tc.host, got, tc.want)
			}
		})
	}
}

// The owner grant on a real record: the hub adopts a job of a host it holds no
// line for, and every other write from it, or from a client with neither grant,
// is refused. The fence rules still hold for the owner write.
func TestJobsOwnerGrantWrites(t *testing.T) {
	_, dbURL := testdb.Schema(t, "job_owner")
	st, err := store.Open(t.Context(), dbURL)
	if err != nil {
		t.Fatal(err)
	}
	srv := httptest.NewServer(Server{
		Service:    Service{Store: st},
		Tokens:     Tokens{"a": "tok-a", "hub": "tok-hub", "c": "tok-c"},
		HostGrants: HostGrants{"a": {"host-a": true}},
		JobOwners:  JobOwnerGrants{"hub": true},
	}.Handler())
	t.Cleanup(srv.Close)
	t.Cleanup(st.Close)

	id := fmt.Sprintf("7-owner-%d", time.Now().UnixNano())
	if code, _ := jobsClaim(t, srv, "tok-a", id, "host-a", 7); code != http.StatusCreated {
		t.Fatalf("claim: %d", code)
	}
	url := srv.URL + "/v1/jobs/" + id

	// The first adoption: an empty expected owner and a new owner.
	code, body := jobsRequest(t, "PUT", url, "tok-hub",
		`{"expected_owner":{"node":"","epoch":0},"owner":{"node":"node-1","epoch":1}}`)
	if code != http.StatusOK || body["owner_node"] != "node-1" {
		t.Fatalf("owner grant adopt: %d %v", code, body)
	}
	// The owner pair plus any other field is refused, and nothing is applied.
	code, body = jobsRequest(t, "PUT", url, "tok-hub",
		`{"expected_owner":{"node":"node-1","epoch":1},"owner":{"node":"node-2","epoch":2},"label":"x"}`)
	if code != http.StatusForbidden || body["error"] != "job_host_forbidden" {
		t.Fatalf("owner pair plus label: %d %v", code, body)
	}
	code, body = jobsRequest(t, "PUT", url, "tok-hub", `{"label":"x"}`)
	if code != http.StatusForbidden || body["error"] != "job_host_forbidden" {
		t.Fatalf("label alone: %d %v", code, body)
	}
	// The fence still holds: a stale expected owner is a mismatch.
	code, body = jobsRequest(t, "PUT", url, "tok-hub",
		`{"expected_owner":{"node":"","epoch":0},"owner":{"node":"node-3","epoch":3}}`)
	if code != http.StatusConflict || body["error"] != "job_owner_mismatch" {
		t.Fatalf("stale fence: %d %v", code, body)
	}
	// A transfer from the current owner goes through.
	code, body = jobsRequest(t, "PUT", url, "tok-hub",
		`{"expected_owner":{"node":"node-1","epoch":1},"owner":{"node":"node-2","epoch":2}}`)
	if code != http.StatusOK || body["owner_node"] != "node-2" {
		t.Fatalf("transfer: %d %v", code, body)
	}
	// A client with neither grant may not write the owner pair.
	code, body = jobsRequest(t, "PUT", url, "tok-c",
		`{"expected_owner":{"node":"node-2","epoch":2},"owner":{"node":"node-4","epoch":3}}`)
	if code != http.StatusForbidden || body["error"] != "job_host_forbidden" {
		t.Fatalf("no grant owner pair: %d %v", code, body)
	}
	// The host-granted client is unchanged.
	code, _ = jobsRequest(t, "PUT", url, "tok-a", `{"label":"a-wrote"}`)
	if code != http.StatusOK {
		t.Fatalf("host-granted write: %d", code)
	}
}
