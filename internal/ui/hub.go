package ui

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strings"
	"sync"
	"time"
)

type hubProxy struct {
	url      string
	token    string
	client   *http.Client
	cacheTTL time.Duration

	mu       sync.Mutex
	snapshot *hubSnapshot

	fleetMu     sync.Mutex
	fleetCached fleetResponse
	fleetAt     time.Time
	fleetReady  bool
	failCached  fleetResponse
	failAt      time.Time
	failReady   bool
	lastResult  fleetResponse
	fleetWait   chan struct{}
	lastSuccess *fleetResponse
}

type hubStatusError int

func (e hubStatusError) Error() string { return fmt.Sprintf("hub status %d", e) }

type hubSnapshot struct {
	view        hubView
	collectedAt time.Time
}

type hubView struct {
	Status          string
	CollectedAt     time.Time
	Nodes           []hubNodeView
	Jobs            []hubJobView
	JobsUnsupported bool
	JobsUnavailable bool
}

type hubNodeView struct {
	MachineID          string
	State              string
	Accepting          string
	AcceptingOverride  string
	NotAcceptingReason string
	AcceptingAlert     bool
	LastPing           string
	Version            string
	FreePct            string
	CompressedMB       string
	SwapUsedMB         string
	FreePctAlert       bool
	SwapUsedAlert      bool
}

type hubJobView struct {
	Machine   string
	JobID     string
	OwnerLane string
	Pane      string
	Tier      string
	StartedAt string
}

func newHubProxy(rawURL, token string, client *http.Client) *hubProxy {
	if client == nil {
		client = &http.Client{Timeout: 3 * time.Second}
	}
	return &hubProxy{url: strings.TrimRight(strings.TrimSpace(rawURL), "/"), token: strings.TrimSpace(token), client: client}
}

// configured is false for a nil proxy too: a console built without a hub has
// none to read, and its fleet page must say so rather than panic.
func (p *hubProxy) configured() bool { return p != nil && p.url != "" && p.token != "" }

func (p *hubProxy) current(ctx context.Context) hubView {
	if !p.configured() {
		return hubView{Status: "unconfigured"}
	}
	nodes, err := p.nodes(ctx)
	if err == nil {
		view := hubView{Status: "current", Nodes: nodeViews(nodes)}
		jobs, status, jobsErr := p.jobs(ctx)
		switch {
		case status == http.StatusNotFound || status == http.StatusMethodNotAllowed:
			view.JobsUnsupported = true
		case jobsErr != nil:
			view.JobsUnavailable = true
		default:
			view.Jobs = jobViews(jobs)
		}
		now := time.Now().UTC()
		view.CollectedAt = now
		p.mu.Lock()
		p.snapshot = &hubSnapshot{view: view, collectedAt: now}
		p.mu.Unlock()
		return view
	}
	p.mu.Lock()
	snapshot := p.snapshot
	p.mu.Unlock()
	if snapshot == nil {
		return hubView{Status: "unavailable"}
	}
	view := snapshot.view
	view.Status = "stale"
	view.CollectedAt = snapshot.collectedAt
	return view
}

func (p *hubProxy) nodes(parent context.Context) ([]hubNode, error) {
	var response struct {
		Nodes []hubNode `json:"nodes"`
	}
	_, err := p.getJSON(parent, "/v1/nodes", &response)
	return response.Nodes, err
}

func (p *hubProxy) jobs(parent context.Context) ([]hubJob, int, error) {
	var wrapped struct {
		Jobs []hubJob `json:"jobs"`
	}
	status, err := p.getJSON(parent, "/v1/jobs", &wrapped)
	return wrapped.Jobs, status, err
}

func (p *hubProxy) rawNodes(parent context.Context) ([]map[string]json.RawMessage, int, error) {
	var wrapped struct {
		Nodes []map[string]json.RawMessage `json:"nodes"`
	}
	status, err := p.getJSON(parent, "/v1/nodes", &wrapped)
	return wrapped.Nodes, status, err
}

func (p *hubProxy) rawLanes(parent context.Context) ([]json.RawMessage, int, error) {
	var wrapped struct {
		Lanes []json.RawMessage `json:"lanes"`
	}
	status, err := p.getJSON(parent, "/v1/lanes", &wrapped)
	return wrapped.Lanes, status, err
}

