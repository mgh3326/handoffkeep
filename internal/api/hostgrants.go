package api

import (
	"log"
	"os"
	"strings"

	"github.com/mgh3326/handoffkeep/internal/store"
)

// hostGrantPrefix starts an auth-file line that lists the host ids a client
// may act for: HANDOFFKEEP_HOSTS_<CLIENT>=<id>[,<id>], the same shape as
// HANDOFFKEEP_QUOTA_<CLIENT>.
const hostGrantPrefix = "HANDOFFKEEP_HOSTS_"

// HostGrants maps an authenticated client id to the host ids it may act for.
// A client absent from the map has no HANDOFFKEEP_HOSTS_ line. Every route
// that writes on behalf of a host asks Allows, so presence PUTs and later job
// writes share one parser and one rule.
type HostGrants map[string]map[string]bool

// Allows reports whether client may act for host. A client with no host line
// at all, or a host not on its line, is refused.
func (g HostGrants) Allows(client, host string) bool {
	return g[client][host]
}

// LoadHostGrants reads the HANDOFFKEEP_HOSTS_<CLIENT> lines of the auth file.
// Like quota grants, a bad line is logged and skipped, never a startup error,
// so an auth-file typo cannot stop the server. Unlike a quota grant, a
// skipped line fails closed: its client still counts as having a line, with
// whatever hosts its good lines list (none, if all are bad). Several lines
// for one client add up. A line with no client id, or for a client without a
// token, is dropped. Token and quota lines are LoadTokens'
// business and are ignored here.
func LoadHostGrants(path string, tokens Tokens) (HostGrants, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return parseHostGrants(string(b), tokens), nil
}

func parseHostGrants(data string, tokens Tokens) HostGrants {
	grants := HostGrants{}
	for _, line := range strings.Split(data, "\n") {
		line = strings.TrimSpace(line)
		k, v, ok := strings.Cut(line, "=")
		id, isHosts := strings.CutPrefix(k, hostGrantPrefix)
		if !isHosts {
			continue
		}
		id = strings.TrimSpace(id)
		if id == "" {
			log.Printf("api.host_grants_skipped reason=invalid_line line=%q", line)
			continue
		}
		if _, known := tokens[id]; !known {
			log.Printf("api.host_grants_skipped reason=unknown_client client=%q", id)
			continue
		}
		// Any line for a known client puts it under host grants, even a bad
		// one: a typo in a line meant to restrict the client must not lift
		// the restriction. A bad line adds no hosts, so a client left with
		// only bad lines is refused every host until the line is fixed.
		set := grants[id]
		if set == nil {
			set = map[string]bool{}
			grants[id] = set
		}
		hosts, valid := parseHostList(v)
		if !ok || !valid {
			log.Printf("api.host_grants_skipped reason=invalid_line client=%q line=%q", id, line)
			continue
		}
		for _, host := range hosts {
			set[host] = true
		}
	}
	return grants
}

// jobOwnerGrantPrefix starts an auth-file line that makes a client a job-owner
// writer: HANDOFFKEEP_JOB_OWNER_<CLIENT>=1. Such a client may write the owner
// fence (owner, expected_owner) on a job of any host, and only that, on a host
// it holds no HANDOFFKEEP_HOSTS_ line for (hk 7169).
const jobOwnerGrantPrefix = "HANDOFFKEEP_JOB_OWNER_"

// JobOwnerGrants is the set of client ids that hold the job-owner grant.
type JobOwnerGrants map[string]bool

// Allows reports whether client holds the job-owner grant.
func (g JobOwnerGrants) Allows(client string) bool {
	return g[client]
}

// LoadJobOwnerGrants reads the HANDOFFKEEP_JOB_OWNER_<CLIENT> lines of the auth
// file. Like the host grants, a bad line is logged and skipped, never a
// startup error, and a line for a client without a token is dropped. The only
// value that grants is 1; any other value is a bad line and grants nothing, so
// the default for every client is no job-owner grant.
func LoadJobOwnerGrants(path string, tokens Tokens) (JobOwnerGrants, error) {
	b, err := os.ReadFile(path)
	if err != nil {
		return nil, err
	}
	return parseJobOwnerGrants(string(b), tokens), nil
}

func parseJobOwnerGrants(data string, tokens Tokens) JobOwnerGrants {
	grants := JobOwnerGrants{}
	for _, line := range strings.Split(data, "\n") {
		line = strings.TrimSpace(line)
		k, v, ok := strings.Cut(line, "=")
		id, isOwner := strings.CutPrefix(k, jobOwnerGrantPrefix)
		if !isOwner {
			continue
		}
		id = strings.TrimSpace(id)
		if id == "" {
			log.Printf("api.job_owner_grants_skipped reason=invalid_line line=%q", line)
			continue
		}
		if _, known := tokens[id]; !known {
			log.Printf("api.job_owner_grants_skipped reason=unknown_client client=%q", id)
			continue
		}
		if !ok || strings.TrimSpace(v) != "1" {
			log.Printf("api.job_owner_grants_skipped reason=invalid_line client=%q line=%q", id, line)
			continue
		}
		grants[id] = true
	}
	return grants
}

// parseHostList splits a comma-separated list of host ids. Any empty or
// malformed entry makes the whole list invalid.
func parseHostList(v string) ([]string, bool) {
	var hosts []string
	for _, host := range strings.Split(v, ",") {
		host = strings.TrimSpace(host)
		if !store.ValidHostID(host) {
			return nil, false
		}
		hosts = append(hosts, host)
	}
	return hosts, true
}
