package mcp

import (
	"encoding/json"
	"fmt"
	"sort"
	"strings"
	"sync/atomic"
	"testing"
	"time"

	"github.com/mgh3326/handoffkeep/internal/api"
	"github.com/mgh3326/handoffkeep/internal/store"
	gmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

var agentAssignmentsSeq atomic.Int64

func agentAssignmentsUnique(prefix string) string {
	return fmt.Sprintf("hk9408-%s-%d-%d", prefix, time.Now().UnixNano(), agentAssignmentsSeq.Add(1))
}

type agentAssignmentsServiceRequestOut struct {
	ID        int64      `json:"id"`
	Title     string     `json:"title"`
	State     string     `json:"state"`
	Project   *string    `json:"project"`
	CreatedAt time.Time  `json:"created_at"`
	Started   bool       `json:"started"`
	StartedAt *time.Time `json:"started_at"`
}

type agentAssignmentsServiceGroupOut struct {
	Service   string                              `json:"service"`
	Count     int                                 `json:"count"`
	Truncated bool                                `json:"truncated"`
	Requests  []agentAssignmentsServiceRequestOut `json:"requests"`
}

type agentAssignmentsClaimedTaskOut struct {
	ID        int64     `json:"id"`
	Title     string    `json:"title"`
	Lane      string    `json:"lane"`
	Project   *string   `json:"project"`
	State     string    `json:"state"`
	JobID     string    `json:"job_id"`
	UpdatedAt time.Time `json:"updated_at"`
}

type agentAssignmentsClaimedGroupOut struct {
	ClaimedBy string                           `json:"claimed_by"`
	Count     int                              `json:"count"`
	Truncated bool                             `json:"truncated"`
	Tasks     []agentAssignmentsClaimedTaskOut `json:"tasks"`
}

type agentAssignmentsOut struct {
	AsOf     time.Time                         `json:"as_of"`
	Services []agentAssignmentsServiceGroupOut `json:"services"`
	Claimed  []agentAssignmentsClaimedGroupOut `json:"claimed"`
}

func TestAgentAssignmentsGroupsAndFilters(t *testing.T) {
	st, _ := newMetaStore(t)
	ctx := t.Context()
	project := agentAssignmentsUnique("project")
	if _, err := st.AddTaskProject(ctx, project, "tester"); err != nil {
		t.Fatal(err)
	}
	lane := agentAssignmentsUnique("lane")

	dotsReq, err := st.CreateDotsRequest(ctx, "requester", store.DotsRequestInput{Title: agentAssignmentsUnique("dots request"), Body: "Investigate"})
	if err != nil {
		t.Fatal(err)
	}
	duetReq, err := st.CreateDotsRequest(ctx, "requester", store.DotsRequestInput{Title: agentAssignmentsUnique("duet request"), Body: "Investigate", TargetService: store.MCPServiceDuet})
	if err != nil {
		t.Fatal(err)
	}
	if _, err := st.ReplyDots(ctx, "operator:test@example.com", "chatgpt", store.MCPServiceDuet, store.DotsReplyInput{
		TaskID: duetReq.ID, Kind: "START", Body: "Starting the request", IdempotencyKey: agentAssignmentsUnique("start"), ExpectedUpdatedAt: &duetReq.UpdatedAt,
	}); err != nil {
		t.Fatal(err)
	}
	duetStartedAt, err := st.DotsRunIssuedAt(ctx, duetReq.ID)
	if err != nil || duetStartedAt == nil {
		t.Fatalf("duet started_at=%v err=%v", duetStartedAt, err)
	}

	claimA := agentAssignmentsUnique("claim-a")
	claimB := agentAssignmentsUnique("claim-b")
	makeClaimed := func(claimer, job string) store.Task {
		t.Helper()
		task, err := st.CreateTask(ctx, store.Task{Lane: lane, Title: agentAssignmentsUnique("claimed task"), Kind: "implement", CreatedBy: "tester", Project: &project})
		if err != nil {
			t.Fatal(err)
		}
		task, err = st.ClaimTask(ctx, task.ID, claimer, job, "")
		if err != nil {
			t.Fatal(err)
		}
		return task
	}
	taskA := makeClaimed(claimA, agentAssignmentsUnique("job-a"))
	taskB := makeClaimed(claimB, agentAssignmentsUnique("job-b"))
	taskC := makeClaimed(claimA, agentAssignmentsUnique("job-c"))
	_ = taskC

	session := newMetaSession(t, st)
	before := time.Now().UTC()
	out := callTool[agentAssignmentsOut](t, session, "agent_assignments", map[string]any{})
	after := time.Now().UTC()
	if out.AsOf.Before(before) || out.AsOf.After(after) {
		t.Fatalf("as_of=%v outside [%v,%v]", out.AsOf, before, after)
	}
	wantServices := store.MCPServices()
	if len(out.Services) != len(wantServices) {
		t.Fatalf("services=%+v want %v", out.Services, wantServices)
	}
	byService := map[string]agentAssignmentsServiceGroupOut{}
	for i, g := range out.Services {
		if g.Service != wantServices[i] {
			t.Fatalf("service order index %d=%q want %q", i, g.Service, wantServices[i])
		}
		byService[g.Service] = g
	}
	dotsGroup := byService[store.MCPServiceDots]
	if dotsGroup.Count != 1 || dotsGroup.Truncated || len(dotsGroup.Requests) != 1 {
		t.Fatalf("dots group=%+v", dotsGroup)
	}
	dotsItem := dotsGroup.Requests[0]
	if dotsItem.ID != dotsReq.ID || dotsItem.Title != dotsReq.Title || dotsItem.State != dotsReq.State ||
		dotsItem.Project != nil || !dotsItem.CreatedAt.Equal(dotsReq.CreatedAt) ||
		dotsItem.Started || dotsItem.StartedAt != nil {
		t.Fatalf("dots request=%+v want id=%d title=%q state=%q created=%v", dotsItem, dotsReq.ID, dotsReq.Title, dotsReq.State, dotsReq.CreatedAt)
	}
	duetGroup := byService[store.MCPServiceDuet]
	if duetGroup.Count != 1 || duetGroup.Truncated || len(duetGroup.Requests) != 1 {
		t.Fatalf("duet group=%+v", duetGroup)
	}
	duetItem := duetGroup.Requests[0]
	if duetItem.ID != duetReq.ID || !duetItem.Started || duetItem.StartedAt == nil || !duetItem.StartedAt.Equal(*duetStartedAt) {
		t.Fatalf("duet request=%+v want id=%d started_at=%v", duetItem, duetReq.ID, duetStartedAt)
	}
	for _, service := range []string{store.MCPServiceMuse, store.MCPServicePickle, store.MCPServiceGemini} {
		g := byService[service]
		if g.Count != 0 || g.Truncated || len(g.Requests) != 0 {
			t.Fatalf("%s group=%+v", service, g)
		}
	}

	claimedBy := map[string]agentAssignmentsClaimedGroupOut{}
	claimedOrder := []string{}
	for _, g := range out.Claimed {
		claimedBy[g.ClaimedBy] = g
		claimedOrder = append(claimedOrder, g.ClaimedBy)
	}
	wantClaimedOrder := []string{claimA, claimB, store.MCPServiceDuet}
	sort.Strings(wantClaimedOrder)
	if len(claimedBy) != len(wantClaimedOrder) {
		t.Fatalf("claimed groups=%+v want %v", out.Claimed, wantClaimedOrder)
	}
	for i, name := range wantClaimedOrder {
		if claimedOrder[i] != name {
			t.Fatalf("claimed order=%v want %v", claimedOrder, wantClaimedOrder)
		}
	}
	// The started duet request is itself a claimed task: ReplyDots START sets
	// claimed_by to the service.
	duetClaimed := claimedBy[store.MCPServiceDuet]
	if duetClaimed.Count != 1 || duetClaimed.Truncated || len(duetClaimed.Tasks) != 1 || duetClaimed.Tasks[0].ID != duetReq.ID || duetClaimed.Tasks[0].JobID != "" {
		t.Fatalf("claimed service group=%+v", duetClaimed)
	}
	gA := claimedBy[claimA]
	if gA.Count != 2 || gA.Truncated || len(gA.Tasks) != 2 {
		t.Fatalf("claimer A group=%+v", gA)
	}
	first := gA.Tasks[0]
	if first.ID != taskA.ID || first.Title != taskA.Title || first.Lane != lane || first.Project == nil || *first.Project != project ||
		first.State != taskA.State || first.JobID != taskA.Refs.JobID || !first.UpdatedAt.Equal(taskA.UpdatedAt) {
		t.Fatalf("claimer A task=%+v want %+v", first, taskA)
	}
	gB := claimedBy[claimB]
	if gB.Count != 1 || gB.Truncated || len(gB.Tasks) != 1 || gB.Tasks[0].ID != taskB.ID || gB.Tasks[0].JobID != taskB.Refs.JobID {
		t.Fatalf("claimer B group=%+v", gB)
	}

	byServiceOnly := callTool[agentAssignmentsOut](t, session, "agent_assignments", map[string]any{"agent": store.MCPServiceDuet})
	if len(byServiceOnly.Services) != 1 || byServiceOnly.Services[0].Service != store.MCPServiceDuet {
		t.Fatalf("agent=duet services=%+v", byServiceOnly.Services)
	}
	if len(byServiceOnly.Claimed) != len(wantClaimedOrder) {
		t.Fatalf("agent=duet claimed=%+v", byServiceOnly.Claimed)
	}

	byClaimerOnly := callTool[agentAssignmentsOut](t, session, "agent_assignments", map[string]any{"agent": claimA})
	if len(byClaimerOnly.Services) != len(wantServices) {
		t.Fatalf("agent=claimer services=%+v", byClaimerOnly.Services)
	}
	if len(byClaimerOnly.Claimed) != 1 || byClaimerOnly.Claimed[0].ClaimedBy != claimA || byClaimerOnly.Claimed[0].Count != 2 {
		t.Fatalf("agent=claimer claimed=%+v", byClaimerOnly.Claimed)
	}
}

func TestAgentAssignmentsLimitTruncates(t *testing.T) {
	st, _ := newMetaStore(t)
	ctx := t.Context()
	project := agentAssignmentsUnique("project")
	if _, err := st.AddTaskProject(ctx, project, "tester"); err != nil {
		t.Fatal(err)
	}
	for range 3 {
		if _, err := st.CreateDotsRequest(ctx, "requester", store.DotsRequestInput{Title: agentAssignmentsUnique("dots request"), Body: "Investigate"}); err != nil {
			t.Fatal(err)
		}
	}
	claimer := agentAssignmentsUnique("claim-limit")
	lane := agentAssignmentsUnique("lane")
	claimedIDs := []int64{}
	for range 3 {
		task, err := st.CreateTask(ctx, store.Task{Lane: lane, Title: agentAssignmentsUnique("claimed task"), Kind: "implement", CreatedBy: "tester", Project: &project})
		if err != nil {
			t.Fatal(err)
		}
		task, err = st.ClaimTask(ctx, task.ID, claimer, agentAssignmentsUnique("job"), "")
		if err != nil {
			t.Fatal(err)
		}
		claimedIDs = append(claimedIDs, task.ID)
	}
	session := newMetaSession(t, st)
	out := callTool[agentAssignmentsOut](t, session, "agent_assignments", map[string]any{"limit": 2})
	var dots *agentAssignmentsServiceGroupOut
	for i := range out.Services {
		if out.Services[i].Service == store.MCPServiceDots {
			dots = &out.Services[i]
		}
	}
	if dots == nil || dots.Count != 3 || !dots.Truncated || len(dots.Requests) != 2 {
		t.Fatalf("dots group=%+v", dots)
	}
	if len(out.Claimed) != 1 || out.Claimed[0].ClaimedBy != claimer ||
		out.Claimed[0].Count != 3 || !out.Claimed[0].Truncated || len(out.Claimed[0].Tasks) != 2 {
		t.Fatalf("claimed=%+v", out.Claimed)
	}
	if out.Claimed[0].Tasks[0].ID != claimedIDs[0] || out.Claimed[0].Tasks[1].ID != claimedIDs[1] {
		t.Fatalf("claimed tasks=%+v want first two ids %v", out.Claimed[0].Tasks, claimedIDs)
	}
}

func TestAgentAssignmentsUnknownAgentReturnsEmptyGroups(t *testing.T) {
	st, _ := newMetaStore(t)
	session := newMetaSession(t, st)
	out := callTool[agentAssignmentsOut](t, session, "agent_assignments", map[string]any{"agent": agentAssignmentsUnique("unknown-agent")})
	if len(out.Claimed) != 0 {
		t.Fatalf("claimed=%+v", out.Claimed)
	}
	wantServices := store.MCPServices()
	if len(out.Services) != len(wantServices) {
		t.Fatalf("services=%+v want %v", out.Services, wantServices)
	}
	for i, g := range out.Services {
		if g.Service != wantServices[i] || g.Count != 0 || g.Truncated || len(g.Requests) != 0 {
			t.Fatalf("service group=%+v want %q empty", g, wantServices[i])
		}
	}
}

func TestAgentAssignmentsToolListedReadOnlyWithInputDescriptions(t *testing.T) {
	s := newServer(&spyBackend{}, "agent-assignments-test", true)
	registerOperatorTools(s, api.Service{Store: &store.Store{}}, principal{})
	a, b := gmcp.NewInMemoryTransports()
	ss, err := s.Connect(t.Context(), a, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer ss.Close()
	cs, err := gmcp.NewClient(&gmcp.Implementation{Name: "test", Version: "v0"}, nil).Connect(t.Context(), b, nil)
	if err != nil {
		t.Fatal(err)
	}
	defer cs.Close()
	tools, err := cs.ListTools(t.Context(), nil)
	if err != nil {
		t.Fatal(err)
	}
	var tool *gmcp.Tool
	for _, candidate := range tools.Tools {
		if candidate.Name == "agent_assignments" {
			tool = candidate
			break
		}
	}
	if tool == nil {
		t.Fatal("agent_assignments is not listed")
	}
	if tool.Annotations == nil || !tool.Annotations.ReadOnlyHint {
		t.Fatalf("annotations=%+v", tool.Annotations)
	}
	raw, err := json.Marshal(tool.InputSchema)
	if err != nil {
		t.Fatal(err)
	}
	var schema map[string]any
	if err := json.Unmarshal(raw, &schema); err != nil {
		t.Fatalf("input schema=%s err=%v", raw, err)
	}
	props, ok := schema["properties"].(map[string]any)
	if !ok {
		t.Fatalf("input schema properties missing: %s", raw)
	}
	for _, key := range []string{"agent", "limit"} {
		prop, ok := props[key].(map[string]any)
		if !ok {
			t.Fatalf("input property %q missing: %s", key, raw)
		}
		desc, _ := prop["description"].(string)
		if strings.TrimSpace(desc) == "" {
			t.Fatalf("input property %q description empty: %s", key, raw)
		}
	}
}
