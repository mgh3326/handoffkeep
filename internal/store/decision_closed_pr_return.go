package store

import (
	"context"
	"log"
)

// returnReviewingTaskFromClosedChangesAfterDecision runs the closed-change
// rule after the decision write has committed, in its own transaction. A
// failed follow-up must not turn an answered decision into a failed write.
func (s *Store) returnReviewingTaskFromClosedChangesAfterDecision(ctx context.Context, taskID int64, by string) {
	if _, _, err := s.ReturnTaskFromClosedChanges(ctx, taskID, by, "결정 응답 후 닫힌 PR 반환"); err != nil {
		log.Printf("decision.closed_pr_task_return_failed task_id=%d err=%q", taskID, err)
	}
}
