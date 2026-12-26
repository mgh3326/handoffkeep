# hk-follow: push deploy for handoffkeep

hk 3509 implements hk:doc `decision/2026-11-08/hk-push-rollout-shiftgate` r3.
A green main head reaches oci without a person, and nothing reaches into
oci: no SSH, no tunnel, no deploy key. hk is served from oci since
2026-11-19 (hk 5049). The host this ran on before was ncp (returned
2026-11-24, hk 6446): `HK_FOLLOW_TARGET` defaults to `oci` now.

```
main push → ci.yml (ci-ok) ─┬→ deploy.yml (deploy-ok) → promote job ──moves──▶ ghcr …/handoffkeep:deploy
            image.yml ──────┘   (…/handoffkeep:<sha>)                                   │
                                                                                        ▼ every 30 s
                               oci: hk-follow.timer → hk-follow tick → shiftgate deploy handoffkeep
                                                                     → commit status `deployed`, hk deploy record, lane event
```

| File | Role |
|---|---|
| `hk-follow` | the script. `promote <sha>` runs in deploy.yml; `tick` runs on oci; `gate <sha> <deployed-sha>` prints the verdict; `state` and `reset` manage the tick state. |
| `hk-follow.service`, `hk-follow.timer` | systemd units for oci (a oneshot every 30 s after the last run). |
| `test-hk-follow.sh` | decision tests against a fake GitHub, registry, hk, shiftgate and healthz. CI runs it in the light tier (`auto-tag-test`). |
| `mutants.py` | removes one invariant check at a time; the tests must fail on each. Run it after you change the gate or the rollout loop. |

## Invariants

| | Rule | Where |
|---|---|---|
| I1 | Only a sha with ci-ok and deploy-ok success that is on main and newer than the deployed sha is promoted or installed. On oci, the deployed sha is every distinct revision still served by a service that needs the candidate, so after a partial rollout or a per-service rollback the gate passes against each one. | `gate`, run by both `promote` and `tick`. `tick` also requires the `deploy` index to carry exactly the child manifests of `:<sha>`, so a tag mover cannot bind other images to a good sha. |
| I2 | If the release adds a migration since the deployed sha, it ships only with an approval record. | `gate` (`migrations`, approval lookup), both callers. |
| I3 | The rollout matches hk-ship: `handoffkeep`. Each `/healthz` `vcs_revision` must equal the sha, or the rollout stops. shiftgate has already flipped by then, so a mismatch runs `shiftgate rollback <svc>` and checks that the previous revision serves again. | `tick` |
| I4 | A failed rollout leaves the previous colour serving and is never retried by itself. Only a new digest runs. | `tick`: the attempt is written to `state.json` before the first shiftgate call. shiftgate's hold state is read for every service before anything starts. A held digest is refused, and an unreadable status means wait, because an explicit deploy would clear a rollback's hold. |
| I5 | One rollout at a time. | `tick`: `flock` on `$HK_FOLLOW_STATE_DIR/lock`; also, systemd never starts a oneshot unit twice. |
| I6 | No new credential on oci beyond a GitHub token and the existing hk token. | The registry is read anonymously (the package is public). |

### The gate

`gate` prints one verdict and its reason:

| Verdict | Meaning | `promote` | `tick` |
|---|---|---|---|
| `promote ok` | Every check passed. | moves the tag | rolls out |
| `noop identical` / `noop serving` | The candidate is already deployed. | nothing | records the digest as handled |
| `hold migration` | A migration was added and no approval exists. | posts `deploy-promote` pending and leaves the tag | posts `deployed` pending, then re-checks each tick |
| `wait <reason>` | A check has no answer yet (GitHub, hk, healthz or `shiftgate status` unreadable; ci-ok still running). | fails the job (re-run it) | re-checks next tick |
| `refuse <reason>` | The candidate must not ship (`ci-ok_failure`, `deploy-ok_failure`, `not_on_main`, `not_newer`, `tag_not_bound`, `no_revision`, `image_missing`, `held_<svc>`, …). | fails the job, `deploy-promote` failure; `not_newer` and `not_on_main` (a diagnostic dispatch on an old or unmerged head) only log and pass | `deployed` failure; the digest is done |

