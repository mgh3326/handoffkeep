//go:build mysql

package store

import (
	"context"
	"errors"
	"fmt"
	"strconv"
	"strings"
	"testing"
	"time"

	"github.com/mgh3326/handoffkeep/internal/testdb"
)

// TestAgentRequestMySQL runs the agent_send MySQL branch: the cap query's
// JSON_UNQUOTE comparison pins utf8mb4_0900_bin (without it MySQL rejects the
// first request with error 1267), refs.requester_service is written as a JSON
// string, the cap refuses the 11th open request, and a replay returns the
// first task.
func TestAgentRequestMySQL(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, testdb.MySQLDatabase(t))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	n := strconv.FormatInt(time.Now().UnixNano(), 10)
	project, design := "agentreq-mysql-"+n, "agentreq-mysql-design-"+n
	if _, err := s.AddTaskProject(ctx, project, "tester"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetProjectDesignLane(ctx, project, design, "tester", "agent request mysql test"); err != nil {
		t.Fatal(err)
	}
	write := func(key string) MCPWrite {
		return MCPWrite{
			Tool: "agent_send", Actor: "operator:agentreq-mysql@example.com", Channel: "chatgpt",
			Author: MCPServiceDots, Service: MCPServiceDots, Key: key,
		}
	}
	keyFor := func(i int) string {
		return fmt.Sprintf("agentreq-mysql-%s-%d", n, i)
	}
	var first Task
	for i := range agentSendOpenLimit {
		key := keyFor(i)
		in := DotsRequestInput{
			Title: fmt.Sprintf("MySQL request %d", i), Body: "Body", Project: project,
			TargetService: MCPServiceDuet, IdempotencyKey: key,
		}
		task, replayed, err := s.CreateAgentRequest(ctx, MCPServiceDots, MCPServiceDots, in, write(key))
		if err != nil || replayed {
			t.Fatalf("request %d replayed=%v task=%+v err=%v", i, replayed, task, err)
		}
		if i == 0 {
			first = task
		}
	}
	if first.ParentLane != design || first.Lane != "service-requests" || first.Refs.RequesterService != MCPServiceDots {
		t.Fatalf("first task = %+v", first)
	}
	replayIn := DotsRequestInput{
		Title: "MySQL request 0", Body: "Body", Project: project,
		TargetService: MCPServiceDuet, IdempotencyKey: keyFor(0),
	}
	replay, replayed, err := s.CreateAgentRequest(ctx, MCPServiceDots, MCPServiceDots, replayIn, write(keyFor(0)))
	if err != nil || !replayed || replay.ID != first.ID || replay.Refs.RequesterService != MCPServiceDots || replay.ParentLane != design {
		t.Fatalf("replay replayed=%v task=%+v want id %d err=%v", replayed, replay, first.ID, err)
	}
	eleventh := DotsRequestInput{
		Title: "MySQL request 11", Body: "Body", Project: project,
		TargetService: MCPServiceDuet, IdempotencyKey: keyFor(10),
	}
	_, _, err = s.CreateAgentRequest(ctx, MCPServiceDots, MCPServiceDots, eleventh, write(keyFor(10)))
	if !errors.Is(err, ErrDotsRequestInvalid) || !strings.HasPrefix(err.Error(), ErrDotsRequestInvalid.Error()+": agent_send_limit:") {
		t.Fatalf("eleventh request err=%v, want agent_send_limit", err)
	}
}
