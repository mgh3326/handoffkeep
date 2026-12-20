package ui

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"

	"github.com/mgh3326/handoffkeep/internal/cfaccess"
	"github.com/mgh3326/handoffkeep/internal/store"
	"github.com/mgh3326/handoffkeep/internal/testdb"
)

func fleetStatusGolden(t *testing.T) string {
	t.Helper()
	body, err := os.ReadFile("testdata/fleet_status_golden.json")
	if err != nil {
		t.Fatal(err)
	}
	return string(body)
}

func TestFleetStatusSnapshotGoldenParses(t *testing.T) {
	snap, err := parseFleetStatusSnapshot(fleetStatusGolden(t))
	if err != nil {
		t.Fatalf("golden snapshot: %v", err)
	}
	if snap.V != 1 {
		t.Fatalf("v=%d, want 1", snap.V)
	}
	wantAt := time.Date(2026, 11, 15, 12, 0, 0, 0, time.UTC)
	if !snap.At.Equal(wantAt) {
		t.Fatalf("at=%s, want %s", snap.At, wantAt)
	}
	if len(snap.Hosts) != 2 || snap.Hosts[0].Host != "node-a" || !snap.Hosts[0].Accepting || snap.Hosts[1].Connected {
		t.Fatalf("hosts=%+v", snap.Hosts)
	}
	if len(snap.Quota) != 1 {
		t.Fatalf("quota=%+v", snap.Quota)
	}
	row := snap.Quota[0]
	if row.Host != "node-a" || row.Pool != "claude" || row.Account != "claude:0123456789abcdef" || !row.Fresh {
		t.Fatalf("quota row=%+v", row)
	}
	if len(row.Windows) != 2 || row.Windows[0].Window != "5h" || row.Windows[0].UsedPct == nil || *row.Windows[0].UsedPct != 41 {
		t.Fatalf("windows=%+v", row.Windows)
	}
	if len(snap.Plan) != 2 || snap.Plan[0].Outcome != "ADMITTED" || snap.Plan[1].Outcome != "NO_ELIGIBLE_HOST" {
		t.Fatalf("plan=%+v", snap.Plan)
	}
}

func TestFleetStatusSnapshotToleratesUnknownFields(t *testing.T) {
	body := `{"v":1,"at":"2026-11-15T12:00:00Z","future":{"nested":[1,2]},"hosts":[],"quota":[],"plan":[],"extra":"x"}`
	snap, err := parseFleetStatusSnapshot(body)
	if err != nil {
		t.Fatalf("unknown fields: %v", err)
	}
	if snap.Hosts == nil || snap.Quota == nil || snap.Plan == nil {
		t.Fatalf("empty lists must normalize to arrays: %+v", snap)
	}
}

func TestFleetStatusSnapshotParkedStates(t *testing.T) {
	const base = `"v":1,"at":"2026-11-15T12:00:00Z","hosts":[],"quota":[],"plan":[]`
	entry := `{"request_id":"6a3f","job":"athk7274-aside-runner","task_id":7274,"owner_lane":"auto_trader-design","host":"mac-work","reason":"host_not_accepting(on_battery)","since":"2026-11-29T05:10:02Z","next_check_at":"2026-11-29T05:12:02Z","urgent":true}`

	t.Run("absent", func(t *testing.T) {
		snap, err := parseFleetStatusSnapshot(`{` + base + `}`)
		if err != nil {
			t.Fatal(err)
		}
		if snap.Parked != nil {
			t.Fatalf("parked=%+v, want nil for a hub that does not report parks yet", snap.Parked)
		}
	})
	t.Run("empty", func(t *testing.T) {
		snap, err := parseFleetStatusSnapshot(`{` + base + `,"parked":[]}`)
		if err != nil {
			t.Fatal(err)
		}
		if snap.Parked == nil || len(snap.Parked) != 0 {
			t.Fatalf("parked=%+v (nil=%v), want a present empty array", snap.Parked, snap.Parked == nil)
		}
	})
	t.Run("entries", func(t *testing.T) {
		snap, err := parseFleetStatusSnapshot(`{` + base + `,"parked":[` + entry + `],"parked_truncated":true}`)
		if err != nil {
			t.Fatal(err)
		}
		if len(snap.Parked) != 1 || !snap.ParkedTruncated {
			t.Fatalf("parked=%+v truncated=%v", snap.Parked, snap.ParkedTruncated)
		}
		got := snap.Parked[0]
		if got.RequestID != "6a3f" || got.Job != "athk7274-aside-runner" || got.TaskID != 7274 ||
			got.OwnerLane != "auto_trader-design" || got.Host != "mac-work" ||
			got.Reason != "host_not_accepting(on_battery)" || !got.Urgent {
			t.Fatalf("parked entry=%+v", got)
		}
		wantSince := time.Date(2026, 11, 29, 5, 10, 2, 0, time.UTC)
		if !got.Since.Equal(wantSince) {
			t.Fatalf("since=%s, want %s", got.Since, wantSince)
		}
	})
}

