package mcp

import (
	"context"
	"time"

	"github.com/mgh3326/handoffkeep/internal/store"
	gmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

const (
	agentAssignmentsDefaultLimit = 20
	agentAssignmentsMaxLimit     = 50
)

// agentAssignmentsInput is the optional filter and per-group limit of
// agent_assignments.
type agentAssignmentsInput struct {
	Agent string `json:"agent,omitempty" jsonschema:"optional service name (dots, duet, muse, pickle, gemini) to narrow services, or a claimed_by value to narrow claimed"`
	Limit int    `json:"limit,omitempty" jsonschema:"maximum entries per group, default 20, max 50"`
}

// agentServiceRequest is one open service request in a services group. started
// and started_at are what dots_inbox reports: started once claimed_by is set,
// and the active run token's issued_at when one exists.
type agentServiceRequest struct {
	ID        int64      `json:"id"`
	Title     string     `json:"title"`
	State     string     `json:"state"`
	Project   *string    `json:"project"`
	CreatedAt time.Time  `json:"created_at"`
	Started   bool       `json:"started"`
	StartedAt *time.Time `json:"started_at"`
}

// agentServiceGroup is one service's open requests oldest first, bounded by
// limit, with the total open count and whether the request list was cut.
type agentServiceGroup struct {
	Service   string                `json:"service"`
	Count     int                   `json:"count"`
	Truncated bool                  `json:"truncated"`
	Requests  []agentServiceRequest `json:"requests"`
}

// agentAssignments returns what each agent holds right now: every MCP
// service's open requests and every claimed_by's open tasks, each bounded per
// group. agent narrows services when it names a service, and narrows claimed to
// one claimed_by value otherwise.
func (o operatorTools) agentAssignments(ctx context.Context, _ *gmcp.CallToolRequest, in agentAssignmentsInput) (*gmcp.CallToolResult, any, error) {
	asOf := time.Now().UTC()
	limit := clampLimit(in.Limit, agentAssignmentsDefaultLimit, agentAssignmentsMaxLimit)

	isService := store.ValidMCPService(in.Agent)
	services := store.MCPServices()
	if isService {
		services = []string{in.Agent}
	}
	serviceGroups := make([]agentServiceGroup, 0, len(services))
	for _, service := range services {
		tasks, err := o.service.Store.DotsInbox(ctx, service, 0, limit+1)
		if err != nil {
			return nil, nil, err
		}
		truncated := len(tasks) > limit
		if truncated {
			tasks = tasks[:limit]
		}
		count, err := o.service.Store.DotsInboxCount(ctx, service)
		if err != nil {
			return nil, nil, err
		}
		requests := make([]agentServiceRequest, 0, len(tasks))
		for _, task := range tasks {
			startedAt, err := o.service.Store.DotsRunIssuedAt(ctx, task.ID)
			if err != nil {
				return nil, nil, err
			}
			requests = append(requests, agentServiceRequest{
				ID:        task.ID,
				Title:     task.Title,
				State:     task.State,
				Project:   task.Project,
				CreatedAt: task.CreatedAt,
				Started:   task.ClaimedBy != "",
				StartedAt: startedAt,
			})
		}
		serviceGroups = append(serviceGroups, agentServiceGroup{
			Service:   service,
			Count:     count,
			Truncated: truncated,
			Requests:  requests,
		})
	}

	filter := ""
	if !isService && in.Agent != "" {
		filter = in.Agent
	}
	claimed, err := o.service.Store.ClaimedOpenTasks(ctx, filter, limit)
	if err != nil {
		return nil, nil, err
	}
	return jsonResult(map[string]any{
		"as_of":    asOf,
		"services": serviceGroups,
		"claimed":  claimed,
	})
}
