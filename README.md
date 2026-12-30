# handoffkeep
A durable home for coding-agent handoffs and documents across sessions and machines.

## Fleet console (/ui)

The optional fleet console is a React app over `/ui/api/*`. It shows the work
queue and task records, unresolved decisions, deploy status, and attention
items. Authenticated operators answer structured decision requests and set
task priority and lifecycle from it. It is mounted only when the Cloudflare
Access configuration is complete and uses a separate Access assertion from the
API bearer token. See [docs/ui.md](docs/ui.md) for views, configuration,
security boundaries, and the write routes.

Tasks may specify an optional expected duration at creation, for example `tasks add --expected 4h` or `--expected 1d`. Durations must be between 1 minute and 90 days; the server stores a normalized Go duration. The task API returns `expected` as a string, or `null` when unset.

## Version

`handoffkeep version [--json]` prints the binary's embedded build stamp on
one line, or as one JSON object with the same fields: `rev` is the
`vcs.revision` commit, `time` the `vcs.time` commit timestamp, `modified`
the `vcs.modified` dirty-tree flag, `module` the Go module version
(the version tag when the build commit carries one, otherwise a
pseudo-version, for a `go build` inside a git checkout or for
`go install module@ref`; `+dirty` is appended when the tree is dirty;
`(devel)` appears only when the build has no VCS stamp), and `go` the
toolchain version.
`rev=unknown` means the
binary carries no VCS stamp — it was built with `-buildvcs=false`, without
a `.git` directory, or via `go install module@ref` (where `module` shows
the requested version, a tag or a pseudo-version). The command reads no
environment, config, or server. The server reports the same stamp at
`/healthz`.

## Sentry errors and tracing

`handoffkeep serve` optionally sends errors and request performance to Sentry:

| Variable | Behavior |
| --- | --- |
| `HANDOFFKEEP_SENTRY_DSN` | Enables Sentry when set; unset disables it completely. |
| `HANDOFFKEEP_SENTRY_ENV` | Environment name; defaults to `production`. |
| `HANDOFFKEEP_SENTRY_TRACES_SAMPLE_RATE` | Request sampling rate from `0` to `1`; defaults to `0.2`. Invalid values fail startup. `0` keeps error reporting enabled. |

Release is the binary's `vcs.revision` build stamp (`unknown` if unstamped).
The operator provisions the project and injects the DSN at deployment.

Every request except `/healthz` gets a server-generated request id, returned
in `X-Request-ID` whether or not Sentry is enabled; a client-sent
`X-Request-ID` is ignored. A `/v1` `500 internal_error` body carries the same
id as `request_id`, and so does its `api.internal_error` log line (with the
route template and authenticated client). A `503 store_unavailable` (the
database cannot be reached or used, e.g. a certificate the CA pin refuses)
carries the id the same way; the CLI prints it as
`handoffkeep: hk database unavailable (request_id=<id>)`. A write whose
connection was lost mid-statement answers `503 store_outcome_unknown`: it may
already be stored, so read it back before retrying. A transaction the database
rolled back (a deadlock or serialization failure) answers `503 store_retryable`
with `Retry-After: 1`: nothing was stored, so retry it.

Each sampled HTTP request sends one transaction named by its route template,
including API, MCP, webhook, and console requests. It includes HTTP method,
status, duration, and the request id as the `request_id` tag.
DB spans include normalized SQL, PostgreSQL operation status, rows affected,
and duration. Bind arguments, SQL literals, comments, and quoted identifiers
are removed. Transactions retain at most 999 child spans. `/healthz` emits no
telemetry. Pending events flush for up to two seconds after shutdown drains.

All handler 5xx responses and panics are reported, even for unsampled
requests, except a 5xx whose client already disconnected (request context
cancelled), which only finishes its transaction. A 5xx event is grouped by
`["http-5xx", <method + route template>, <status>]`, so each route and status
is its own issue; panics keep stack-based grouping. When the body is a JSON
error with a snake_case code (`internal_error`, `quota_store_unavailable`),
that code is the `error_code` tag. Panic stack frames are retained; error and panic messages use
generic text. The scrub list removes headers (including Authorization and
cookies), URLs and query strings, request/response bodies, document content,
user identities, hostnames, breadcrumbs, arbitrary tags/contexts/extras,
attachments, and stack locals/source text. No query arguments, returned DB
values, or database error text are attached.

## Tasks

`tasks` is the durable, Postgres-backed work queue for captains. A task belongs
to a lane; `parent_lane` lets a parent captain list pending decisions from its
child lanes. Creation starts in `backlog`. A claim is atomic, so
only one session can claim an item. Every state change, including a claim, is
recorded in `task_events`.

```bash
handoffkeep tasks add --lane lane-a --title "add queue endpoint" --kind implement --priority 10
handoffkeep tasks list --lane lane-a --state backlog
handoffkeep tasks transition 42 --to reviewing --pr https://github.com/org/repo/pull/7 --note "PR open"
handoffkeep tasks rebind 42 --from-job old-job --to-job new-job --by new-builder --reason "builder takeover"
handoffkeep tasks transition 42 --to needs_decision --question "Which interface should own this?"  # sets the awaiting_decision flag
handoffkeep tasks relane 42 --to lane-b --note "triage follow-up"
handoffkeep tasks list --parent-lane lane-a --state needs_decision  # tasks with the awaiting_decision flag
handoffkeep tasks show 42
handoffkeep tasks export [--lane L --state S --parent-lane P --limit N]
handoffkeep tasks owners                      # which design session owns each project
handoffkeep tasks owner auto_trader --set auto_trader-design --note "<decision doc key>"
```

`tasks owners` and `tasks owner` answer which design session owns a project and
record an operator reassignment; the fallback owner is `operator-desk`. See
[docs/project-design-sessions.md](docs/project-design-sessions.md).

