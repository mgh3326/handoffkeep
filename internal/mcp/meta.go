package mcp

import (
	"context"
	"strings"
	"time"

	"github.com/mgh3326/handoffkeep/internal/store"
	gmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

// registerMetaTools adds the read-only project and state-machine tools.
func registerMetaTools(s *gmcp.Server, o operatorTools) {
	gmcp.AddTool(s, &gmcp.Tool{
		Name:        "fleet_capacity",
		Description: "현재 quota 관측, host-account presence, 최근 placement 시도를 보여줍니다. accounts는 account_key별 pool과 window 사용률, 리셋 시각, 관측 나이를 담습니다. 관측 나이는 confirmed_at을 우선 사용하고, 없으면 measured_at을 사용합니다. 수동 quota에는 저장된 만료 시각과 만료 여부도 포함합니다. Devin free window에는 available, exhausted, unknown 상태가 표시됩니다. presence는 host별 관측된 각 account_key와 해당 계정의 마지막 관측 나이를 담습니다. placements는 job, host, since 필터를 지원하며 기본 20건, 최대 100건을 최신순으로 반환합니다. 각 시도에는 job_id, 결정 시각, 결과와 사유, 선택된 host/profile/model, 후보 host별 결과와 사유가 포함됩니다. 결과는 저장된 증거이며 어떤 변경이나 spawn도 지시하지 않습니다. hk에는 panewire quota의 stale 판정 기준이 없어 age_seconds에 stale 판정을 붙이지 않으며, 수동 quota의 expired 표시는 저장된 명시적 만료 시각으로 판단합니다. 기록이 없으면 placement_note에 no placement records라고 표시합니다.",
		Annotations: readOnlyAnnotations(),
	}, o.fleetCapacity)
	gmcp.AddTool(s, &gmcp.Tool{
		Name:        "projects_list",
		Description: "List every hk task project with its design-session owner (design_lane and effective_owner), status, start and target dates, open task counts by state, and health: in_progress, waiting, blocked, done and overdue counts, open assignees, and the top blocked tasks (with blocker ids) and overdue tasks. as_of is the server time the counts were read at. Read-only.",
		Annotations: readOnlyAnnotations(),
	}, o.projectsList)
	gmcp.AddTool(s, &gmcp.Tool{
		Name:        "check_runs_list",
		Description: "프로젝트의 점검 실행을 번호 내림차순으로 조회합니다. number를 지정하면 한 건만 반환합니다. 지표 변화와 연결된 작업의 현재 제목 및 상태를 포함합니다.",
		Annotations: readOnlyAnnotations(),
	}, o.checkRunsList)
	gmcp.AddTool(s, &gmcp.Tool{
		Name:        "milestones_list",
		Description: "List the milestones of one project, or of every project when project is empty, each with its task counts: open (every state that is not settled, icebox included), blocked (the open tasks with an open blocker), merged and dropped. Each task is in exactly one of open, merged and dropped. Ordered by project, then unfinished before finished, then sort_order and id. Read-only.",
		Annotations: readOnlyAnnotations(),
	}, o.milestonesList)
	gmcp.AddTool(s, &gmcp.Tool{
		Name:        "task_states",
		Description: "Describe the hk task state machine: every state with its category, terminal and claimable flags, allowed manual transitions, and the closure requirement for settled states. The values are derived from the tables the store enforces.",
		Annotations: readOnlyAnnotations(),
	}, o.taskStates)
	gmcp.AddTool(s, &gmcp.Tool{
		Name:        "agent_assignments",
		Description: "Show what every agent holds: services lists each MCP service's open requests oldest first (id, title, state, project, created_at, started and started_at as dots_inbox computes them) in the fixed order dots, duet, muse, pickle, gemini, and claimed groups open (non-settled) tasks with a non-empty claimed_by by claimed_by (id, title, lane, project, state, job_id, updated_at), groups ordered by claimed_by and tasks by updated_at then id. Each group carries count and truncated for its bounded list. agent narrows services when it names a service, or narrows claimed to that claimed_by value otherwise. limit caps entries per group (default 20, max 50); as_of is the server time of the read. Read-only.",
		Annotations: readOnlyAnnotations(),
	}, o.agentAssignments)
}

func (o operatorTools) projectsList(ctx context.Context, _ *gmcp.CallToolRequest, _ struct{}) (*gmcp.CallToolResult, any, error) {
	asOf := time.Now().UTC()
	projects, err := o.service.Store.ListProjectOverviews(ctx, asOf)
	if err != nil {
		return nil, nil, err
	}
	return jsonResult(map[string]any{"as_of": asOf, "projects": projects})
}

type milestonesListInput struct {
	Project string `json:"project,omitempty" jsonschema:"Optional. Restrict to milestones of this project; empty means every project. Example: handoffkeep."`
}

func (o operatorTools) milestonesList(ctx context.Context, _ *gmcp.CallToolRequest, in milestonesListInput) (*gmcp.CallToolResult, any, error) {
	milestones, err := o.service.Store.ListMilestones(ctx, strings.TrimSpace(in.Project))
	if err != nil {
		return nil, nil, err
	}
	return jsonResult(map[string]any{"milestones": milestones})
}

func (o operatorTools) taskStates(_ context.Context, _ *gmcp.CallToolRequest, _ struct{}) (*gmcp.CallToolResult, any, error) {
	return jsonResult(map[string]any{
		"states":                 store.TaskStateMachine(),
		"categories":             store.TaskCategories(),
		"accepted_state_names":   store.AcceptedStateNames(),
		"awaiting_decision_flag": store.AwaitingDecisionKey,
	})
}