func TestFleetStatusSnapshotRejectsMalformed(t *testing.T) {
	for name, body := range map[string]string{
		"not-json":          `not json`,
		"json-array":        `[]`,
		"trailing-data":     `{"v":1,"at":"2026-11-15T12:00:00Z","hosts":[],"quota":[],"plan":[]} {}`,
		"bad-version":       `{"v":2,"at":"2026-11-15T12:00:00Z","hosts":[],"quota":[],"plan":[]}`,
		"missing-at":        `{"v":1,"hosts":[],"quota":[],"plan":[]}`,
		"bad-at":            `{"v":1,"at":"soon","hosts":[],"quota":[],"plan":[]}`,
		"host-no-name":      `{"v":1,"at":"2026-11-15T12:00:00Z","hosts":[{"host":""}],"quota":[],"plan":[]}`,
		"quota-no-account":  `{"v":1,"at":"2026-11-15T12:00:00Z","hosts":[],"quota":[{"host":"h","pool":"p","windows":[],"measured_at":"2026-11-15T11:00:00Z"}],"plan":[]}`,
		"quota-no-measured": `{"v":1,"at":"2026-11-15T12:00:00Z","hosts":[],"quota":[{"host":"h","pool":"p","account":"p:0123456789abcdef","windows":[]}],"plan":[]}`,
		"window-no-name":    `{"v":1,"at":"2026-11-15T12:00:00Z","hosts":[],"quota":[{"host":"h","pool":"p","account":"p:0123456789abcdef","windows":[{"used_pct":1}],"measured_at":"2026-11-15T11:00:00Z"}],"plan":[]}`,
		"plan-no-outcome":   `{"v":1,"at":"2026-11-15T12:00:00Z","hosts":[],"quota":[],"plan":[{"grade":"A","t":"T1"}]}`,
		"parked-not-array":  `{"v":1,"at":"2026-11-15T12:00:00Z","hosts":[],"quota":[],"plan":[],"parked":{}}`,
		"parked-no-request": `{"v":1,"at":"2026-11-15T12:00:00Z","hosts":[],"quota":[],"plan":[],"parked":[{"job":"j","owner_lane":"l","reason":"node_disconnected","since":"2026-11-29T05:10:02Z","next_check_at":"2026-11-29T05:12:02Z"}]}`,
		"parked-no-reason":  `{"v":1,"at":"2026-11-15T12:00:00Z","hosts":[],"quota":[],"plan":[],"parked":[{"request_id":"r","job":"j","owner_lane":"l","since":"2026-11-29T05:10:02Z","next_check_at":"2026-11-29T05:12:02Z"}]}`,
		"parked-no-since":   `{"v":1,"at":"2026-11-15T12:00:00Z","hosts":[],"quota":[],"plan":[],"parked":[{"request_id":"r","job":"j","owner_lane":"l","reason":"node_disconnected","next_check_at":"2026-11-29T05:12:02Z"}]}`,
		"parked-bad-type":   `{"v":1,"at":"2026-11-15T12:00:00Z","hosts":[],"quota":[],"plan":[],"parked":[{"request_id":"r","job":"j","task_id":"7274","owner_lane":"l","reason":"node_disconnected","since":"2026-11-29T05:10:02Z","next_check_at":"2026-11-29T05:12:02Z"}]}`,
		"parked-bad-urgent": `{"v":1,"at":"2026-11-15T12:00:00Z","hosts":[],"quota":[],"plan":[],"parked":[{"request_id":"r","job":"j","owner_lane":"l","reason":"node_disconnected","since":"2026-11-29T05:10:02Z","next_check_at":"2026-11-29T05:12:02Z","urgent":"yes"}]}`,
	} {
		t.Run(name, func(t *testing.T) {
			if _, err := parseFleetStatusSnapshot(body); err == nil {
				t.Fatalf("body accepted: %s", body)
			}
		})
	}
}

