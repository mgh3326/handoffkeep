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

// TestAgentRequestMySQL runs the agent_send MySQL branch: the cap query
// compares created_by with the agent:<service> value, the 11th open request
// is refused, and a replay returns the first task with the same creator.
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
		task, replayed, err := s.CreateAgentRequest(ctx, MCPServiceDots, in, write(key))
		if err != nil || replayed {
			t.Fatalf("request %d replayed=%v task=%+v err=%v", i, replayed, task, err)
		}
		if i == 0 {
			first = task
		}
	}
	if first.ParentLane != design || first.Lane != "service-requests" || first.CreatedBy != "agent:dots" || AgentSendService(first.CreatedBy) != MCPServiceDots {
		t.Fatalf("first task = %+v", first)
	}
	replayIn := DotsRequestInput{
		Title: "MySQL request 0", Body: "Body", Project: project,
		TargetService: MCPServiceDuet, IdempotencyKey: keyFor(0),
	}
	replay, replayed, err := s.CreateAgentRequest(ctx, MCPServiceDots, replayIn, write(keyFor(0)))
	if err != nil || !replayed || replay.ID != first.ID || replay.CreatedBy != "agent:dots" || AgentSendService(replay.CreatedBy) != MCPServiceDots || replay.ParentLane != design {
		t.Fatalf("replay replayed=%v task=%+v want id %d err=%v", replayed, replay, first.ID, err)
	}
	eleventh := DotsRequestInput{
		Title: "MySQL request 11", Body: "Body", Project: project,
		TargetService: MCPServiceDuet, IdempotencyKey: keyFor(10),
	}
	_, _, err = s.CreateAgentRequest(ctx, MCPServiceDots, eleventh, write(keyFor(10)))
	if !errors.Is(err, ErrDotsRequestInvalid) || !strings.HasPrefix(err.Error(), ErrDotsRequestInvalid.Error()+": agent_send_limit:") {
		t.Fatalf("eleventh request err=%v, want agent_send_limit", err)
	}
}

// TestAgentRequestGuardrailsMySQL runs the second-hop and rolling rate-limit
// branches against MySQL, including the Go-time comparison and a send after
// the window.
func TestAgentRequestGuardrailsMySQL(t *testing.T) {
	ctx := context.Background()
	s, err := Open(ctx, testdb.MySQLDatabase(t))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	n := strconv.FormatInt(time.Now().UnixNano(), 10)
	project, design := "agentreq-guard-mysql-"+n, "agentreq-guard-mysql-design-"+n
	if _, err := s.AddTaskProject(ctx, project, "tester"); err != nil {
		t.Fatal(err)
	}
	if _, err := s.SetProjectDesignLane(ctx, project, design, "tester", "agent request guardrails mysql test"); err != nil {
		t.Fatal(err)
	}
	write := func(service, key string) MCPWrite {
		return MCPWrite{
			Tool: "agent_send", Actor: "operator:agentreq-mysql-guard@example.com", Channel: "chatgpt",
			Author: service, Service: service, Key: key,
		}
	}

	incomingIn := agentRequestInput(project, "MySQL hop incoming", "mysql-guard-hop-in-"+n)
	incoming, replayed, err := s.CreateAgentRequest(ctx, MCPServiceDots, incomingIn, write(MCPServiceDots, incomingIn.IdempotencyKey))
	if err != nil || replayed {
		t.Fatalf("incoming replayed=%v err=%v", replayed, err)
	}
	agentRequestStart(t, s, MCPServiceDuet, incoming.ID, "mysql-guard-hop-start-"+n)
	duetIn := agentRequestInput(project, "MySQL duet blocked", "mysql-guard-hop-duet-"+n)
	duetIn.TargetService = MCPServiceDots
	_, _, err = s.CreateAgentRequest(ctx, MCPServiceDuet, duetIn, write(MCPServiceDuet, duetIn.IdempotencyKey))
	if !errors.Is(err, ErrDotsRequestInvalid) || !strings.HasPrefix(err.Error(), ErrDotsRequestInvalid.Error()+": agent_send_hop_limit:") {
		t.Fatalf("hop refusal err=%v, want agent_send_hop_limit", err)
	}
	if _, err := s.TransitionTask(ctx, incoming.ID, StateDropped, "tester", "settled for mysql hop test", nil, ""); err != nil {
		t.Fatal(err)
	}
	afterIn := agentRequestInput(project, "MySQL duet after settle", "mysql-guard-hop-after-"+n)
	afterIn.TargetService = MCPServiceDots
	if task, replayed, err := s.CreateAgentRequest(ctx, MCPServiceDuet, afterIn, write(MCPServiceDuet, afterIn.IdempotencyKey)); err != nil || replayed || task.ID == 0 {
		t.Fatalf("send after settle replayed=%v task=%+v err=%v", replayed, task, err)
	}

	for i := range agentSendRateLimit {
		in := agentRequestInput(project, fmt.Sprintf("MySQL rate request %d", i), fmt.Sprintf("mysql-guard-rate-%s-%d", n, i))
		in.TargetService = MCPServicePickle
		task, replayed, err := s.CreateAgentRequest(ctx, MCPServiceMuse, in, write(MCPServiceMuse, in.IdempotencyKey))
		if err != nil || replayed {
			t.Fatalf("rate request %d replayed=%v err=%v", i, replayed, err)
		}
		if _, err := s.TransitionTask(ctx, task.ID, StateDropped, "tester", "settled for mysql rate test", nil, ""); err != nil {
			t.Fatalf("settle rate request %d: %v", i, err)
		}
	}
	blockedIn := agentRequestInput(project, "MySQL rate request 20", "mysql-guard-rate-"+n+"-20")
	blockedIn.TargetService = MCPServicePickle
	if _, _, err := s.CreateAgentRequest(ctx, MCPServiceMuse, blockedIn, write(MCPServiceMuse, blockedIn.IdempotencyKey)); !errors.Is(err, ErrDotsRequestInvalid) || !strings.HasPrefix(err.Error(), ErrDotsRequestInvalid.Error()+": agent_send_rate_limit:") {
		t.Fatalf("21st send err=%v, want agent_send_rate_limit", err)
	}
	if _, err := s.db().Exec(ctx, s.q(
		`UPDATE tasks SET created_at=$1 WHERE created_by=$2`,
		`UPDATE tasks SET created_at=? WHERE created_by=?`),
		time.Now().UTC().Add(-(agentSendRateWindow + time.Hour)), agentSendCreator(MCPServiceMuse)); err != nil {
		t.Fatal(err)
	}
	// The tasks trigger writes a sync_log row per updated task with no
	// sync_id, which only the store's own sync path assigns. This database is
	// this test's alone, so remove the pending rows the raw backdate left.
	if _, err := s.db().Exec(ctx, "DELETE FROM sync_log WHERE sync_id IS NULL"); err != nil {
		t.Fatal(err)
	}
	afterRateIn := agentRequestInput(project, "MySQL rate request after window", "mysql-guard-rate-"+n+"-after")
	afterRateIn.TargetService = MCPServicePickle
	if task, replayed, err := s.CreateAgentRequest(ctx, MCPServiceMuse, afterRateIn, write(MCPServiceMuse, afterRateIn.IdempotencyKey)); err != nil || replayed || task.ID == 0 {
		t.Fatalf("send after window replayed=%v task=%+v err=%v", replayed, task, err)
	}
}
