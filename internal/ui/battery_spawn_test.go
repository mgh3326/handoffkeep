package ui

import (
	"bytes"
	"context"
	"encoding/json"
	"io"
	"log"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync"
	"testing"

	"github.com/mgh3326/handoffkeep/internal/cfaccess"
)

const batteryTestToken = "console-hub-token"

// batteryFakeHub stands in for the hub's /v1 routes the switch and the power
// read use. It records every call so a test can prove a refusal never reached
// the hub.
type batteryFakeHub struct {
	mu         sync.Mutex
	switchCode int
	switchBody string
	nodesCode  int
	nodesBody  string
	calls      []batteryHubCall
	server     *httptest.Server
}

type batteryHubCall struct {
	method, path, auth, body string
}

func newBatteryFakeHub(t *testing.T) *batteryFakeHub {
	t.Helper()
	fake := &batteryFakeHub{
		switchCode: http.StatusOK,
		switchBody: `{"machine_id":"machine-a","allow_on_battery":true,"changed":true}`,
		nodesCode:  http.StatusOK,
		nodesBody:  `{"nodes":[]}`,
	}
	fake.server = httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		raw, _ := io.ReadAll(r.Body)
		fake.mu.Lock()
		fake.calls = append(fake.calls, batteryHubCall{method: r.Method, path: r.URL.Path, auth: r.Header.Get("Authorization"), body: string(raw)})
		status, body := fake.switchCode, fake.switchBody
		if r.Method == http.MethodGet && r.URL.Path == "/v1/nodes" {
			status, body = fake.nodesCode, fake.nodesBody
		}
		fake.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.WriteHeader(status)
		_, _ = io.WriteString(w, body)
	}))
	t.Cleanup(fake.server.Close)
	return fake
}

func (f *batteryFakeHub) recorded() []batteryHubCall {
	f.mu.Lock()
	defer f.mu.Unlock()
	return append([]batteryHubCall(nil), f.calls...)
}

func (f *batteryFakeHub) setSwitch(code int, body string) {
	f.mu.Lock()
	defer f.mu.Unlock()
	f.switchCode, f.switchBody = code, body
}

func batteryHandler(hubURL string) *Handler {
	return &Handler{csrfKey: []byte("battery-spawn-test"), hub: newHubProxy(hubURL, batteryTestToken, nil)}
}

var batteryOperator = cfaccess.Identity{Email: "operator@example.com"}

// batterySpawnPost sends one switch write through the console's API dispatcher
// as the operator, with a valid CSRF pair unless withCSRF is false.
func batterySpawnPost(t *testing.T, h *Handler, identity cfaccess.Identity, path, body string, withCSRF bool) *httptest.ResponseRecorder {
	t.Helper()
	r := httptest.NewRequest(http.MethodPost, "http://example.com"+path, strings.NewReader(body))
	r.Header.Set("Origin", "http://example.com")
	if withCSRF {
		token, err := h.newCSRFToken(identity.Email)
		if err != nil {
			t.Fatal(err)
		}
		r.AddCookie(&http.Cookie{Name: csrfCookie, Value: token})
		r.Header.Set("X-CSRF-Token", token)
	}
	w := httptest.NewRecorder()
	h.serveAPI(w, r, identity)
	return w
}

func TestBatterySpawnRelaysExactBodyWithHubCredential(t *testing.T) {
	fake := newBatteryFakeHub(t)
	h := batteryHandler(fake.server.URL)

	w := batterySpawnPost(t, h, batteryOperator, "/ui/api/nodes/machine-a/battery-spawn", `{"allow":true}`, true)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%q", w.Code, w.Body.String())
	}
	var got batterySpawnResult
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("body %q: %v", w.Body.String(), err)
	}
	if got.MachineID != "machine-a" || got.AllowOnBattery == nil || !*got.AllowOnBattery || got.Changed == nil || !*got.Changed {
		t.Fatalf("result=%+v", got)
	}
	calls := fake.recorded()
	if len(calls) != 1 {
		t.Fatalf("hub calls=%d want 1", len(calls))
	}
	call := calls[0]
	if call.method != http.MethodPost || call.path != "/v1/nodes/machine-a/battery-spawn" {
		t.Fatalf("hub call %s %s", call.method, call.path)
	}
	if call.auth != "Bearer "+batteryTestToken {
		t.Fatalf("hub auth=%q", call.auth)
	}
	if call.body != `{"allow":true}` {
		t.Fatalf("hub body=%q want exactly {\"allow\":true}", call.body)
	}
}

