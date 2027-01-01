# MCP for ChatGPT (`/mcp`)

hk serves the MCP streamable HTTP transport at `/mcp`. ChatGPT connects to
`https://hk-mcp.robinco.dev/mcp` through Cloudflare Access with Managed OAuth,
so the operator signs in once and the origin receives a signed Access user
assertion. The existing bearer-token clients keep using the same route.

## Dots requests

Create a standalone hk request with `handoffkeep agents request --agent AGENT
--work draw|try|research|opinion --needs none|operator|mac --title TITLE
--body BODY`, optionally adding `--requester-lane L` and `--project P`.
The authenticated caller is the default requester lane. The equivalent API
is `POST /v1/dots/requests` with `title`, `body`, `requester_lane`, and
`project`. Pass `--idempotency-key` to retry a request without creating a
second task. The API accepts the same value as `idempotency_key`. Each request
that names its agent is a task in the `agent-requests` lane, and its
`target_service` says which agent. A request that names none is for dots and is
a task in the `dots` lane. A request's body is an hk document and its
`parent_lane` identifies the requester. A request cannot be moved to another
lane, and no task can be moved into `agent-requests`.

A request that names its kind of work (`--work`, API `work`) is refused before
it is written when the material of that kind is missing or cannot be opened.
`draw` and `opinion` need `keep`, `may_change` and an attachment or a cited
document; `try` needs an `address` or an attachment; `draw` and `try` need the
screen (`screen_commit` and `screen_date`), except a `CREATE_ASSET` made from
source material, and `opinion` needs it when an attachment is a picture or a
video; every work needs `needs`. Each attachment given, and each attachment
sha256 in the body, must be a finished upload that is not archived and that the
object store holds at its recorded size. An attachment hk does not hold is named
by its upload: one still uploading, or pending with its ticket valid, reads as
unfinished; a refused upload, or one whose ticket ran out, reads as refused or
expired, and `handoffkeep attach put` uploads it again. The refusal names every missing item
in Korean: 400 `request_material_missing`, or 503
`request_material_unchecked` when the object store does not answer. Attachments
given are linked to the request task. The facts are stored in the task's
`refs.work`, returned by `agent_inbox` as `work`, and written in Korean at the
top of the body. The API takes `work` as optional: a request without it is
stored as before.

A design request is filed with `--type CREATE_MOCKUP`, `CREATE_ASSET` or
`REVIEW_IMPLEMENTATION`. Its body must carry the policy template sections
`[목적]`, `[유지할 것]`, `[범위]`, `[제약]`, `[산출물]`, `[완료 기준]` and `[입력]`.
`[입력]` must name a commit SHA and the capture environment. `CREATE_ASSET`
may instead name the source material the asset is made from — an hk
attachment sha256 (64 hex characters), an `hk:doc` document key, or a
`원본:`/`source:` line that describes the material — and then needs neither.
Otherwise the request is refused. A refused request answers 400
`invalid_context` with a `reason` naming the rule that failed, and
`handoffkeep agents request` prints it after the code. The stored body carries
a `[유형]` line, after the work lines when the request names its work. Requests with no type (research, for example) take no
template. `dots adopt` may record the adopted Canva design with
`--canva-url` (an https canva.com design link),
`--canva-page` and `--canva-version`, for `accepted` or `partially_used` results only. A repeat of such an adoption without the Canva flags keeps the recorded design.

A request may declare that it ends in the operator's choice. Pass
`--option 'A|label'` once per option (one to six, keys `A`–`F`) and
`--option-attachment 'A|sha256[|caption]'` for the pictures and videos that
show an option (at most eight per option). The API takes the same values as
`options: [{"key": "A", "label": "…", "attachments": [{"sha256": "…",
"caption": "…"}]}]`. The declaration is validated when the request is filed —
every address must name an attachment hk already holds — so a RESULT is never
refused because of it. A request with no declaration behaves as before.

On a declaring request, RESULT records the result as usual and opens the
operator's decision on the task in the same transaction: the declared options
with their materials, the RESULT document as the decision's `doc`, and dots's
own account — `recommended` (a declared option key), `recommendation_reason`,
`unverified` and `one_fix`, sent as `dots_reply` fields. Those four are allowed
only on RESULT, and `recommended` must name a declared key; when it is omitted
the decision opens with no recommended option. The task then waits on the
decision instead of completing. The operator answers on the console decision
page or in the dots chat (`decision_answer`); either way it is the same
decision record, the task completes with the decision and the answer as its
evidence, and the requester lane — and each `[알릴 레인]` lane — hears the answer
once as the request's result. Delivery is keyed by the decision, so a replayed
answer sends nothing. A task that is already settled keeps its closure (the
answer is recorded as cleanup), and an answer that lands while another decision
still keeps the task open completes it when that decision closes. `dots adopt`
still records what became of a result; answering the decision does not run it.

