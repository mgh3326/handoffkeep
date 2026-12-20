package store

import (
	"errors"
	"strings"
	"testing"
)

// Invariant (hk 9458): the agent: creator prefix belongs to agent_send only.
// IssueTaskOrderRequest refuses an issuer that carries it before writing
// anything, and an ordinary issuer still succeeds.
func TestTaskOrderRequestReservedAgentCreator(t *testing.T) {
	s := schemaStore(t, "task_order_request_agent_prefix")
	ctx := t.Context()
	f := ordersTask(t, s, "request from order")
	orderInput := ordersInput(f, "k-agent-issuer")
	orderInput.TargetService = "duet"
	created, err := s.CreateTaskOrder(ctx, orderInput)
	if err != nil {
		t.Fatal(err)
	}
	count := func(table string) int {
		t.Helper()
		var n int
		if err := s.db().QueryRow(ctx, `SELECT COUNT(*) FROM `+table).Scan(&n); err != nil {
			t.Fatal(err)
		}
		return n
	}
	before := map[string]int{}
	for _, table := range []string{"tasks", "task_events", "notification_outbox"} {
		before[table] = count(table)
	}
	in := DotsRequestInput{Title: "Review", Body: "Review the plan"}
	_, _, err = s.IssueTaskOrderRequest(ctx, created.Order.ID, "agent:pickle", in)
	if !errors.Is(err, ErrDotsRequestInvalid) {
		t.Fatalf("err=%v, want ErrDotsRequestInvalid", err)
	}
	if reason, ok := strings.CutPrefix(err.Error(), ErrDotsRequestInvalid.Error()+": "); !ok || reason != "the agent: creator prefix is reserved for agent_send" {
		t.Fatalf("err=%q", err)
	}
	for _, table := range []string{"tasks", "task_events", "notification_outbox"} {
		if got := count(table); got != before[table] {
			t.Fatalf("refused issue changed %s: before=%d after=%d", table, before[table], got)
		}
	}
	ordinary, replayed, err := s.IssueTaskOrderRequest(ctx, created.Order.ID, "issuer", in)
	if err != nil || replayed || ordinary.CreatedBy != "issuer" || ordinary.Lane != "service-requests" {
		t.Fatalf("ordinary issuer: task=%+v replayed=%v err=%v", ordinary, replayed, err)
	}
}