- **ci-ok** is selected exactly as release.yml's `ci-green` selects it. The verdict is the `ci-ok` job (latest attempt) of the newest ci.yml main push run for the sha, so a failed rerun overrides an older success and a dispatch run cannot. Only when that run was cancelled or skipped, and a newer main push run exists for another commit, does a ci-any-ref `ci-ok` commit status decide.
- **deploy-ok** is the commit status that deploy.yml's status job posts.
- **Migrations** are files in `internal/store/` changed between the deployed sha and the candidate (`compare/<deployed>...<sha>`). A file counts if it meets any of these:
  - It is a non-test `.go` file, added, renamed or copied, whose name contains `migration`. An added `migration_mysql_*.go` is exempt — it registers on the MySQL dialect that production PostgreSQL never runs — but a renamed or copied `migration_mysql_*` file still counts: its patch shows only changed lines, so a PostgreSQL registration carried over unchanged would be invisible.
  - Its patch adds a `registerMigration(` call, or shows one on a context line — an edited ID inside a multi-line registration is a new migration. This still counts inside a `migration_mysql_*` file: the name alone does not clear a PostgreSQL registration.
  - It is a store `.go` file whose patch GitHub omitted — a MySQL-named file included, since the gate cannot check it for `registerMigration(`.
  - The comparison lists 300 files, GitHub's cap. Then every file counts, because the list may be partial.

The added-`migration_mysql_*` exemption above is the `postgres` store mode, the default. It holds only until the MySQL cutover (hk 4899 C2). Then set `HK_FOLLOW_STORE=mysql`; the rule flips as follows.

**Store mode (`HK_FOLLOW_STORE`, hk 5425).** `postgres` (unset) applies the rule above. `mysql` applies the rule for production running the MySQL registry. Any added, changed, renamed or copied `internal/store/migration_mysql_*.go` holds. Any changed, renamed or copied PostgreSQL-only `migration_*.go` (not `migration_mysql_*`) holds whatever its patch shows, because the patch is partial and a MySQL step edited outside the shown hunks cannot be ruled out. Only an added PostgreSQL-only file is decided by its whole-file patch: it holds when that patch shows a `registerMySQLMigration(` call, and passes otherwise. A renamed or copied file is classified by its old name as well as its new one. A shared file such as `migration.go` keeps the `postgres` rule and also holds on a `registerMySQLMigration(` call. A patch GitHub omitted still holds in both modes. Any other value (including empty) is a start error: `tick`, `promote` and `gate` log `hk_follow.refused reason=store_mode value=<value>` and exit 1 before they read GitHub or write state. The gate's log lines (`hk_follow.gate`, `hk_follow.promote_gate`) name the mode as `store=`.

To flip at the cutover, set `HK_FOLLOW_STORE=mysql` in `/etc/hk-follow/env` on the deploy host, and set the repository variable `HK_FOLLOW_STORE` to `mysql` too. deploy.yml's promote job reads that variable; without it the promote job would keep the `postgres` rule and could move the deploy tag for an unapproved MySQL migration, which only the later tick would catch. The two settings must match. The timer starts `tick` as a fresh oneshot, which reads the env file each time, so no restart is needed. To flip back, set both to `postgres` or remove them.

### The approval record

To approve a migration, write the hk doc `deploy-approval/handoffkeep/<sha>`. Its body must contain a line that is exactly `approve <sha>`, where `<sha>` is the full 40-character sha. Put the migration review above that line:

```bash
handoffkeep doc put --key deploy-approval/handoffkeep/<sha> --kind decision --file review.md
gh workflow run deploy.yml -f sha=<sha>    # re-runs the tier and promotes
```

The approval covers that sha only. A later sha that still carries the same unreleased migration needs its own approval. The deploy record names the approval in `approval_ref`. hk 3507 (T-e) is the planned step that will dispatch deploy.yml automatically once an approval is written.

## Report shape (hk 3523)

Every result appears in four places. Consumers should read them in this order.

1. **Commit statuses** on the candidate sha.

   | Context | Writer | `success` | `pending` | `failure` |
   |---|---|---|---|---|
   | `deploy-promote` | the promote job | `promoted deploy=<digest12> from <sha12>` | `deploy-held:<reason> …` | `deploy-refused:<reason>` |
   | `deployed` | hk-follow | `deployed on oci: handoffkeep` | `rolling out on oci` or `deploy-held:<reason>` | `failed at <step> on oci; not retried`, `deploy-refused:<reason>`, or `rollout interrupted …` |

   A sha whose `deployed` status is success is serving on `handoffkeep`. The failure steps are:
   - `shiftgate_<svc>_exit_<rc>`: shiftgate exited 1 (failed), 3 (recovery required) or 78 (configuration refused).
   - `healthz_<svc>`: after `HK_FOLLOW_HEALTH_WAIT` seconds, the service still served another revision. hk-follow rolled it back and the previous revision serves again (record `result: rolled_back`).
   - `healthz_<svc>_rollback_failed`: the same, but the rollback did not restore the previous revision. A person must act; the lane event says so.
   - `interrupted`: the tick died mid-rollout.