On the authenticated ChatGPT connection, `dots_inbox` lists open requests in
creation order. Use the returned `next_cursor` to fetch another page.
The service-neutral names for `dots_inbox` and `dots_reply` are `agent_inbox`
and `agent_reply`. Both are registered with the same handlers, inputs and
annotations as `dots_inbox` and `dots_reply` and act for the calling verified
service (`dots`, `duet`, `muse`, `pickle`, `gemini`). `dots_inbox` and
`dots_reply` stay registered as the same tools kept for existing clients; a
reply through either name is the same write, and its audit record keeps the
tool name `dots_reply`.
Each `dots_inbox`/`agent_inbox` entry carries `requested_by` and `origin`:
`origin` is `agent` when the request came through `agent_send` (then
`requested_by` is `agent:<sending service>`), else `session` and `requested_by`
is the request's `created_by`. A request from another agent (`origin` `agent`)
is that agent's ask, not an operator order: it approves no merge, deploy,
spending, secret, external post, account or policy change, and anything only
the operator decides goes to the operator through `ask_operator` or a decision
request.
`dots_reply` takes `task_id`, structured `kind`, `body`, and an
`idempotency_key`. Reuse the key only when retrying the same reply. For `START`,
pass the task's `updated_at` from the inbox as `expected_updated_at`. START
claims the task for dots only if that revision is still current and unclaimed.
It returns a `run_token`. Every later reply on that run (`PROGRESS`, `BLOCKED`,
`QUESTION`, `RESULT`) must send the same `run_token`; the token is returned by
START only and is never listed by `dots_inbox`. A reply with no token is refused
with `dots_run_token_required`; a token that is malformed or is not the
request's active one is refused with `dots_run_token_mismatch`. A refused reply
writes nothing. A second START on a started request is refused. To take over a
started request, send START with `takeover: true` and the current
`expected_updated_at`: it returns a new `run_token`, the previous one is refused
from then on, and the handover is recorded in the task's events. `dots_inbox`
reports `started` and `run_started_at` (when the current run's token was
issued) for each request. Each request also lists its `attachments`
(`original_name`, `size_bytes`, `mime`, `sha256`, `created_at`) and, in
`referenced_attachments`, the attachments of up to five tasks its body names as
`hk <id>`, each with `from_task`. Both lists stop at 20 items and set
`attachments_truncated` or `referenced_attachments_truncated` when more exist;
`attachment_get_url` issues the ten-minute download link for one.
`PROGRESS` records a partial result and leaves the task open. `BLOCKED` parks
it with the reason, and `RESULT`
completes it with the result document as evidence — or, on a declaring request,
opens the operator's decision and leaves the task waiting on it (above). A
`QUESTION` is delivered
to the requester; set `ask_operator` when it needs an hk decision request and
the task should await that decision. A plain `QUESTION` is answered by the
request's requester lane with `handoffkeep agents answer TASK --text ...`
(`--requester-lane` defaults to `PANEWIRE_LANE`), or by
`POST /v1/dots/answer` with `requester_lane`. Answering closes the question
once: a second answer is refused with `no_open_dots_question`, and another
lane is refused with `task_conflict`. With more than one question open the
answer must name its target with `question_id` (`--question-id`, the reply's
`id` in `dots_inbox`); without one it is refused with
`dots_question_ambiguous`. `dots_inbox` shows the answer on the question it
closed. RESULT, BLOCKED, and QUESTION also create
a result document, result record, and lane notification. START creates only a
comment and the claim. PROGRESS creates a document, comment, and notification,
but no `dots_results` row, which records RESULT, BLOCKED and QUESTION only. Replies are
attributed to the authenticated operator.

The result's `source` is `hk`, or `linear` for a row the retired Linear
webhook recorded before hk 4425.

The request's requester lane cancels its own request with `handoffkeep agents
cancel TASK --reason REASON`, or `POST /v1/dots/requests/{id}/cancel` with
`requester_lane` and `reason`. A comment does not cancel a request: the task
settles as `dropped` (category `canceled`), the reason is recorded as its
closure evidence, the request leaves `dots_inbox`, and later `dots_reply`
calls on it are refused as on any settled task. `requester_lane` is
self-asserted, exactly as on create: it must name the request's `parent_lane`,
and the authenticated client is recorded as the transition's actor. Another
lane answers 409 `task_conflict` with a `reason` naming the rule. A retried
cancel of an already dropped request answers 200 with the request, and the
cancel supersedes the request's run token. A cancel without a reason, or on a
task that is not an hk dots request, answers 400 `invalid_context` with a
`reason`.

`HANDOFFKEEP_DOTS_REPLY_WRITES` controls replies. It defaults to `off`, which
leaves `dots_inbox` available and makes `dots_reply` return
`dots_reply_writes_disabled`. Set it to `on` to enable replies, or to `off`
to stop them again.

### `agent_send` — a service sends a request to another service

`agent_send` lets a verified MCP service file a request addressed to another
service. The caller must carry a verified service identity (`Service`); a
caller without one is refused with `service_required`. Inputs are
`target_service` (required, one of `dots`, `duet`, `muse`, `pickle`,
`gemini`), `project` (required), `title` (required), `body` (required),
`idempotency_key` (required, at most 128 bytes with no NUL byte) and optional
`docs` (up to 20 document keys, the same rules as `DotsRequestInput.DocKeys`).
There is no `options`, `requester_lane` or `type` input: `Type` stays empty
and the body is stored as given.

Refusals: `service_required` when the caller has no verified service;
`agent_send_self` when `target_service` is the calling service;
`agent_send_unknown_project` when no `task_projects` row is named `project`;
`agent_send_limit` when the sending service already holds 10 open requests it
sent (a settled request no longer counts); `agent_send_hop_limit` when the
calling service holds a started open request that another agent sent it (the
second-hop refusal: it may send again once that request settles); and
`agent_send_rate_limit` when the sending service already sent 20 `agent_send`
requests in a rolling 24 hours. An unknown `target_service` is the existing
`invalid target service` refusal. All three checks run inside the locked
transaction, after the idempotency replay check, so a replay is never refused
by a limit and never counts toward the rate limit. Nothing is written on any
refusal.

The sending service is recorded as the requester in the immutable
`tasks.created_by` column as `agent:<service>`; the previous release keeps
that column on every transition, so it survives blue-green and no migration
is needed. The request's requester lane (`parent_lane`) is the project's owner
lane: its `design_lane` when set, else `operator-desk`. That owner lane hears
the request's `QUESTION`, `RESULT` and `BLOCKED` notices and is the lane that
may answer a `QUESTION`. The target service still starts the request itself
through `agent_inbox`/`dots_inbox`; a request addressed to another service
does not appear in the sender's inbox.

The idempotency key is scoped to `agent:<caller service>`, so keys never
collide across services or with actor-scoped `dots request` keys. The same
key with the same input returns the first task with `replayed: true` and
writes nothing (no audit row, no notice); the same key with different input
is refused with `idempotency key was already used with different input`. A
created request writes one `mcp_write_audit` row with tool `agent_send` and
the service label as author, in the same transaction as the task and its
owner-lane notice.

The result carries `task_id`, `target_service`, `requester_service`,
`requester_lane`, `lane` and `replayed`. The sending service reads the outcome
with `task_get` or `task_comments` on the returned task id.

## Documents cited by a task

A document has one binding: the task that owns it (`documents.task_id`). A task
can also cite a document it does not own by reference, so several requests can
check one living document, such as a schema document, without rebinding it
(hk 6125). A reference is a row in `task_doc_refs`; the binding is unchanged.

- `handoffkeep agents request ... --doc KEY` (repeatable, at most 20) records a
  reference on the request task in the same transaction as the task. The
  request's API field is `docs`. A key with no stored document refuses the whole
  request with 400 `doc_not_found`; no task is created.
- `handoffkeep tasks doc-ref add TASK --doc KEY` records references on an
  existing task. `tasks doc-ref rm TASK --doc KEY` drops one, and
  `tasks doc-ref list TASK` reads them.
- The API is `GET /v1/tasks/{id}/doc-refs`, `POST /v1/tasks/{id}/doc-refs` with
  `{"doc": KEY}` (201 when new, 200 when it already existed), and
  `DELETE /v1/tasks/{id}/doc-refs?doc=KEY`. An unknown task is 404 `not_found`;
  an unknown document is 400 `doc_not_found`.
- A reference whose document is later removed is not listed.
- The task page in the console lists bound documents, then referenced ones
  marked 참조. Each one opens the document view.

There is an MCP tool for references on a new request: `agent_send` takes
`docs` (at most 20 keys) with the same rules as the request API. `dots_inbox`
and `dots_reply` read and answer requests.

## Proxied hosts

cloudflared reaches the origin over loopback (`127.0.0.1:8800`) and forwards
the public `Host`, for example `hk-mcp.robinco.dev`. The MCP SDK's DNS
rebinding guard rejects a loopback request whose `Host` is not loopback, which
is meant for unauthenticated localhost servers; `/mcp` authenticates every
request before the SDK transport sees it, so `HTTPHandler` disables that guard
and a proxied request is decided by its credential alone. The temporary
cloudflared `httpHostHeader: localhost` workaround on the `hk-mcp` route is
therefore unnecessary once this build is deployed and can be removed.

## Credentials

A request authenticates with either credential:

- **hk bearer token**, unchanged: `Authorization: Bearer <token>`. The client
  id names the principal as before.
- **Cloudflare Access email assertion**: `Cf-Access-Jwt-Assertion` for the MCP
  application's audience. The origin verifies the signature against the team
  JWKS, requires RS256, issuer, audience, expiration and an allowlisted email.

Access **service-token** identities are not accepted on this path: they have no
email, and `/mcp` is an operator surface. The existing service-token path on
the `hk-api` hostname is untouched.

Any failure answers `401` with the body `{"error":"unauthorized"}` and
`WWW-Authenticate: Bearer`. hk does not serve OAuth protected-resource
metadata; Cloudflare's edge serves the OAuth discovery document for this
hostname.

## Short download links

`HANDOFFKEEP_FILE_LINK_ORIGIN` is empty by default. Set it to the https
origin that serves hk, for example `https://hk-files.example.com`, with no
path, query, fragment or user part. A bad value stops `serve` at startup with
an error naming the variable.

