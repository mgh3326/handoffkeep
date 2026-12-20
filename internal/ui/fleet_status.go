package ui

import (
	"context"
	"encoding/json"
	"errors"
	"io"
	"log"
	"net/http"
	"strings"
	"time"
	"unicode/utf8"

	"github.com/mgh3326/handoffkeep/internal/cfaccess"
	"github.com/mgh3326/handoffkeep/internal/store"
)

// The fleet status page reads the panewire hub's periodic snapshot, the hk
// document fleet/status/latest (kind note). The contract is panewire's
// docs/fleet-status.md: hosts with their acceptance, one quota row per
// (host, account) reading, and the dry-run plan per grade. The document
// carries no credential; an account appears only as the shared quota
// cache's <pool>:<16-hex> fingerprint.
const fleetStatusDocKey = "fleet/status/latest"

// fleetStatusVersion is the only snapshot version this console parses; a
// different v is off-contract and answers the named error, never a guess.
const fleetStatusVersion = 1

// fleetParkedMax is the hub's contract for the parked list: at most 50
// entries, oldest first (hk 7317, comment 40175). A longer list is off-contract
// and refused with fleet_status_invalid, never cut; the hub sets
// parked_truncated for the entries it left out.
const fleetParkedMax = 50

// fleetParkedTextMax caps each string field of a parked entry, in Unicode code
// points. It is a console bound, not a hub one, and has the same value as
// FLEET_PARKED_TEXT_MAX in web/console/src/fleet-status/api.ts.
const fleetParkedTextMax = 256

// fleetActiveJobsMax is the console's live-job page size: the response lists
// at most this many claimed or spawned jobs across all hosts and sets
// active_jobs_truncated when more exist. Same value as
// FLEET_ACTIVE_JOBS_MAX in web/console/src/fleet-status/api.ts.
const fleetActiveJobsMax = 200

type fleetStatusSnapshot struct {
	V     int                `json:"v"`
	At    time.Time          `json:"at"`
	Hosts []fleetStatusHost  `json:"hosts"`
	Quota []fleetStatusQuota `json:"quota"`
	Plan  []fleetStatusPlan  `json:"plan"`
	// Parked lists only the spawn requests parked for a reason that needs a
	// person (hk 7317's class needs_person). It is nil when the hub does not
	// report parks yet — the key is absent, which the page shows as "not
	// reported" — and a present array, empty or not, otherwise. Do not
	// normalize it to an empty array: that would hide the absent state.
	Parked          []fleetStatusParked `json:"parked"`
	ParkedTruncated bool                `json:"parked_truncated"`
}

// fleetStatusParked is one parked spawn request, oldest first in the hub's
// list. Host is "" when no pinned host or refusal names the cause; TaskID is
// 0 when the request has no hk task.
type fleetStatusParked struct {
	RequestID   string    `json:"request_id"`
	Job         string    `json:"job"`
	TaskID      int64     `json:"task_id"`
	OwnerLane   string    `json:"owner_lane"`
	Host        string    `json:"host"`
	Reason      string    `json:"reason"`
	Since       time.Time `json:"since"`
	NextCheckAt time.Time `json:"next_check_at"`
	Urgent      bool      `json:"urgent"`
}

// UnmarshalJSON requires host and urgent to be present and not null. The hub
// always sends both ("" and false when unset), so an omitted value is a
// malformed entry, not a default. The console's TS parser refuses the same
// input.
func (p *fleetStatusParked) UnmarshalJSON(data []byte) error {
	var fields map[string]json.RawMessage
	if err := json.Unmarshal(data, &fields); err != nil {
		return err
	}
	for _, key := range []string{"host", "urgent"} {
		if raw, ok := fields[key]; !ok || string(raw) == "null" {
			return errors.New("parked entry missing " + key)
		}
	}
	type plain fleetStatusParked
	var v plain
	if err := json.Unmarshal(data, &v); err != nil {
		return err
	}
	*p = fleetStatusParked(v)
	return nil
}

type fleetStatusHost struct {
	Host      string `json:"host"`
	Connected bool   `json:"connected"`
	Version   string `json:"version,omitempty"`
	Accepting bool   `json:"accepting"`
	LanesUsed int    `json:"lanes_used"`
	LanesCap  int    `json:"lanes_cap"`
}

type fleetStatusWindow struct {
	Window   string   `json:"window"`
	UsedPct  *float64 `json:"used_pct"`
	ResetsAt string   `json:"resets_at,omitempty"`
}