func (p *hubProxy) rawJobs(parent context.Context) ([]json.RawMessage, int, error) {
	var wrapped struct {
		Jobs []json.RawMessage `json:"jobs"`
	}
	status, err := p.getJSON(parent, "/v1/jobs", &wrapped)
	return wrapped.Jobs, status, err
}

func (p *hubProxy) getJSON(parent context.Context, endpoint string, target any) (int, error) {
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, p.url+endpoint, nil)
	if err != nil {
		return 0, err
	}
	req.Header.Set("Authorization", "Bearer "+p.token)
	response, err := p.client.Do(req)
	if err != nil {
		return 0, err
	}
	defer response.Body.Close()
	if response.StatusCode != http.StatusOK {
		return response.StatusCode, fmt.Errorf("hub nodes status %d", response.StatusCode)
	}
	if err := json.NewDecoder(response.Body).Decode(target); err != nil {
		return response.StatusCode, err
	}
	return response.StatusCode, nil
}

// emitLaneEvent uses the producer-less hub ingress endpoint. It deliberately
// returns only a duplicate flag and sanitized status error: callers never need
// the hub token or a remote response body in a browser response.
func (p *hubProxy) emitLaneEvent(parent context.Context, lane, eventID, text string) (bool, error) {
	if !p.configured() {
		return false, errors.New("hub is not configured")
	}
	payload, err := json.Marshal(struct {
		Kind    string `json:"kind"`
		Lane    string `json:"lane"`
		EventID string `json:"event_id"`
		Text    string `json:"text"`
		Label   string `json:"label"`
	}{Kind: "lane.event", Lane: lane, EventID: eventID, Text: text, Label: "operator-web"})
	if err != nil {
		return false, err
	}
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.url+"/v1/relay/events", bytes.NewReader(payload))
	if err != nil {
		return false, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+p.token)
	response, err := p.client.Do(req)
	if err != nil {
		return false, err
	}
	defer response.Body.Close()
	switch response.StatusCode {
	case http.StatusCreated:
		return false, nil
	case http.StatusConflict:
		return true, nil
	default:
		return false, hubStatusError(response.StatusCode)
	}
}

// setBatterySpawn relays one host's battery spawn switch to the hub with
// hk's hub credential. It returns the hub's status and body; the caller maps
// the status, so the hub's own text never reaches the browser unexamined.
func (p *hubProxy) setBatterySpawn(parent context.Context, machine string, allow bool) (int, []byte, error) {
	if !p.configured() {
		return 0, nil, errors.New("hub is not configured")
	}
	payload, err := json.Marshal(struct {
		Allow bool `json:"allow"`
	}{Allow: allow})
	if err != nil {
		return 0, nil, err
	}
	ctx, cancel := context.WithTimeout(parent, 3*time.Second)
	defer cancel()
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, p.url+"/v1/nodes/"+machine+"/battery-spawn", bytes.NewReader(payload))
	if err != nil {
		return 0, nil, err
	}
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+p.token)
	response, err := p.client.Do(req)
	if err != nil {
		return 0, nil, err
	}
	defer response.Body.Close()
	body, err := io.ReadAll(io.LimitReader(response.Body, 64*1024))
	if err != nil {
		return 0, nil, err
	}
	return response.StatusCode, body, nil
}

type hubNode struct {
	MachineID          string              `json:"machine_id"`
	State              string              `json:"state"`
	Accepting          bool                `json:"accepting"`
	AcceptingEffective bool                `json:"accepting_effective"`
	AcceptingOverride  string              `json:"accepting_override"`
	AlertClass         string              `json:"alert_class"`
	LastPingMS         *int64              `json:"last_ping_ms"`
	Load               *hubNodeLoad        `json:"load"`
	Memory             *hubMemory          `json:"memory"`
	RemoteMeta         json.RawMessage     `json:"remote_meta"`
	SessionSnapshot    *hubSessionSnapshot `json:"session_snapshot"`
	// The power fields come from hub GET /v1/nodes (hk 7278): Laptop says
	// whether the switch applies, PowerRefusal is what placement applies.
	Laptop          bool       `json:"laptop"`
	PowerSource     string     `json:"power_source"`
	PowerReportedAt *time.Time `json:"power_reported_at,omitempty"`
	AllowOnBattery  bool       `json:"allow_on_battery"`
	PowerRefusal    string     `json:"power_refusal"`
}

