package ui

import (
	"crypto/hmac"
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/mgh3326/handoffkeep/internal/cfaccess"
	"github.com/mgh3326/handoffkeep/internal/store"
)

const glanceBodyLimit = 256 * 1024

var glanceStates = append(store.TaskStates(), store.AwaitingDecisionKey)

type glanceHub struct {
	OK    bool   `json:"ok"`
	Error string `json:"error"`
}

type glanceTask struct {
	ID        int64     `json:"id"`
	Lane      string    `json:"lane"`
	Title     string    `json:"title"`
	Kind      string    `json:"kind"`
	State     string    `json:"state"`
	ClaimedBy string    `json:"claimed_by"`
	UpdatedAt time.Time `json:"updated_at"`
}

type glanceTasks struct {
	ByState          map[string]int `json:"by_state"`
	DecisionsPending int            `json:"decisions_pending"`
	DispositionsOpen int            `json:"dispositions_open"`
	Active           []glanceTask   `json:"active"`
}

type glanceResponse struct {
	GeneratedAt  time.Time                    `json:"generated_at"`
	Hub          glanceHub                    `json:"hub"`
	Nodes        []map[string]json.RawMessage `json:"nodes"`
	Lanes        []json.RawMessage            `json:"lanes"`
	Jobs         []json.RawMessage            `json:"jobs"`
	Tasks        glanceTasks                  `json:"tasks"`
	ConsolePaths map[string]string            `json:"console_paths"`
	Truncated    bool                         `json:"truncated,omitempty"`
}

