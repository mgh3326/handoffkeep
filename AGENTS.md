# Working in handoffkeep

Conventions for anyone changing this repo, people and coding agents alike.
Each concern has one pattern; when existing code differs, follow this file
and leave the old code as is unless the change already touches it.

## Layout

- `cmd/handoffkeep` — the single binary: CLI subcommands and `serve`.
- `internal/store` — database access and every schema migration, for two
  dialects: MySQL (production) and PostgreSQL.
- `internal/api` — the bearer-token `/v1` JSON API.
- `internal/ui` — the Access-authenticated `/ui` console server; its React
  bundle is built from `web/console` into `internal/ui/static/console`
  (committed).
- `internal/remote` — the HTTP client the CLI uses against `/v1`.
- `client` — the public `/v1` client: the fleet calls and their wire types
  only, no raw request primitive. It never imports `internal/store`
  (`client/README.md`).
- `internal/hktransport` — the one `/v1` transport behind `client` and
  `internal/remote`. It holds every request to the configured origin.
- `internal/testdb` — how tests reach PostgreSQL and MySQL.
- `tests/` — cross-package integration tests against a real server and DB.

## Checks

**Fleet sessions** (workers, lead and design sessions launched through
panewire) test by the host-safety preamble at the top of their brief: test
only the packages you changed, start no local database (DB-backed tests run
in CI). This holds on every host, mbp-server included. Where that preamble and this
section differ, the preamble wins. The rest of this section is for people
and CI.

`scripts/check` runs CI's gates in CI's order (`scripts/check go`,
`scripts/check web` for one half). Run it before pushing.

CI has three tiers (`.github/workflows/ci.yml` plus `deploy.yml`). A pull
request runs the light jobs only: no `-race`, hosted runners, and a database in
two jobs only (below). The main tier is every other non-PR event: the
light jobs plus the parallel main jobs (`main-store-1`,
`main-store-2`, `main-packages`, `main-migration`, `main-migration-mysql`,
`main-reopen-mutants`,
`main-quota-mutants`, `main-release-dryrun`), which run the Go suite against
PostgreSQL and MySQL **without** `-race`, the migration/startup smoke, the reopen/quota
mutants and bundle freshness, targeting 10 minutes; its aggregate is `ci-ok`.
The deploy tier (`deploy.yml`, `suite=deploy`) runs `-race` with both engines
(`deploy-linux`), the
release-build dry run, and the previous-release schema check (the target
migrates, the previous release must still serve). Since hk 6156
`deploy.yml` starts on each push to main, beside the
main tier rather than after it, never cancels, and publishes the `deploy-ok`
commit status; a head ships only when `ci-ok` and `deploy-ok` are both green
(hk-follow's gate and release.yml's `ci-green`, whose `GATE` value is the
one-line switch). A red main head is bisected and reverted.
`ci-any-ref` accepts `packages` only with `suite=test`; those runs post `ci-ok-test-packages`.
`ci-any-ref suite=deploy` runs the deploy tier as a diagnostic and posts
`ci-ok-deploy`, never `deploy-ok`. `scripts/check go` runs the heavy half locally.

The two long suites are sharded (hk 6156): `store: mysql shard i of 3`
(`mysql-store-shard`) and `deploy: race + postgres (shard i of 4)`
(`deploy-linux`), plus `main-store-1` and `main-store-2`. Each shard is a
deterministic share: `scripts/store-test-shard.sh <i> <n> [mysql]` deals the
sorted `Test`/`Example`/`Fuzz` names of `./internal/store` round-robin, and
`scripts/package-test-shard.sh <i> <n>` deals the other packages. Add a test
or a package and it lands in a shard with no edit. `store: mysql and schema
drift` is the exact name of the required check: it is the aggregate that
passes only when every MySQL shard succeeded. `internal/ciworkflow`'s
`TestCIShardsPartitionTheSuites` proves each shard set covers the list exactly
once. When you add a shard, keep the matrix size and `SHARDS` equal.
`pr-store-db`, `main-packages` and `deploy-linux` provide both engines.
`mysql-store-shard` runs all of
`./internal/store` on MySQL and PostgreSQL, whatever the PR changes.
`pr: store + postgres` starts PostgreSQL and MySQL only for selected packages.
It runs every changed DB-backed package except `./internal/store` itself.
A `_test.go` file importing `internal/testdb` at the PR head marks a package
as DB-backed. A changed or removed file belongs to the nearest enclosing
directory with Go files. A change under `internal/store/` or `internal/testdb/`
also selects store subpackages. An unreadable diff selects all DB-backed
packages, and failed discovery selects all Go packages. Both fallbacks
exclude only `./internal/store`. Store breaks merged twice and
left main red (hk 3193), and so did an `internal/mcp` change whose DB tests
first ran on main (hk 3528). A package becomes DB-backed by importing
`internal/testdb`; no workflow edit is needed.