func TestBatterySpawnMapsHubAnswers(t *testing.T) {
	for _, tc := range []struct {
		name       string
		hubCode    int
		hubBody    string
		wantStatus int
		wantError  string
	}{
		{"hub 400 is rejected", http.StatusBadRequest, `{"error":"bad_request"}`, http.StatusBadRequest, "hub_rejected"},
		{"hub 401 is a gateway failure", http.StatusUnauthorized, `{"error":"unauthorized"}`, http.StatusBadGateway, "hub_unauthorized"},
		{"hub 500 is hub_error", http.StatusInternalServerError, `oops`, http.StatusBadGateway, "hub_error"},
		{"hub 200 with another machine", http.StatusOK, `{"machine_id":"machine-a-alt","allow_on_battery":true,"changed":true}`, http.StatusBadGateway, "hub_invalid"},
		{"hub 200 not json", http.StatusOK, `not json`, http.StatusBadGateway, "hub_invalid"},
		{"hub 200 without allow_on_battery", http.StatusOK, `{"machine_id":"machine-a"}`, http.StatusBadGateway, "hub_invalid"},
		{"hub 200 without changed", http.StatusOK, `{"machine_id":"machine-a","allow_on_battery":false}`, http.StatusBadGateway, "hub_invalid"},
		{"hub 200 with null changed", http.StatusOK, `{"machine_id":"machine-a","allow_on_battery":false,"changed":null}`, http.StatusBadGateway, "hub_invalid"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := newBatteryFakeHub(t)
			fake.setSwitch(tc.hubCode, tc.hubBody)
			h := batteryHandler(fake.server.URL)
			w := batterySpawnPost(t, h, batteryOperator, "/ui/api/nodes/machine-a/battery-spawn", `{"allow":false}`, true)
			if w.Code != tc.wantStatus || w.Body.String() != `{"error":"`+tc.wantError+`"}` {
				t.Fatalf("status=%d body=%q want %d %s", w.Code, w.Body.String(), tc.wantStatus, tc.wantError)
			}
		})
	}
}

func TestBatterySpawnAcceptsExplicitFalseFromHub(t *testing.T) {
	fake := newBatteryFakeHub(t)
	fake.setSwitch(http.StatusOK, `{"machine_id":"machine-a","allow_on_battery":false,"changed":false}`)
	h := batteryHandler(fake.server.URL)
	w := batterySpawnPost(t, h, batteryOperator, "/ui/api/nodes/machine-a/battery-spawn", `{"allow":false}`, true)
	if w.Code != http.StatusOK {
		t.Fatalf("status=%d body=%q want 200", w.Code, w.Body.String())
	}
	var got map[string]any
	if err := json.Unmarshal(w.Body.Bytes(), &got); err != nil {
		t.Fatalf("body %q is not JSON: %v", w.Body.String(), err)
	}
	if got["machine_id"] != "machine-a" || got["allow_on_battery"] != false || got["changed"] != false {
		t.Fatalf("relayed body = %v, want machine-a with allow_on_battery=false changed=false", got)
	}
}

func TestBatterySpawnHubUnreachableIsUnavailable(t *testing.T) {
	fake := newBatteryFakeHub(t)
	url := fake.server.URL
	fake.server.Close()
	h := batteryHandler(url)
	w := batterySpawnPost(t, h, batteryOperator, "/ui/api/nodes/machine-a/battery-spawn", `{"allow":true}`, true)
	if w.Code != http.StatusBadGateway || w.Body.String() != `{"error":"hub_unavailable"}` {
		t.Fatalf("status=%d body=%q", w.Code, w.Body.String())
	}
}

