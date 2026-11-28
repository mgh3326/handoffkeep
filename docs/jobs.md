# Cross-host job records

`/v1/jobs` stores one record per fleet job: runtug claims a job id on the
executing host and merges metadata as the job moves
`claimed → spawned → completed | escalated | lost`. All routes use the same
bearer authentication as `/v1/tasks`. The design is
`design/2026-10-30/cross-host-jobs` (§2.3, §3.1–3.2).

Job ids follow runtug's `validID`: `^[A-Za-z0-9][A-Za-z0-9._-]{0,127}$`
(conventionally `<task>-<role>-<suffix>`). `host` is the node's
`HUB_MACHINE_ID`: `^[a-z0-9-]{1,32}$`.

## Host grants

Every write requires the writing client's `HANDOFFKEEP_HOSTS_<CLIENT>` line
to list the host. A client with no line, or a host not on its line, gets
`403 {"error":"job_host_forbidden"}` — unlike quota presence there is no
warn mode. A claim binds the record to its `host`; every later write must
come from a client granted that same host. Any client granted a host may
write for it, so a second client that shares the grant can take over.
Reads are open to every authenticated client.

### Job-owner grant

`HANDOFFKEEP_JOB_OWNER_<CLIENT>=1` in the auth file makes a client a
job-owner writer (hk 7169). It is the one exception to the host rule: on a
record whose host the client holds no `HANDOFFKEEP_HOSTS_` line for, the
client may send an update that sets only the owner pair: `owner` and
`expected_owner` together (the owner fence, below). An update with `owner`
alone, `expected_owner` alone, or either half plus any other field returns
`403 job_host_forbidden`, and so does any other field such as `state`,
`result` or `usage`. Both halves are required because the grant is a
compare-and-swap: `expected_owner` conditions the write on the stored owner,
so a grant holder cannot write the fence unconditionally, and an
`expected_owner`-only write, which sets no owner but still bumps
`updated_at`, cannot refresh a job's task activity on a host the client has
no grant for. Claims and quota
presence are unchanged by the grant.

The value must be exactly `1`. A line for a client without a token is
dropped; a line with an empty client id, an unknown client or any other value
is logged as `api.job_owner_grants_skipped` and grants nothing. A client with
no such line keeps the host rule alone. Every fence rule still applies to the
owner write. A deployment that grants the job-owner writer must add the line
after it deploys this release; no migration is needed. Remove the line before
rolling back to a release that predates this grant: that release's auth loader
refuses any unknown `KEY=value` line, so it will not start while the line is
present.

## Routes

- `POST /v1/jobs` — `{job_id, task_id, host, at}` claims an id. A new claim
  returns 201 with the record; replaying an identical claim returns 200; a
  claim that differs in `task_id` or `host` on a taken id returns 409
  `job_id_taken`.
- `PUT /v1/jobs/{job}` — merges an update over the record. The allowlisted
  fields include `state`, `role`, `label`, `family`, `profile`, `model`,
  `pool`, `owner_lane`, `parent_lane`, `parent_job`, `pane_id`,
  `worktree` (`{origin, branch, head}`; `branch` is `null` on a detached
  worktree), `report_doc`, `result`, `usage`, `selection`, the owner fence
  (`owner`, `expected_owner`, below) and the context fields below. Any other
  field returns 400.
  Brief text, command lines, pane output and absolute local paths are
  never stored.
- `GET /v1/jobs/{job}` — returns the record, or 404 `not_found`. Every read
  carries `owner_node` (`""` = no owner) and `owner_epoch` (`0` = unfenced).
- `GET /v1/jobs?task=N` — returns `{"jobs": [...]}`, oldest claim first.

## Write rules