// serveAPI is deliberately reached only after ServeHTTP selected a verified
// email or service identity. Service principals have no browser cookie path.
func (h *Handler) serveAPI(w http.ResponseWriter, r *http.Request, identity cfaccess.Identity) {
	switch {
	case r.Method == http.MethodGet && r.URL.Path == "/ui/api/fleet":
		h.fleetAPI(w, r)
	case r.Method == http.MethodGet && r.URL.Path == "/ui/api/glance":
		h.glance(w, r)
	case r.Method == http.MethodGet && r.URL.Path == "/ui/api/board/projects":
		h.boardProjects(w, r)
	case r.Method == http.MethodGet && r.URL.Path == "/ui/api/board/lanes":
		h.boardLanes(w, r)
	case r.Method == http.MethodGet && r.URL.Path == "/ui/api/board/tasks":
		h.boardTasks(w, r)
	case r.Method == http.MethodGet && boardCommentsPathRE.MatchString(r.URL.Path):
		id, _ := pathTaskID(boardCommentsPathRE, r.URL.Path)
		h.boardTaskComments(w, r, id)
	case r.Method == http.MethodGet && boardAttachmentsPathRE.MatchString(r.URL.Path):
		if identity.ServiceName != "" {
			writeJSONError(w, http.StatusForbidden, "forbidden")
			return
		}
		id, _ := pathTaskID(boardAttachmentsPathRE, r.URL.Path)
		h.boardTaskAttachments(w, r, id)
	case r.Method == http.MethodGet && boardReferencedAttachmentsPathRE.MatchString(r.URL.Path):
		if identity.ServiceName != "" {
			writeJSONError(w, http.StatusForbidden, "forbidden")
			return
		}
		id, _ := pathTaskID(boardReferencedAttachmentsPathRE, r.URL.Path)
		h.boardTaskReferencedAttachments(w, r, id)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/ui/api/board/tasks/"):
		h.boardTaskDetail(w, r)
	case r.Method == http.MethodGet && r.URL.Path == "/ui/api/board/doc":
		// Documents are operator reading material: a service principal has no
		// /ui/doc access, and this JSON view must not widen that.
		if identity.ServiceName != "" {
			writeJSONError(w, http.StatusForbidden, "forbidden")
			return
		}
		h.boardDoc(w, r)
	case r.Method == http.MethodGet && r.URL.Path == "/ui/api/board/doc/download":
		// The same operator-only reading material as /ui/api/board/doc.
		if identity.ServiceName != "" {
			writeJSONError(w, http.StatusForbidden, "forbidden")
			return
		}
		h.boardDocDownload(w, r)
	case r.Method == http.MethodGet && r.URL.Path == "/ui/api/board/doc/attachments":
		if identity.ServiceName != "" {
			writeJSONError(w, http.StatusForbidden, "forbidden")
			return
		}
		h.boardDocumentAttachments(w, r)
	case r.Method == http.MethodGet && r.URL.Path == "/ui/api/dispositions":
		h.dispositionsAPI(w, r, identity)
	case r.Method == http.MethodGet && r.URL.Path == "/ui/api/deploy-pending":
		// Deploy status is assembled from deploy-record documents and task
		// events — the same operator-only reading material as /ui/api/board/doc.
		if identity.ServiceName != "" {
			writeJSONError(w, http.StatusForbidden, "forbidden")
			return
		}
		h.deployPending(w, r)
	case r.Method == http.MethodGet && r.URL.Path == "/ui/api/waits":
		h.waits(w, r, identity)
	case r.Method == http.MethodGet && r.URL.Path == "/ui/api/milestones":
		h.milestones(w, r, identity)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/ui/api/milestones/"):
		h.milestoneDetail(w, r, identity, strings.TrimPrefix(r.URL.Path, "/ui/api/milestones/"))
	case r.Method == http.MethodGet && r.URL.Path == "/ui/api/check-runs":
		h.checkRuns(w, r, identity)
	case r.Method == http.MethodGet && strings.HasPrefix(r.URL.Path, "/ui/api/check-runs/"):
		h.checkRunDetail(w, r, identity, strings.TrimPrefix(r.URL.Path, "/ui/api/check-runs/"))
	case r.Method == http.MethodGet && r.URL.Path == "/ui/api/web-builds":
		h.webBuildsList(w, r, identity)
	case r.Method == http.MethodGet && r.URL.Path == "/ui/api/search":
		h.search(w, r, identity)
	case r.Method == http.MethodGet && r.URL.Path == "/ui/api/work-status":
		h.workStatus(w, r, identity)
	case r.Method == http.MethodGet && r.URL.Path == "/ui/api/work-status/backlog":
		h.workStatusBacklog(w, r, identity)
	case r.Method == http.MethodGet && r.URL.Path == "/ui/api/fleet-status":
		h.fleetStatusAPI(w, r, identity)
	case r.Method == http.MethodPost && taskPriorityPathRE.MatchString(r.URL.Path):
		h.taskPriority(w, r, identity)
	case r.Method == http.MethodPost && taskOrderPathRE.MatchString(r.URL.Path):
		h.taskOrder(w, r, identity)
	case r.Method == http.MethodPost && taskLifecyclePathRE.MatchString(r.URL.Path):
		h.taskLifecycle(w, r, identity)
	case r.Method == http.MethodPost && r.URL.Path == "/ui/api/decision-requests/resolve":
		h.decisionResolve(w, r, identity)
	case r.Method == http.MethodGet && (r.URL.Path == "/ui/api/decisions" || strings.HasPrefix(r.URL.Path, "/ui/api/decisions/")):
		h.decisionsAPI(w, r, identity)
	case r.Method == http.MethodPost && r.URL.Path == "/ui/api/decision-requests/deny":
		h.decisionDeny(w, r, identity)
	case r.Method == http.MethodGet && r.URL.Path == "/ui/api/attention":
		h.attention(w, r, identity)
	case r.Method == http.MethodGet && r.URL.Path == inboxWritePath:
		h.inboxStates(w, r, identity)
	case r.Method == http.MethodPost && r.URL.Path == inboxWritePath:
		h.inboxState(w, r, identity)
	case r.Method == http.MethodPost && r.URL.Path == inboxUndoPath:
		h.inboxUndo(w, r, identity)
	case r.Method == http.MethodPost && batterySpawnPathRE.MatchString(r.URL.Path):
		h.batterySpawn(w, r, identity)
	default:
		if r.Method == http.MethodPost {
			h.audit(apiIdentity(identity), writeAction(r.URL.Path), "-", "-", "invalid")
		}
		w.Header().Set("Allow", http.MethodGet)
		w.WriteHeader(http.StatusMethodNotAllowed)
	}
}