// hubSessionSnapshot mirrors the hub /v1/nodes nested projection. Field names
// and types match panewire HubSessionSnapshot; values are supplied by tests as
// synthetic fixtures.
type hubSessionSnapshot struct {
	Sessions       []hubSession `json:"sessions"`
	SnapshotStatus string       `json:"snapshot_status"`
	Truncated      bool         `json:"truncated"`
	ReceivedAt     string       `json:"received_at"`
	Stale          bool         `json:"stale"`
}

type hubSession struct {
	PaneID           string `json:"pane_id"`
	WorkspaceID      string `json:"workspace_id"`
	Label            string `json:"label"`
	AgentName        string `json:"agent_name,omitempty"`
	DisplayLabel     string `json:"display_label,omitempty"`
	Status           string `json:"status"`
	InteractiveReady *bool  `json:"interactive_ready,omitempty"`
	Revision         int64  `json:"revision"`
	StateChangeSeq   int64  `json:"state_change_seq"`
}

type hubMemory struct {
	FreePct      *float64 `json:"free_pct"`
	CompressedMB *float64 `json:"compressed_mb"`
	SwapUsedMB   *float64 `json:"swap_used_mb"`
	PSISomeAvg10 *float64 `json:"psi_some_avg10"`
	Source       string   `json:"source"`
}

// hubNodeLoad mirrors panewire hub.go HubNodeLoad: every field is a pointer so
// an unmeasured value decodes as nil rather than a fabricated zero.
type hubNodeLoad struct {
	Load1  *float64 `json:"load1"`
	Load5  *float64 `json:"load5"`
	Load15 *float64 `json:"load15"`
	NCPU   *int     `json:"ncpu"`
}

type hubJob struct {
	Machine       string `json:"machine"`
	JobID         string `json:"job_id"`
	OwnerLane     string `json:"owner_lane"`
	Pane          string `json:"pane"`
	Tier          string `json:"tier"`
	Role          string `json:"role"`
	StartedAt     string `json:"started_at"`
	LastEventKind string `json:"last_event_kind"`
	LastEventAt   string `json:"last_event_at"`
}

func nodeViews(nodes []hubNode) []hubNodeView {
	out := make([]hubNodeView, 0, len(nodes))
	for _, node := range nodes {
		view := hubNodeView{
			MachineID:         node.MachineID,
			State:             node.State,
			Accepting:         fmt.Sprint(node.AcceptingEffective),
			AcceptingOverride: node.AcceptingOverride,
			AcceptingAlert:    !node.AcceptingEffective,
			LastPing:          intValue(node.LastPingMS),
			FreePct:           "미측정",
			CompressedMB:      "미측정",
			SwapUsedMB:        "미측정",
		}
		if node.AcceptingEffective != node.Accepting && node.AcceptingOverride == "" {
			view.AcceptingOverride = fmt.Sprintf("reported %t", node.Accepting)
		}
		if !node.AcceptingEffective {
			view.NotAcceptingReason = node.AlertClass
			if view.NotAcceptingReason == "" {
				view.NotAcceptingReason = node.AcceptingOverride
			}
		}
		var meta map[string]json.RawMessage
		if json.Unmarshal(node.RemoteMeta, &meta) == nil {
			_ = json.Unmarshal(meta["version"], &view.Version)
		}
		if node.Memory != nil {
			view.FreePct = floatValue(node.Memory.FreePct)
			view.CompressedMB = floatValue(node.Memory.CompressedMB)
			view.SwapUsedMB = floatValue(node.Memory.SwapUsedMB)
			view.FreePctAlert = node.Memory.FreePct != nil && *node.Memory.FreePct < 30
			view.SwapUsedAlert = node.Memory.SwapUsedMB != nil && *node.Memory.SwapUsedMB > 1536
		}
		out = append(out, view)
	}
	return out
}

func jobViews(jobs []hubJob) []hubJobView {
	out := make([]hubJobView, 0, len(jobs))
	for _, job := range jobs {
		out = append(out, hubJobView{Machine: job.Machine, JobID: job.JobID, OwnerLane: job.OwnerLane, Pane: job.Pane, Tier: job.Tier, StartedAt: job.StartedAt})
	}
	return out
}

func intValue(value *int64) string {
	if value == nil {
		return "미측정"
	}
	return fmt.Sprint(*value)
}

func floatValue(value *float64) string {
	if value == nil {
		return "미측정"
	}
	return fmt.Sprintf("%g", *value)
}