func fleetStatusHandler(t *testing.T) (*Handler, *store.Store) {
	t.Helper()
	_, url := testdb.Schema(t, "ui_fleet_status")
	st, err := store.Open(context.Background(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	return &Handler{store: st, csrfKey: []byte("fleet-status-test")}, st
}

func fleetStatusGet(h *Handler, identity cfaccess.Identity) *httptest.ResponseRecorder {
	r := httptest.NewRequest(http.MethodGet, "/ui/api/fleet-status", nil)
	w := httptest.NewRecorder()
	h.serveAPI(w, r, identity)
	return w
}

func TestFleetStatusAPINoSnapshotYet(t *testing.T) {
	h, _ := fleetStatusHandler(t)
	w := fleetStatusGet(h, cfaccess.Identity{Email: "operator@example.com"})
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var response fleetStatusResponse
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Snapshot != nil {
		t.Fatalf("snapshot=%+v, want null before the first write", response.Snapshot)
	}
}

func TestFleetStatusAPIServesGoldenSnapshot(t *testing.T) {
	h, st := fleetStatusHandler(t)
	if _, _, err := st.PutDocument(context.Background(), store.Document{
		Key: fleetStatusDocKey, Kind: "note", Body: fleetStatusGolden(t), CreatedBy: "tester",
	}); err != nil {
		t.Fatal(err)
	}
	w := fleetStatusGet(h, cfaccess.Identity{Email: "operator@example.com"})
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var response fleetStatusResponse
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Snapshot == nil || len(response.Snapshot.Hosts) != 2 || len(response.Snapshot.Quota) != 1 || len(response.Snapshot.Plan) != 2 {
		t.Fatalf("snapshot=%+v", response.Snapshot)
	}
	if response.UpdatedAt == nil || response.UpdatedAt.IsZero() {
		t.Fatalf("updated_at=%v", response.UpdatedAt)
	}
}

func TestFleetStatusAPIPassesParkedThrough(t *testing.T) {
	h, st := fleetStatusHandler(t)
	body := `{"v":1,"at":"2026-11-29T05:11:00Z","hosts":[],"quota":[],"plan":[],"parked":[{"request_id":"6a3f","job":"athk7274-aside-runner","task_id":7274,"owner_lane":"auto_trader-design","host":"mac-work","reason":"host_not_accepting(on_battery)","since":"2026-11-29T05:10:02Z","next_check_at":"2026-11-29T05:12:02Z","urgent":false}],"parked_truncated":true}`
	if _, _, err := st.PutDocument(context.Background(), store.Document{
		Key: fleetStatusDocKey, Kind: "note", Body: body, CreatedBy: "tester",
	}); err != nil {
		t.Fatal(err)
	}
	w := fleetStatusGet(h, cfaccess.Identity{Email: "operator@example.com"})
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var response fleetStatusResponse
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Snapshot == nil || len(response.Snapshot.Parked) != 1 || !response.Snapshot.ParkedTruncated {
		t.Fatalf("snapshot=%+v", response.Snapshot)
	}
	if got := response.Snapshot.Parked[0]; got.RequestID != "6a3f" || got.Reason != "host_not_accepting(on_battery)" || got.Host != "mac-work" {
		t.Fatalf("parked entry=%+v", got)
	}
}

func TestFleetStatusAPIMalformedBodyIsNamedError(t *testing.T) {
	h, st := fleetStatusHandler(t)
	if _, _, err := st.PutDocument(context.Background(), store.Document{
		Key: fleetStatusDocKey, Kind: "note", Body: `{"v":1,"at":"not-a-time"}`, CreatedBy: "tester",
	}); err != nil {
		t.Fatal(err)
	}
	w := fleetStatusGet(h, cfaccess.Identity{Email: "operator@example.com"})
	if w.Code != http.StatusBadGateway {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var body map[string]string
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil || body["error"] != "fleet_status_invalid" {
		t.Fatalf("body=%s err=%v", w.Body.String(), err)
	}
}

func TestFleetStatusAPIRefusesServicePrincipals(t *testing.T) {
	h := &Handler{}
	w := fleetStatusGet(h, cfaccess.Identity{ServiceName: "svc"})
	if w.Code != http.StatusForbidden {
		t.Fatalf("status=%d, want 403", w.Code)
	}
}

func TestFleetStatusAPINoSnapshotCarriesActiveJobsFields(t *testing.T) {
	h, _ := fleetStatusHandler(t)
	w := fleetStatusGet(h, cfaccess.Identity{Email: "operator@example.com"})
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var body map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &body); err != nil {
		t.Fatal(err)
	}
	if raw, ok := body["active_jobs"]; !ok || string(raw) != "[]" {
		t.Fatalf("active_jobs=%q present=%v body=%s, want []", raw, ok, w.Body.String())
	}
	if raw, ok := body["active_jobs_truncated"]; !ok || string(raw) != "false" {
		t.Fatalf("active_jobs_truncated=%q present=%v body=%s, want false", raw, ok, w.Body.String())
	}
}

func TestFleetStatusAPIActiveJobsWithSnapshot(t *testing.T) {
	h, st := fleetStatusHandler(t)
	project := "experiment"
	task, err := st.CreateTask(t.Context(), store.Task{Lane: "fleet-jobs", Title: "Fleet live task title", Kind: "implement", Project: &project, CreatedBy: "tester"})
	if err != nil {
		t.Fatal(err)
	}
	taskID := task.ID
	if _, _, err := st.ClaimJob(t.Context(), store.Job{JobID: "fleet-live-job", TaskID: &taskID, Host: "node-a", CreatedBy: "tester"}); err != nil {
		t.Fatal(err)
	}
	role, profile, model, state := "worker", "high", "model-fleet", "spawned"
	if _, err := st.UpdateJob(t.Context(), "fleet-live-job", store.JobUpdate{State: &state, Role: &role, Profile: &profile, Model: &model}); err != nil {
		t.Fatal(err)
	}
	if _, _, err := st.PutDocument(t.Context(), store.Document{Key: fleetStatusDocKey, Kind: "note", Body: fleetStatusGolden(t), CreatedBy: "tester"}); err != nil {
		t.Fatal(err)
	}
	w := fleetStatusGet(h, cfaccess.Identity{Email: "operator@example.com"})
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%s", w.Code, w.Body.String())
	}
	var raw map[string]json.RawMessage
	if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
		t.Fatal(err)
	}
	for _, key := range []string{"active_jobs", "active_jobs_truncated"} {
		if _, ok := raw[key]; !ok {
			t.Fatalf("response missing %s: %s", key, w.Body.String())
		}
	}
	var response fleetStatusResponse
	if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
		t.Fatal(err)
	}
	if response.Snapshot == nil || len(response.ActiveJobs) != 1 || response.ActiveJobsTruncated || response.ActiveJobsUnavailable {
		t.Fatalf("response=%+v", response)
	}
	job := response.ActiveJobs[0]
	if job.JobID != "fleet-live-job" || job.TaskID != task.ID || job.TaskTitle != task.Title || job.Host != "node-a" || job.Role != role || job.Profile != profile || job.Model != model || job.State != state || job.CreatedAt.IsZero() {
		t.Fatalf("active job=%+v", job)
	}
}

