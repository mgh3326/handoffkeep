#!/usr/bin/env bash
# The migration and startup smoke (the main tier's migration jobs).
# HANDOFFKEEP_TEST_DB_URL is a maintenance address, postgres:// or mysql://
# (hk 12356); the run creates, uses and drops its own database on it. Run it
# from the root of the repository under test.
set -euo pipefail
: "${HANDOFFKEEP_TEST_DB_URL:?}"
# shellcheck source=smoke-db.sh
source "$(dirname -- "${BASH_SOURCE[0]}")/smoke-db.sh"
smoke_db_use "$HANDOFFKEEP_TEST_DB_URL"
tmp=$(mktemp -d)
pid=''
db_name=task_expected_migration
smoke_db_create "$db_name"
export HANDOFFKEEP_TEST_DB_URL=$(smoke_db_url "$db_name")
cleanup() { if [[ -n "$pid" ]]; then kill "$pid" 2>/dev/null || true; wait "$pid" 2>/dev/null || true; fi; smoke_db_drop "$db_name"; rm -rf "$tmp"; }
trap cleanup EXIT
fail() { printf 'migration-smoke: %s\n' "$*" >&2; exit 1; }
printf 'HANDOFFKEEP_TOKEN_test=test-token\n' > "$tmp/auth"
# Build the actual previous schema from the PR base, not a hand-maintained copy.
# After merge (main push, or a dispatch on a main commit) HEAD is already on
# main, so the merge base is HEAD itself. Then the old binary comes from main's
# tip before the push (PUSH_BEFORE, github.event.before, which also covers a
# push of several commits), or, without one, from HEAD's first parent.
base=$(git merge-base HEAD origin/main)
if [[ "$base" == "$(git rev-parse HEAD)" ]]; then
  if [[ -n "${PUSH_BEFORE:-}" && ! "$PUSH_BEFORE" =~ ^0+$ ]] && git cat-file -e "$PUSH_BEFORE^{commit}" 2>/dev/null; then
    base=$PUSH_BEFORE
  else
    base=$(git rev-parse HEAD^1)
  fi
fi
mkdir "$tmp/base"
git archive "$base" | tar -x -C "$tmp/base"
(cd "$tmp/base" && go build -o "$tmp/old" ./cmd/handoffkeep)
go build -o "$tmp/new" ./cmd/handoffkeep
export HANDOFFKEEP_AUTH_FILE="$tmp/auth"
export HANDOFFKEEP_DB_URL="$HANDOFFKEEP_TEST_DB_URL"
MIGRATION_TEST_LISTEN=$(python3 -c 'import socket,sys,urllib.parse; print(socket.gethostbyname(urllib.parse.urlsplit(sys.argv[1]).hostname)+":18802")' "$HANDOFFKEEP_TEST_DB_URL")
# The CI service gives this step its own empty database. A server start runs
# migrations before opening the health endpoint.
start() {
  "$1" serve --listen "$2" > "$tmp/server.log" 2>&1 & pid=$!
  for _ in {1..600}; do
    if curl -fsS "http://$2/healthz" > /dev/null; then return; fi
    if ! kill -0 "$pid" 2>/dev/null; then cat "$tmp/server.log"; return 1; fi
    sleep 0.1
  done
  cat "$tmp/server.log"
  return 1
}
stop() { kill "$pid"; wait "$pid" 2>/dev/null || true; pid=''; }
# ddl_count: the CREATE, ALTER, DROP, RENAME and TRUNCATE statements the MySQL
# server has run since it started. The job's server is its own.
ddl_count() {
  smoke_mysql -e "SELECT COALESCE(SUM(COUNT_STAR), 0) FROM performance_schema.events_statements_summary_global_by_event_name WHERE EVENT_NAME REGEXP '^statement/sql/(create|alter|drop|rename|truncate)'"
}
# First start exercises the fresh database, second the idempotent restart. On
# MySQL the restart must run no DDL, by the server's own statement counters; the
# fresh start must move them, so counters that see nothing cannot pass.
if [[ "$smoke_db_engine" == mysql ]]; then ddl_empty=$(ddl_count); fi
start "$tmp/new" "$MIGRATION_TEST_LISTEN"
stop
if [[ "$smoke_db_engine" == mysql ]]; then
  ddl_migrated=$(ddl_count)
  ((ddl_migrated > ddl_empty)) || fail "the DDL counters did not move while an empty database was migrated"
fi
start "$tmp/new" "$MIGRATION_TEST_LISTEN"
stop
if [[ "$smoke_db_engine" == mysql ]]; then
  ddl_restarted=$(ddl_count)
  printf 'migration-smoke: DDL statements: %d on the empty database, %d on the restart\n' "$((ddl_migrated - ddl_empty))" "$((ddl_restarted - ddl_migrated))"
  ((ddl_restarted == ddl_migrated)) || fail "the restart on a migrated database ran DDL"
fi
# Recreate the database, then let the previous binary establish its actual
# schema before inserting a legacy task and starting the new binary.
smoke_db_drop "$db_name"
smoke_db_create "$db_name"
start "$tmp/old" "$MIGRATION_TEST_LISTEN"
if [[ "$smoke_db_engine" == mysql ]]; then
  # tasks is a synced table on MySQL, which refuses a bare insert, so the
  # previous binary writes the legacy task through its own API.
  curl -fsS --max-time 10 -o /dev/null -H 'Authorization: Bearer test-token' -H 'Content-Type: application/json' \
    --data-binary '{"lane":"migration-test","title":"legacy","kind":"implement","project":"handoffkeep","new":true}' \
    "http://$MIGRATION_TEST_LISTEN/v1/tasks"
fi
stop
if [[ "$smoke_db_engine" == postgres ]]; then
  psql "$HANDOFFKEEP_TEST_DB_URL" -v ON_ERROR_STOP=1 <<'SQL'
INSERT INTO tasks(lane,title,kind,state,created_by,created_at,updated_at)
VALUES('migration-test','legacy','implement','backlog','test',now(),now());
SQL
fi
start "$tmp/new" "$MIGRATION_TEST_LISTEN"
if [[ "$smoke_db_engine" == mysql ]]; then
  # MySQL has no schema_version; 20261118-mysql-tasks is the migration that
  # gives tasks its expected column.
  found=$(smoke_mysql "$db_name" -e "SELECT EXISTS (SELECT 1 FROM tasks WHERE title='legacy' AND expected IS NULL) AND EXISTS (SELECT 1 FROM schema_migrations WHERE id='20261118-mysql-tasks')")
  [[ "$found" == 1 ]] || fail "the legacy task or the tasks migration record is missing after the upgrade"
else
  psql "$HANDOFFKEEP_TEST_DB_URL" -v ON_ERROR_STOP=1 -tAc "SELECT 1/(CASE WHEN EXISTS (SELECT 1 FROM tasks WHERE title='legacy' AND expected IS NULL) AND EXISTS (SELECT 1 FROM schema_version WHERE version=22) THEN 1 ELSE 0 END)"
fi
stop
printf 'migration-smoke: passed on %s\n' "$smoke_db_engine"