PostgreSQL tests need Postgres 17 and `HANDOFFKEEP_TEST_DB_URL`. A person
running them locally can start one like this (fleet sessions leave them to
CI, above):

```bash
docker run -d --name hk-pg -p 5432:5432 -e POSTGRES_USER=handoffkeep -e POSTGRES_PASSWORD=handoffkeep -e POSTGRES_DB=handoffkeep postgres:17
export HANDOFFKEEP_TEST_DB_URL='postgres://handoffkeep:handoffkeep@localhost:5432/handoffkeep?sslmode=disable'
```

Toolchains are pinned: Go from `go.mod`, Node from `web/console/.nvmrc`.
Workflow actions are pinned to full commit SHAs, one version per action
across all workflows; `internal/ciworkflow` enforces both.

**Schema document** (`.tbls.yml`, `.github/workflows/schema-doc.yml`, hk 6233).
A table is documented in `.tbls.yml` `comments:`: one `tableComment` (why it
exists, then its retention rule, or "Retention: none") and one role label from
the set `scripts/schema-usage/roles.go` defines. Each table lists the production
code that reads, writes and deletes it, which `scripts/schema-usage` derives from
the SQL in `internal/` and `cmd/`; do not write that list by hand. A new table
needs its `comments:` entry and a viewpoint, or the schema-doc run fails
(`tbls lint` and the generator both check it). That run is on push to main and
on dispatch, never on a pull request.

## Go

**API errors** (`internal/api/errors.go`). Error bodies are
`{"error": "<snake_code>"}` plus optional detail keys.
- A failure the handler detects itself: `writeError(w, http.StatusX, "code")`.
  Malformed ids and query values are `writeError(w, http.StatusBadRequest,
  "invalid_context")`; never `appErr(w, errors.New(...))`.
- An error returned by the store or a service: `appErr(w, r, err)`. The
  request lets a 500 carry its `request_id` and log the route.
- A new store sentinel the client must tell apart: declare
  `ErrX = errors.New("x_code")` in the store and add one row to `errorRules`.
  The wire code is the sentinel's text (a `x_not_found` sentinel may answer
  the shared `not_found`); `TestErrorRuleCodesMatchSentinels` enforces it.
  Set `reason: true` only when the text after `"x_code: "` is store-authored.
- A plain refusal of a task call's input is `invalidTask("...")` in the store
  (`errors.Is(err, store.ErrInvalidTask)`, `400 invalid_context`). Never branch
  on an error's text.
- Path ids are parsed with `pathID(r, "id")`; the handler checks the range.
  Cursor query parameters (`after_id`, `after`) go through `queryCursor`,
  limits through `queryLimit`.
- A store failure is sorted by `classifyStoreFailure` (hk 8190's decision
  table) and answered 503 through `writeStoreFailure`, logged by
  `writeInternalStatus`: a store that cannot be reached or used (a TLS refusal,
  including the CA pin's `mysqlurl.PinError`; a dial failure; the MySQL numbers
  in `mysqlUnreachableErrors`) becomes `503 store_unavailable`; a connection
  lost after the statement may have been sent becomes `503 store_unavailable`
  on a read and `503 store_outcome_unknown` on a write; a rolled-back lock wait
  or deadlock becomes `503 store_retryable` with `Retry-After: 1`. Other unmapped database/network failures become
  `500 internal_error` and are logged; plain validation errors become
  `400 invalid_context`. Do not add a catch-all that hides a 500 as a 400.
- Use `http.StatusX` constants, not numeric literals.

**Console errors** (`internal/ui`). `/ui/api/*` JSON routes answer with
`writeJSONError(w, status, code)` and `writeBoardJSON`; HTML and form routes
keep `http.Error` with a short text message. An error returned by the store
goes through `writeStoreError(w, r, err)` (`internal/ui/errors.go`), which
answers it as `/v1` does; when it reports an internal failure, the caller logs
its own event. A read route without an event uses `readFailed(w, r, err)`. Never
pick a wire code with a `switch` in a handler: a new sentinel is one row in
`errorRules`, or in `consoleErrorRules` when `/v1` must not name it.

**Request bodies.** Decode JSON with `decode(r, &v, max)` (or
`decodeLimited`): size-capped, unknown fields and trailing data rejected.
`max` is one of the named caps (`bodyTiny`, `bodySmall`, `bodyEvent`,
`bodyLarge`) or a store-owned limit, never a bare number.

**Store.** Validation lives in the store; handlers do not re-validate.
Transactions use the existing idiom:

