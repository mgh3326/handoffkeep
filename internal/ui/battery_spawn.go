package ui

import (
	"encoding/json"
	"fmt"
	"io"
	"net/http"
	"regexp"

	"github.com/mgh3326/handoffkeep/internal/cfaccess"
	"github.com/mgh3326/handoffkeep/internal/store"
)

// batterySpawnPathRE matches the per-host battery spawn switch route. The
// machine segment is validated with store.ValidHostID before any hub call.
var batterySpawnPathRE = regexp.MustCompile(`^/ui/api/nodes/([^/]+)/battery-spawn$`)

// batterySpawnBodyLimit caps the switch body: one boolean and its key.
const batterySpawnBodyLimit = 1 << 10

// batterySpawnResult is the hub's answer to the switch write (hk 7278). The
// booleans are pointers so an absent or null field is told apart from an
// explicit false: a reply missing them is not a successful write.
type batterySpawnResult struct {
	MachineID      string `json:"machine_id"`
	AllowOnBattery *bool  `json:"allow_on_battery"`
	Changed        *bool  `json:"changed"`
}

// batterySpawn sets one host's battery spawn switch. It is an operator write:
// the same origin, CSRF and audit path as the console's other writes, relayed
// to the hub with hk's hub credential. The hub's 200 is parsed and re-emitted,
// its 400 and 401 become console codes, and any other status is hub_error.
func (h *Handler) batterySpawn(w http.ResponseWriter, r *http.Request, identity cfaccess.Identity) {
	outcome := writeOutcome{action: "battery-spawn", target: "-", eventID: "-", result: "invalid"}
	defer func() {
		h.audit(apiIdentity(identity), outcome.action, outcome.target, outcome.eventID, outcome.result)
	}()
	if identity.ServiceName != "" {
		outcome.result = "service_reject"
		writeJSONError(w, http.StatusForbidden, "operator_only")
		return
	}
	if !sameOrigin(r) {
		outcome.result = "origin_reject"
		writeJSONError(w, http.StatusForbidden, "origin_rejected")
		return
	}
	if !h.validHeaderCSRF(r, identity.Email) {
		outcome.result = "csrf_reject"
		writeJSONError(w, http.StatusForbidden, "csrf_rejected")
		return
	}
	machine := batterySpawnMachine(r.URL.Path)
	if !store.ValidHostID(machine) {
		outcome.result = "invalid_machine"
		writeJSONError(w, http.StatusBadRequest, "invalid_machine")
		return
	}
	outcome.target = machine

	r.Body = http.MaxBytesReader(w, r.Body, batterySpawnBodyLimit)
	decoder := json.NewDecoder(r.Body)
	decoder.DisallowUnknownFields()
	var input struct {
		Allow *bool `json:"allow"`
	}
	if err := decoder.Decode(&input); err != nil || input.Allow == nil {
		writeJSONError(w, http.StatusBadRequest, "invalid_request")
		return
	}
	if err := decoder.Decode(&struct{}{}); err != io.EOF {
		writeJSONError(w, http.StatusBadRequest, "invalid_request")
		return
	}

	status, body, err := h.hub.setBatterySpawn(r.Context(), machine, *input.Allow)
	if err != nil {
		outcome.result = "hub_unavailable"
		writeJSONError(w, http.StatusBadGateway, "hub_unavailable")
		return
	}
	switch status {
	case http.StatusOK:
		var result batterySpawnResult
		if err := json.Unmarshal(body, &result); err != nil || result.MachineID != machine ||
			result.AllowOnBattery == nil || result.Changed == nil {
			outcome.result = "hub_invalid"
			writeJSONError(w, http.StatusBadGateway, "hub_invalid")
			return
		}
		outcome.result = "ok"
		writeBoardJSON(w, result)
	case http.StatusBadRequest:
		outcome.result = "hub_rejected"
		writeJSONError(w, http.StatusBadRequest, "hub_rejected")
	case http.StatusUnauthorized:
		// The console's own hub credential was refused; the operator's request
		// was fine, so this is a gateway failure, not an authentication answer.
		outcome.result = "hub_unauthorized"
		writeJSONError(w, http.StatusBadGateway, "hub_unauthorized")
	default:
		outcome.result = fmt.Sprintf("hub_status_%d", status)
		writeJSONError(w, http.StatusBadGateway, "hub_error")
	}
}

// batterySpawnMachine returns the machine segment of a switch route, or "" when
// the path is not one.
func batterySpawnMachine(path string) string {
	match := batterySpawnPathRE.FindStringSubmatch(path)
	if match == nil {
		return ""
	}
	return match[1]
}
