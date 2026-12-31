# Feature parity: YouTrack / console / API / CLI / MCP

Operator rule (2026-11-07, hk:doc `design/2026-11-07/hk-dots-two-surfaces` §1 and §4):
YouTrack and the hk console are the operator's windows, and the ChatGPT dots (MCP)
are a second front-end on the same hk logic. Whatever the operator can do on the
web, dots must be able to do over MCP, and what dots writes must show on the web.
This page is the §4 matrix that manages that gap. A feature PR updates its own row.

The console write routes and the MCP tools that mirror them are also a table in
code: `ConsoleWrites` in
[`internal/parity/parity.go`](../internal/parity/parity.go). A test in that package
reads `internal/ui/api.go` and `internal/ui/ui.go` and fails when a console write
route has neither a mapped MCP tool nor a reasoned exception. `docs/parity.md` is
checked for every one of those routes, so this page cannot silently fall behind.

Baseline: `handoffkeep@64942ff`, the commit this matrix was taken from.

| Thing counted | Count at 64942ff | Now |
| --- | --- | --- |
| Console write routes | 14: 7 JSON routes in `internal/ui/api.go`, 7 HTML form routes in `internal/ui/ui.go` | 14 (unchanged) |
| MCP tool definitions | 22: 21 exposed on HTTP `/mcp`, 12 on stdio (the operator/meta tools are HTTP-only; `attachment_put_from_path` is stdio-only) | 52 exposed on HTTP `/mcp` and 14 on stdio, counted by listing registered tools with MCP `ListTools`; HTTP includes operator and dots tools, and `attachment_put_from_path` is stdio-only |
| `/v1` write registrations | 81 method-scoped write registrations, plus two method-agnostic handlers that also accept writes: `/v1/checkpoints`, `/v1/documents/{key}` (the rows below cover the user-facing capabilities) | 81 (unchanged) |

Legend: **—** means the surface has no path for that capability. **ui.write** is
the console's log line `ui.write email= action= target= event_id= result=`
(`internal/ui/write.go`). **task_events** is the task event row (actor, from/to,
field, note, refs). **decision record** is the structured request answer with its
actor, channel and provenance. **outbox** is `youtrack_outbox` /
`youtrack_processed_activities`. "Operator" means a Cloudflare Access email
identity; "bearer" means an hk token client. Service Access identities may read
`/ui/api/*`; the operator task, decision, inbox, disposition and fleet
battery-spawn writes refuse them.