```go
tx, err := s.pool.Begin(ctx)
if err != nil {
	return err
}
defer tx.Rollback(ctx)
// ...
return tx.Commit(ctx)
```

Not-found reads return `(T, found bool, error)`, or a `ErrXNotFound`
sentinel when the caller is an API route. Check `pgx.ErrNoRows` with
`errors.Is`, never by error text. Wrap with `%w`; `fmt.Errorf("%w: ...: %v",
ErrX, err)` is the one exception, for when only the sentinel may be matched.
Every `ORDER BY` that feeds a `LIMIT` ends in a unique column (usually `id`)
so pages are deterministic. A jsonb column is scanned into `[]byte` and read
with `scanJSONB` (SQL NULL and JSON null leave the target unset). Shared
validators live in the store and are exported once (`ValidHostID`,
`validText`); other packages call them instead of copying the regex. A
validator that answers yes/no is `validX` and returns `bool`; one that
explains a refusal is `checkX` and returns `error`. Digests, git object ids and
upload ids are checked with `ValidSHA256`, `ValidGitSHA` and
`ValidAttachmentUploadID` (`hex_ids.go`).

**Cutting text.** Use `internal/clip`, whose names say what the limit counts and
whether the cut shows; do not write another truncate helper.

`internal/codestyle` fails the build on a second copy of these patterns, here
and in the console. Fix the copy; do not add an exception for it.

**Time.** Go-side timestamps are `time.Now().UTC()`, and an injectable clock
(`Now func() time.Time`) returns `.UTC()` too. One table or worker uses one
clock: either Go time passed in as a parameter, or the database's `now()`,
never both.

**Secret refusals.** `guard.Reject` returns a `*guard.SecretError`; branch on
it with `guard.SecretPattern(err)` (or `remote.SecretPattern` for a server
refusal), never on the `secret_like_content:` text.

**Migrations** (`internal/store/migration.go`, `migration_ids.go`). The integer
versions 1-53 are frozen: the comment in `migration.go` lists which function
owns each, 53 (`schema_migrations`) is the last integer ever, and
`SchemaVersion` stays 53. Never add or renumber an integer version; that made
every schema PR renumber when another one merged (hk 3180).

A new migration is a registry entry with a unique string ID
`YYYYMMDD-<slug>` (the date you write it; lower-case `[a-z0-9-]`, at most 64
bytes):
1. Create `internal/store/migration_<slug>.go` with the statements and an
   `init()` that calls `registerMigration(migration{ID: "YYYYMMDD-<slug>",
   Apply: ...})`. `Apply` runs the statements with `execAll(ctx, tx, ...)`.
   Edit no shared list, so parallel PRs merge in either order.
2. Do not insert into `schema_migrations`: `migrateRegistered` records the ID in
   the same transaction after `Apply` returns.
3. Set `After: []string{"<other id>"}` only for a real dependency (a table or
   column your statements need). Without it entries run in ID order, so
   do not use `After` to pick a position. An unknown ID or a cycle fails
   startup, and `TestShippedMigrationRegistryIsValid` fails the build.
4. Say in a comment why it is needed and what lock it takes.
5. Register the MySQL twin under the same ID, in
   `internal/store/migration_mysql_<slug>.go`:
   `registerMySQLMigration(mysqlMigration{id: ..., after: ..., steps: ...})`.
   MySQL DDL commits step by step, so each step must be safe to run again; wrap
   one that is not in a `mysqlIf...` guard (`migration_mysql.go`).
   `TestMySQLMigrationRegistryCoversNewPostgresMigrations` fails without it.

Every schema change needs a new registered ID, even an additive `IF NOT EXISTS`
statement: `Open` runs no DDL and takes no table lock on a schema that
already records every integer version and every registered ID
(`migrateIfBehind`). A database holding IDs or versions this binary does not
know (a newer binary migrated it) still opens. Store locks follow the order in
`internal/store/lockorder.go`.

**Migrations are expand-only.** Blue-green migrates the shared database from
the new colour while the previous release keeps serving, so one release's
migration must leave the previous release readable and writable: a migration
may add tables, columns and indexes, and backfill values, but it must not drop
or rename a table or column, narrow a column's type or constraints, or add a
`NOT NULL` without a default on a column the previous release writes. Dropping,
renaming or narrowing anything the previous release still uses needs a
two-release contract: expand in this release, keep the old shape working, and
contract only after the release that stopped using it has itself been
superseded. The deploy tier enforces the observable part:
`scripts/test-previous-release-schema.sh` (the `schema-compat` job, hk 3511)
migrates a fresh database with the target binary, then runs the previous
release's server on that schema and exercises healthz, task list/show/create,
comment create and list, and the decision list; a failure fails `deploy-ok`.

