package store

import (
	"context"
	"errors"
	"strings"
	"testing"

	"github.com/mgh3326/handoffkeep/internal/guard"
)

// Invariant: a secret-like ground is refused the same way a secret-like
// reason is, so a credential cannot reach task refs through grounds.
func TestDecisionRequestGroundSecretRefused(t *testing.T) {
	in := decisionInput()
	in.Grounds = []string{"the key is " + "AKIA" + strings.Repeat("X", 16)}
	if err := CheckDecisionRequestInput(in); err != nil {
		t.Fatalf("shape check refused it first: %v", err)
	}
	err := rejectDecisionRequestSecrets(in)
	if pattern, ok := guard.SecretPattern(err); !ok || pattern != "aws_access_key" {
		t.Fatalf("error=%v, secret pattern=%q ok=%t", err, pattern, ok)
	}
}

// Invariant: a new task is refused, with nothing written, before the request
// write can refuse it: a secret-like ground is caught before the pool is
// reached.
func TestNewTaskRefusedBeforeAnyWrite(t *testing.T) {
	ctx := context.Background()
	in := NewTaskDecisionInput{Project: "p", Lane: "mac-lane", Request: decisionInput()}
	secret := in
	secret.Request.Grounds = []string{"AKIA" + strings.Repeat("X", 16)}
	_, err := (&Store{}).RecordDecisionRequestNewTask(ctx, "tester", secret)
	if pattern, ok := guard.SecretPattern(err); !ok || pattern != "aws_access_key" {
		t.Fatalf("secret ground: err=%v, pattern=%q ok=%t", err, pattern, ok)
	}
}

// TestNewTaskDecisionFilesTaskAndRequest runs `decisions ask --new-task` end
// to end: the task is filed with the question as its title and the request is
// recorded on it. Invariant: an option attachment that no attachments row holds
// refuses the new-task call before the task row is written, so the refusal
// files nothing.
func TestNewTaskDecisionFilesTaskAndRequest(t *testing.T) {
	ctx := context.Background()
	s := mysqlSchemaStore(t)
	project, lane := "newtask-project", "mac-lane"
	if _, err := s.AddTaskProject(ctx, project, "tester"); err != nil {
		t.Fatal(err)
	}

	question := "new-task question"
	in := decisionInput()
	in.Question = question
	got, err := s.RecordDecisionRequestNewTask(ctx, "tester", NewTaskDecisionInput{Project: project, Lane: lane, Request: in})
	if err != nil {
		t.Fatalf("new task: %v", err)
	}
	if got.Duplicate || got.Task.ID < 1 {
		t.Fatalf("result=%+v, want a new task with an id", got)
	}
	if got.Task.Kind != "decide" || got.Task.Title != question || got.Task.Lane != lane {
		t.Fatalf("task=%+v, want kind decide titled with the question on lane %s", got.Task, lane)
	}
	stored, found, err := s.GetTask(ctx, got.Task.ID)
	if err != nil || !found {
		t.Fatalf("get task %d: found=%t err=%v", got.Task.ID, found, err)
	}
	if stored.Title != question || stored.Project == nil || *stored.Project != project {
		t.Fatalf("stored task=%+v, want the question on project %s", stored, project)
	}

	refused := decisionInput()
	refused.Question = "newtask attachment refusal question"
	refused.Options.Options[0].Attachments = []DecisionOptionAttachment{{SHA256: strings.Repeat("a", 64)}}
	_, err = s.RecordDecisionRequestNewTask(ctx, "tester", NewTaskDecisionInput{Project: project, Lane: lane, Request: refused})
	if !errors.Is(err, ErrDecisionAttachmentNotFound) {
		t.Fatalf("err=%v, want ErrDecisionAttachmentNotFound", err)
	}
	var n int
	if err := s.db().QueryRow(ctx, `SELECT count(*) FROM tasks WHERE title=?`, refused.Question).Scan(&n); err != nil {
		t.Fatal(err)
	}
	if n != 0 {
		t.Fatalf("refused new-task call left %d task row(s)", n)
	}
	filed, err := s.ListTasks(ctx, lane, "", "", &project, nil, 10)
	if err != nil {
		t.Fatal(err)
	}
	if len(filed) != 1 {
		t.Fatalf("refused new-task call left %d task row(s) on lane %s, want the one filed above", len(filed), lane)
	}
}