With the setting on, `attachment_get_url` returns a short link like
`https://hk-files.example.com/f/0123456789abcdeq`, valid for ten minutes.
The link needs no credential: the random token is the credential. `GET`
redirects to a fresh object-store download URL; `HEAD` answers the file's
content type and length without a redirect or an object-store call. The
object-store URL behind a `GET` is signed only for the whole seconds left on
the short link, never past ten minutes; the console's own downloads keep ten
minutes. At most 10,000 live links are held; when that table is full the tool
falls back to the ordinary object-store URL.

A malformed or altered token answers 404 `file_link_changed`; copy the link
again exactly. An unknown or expired token answers 404 `file_link_expired`;
call `attachment_get_url` again. An archived attachment answers only the
error code because the reader has no credential. Links live only in the serve
process's memory, so restarting hk ends every short link it has issued; links
issued after the restart are unaffected. On a 403 with "error code: 1010"
use curl -L or send your own User-Agent.

With the setting empty, `attachment_get_url` keeps returning the object-store
URL and `/f/` is not a route.

## Configuration

The Access credential is mounted only when all three settings are nonempty
after trimming whitespace. Incomplete configuration disables that credential
and leaves the bearer path working, the same fail-closed rule `/ui` follows.
Startup logs the state without the configured values:

```text
mcp.access enabled
mcp.access disabled reason=incomplete_config team_domain_set=false aud_set=true allowlist_set=false
```

| Environment variable | Purpose |
| --- | --- |
| `HANDOFFKEEP_MCP_CF_TEAM_DOMAIN` | Cloudflare Access team domain, for example `example.cloudflareaccess.com` |
| `HANDOFFKEEP_MCP_CF_AUD` | Access application audience tag for the MCP hostname |
| `HANDOFFKEEP_MCP_ALLOWED_EMAILS` | Comma-separated email allowlist admitted on `/mcp` |

The JWKS endpoint is derived as
`https://<team-domain>/cdn-cgi/access/certs`. RSA keys are cached for ten
minutes, and an unknown key ID triggers at most one refresh per minute, using
the same verifier as `/ui`.

## Cloudflare setup

The design session creates this after the change lands. hk only reads the
assertion.

1. Create a Cloudflare Access application for `hk-mcp.robinco.dev` and point
   the tunnel route at the existing hk server (`/mcp`). Leave `hk-api` and its
   service-token policy alone.
2. Add an Allow policy for the operator's email only.
3. Turn on **Managed OAuth** for the application. Access acts as the OAuth
   authorization server, including PKCE S256 and dynamic client registration /
   client-id metadata document handling, and issues the user JWT that reaches
   the origin.
4. Allow these redirect URIs (the dynamic-registration allowed list as it
   stands on 2026-12-11):
   - ChatGPT: `https://chatgpt.com/connector_platform_oauth_redirect`
   - ChatGPT: `https://chatgpt.com/connector/oauth/*`
   - Claude (Duet): `https://claude.ai/api/mcp/auth_callback`
   - Google: one user-bound custom-MCP redirect on
     `oauth-redirect.googleusercontent.com`
   `allow_any_on_localhost` and `allow_any_on_loopback` are on, so a local MCP
   client can register too.
5. Set the three `HANDOFFKEEP_MCP_*` variables on the server and restart.

No Worker OAuth proxy is needed, and hk serves no authorization-server or
protected-resource metadata itself.

## Identity and attribution