2. **hk deploy records**. For each service that hk-follow attempted, it writes the doc `deploy/<service>/<UTC yyyymmddThhmmssZ>` (kind `report`). It uses the `deploy-record/v0` shape that hk-ship writes, with `source: "hk-follow"`:

   ```json
   {"schema":"deploy-record/v0","service":"handoffkeep","target":"oci",
    "head_sha":"<sha>","deployed_ref":"ghcr.io/mgh3326/handoffkeep@sha256:<deploy index digest>",
    "previous_ref":"<sha served before>","deployed_at":"<RFC3339 UTC>",
    "result":"success|failed|rolled_back","failed_step":null,"failed_step_name":null,"job_id":null,
    "approval_ref":"deploy-approval/handoffkeep/<sha>|null",
    "included_prs":["https://github.com/mgh3326/handoffkeep/pull/<n>", …],
    "source":"hk-follow","release":null}
   ```

   `failed_step` is an integer, as `store.DeployRecord` reads it. It keeps the R12 meaning that 6 and up ran the deploy command: 6 is a shiftgate failure or an interrupted tick, 7 is a wrong revision that was rolled back, and 8 is a wrong revision whose rollback failed. The step's name is in `failed_step_name`. An interrupted tick writes a `failed` record (step 6, `previous_ref` null) for every service, because which ones flipped is unknown.

   A hold or a refusal writes no record; the status and the lane event carry it. `included_prs` is every `(#N)` in the commit subjects between the two shas.

3. **Lane event** to `handoffkeep-design`. The text is one line starting `[hk-follow] handoffkeep <sha12> deployed | FAILED at <step> | held | refused | rollout interrupted`. It is sent by `panewire emit --kind lane.event --type info` when panewire is installed; otherwise the line is logged as `hk_follow.notify_skipped`.

4. **Host state and log**. `hk-follow state` prints `/var/lib/hk-follow/state.json`: `{digest, sha, verdict, reason, at}`, where `verdict` is one of `deployed`, `failed`, `refuse`, `noop`, `hold`, `wait` or `started`. The journal (`journalctl -u hk-follow`) has one `hk_follow.<event> key=value` line per decision: `gate`, `deployed`, `failed`, `service_deployed`, `busy`, `wait`, `refused`, `status_failed`, `record_failed`, `notify_skipped`, `notify_failed`, `outbox_retry`, `outbox_hold`, `outbox_rejected`, `outbox_reject_failed` and `dry_run`.

   Delivery is durable. Each report of a terminal state (the `deployed` status, the deploy records and the lane event) is first written to `$HK_FOLLOW_STATE_DIR/outbox/`, and the state is saved only after all of them are queued. Queue names carry a per-directory sequence, so entries queued in the same second still deliver in queue order. Each tick delivers the queue oldest first and removes what was delivered. A report whose delivery fails (GitHub, hk or panewire unreachable, or a refused status) stays queued and is retried each tick; `outbox_retry` marks it, but every other entry is still attempted in the same pass, so a failed record never holds back the safety alert behind it. Only a later status for the same sha and context waits behind a failed one (`outbox_hold`): a retry must not overwrite the state the older report still carries. shiftgate is never run again to recreate a report. A crash between queuing and the save leaves `started`; the next tick reports `rollout interrupted` without running shiftgate. A crash after a successful rollout but before the save also reports `interrupted`: a conservative false alarm, not a lost report. Delivery is at least once, so a crash between an accepted delivery and its removal repeats that one report. An entry the server or GitHub refuses permanently — a 4xx validation or secret refusal on a record, a 400 or 422 status, an entry of a kind the script does not know — is not retried: it moves to `outbox/rejected/`, one `hk_follow.outbox_rejected` line and one lane event say so, and it holds nothing back, so a later record with the same key is still delivered. Nothing is deleted; Operations says how to retry one.

## Install on oci (handoffkeep-design)

Nothing here is installed by the PR. These are the steps the design session runs (T-a):