func TestBatterySpawnRefusesBadInputBeforeAnyHubCall(t *testing.T) {
	for _, tc := range []struct {
		name, path, body string
		wantError        string
	}{
		{"uppercase machine", "/ui/api/nodes/Mac_Work/battery-spawn", `{"allow":true}`, "invalid_machine"},
		{"overlong machine", "/ui/api/nodes/" + strings.Repeat("a", 33) + "/battery-spawn", `{"allow":true}`, "invalid_machine"},
		{"unknown field", "/ui/api/nodes/machine-a/battery-spawn", `{"allow":true,"floor":10}`, "invalid_request"},
		{"missing allow", "/ui/api/nodes/machine-a/battery-spawn", `{}`, "invalid_request"},
		{"non-boolean allow", "/ui/api/nodes/machine-a/battery-spawn", `{"allow":"yes"}`, "invalid_request"},
		{"trailing data", "/ui/api/nodes/machine-a/battery-spawn", `{"allow":true} {}`, "invalid_request"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := newBatteryFakeHub(t)
			h := batteryHandler(fake.server.URL)
			w := batterySpawnPost(t, h, batteryOperator, tc.path, tc.body, true)
			if w.Code != http.StatusBadRequest || w.Body.String() != `{"error":"`+tc.wantError+`"}` {
				t.Fatalf("status=%d body=%q", w.Code, w.Body.String())
			}
			if calls := fake.recorded(); len(calls) != 0 {
				t.Fatalf("refused input reached the hub: %+v", calls)
			}
		})
	}
}

func TestBatterySpawnGuardsRefuseBeforeAnyHubCall(t *testing.T) {
	for _, tc := range []struct {
		name      string
		identity  cfaccess.Identity
		withCSRF  bool
		wantError string
	}{
		{"service principal", cfaccess.Identity{ServiceName: "svc"}, true, "operator_only"},
		{"missing csrf", batteryOperator, false, "csrf_rejected"},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fake := newBatteryFakeHub(t)
			h := batteryHandler(fake.server.URL)
			w := batterySpawnPost(t, h, tc.identity, "/ui/api/nodes/machine-a/battery-spawn", `{"allow":true}`, tc.withCSRF)
			if w.Code != http.StatusForbidden || w.Body.String() != `{"error":"`+tc.wantError+`"}` {
				t.Fatalf("status=%d body=%q", w.Code, w.Body.String())
			}
			if calls := fake.recorded(); len(calls) != 0 {
				t.Fatalf("refused write reached the hub: %+v", calls)
			}
		})
	}
}

func TestBatterySpawnAuditUsesConsoleWriteFields(t *testing.T) {
	var logs bytes.Buffer
	previous := log.Writer()
	log.SetOutput(&logs)
	t.Cleanup(func() { log.SetOutput(previous) })

	fake := newBatteryFakeHub(t)
	h := batteryHandler(fake.server.URL)
	batterySpawnPost(t, h, batteryOperator, "/ui/api/nodes/machine-a/battery-spawn", `{"allow":true}`, true)
	fake.setSwitch(http.StatusBadRequest, `{"error":"bad_request"}`)
	batterySpawnPost(t, h, batteryOperator, "/ui/api/nodes/machine-a/battery-spawn", `{"allow":true}`, true)

	want := []string{
		"ui.write email=operator:operator@example.com action=battery-spawn target=machine-a event_id=- result=ok",
		"ui.write email=operator:operator@example.com action=battery-spawn target=machine-a event_id=- result=hub_rejected",
	}
	for _, line := range want {
		if !strings.Contains(logs.String(), line) {
			t.Fatalf("audit line %q missing from:\n%s", line, logs.String())
		}
	}
}

