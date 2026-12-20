package mcp

import "errors"

// taskIDArg reconciles the two spellings an MCP input may use for the one task
// it names, id and task_id. One spelling is enough; both with the same value
// proceed; both with different values are refused with id and task_id differ;
// neither returns 0 so the tool's existing missing-id error stands.
func taskIDArg(id, taskID int64) (int64, error) {
	if id != 0 && taskID != 0 && id != taskID {
		return 0, errors.New("id and task_id differ")
	}
	if id != 0 {
		return id, nil
	}
	return taskID, nil
}