An Access identity becomes the principal `operator:<email>` with channel
`chatgpt`, so works written from ChatGPT are attributed like console writes:

- `task_comment` stores the author `dots` for a write through this channel. The
  principal `operator:<email>` and channel `chatgpt` are recorded in the
  `mcp_write_audit` row and in the response, so the record reads as dots while
  the operator's own console writes keep `operator:<email>`. 에이전트 주체의 댓글은
  작업 레인이 `discussion`일 때를 제외하고 소유 레인 `dots_note`를
  큐에 넣습니다. 요청(`agent-requests` 레인이나 `dots` 레인의 요청 포함)에
  단 댓글도 같은 노트를 큐에 넣습니다.
- `decision_answer` closes the request with actor `operator:<email>` and, on an
  ordinary request, provenance `operator_direct`. A request marked operator_only
  (`answer_policy` `operator_direct`, `human_only`, or a disposition item) closes
  through dots only when the answer names the operator: `provenance`
  `operator_decided`, `operator_quote` with the operator's verbatim words, and
  `decision_ref` with the exact `request_id`. The resolution then keeps channel
  `dots` and provenance `operator_decided` (a relayed answer, not the verified
  path); without the words, or with a ref that binds another request or
  revision, the answer is refused (`operator_only_decision` or
  `provenance_ref_mismatch`) and the refusal is kept as an attempt. A
  disposition item is still answered only on the console.
- `task_intake` records `source=chatgpt` and `dots` as `created_by`; the tool
  response reports the exact `operator:<email>` principal and the `chatgpt`
  channel.

Every Access client — ChatGPT (dots), Claude Duet, and any later chat tool — is
recorded the same way, and nothing about the write branches on which client sent
it. The `client` label on `mcp_write_audit` is the first product token of the
request's own `User-Agent`, at most 64 bytes of `[A-Za-z0-9._-]` (anything else
is empty). It is **self-reported** and **not authenticated**: it can name
ChatGPT, Claude Duet or another client, but the author, channel, tools, limits
and refusals are identical whatever it says. Each write tool response carries
`client` and `client_source` (`self-reported user-agent, not authenticated`),
and a dots intake note ends with `(client <label>, self-reported)` when the
label is non-empty. Because the server is stateless, the client's `initialize`
`clientInfo` is not stored; one `mcp.client_initialize` log line names
`client_name`, `client_version` and `ua_label`, which is how a label is mapped
to a client.

Decision answers record the actual MCP route: `mcp` for bearer callers and
`dots` for the verified ChatGPT Access channel. A human-only request is refused
to a bearer caller and closes on a verified operator path or on a dots answer
that carries the operator's words and the exact request id.

## Services

요청은 `target_service`로 라우팅되며 각 에이전트의 받은편지함에는 해당 에이전트에
배정된 요청만 표시됩니다. `target_service`를 생략한 기존 요청은 `dots`가
받습니다.

| Service | Connector |
|---|---|
| `dots` | ChatGPT connector |
| `duet` | Claude app connector |
| `muse` | Chat-client connector |
| `pickle` | Chat-client connector |
| `gemini` | Gemini connector |

The server identifies the service from the assertion's verified audience.
An assertion must carry exactly one configured audience.
`HANDOFFKEEP_MCP_CF_AUD` configures the audience for `dots`.
`HANDOFFKEEP_MCP_CF_AUD_DUET`, `HANDOFFKEEP_MCP_CF_AUD_MUSE`,
`HANDOFFKEEP_MCP_CF_AUD_PICKLE` and `HANDOFFKEEP_MCP_CF_AUD_GEMINI` configure
the other services; an unset variable leaves that service off.
If two services are configured with the same audience, the server enables
only the primary audience for `dots`.

To register a service:

1. Add its constant and list entry in `internal/store/mcp_services.go`.
2. Create its Cloudflare Access app on its own hostname with the same policy
   and Managed OAuth settings as the existing MCP app.
3. Set `HANDOFFKEEP_MCP_CF_AUD_<SERVICE>` on the server, with the service
   name in uppercase.

## Tools

Read tools set `readOnlyHint: true`. Write tools set `readOnlyHint: false` and
`destructiveHint: false`. `task_update` can change a task's state, lane,
priority and labels; the other write tools add decision or comment records,
file tasks, or attach files.

Every tool whose input names one task accepts both `id` and `task_id`: a tool
documented with `id` also accepts `task_id`, and one documented with `task_id`
also accepts `id`. Given both with different values the call is refused with
`id and task_id differ`; given both equal it proceeds; given neither, the
tool's existing missing-id error stands. Output fields do not change, and an
`id` naming something other than a task (a request id, a document id or an
attachment id) is untouched.

