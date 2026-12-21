package store

// discussionTurnCommentMatchSQL matches a task comment only when the audit
// row proves discussion_turn wrote that exact comment. The audit result is
// the store's TaskComment (`id`); MCP's returned object uses `comment_id`.
// Aliases are internal SQL constants, never user input; the comparison casts
// the comment id to text so the audit result remains the same type on both
// dialects.
func discussionTurnCommentMatchSQL(alias string, mysql bool) string {
	if mysql {
		return `EXISTS (SELECT 1 FROM mcp_write_audit a WHERE a.tool='discussion_turn' AND a.task_id=` + alias + `.task_id AND JSON_UNQUOTE(JSON_EXTRACT(a.result,'$.id'))=CAST(` + alias + `.id AS CHAR))`
	}
	return `EXISTS (SELECT 1 FROM mcp_write_audit a WHERE a.tool='discussion_turn' AND a.task_id=` + alias + `.task_id AND a.result->>'id'=` + alias + `.id::text)`
}