`add` accepts `--parent-lane`, `--pr`, `--head-sha`, `--report-path`, and
`--job-id` as durable references. `transition` accepts the same reference flags.
`tasks rebind` transfers an active task from one job id to another without
changing its state. Researching, developing and reviewing tasks can be rebound;
merged, deployed, dropped and held tasks are refused. It requires a server that implements
`POST /v1/tasks/{id}/rebind`; the minimum server revision is the handoffkeep
PR 1 head revision recorded in that PR's description.
`needs_decision` always requires `--question`. `add` also accepts the typed
origin relations `--origin-pr <merged PR URL>` and `--origin-task <id>`
(`refs.origin_pr` / `refs.origin_task`, "this row came from"; `closing_pr` is
reserved for #494).

Each task may carry an optional `area`, a routing tag from a closed list of 13
values kept in code (`handoffkeep tasks areas`, `GET /v1/task-areas`):
blender, unity, web-qa, ui-design, image, web-frontend, go-backend, python,
trading, shell-wrk, docs, research, ops. `tasks add --area A` sets it at
creation; `tasks set-area 42 docs --note why` and `tasks set-area 42 --clear`
(`POST /v1/tasks/{id}/area`, body `{"area": "docs" | null, "note": "..."}`)
change it, writing one `kind='area'` `task_events` row with the old and new
value, and nothing when the value is unchanged. `tasks list --area A`
(`GET /v1/tasks?area=A`) filters; `--area ""` selects tasks with no area. An
unknown value is a 400 `invalid_request` naming the allowed set. The
console only reads it, and the MCP server exposes it read-only through
`task_get` and `task_list`. Area is routing
metadata, not authority: it is not part of any claim or receipt and is not
fenced like project or rebind.

`add --doc <key>` attaches the task body: `tasks.body_doc` holds only the hk
document key (or the transitional `key#section`, where the section is a scroll
position), while the body text stays in `documents` (`doc put` / `doc get`).
Only the key shape is checked — the document may be written later — and the
console's task overview renders that document inline. No other subcommand
writes `body_doc`; `--doc` elsewhere is refused.

### Disposition items (merge → operator)

A disposition item is a `kind=decide` task whose `refs.disposition` records one
source (exactly one of `origin_pr` or `origin_task`), facts copied from tools
(merge SHA and time from `gh pr view --json url,state,mergeCommit,mergedAt`,
install state with a witness doc or `unknown`, residual count from a list), a
closed choice set (A 배포 · B 후속 발주 · C 잔여 수용 · D 보류 · E 조치 없음)
and one recommendation. It is created directly with the `awaiting_decision` flag set inside one
transaction, so it is never claimable; at most one item per source is open.

```bash
gh pr view <url> --json url,state,mergeCommit,mergedAt > pr.json
handoffkeep tasks disposition add --lane lane-a --origin-pr <url> --gh-json pr.json \
  --residuals residuals.json --recommended C [--install-state unknown]
handoffkeep tasks disposition summary [--as-of RFC3339] [--json]
handoffkeep tasks disposition apply <id> [--note text]
```

Only the operator answers an item, through the console's email-identity routes
`POST /ui/dispositions/answer` (one item) and `POST /ui/dispositions/accept-batch`
(the recommended answer for a signed snapshot), with CSRF; see
[docs/ui.md](docs/ui.md#disposition-items). Generic transitions and
`decisions resolve` are refused with `disposition_operator_only`. Silence changes nothing: no code path answers,
demotes, or claims an open item. `apply` records the director's application of
the operator's answer with legal edges only (A/B/C → `merged`, D → `icebox`,
E → `dropped`); an item never returns to `backlog`. An "A 배포" answer is
consent to order a deploy; deploy windows and the installer procedure are
unchanged. `summary` is the one definition of the digest header
(`미처분 n · 최고령 x일`, plus `다음 묶음 m건` beyond 50) and is replayed
from `task_events`, so `--as-of` reproduces a past header. Bearer routes:
`POST /v1/tasks/dispositions`, `GET /v1/tasks/dispositions/summary`,
`POST /v1/tasks/dispositions/{id}/apply`.

```mermaid
stateDiagram-v2
    [*] --> backlog
    triage --> backlog: triage gate
    triage --> unstarted: triage gate
    triage --> dropped
    triage --> duplicate: requires a duplicate_of relation
    backlog --> unstarted
    backlog --> researching: claim / next (verify, research, decide)
    backlog --> developing: claim / next (implement, fix, ops)
    backlog --> icebox
    backlog --> dropped
    backlog --> duplicate: requires a duplicate_of relation
    backlog --> completed: decide, fix, ops, verify, research; result link required
    unstarted --> backlog
    unstarted --> researching: claim / next (verify, research, decide)
    unstarted --> developing: claim / next (implement, fix, ops)
    unstarted --> icebox
    unstarted --> dropped
    unstarted --> duplicate
    unstarted --> completed: decide, fix, ops, verify, research; result link required
    researching --> developing
    researching --> reviewing
    researching --> unstarted
    researching --> icebox
    researching --> dropped
    researching --> duplicate
    researching --> completed: decide, fix, ops, verify, implement; closure evidence required
    developing --> researching
    developing --> reviewing
    developing --> unstarted
    developing --> icebox
    developing --> dropped
    developing --> duplicate
    developing --> completed: decide, fix, ops, verify, implement; closure evidence required
    reviewing --> developing: fix needed
    reviewing --> merged: reference flag stores refs.pr
    reviewing --> unstarted
    reviewing --> icebox
    reviewing --> dropped
    reviewing --> duplicate
    reviewing --> completed: decide, fix, ops, verify, implement; closure evidence required
    merged --> unstarted: reopen (reason required)
    merged --> completed: closure evidence (result link or hk:doc)
    deployed --> unstarted: reopen (reason required)
    completed --> unstarted: reopen (reason required)
    dropped --> unstarted: reopen (reason required)
    duplicate --> unstarted: reopen (reason required)
    icebox --> backlog: revive
    icebox --> unstarted: reopen (reason required)
    icebox --> dropped: closure evidence
```

### State model, hierarchy and relations

`tasks.state` holds one of twelve states; the category is derived from it and
is never stored (API rows carry it read-only as `category`):

| Category | States |
|---|---|
| `triage` | `triage` |
| `backlog` | `backlog` (claimable) |
| `unstarted` | `unstarted` (claimable) |
| `started` (open) | `researching`, `developing`, `reviewing` |
| `completed` | `merged`, `deployed`, `completed` |
| `canceled` | `dropped`, `duplicate`, `icebox` |

Open means `started` and nothing else. A claim (`tasks claim`)
serves `backlog` and `unstarted` and sets the sub-state from the task kind:
`implement`, `fix` and `ops` give `developing`; `verify`, `research` and `decide` give
`researching`. Entering a started state needs `claimed_by` plus `refs.job_id`
or a no-job reason. Waiting on the operator is the `awaiting_decision` flag,
not a state: the task keeps its work state, cannot be claimed while flagged,
and the answer paths clear the flag. A task leaves `triage` for `backlog` or
`unstarted` only with a priority above 0, a project and a kind. No manual edge
enters `deployed`, and the manual edge into `merged` is from `reviewing`.
A task that a merged PR delivered closes in one step from any open state
(`triage`, `backlog`, `unstarted`, `researching`, `developing`) with
`tasks transition <id> --to merged --pr <url>` (hk 4322). hk accepts it only
when the PR's change record shows it merged: hk holds no GitHub credential,
so the change record written from mergewake's PR and merge events is the
evidence it checks. A reverted PR is refused, and the merge holds below
apply as for a merge event. The PR becomes the closure evidence, and the task is
linked to the change as `implements`, so a later revert of the PR reopens it. A refused move answers `task_conflict`
with a `reason` that names the states allowed from the current one. A `merged` task closes as `completed` only with a result
link (an https URL or `hk:doc <key>`), the same evidence `completed` takes; the
kind rule for `completed` does not apply to this edge.

An `implement` task closes as `completed` only when no change it implements is
unmerged and no sub-task is open (a sub-task whose state is not in the completed or canceled category; merged and deployed count as completed).
A refusal answers `task_conflict` and names the unmerged PR (`repo#number`, with its state) or the
open sub-task. A closed-without-merge PR counts as unmerged.

A `fix` task resolved by other work — an operator action or an unrelated
change — closes as `completed` on closure evidence when no change it
implements is open or merged. A fix whose own PR is in flight or already
merged closes through the `merged`/`deployed` path instead; a refusal answers
`task_conflict` naming the PR. A reverted change still counts as merged —
relanding takes a new PR — while a closed-without-merge change delivered
nothing and does not block.

Old state names still work as input and in `--state` filters (`in_progress` →
the claim's sub-state, `verifying` and `join` → `reviewing`, `hold` →
`icebox`, `needs_decision` → set `awaiting_decision`, `claimed` → the claim
path, `reopened` → the reopen path); responses use only the current names.

`task_origins` records where a task came from, keyed by the provider's durable
id. The console shows a task's origins; this build has no API or CLI that adds
one, and origins between hk tasks are `task_relations`. `doc put --task N --origin-class authored|job|import` names the
task a document belongs to and how it came to be (kinds `decision`, `research`,
`design`, `policy` and `evidence` are accepted too); `doc list --task N` lists
them. A re-put that omits the two keeps the stored values; an unknown value
stays NULL.

`tasks.parent_id` is a single, acyclic parent (`tasks add --parent <id>`,
`tasks parent <id> --to <parent>|--clear`). `task_relations` holds `blocks`,
`duplicate_of` and `related` edges (`tasks relate|unrelate <id> --kind K
--other <id>`): self-links and `blocks` or `duplicate_of` cycles are refused,
removing an edge archives it (`archived_at`) and adding it again revives it.
`duplicate_of` and the `duplicate` state are written in one transaction
(`tasks transition <id> --to duplicate --duplicate-of <other>` does the same
thing). `blocks` is informational. With `auto_close_parent` on (the default),
a parent closes when its last sub-task settles: `deployed` if every done
sub-task is `deployed`, otherwise `merged` if any is `merged` or `deployed`, or
`completed` if all done sub-tasks are `completed` and the parent is `decide`,
`ops`, `verify` or `research`. An `implement` or `fix` parent stays open in the last case,
with an `auto_close` event. A sub-task in `icebox` or any open state blocks the
close, and a parent whose sub-tasks are all `dropped` or `duplicate` stays where
it is, with the skip recorded as an `auto_close` event. Reopening a sub-task
records an event on a completed parent and does not reopen it.

### Triage intake, ticket sets and the duplicate check

Integrations put work into `triage` with `POST /v1/intake` (`tasks intake
--source S --source-ref R --title T [--body B|--body-file F] [--project P]
[--kind K] [--priority N] [--lane L]`). A repeated `(source, source_ref)`
returns the recorded task with `created:false`. Project, kind and priority may
be left unset; an unset kind is valid only in `triage`, and on a task declined
from it (which then cannot be reopened). A body is stored as
the document `task-body/<id>` and linked by `body_doc`.

A repo session emits a whole ticket set with `POST /v1/ticket-sets` (`tickets
emit --file set.json`; the document is described in
`git show 1e3d2fa8:git show 1e3d2fa8:docs/linear-internalize.md`, "Ticket sets"). Every body needs the headings
Current, Desired, Key interfaces, Out of scope and Acceptance. One transaction
creates the parent, the children (`parent_id`), their bodies and the `blocks`
edges (`blocked_by` names a `ref` in the set or an existing task id); an
unknown reference or a cycle refuses the whole call. The same payload again
returns the same ids; a changed payload is refused with 409
`ticket_set_conflict`.

The triage gate: `tasks transition <id> --to backlog|unstarted` needs a
priority above 0, a project and a kind, which the exit can set (`--priority N
--kind K --project P`); `--to dropped|duplicate` needs a `--note` reason.
Every exit sets `triaged_at` and records the caller as the event's `by`.
`--set` applies the exit to the task's children still in triage in the same
transaction: an accept moves them to the same state, each inheriting
priority, kind and project unless it has its own; declining a ticket set's
parent drops its children still in triage, with or without `--set`.
`GET /v1/triage` (`tasks triage`) lists the queue oldest first, a ticket set
as one row (its parent, `child_count`, `age_seconds` and similar open tasks)
while its parent is in triage. An intake still in triage after 24 h is
re-noticed by the lane check to the owner of its project (the project's design
lane, or operator-desk when it has none), until it leaves triage.

`tasks add` and `POST /v1/tasks` refuse a title similar (pg_trgm similarity
of at least 0.5) to a `backlog`, `unstarted` or started task with 409
`similar_tasks`, listing them. Pass `--link <id>` (`"link"`) to file it
related to one of them, or `--new` (`"new": true`) to file it anyway.
Ticket sets never stop for this check.

### Event-driven transitions, stalled and the backlog sweep

Integration events move tasks forward under the rules in
`git show 1e3d2fa8:git show 1e3d2fa8:docs/linear-internalize.md` ("Event-driven transitions").
`POST /v1/task-events` takes `{source, source_ref, task_id, tasks, pr,
reverted_pr, revert_pr, at}` for `mergewake.pr`, `mergewake.review`, `mergewake.merge` and
`mergewake.revert`; `source_ref` is the PR URL, and for a revert the revert PR
URL with `reverted_pr` naming the PR it undoes. Every event is recorded in
`task_events` with its source, applied or not, and the answer carries
`applied`, `redelivered`, `state` and, when nothing moved, `reason`. The same
`(task, source, source_ref)` again changes nothing. `tasks` names up to 32
other tasks the PR delivers (one per `Mergewake-Task` line, such as a bundle
PR's sub-tasks); each gets the event as `task_id` does, and the answer's
`tasks` holds one result per named task (`reason` `task_not_found` for a
missing one, which writes nothing). A merge closes a task only when it is the
task's last open piece: while another `implements` change of the task is still
open, one was reverted and not relanded, or a sub-task is not settled, the
merge is recorded with `applied=false`
and the reason names what holds it (a parent then closes through
`auto_close_parent`, which waits on the parent's own open or reverted
`implements` changes too). A revert also reopens every other `merged` or
`deployed` task linked to the reverted PR as `implements`. `handoffkeep tasks event <id> --source S --source-ref
URL [--reverted-pr URL] [--tasks ID,...]` posts one by hand.
Storing a `deploy/<service>/<YYYYMMDDTHHMMSSZ>` document whose record has
`result` `success` and a non-null `included_prs` moves each `merged` task whose
`refs.pr` is listed to `deployed` (`hk.deploy`); a task that enters `merged`
later finds the record then. A job record that gains a role moves its bound
task from `researching` to `developing` when the role and kind say so, never
back.

A task is `stalled` (a read-time field on task rows) when it is in a started
state, not `awaiting_decision`, and its newest task event, comment or bound
job update is older than `serve --started-stalled-hours` (default 24).
`tasks list --stalled` (`GET /v1/tasks?stalled=true`) lists only those.
`serve --backlog-icebox-days N` parks `backlog` tasks idle for N days in
`icebox` with an `hk.sweep` event, skipping flagged tasks and parents with
started sub-tasks; the default 0 keeps the sweep off. `handoffkeep tasks sweep
--dry-run --days N` (`GET /v1/tasks/sweep?days=N`) prints what it would move
and writes nothing. `--started-stalled-hours` takes 1..8760 and
`--backlog-icebox-days` takes 0 or 1..3650; serve refuses anything else at
startup, and the preview answers `400 invalid_context` outside 1..3650.
A `mergewake.merge` event that applies to a task also applies, in the same
transaction, to every other non-settled task whose `refs.pr` is that PR:
implement tasks move to `merged`, and decide, verify, research and ops tasks close at
`completed` with the PR as the result link. `handoffkeep tasks drift [--json]
[--merged-days N]` (`GET /v1/tasks/drift?merged_days=N`, default 2) reads five
drift classes and writes nothing: settled tasks with an open decision request,
unsettled tasks whose PR is already merged (an implements change is merged and
not reverted, and no revert is unrelanded), parents whose automatic close is due
but not made (every sub-task settled, one did work, nothing re-ran the close),
merged tasks older than N days that no deploy record lists, and researching or
developing tasks idle for `started_stalled_hours`. The two close classes name
what holds each task (`open_prs`, `reverted_prs`, `open_sub_tasks`, `hold`) and
set `mechanical` when nothing holds it and the close gate passes: that is the
row the hygiene job may apply. `handoffkeep tasks settle-merged [--project P]
[--dry-run]` (`POST /v1/tasks/settle-merged`, body `{project, dry_run}`) moves
each merged task whose implementing changes are all deployed to `deployed`
(source `deploy`, ref `deploy:<attempt_id>`), and reports every other merged
task with the reason it stayed merged: `no_merge_commit`, `no_deploy_stage`,
`not_yet_deployed`, or `redelivered` (its covering deploy event was already
recorded, so a reopened task re-merged under the same attempt stays merged and
needs an operator decision). `--dry-run` defaults to true: nothing is written unless
`--dry-run=false` is given. `handoffkeep tasks hygiene [--project P] [--dry-run]`
(`POST /v1/tasks/hygiene`, body `{project, dry_run}`) runs the daily hygiene sweep
(hk 3292): it mechanically applies clean closures where an implements change merged
or parent automatic close was held without conflict (moving implement tasks to `merged`,
and closing parents), runs `settle-merged` to advance covered tasks to `deployed`,
and gathers discrepancy findings needing operator triage (settled tasks with open
decisions, live attempts without lease, lagging answered decisions, and held tasks).
`--dry-run` defaults to true: prospective actions are reported and nothing is written
unless `--dry-run=false` is given.
Schema version 34 adds the `source_event` kind for events
recorded with `applied=false`, so they never read as transitions.

### Finished research tasks

A research task whose job ended with a report and no pull request has nothing
else that closes it, so `serve` completes it. A worker runs every 5 minutes,
closes at most 50 tasks a pass and logs `task_close.completed task_id= job_id=`
for each. A task is completed when every row holds; otherwise it is left as it
is, with no event and no notice.

| # | Condition |
|---|---|
| 1 | kind `research`, state `researching` or `developing`, not archived (hk has no task archive), source is not `dots`, close rule is not `explicit` |
| 2 | `refs.job_id` names a job of this task whose state is `completed` and whose role is not `consult`, with `ended_at`, `report_doc` and `report_sha256` all set |
| 3 | no other job of the task is `claimed` or `spawned`, whatever its role |
| 4 | no change is linked to the task by any relation, and `refs.pr` is empty |
| 5 | the automatic close gate gives no reason to wait, no decision request of the task is open, and the task has no open wait (a hand wait, or a `blocks`, spawn start, failed spawn or order wait that `waits` lists) |
| 6 | every sub-task, if there is any, is settled |
| 7 | at least one hour has passed since the latest of the job's `ended_at`, the newest task comment and the newest applied task event, so work by hand restarts the hour |
| 8 | this job has never completed this task before, so a reopened task stays open |

The close is the normal transition to `completed`, with `hk:doc <report_doc>` as
its evidence and one `hk.task_close` event whose `source_ref` is
`job_ended/<job_id>`. The same transaction queues one `task_drift` notice to the
task's lane, or to the project's owner lane when the task has none. To undo it,
run `handoffkeep tasks reopen <id> --reason <why>`; the same job does not close
the task again. A job claim for a task waits for the lock the close holds, so no
job is claimed between the check and the close.

### Desk ledger and project status updates

`GET /v1/ledger?consumer=<name>` (`handoffkeep ledger [--consumer desk]
[--json]`) returns the desk's view in five sections, always in this order:

1. `in_flight`: started tasks that are not waiting on a decision and not
   stalled, each with its newest event and `next_trigger` (`review`, `merge`
   or `deploy`, with the source that sends it). The header lists every project
   with started tasks and how many of them are started.
2. `waiting_on_operator`: open, not snoozed decision requests, grouped by
   task in the order of each task's oldest request; requests with no task last.
3. `stalled`: stalled started tasks, oldest activity first, and `mergewake.merge`
   events from the last 7 days recorded `applied=false` for a task that is
   still canceled.
4. `triage`: tasks in `triage`, oldest first, with the oldest item's age.
5. `changed_since_ack`: the change-feed delta after the consumer's cursor,
   counted per model and action, with the first 100 rows.

A task appears in at most one of the first three: one with the
`awaiting_decision` flag or any open decision request is only under Waiting,
and a stalled task only under Stalled. Reading never moves the cursor.
`POST /v1/ledger/ack {consumer, sync_id}` (`handoffkeep ledger ack [--consumer
desk] <sync_id>`) moves it forward; a lower `sync_id` is refused with `409
ledger_ack_backward`. Before its first ack a consumer has no cursor and an
empty delta, and the first ack starts the cursor at the feed's current
`max_sync_id`. A cursor older than the feed's reset boundary answers `410
{"reset":true,"min_sync_id":N}`, as the feed does; ack a current `sync_id` to
continue. `handoffkeep since [--consumer desk] [--json]` prints section 5 with
its rows.

Project status updates (`status_updates`) are removed: no API, CLI or ledger
line reads or writes them. Schema version 36 added that table and
`ledger_cursors`; the table is left in place unused.

The schema migration to this model (version 32) moves existing rows by the
map in `docs/linear-internalize.md`. Its rollback script and the
`tasks migrate-states` dry-run were removed after the upgrade; the migration
itself stays registered.

The HTTP API uses the usual bearer token: `POST /v1/tasks`, `GET /v1/tasks`,
`GET /v1/tasks/{id}`, `POST /v1/tasks/{id}/claim`, and
`POST /v1/tasks/{id}/transition`. Invalid state changes and competing claims return 409.
`GET /v1/capabilities` (bearer, any client) returns `{"protocol_version": N,
"features": [...]}`: the request shapes this build accepts, such as
`claim_job_id`, `claim_no_job`, `transition_no_job`, `resolve_no_job` and `disposition_project`. The CLI reads
it once per process and refuses a shape the server does not list, with
`server_lacks_feature:<name>`, before it sends anything. A server that answers
404 predates the route, and its requests go out as before. The list is
`internal/capabilities.Features`, and a test fails when a `Feature` constant is
missing from it.
A claim may carry `job_id`: the server writes `claimed_by` and `refs.job_id`
in the same transaction, and replaying the identical claim (same claimant,
same non-empty job id) is a no-op that returns the row instead of a 409.
`POST /v1/tasks/relane` moves tasks between lanes without touching state,
priority, refs, or claimant: `{"ids": [42], "to": "lane-b", "note": "why"}`.
Each id commits independently and every item reports `ok`, `changed`, or a
stable error (`not_found`, `task_terminal`, `unknown_lane`, `task_conflict`,
`secret_like_content`, `invalid_task_relane`, `internal_error`). A target
lane no current row uses is refused unless
`"allow_new_lane": true`; merged/dropped tasks are always refused. The move is
recorded as an append-only `task_events` row with `kind='relane'` — `from`/`to`
carry lane names, not states — so state readers never mistake a relane for a
transition. The event's `by` is the bearer-token client id.

```bash
handoffkeep tasks relane 42 --to lane-b --note "triage follow-up"
handoffkeep tasks relane --ids 33,37,38 --to lane-b --note "batch move"
handoffkeep tasks relane --ids - --to lane-b --note "stdin ids"   # whitespace-separated
handoffkeep tasks relane 42 --to lane-new --note "w" --allow-new-lane
```

The CLI prints `{"results": [...], "moved": N, "unchanged": N, "failed": N}`
and exits nonzero when any item fails. A relane to the task's current lane is
an idempotent no-op: `changed` is false and no event is written. A request
takes at most 500 ids (the CLI refuses larger batches locally) and the CLI
deadline scales with the id count so a max-size batch cannot expire silently
mid-request.
### Decision requests

A question put to the operator is recorded on its task before any pane
notification (#618). Schema v14 widens the `task_events.kind` CHECK to admit
`decision` as `NOT VALID` (a catalog-only change, with no scan of existing rows
under the exclusive lock); `ALTER TABLE task_events VALIDATE CONSTRAINT
task_events_kind_check` can be run later without blocking reads or writes. The request lives in `refs.decision_request` next to the
existing `refs.decision_options`; every write appends a `task_events` row with
`kind='decision'` (from = to = the current state) whose refs snapshot keeps the
full request, so history is read back from events and no table is added.

```bash
handoffkeep tasks decision-request 42 --question "Where should the allowlist live?" \
  --option 'A|writer spec' --option 'B|backfill tool' --recommended A --reason "one choke point" \
  --option-attachment 'A|<sha256>|approach' [--option-attachment 'A|<sha256>' ...] \
  [--recommendation-reason <text>] [--unverified <text> ...] [--one-fix <text>] \
  --default-action "hold and move to the next task" [--default-option B] \
  [--default-trigger "director applies after the deadline"] [--due 2026-09-25T18:00:00+09:00] \
  [--doc key] [--supersedes dr-42-1] [--block]
handoffkeep tasks decision-resolve 42 --request dr-42-1 --kind answered --option A --responder operator
handoffkeep tasks decision-resolve 42 --request dr-42-1 --kind default_applied --receipt <evidence>
handoffkeep tasks decision-resolve 42 --request dr-42-1 --kind withdrawn --text "no longer relevant"
```

An option may carry up to eight pictures or videos, each naming an existing
attachment by its sha256 with an optional one-line caption
(`--option-attachment 'A|<sha256>|caption'`); an address no attachment row
holds is refused (`decision_attachment_not_found`) and nothing is recorded.
The console's decision page lays the options out side by side with those files
shown in place, then the recommendation with `--recommendation-reason`, the
`--unverified` list ("검증 안 된 것") and `--one-fix`, then the answer with a
free comment ("한 가지 고칠 점"). The same fields are on the `/v1` body
(`attachments` inside each option, plus `recommendation_reason`, `unverified`
and `one_fix`) and in the `client` package; a producer that sends none of them
records the same request as before.

The CLI prints the `request_id` (`dr-<task>-<revision>`) and a `notify` line
to paste into the pane message. A failure before the request is sent, or a
refusal the server sends (401/403/404/409 or a named 400), says `NOT
recorded`: the request must not be announced as visible in the console. A
transport error, timeout, undecodable reply, 5xx or the catch-all 400
`invalid_context` after the request was sent says outcome `UNKNOWN` and exits
4, because the server may already have committed: check `tasks show <id>` or
re-send the identical command, which returns a recorded request as
`duplicate`, before notifying. A value flag never takes the next flag as its
value (`--reason --block` is refused); pass text that starts with `-` as
`--reason=-text`. The recommendation,
the no-response action (required; write "자동 적용 없음" when nothing is
applied) and the deadline are separate fields. Option labels are at most 300
bytes (not characters); longer outcome text goes in `--doc`. A byte-identical
re-send returns the recorded request (`duplicate`); a different request while
one is open is refused (`decision_request_open`) unless `--supersedes` names
it, and the new revision starts with no answer. `--block` also sets the task's
`awaiting_decision` flag; without it the flag is unchanged. Nothing is applied on
a timer: a passed deadline is shown as "deadline passed, not applied" until a
`default_applied` resolution with a receipt is recorded. Open requests left on
merged/dropped tasks are listed as uncleaned and closed with
`decision-resolve`. Once a task has a request, generic `transition --to
needs_decision` and option patches on it are refused, and while the request
is open the flag cannot be cleared by the generic answer paths: record the
answer with `decision-resolve` first, then resume. The console (queue row
badge and count, drawer card, Decisions) reads these records only; answering
from the console is #580.

Every CLI, assistant and console answer to a `dr-` request goes through one
store entry, `Store.ResolveDecision`. It records an append-only attempt
(`decision_answer_attempts`) and, for an answer, one resolution per logical
request and revision (`decision_resolutions`), and the response carries a
`result`: `answered`, `conflict`, `stale_revision`, `pending_confirmation`,
`expired` or `superseded`. `--event-key KEY` (or `event_key` in the body)
makes a re-sent delivery replay the first result; the same key with another
answer is `409 decision_event_key_conflict`. Provenance comes from the
verified channel: the bearer client `operator` and an Access-authenticated
console user answer as `operator_direct`; any other client, or an assistant
quoting the operator, is a relay. A request carries an `answer_policy`
(`--answer-policy` on `tasks decision-request` and `decisions ask`):
`operator_relay_allowed` (the default) or `operator_direct`. A `human_only`
request, a disposition item, and an `operator_direct` request do not close on a
relay (a session or dots answer that carries the operator's own words is the
operator's answer, below): the call answers `202` with `result: pending_confirmation` (the CLI
prints it and exits 0), the request stays open, and a later `operator_direct`
answer closes it. `human_only` with `operator_relay_allowed` is refused. Every
attempt keeps its proposed option, text and operator quote.

A session records the operator's words with
`handoffkeep decisions resolve request dr-42-1 --channel session --quote '<words>' [--option A] [--text …] [--event-key k]`
(`POST /v1/tasks/{id}/decision-request/resolve` with `channel: "session"` and the
assistant's `provenance`/`operator_quote`/`decision_ref` fields). With `--quote`
it is an `operator_relay` answer bound to that request id, and it closes an
`operator_direct` (or `human_only`) request at once: the operator's verbatim
words with the exact request id are the operator's answer, relayed, so there
is no second confirmation in the console. The resolution keeps channel
`session`, the words and `operator_decided`, and the asking lane gets
`decision_answered`. Without `--quote` it is an `assistant_judgement`, refused
on an `operator_direct` request (`409 decision_request_human_only`), and so is
a quote with no visible character; a `decision_ref` that is not the exact
request id is `409 provenance_ref_mismatch`. Both refusals are kept as
attempts and the request stays open. A disposition item still closes only on
the console. The session channel is never verified, and the assistant channel
still waits as `pending_confirmation`. `--channel cli` is the plain CLI answer and takes no
`--quote`. The console route is `POST /ui/api/decision-requests/resolve`
with `{request_id, option, text, event_key}`.

`GET /v1/tasks/export` returns one consistent snapshot of the queue — a
single bounded JSON document carrying the snapshot ID, watermarks, filtered
counts, integrity digests, and the task rows — read inside one repeatable-read
read-only transaction. `handoffkeep tasks export` prints the document
unchanged; see docs/contract.md for the full envelope and digest contract.

### Task orders

An order is the operator's "set going" for one task that has not started
(backlog, unstarted or triage). It records the operator's words, the channel
and the time, and queues one notice (hub type `order`) to the design lane that
owns the task's project, else the task's own lane. hk starts no worker, and an
order approves nothing: no merge, deploy, spending, secret or policy change
rides on it. The lane reads the order from the task, not from the notice.

```sh
handoffkeep tasks order 42 --words "이거 진행시켜" --idempotency-key order-42-a   # operator token
handoffkeep tasks show 42                                  # open_orders: orders still waiting on their lane
handoffkeep tasks order-ack ord-abcdefghij --comment "읽었음, 곧 브리프 작성"   # the lane
handoffkeep tasks order-withdraw ord-abcdefghij --reason "범위 변경"           # operator token, while open
```

Only the operator bearer, the console (진행시키기 on a task) and an Access
operator relaying the operator's words through dots (`task_order`, recorded as
relayed) may order. The same key with the same words replays the first order;
other words are `order_key_conflict`. A started task is `order_task_started`,
and a task with no design lane and no lane is `order_no_lane`. An open order
waits on its lane (`waits_on_lane`) until it is acknowledged or withdrawn,
which clears the wait once. The invariants are in
[docs/task-orders.md](docs/task-orders.md).

### Task comments

Each task has an append-only comment thread in `task_comments`. A comment is
data only: writing one never changes the task's state, priority, refs,
`task_events`, lane events, or any decision, whatever its text says (a
`[decision] #42: …` comment is just text). There is no edit or delete; a
database trigger rejects `UPDATE`, `DELETE`, and `TRUNCATE`, so a correction is
a new comment. The author is always the bearer-token client id — a request
carrying `author` or `created_by` is refused with `400 author_not_accepted`.
Comment ids increase in commit order, so `after_id` works as a read cursor.

```bash
handoffkeep tasks comment 42 --body "verified on head abc123"
handoffkeep tasks comment 42 --file notes.md   # --file - reads stdin
handoffkeep tasks comments 42 [--after-id N --limit N]
```

`POST /v1/tasks/{id}/comments` takes `{"body": "..."}` and returns 201.
`GET /v1/tasks/{id}/comments?after_id=&limit=` returns `{"comments": [...]}` in
id order (limit default 100, max 500). Errors are distinct: 401
`unauthorized`, 400 `comment_empty`, 413 `comment_too_long` (body over 64 KiB),
404 `not_found` (no such task), 400 `secret_like_content`.

With `HANDOFFKEEP_YT_COMMENTS_MODE=canary`, a comment on a task in the comment
canary also gets a copy on its YouTrack issue through the write protocol. The
201 answer (and the CLI's `tasks comment` output) keeps its keys and adds
`youtrack_projection`: `{"status": "none"}` when no copy is made, else the op
id and `pending` or `rejected` (with a reason code); it never says the copy
exists. `GET /v1/yt/ops?state=&task=&after_id=&limit=`
(`handoffkeep youtrack ops`, alias `yt ops`) lists those writes; see
`docs/youtrack-write-protocol.md`. `HANDOFFKEEP_YT_COMMENTS_MODE=on` does the
same for every task with a verified binding (`handoffkeep youtrack
comments-preflight` and `comments-backfill`, same document).
`HANDOFFKEEP_YT_ISSUES_MODE=on` has hk create each new task's YouTrack issue
through the same protocol (`handoffkeep youtrack issues-backfill` prepares it
for existing tasks; same document). Which side is canonical per kind is a
database row, not a mode: `handoffkeep youtrack authority show|set`
(`GET`/`POST /v1/yt/authority`; same document, §Authority). While comments are
canonical in YouTrack, a comment the protocol cannot send is refused with 400
`yt_comment_unsendable`. None of these modes turns
on serve's YouTrack read-through, which has its own
`HANDOFFKEEP_YT_READTHROUGH_MODE` (`docs/youtrack.md`).
Parent, related and duplicate links between bound issues are projected by
`HANDOFFKEEP_YT_LINKS_MODE` (default `off`, hk 4640). `handoffkeep youtrack
links status [--task N]` (`GET /v1/yt/links/status`) reads the mode, the sweep,
the links hk owns and the held ops; it changes nothing. The canary that must
precede `on` is in `docs/youtrack-write-protocol.md` §Kind issue_links.

## 프로젝트 점검 기록

수치와 소요 시간은 JSON 숫자로 입력합니다. 서버가 숫자를 저장하고 다시 출력할 때 십진 값이 달라지면 해당 필드명을 표시하고 입력을 거절합니다.

다음 예시를 `run.json`으로 저장합니다. `findings`에는 현재 서버에 있는 작업 번호를 씁니다.

```json
{
  "started_at": "2026-12-30T02:47:00+09:00",
  "ended_at": "2026-12-30T03:19:00+09:00",
  "where": "mac-work, Unity 6000.7.1f1",
  "head": "main 9defbfd44 + #1593 + #1590",
  "drives": [
    {"name": "도로 시험", "verdict": "pass", "minutes": 4.5},
    {"name": "북쪽 대로", "verdict": "fail", "note": "한 항목 실패"}
  ],
  "findings": [{"task": 11649, "note": "드로 콜 700 초과"}],
  "figures": [{"name": "북쪽 대로 최대 드로 콜", "value": 731, "unit": "draws", "limit": 700, "note": "1구간 4,212 m"}],
  "note": "와이퍼 시험 통과"
}
```

```sh
handoffkeep tasks check-run add --project game --file run.json --number 4
handoffkeep tasks check-runs --project game --limit 20
handoffkeep tasks check-run show 4 --project game
handoffkeep tasks check-run replace 4 --project game --file run.json
handoffkeep tasks check-run due --project game --merges 10 --hours 6
handoffkeep tasks check-run due --project game
handoffkeep tasks check-run due --project game --off
```

첫 기록의 번호는 기본 1이며 직접 지정할 때는 1부터 2,147,483,647까지 허용합니다. 이후에는 `--number`를 생략합니다. `--file -`는 표준 입력을 읽습니다.
시작 시각과 내용이 같으면 `created: false`와 기존 기록을 돌려줍니다. 수정할 때는 `replace`로 전체 파일을 보냅니다.
목록은 번호가 큰 순으로 기본 20건, 최대 100건을 보여 줍니다. 지표별로 앞선 200건에서 같은 이름이 마지막으로 나온 실행을 찾아 단위가 같으면 `previous`, `previous_run`, `change`를 표시합니다.

서버는 5분마다 주기를 설정한 프로젝트별로 번호가 가장 큰 실행을 확인하고, 그 시작 시각부터 프로젝트의 작업에 적용된 `mergewake.merge` 전환(`merged`)에서 서로 다른 PR 수를 셉니다.
아래 표를 위에서부터 적용해 프로젝트 담당 레인(없으면 `operator-desk`)에 실행 번호당 한 번만 알립니다.

| 조건 | 알림 |
| --- | --- |
| 실행 기록 없음 | 없음 |
| 해당 실행 번호로 이미 알림 | 없음 |
| 머지된 PR 없음 | 없음 |
| PR 수가 `--merges` 이상 | 보냄 |
| PR이 1개 이상이고 시작 후 `--hours` 이상 경과 | 보냄 |
| 그 외 | 없음 |

## Documents and search

`doc get <key>` fetches a document by key; `doc get --id <n>` fetches one by
its numeric id (`GET /v1/documents?id=<n>`, `404 not_found` when absent,
`400 invalid_document_id` for a malformed id). `GET /v1/documents` lists
metadata without bodies in key order; `after_id=N` pages by id instead
(`id ASC`, `id > N`) and adds `next_after_id` (null at the end), which
`doc list --after-id N` sends. `GET /v1/changes?task=N` pages the same way
(`changes show --task N --after-id N`);
`GET /v1/changes/unreconciled?after_id=N`, `GET /v1/placements?after_id=N` and
`GET /v1/bench/reps?after_id=N` do too (`placements list --after-id N`). A
request without `after_id` keeps the order and body it had before the cursor.
A cursor walk sees the rows committed when each page is read: a row whose
INSERT commits after a later id was already paged past is not revisited, so a
reader that must catch such a late commit walks again from `after_id=0`. That
is the contract of the repo's other `after_id` lists too (tasks, comments,
relay events, chat, yt ops).
`GET /v1/search` treats a
bare-number or `#<n>` query as a document-id lookup — the exact match leads the
page and a missing id returns an empty result set, the same way `--scope tasks`
resolves task ids. Search pages default to 20 rows (hard cap 100, `tasks` scope
50); a page cut at the cap marks every row `truncated: true` rather than
presenting a partial set as complete. (The checkpoint search, `ctx`, was removed:
`scope=ctx` is refused.)

## Relay events

Relay events persist worker completion, escalation, and join reports before a
hub delivers them to an owner lane. Clients use `POST /v1/relay/events` to
append an event, `POST /v1/relay/events/{id}/delivered` with
`{"machine":"host-a","pane":"w1:p1"}` to record delivery, and
`GET /v1/relay/events?undelivered=1&lane=lane-a` to find work still awaiting
delivery. Omitting `lane` lists every lane; `undelivered=1` (or `true`) is for
recovery workers that must only retry events without a recorded delivery. The
additive `kind` parameter selects one supported kind, and `after_id` is an
exclusive durable-ID cursor; use the last returned ID as the next `after_id` to
advance through a recovery backlog without repeating an earlier page.

For the job kinds — `job.completed`, `job.escalate`, `job.joined`,
`job.lost`, and `job.revoked` — the idempotency key is
`(kind, job_id, epoch, report_path, reason)`. A first append returns 201; a
duplicate returns 200 with the same event ID. `attempts` starts at zero and
increases once for every duplicate receipt, so it measures duplicate receive
attempts rather than successful deliveries. Panewire sends the durable job
event filename as `event_id`; job kinds store it, but deduplication still
uses the five-field key, never that producer filename.

`lane.event` is a directly addressed, durable lane notification. Its required
fields are `kind: "lane.event"`, `owner_lane`, `event_id`, and `text`; its
idempotency key is `(owner_lane, event_id)`. `owner_lane` is the destination
lane, not a parent-routing hint. `text` must be nonempty and contain no NUL
or C0/C1 control characters (including tab, CR, and LF). The relay stores the
full text; presentation layers may show its head on a typed line.
Job event kinds reject a nonempty `text`; their `event_id` is a stored
producer label rather than a deduplication input, so the two idempotency
families stay unambiguous. As with job events, duplicate lane-event
posts return the first writer's original row, increment `attempts`, and never
change `delivered_at`.

## Operator chat

Desk sessions post operator-facing final answers and questions; operators post
answers in the browser. The single conversation ID is `operator-desk`. This
service owns persistence; the chat screen lives in the hub.

`POST /v1/chat/messages` accepts `conversation_id`, `author`, `body`,
`source_channel`, `origin_event_id`, `origin_timestamp`, `questions` (desk
objects with `id`, `lane`, `body`), `question_ids` (operator reply targets),
and `processed_question_ids` (desk's explicit resolutions). A desk post
commits its body, question upserts, posted and resolve relations, and processed
transitions in one transaction. An operator post commits its body and reply
relations in one transaction. Every referenced Q must belong to the
conversation. Replies and delivery never resolve a Q. Each message response
and list row carries `question_relations` with a durable `question_text`
snapshot, plus the conversation, source, and original event fields. Lists are
ordered by server insertion ID; original timestamps do not reorder rows.

The event key is `(conversation_id, source_channel, origin_event_id)`. A
semantic replay returns the prior row with HTTP 200; a different body, author,
question post, reply target, or processed target on that key returns HTTP 409
before any Q mutation. A new event ID creates a new row even if the text is
identical. New web and hook clients must send an event ID. Legacy clients may
omit the new fields: they get conversation `operator-desk`, source `legacy`,
and a fresh row per request. The complete JSON request is limited to 68 KiB;
within it, the body and each question body have a 64 KiB field limit.
Secret-shaped content is rejected without echoing it.

`PUT /v1/chat/questions/{id}` (or `POST /v1/chat/questions` with the ID in the
body) still upserts by producer Q ID. Question upsert and list rows include
`conversation_id`. `GET /v1/chat/questions?conversation_id=&lane=&state=&after_id=&limit=`
pages by full Q ID. `GET /v1/chat/questions/{id}` returns one authenticated
question or 404, so a reply can validate a question outside the recent page.
`POST /v1/chat/questions/{id}/transition` still explicitly
resolves or withdraws a pending Q.

Operator messages start `stored`; `POST /v1/chat/messages/{id}/delivered` or
`/{id}/failed` changes their relay state. Desk messages start `not_sent` and
cannot use those transitions. `GET /v1/chat/messages?conversation_id=&author=&undelivered=1&after_id=&limit=`
pages by message ID; `undelivered=1` includes only stored operator rows. Daily
retention prunes resolved or withdrawn questions and delivered operator rows
older than one year, at most 1000 per table per run. It preserves desk rows,
pending questions, and stored or failed operator rows. Relation snapshots
survive Q pruning until their message is pruned.

Migration defaults older rows to the single conversation and `legacy`
source, retaining their bodies. It backfills an older reply relation only when
a durable `lane.event` relay row explicitly identifies both the chat message
ID and Q; otherwise the relation list is empty. It never invents a desk body.
Deploy this store before the new hub and hook. Old clients keep using legacy
mode; newer clients must treat an older store's rejection of the extended
request as a visible incompatibility and keep their pending posts for retry.

## Attachments (S3-compatible object storage)

Attachments are immutable, content-addressed private S3-compatible objects.
Configure `HK_S3_ENDPOINT`, `HK_S3_BUCKET`, `HK_S3_ACCESS_KEY_ID`, and
`HK_S3_SECRET_ACCESS_KEY` to enable them. `HK_S3_REGION` defaults to `auto` and
`HK_S3_BUCKET_LOOKUP` defaults to `path`, preserving R2 behavior; lookup may
also be `virtual`. OCI Object Storage uses
`https://<namespace>.compat.objectstorage.<region>.oraclecloud.com`, requires
`HK_S3_REGION` to match the endpoint region, and uses path lookup. When any
required setting is absent, only attachments are disabled; documents
continue to work.

The OCI per-object ceiling is 50 GiB (single PutObject). The default safety limits are a 50 GiB configured object maximum, 9 GB of storage still in the object store (archived and hot-deleted bytes no longer count, hk 6570; the tenancy refused puts at about 10.1 GB on 2026-11-19) — pending direct-upload bytes count against it when an upload begins — 800,000 monthly writes, and 8,000,000 monthly reads. Body-carried uploads and text direct uploads complete through a 256 MiB buffered-completion fuse (one quarter of the 1 GiB Handoffkeep container memory limit) that holds the verified object in memory; the secret scan needs the whole body, so text cannot stream. Larger non-text direct uploads complete by streaming instead: size and sha256 are checked while the staged object is copied to a private holding object, which is then promoted to the content key, so they reach the 50 GiB ceiling without buffering. Set the corresponding
`HK_ATTACH_*` variables to positive values to adjust them. Text attachments
are secret-scanned, MIME is sniffed and allowlisted, and dump/archive filename
extensions are rejected. Objects are never made public.

`HANDOFFKEEP_ATTACH_ARCHIVE_MODE` (read at serve start, default `off`) governs
archiving a blob once every task that refers to it is closed — merged,
deployed, completed, dropped or duplicate — and the latest close is at least
the grace old (seven days unless `HANDOFFKEEP_ATTACH_ARCHIVE_GRACE` sets a
Go duration of at least `1h`, read at serve start). `off` refuses the archive
route; `record` records the verified archive location and keeps the hot copy
(the canary); `on` records it and then
deletes the hot object. A failed delete is logged as
`attach.archive.hot_delete_failed` and retried by the next archive call for that
sha. `GET /v1/attachments/archive-candidates?limit=&after=` pages what may be
archived (ordered by sha, already-archived blobs excluded) and
`POST /v1/attachments/{sha}/archive` with `{"location","size_bytes","sha256"}`
records one verified copy; a repeat with the same location answers the recorded
result. A blob with another ref kind, or named by an open decision's options,
is never a candidate. An archived blob answers 410 `attachment_archived` with
its `sha256` and `location` on the download, and the MCP and console reads say
where it is. The rule, layout and slices are in
`design/2026-11-16/hk-attachment-archive`, under
`decision/2026-11-09/hk-file-gateway`.

`HANDOFFKEEP_ATTACH_RESTORE_HOLD` keeps a fetched attachment hot for `168h` by default (Go duration of at least `1h`, checked at serve start).

```bash
handoffkeep attach put image.png --task 42
handoffkeep attach get SHA256 -o image.png
handoffkeep attach list --doc jobs/example/brief.md
handoffkeep attach usage
```

`attach migrate` copies every object from one environment prefix to another,
checks the source and target size and SHA-256 against the content address, and
records the target endpoint and bucket for each verified object. It keeps the
source objects. Attachments already archived out of the hot store (their
`hot_deleted_at` is set) are skipped and counted as `skipped_hot_deleted`: the
hot-bytes fuse counts only hot rows, so a migrated copy would sit outside it. A
prefix such as `OCI` reads `OCI_S3_ENDPOINT`,
`OCI_S3_REGION`, `OCI_S3_BUCKET`, `OCI_S3_ACCESS_KEY_ID`,
`OCI_S3_SECRET_ACCESS_KEY`, and optional `OCI_S3_BUCKET_LOOKUP`.

```bash
handoffkeep attach migrate --from HK --to OCI
handoffkeep attach migrate --from HK --to OCI --apply
```

`attach archive` copies attachments whose every referring task is closed into
the Drive archive mount, verifies each copy by size and sha256, writes the
task manifests and records the location with hk. It is a dry run unless
`--apply` is given; `handoffkeep attachments archive` is the same command. See
`docs/attachment-archive.md` for the folder rule, the manifest and the mode.

```bash
handoffkeep attachments archive --root <archive-root>
handoffkeep attachments archive --root <archive-root> --apply
```

HTTP clients use raw `PUT /v1/attachments` with `X-HK-Name`, `Content-Type`,
and optional `X-HK-Ref` (`document:<key>`,
`memory:<agent>/<name>`, or `task:<id>`). Remote MCP clients use the
`attachment_put` tool instead: base64 `content_base64`, `name`, optional `mime`
and `ref`, at most 10 MiB raw. Larger files need the direct-upload tools,
which the server enables with `HK_ATTACH_DIRECT_UPLOAD`; binary files then
complete by streaming up to the per-file limit, while text files stay capped
at 256 MiB because the secret scan buffers the body — a larger text begin is
refused with `upload_completion_buffer_limit_exceeded`. It returns the `sha256`, `size_bytes`, `mime`,
`ref`, a stable `reference` (`hk:attachment/<sha256>`) for records to store, and
a `lookup_path`, never a signed URL. Direct upload is **off** unless `HK_ATTACH_DIRECT_UPLOAD=1` is set. Enable it only after the real-bucket negative test passes on the target store: an oversized PUT to a presigned URL must be refused. `HK_ATTACH_STAGING_CAP_BYTES` (default 9 GB, the storage fuse) and `HK_ATTACH_STAGING_CLIENT_CAP_BYTES` (default 2.25 GB, a quarter of it) bound the declared bytes of uploads still charged to the budget; pending bytes also count against the storage cap at begin, so a begin over it is refused with `attachment_storage_cap`. An upload stays charged until its staging object is confirmed absent and its presigned URL has expired; completing or refusing it does not release the charge. A begin over either staging budget is refused with `attachment_staging_cap`. Large files can skip hk entirely with a direct upload: `POST /v1/attachments/uploads` (MCP `attachment_upload_begin`) checks the declared name, type, size, sha256 and ref and returns a presigned PUT for a staging object; the client PUTs the bytes there, then `POST /v1/attachments/uploads/{id}/complete` (MCP `attachment_upload_complete`) checks size, sha256, type and secrets, then stores them under the same content key as `PUT /v1/attachments`. The server checks size, sha256, type and secrets whatever the declaration said. The presigned PUT signs its Content-Length where the store honours signed headers. The stored object is written from the bytes hk verified, so a later overwrite of the staging object cannot change it. A completed upload is idempotent, and concurrent completions register one attachment. A completion claims the upload row and refreshes its lease while it runs, so a stalled claim can be reclaimed and retried without the stale completion moving the row. The signed URL is a secret for one object: it appears only in the begin answer, so do not log it. A refusal is final and deletes the staging object. Staging objects that are never completed are swept hourly. `GET /v1/attachments/{sha}` streams through the
service; add `?presign=1` for a ten-minute private URL. `/v1/usage` and
authenticated `/metrics` expose the local fuse counters. `/metrics` also
reports, per authenticated client, the CLI revision from its last
`User-Agent: handoffkeep/<rev>` request
(`handoffkeep_client_revision_info{client,rev} 1` and
`handoffkeep_client_last_seen_seconds{client}`). This is process memory: a
restart forgets it until each client calls again. The server logs
`api.client_revision client=... rev=... prev=...` when a client's revision
changes (including its first request after a restart).

`/metrics` also reports the YouTrack write outbox from the database: open ops
per state (`handoffkeep_yt_write_ops_open{state}` for `prepared`, `dispatched`
and `remote_unknown`), the age of the oldest open op of each state
(`handoffkeep_yt_write_oldest_open_age_seconds{state}`, from `created_at`, or
from `dispatched_at` for a dispatched op), open ops sent more than once
(`handoffkeep_yt_write_ops_retrying`) and open ops checked again
(`handoffkeep_yt_write_ops_reconciling`). The alert rules that read them are in
`deploy/observability/grafana-alert-rules.json`; `deploy/observability/README.md`
says how they, the scrape job and the Grafana board are applied.

`/metrics` also reports process-memory HTTP request series, written after the
existing series:

- `handoffkeep_http_requests_total{method,route,status}` — request count; the
  status is the numeric response code.
- `handoffkeep_http_errors_total{route,status,code}` — status 400 and above;
  `code` is the `error` value of the JSON error body, `none` when there is
  none.
- `handoffkeep_http_request_duration_seconds` — histogram with the `route`
  label only, buckets 0.05, 0.1, 0.25, 0.5, 1, 2.5, 5, 10 and +Inf, plus `_sum`
  and `_count`.

Labels are bounded: `route` is the static mux template (never a path with ids;
no match is `unmatched`), `method` is the canonical method or `OTHER`, and
`code` must match `^[a-z][a-z0-9_]{0,63}$` or becomes `other` (a new code after
200 distinct codes also becomes `other`). No client name, task id, query or
body text is a label. Every request on every listener (`/v1`, `/ui`, `/mcp`) is
recorded with Sentry and OTLP on or off; `/healthz`, `/readyz` and `/metrics`
are not. A handler that panics (other than `net/http`'s deliberate
`http.ErrAbortHandler` abort, which keeps its response status) is recorded as
status 500 and the panic keeps going to the existing handling; a streaming
response is recorded once, when the handler returns. The series are process
memory and reset on restart.

The normal listeners still serve authenticated `GET /metrics` (401 without a
bearer token). A separate metrics listener answers only `GET /metrics` without
a token and 404 for everything else. Its address is
`HANDOFFKEEP_METRICS_LISTEN`: unset derives the host of `--listen` with its
port plus 1000; `off` leaves no listener; any other value must be a loopback
`host:port` (the same rule as `--listen`), else startup fails. With `--listen`
port 0, or a derived port above 65535, there is no listener. It never listens
on the tailnet address, shuts down with the server, and sets a
`ReadHeaderTimeout`. A bind failure or the metrics server stopping later logs
`metrics.listen_failed addr=... err=...` and the main server keeps serving; a
metrics problem never stops a deploy. The metrics address must not be put
behind a public proxy: it serves without authentication.

## Container image


CI builds `ghcr.io/mgh3326/handoffkeep` — a single static binary on distroless,
running as nonroot — on every PR, and pushes it (tags: full commit SHA and
`main`) on each `main` push. Image contents, tag rules, the `vcs.revision`
verification command, and the environment-variable name list live in
[docs/image.md](docs/image.md). This pipeline produces the image only; the
deployment path is unchanged.

### Reopening a task

`handoffkeep tasks reopen <id> --reason "reverted after failed smoke"` calls
`POST /v1/tasks/{id}/reopen` with `{"reason":"reverted after failed smoke"}`.
Only a settled task (`merged`, `deployed`, `completed`, `dropped` or `duplicate`)
or an `icebox` task can be reopened, and it returns to `unstarted`. The
operation requires a non-empty reason, records the authenticated caller and
reason as an append-only transition audit event, and clears the claimant and
per-cycle `job_id`, `pr`, `head_sha`, and `report_path` refs. Previous values stay
in `task_events`. Disposition items cannot be reopened or claimed directly.
Generic transitions cannot leave a settled state. Existing protected task/job
authority fences also apply to reopen, which clears bindings; the operation does
not bypass protected enrollment. Reopened tasks appear in the
queue as `unstarted` and are eligible for claim/next, `researching` or `developing`
(with normal job linkage or an explicit no-job reason), `icebox`, `dropped` or `duplicate`. Historical merges remain
in the event log; deploy views use the latest merge of currently merged tasks.

### Returning a task whose PRs closed unmerged

`handoffkeep tasks return-closed <id> --reason "PR closed unmerged"` calls
`POST /v1/tasks/{id}/return-closed` with `{"reason":"PR closed unmerged"}`.
A task in `reviewing` whose implements changes are all closed (none open or
merged) returns to `unstarted`, clearing the claim and per-cycle refs as reopen
does, with the reason appended to the transition note. The operation requires a
non-empty reason and records the authenticated caller. A task with an open or
merged implements change, or not in `reviewing`, is left unchanged and the
response carries `returned:false` with `task`.