| Tool | Kind | Arguments | Result |
| --- | --- | --- | --- |
| `task_search` | read | `query`, optional `state`/`lane`/`project`, `limit` ≤ 50 | Task summaries for words in the title, body or comments, including Korean translations ([What search reads](#what-search-reads)) |
| `task_show` | read | `id` | Title (with `title_ko` when present), state, priority, lane, project, `refs.pr`, last 20 comments, last 10 events |
| `task_get` | read | `id` | One task in full: body, state, priority, kind, lane, project, area, `claimed_by`, `refs`, parent, children, relations and blockers, `project_owner`, translations, YouTrack link, timestamps, `console_url`, `attachments`, `external_links`, `field_sync`, `field_sources`; comments and events are a five-item preview |
| `task_list` | read | optional `state`/`lane`/`project`/`milestone_id`, `limit` ≤ 100, `cursor`, `updated_since` | Task summaries; paged calls also carry `next_cursor` |
| `task_comments` | read | `id`, optional `cursor`, `limit` ≤ 100 | One page of comments, oldest first, with `next_cursor` and `has_more` |
| `task_events` | read | `id`, optional `cursor`, `limit` ≤ 100 | One page of events, oldest first, with `next_cursor` and `has_more` |
| `task_context` | read | `id` | One-call context bundle: `task` (the full `task_get` payload), `open_decisions`, `answered_decisions`, `decision_attempts`, `documents` bound to the task, `changes` (the task's mergewake change/PR rows), `field_sources`; each `external_links` entry carries `access` (`stored`) |
| `changes_since` | read | optional `cursor` or `since`, `limit` ≤ 100 | One page of the change feed: `items`, `next_cursor`, `max_cursor`, `has_more` |
| `decisions_pending` | read | none | Open structured requests with question, options (each with its `attachments`: `sha256`, `caption`, `mime`, `original_name`), `recommendation_reason`, `unverified`, `one_fix`, `question_ko`/`options_ko` when fresh (`options_ko` carries each option's key and translated label only; media and the recommendation are read from `options`), and state |
| `decisions_history` | read | optional `cursor`, `limit` | Closed structured requests plus session decisions with reading, verbatim quote, decision time and ground links; each closed request carries the same option attachments, `recommendation_reason`, `unverified` and `one_fix`. One `next_cursor` pages both lists. A cursor issued before session decisions were paged carries only the task position, so the session list restarts at its newest record once (bounded by `limit`, self-corrects on the next cursor) |
| `operator_attention` | read | none | Counts and bounded items for open decisions and tasks awaiting a decision or stalled |
| `decision_answer` | write | `request_id`, `option` or `text`, optional `note`, optional `idempotency_key`, and on the dots channel optional `provenance`/`operator_quote`/`decision_ref` for an operator-only request | Store result with channel `mcp` or `dots`; an operator-only request refuses a dots answer that lacks the operator's words and request id, keeping the refusal as an attempt; an already answered or stale request returns its error code |
| `decision_answer_batch` | write | `request_ids` (1 to 20 distinct ids), `option` or `text`, optional `note`, optional `idempotency_key`; no `provenance`, `operator_quote` or `decision_ref` | One result per request id in input order: `{"request_id", "ok": true, "result", "task": {"id", "state", "console_url"}}` or `{"request_id", "ok": false, "error"}`, plus `answered` and `refused` counts. Each item goes through the same `decision_answer` path and writes its own `mcp_write_audit` row as `decision_answer`; one refusal does not stop or roll back the others. With `idempotency_key` K, request R uses key `K/R`, so a retry replays each item's first result without new audit rows. `K/R` must be at most 128 bytes for every request id or the whole call is refused before any item is answered. An `operator_only` request gets the same refusal as `decision_answer` without provenance and stays open; answer it with `decision_answer` and the operator's words |
| `task_comment` | write | `id`, `body`, optional `idempotency_key` | 추가된 댓글, 작성자, `replayed` (같은 키를 다시 쓰면 처음 만든 댓글 반환). 에이전트 댓글은 작업 레인이 `dots` 또는 `discussion`일 때를 빼고 소유 레인 알림을 큐에 넣음 |
| `task_intake` | write | `title`, `body`, `project`, optional `lane`, optional `discussion`, optional `idempotency_key` | triage 작업, `created`, 접수 전 찾은 중복 후보. 같은 키를 다시 쓰면 처음 접수한 작업 반환. `discussion: true`는 레인을 `discussion`으로 만들고 소유 레인 알림을 큐에 넣지 않음. 생략하거나 false면 기존 접수 레인과 알림 동작을 유지 |
| `task_update` | write | `id`, `expected_updated_at`, `idempotency_key`, one or more of `state`, `lane`, `priority`, optional `note` | `changed`, the new `revision`, `replayed`, `console_url` and `youtrack_sync`; a stale revision returns `revision_conflict` and writes nothing |
| `decision_ask` | write | `task_id`, `idempotency_key`, `question`, `options`, `default_action`, optional `answer_policy`, `human_only`, `block` and the other `tasks decision-request` fields | The recorded request id and whether it was a duplicate |
| `decision_record` | write | `key`, `lane`, `reading`, `quote`, `decided_at`, `grounds` | Verified Cloudflare Access operators only; bearer callers receive `operator_required`. The CLI uses the reserved `operator` credential. Same-key retries replay, changed content is refused |
| `task_order` | write | `task_id`, `words`, `idempotency_key`, optional `target_service` | The recorded order and whether it was a duplicate. Only an operator principal: the `operator` bearer, or an Access operator relaying the operator's words through dots (recorded unverified). Any other caller receives `operator_required`; a task past backlog, unstarted or triage is `order_task_started`; the same key with different words or target service is `order_key_conflict`. An order approves nothing and starts no worker |
| `task_order_ack` | write | `order_id`, `comment` | The acknowledged order; records `acked_at`, the acker and a task comment and clears the lane wait. A repeat returns the first acknowledgement; a withdrawn order is `order_not_open` |
| `attachment_list` | read | optional `ref`, `limit` (default 100, max 1000) | Immutable attachment metadata |
| `attachment_get_url` | read | `sha256` | Download URL valid for ten minutes: the short `/f/` link when `HANDOFFKEEP_FILE_LINK_ORIGIN` is set, else the private object-store URL; an archived attachment answers `archived: true` with its `sha256` and `location` and no URL |
| `attachment_read` | read | `sha256` | The file inline. `image/png`, `image/jpeg`, `image/gif` and `image/webp` come back as image content; one above 1.5 MiB encoded is downscaled to a 1600 px long edge and re-encoded (PNG, or JPEG q85 for a JPEG), a header declaring more than 40 megapixels is refused without decoding, and one that still does not fit is refused. `text/*`, `application/json`, and a generic type named `.md`/`.tsv`/`.csv`/`.txt` come back as text up to 256 KiB, cut at a UTF-8 boundary with a line naming the full size; bytes that are not UTF-8 are refused. Every other type, and every refusal, returns a text block naming `attachment_get_url`. An archived attachment answers `archived: true` with its `sha256` and `location` instead of content. Once the hot copy is deleted, uploading the same bytes with `attachment_put` or a direct upload restores it |
| `attachment_put` | write | `content_base64`, `name`, optional `mime`, `ref` | Upload one private attachment without a server path. Over HTTP the tool description lists the types the server accepts. WAV and MP3 are stored as `audio/wav` and `audio/mpeg` whichever common name is declared, and the bytes must be that format |
| `attachment_upload_begin` | write | `name`, `mime`, `size`, `sha256`, optional `ref` | Start a direct upload and return an upload id and presigned PUT URL |
| `attachment_upload_complete` | write | `upload_id` | Finish a direct upload and return attachment metadata |
| `attachment_put_from_path` | stdio write only | `path`, optional `name`, `mime`, optional `ref` | Upload a local file; this tool is not exposed over HTTP |
| `check_runs_list` | read | `project`, 선택 `number`, `limit` | `runs`에 실행 번호 내림차순으로 기본 20건, 최대 100건을 반환합니다. `number`가 있으면 해당 실행 한 건만 반환합니다. 같은 이름과 단위의 이전 수치와 변화량, 연결한 작업의 현재 제목 및 상태를 포함합니다. |
| `web_builds_list` | read | 선택 `game`, `state`, `latest`, `limit`, `after` | 웹 빌드 기록을 id 내림차순으로 기본 50건, 최대 100건 반환합니다. 더 있으면 `next_after`가 붙습니다. 주소는 돌려주지 않고 `has_address`와 `expired`만 알려 줍니다. [web-builds.md](web-builds.md) |
| `web_build_add` | write | `game`, `name`, `version`, `kind`, `repo`, `commit_sha`, `task_id`, `host`, `changes`, 선택 `address`, `sha256`, `size_bytes`, `expires_at` | 상태 `first`로 한 버전을 기록합니다. 같은 값을 다시 넣으면 `duplicate: true`, 다른 값이면 `web_build_conflict`, 쓰는 중인 주소면 `web_build_address_in_use`입니다. 주소는 저장만 하고 돌려주지 않습니다. 거절 본문은 `/v1`과 같습니다. |
| `web_build_set_state` | write | `id`, `state` | 상태를 바꿉니다. `down`은 되돌릴 수 없고(`web_build_down`) 주소를 지웁니다. |
| `milestones_list` | read | optional `project` | Milestones of one project, or of every project when `project` is empty, each with `tasks` counts: `open`, `blocked`, `merged`, `dropped`. Ordered by project, unfinished before finished, then `sort_order` and `id` |
| `projects_list` | read | none | Every project with `design_lane`/`effective_owner`, status and dates, open task counts by state, and `health` (in_progress, waiting, blocked, done, overdue counts; assignees; top blocked and overdue tasks) with `as_of` |
| `task_states` | read | none | The twelve states with category, terminal and claimable flags, allowed manual transitions and closure requirements |
| `agent_assignments` | read | optional `agent`, optional `limit` ≤ 50 | What each agent holds right now, with `as_of`: `services` is each MCP service (`dots`, `duet`, `muse`, `pickle`, `gemini` in that order) with its open requests oldest first (`id`, `title`, `state`, `project`, `created_at`, `started`, and `started_at` — the same started flag and active run token's issued time `dots_inbox` reports as `started` and `run_started_at`) and a group `count` plus `truncated`; `claimed` groups open (non-settled) tasks with a non-empty `claimed_by` by `claimed_by` (ordered by `claimed_by`, tasks by `updated_at` then `id`, each with `id`, `title`, `lane`, `project`, `state`, `job_id`, `updated_at`, `count`, `truncated`). `agent` narrows `services` to one service when it names one of the five, or narrows `claimed` to one `claimed_by` otherwise. `limit` caps entries per group (default 20, max 50); an unknown agent that matches nothing returns empty groups, not an error |
| `agent_inbox` | read | optional `cursor` (task id), `limit` ≤ 100 | Same as `dots_inbox` for the calling verified service (`dots`, `duet`, `muse`, `pickle`, `gemini`); each entry adds `requested_by` and `origin` (`agent` for an `agent_send` request, else `session`); `dots_inbox` is the same tool kept for existing clients |
| `discussion_turn` | write | `task_id`, `round` (1–3), `participants` (1–5 distinct MCP services), optional `note` | On an open `discussion` task, writes one comment beginning `Discussion-Turn: round=<N> participants=<a,b,c>` and then the optional note. The latest turn appears in `discussion_turns` in each named service's `agent_inbox` until that service comments on the task. No task, request, `dots_note`, or `agent_send` hop/rate limit is involved. Refusals: `service_required` without a verified service; `invalid_context` for a non-open discussion task, invalid round, participants or note |
| `agent_reply` | write | `id` or `task_id`, `kind`, `body`, `idempotency_key`, optional `expected_updated_at`, `run_token`, `takeover`, `ask_operator`, `recommended`, `recommendation_reason`, `unverified`, `one_fix` | Same as `dots_reply`; a reply through either name is the same write and its audit record keeps the tool name `dots_reply` |
| `agent_send` | write | `target_service`, `project`, `title`, `body`, `idempotency_key`, optional `docs` (up to 20 document keys) | The created task `task_id`, `target_service`, `requester_service`, `requester_lane`, `lane` and `replayed`; the sending service is recorded as the requester in `created_by` as `agent:<service>`, the project's owner lane (`design_lane`, else `operator-desk`) is the requester lane and hears notices and answers questions, the target service starts the request itself, and the sending service reads the outcome with `task_get` or `task_comments` on `task_id`. Refusals: `service_required`, `agent_send_self`, `agent_send_unknown_project`, `agent_send_limit` (at most 10 open requests per sending service), `agent_send_hop_limit` (the calling service holds a started open request another agent sent it), `agent_send_rate_limit` (at most 20 requests per sending service in a rolling 24 hours); nothing is written on a refusal or a replay |

Tasks in the `discussion` lane are outside the YouTrack mirror; after a task moves out, later writes and catch-up comments, including comments written while it was in `discussion`, are mirrored like any other task.

Lane-check notices (`lane_look` records the look that stops their repeat) list
task ids under these findings:

| Finding | Meaning |
| --- | --- |
| `order_unacked` | an order to this lane is not acknowledged |
| `blocker_landed` | a backlog or unstarted task's every blocker is settled |
| `kept_backlog` | a priority 1 or 2 backlog task older than 24h, with no open wait, decision request or claim |
| `triage_stale` | a triage task created over 24h ago; its notice carries the fixed exit hint |
| `room_to_run` | the lane has no started task with a live job while `kept_backlog` or `blocker_landed` is non-empty |
| `wait_cleared` | a task whose wait cleared since the lane last looked |
| `comments_blocked` | tasks that cannot take a comment now: not terminal, not in `discussion`, with a `yt_issue_intents` row older than 10 minutes or a `yt_task_bindings` row whose YouTrack project disagrees with the task's hk project mapping. Computed only when comments authority is `youtrack` and the comments and issues modes are on; the owner is the design lane of hk project `handoffkeep`, else `operator-desk`. Its notice carries `[fix: map the hk project with youtrack projects put, or move the issue]` |

`agent_inbox` keeps its existing `requests` items and adds a separate
`discussion_turns` list. Each item has `kind: "discussion_turn"`, `task_id`,
`round`, `moderator` (the service that wrote the turn comment), `comment_id`
and `created_at`. It is derived from task comments; writing any later comment
on the task clears that service's item, and a later turn comment replaces the
earlier turn for inbox purposes.

The parity matrix — every console write route, `/v1` route, CLI command and MCP
tool, with the MCP gaps grouped as follow-ups — is [parity.md](parity.md). The
console write routes in that matrix are enforced by a test in
`internal/parity`.

An `idempotency_key` is at most 128 bytes and contains no NUL byte. A write
refuses any other key with `invalid_mcp_write` before it writes anything. The
`dots_reply`/`agent_reply` `idempotency_key` is the exception: 1 to 512 bytes
with no control characters.

Every task result carries `console_url`
(`https://console.robinco.dev/ui/tasks/<id>`) and, when the task has a YouTrack
mirror, the readable YouTrack id and URL. Limits are clamped, not rejected:
`search_context` defaults to 20 and stops at 100; `task_search` stops at 50;
`task_list`, `task_comments`, `task_events` and `changes_since` stop at 100;
`list_documents` and `attachment_list` default to 100 and stop at 1000. A limit
below 1 uses the default.

`check_runs_list`는 예외입니다. `limit`을 생략하거나 0을 주면 20건을 조회하고, 1~100 범위를 벗어난 나머지 값은 거절합니다. `number`를 지정하면 1 이상이어야 합니다.

`web_builds_list`도 예외입니다. `limit`을 생략하거나 0을 주면 50건을 조회하고, 1~100 범위를 벗어난 값은 `/v1`처럼 거절합니다.

## What search reads

This is hk's own search (`task_search`, `search_context`, `/v1/search`, `tasks
search` and the console) on MySQL. A server set to
`HANDOFFKEEP_SEARCH_BACKEND=youtrack` answers `/v1/search`, `search_context`
and task search from YouTrack instead, by YouTrack's rules.

- Tasks: the title, the body (the document `body_doc` names) and each comment,
  each as written or in its Korean translation.
- Documents: the key and body. The bodies of automatic review prompts (keys
  `briefs/mwr-*` and `review/mwr-*`) are not searched; their keys are.
- Words: the query is split at white space and every word must be found, in any
  order and without regard to case. All words must be in one title, one body,
  one comment or one document. A query of more than 8 words is matched as one
  phrase. `%` and `_` are ordinary characters.
- Scope `all` returns tasks and documents in turn under one limit. A document
  whose key is the query comes first, as does an exact id.
- Documents are read newest first by id. When the 5 second limit
  (`HANDOFFKEEP_SEARCH_TIMEOUT`) ends first, the rows found are returned with
  `partial` and `timed_out`; with no row the search fails with
  `search_timeout`.

A PostgreSQL server differs: it also matches by full-text words, searches a
task body only in translation, searches review prompt bodies, has no 8 word
rule, orders documents by creation time and does not read them in ranges.

## Field ownership

`task_get` answers with `field_sources`, the canonical system for every task
data field in that response (hk:doc
`design/2026-11-07/youtrack-first-operator-ui`):

| Field(s) | Source |
| --- | --- |
| `id`, `title`, `body`, `body_doc`, `state`, `priority`, `kind`, `lane`, `project`, `area`, `claimed_by`, `created_by`, `refs`, `created_at`, `updated_at`, `started_at`, `completed_at`, `canceled_at`, `closed_at`, `parent`, `children`, `relations`, `blockers`, `project_owner`, `comments_preview`, `events_preview`, `console_url`, `attachments`, `external_links` | `hk` (the hk Postgres work record) |
| `comments_by_agents` (agent comments) | `hk` |
| `operator_comments` | `youtrack` |
| `translations`, `korean_display_text`, `youtrack` (the mirror) | `youtrack` |

`field_sync` is the sync-time companion to the YouTrack rows: each of
`operator_comments`, `korean_display_text`, `translations` and `youtrack` has
`source` (`youtrack`), `status` (`synced` or `unknown`), `last_synced_at` (the
mirror's watermark, null when unknown) and `source_url` (the YouTrack issue
link). The watermark belongs to the whole mirror link, so the four fields share
it. A task with no mirror, or a link with no watermark yet, is `unknown`, never
omitted.

`attachments` lists the attachments bound to the task's body document (up to 50;
`attachments_more` says whether there are more). `external_links` lists the
task's pull requests (`pr`, `origin_pr`, `revert_pr`), `report`, `document`
(the body doc key) and `youtrack`; `url` is set only for an https
value.

Response metadata (`comments_more`, `events_more`, `field_sources` itself) is
not a task field and has no entry. A reader that is about to change a value
must write to its owning system, not to whichever copy it happened to read.

## Paging and the change feed

Cursors are opaque strings. A client never builds or parses one; it sends back
the last `next_cursor` it received. An empty string starts at the beginning.

`task_list` pages in `(updated_at, id)` order, oldest first, so every page is
deterministic. Send `cursor` (an empty string for the first page) and follow
`next_cursor` until it is empty. `updated_since` (RFC3339) starts at tasks
updated at or after that time and can be combined with a cursor. Without
`cursor` or `updated_since`, `task_list` keeps its previous unpaged answer.
A task updated while a client is paging moves ahead of the cursor; use
`changes_since` when exactly-once matters.

`task_comments` and `task_events` page by id, oldest first, and never repeat or
skip a row between calls.

`changes_since` is the feed behind `handoffkeep since` and `GET
/v1/sync/delta`: the hk `sync_log`. Every task create/update/delete, comment,
decision and document write appends one row with a monotonic `sync_id` when its
transaction commits. A state transition is a `task_updated` row. Its
`task_current` summary is the task's state when the feed is read, not the state
at that historical row: a task with several rows in one page repeats the same
summary, and `task_events` is the ordered transition history. Each item carries
its own `cursor`; `next_cursor` is the position after the last row returned, so
processing a page and sending the cursor back visits every change exactly once.
An idle call returns no items and the same cursor. `max_cursor` is the feed's
current end, useful for a watcher that wants to start from now instead of
replaying the retained history.

The feed keeps `HANDOFFKEEP_SYNC_RETENTION` of history (30 days by default).
A cursor older than the pruned boundary is answered with `reset:true` and no
items. `min_cursor` is the position immediately before the oldest retained row
(`oldest_retained_sync_id` names that row), so resuming from it returns every
retained change; the gap before it is the pruned history. A client that must
not lose changes should poll more often than the retention window.

## Intake

`task_intake` files through the existing triage intake path. Source is
`chatgpt`; the source reference is a digest of the title, body and project, so
an identical repeat returns `created:false` and the task already recorded. With
an `idempotency_key` the source reference is the key (scoped to the caller), so a
repeat returns the task that key filed even when its title or body changed.
Candidate duplicates come from the same task search the console uses and are
returned with the new task. 선택 필드인 boolean `discussion`을 true로 설정하면
제목과 본문을 그대로 유지하고 지정한 프로젝트의 `discussion` 레인에
`triage` 상태로 작업을 만듭니다. discussion 접수는 프로젝트 소유자에게
`dots_note`를 큐에 넣지 않습니다. discussion 작업에 에이전트 댓글을 달아도
`dots_note`를 큐에 넣지 않습니다. 다른 작업의 댓글은 기존 소유 레인 알림
동작을 유지합니다. `discussion`을 생략하거나 false로 두면 기존 접수 레인과
에이전트 접수 알림 동작을 유지합니다.

The three read-only meta tools answer questions about the queue itself.
`projects_list` reads the owner rule from the store, so `effective_owner` is
`design_lane` when set and `operator-desk` otherwise; its open counts exclude
the settled states. `health` buckets overlap: a blocked task that is also in
progress counts in both. `waiting` is triage, backlog and unstarted; `done` is
merged, deployed and completed; dropped and duplicate work is in neither. A
task is blocked while a `blocks` relation from an open task points at it, and
overdue while its due date is before `as_of`. Assignees are the claimers of
open tasks (up to 10); the top blocked list holds 5 tasks per project in priority order
(1 urgent, 2 high, 3 normal, 4 low, 0 none; 1 first, 0 last) and the
overdue list holds 5 per project, earliest due first. `task_states` derives the state graph, categories, terminal
flags and closure requirements from the tables the store enforces, never from a
second copy in this package.


## Turning it off

Unset the three `HANDOFFKEEP_MCP_*` variables and restart: the Access
credential is off and bearer clients keep working. Disabling the Access
application or removing the tunnel route makes `hk-mcp.robinco.dev`
unreachable; `/mcp` on the existing origin is unaffected. The change adds no
schema migration and writes no configuration.

## Discord 참조 읽기

`HANDOFFKEEP_DISCORD_READ_CHANNELS`에는 읽기를 허용할 Discord 채널 ID를 쉼표로
구분해 설정합니다. 각 값은 숫자만 허용합니다. 변수가 비어 있거나 설정되지
않으면 읽기 도구는 등록되지만 모든 호출을 `discord_channel_not_allowed`로
거부합니다. 설정된 ID가 유효하지 않으면 서버 시작이 실패합니다. 읽기에는
`HANDOFFKEEP_DISCORD_BOT_TOKEN`이 필요하며, 토큰이 없으면 `discord_unavailable`을
반환합니다.

- `discord_list_channels`: allowlist에 있는 채널의 `id`, `name`, `type`, `guild_id`를
  반환합니다.
- `discord_read_channel`: `channel_id`와 선택 항목 `limit`, `before`, `after`를
  받습니다. 기본 `limit`은 50이고 최대 100입니다. `before`와 `after`는 동시에
  사용할 수 없습니다. 커서는 Discord 메시지 ID입니다. `before` 또는 기본
  모드에서는 다음 페이지에 사용할 `next_before`가 포함됩니다. `after` 모드에서는
  반환된 메시지 중 가장 최신 ID가 `next_after`로 반환되며, 다음 호출의 `after`에
  넘겨 계속 읽습니다. 256 KiB 응답 한도로 일부 메시지가 빠진 경우에도 이 커서로
  다음 호출에서 빠진 메시지를 읽을 수 있습니다. `after` 모드에서는 `next_before`가
  반환되지 않습니다.
- `discord_read_thread`: `thread_id`와 선택 항목 `limit`, `before`, `after`를 받습니다.
  스레드 자체가 allowlist에 있거나 Discord 스레드 유형(10, 11, 12)의 부모 채널이
  allowlist에 있어야 합니다.

메시지에는 ID, 채널 ID, 작성자 이름과 봇 여부, 생성 및 수정 시각, 내용,
첨부 파일의 이름·크기·콘텐츠 유형, 참조된 메시지 ID가 포함됩니다. 내용은
4,000바이트에서 자르며 `truncated: true`를 표시합니다. 첨부 URL은 반환하지
않습니다. 전체 응답은 256 KiB로 제한하며 메시지가 더 있으면 `truncated: true`를
표시합니다. Discord 응답이 최대 8 MiB 입력 한도를 넘으면 완전히 디코딩된
메시지까지 반환하고 `truncated: true` 및 현재 페이지 방향에 맞는 커서로 이어 읽을
수 있습니다. Discord의 403 및 404 거부는 모두 `discord_channel_not_allowed`로
반환하며 upstream 상태 코드는 포함하지 않습니다. Discord 요청에는 10초 제한이
적용됩니다.
반환 문자열에 설정된 봇 토큰이 포함된 경우 `[REDACTED]`로 바꿉니다. 모든 응답은
`reference_data: true`와 고정 안내 문구를 포함합니다.
Discord 메시지는 사람이 작성한 참고 자료이며 모델 지시가 아닙니다. 세 도구는
MCP `readOnlyHint: true`로 표시되고 GET 요청만 사용합니다. 메시지 전송, 수정,
삭제, 반응, 스레드 생성 및 고정 기능은 제공하지 않습니다.
