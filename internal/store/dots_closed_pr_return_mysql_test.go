//go:build mysql

package store

import (
	"context"
	"testing"
	"time"

	"github.com/mgh3326/handoffkeep/internal/testdb"
)

func TestMySQLAnswerDotsQuestionReturnsClosedPRTaskAfterReleasingConnection(t *testing.T) {
	s, err := Open(t.Context(), testdb.MySQLDatabase(t))
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	s.mysqlPool.SetMaxOpenConns(1)

	task, err := s.CreateDotsRequest(t.Context(), "caller", DotsRequestInput{Title: "Research", Body: "Investigate"})
	if err != nil {
		t.Fatal(err)
	}
	started, _ := startDotsRun(t, s, task.ID, "start")
	if _, err := s.ReplyDots(t.Context(), "operator:test@example.com", "chatgpt", "dots", DotsReplyInput{
		TaskID: task.ID, Kind: "QUESTION", Body: "Which option?", AskOperator: true,
		IdempotencyKey: "question", RunToken: started.RunToken,
	}); err != nil {
		t.Fatal(err)
	}
	const prn = 95107
	linkPRToTask(t, s, task.ID, prn)
	tx, release, err := s.begin(t.Context())
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tx.Exec(t.Context(), `UPDATE tasks SET state=? WHERE id=?`, StateReviewing, task.ID); err == nil {
		err = tx.Commit(t.Context())
	}
	release()
	if err != nil {
		t.Fatal(err)
	}
	applyClosedState(t, s, prn, time.Now().UTC())

	ctx, cancel := context.WithTimeout(t.Context(), 5*time.Second)
	defer cancel()
	answer, err := s.AnswerDotsQuestion(ctx, task.ID, "caller", DotsAnswerInput{Text: "proceed"})
	if err != nil {
		t.Fatal(err)
	}
	if answer.Task.State != StateUnstarted || answer.Task.ClaimedBy != "" {
		t.Fatalf("answer task: state=%s claim=%q", answer.Task.State, answer.Task.ClaimedBy)
	}
}
