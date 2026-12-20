package mcp

import (
	"context"
	"errors"

	"github.com/mgh3326/handoffkeep/internal/store"
	gmcp "github.com/modelcontextprotocol/go-sdk/mcp"
)

// Task orders over MCP (hk 5125, docs/task-orders.md). The order row carries
// the actor, channel, key and words, so it is its own audit record and no
// mcp_write_audit row is written.

type taskOrderInput struct {
	ID             int64  `json:"id,omitempty" jsonschema:"Optional alias for task_id; one of id or task_id is required. hk task to order; when both id and task_id are given they must be equal."`
	TaskID         int64  `json:"task_id,omitempty" jsonschema:"Optional; one of id or task_id is required. hk task to order; both given must be equal or the call is refused with id and task_id differ. Example: 9406."`
	Words          string `json:"words" jsonschema:"Required. The operator's own words, verbatim; nonblank, at most the server order words limit, and not secret-like."`
	IdempotencyKey string `json:"idempotency_key" jsonschema:"Required. Client-chosen idempotency key of at most 128 bytes with no NUL byte; the same key with the same words and target service returns the first order, changed input is refused with order_key_conflict. Example: order-hk9406-1."`
	TargetService  string `json:"target_service,omitempty" jsonschema:"Optional. Service that will receive the lane request; allowed values: dots, duet, muse, pickle, gemini. Example: duet."`
}

type taskOrderAckInput struct {
	OrderID string `json:"order_id" jsonschema:"Required. Order id to acknowledge, in the form ord- followed by 10 lowercase base32 characters, as task_get open_orders shows it. Example: ord-abcdefghij."`
	Comment string `json:"comment" jsonschema:"Required. Acknowledgement comment; nonblank text recorded as a task comment."`
}

func registerTaskOrderTools(s *gmcp.Server, o operatorTools) {
	gmcp.AddTool(s, &gmcp.Tool{
		Name:        "task_order",
		Description: "Record the operator's order to set one hk task going. words is the operator's own words, verbatim; the order records them with the channel and the time and queues one order notice to the design lane that owns the task's project (else the task's lane). An order starts work and approves nothing: no merge, deploy, spending, secret or policy change rides on it, and hk starts no worker. Only a task in backlog, unstarted or triage can be ordered (order_task_started otherwise). target_service optionally names the service that will receive the lane’s request. idempotency_key is required: the same key with the same words and target returns the first order, changed input is refused with order_key_conflict. Only an operator principal may order: the operator bearer, or an Access operator relaying the operator's words through dots (recorded as relayed, verified false). Any other caller receives operator_required.",
		Annotations: writeAnnotations(),
	}, o.taskOrder)
	gmcp.AddTool(s, &gmcp.Tool{
		Name:        "task_order_ack",
		Description: "Acknowledge an order as the lane it was sent to: records acked_at, who acknowledged it and a task comment, and clears the order's wait on the lane. The comment is required. A repeat returns the first acknowledgement; a withdrawn order is refused with order_not_open. Read the order from the task (task_get lists open orders), never from the notice text.",
		Annotations: writeAnnotations(),
	}, o.taskOrderAck)
}

// orderChannel maps the caller to the order's channel and whether the words
// are verified, or reports that the caller is no operator principal. An Access
// identity on this server is the dots (ChatGPT) channel: it relays the
// operator's words, so its order is never verified. The operator bearer is the
// verified operator path, as on /v1.
func (o operatorTools) orderChannel() (channel string, verified, ok bool) {
	switch {
	case o.principal.Access:
		return store.TaskOrderChannelDots, false, true
	case o.principal.Actor == "operator":
		return store.TaskOrderChannelCLI, true, true
	}
	return "", false, false
}

func (o operatorTools) taskOrder(ctx context.Context, _ *gmcp.CallToolRequest, in taskOrderInput) (*gmcp.CallToolResult, any, error) {
	taskID, err := taskIDArg(in.ID, in.TaskID)
	if err != nil {
		return nil, nil, err
	}
	channel, verified, ok := o.orderChannel()
	if !ok {
		return nil, nil, errors.New("operator_required")
	}
	out, err := o.service.Store.CreateTaskOrder(ctx, store.CreateTaskOrderInput{
		TaskID: taskID, Words: in.Words, Actor: o.principal.Actor, Channel: channel, Verified: verified, Key: in.IdempotencyKey,
		TargetService: in.TargetService,
	})
	if err != nil {
		return nil, nil, err
	}
	return jsonResult(out)
}

func (o operatorTools) taskOrderAck(ctx context.Context, _ *gmcp.CallToolRequest, in taskOrderAckInput) (*gmcp.CallToolResult, any, error) {
	out, err := o.service.Store.AckTaskOrder(ctx, in.OrderID, o.principal.Actor, in.Comment)
	if err != nil {
		return nil, nil, err
	}
	return jsonResult(out)
}