func (h *Handler) glance(w http.ResponseWriter, r *http.Request) {
	counts, active, err := h.store.GlanceTasks(r.Context())
	if err != nil {
		readFailed(w, r, err)
		return
	}
	laneDecisions, err := h.store.ListOpenLaneDecisions(r.Context(), 1000)
	if err != nil {
		readFailed(w, r, err)
		return
	}
	taskDecisions, dispositionsOpen, err := h.store.CountNeedsDecision(r.Context())
	if err != nil {
		readFailed(w, r, err)
		return
	}
	byState := make(map[string]int, len(glanceStates))
	for _, state := range glanceStates {
		byState[state] = counts[state]
	}
	response := glanceResponse{
		GeneratedAt: time.Now().UTC(),
		Hub:         glanceHub{OK: true},
		Nodes:       []map[string]json.RawMessage{},
		Lanes:       []json.RawMessage{},
		Jobs:        []json.RawMessage{},
		Tasks: glanceTasks{
			ByState: byState,
			// Disposition items are a separate figure (never summed): they are
			// answered only on the operator disposition routes.
			DecisionsPending: taskDecisions + len(laneDecisions),
			DispositionsOpen: dispositionsOpen,
			Active:           glanceActiveTasks(active),
		},
		ConsolePaths: map[string]string{
			"decisions": "/ui/decisions",
			"queue":     "/ui/queue",
		},
	}

	if !h.hub.configured() {
		response.Hub = glanceHub{Error: "unconfigured"}
		h.writeGlance(w, response)
		return
	}
	nodes, status, err := h.hub.rawNodes(r.Context())
	if err != nil {
		response.Hub = glanceHub{Error: glanceHubError(status)}
		h.writeGlance(w, response)
		return
	}
	lanes, status, err := h.hub.rawLanes(r.Context())
	if err != nil {
		response.Hub = glanceHub{Error: glanceHubError(status)}
		h.writeGlance(w, response)
		return
	}
	jobs, status, err := h.hub.rawJobs(r.Context())
	if err != nil {
		response.Hub = glanceHub{Error: glanceHubError(status)}
		h.writeGlance(w, response)
		return
	}
	response.Nodes = nodes
	response.Lanes = lanes
	response.Jobs = jobs
	addActiveJobs(response.Nodes, response.Jobs)
	h.writeGlance(w, response)
}

func glanceActiveTasks(tasks []store.Task) []glanceTask {
	active := make([]glanceTask, 0, len(tasks))
	for _, task := range tasks {
		active = append(active, glanceTask{
			ID:        task.ID,
			Lane:      task.Lane,
			Title:     task.Title,
			Kind:      task.Kind,
			State:     task.State,
			ClaimedBy: task.ClaimedBy,
			UpdatedAt: task.UpdatedAt,
		})
	}
	return active
}

func addActiveJobs(nodes []map[string]json.RawMessage, jobs []json.RawMessage) {
	byMachine := make(map[string]int, len(nodes))
	for _, job := range jobs {
		var value struct {
			Machine string `json:"machine"`
		}
		if json.Unmarshal(job, &value) == nil {
			byMachine[value.Machine]++
		}
	}
	for index, node := range nodes {
		if node == nil {
			node = map[string]json.RawMessage{}
			nodes[index] = node
		}
		var machine string
		_ = json.Unmarshal(node["machine_id"], &machine)
		node["active_jobs"] = json.RawMessage(strconv.Itoa(byMachine[machine]))
	}
}

func glanceHubError(status int) string {
	if status != 0 {
		return fmt.Sprintf("status_%d", status)
	}
	return "unreachable"
}

func (h *Handler) writeGlance(w http.ResponseWriter, response glanceResponse) {
	body, err := json.Marshal(response)
	if err != nil {
		writeJSONError(w, http.StatusInternalServerError, "internal_error")
		return
	}
	for len(body) > glanceBodyLimit && len(response.Tasks.Active) > 0 {
		response.Truncated = true
		response.Tasks.Active = response.Tasks.Active[:len(response.Tasks.Active)-1]
		body, err = json.Marshal(response)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "internal_error")
			return
		}
	}
	if len(body) > glanceBodyLimit && !response.Truncated {
		response.Truncated = true
		body, err = json.Marshal(response)
		if err != nil {
			writeJSONError(w, http.StatusInternalServerError, "internal_error")
			return
		}
	}
	w.Header().Set("Content-Type", "application/json; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	_, _ = w.Write(body)
}

func (h *Handler) validHeaderCSRF(r *http.Request, email string) bool {
	cookie, err := r.Cookie(csrfCookie)
	if err != nil || cookie.Value == "" {
		return false
	}
	token := r.Header.Get("X-CSRF-Token")
	return token != "" && hmac.Equal([]byte(token), []byte(cookie.Value)) && h.validCSRFToken(token, email)
}

func apiIdentity(identity cfaccess.Identity) string {
	if identity.ServiceName != "" {
		return "service:" + identity.ServiceName
	}
	return "operator:" + identity.Email
}