func TestFleetStatusAPIActiveJobsUnavailable(t *testing.T) {
	_, url := testdb.Schema(t, "ui_fleet_jobs_unavailable")
	st, err := store.Open(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(st.Close)
	pool, err := pgxpool.New(t.Context(), url)
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(pool.Close)
	if _, err := pool.Exec(t.Context(), `DROP TABLE jobs`); err != nil {
		t.Fatal(err)
	}
	h := &Handler{store: st, csrfKey: []byte("fleet-status-test")}
	identity := cfaccess.Identity{Email: "operator@example.com"}
	for _, withSnapshot := range []bool{false, true} {
		if withSnapshot {
			if _, _, err := st.PutDocument(t.Context(), store.Document{Key: fleetStatusDocKey, Kind: "note", Body: fleetStatusGolden(t), CreatedBy: "tester"}); err != nil {
				t.Fatal(err)
			}
		}
		w := fleetStatusGet(h, identity)
		if w.Code != http.StatusOK {
			t.Fatalf("withSnapshot=%v status=%d body=%s", withSnapshot, w.Code, w.Body.String())
		}
		var raw map[string]json.RawMessage
		if err := json.Unmarshal(w.Body.Bytes(), &raw); err != nil {
			t.Fatal(err)
		}
		for _, key := range []string{"active_jobs", "active_jobs_truncated", "active_jobs_unavailable"} {
			if _, ok := raw[key]; !ok {
				t.Fatalf("withSnapshot=%v response missing %s: %s", withSnapshot, key, w.Body.String())
			}
		}
		if string(raw["active_jobs"]) != "[]" || string(raw["active_jobs_truncated"]) != "false" || string(raw["active_jobs_unavailable"]) != "true" {
			t.Fatalf("withSnapshot=%v active fields=%s %s %s", withSnapshot, raw["active_jobs"], raw["active_jobs_truncated"], raw["active_jobs_unavailable"])
		}
		var response fleetStatusResponse
		if err := json.Unmarshal(w.Body.Bytes(), &response); err != nil {
			t.Fatal(err)
		}
		if response.ActiveJobs == nil || len(response.ActiveJobs) != 0 || response.ActiveJobsTruncated || !response.ActiveJobsUnavailable {
			t.Fatalf("withSnapshot=%v response=%+v", withSnapshot, response)
		}
		if withSnapshot && response.Snapshot == nil {
			t.Fatalf("withSnapshot=%v snapshot=nil", withSnapshot)
		}
		if !withSnapshot && response.Snapshot != nil {
			t.Fatalf("withSnapshot=%v snapshot=%+v, want nil", withSnapshot, response.Snapshot)
		}
	}
}

// fleetParkedBody builds a snapshot whose parked list holds the given entries,
// each already encoded as a JSON object.
func fleetParkedBody(entries ...string) string {
	return `{"v":1,"at":"2026-11-29T05:11:00Z","hosts":[],"quota":[],"plan":[],"parked":[` + strings.Join(entries, ",") + `]}`
}

func fleetParkedEntry(overrides map[string]string) string {
	fields := map[string]string{
		"request_id":    `"r"`,
		"job":           `"j"`,
		"task_id":       `7274`,
		"owner_lane":    `"l"`,
		"host":          `"mac-work"`,
		"reason":        `"node_disconnected"`,
		"since":         `"2026-11-29T05:10:02Z"`,
		"next_check_at": `"2026-11-29T05:12:02Z"`,
		"urgent":        `false`,
	}
	for key, value := range overrides {
		fields[key] = value
	}
	parts := make([]string, 0, len(fields))
	for _, key := range []string{"request_id", "job", "task_id", "owner_lane", "host", "reason", "since", "next_check_at", "urgent"} {
		parts = append(parts, `"`+key+`":`+fields[key])
	}
	return `{` + strings.Join(parts, ",") + `}`
}

func TestFleetStatusParkedRequiresHostAndUrgent(t *testing.T) {
	cases := map[string]string{
		"host-null":      fleetParkedEntry(map[string]string{"host": "null"}),
		"urgent-null":    fleetParkedEntry(map[string]string{"urgent": "null"}),
		"host-missing":   strings.Replace(fleetParkedEntry(nil), `"host":"mac-work",`, "", 1),
		"urgent-missing": strings.Replace(fleetParkedEntry(nil), `,"urgent":false`, "", 1),
	}
	for name, entry := range cases {
		if _, err := parseFleetStatusSnapshot(fleetParkedBody(entry)); err == nil {
			t.Fatalf("%s: accepted %s, want a refusal", name, entry)
		}
	}
	// An empty host is present, so it is accepted; the page shows 호스트 없음.
	if _, err := parseFleetStatusSnapshot(fleetParkedBody(fleetParkedEntry(map[string]string{"host": `""`}))); err != nil {
		t.Fatalf("empty host: %v", err)
	}
}

func TestFleetStatusParkedCountCap(t *testing.T) {
	entries := make([]string, fleetParkedMax)
	for i := range entries {
		entries[i] = fleetParkedEntry(nil)
	}
	if _, err := parseFleetStatusSnapshot(fleetParkedBody(entries...)); err != nil {
		t.Fatalf("%d entries: %v", fleetParkedMax, err)
	}
	entries = append(entries, fleetParkedEntry(nil))
	if _, err := parseFleetStatusSnapshot(fleetParkedBody(entries...)); err == nil {
		t.Fatalf("%d entries accepted, want a refusal, not a cut", len(entries))
	}
}

func TestFleetStatusParkedTextCap(t *testing.T) {
	// 256 code points of a 3-byte rune: over 256 bytes, still at the cap.
	atCap := strings.Repeat("가", fleetParkedTextMax)
	if _, err := parseFleetStatusSnapshot(fleetParkedBody(fleetParkedEntry(map[string]string{"reason": `"` + atCap + `"`}))); err != nil {
		t.Fatalf("%d code points: %v", fleetParkedTextMax, err)
	}
	over := strings.Repeat("가", fleetParkedTextMax+1)
	for _, field := range []string{"request_id", "job", "owner_lane", "host", "reason"} {
		entry := fleetParkedEntry(map[string]string{field: `"` + over + `"`})
		if _, err := parseFleetStatusSnapshot(fleetParkedBody(entry)); err == nil {
			t.Fatalf("%s over the cap accepted, want a refusal", field)
		}
	}
}