1. **Prerequisites.** `bash` 4.0 or later (`mapfile`), `curl`, `jq`, `flock` (util-linux), `sha256sum`, and shiftgate with the `handoffkeep` service, which must answer `/healthz` on `127.0.0.1:8800`. `HK_FOLLOW_SERVICES` takes one or more `name=url` pairs separated by spaces; the default is `handoffkeep` alone. A whitespace-only `HK_FOLLOW_SERVICES` is refused (`refused reason=no_services`) and saves no state. You also need the hk CLI with its usual env, and optionally panewire.
2. **GitHub token.** Create a fine-grained token for `mgh3326/handoffkeep` only, with Contents read, Actions read and Commit statuses write, and nothing else. Commit statuses write is the only write: hk-follow reports through it. Store it in Infisical and render it as `GH_TOKEN` in the env file. Do not print it.
3. **Env file** `/etc/hk-follow/env` (mode 0600). It holds `GH_TOKEN=…` and the hk CLI's `HANDOFFKEEP_URL` and `HANDOFFKEEP_TOKEN`, plus the Access pair if the CLI goes through Cloudflare. It may also hold overrides: `HK_FOLLOW_SERVICES`, `HK_FOLLOW_TARGET`, `HK_FOLLOW_HEALTH_WAIT`, `HK_FOLLOW_STORE` (`postgres` or `mysql`, see The gate), `SHIFTGATE`, `HANDOFFKEEP_CLI`, `PANEWIRE`. The defaults are at the top of `hk-follow`.
4. **Files.** Run `install -m 0755 deploy/hk-follow/hk-follow /usr/local/bin/hk-follow`, then copy both units to `/etc/systemd/system/`.
5. **GitHub secrets for the promote job.** The job reads hk only to look up an approval: `HK_PROMOTE_URL`, `HK_PROMOTE_TOKEN`, `HK_PROMOTE_CF_ACCESS_CLIENT_ID`, `HK_PROMOTE_CF_ACCESS_CLIENT_SECRET`. Use a token that only reads docs. `HK_PROMOTE_URL` must be hk's public origin behind Cloudflare Access — the `https://…` URL that answers from GitHub-hosted runners — not a tailnet (`100.64/10`) or LAN (`10/8`, `172.16/12`, `192.168/16`) address and not loopback. The Access service-token pair must be allowed on `/v1/*` (the approval read is `GET /v1/documents/<key>`). When a release needs the approval read and the URL is private, loopback or CGNAT, promote fails with `deploy-refused:approval_unreadable:private_url` (naming the cause) instead of the bare `approval_unreadable`; releases that need no approval never read hk and promote normally. Without these secrets, a release with a migration fails closed (`deploy-refused:approval_unreadable`); a release without one promotes normally. Preflight from any non-tailnet machine (a runner, a VPS, a phone off the tailnet):

   ```bash
   curl -sS -o /dev/null -w '%{http_code}\n' \
     -H "CF-Access-Client-Id: $HK_PROMOTE_CF_ACCESS_CLIENT_ID" \
     -H "CF-Access-Client-Secret: $HK_PROMOTE_CF_ACCESS_CLIENT_SECRET" \
     'https://hk.example.com/v1/documents/deploy-approval%2Fhandoffkeep%2F<40-hex-sha>'
   # Want 401: the host is reachable and the pair passed Access, and the app
   # refused the missing bearer. A timeout or connection refused means the URL
   # is not reachable from outside the tailnet; a 302 to *.cloudflareaccess.com
   # means the pair is missing or not allowed on /v1/*. Add
   # -H "Authorization: Bearer $HK_PROMOTE_TOKEN" to expect 200 (approval
   # present) or 404 (no approval yet).
   ```
6. **Bootstrap the tag.** Promote compares against the sha the `deploy` tag names, so the tag must exist before the first promote. Until it exists, every promote posts `deploy-promote` pending ("no baseline: bootstrap the deploy tag (README step 6)") and passes without promoting, so the deploy workflow stays green before hk-follow is installed. A tag that exists but carries no revision, or a registry error, fails the job (`deploy-refused:baseline_unreadable`). Point it at the sha oci serves now; the image built for that sha already exists:

   ```bash
   sha=$(curl -fsS http://127.0.0.1:8800/healthz | jq -r .vcs_revision)
   docker buildx imagetools create \
     --annotation "index:org.opencontainers.image.revision=$sha" \
     --tag ghcr.io/mgh3326/handoffkeep:deploy ghcr.io/mgh3326/handoffkeep:$sha
   ```

   Run this from any host logged in to GHCR with `write:packages`. The first tick then finds that sha already serving and records `noop serving`.