- Owner fence. `owner` `{node, epoch}` sets the job's owner; its `epoch`
  must be greater than the stored `owner_epoch`, or the write returns 409
  `job_owner_mismatch`. `expected_owner` `{node, epoch}` makes the whole
  update conditional: when it differs from the stored `owner_node` and
  `owner_epoch`, the server refuses it with 409 `job_owner_mismatch` and
  applies none of the update, terminal late writes included. The 409 body
  names the current owner as `owner_node` and `owner_epoch`. Sending `owner`
  and `expected_owner` together is an atomic transfer. An update without
  `expected_owner` is unfenced and behaves as before, so the fence is opt-in
  per write. On a terminal record an `owner` write is accepted only as an
  owner-only transfer: `owner` and `expected_owner` together, with the
  expected owner matching and a greater epoch. Such a transfer changes only
  `owner_node` and `owner_epoch`; `state`, `result` and every other field stay
  as they were. An `owner` on a terminal record without `expected_owner`, or
  combined with any other field, returns `job_state_conflict`; a stale
  `expected_owner` returns `job_owner_mismatch` as on any record.
- States only move forward: `claimed → spawned → completed | escalated |
  lost`. `completed` needs a recorded `spawned`; `escalated` and `lost` may
  end a claim that never spawned. A backward move, a skip to `completed`, or
  a write to a terminal record outside the late-write set and the owner-only
  transfer returns 409 `job_state_conflict`.
- `usage` is the harness session's token usage:
  `{input_tokens, output_tokens, reasoning_tokens, cache_read_tokens,
  cache_write_tokens, source}`. Counts are integers >= 0, and a missing or
  `null` count is unknown, never 0. `source` (at most 64 bytes,
  secret-scanned) names the record they came from, such as
  `claude-session-jsonl`. Each write replaces the stored usage as a whole,
  and the server sets `usage.recorded_at`. A record that never received usage
  has no `usage` key. No prompt or response text is stored.
- `result` is a JSON object of at most 64 KiB, secret-scanned like a text
  attachment (a secret-shaped value returns 400 `secret_like_content`,
  including behind `\uXXXX` escapes), accepted only in the same request as
  `state:"completed"`, and write-once — the record is terminal
  afterwards.
- Every stored free-text field is scanned the same way: a secret-shaped
  value in `label`, `role`, `worktree` and friends returns 400
  `secret_like_content`. `worktree.origin` must be an `http`, `https`,
  `ssh` or `git` URL (any scheme casing) with no userinfo, a bare remote name such as `origin`, or the scp-style
  form `git@host:owner/repo`. Any other user part, a `file://` URL or a local
  path (`/…`, `~/…`, `./…`, `C:\…`) returns 400. `parent_job` and a claimed
  `job_id` are secret-scanned too. A `result` string with NUL or an unpaired
  surrogate escape returns 400 instead of reaching Postgres.

## Error codes

| Status | Code | When |
| --- | --- | --- |
| 400 | `invalid_context` | malformed id/host/state, unknown field, oversized or non-object result, result without `completed` |
| 400 | `secret_like_content` | a secret-shaped value in `result` |
| 403 | `job_host_forbidden` | no `HOSTS` line, or the host not on it |
| 404 | `not_found` | unknown job id |
| 409 | `job_id_taken` | a different claim on a taken id |
| 409 | `job_state_conflict` | backward move or write to a terminal record |
| 409 | `job_owner_mismatch` | `expected_owner` differs from the stored owner, or `owner.epoch` does not exceed the stored epoch; body carries `owner_node`, `owner_epoch` |

## Selection: why this model and host

`selection` is panewire's record of why it chose the job's model and host.
It is a JSON object of at most 32 KiB (`store.JobSelectionMaxBytes`),
secret-scanned like `result`; anything else (a `null`, an array, an
oversized or secret-shaped object) returns 400. It is accepted on any
non-terminal record, replaces the stored object as a whole, and cannot be
cleared. Reads of `/v1/jobs` return it as stored. panewire owns the shape,
so hk keeps unknown keys and rejects none.

hk renders these keys and skips any that is missing or has another type:

| Key | Rendered as |
| --- | --- |
| `chosen.why` | the task grade (`for task B`) in the 왜 sentence; shown verbatim when no structured key below can be rendered |
| `chosen.grade`, `chosen.tier`, `chosen.projected_pct`, `chosen.reset_in_s`, `chosen.waste_urgency` | model grade, quota tier, projected use, time until the quota resets, urgency |
| `chosen.model_id` | the model, when the job has no `model` |
| `policy.urgency_source` | where the urgency came from |
| `candidates[].{seat \| canon \| model_id, outcome}` | 다른 후보: `below_choice`, `admitted`, `dropped:role_filtered` and `dropped:grade_insufficient` get a Korean label; any other `outcome` is shown verbatim. At most 5 are listed. |
| `override_reason` (or `override.reason`) | the reason an explicit `-m` / `--host` replaced the automatic choice |

The console (`GET /ui/api/board/tasks/{id}`) and the MCP `task_get` serve a
readable `run` summary per job, built by `store.Job.Explain`:
`{what, why, override, others, result, selection_recorded}`. A job with no
usable selection has `why` = `선택 이유 기록 없음`. The raw `selection`
is not served by either; `GET /v1/jobs/{job}` returns it.

## Job context and skills

Claims may omit `task_id` or send null, and may send `at` as an RFC 3339
client time. The server records it as `claimed_at`; `created_at` is the
receipt time. A replay ignores `at`.

Updates accept `harness` and `effort` alongside `model`. An `at` requires
`state`. Entering `spawned` records `spawned_at` and `spawned_received_at`;
entering a terminal state records `ended_at` and `ended_received_at`.
`ready_at` is accepted on a non-terminal update when the stored state is
`spawned` and records `ready_received_at`. Each pair is set once; a missing
client `at` leaves its client time unknown. Client times more than one hour
in the future are invalid.

A report can be pinned with `report_sha256` (64 lowercase hexadecimal
characters) and `report_version` (positive integer) when `report_doc` is
stored or sent in the same update. A completed result may include `summary`,
a string of 1–500 Unicode characters. Reads expose `summary` with source
`worker`, or, for terminal jobs without a worker summary, `server_fallback`.
The fallback uses the end state, optional `end_reason` and `diff_stat`
(`files`, `insertions`, `deletions`); these outcome fields are accepted only
on the transition into a terminal state. The server computes the fallback on
read and does not store it.

`report_doc` and `report_sha256` are the one report write a terminal record
still accepts, so a `panewire done` retry that lands after the job ended is
not lost. While the record's report is empty both must arrive together,
non-empty (`report_sha256` keeps its 64-hex rule); a partial write returns
`invalid_context`. Once the pair is stored, a repeat of the same values
succeeds without changing the record, and different values return 409
`job_state_conflict` like any other terminal write. `report_version` stays
immutable on a terminal record.

`skills` replaces the entire array of `{name, source, version_or_hash, calls}`.
It has at most 100 unique name/source pairs; names are 1–128 bytes, sources
1–64 bytes, versions at most 128 bytes, and calls nonnegative. A nonempty
array requires `skills_supported:true`; false requires an empty or absent
array. A zero call count means the skill was available but never called.
Terminal updates may contain only `usage`, `skills`, `skills_supported`,
the once-only `report_doc` + `report_sha256` pair described above, or the
owner-only transfer (`owner` with `expected_owner`) described under the owner
fence.
Other terminal updates return `job_state_conflict`; invalid values and field
combinations return `invalid_context` (secret-shaped values retain
`secret_like_content`).

`GET /v1/job-skills?since=RFC3339&limit=N` reports skill use by harness and
model, never-used skills and supported jobs without calls. The defaults are
30 days and 100 jobs; the limit is 1–1000. Invalid parameters return
`invalid_context`. `handoffkeep jobs skills-report` accepts `--since` as a
duration such as `30d` or `72h`, or RFC 3339, and `--limit`.

A deployment that has accepted a task-less claim requires a binary that can
read a null `task_id`. Rolling back to a binary predating this change can make
reads of those records fail; deploy a compatible binary before accepting such
claims, and keep it available for rollback.