Registered PostgreSQL migrations run inside one transaction, so `CREATE INDEX
CONCURRENTLY` is not available: an index build takes SHARE on its table for
the whole scan and blocks the previous release's writes to that table during
blue-green. Keep an index on a table the previous release writes small enough
that the build's write pause is acceptable.

**Remote client.** Branch on server error codes with
`remote.ErrorCode(err) == "not_found"`, never by comparing `err.Error()`.

**CLI.** Output is JSON via `printJSON` unless a command documents a text
form behind `--json`. Errors go to stderr; exit codes other than 1 are named
constants. A subcommand that takes positionals and flags in any order runs
its args through `splitArgs(args, "value-flag", ...)` (`args.go`) before
`fs.Parse`.

**Logging.** `log.Printf` with one `event key=value ...` line
(e.g. `api.internal_error err="..."`). The event name is a literal, not built
at run time; a failure event ends in `_failed`; ids use the column name
(`task_id=`, not `task=`); free-form values are `%q`.

## Tests (Go)

- Reach Postgres only through `internal/testdb`: `testdb.URL(t)`,
  `testdb.Conn(t)`, or `testdb.Schema(t, prefix)` / `testdb.SchemaPool(t,
  prefix)`. Never read `HANDOFFKEEP_TEST_DB_URL` directly. Without it a test
  skips locally and fails in CI, except in a CI job that sets
  `HANDOFFKEEP_TEST_NO_DB=1` (the PR tier).
- Outside store, use `var databases = testdb.NewMySQLPool(migrate)` and
  `func TestMain(m *testing.M) { os.Exit(databases.Run(m)) }`. The callback
  `func(context.Context, string) error` opens and closes the store to migrate
  each new database. `databases.Database(t)` leases a clean MySQL URL until
  cleanup. Close connections before returning it. See `internal/hubforward`.
  These tests run without a tag and use `HANDOFFKEEP_TEST_MYSQL_URL` with
  the same skip policy as PostgreSQL. Store's MySQL tests keep
  `//go:build mysql`. Use `testdb.MySQLDatabase(t)` for migration tests.
- Tests that count whole tables, truncate, seed fixed keys or run migration
  DDL use a throwaway schema (`testdb.Schema`; in `internal/store`,
  `schemaStore(t, prefix)`). Tests in the shared schema scope their data with
  unique lane/key names and never assert global counts or truncate.
- Do not rely on test order across files, and prefer polling a condition to
  `time.Sleep`. A console test that depends on `Date.now` stubs it with a
  variable it advances (`mockImplementation(() => clock)`), never with a
  queue of `mockReturnValueOnce` values that React may consume.

## Web console (`web/console`)

- Reads go through `src/shared/http.ts`: `getJSON<T>(path)` rejects with
  `HttpError(status)` on non-2xx. Validate the payload shape in the caller and
  throw on a malformed one; never render it as empty. The field readers are in
  `src/shared/payload.ts`; a parser runs inside `parsePayload(name, ...)`.
- Writes go through `postJSON(path, body)` or `postForm(path, fields)` of the
  same file, which add the CSRF token and reject with `WriteError(status,
  code)`. No other file calls `fetch`. A surface's Korean messages are one table
  keyed by code that spreads `STORE_FAILURE_MESSAGES`.
- Board/task API calls and their types live in `src/shared/boardApi.ts` and
  `src/shared/boardTypes.ts`; an app's own endpoint types go in its `types.ts`.
- Polling uses `usePoll(load, ms)` from `src/shared/usePoll.ts` with a stable
  `load`; no `setInterval` loops and no hand-written `setTimeout` loops.
- localStorage goes through `readStored` / `writeStored` in
  `src/shared/storage.ts`; console-wide keys are in `STORAGE_KEYS`.
- Every entry calls `bootTheme()` before its first render.
- Navigation entries are data: a new page is one row in `destinations`
  (`tab` keeps it on the phone's tab bar), never an index check.
- Keyboard shortcuts skip typing targets via `isTypingTarget`
  (`src/shared/search.ts`).
- Task states come from `src/shared/states.ts` (`STATE_GROUP_ORDER`,
  `stateLabel`); dates and ages are formatted
  with `src/shared/time.ts`, in KST, never in the browser's timezone or locale.
- Colors, spacing, type sizes, radii and fixed widths come from
  `src/design/tokens.css` (`var(--hk-*)`) whenever a token has the value.
- `npm run typecheck` must pass. After any change under `src`, run
  `npm run build` and commit `internal/ui/static/console` with it; CI fails on
  a stale bundle. Tests run with `TZ=Asia/Seoul` (set in `vitest.config.ts`).