type fleetStatusQuota struct {
	Host       string              `json:"host"`
	Pool       string              `json:"pool"`
	Account    string              `json:"account"`
	Windows    []fleetStatusWindow `json:"windows"`
	MeasuredAt time.Time           `json:"measured_at"`
	AgeS       int64               `json:"age_s"`
	FreshTTLS  int64               `json:"fresh_ttl_s"`
	Fresh      bool                `json:"fresh"`
	FreeState  string              `json:"free_state,omitempty"`
}

type fleetStatusPlan struct {
	Grade   string `json:"grade"`
	T       string `json:"t"`
	Seat    string `json:"seat,omitempty"`
	Host    string `json:"host,omitempty"`
	Pool    string `json:"pool,omitempty"`
	Account string `json:"account,omitempty"`
	Tier    string `json:"tier,omitempty"`
	Outcome string `json:"outcome"`
}

type fleetStatusResponse struct {
	// Snapshot is nil until the hub has written its first document.
	Snapshot *fleetStatusSnapshot `json:"snapshot"`
	// UpdatedAt is when the store last recorded the document, so the page
	// can tell a stalled writer from old readings inside a fresh snapshot.
	UpdatedAt *time.Time `json:"updated_at,omitempty"`
	// Power is the hub's live power view, read on every request. The snapshot
	// is minutes old and carries no power source, so the page merges these by
	// machine id and shows the named error when the read failed.
	Power fleetPowerView `json:"power"`
	// ActiveJobs lists the live jobs across hosts, ordered by host, creation
	// time and job id, independent of whether the hub has written a snapshot
	// yet. A failed jobs read still answers 200 with an empty list and
	// ActiveJobsUnavailable set, so the page never hides the rest of the view.
	ActiveJobs            []store.LiveJob `json:"active_jobs"`
	ActiveJobsTruncated   bool            `json:"active_jobs_truncated"`
	ActiveJobsUnavailable bool            `json:"active_jobs_unavailable,omitempty"`
}

// fleetPowerView is the hub's live power state per node. Error is set and
// Hosts empty when the read did not succeed; a page must not render power for
// a host from an earlier read.
type fleetPowerView struct {
	OK    bool             `json:"ok"`
	Error string           `json:"error,omitempty"`
	Hosts []fleetPowerHost `json:"hosts"`
}

type fleetPowerHost struct {
	MachineID       string     `json:"machine_id"`
	Laptop          bool       `json:"laptop"`
	PowerSource     string     `json:"power_source"`
	PowerReportedAt *time.Time `json:"power_reported_at,omitempty"`
	AllowOnBattery  bool       `json:"allow_on_battery"`
	PowerRefusal    string     `json:"power_refusal"`
}

// fleetPower reads the hub's nodes with hk's hub credential and keeps only the
// power fields. An unconfigured hub and a failed read are named errors.
func (h *Handler) fleetPower(ctx context.Context) fleetPowerView {
	if !h.hub.configured() {
		return fleetPowerView{Error: "unconfigured", Hosts: []fleetPowerHost{}}
	}
	var wrapped struct {
		Nodes []hubNode `json:"nodes"`
	}
	status, err := h.hub.getJSON(ctx, "/v1/nodes", &wrapped)
	if err != nil {
		code := "hub_invalid"
		if status != http.StatusOK {
			code = glanceHubError(status)
		}
		return fleetPowerView{Error: code, Hosts: []fleetPowerHost{}}
	}
	hosts := make([]fleetPowerHost, 0, len(wrapped.Nodes))
	for _, node := range wrapped.Nodes {
		hosts = append(hosts, fleetPowerHost{
			MachineID:       node.MachineID,
			Laptop:          node.Laptop,
			PowerSource:     node.PowerSource,
			PowerReportedAt: node.PowerReportedAt,
			AllowOnBattery:  node.AllowOnBattery,
			PowerRefusal:    node.PowerRefusal,
		})
	}
	return fleetPowerView{OK: true, Hosts: hosts}
}

// fleetActiveJobs reads the live jobs for the Fleet page. A failed read is a
// named, logged degradation rather than an error status: the response still
// carries the snapshot and power with an empty active_jobs list.
func (h *Handler) fleetActiveJobs(ctx context.Context) (jobs []store.LiveJob, truncated, unavailable bool) {
	jobs, truncated, err := h.store.ListLiveJobs(ctx, fleetActiveJobsMax)
	if err != nil {
		log.Printf("ui.fleet_jobs_failed err=%q", err)
		return []store.LiveJob{}, false, true
	}
	if jobs == nil {
		jobs = []store.LiveJob{}
	}
	return jobs, truncated, false
}