7. **Dry run.** Run `sudo -E hk-follow tick --dry-run` with the env file loaded. It prints the gate verdict and the shiftgate commands it would run, and writes nothing.
8. **Enable.** Run `systemctl daemon-reload && systemctl enable --now hk-follow.timer`, then `journalctl -u hk-follow -f`.
9. hk-deploy is retired (done 2026-11-15). The release CLI reaches the hosts through `deploy/hk-cli-sync <tag>` (see Operations), not through hk-deploy.

## Operations

- **Pause.** `systemctl stop hk-follow.timer`. Do this before deploying a digest by hand.
- **Roll back.** Run `shiftgate rollback <svc>`. shiftgate holds the digest it rolled back from, and hk-follow's state already marks that digest handled, so nothing redeploys it. The next promote (a new sha) deploys normally. A source revert and a DB rollback are separate steps (r2 §2).
- **Retry a failed digest.** Fix the cause, then run `hk-follow reset`. The next tick evaluates the digest again. If shiftgate holds it (an image failure), clear the hold first with an explicit `shiftgate deploy <svc> --digest <d>`.
- **Retry a rejected outbox entry.** A report the server or GitHub refused permanently — a 4xx validation or secret refusal on a record, a `400` or `422` status, an entry of a kind the script does not know — is not retried. It leaves the queue for `/var/lib/hk-follow/outbox/rejected/`, holding nothing back: the journal gets one `hk_follow.outbox_rejected key=<key> reason=<code>` line, the design lane gets one event, and a later record with the same key is still delivered. Nothing is deleted. To retry one, fix the cause, read the entry with `jq . /var/lib/hk-follow/outbox/rejected/<name>`, and check the current state of its document key with `handoffkeep doc get <key>`. A put is an upsert by key, so a requeued report that a later one superseded would overwrite the newer state: if a later report for that key was already delivered, do not requeue it (leave it in `rejected/` as the archive, or delete it to drop that report for good). Otherwise move it back with `mv /var/lib/hk-follow/outbox/rejected/<name> /var/lib/hk-follow/outbox/`; the next tick delivers it. If the move itself fails, the entry stays queued and holds its key (`hk_follow.outbox_reject_failed`), so nothing behind it is lost.
- **After a deploy.** Push deploy rolls only the oci server. The release CLI reaches every fleet host through `deploy/hk-cli-sync <tag>`, which `deploy/hk-cli-follow` runs by itself once its launchd agent is installed (see below). Run it by hand after the `[hk-follow] ... deployed on oci` event when the agent is not. It refuses unless the tag is on main, its `deploy-ok` is success, the release has `SHA256SUMS`, and oci serves the tag's commit. `--dry-run` prints the plan and writes nothing. After the installs it keeps the newest two `handoffkeep.bak-pre-v*` backups on each host and removes older ones whose sha256 is a release asset's; the list is put on hk (`evidence/<date>/hk-cli-prune-*`) before the removal (hk 10918).

## hk-cli-follow: the fleet CLI follows the served release

`deploy/hk-cli-follow` (hk 7662) runs on the operator's mac under a launchd
agent every 10 minutes (`deploy/hk-cli-follow.plist` is the template). Each
tick it reads the revision oci's healthz serves — the same source
`hk-cli-sync` check 6 uses — finds the `v*` release tag whose commit that is,
and when the local CLI's `handoffkeep version` `release=` differs it runs
`deploy/hk-cli-sync <tag>` once. It logs and exits 0 while no tag, or no
published release carrying every asset, exists for the served sha — the
window between the deploy and release.yml's publish job, and a release still
uploading assets.

Safety properties:

- One run at a time: a mkdir lock under the state dir; a second tick logs
  `hk_cli_follow.locked` and exits 0.
- Per-tag markers under `~/.local/state/hk-cli-follow/`: `attempts/<tag>`
  counts retryable outcomes — rc 6 (the server moved), rc 8 (a host
  failed), any other nonzero rc, and rc 0 whose summary still names
  `unreachable=` hosts — and `terminal/<tag>` ends a tag for good:
  `refused` on rc 3/4/5/7 (an unsafe release is never retried into hosts)
  or `exhausted` after 3 `hk-cli-sync` runs. Retryable outcomes retry on
  the next tick even when the local CLI already reports the tag, since a
  partial sync may have installed it before a later host failed. A
  complete sync writes `done/<tag>`; every `done/` marker is cleared when
  the served revision changes, so a rollback to an older tag re-syncs. A
  new tag always starts fresh.
