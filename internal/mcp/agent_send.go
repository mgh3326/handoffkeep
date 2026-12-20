package mcp

import (
	"context"
	"errors"
	"strings"

	"github.com/mgh3326/handoffkeep/internal/store"
	gmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

const toolAgentSend = "agent_send"

const agentSendDescription = "Send a request from the calling verified service to another service (dots, duet, muse, pickle, gemini). The sending service is recorded as the requester in tasks.created_by as agent:<service>, and the project's owner lane (its design lane, else operator-desk) becomes the requester lane; the target service starts the request itself through its inbox. The owner lane hears QUESTION, RESULT and BLOCKED notices and answers questions. Returns the task id, target and requester service and lane, and replayed; read the outcome with task_get or task_comments on the returned task id. Refusals: service_required when the caller has no verified service; agent_send_self when the target is the calling service; agent_send_unknown_project when project is not a known project; agent_send_limit when the sending service already holds 10 open requests; agent_send_hop_limit when the calling service holds a started open request another agent sent it; agent_send_rate_limit when the sending service already sent 20 requests in the last 24 hours. " + agentRequestAuthorityNote + " A refused or replayed call writes nothing."

type agentSendInput struct {
	TargetService  string   `json:"target_service" jsonschema:"Required. Registered MCP service to address (dots, duet, muse, pickle or gemini), different from the calling verified service. Example: duet."`
	Project        string   `json:"project" jsonschema:"Required. Existing hk project name; its design lane (or operator-desk when it has none) becomes the request's requester lane. Example: handoffkeep."`
	Title          string   `json:"title" jsonschema:"Required. Request title, one non-empty line; secret-like text is refused. Example: Review the MCP tool surface."`
	Body           string   `json:"body" jsonschema:"Required. Request body stored as the request's body document; nonblank valid text, secret-like text is refused. Example: Please review the tool descriptions and report gaps."`
	IdempotencyKey string   `json:"idempotency_key" jsonschema:"Required. Client-chosen idempotency key of at most 128 bytes with no NUL byte; the same key with the same input returns the first task with replayed true, changed input is refused. Example: send-1."`
	Docs           []string `json:"docs,omitempty" jsonschema:"Optional. Up to 20 hk document keys the request cites; each must name a stored document. Example: design/2026-11-07/youtrack-first-operator-ui."`
}

func (o operatorTools) agentSend(ctx context.Context, _ *gmcp.CallToolRequest, in agentSendInput) (*gmcp.CallToolResult, any, error) {
	if o.principal.Service == "" {
		return nil, nil, store.ErrServiceRequired
	}
	key := strings.TrimSpace(in.IdempotencyKey)
	if key == "" {
		return nil, nil, errors.New("idempotency_key is required")
	}
	write, err := o.write(toolAgentSend, key)
	if err != nil {
		return nil, nil, err
	}
	task, replayed, err := o.service.Store.CreateAgentRequest(ctx, o.principal.Service, store.DotsRequestInput{
		Title: in.Title, Body: in.Body, Project: in.Project, IdempotencyKey: write.Key,
		TargetService: in.TargetService, DocKeys: in.Docs,
	}, write)
	if err != nil {
		return nil, nil, err
	}
	target := in.TargetService
	if task.TargetService != nil {
		target = *task.TargetService
	}
	return jsonResult(map[string]any{
		"task_id":           task.ID,
		"target_service":    target,
		"requester_service": store.AgentSendService(task.CreatedBy),
		"requester_lane":    task.ParentLane,
		"lane":              task.Lane,
		"replayed":          replayed,
	})
}