| Group | Capability | YouTrack (3404 sync) | Console (/ui) | API (/v1) | CLI | MCP tool | Who may | Audit | Undo / recovery | Tests |
| --- | --- | --- | --- | --- | --- | --- | --- | --- | --- | --- |
| Tasks | Search, list and read a task (task_get also returns attachments, external links and each YouTrack-owned field's last sync time) | Mirrored issue is readable; Korean summary and operator comments are YouTrack-owned | GET /ui/api/board/tasks, GET /ui/api/board/tasks/{id}, GET /ui/api/search | GET /v1/tasks, GET /v1/tasks/{id}, GET /v1/tasks/export, GET /v1/search, GET /v1/triage | tasks list, tasks export, tasks show, tasks triage, ctx search | task_search, task_list, task_show, task_get | Operator, bearer, MCP bearer/Access | None (read) | n/a | internal/mcp/operator_test.go, internal/mcp/operator_reads_test.go, internal/ui/board_*_test.go, internal/api/*task*_test.go |
| Tasks | Create a task (triage intake) | New issue is pulled into a triage task; unmapped projects are skipped | — | POST /v1/tasks, POST /v1/intake | tasks add, tasks intake | task_intake | Operator via YouTrack; bearer; MCP bearer/Access | created_by, task_origins (source/tenant/role), task_events | No delete; transition drop or duplicate | internal/api/intake_test.go, cmd/handoffkeep/intake_test.go, internal/mcp/operator_test.go |
| Tasks | Edit a filed task's title or body | YouTrack edits the Korean summary; hk mirrors it, it is not editable back | — | — | — | — | — | — | — | — |
| Tasks | State transition (claim, start, review, merge, deploy, complete, drop, hold, reopen) | hk 상태 pull applies TransitionTaskWith; a refusal reverts the field and comments; hk pushes its state | POST /ui/api/tasks/{id}/{action} (action = close-merged, close-completed, drop, hold, reopen; relane has its own route) | POST /v1/tasks/{id}/transition, POST /v1/tasks/{id}/reopen, POST /v1/tasks/{id}/claim, POST /v1/tasks/next | tasks transition, tasks reopen, tasks claim, tasks next | task_update (state, hk 3465) | Operator (console/YouTrack); bearer (API/CLI); MCP Access (dots) | task_events; ui.write; outbox and processed activities | reopen reverses a settled state; claim/start are not reversible | internal/ui/task_lifecycle_test.go, internal/api/task_closure_test.go, internal/youtrack/sync_test.go, internal/mcp/operator_writes_test.go |
| Tasks | Priority | hk 우선순위 is pulled, pushed through the outbox, and reverted on refusal | POST /ui/api/tasks/{id}/priority | POST /v1/tasks/{id}/transition with a priority (only on a triage exit) | tasks transition --priority only on a triage exit; tasks add --priority | task_update (priority, hk 3465) | Operator (console/YouTrack); bearer on a triage exit; MCP Access (dots) | task_events field=priority; ui.write; outbox | Set again; YouTrack refusal reverts | internal/ui/task_priority_test.go, internal/api/youtrack_test.go, internal/mcp/operator_writes_test.go |
| Tasks | Lane / relane | 레인 is pulled and pushed; a refused value is reverted with a comment | POST /ui/api/tasks/{id}/relane | POST /v1/tasks/relane (batch) | tasks relane | task_update (lane, hk 3465) | Operator (console/YouTrack); bearer (API/CLI); MCP Access (dots) | task_events field=lane; ui.write; relane lane events; outbox | relane again; the console sends from_key so the move can be undone | internal/ui/board_relane_test.go, internal/api/relane_test.go, internal/youtrack/sync_test.go |
| Tasks | Project | hk project maps to a YouTrack project; a change moves the issue and keeps its stable id | — | POST /v1/tasks/{id}/project | tasks project | — | Operator via YouTrack; bearer | task_events kind=project | Set again | internal/api/task_project_test.go, internal/youtrack/sync_test.go |
| Tasks | Labels | — (not in the YouTrack field contract) | — | POST /v1/tasks/{id}/labels, GET/POST /v1/labels, PUT /v1/labels/{label}, POST /v1/labels/{label}/retire | tasks label, tasks labels | task_update (labels, hk 3465) | bearer; MCP Access (dots) | task_events field=labels | Remove the label; labels are never deleted, only retired | cmd/handoffkeep/task_model_test.go |
| Tasks | Due date | — | — | POST /v1/tasks/{id}/due | tasks due | — | bearer | task_events field=due | --clear | cmd/handoffkeep/task_model_test.go |
| Tasks | Parent / children | — | — (read on the task page) | POST /v1/tasks/{id}/parent | tasks parent, tasks add --parent | — | bearer | task_events | Re-parent or clear | cmd/handoffkeep/task_hierarchy_test.go, internal/store/hierarchy_test.go |
| Tasks | Relations | — | — (read on the task page) | POST /v1/tasks/{id}/relations, POST /v1/tasks/{id}/relations/remove | tasks relate, tasks unrelate | — | bearer | task_events | unrelate | cmd/handoffkeep/task_hierarchy_test.go, internal/store/hierarchy_test.go |
| Tasks | Document references: a task cites a stored document it does not own, separate from the binding (hk 6125, [mcp](mcp.md#documents-cited-by-a-task)) | — | — (task page lists them, marked 참조) | GET, POST /v1/tasks/{id}/doc-refs; DELETE /v1/tasks/{id}/doc-refs?doc= | tasks doc-ref add/list/rm; dots request --doc | — | bearer; any authenticated client | task_doc_refs row (created_by, created_at) | tasks doc-ref rm | internal/store/task_doc_refs_dialect_test.go, internal/api/task_doc_refs_test.go, cmd/handoffkeep/task_doc_refs_test.go |
| Tasks | Spawn request record: where a panewire spawn request stands, its start condition and blocker state (hk 4377) | Read-only; no YouTrack field | GET /ui/api/board/tasks/{id} (`spawn`), GET /ui/api/work-status (`queued`) | PUT /v1/tasks/{id}/spawn (fleet writer only); GET /v1/tasks/states; GET /v1/tasks/states/snapshot (one snapshot naming missing ids); GET /v1/tasks and GET /v1/tasks/{id} (`spawn`) | tasks show (`spawn`) | — | bearer; the writer is the panewire service client | task_spawn_records; task_spawn_notices; one task comment per terminal state | A newer updated_at replaces the record; an older or equal write is ignored | internal/api/task_spawn_test.go, internal/store/task_spawn_test.go, web/console/src/work-status/WorkStatusPage.test.tsx |
| Tasks | Split / move | — | — (move is relane) | Split: —; move: POST /v1/tasks/relane | Split: —; move: tasks relane | — | bearer | task_events | relane again | internal/api/relane_test.go |
| Tasks | Subscribers | — | — | POST /v1/tasks/{id}/subscribers | tasks subscribe, tasks unsubscribe | — | bearer | task row; no event | Unsubscribe | cmd/handoffkeep/task_model_test.go |
| Tasks | Read one task's event history | hk pushes its state; YouTrack keeps the issue timeline | GET /ui/api/board/tasks/{id} (the `events` array) | GET /v1/tasks/{id} (the `events` array) | tasks show | task_show (last 10), task_events (paged oldest first) | Operator, bearer, MCP bearer/Access | None (read) | n/a | internal/mcp/operator_reads_test.go, internal/ui/board_*_test.go |
| Tasks | Order: the operator sets a not-yet-started task going (hk 5125, [task-orders](task-orders.md)); hk starts no worker and the order approves nothing | — | POST /ui/api/tasks/{id}/order (action 진행시키기 on a backlog task; verified Access operator) | POST /v1/tasks/{id}/orders, GET /v1/tasks/{id}/orders, POST /v1/task-orders/{order}/ack, POST /v1/task-orders/{order}/withdraw | tasks order, tasks order-ack, tasks order-withdraw, tasks show (open_orders) | task_order, task_order_ack, task_get (open_orders) | Order: reserved `operator` bearer, verified Access operator (console), or an Access operator relaying the operator's words through dots (recorded unverified, "relayed"); ack: any lane; withdraw: reserved `operator` bearer | task_orders row (actor, channel, verified, key, words); task_events kind=metadata field=order; notification_outbox kind=task_order (type order); ui.write | Withdraw an open order; an acknowledged order cannot be withdrawn | internal/store/task_orders_dialect_test.go, internal/api/task_orders_test.go, internal/mcp/operator_writes_test.go, internal/ui/task_order_test.go, cmd/handoffkeep/task_orders_test.go |
| Comments | Read comments | Operator comments are YouTrack-owned and copied to hk as operator:youtrack | GET /ui/api/board/tasks/{id}/comments | GET /v1/tasks/{id}/comments | tasks comments | task_show (last 20), task_comments (paged, newest last) | Operator, bearer, MCP bearer/Access | comment rows | n/a | internal/ui/routes_test.go, internal/mcp/operator_test.go, internal/mcp/operator_reads_test.go |
| Comments | Write a comment | hk comments are pushed as issues comments; mirrored comments are linked so they do not echo | POST /ui/tasks/{id}/comments | POST /v1/tasks/{id}/comments | tasks comment | task_comment | Operator, bearer, MCP bearer/Access | comment.author; ui.write; YouTrack comment link | Append-only; no edit or delete | internal/ui/routes_test.go, internal/mcp/operator_test.go, internal/store/youtrack_test.go |
| Decisions | List open decisions | — | GET /ui/api/decisions, GET /ui/api/decisions/{id}, GET /ui/api/attention | GET /v1/decision-requests, GET /v1/decision-requests/sources, GET /v1/tasks/dispositions/summary | decisions list, decisions hygiene, decisions backfill | decisions_pending | Operator, bearer, MCP bearer/Access | None (read) | n/a | internal/ui/decision_requests_test.go, internal/mcp/operator_test.go |
| Decisions | History of closed decisions (answered, default_applied, withdrawn) | — | — (per task on the task page) | — | — | decisions_history | Operator, bearer, MCP bearer/Access | None (read) | n/a | internal/mcp/operator_decisions_test.go |
| Decisions | Record a decision settled in a session chat | — | — | POST /v1/decisions/record | decisions record | decision_record | Reserved `operator` bearer for CLI; verified MCP Access | decision record; MCP write audit | Stable key replays identical input; changed content conflicts | internal/store/decision_records_test.go, internal/api/decision_records_test.go, internal/mcp/operator_decisions_test.go |
| Decisions | Read operator attention | — | GET /ui/api/attention | — | — | operator_attention | Operator, MCP bearer/Access | None (read) | n/a | internal/store/attention_test.go, internal/mcp/operator_decisions_test.go |
| Decisions | Ask (create a structured request) | — | — | POST /v1/tasks/{id}/decision-request | tasks decision-request, decisions ask | — | bearer (agents and CLI) | decision record; task_events | No retraction; a superseded request can be replaced | cmd/handoffkeep/decision_request_test.go, internal/api/decision_records_test.go |
| Decisions | Answer a request | — | POST /ui/api/decision-requests/resolve | POST /v1/decisions/resolve, POST /v1/tasks/{id}/decision-request/resolve | decisions resolve, tasks decision-resolve | decision_answer, decision_answer_batch | Console: operator only (operator_direct); bearer writes may be recorded as pending confirmation; MCP Access is operator_direct, except that an operator_only request closes through dots only with the operator's verbatim `operator_quote` and the exact `decision_ref` (provenance `operator_decided`), and any other dots answer is refused with `operator_only_decision` or `provenance_ref_mismatch` and kept as a refused attempt; MCP bearer on an operator_only request is refused with `decision_operator_only` and its attempt waits as pending confirmation, otherwise it follows the bearer rule | decision record (actor, channel, provenance); task_events; ui.write | Final; the request cannot be unanswered | internal/ui/decision_resolve_test.go, internal/api/decision_resolve_test.go, internal/mcp/operator_test.go, internal/mcp/operator_dots_decision_test.go, internal/store/decision_dots_operator_test.go |
| Decisions | Deny a pending confirmation | — | POST /ui/api/decision-requests/deny | — | — | — | Operator only | decision record; ui.write | The denied attempt is final; the request stays open | internal/ui/decision_deny_test.go |
| Decisions | Snooze a decision record | — | — | POST /v1/decision-requests/{id}/snooze | decisions snooze | — | bearer | decision record | Snooze again with a new time | internal/api/decision_records_test.go |
| Decisions | Legacy answer (task, escalation, lane) | — | retired with the legacy console (hk 4429); structured requests use POST /ui/api/decision-requests/resolve | POST /v1/decisions/resolve | decisions resolve | — | bearer (API/CLI) | relay event; task_events | Final; no undo | internal/api/decision_session_test.go |
| Inbox | Attention inbox read (decisions, stalled tasks, deploy risk) | — | GET /ui/api/attention | — | — | — | Operator only | Read state is stored per item | Inbox undo | internal/ui/dashboard_test.go |
| Inbox | Inbox state: read/unread, done, snooze | — | POST /ui/api/inbox/state | — | — | — | Operator only | ui.write; inbox state row | POST /ui/api/inbox/undo | internal/store/operator_inbox_test.go, internal/ui/operator_write_test.go |
| Inbox | Inbox undo | — | POST /ui/api/inbox/undo | — | — | — | Operator only | ui.write; inbox state row | Restores the previous item states | internal/store/operator_inbox_test.go, internal/ui/operator_write_test.go |
| Inbox | Disposition answer (single) | — | POST /ui/dispositions/answer | POST /v1/tasks/dispositions/{id}/apply (accept) | tasks disposition | — | Operator (console); bearer (apply) | ui.write; disposition record; lane event | Record is final; renotify covers a failed notice | internal/ui/disposition_test.go |
| Inbox | Disposition batch accept | — | POST /ui/dispositions/accept-batch | — | — | — | Operator only | ui.write per lane; disposition records | Final; individual records remain | internal/ui/disposition_test.go |
| Inbox | Disposition renotify | — | POST /ui/dispositions/renotify | — | — | — | Operator only | ui.write | Repeatable until notified | internal/ui/disposition_test.go |
| Documents | Read and browse documents | — | GET /ui/api/board/doc, GET /ui/doc/{key} | GET /v1/documents, GET /v1/documents/{key} | doc get, doc list | get_document, list_documents, search_context | Operator (console doc routes refuse service identities); bearer; MCP bearer/Access | None (read) | n/a | internal/mcp/server_test.go |
| Documents | Write a document | — | — | PUT /v1/documents/{key} | doc put, doc import | put_document | bearer, MCP bearer/Access | Document row (created_by, updated_at); no generic audit | Overwrite; no history | cmd/handoffkeep/doc_get_test.go, internal/mcp/server_test.go |
| Context | Search across context, documents and tasks | — | retired with the legacy console (hk 4429) | GET /v1/search | ctx search | search_context | Operator, bearer, MCP bearer/Access | None (read) | n/a | internal/mcp/server_test.go, internal/store/search_tasks_test.go |
| Context | Watch every task change exactly once | — | — | GET /v1/sync/delta, GET /v1/ledger | since | changes_since | bearer; MCP bearer/Access | None (read; the consumer cursor moves only through `ledger ack`) | n/a; a pruned cursor answers `reset` with `min_cursor` | internal/mcp/operator_reads_test.go, internal/api/sync_test.go, internal/api/ledger_test.go |
| Context | Checkpoints | — | — (timeline shows relay events, not checkpoints) | GET/POST /v1/checkpoints | ctx checkpoint, ctx recent | put_checkpoint, recent_checkpoints | bearer; MCP stdio/HTTP | checkpoint rows | Checkpoints are append-only | internal/mcp/server_test.go |
| Attachments | List attachments, mint a private URL, read the bytes inline | — | — | GET /v1/attachments, GET /v1/attachments/{sha} | attach list, attach get, attach usage | attachment_list, attachment_get_url, attachment_read | bearer; MCP stdio/HTTP | Attachment metadata; a read counts one get | Immutable by design | internal/mcp/server_test.go, internal/mcp/attachment_read_test.go, internal/attachments/attachments_test.go |
| Attachments | Upload an attachment | — | — | PUT /v1/attachments | attach put | attachment_put (base64, HTTP and stdio); attachment_put_from_path (stdio only) | bearer; MCP stdio/HTTP for attachment_put, local stdio MCP for attachment_put_from_path | Attachment row | Immutable by design; the same bytes return the same record | internal/mcp/server_test.go, internal/mcp/attachment_put_test.go |
| Projects | Read projects, their owner and health (open counts, in progress / waiting / blocked / done / overdue, assignees, top blocked and overdue tasks) | — | GET /ui/api/board/projects, GET /ui/api/board/lanes | GET /v1/tasks/projects, GET /v1/tasks/projects/owners, GET /v1/tasks/projects/{project}/owner, GET /v1/projects/{name}/frontier | tasks projects, tasks owner, tasks owners | projects_list | Operator, bearer, MCP bearer/Access | None (read) | n/a | internal/api/project_owner_test.go, internal/mcp/meta_test.go |
| Projects | Create a project / edit project metadata (the create answer carries `youtrack`: `mapped` when the exact `youtrack_projects` row has a project id and short name, else `unmapped`, also when `created` is false; `tasks projects add` prints it and warns on stderr when unmapped) | — | — | POST /v1/tasks/projects, PUT/PATCH /v1/tasks/projects/{project}/metadata | tasks projects add, tasks project-status | — | bearer | project row; task_events for a task move | Set again | cmd/handoffkeep/project_test.go, internal/api/task_project_test.go |
| Projects | Set the design-lane owner | — | — | PUT /v1/tasks/projects/{project}/owner | tasks owner --set, tasks owner --clear | — | bearer | project owner row; note | Set again or clear | internal/api/project_owner_test.go, cmd/handoffkeep/project_owner_test.go |
| Projects | 점검 실행 기록과 주기 | — | — | GET/POST /v1/check-runs, GET/PUT /v1/check-runs/{number}, GET/PUT /v1/check-runs/due | tasks check-run add, replace, show, due, tasks check-runs | check_runs_list | bearer | check_runs, check_run_due | replace, due --off | internal/api/check_runs_test.go, cmd/handoffkeep/check_runs_test.go, internal/mcp/check_runs_test.go |
| Projects | 게임 웹 빌드 기록 | — | — | POST/GET /v1/web-builds, GET /v1/web-builds/{id}, PUT /v1/web-builds/{id}/state, PUT /v1/web-builds/{id}/address | builds add, state, renew, list, show | web_builds_list, web_build_add, web_build_set_state (no renew) | bearer; MCP bearer/Access | web_builds rows (created_by, updated_by) | State may be set again, except out of down | internal/api/web_builds_test.go, cmd/handoffkeep/web_builds_test.go, internal/mcp/web_builds_test.go |
| Projects | Milestones (create; patch name, description, order; list with task counts; set on a task; filter tasks by milestone and file into one) | — | — | POST /v1/milestones, PATCH /v1/milestones/{milestone}, GET /v1/milestones, GET /v1/tasks?milestone=, POST /v1/tasks/{id}/milestone, POST /v1/tasks (milestone_id) | tasks milestone, tasks milestones, tasks add --milestone, tasks list --milestone | milestones_list, task_list (milestone_id) | bearer | milestone row; task_events for the task link | Patch again; set again or clear (--clear) | internal/api/model_test.go, cmd/handoffkeep/task_model_test.go, internal/mcp/milestones_test.go |
| Projects | Areas | — | — | GET /v1/task-areas, POST /v1/tasks/{id}/area | tasks areas, tasks set-area | — | bearer | task_events field=area | Set again | internal/api/task_area_test.go |
| Views | Saved searches and views | — | — | — | — | — | — | — | — | — |
| Deploys | Read deploy records and pending risk | — | GET /ui/api/deploy-pending | GET /v1/deploy-services | services records-list | — | Operator, bearer | None (read) | n/a | internal/ui/dashboard_test.go, internal/api/deploy_services_test.go |
| Deploys | Start / finish a deploy attempt | — | — | removed in hk 5913 (no live caller; deploys are recorded as deploy-record documents) | — | — | — | — | — | — |
| Deploys | Configure deploy services | — | — | PUT /v1/deploy-services/{name}, POST /v1/deploy-services/{name}/deactivate | services records-put, services records-deactivate | — | bearer | service row | Configure again; deactivate is not a delete | internal/api/deploy_services_test.go |
| Translations | Read Korean translations | YouTrack owns the Korean summary and displays it | Rendered title/body/question/options everywhere | GET /v1/translations/missing | translations list | task_show (title_ko), decisions_pending (question_ko, options_ko) | Operator, bearer, MCP bearer/Access | Translation row (source hash, translator, stale flag) | n/a | internal/api/translations_test.go, internal/mcp/operator_test.go |
| Translations | Write Korean translations | The YouTrack summary is the operator's edit path for the displayed title | — | PUT /v1/translations | translations put, translations import | — | bearer | Translation row (translator, source hash) | Overwrite; a changed original marks the row stale | internal/api/translations_test.go, cmd/handoffkeep/translations_test.go |
| YouTrack | Map hk projects to YouTrack projects | `youtrack_projects` is the mapping | — | — | youtrack projects list, youtrack projects put | — | bearer (CLI) | youtrack_projects row | put again | internal/youtrack/client_test.go, cmd/handoffkeep/youtrack_test.go |
| Fleet | Set a host's battery spawn switch | — | POST /ui/api/nodes/{machine}/battery-spawn | — (the hub route is /v1/nodes/{machine}/battery-spawn on the hub, not hk) | — | — | Operator | ui.write | Set again | internal/ui/battery_spawn_test.go |
| Fleet | Inspect quota, host/account presence and recent placement attempts | — | — | GET /v1/quota/accounts/{key}/latest, GET /v1/quota/presence, GET /v1/placements | — | fleet_capacity | Operator, bearer, MCP bearer/Access | None (read) | n/a | internal/mcp/fleet_capacity_test.go |
| Relay | Compose one lane event | — | retired with the legacy console (hk 4429) | POST /v1/relay/events | — | — | bearer (API) | relay event row | A new event is a new record; delivery is tracked separately | internal/ui/routes_test.go |
| Meta | Describe the task state machine | — | State labels and transitions are rendered in the console | — | — | task_states | MCP bearer/Access; local stdio | None (read) | n/a | internal/mcp/meta_test.go |
| Dots | Start a dots request and reply on its run (START, PROGRESS, BLOCKED, QUESTION, RESULT) | — | — | — | — | dots_inbox, dots_reply; agent_inbox, agent_reply (same tools under their service-neutral names, hk 9406) | MCP chatgpt channel only; writes off unless HANDOFFKEEP_DOTS_REPLY_WRITES=on | dots-hk-chatgpt and dots-run-token task_events; dots_run_tokens rows (token history) | A takeover supersedes the run token and is recorded; replies are append-only | internal/store/dots_run_token_test.go, internal/store/dots_reply_test.go, internal/mcp/dots_run_token_test.go |
| Discord | Read channels, messages and threads from the configured channel allowlist | — | — | Discord REST API (GET only) | — | discord_list_channels, discord_read_channel, discord_read_thread | MCP bearer/Access or stdio; requires HANDOFFKEEP_DISCORD_BOT_TOKEN and HANDOFFKEEP_DISCORD_READ_CHANNELS | None (read) | n/a | internal/mcp/discord_read_test.go |

## MCP follow-up list

Every row above whose MCP column is **—** is collected here. Two kinds exist:
planned gaps (a follow-up task) and deliberate exclusions (no task, with the
reason). A new feature PR moves its row out of this list or adds a reasoned
exception to `ConsoleWrites`.

| Capability | Why MCP has no tool | Follow-up |
| --- | --- | --- |
| Project (set on a task) | Basic task write | hk 3465 |
| Due date | Basic task write | hk 3465 |
| Subscribers | Basic task write | hk 3465 |
| Parent / children | Work-management write | hk 3474 |
| Relations | Work-management write | hk 3474 |
| Split / move | Move is relane on the API, console and CLI; split is not implemented on any surface. The MCP write contract is pending. | hk 3474 |
| Ask a decision | Asking is an agent/CLI producer path; dots's own requests go through the dots request flow (hk 3464) | supported: decision_ask (hk 3465) |
| Deny a pending confirmation | Only the verified operator path produces the attempt being denied | not planned |
| Snooze a decision record | Part of the attention inbox | hk 3474 |
| Legacy answer (task/escalation/lane) | Superseded by structured requests, which `decision_answer` serves | not planned |
| Attention inbox read | Attention inbox over MCP | hk 3474 |
| Inbox state write | Attention inbox over MCP | hk 3474 |
| Inbox undo | Attention inbox over MCP | hk 3474 |
| Disposition answer | Attention inbox and disposition work | hk 3474 |
| Disposition batch accept | Bulk changes with per-item results | hk 3474 |
| Disposition renotify | Attention inbox | hk 3474 |
| Edit a filed title or body | No surface edits task prose after filing; a design decision is needed before a tool | unscheduled |
| Project write (create/metadata) | Work-management write | hk 3474 |
| Project owner write | Work-management write | hk 3474 |
| Areas | Work-management write | hk 3474 |
| Saved searches and views | No surface has it yet | hk 3474 |
| Deploy records read | Read-only deploy surface for dots | unscheduled |
| Deploy start/finish | High-impact action; the design requires an approval record, not only a tool | not planned |
| Deploy service config | High-impact action, operator/agent administration | not planned |
| Translation write | Korean translation authoring is a CLI/translation-job surface | unscheduled |
| YouTrack project mapping | Operator administration of the mirror | not planned |

## MCP tools at the baseline

All 22 tool definitions at 64942ff, plus the four hk 3461 read tools. "HTTP" means `/mcp` streamable HTTP; "stdio"
means `handoffkeep mcp`. The operator and meta tools are registered only for HTTP,
because that path has an authenticated principal.

| Tool | Kind | Transport | Capability row |
| --- | --- | --- | --- |
| search_context | read | HTTP, stdio | Context search |
| recent_checkpoints | read | HTTP, stdio | Checkpoints |
| put_checkpoint | write | HTTP, stdio | Checkpoints |
| get_document | read | HTTP, stdio | Documents read |
| put_document | write | HTTP, stdio | Documents write |
| list_documents | read | HTTP, stdio | Documents read |
| attachment_list | read | HTTP, stdio | Attachments read |
| attachment_get_url | read | HTTP, stdio | Attachments read |
| attachment_read | read | HTTP, stdio | Attachments read |
| attachment_put | write | HTTP, stdio | Attachment upload from base64; returns the stable reference |
| attachment_upload_begin | write | HTTP, stdio | Direct upload: declare, then PUT to a presigned URL (bytes skip hk) |
| attachment_upload_complete | write | HTTP, stdio | Direct upload: check the staged bytes and store them |
| attachment_put_from_path | write | stdio only | Attachment upload |
| task_search | read | HTTP | Tasks read |
| task_show | read | HTTP | Tasks read, comments read |
| task_get | read | HTTP | Tasks read |
| task_list | read | HTTP | Tasks read |
| task_comments | read | HTTP | Comments read |
| task_events | read | HTTP | Tasks event history |
| task_context | read | HTTP | One-call task context bundle: task, decisions, documents, changes (hk 3475) |
| changes_since | read | HTTP | Change feed |
| decisions_pending | read | HTTP | Decisions list |
| decisions_history | read | HTTP | Decisions history (closed requests) |
| operator_attention | read | HTTP | Existing bounded operator attention model |
| decision_record | write | HTTP | Record a session-settled decision; keyed and audited |
| decision_answer | write | HTTP | Decisions answer |
| decision_answer_batch | write | HTTP | Decisions answer for 1 to 20 requests through the decision_answer path; keyed per item as K/R and audited as decision_answer |
| task_comment | write | HTTP | Comment write |
| task_intake | write | HTTP | Task create |
| projects_list | read | HTTP | Projects read |
| check_runs_list | read | HTTP | 프로젝트 점검 실행 기록, 이전 수치와 차이, 관련 작업의 현재 제목 및 상태 |
| web_builds_list | read | HTTP | 웹 빌드 기록. 주소는 돌려주지 않음 (hk 12134) |
| web_build_add | write | HTTP | 올린 웹 빌드 한 버전을 기록 (hk 12134) |
| web_build_set_state | write | HTTP | 웹 빌드 상태 변경; down은 마지막 상태 (hk 12134) |
| milestones_list | read | HTTP | Milestones of a project with task counts (open, blocked, merged, dropped) |
| task_states | read | HTTP | State machine |
| agent_assignments | read | HTTP | Agent assignments: service open requests and claimed open tasks |
| fleet_capacity | read | HTTP | Fleet quota and placement capacity evidence |
| waits_list | read | HTTP | Waits read: four sections (needs_operator, failed_start, waiting_on, idle_started) and the ordinary backlog (hk 5128) |
| task_wait | write | HTTP | Hand wait on a task: operator, lane, task, pr, ci or external (hk 5128) |
| task_unwait | write | HTTP | End a hand wait by its wait id (hk 5128) |
| lane_look | write | HTTP | Record that a design lane looked at its lane_check notice, which stops the repeat until the findings change (hk 5201) |
| agent_inbox | read | HTTP | Dots inbox for the calling verified service; same handler as dots_inbox (hk 9406) |
| agent_reply | write | HTTP | Dots reply for the calling verified service; same handler as dots_reply (hk 9406) |
| agent_send | write | HTTP | Service request sent by the calling verified service to another service; sending service recorded as requester, design lane notified (hk 9409) |
| discussion_turn | write | HTTP | One marked turn comment on an open discussion task; named services see it in agent_inbox until they comment |

Read tools set `readOnlyHint: true`. The write tools (`put_checkpoint`,
`put_document`, `attachment_put`, `attachment_upload_begin`, `attachment_upload_complete`, `attachment_put_from_path`, `decision_answer`, `decision_answer_batch`,
`task_comment`, `task_intake`, `agent_send`, `discussion_turn`) set `readOnlyHint: false` and
`destructiveHint: false`. Of these, `decision_answer` and `decision_answer_batch` move a task's state by
answering the task's request; the rest add records. `task_update` (hk 3465)
also moves a task's state, lane, priority and labels.

After the baseline, `dots_inbox` lists hk dots requests over HTTP and
`dots_reply` records a reply and its task state change over HTTP. hk 9406
registers `agent_inbox` and `agent_reply` as the service-neutral names for the
same handlers, inputs and annotations. See
[MCP for ChatGPT](mcp.md#dots-requests) for the write switch and reply kinds.

`task_get`, `task_comments`, `task_events` and `changes_since` are the four
tools hk 3461 added after the baseline; all four are read-only and HTTP-only.

hk 3465 adds `task_update` and `decision_ask` (HTTP only; both `readOnlyHint: false`,
`destructiveHint: false`). They join the write contract every dots write follows:

- `task_update` changes state, lane, priority or labels in one call. `expected_updated_at`
  is the task's `updated_at` the caller read; a task that moved since returns
  `revision_conflict` and nothing is written. `idempotency_key` is required; a
  repeat returns the first call's result. The response's `youtrack_sync` is
  `sync_pending` for a mirrored task with a change (the YouTrack push is queued),
  `applied` otherwise; `sync_failed` is not reported by this tool yet. Labels are
  attached and detached by name through `add_labels` and `remove_labels`; the
  response's `changed` lists `labels` when one moved.
- `decision_ask` records a structured decision request on a task through the same
  path as `tasks decision-request`; `idempotency_key` is required. A request with
  `answer_policy` `operator_direct` (or `human_only`) is operator-only:
  `decision_answer` from the ChatGPT channel closes it only when the answer names
  `provenance` `operator_decided`, carries the operator's verbatim
  `operator_quote` and passes the exact `decision_ref`; any other dots answer is
  refused with `operator_only_decision` and kept as a refused attempt.
- `task_comment` and `task_intake` take an optional `idempotency_key`; a repeat
  returns the comment or task that key first made.
- A write through the ChatGPT channel is labelled author `dots` (comment author,
  task creator, event `by`). Each keyed or audited write leaves a row in
  `mcp_write_audit` with the actor (`operator:<email>`) and channel.

`decisions_history` is the read hk 3500 added. `decisions_pending` now splits its
list: `decisions` holds the items that need an answer, and `needs_cleanup` holds
open requests whose task is already merged or dropped. Each item carries
`operator_only`, which is the store's effective policy (`EffectivePolicy`), so a
bearer answer to an operator-only request returns `decision_operator_only`.

`fleet_capacity` (hk 3840) reads latest quota windows, host/account presence and
recent placement decisions. It returns explicit expiry for manual observations
and the state of a Devin free bucket; hk has no panewire staleness threshold, so
quota observation age is reported without a general stale flag. Placement
records are evidence only; an empty result says `no placement records` while
quota and presence remain available.