- `HK_CLI_FOLLOW=off` in the env file stops it before any gh or ssh call;
  unloading the plist stops it too.

Log lines are `hk_cli_follow.<event> key=value` on stderr; the plist sends
stdout and stderr to one log file. `deploy/test-hk-cli-follow.sh` covers the
script against fake gh, ssh and hk-cli-sync; CI runs it in `auto-tag-test`.

### Install (operator's mac)

Nothing here is installed by the PR. These are the steps the operator runs.

1. **Checkout.** Pick a checkout that tracks main, e.g. `~/work/handoffkeep`.
   The agent runs `deploy/hk-cli-follow` from it, so `git pull` on main is
   the update, and `hk-cli-sync` resolves as its sibling in `deploy/`.
2. **Env file** `~/.config/hk-cli-follow/env` (mode 0600). It may hold
   `HK_CLI_FOLLOW=off` and any `HK_CLI_*` override `hk-cli-sync` reads
   (`HK_CLI_HOSTS`, `HK_CLI_SERVER`, `HK_CLI_SERVER_HEALTH`, the deprecated
   `HK_CLI_NCP` pair). gh and ssh must work non-interactively from launchd:
   gh's own auth, and ssh keys that need no passphrase (`BatchMode=yes`).
3. **Plist.** Copy `deploy/hk-cli-follow.plist` to
   `~/Library/LaunchAgents/hk.cli-follow.plist` and replace every
   `__PLACEHOLDER__` with an absolute path (launchd does not expand `~`):

   ```bash
   plist=$HOME/Library/LaunchAgents/hk.cli-follow.plist
   sed -e "s|__HK_CLI_FOLLOW_REPO__|$HOME/work/handoffkeep|" \
       -e "s|__HK_CLI_FOLLOW_ENV__|$HOME/.config/hk-cli-follow/env|" \
       -e "s|__HK_CLI_FOLLOW_PATH__|/opt/homebrew/bin:/usr/local/bin:/usr/bin:/bin:/usr/sbin:/sbin|" \
       -e "s|__HK_CLI_FOLLOW_LOG__|$HOME/.local/state/hk-cli-follow/hk-cli-follow.log|" \
       deploy/hk-cli-follow.plist >"$plist"
   mkdir -p "$HOME/.local/state/hk-cli-follow"
   launchctl bootstrap "gui/$(id -u)" "$plist"
   ```

   Adjust `__HK_CLI_FOLLOW_PATH__` to where gh, jq and ssh live on this mac.
4. **Verify.** `RunAtLoad` runs one tick at once; the steady state is
   silence. After the next deploy, expect one
   `hk_cli_follow.synced tag=vX.Y.Z rc=0` line in the log, and
   `handoffkeep version` reporting `release=vX.Y.Z` on two fleet hosts.
5. **Pause or uninstall.** Set `HK_CLI_FOLLOW=off` in the env file — the
   next tick exits before any gh or ssh call — or stop the agent for good:

   ```bash
   launchctl bootout "gui/$(id -u)/hk.cli-follow"
   rm "$HOME/Library/LaunchAgents/hk.cli-follow.plist"
   ```

   State under `~/.local/state/hk-cli-follow/` can be deleted once the agent
   is gone.

## Where this differs from r3

- **`shiftgate deploy --digest`, not `shiftgate follow --tag deploy`.** hk-follow resolves the tag once, checks that digest, and deploys exactly that digest. `follow` would resolve the tag again, so a tag moved between the check and the rollout would ship unchecked. hk-follow keeps follow's semantics itself: it skips a digest shiftgate holds, and it never retries a digest it attempted.
- **The sha travels as an OCI index annotation, not an image label.** `promote` uses `imagetools create --annotation`, which writes a new index over the unchanged child manifests. Images built before this PR lack a label, and the annotation works on them too. `tick` checks that the child manifests are the same as `:<sha>`'s.
- **Approval is an hk doc with a fixed key, not a decision request.** The promote job holds a read-only hk credential and cannot open a request. A doc key per sha is something both callers can check without parsing a free-form answer.
- **ci-ok is read as release.yml reads it.** On main heads it is the ci.yml job, not a commit status.