// fleetStatusAPI serves GET /ui/api/fleet-status: the stored snapshot parsed
// and validated against the contract, or snapshot:null before the first
// write. A body that does not match the contract is a named 502 — the page
// must never render a half-parsed picture as if it were live.
func (h *Handler) fleetStatusAPI(w http.ResponseWriter, r *http.Request, identity cfaccess.Identity) {
	if identity.ServiceName != "" {
		writeJSONError(w, http.StatusForbidden, "forbidden")
		return
	}
	doc, found, err := h.store.GetDocument(r.Context(), fleetStatusDocKey)
	if err != nil {
		log.Printf("ui.fleet_status_error err=%q", err)
		writeJSONError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	if !found {
		jobs, truncated, unavailable := h.fleetActiveJobs(r.Context())
		writeBoardJSON(w, fleetStatusResponse{
			Power:                 h.fleetPower(r.Context()),
			ActiveJobs:            jobs,
			ActiveJobsTruncated:   truncated,
			ActiveJobsUnavailable: unavailable,
		})
		return
	}
	snapshot, err := parseFleetStatusSnapshot(doc.Body)
	if err != nil {
		log.Printf("ui.fleet_status_invalid key=%q err=%q", fleetStatusDocKey, err)
		writeJSONError(w, http.StatusBadGateway, "fleet_status_invalid")
		return
	}
	updated := doc.UpdatedAt.UTC()
	jobs, truncated, unavailable := h.fleetActiveJobs(r.Context())
	writeBoardJSON(w, fleetStatusResponse{
		Snapshot:              snapshot,
		UpdatedAt:             &updated,
		Power:                 h.fleetPower(r.Context()),
		ActiveJobs:            jobs,
		ActiveJobsTruncated:   truncated,
		ActiveJobsUnavailable: unavailable,
	})
}

// parseFleetStatusSnapshot decodes one JSON document into the contract's
// shape. Unknown fields are tolerated (the hub may add them); required
// fields must be present and non-empty, and the lists normalize to empty
// arrays so the response never carries null where the contract has a list.
func parseFleetStatusSnapshot(body string) (*fleetStatusSnapshot, error) {
	var snap fleetStatusSnapshot
	dec := json.NewDecoder(strings.NewReader(body))
	if err := dec.Decode(&snap); err != nil {
		return nil, err
	}
	if err := dec.Decode(&struct{}{}); !errors.Is(err, io.EOF) {
		return nil, errors.New("trailing data after the snapshot")
	}
	if err := snap.validate(); err != nil {
		return nil, err
	}
	return &snap, nil
}

func (s *fleetStatusSnapshot) validate() error {
	if s.V != fleetStatusVersion {
		return errors.New("unsupported snapshot version")
	}
	if s.At.IsZero() {
		return errors.New("missing snapshot time")
	}
	if s.Hosts == nil {
		s.Hosts = []fleetStatusHost{}
	}
	if s.Quota == nil {
		s.Quota = []fleetStatusQuota{}
	}
	if s.Plan == nil {
		s.Plan = []fleetStatusPlan{}
	}
	for _, host := range s.Hosts {
		if host.Host == "" {
			return errors.New("host row missing host")
		}
	}
	for i, row := range s.Quota {
		if row.Host == "" || row.Pool == "" || row.Account == "" {
			return errors.New("quota row missing host, pool or account")
		}
		if row.MeasuredAt.IsZero() {
			return errors.New("quota row missing measured_at")
		}
		if row.Windows == nil {
			row.Windows = []fleetStatusWindow{}
		}
		for _, window := range row.Windows {
			if window.Window == "" {
				return errors.New("quota window missing name")
			}
		}
		s.Quota[i] = row
	}
	for _, plan := range s.Plan {
		if plan.Grade == "" || plan.T == "" || plan.Outcome == "" {
			return errors.New("plan row missing grade, scale or outcome")
		}
	}
	if len(s.Parked) > fleetParkedMax {
		return errors.New("parked list over the cap")
	}
	for _, parked := range s.Parked {
		for _, text := range []string{parked.RequestID, parked.Job, parked.OwnerLane, parked.Host, parked.Reason} {
			if utf8.RuneCountInString(text) > fleetParkedTextMax {
				return errors.New("parked entry text over the cap")
			}
		}
		if parked.RequestID == "" || parked.Job == "" || parked.OwnerLane == "" || parked.Reason == "" {
			return errors.New("parked entry missing request_id, job, owner_lane or reason")
		}
		if parked.TaskID < 0 {
			return errors.New("parked entry has a negative task_id")
		}
		if parked.Since.IsZero() {
			return errors.New("parked entry missing since")
		}
		if parked.NextCheckAt.IsZero() {
			return errors.New("parked entry missing next_check_at")
		}
	}
	return nil
}