func TestAcceptingRouteIsGone(t *testing.T) {
	fake := newBatteryFakeHub(t)
	h := batteryHandler(fake.server.URL)
	// The old relay answered this path; it is now an unknown route, which the
	// console's API dispatcher answers 405 and audits as invalid.
	w := batterySpawnPost(t, h, batteryOperator, "/ui/api/nodes/machine-a/accepting", `{"accepting":true,"reason":"x"}`, true)
	if w.Code != http.StatusMethodNotAllowed {
		t.Fatalf("status=%d body=%q", w.Code, w.Body.String())
	}
	if calls := fake.recorded(); len(calls) != 0 {
		t.Fatalf("removed route reached the hub: %+v", calls)
	}
}

func TestFleetPowerReadsHubPowerFields(t *testing.T) {
	fake := newBatteryFakeHub(t)
	fake.nodesBody = `{"nodes":[
		{"machine_id":"machine-a","laptop":true,"power_source":"battery","power_reported_at":"2026-11-29T05:20:00Z","allow_on_battery":false,"power_refusal":"on_battery","accepting":true},
		{"machine_id":"machine-a-alt","laptop":true,"power_source":"ac","allow_on_battery":true,"power_refusal":""},
		{"machine_id":"machine-c","laptop":false,"power_source":"unknown","power_refusal":""}
	]}`
	h := batteryHandler(fake.server.URL)
	view := h.fleetPower(context.Background())
	if !view.OK || view.Error != "" || len(view.Hosts) != 3 {
		t.Fatalf("view=%+v", view)
	}
	work := view.Hosts[0]
	if work.MachineID != "machine-a" || !work.Laptop || work.PowerSource != "battery" || work.AllowOnBattery || work.PowerRefusal != "on_battery" {
		t.Fatalf("machine-a=%+v", work)
	}
	if work.PowerReportedAt == nil || work.PowerReportedAt.UTC().Hour() != 5 {
		t.Fatalf("machine-a reported_at=%v", work.PowerReportedAt)
	}
	if view.Hosts[1].MachineID != "machine-a-alt" || view.Hosts[1].PowerReportedAt != nil {
		t.Fatalf("second node=%+v", view.Hosts[1])
	}
	for _, call := range fake.recorded() {
		if call.method != http.MethodGet || call.path != "/v1/nodes" || call.auth != "Bearer "+batteryTestToken {
			t.Fatalf("power read call %+v", call)
		}
	}
}

func TestFleetPowerNamesEveryFailure(t *testing.T) {
	fake := newBatteryFakeHub(t)
	fake.nodesCode = http.StatusInternalServerError
	failed := batteryHandler(fake.server.URL).fleetPower(context.Background())
	if failed.OK || failed.Error != "status_500" || failed.Hosts == nil || len(failed.Hosts) != 0 {
		t.Fatalf("status 500 view=%+v", failed)
	}

	fake.nodesCode = http.StatusOK
	fake.nodesBody = `not json`
	if view := batteryHandler(fake.server.URL).fleetPower(context.Background()); view.OK || view.Error != "hub_invalid" {
		t.Fatalf("malformed view=%+v", view)
	}

	url := fake.server.URL
	fake.server.Close()
	if view := batteryHandler(url).fleetPower(context.Background()); view.OK || view.Error != "unreachable" {
		t.Fatalf("unreachable view=%+v", view)
	}

	if view := batteryHandler("").fleetPower(context.Background()); view.OK || view.Error != "unconfigured" {
		t.Fatalf("unconfigured view=%+v", view)
	}
	if view := (&Handler{}).fleetPower(context.Background()); view.OK || view.Error != "unconfigured" {
		t.Fatalf("nil hub view=%+v", view)
	}
}

func TestFleetPowerJSONNamesErrorWithoutHosts(t *testing.T) {
	body, err := json.Marshal(fleetPowerView{Error: "unreachable", Hosts: []fleetPowerHost{}})
	if err != nil {
		t.Fatal(err)
	}
	if string(body) != `{"ok":false,"error":"unreachable","hosts":[]}` {
		t.Fatalf("body=%s", body)
	}
}
