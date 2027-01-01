#!/usr/bin/env python3
"""Kill quota follow-up mutants with narrow tests and Go source overlays.

Store mutants require CI's MySQL service, the engine production runs on, so a
mutant of SQL text aims at the MySQL statement, trigger or migration. --no-db
runs only the mutants that need no database. No source file in the checkout is
modified.
"""

import argparse
import json
import os
from pathlib import Path
import subprocess
import tempfile


ROOT = Path(__file__).resolve().parent.parent
SCOPE = 'if !ok || !s.quotaScope(w, client, r.PathValue("key")) {'
MUTANTS = [
    (
        "balance-negative-accepted", "store/quota.go", False,
        "\tif x.Balance != nil && (math.IsNaN(*x.Balance) || math.IsInf(*x.Balance, 0) || *x.Balance < 0) {\n\t\treturn false\n\t}\n",
        "",
        "TestQuotaBalanceValidation", "balance",
    ),
    (
        "dedupe-removed", "store/quota.go", True,
        "\tif err == nil {\n\t\tvar existing QuotaObservation\n",
        "\terr = ErrNoRows // mutant: the duplicate lookup always misses\n\tif err == nil {\n\t\tvar existing QuotaObservation\n",
        "TestQuotaDedupe", "dedupe",
    ),
    (
        "confirmed-at-client-supplied", "store/quota.go", True,
        "\t// confirmed_at is server-owned: never store a client-supplied value.\n"
        "\tx.ConfirmedAt = nil\n",
        "",
        "TestQuotaDedupe", "confirmed_at",
    ),
    (
        "dedupe-includes-measured-at", "store/quota.go", True,
        "JSON_REMOVE(o.value, '$.measured_at') = JSON_REMOVE(CAST(? AS JSON), '$.measured_at')",
        "o.value = CAST(? AS JSON)",
        "TestQuotaDedupe", "dedupe freshness",
    ),
    (
        "confirmed-at-legacy-floor-removed", "store/quota.go", True,
        "GREATEST(COALESCE(confirmed_at, measured_at), measured_at, ?)",
        # MySQL's GREATEST answers NULL for a NULL argument, so the mutant
        # keeps a COALESCE and drops only the measured_at floor.
        "GREATEST(COALESCE(confirmed_at, CAST('1000-01-01' AS DATETIME(6))), ?)",
        "TestQuotaDedupe", "dedupe legacy floor",
    ),
    (
        "grant-generic-guard-first", "api/api.go", False,
        '\t\tk, v, ok := strings.Cut(line, "=")\n'
        '\t\tif id, isQuota := strings.CutPrefix(k, "HANDOFFKEEP_QUOTA_"); isQuota {\n',
        '\t\tk, v, ok := strings.Cut(line, "=")\n'
        '\t\tif !ok || v == "" {\n'
        '\t\t\treturn nil, nil, errors.New("invalid HANDOFFKEEP_AUTH_FILE")\n'
        '\t\t}\n'
        '\t\tif id, isQuota := strings.CutPrefix(k, "HANDOFFKEEP_QUOTA_"); isQuota {\n',
        "TestQuotaGrantFile", "quota grant refused startup",
    ),
    (
        "prune-flag-not-reset", "store/quota.go", True,
        "SET @hk_quota_prune = NULL",
        # The flag is a session variable; the mutant leaves it as the prune set it.
        "SET @hk_quota_prune = @hk_quota_prune",
        "TestQuotaRetention", "prune flag leaked",
    ),
    (
        "grant-unknown-client-refuses", "api/api.go", False,
        '\t\t\tfmt.Fprintf(os.Stderr, "handoffkeep: ignoring HANDOFFKEEP_QUOTA_ grants for unknown client %q\\n", id)\n'
        '\t\t\tdelete(grants, id)',
        '\t\t\treturn nil, nil, errors.New("quota grant for unknown client")',
        "TestQuotaGrantFile", "quota grant refused startup",
    ),
    (
        "grant-malformed-refuses", "api/api.go", False,
        '\t\t\t\tfmt.Fprintf(os.Stderr, "handoffkeep: ignoring invalid quota grant line %q\\n", line)\n'
        '\t\t\t\tcontinue',
        '\t\t\t\treturn nil, nil, errors.New("invalid quota grant line")',
        "TestQuotaGrantFile", "quota grant refused startup",
    ),
    (
        # MySQL records a migration by its ID, not in schema_version: its
        # steps must run again on the objects they already made.
        "migration-not-restartable", "store/migration_mysql_baseline.go", True,
        "CREATE TABLE IF NOT EXISTS quota_observations (",
        "CREATE TABLE quota_observations (",
        "TestQuotaStore", "idempotent migration",
    ),
    (
        "retention-deletes-referenced", "store/quota.go", True,
        "INTERVAL 90 DAY) AND id NOT IN (SELECT observation_id FROM quota_latest)", "INTERVAL 90 DAY)",
        "TestQuotaRetention", "retention",
    ),
    (
        "trigger-allows-arbitrary-delete", "store/migration_mysql_bulk_guards.go", True,
        "quota_history_bulk_delete BEFORE DELETE ON quota_observations FOR EACH ROW BEGIN IF COALESCE(@hk_bulk_load, 0) <> 1 AND COALESCE(@hk_quota_prune, 0) <> 1 THEN",
        "quota_history_bulk_delete BEFORE DELETE ON quota_observations FOR EACH ROW BEGIN IF 1 = 0 THEN",
        "TestQuotaRetention", "retention arbitrary delete allowed",
    ),
    (
        "scope-put-removed", "api/quota.go", False,
        'func (s Server) quotaPut(w http.ResponseWriter, r *http.Request) {\n'
        '\tclient, ok := s.quotaAuth(w, r)\n'
        '\t' + SCOPE + '\n'
        '\t\treturn\n'
        '\t}',
        'func (s Server) quotaPut(w http.ResponseWriter, r *http.Request) {\n'
        '\tclient, ok := s.quotaAuth(w, r)\n'
        '\tif !ok {\n'
        '\t\treturn\n'
        '\t}',
        "TestQuotaWriteScope", "observation: 400",
    ),
    (
        "scope-lease-removed", "api/quota.go", False,
        'func (s Server) quotaLease(w http.ResponseWriter, r *http.Request) {\n'
        '\tclient, ok := s.quotaAuth(w, r)\n'
        '\t' + SCOPE + '\n'
        '\t\treturn\n'
        '\t}',
        'func (s Server) quotaLease(w http.ResponseWriter, r *http.Request) {\n'
        '\tclient, ok := s.quotaAuth(w, r)\n'
        '\tif !ok {\n'
        '\t\treturn\n'
        '\t}',
        "TestQuotaWriteScope", "POST /v1/quota/accounts/codex:0123456789abcdef/lease: 400",
    ),
    (
        "scope-release-removed", "api/quota.go", False,
        'func (s Server) quotaRelease(w http.ResponseWriter, r *http.Request) {\n'
        '\tclient, ok := s.quotaAuth(w, r)\n'
        '\t' + SCOPE + '\n'
        '\t\treturn\n'
        '\t}',
        'func (s Server) quotaRelease(w http.ResponseWriter, r *http.Request) {\n'
        '\tclient, ok := s.quotaAuth(w, r)\n'
        '\tif !ok {\n'
        '\t\treturn\n'
        '\t}',
        "TestQuotaWriteScope", "DELETE /v1/quota/accounts/codex:0123456789abcdef/lease: 400",
    ),
]


def run_test(package, test, overlay=None):
    command = ["go", "test", "-p", "1", "-count=1", "-timeout=2m"]  # bounded by go test
    if overlay:
        command += ["-overlay", str(overlay)]
    command += ["./internal/" + package, "-run", "^" + test + "$"]
    env = dict(os.environ, GOMAXPROCS="2")
    return subprocess.run(command, cwd=ROOT, env=env, text=True,
                          stdout=subprocess.PIPE, stderr=subprocess.STDOUT)


def main():
    parser = argparse.ArgumentParser(description=__doc__)
    parser.add_argument("--no-db", action="store_true")
    args = parser.parse_args()
    if not args.no_db and not os.environ.get("HANDOFFKEEP_TEST_MYSQL_URL"):
        parser.error("HANDOFFKEEP_TEST_MYSQL_URL is required; use --no-db locally")
    selected = [m for m in MUTANTS if not (args.no_db and m[2])]
    with tempfile.TemporaryDirectory(prefix="hk-quota-mutants-") as work:
        for name, relative, _, old, new, test, assertion in selected:
            source = ROOT / "internal" / relative
            original = source.read_text()
            if original.count(old) != 1:
                raise SystemExit(f"{name}: expected exactly one mutation target")
            package = relative.split("/")[0]
            baseline = run_test(package, test)
            if baseline.returncode != 0:
                raise SystemExit(f"{name}: baseline failed\n{baseline.stdout}")
            replacement = Path(work) / "mutant.go"
            replacement.write_text(original.replace(old, new))
            overlay = Path(work) / "overlay.json"
            overlay.write_text(json.dumps({"Replace": {str(source): str(replacement)}}))
            result = run_test(package, test, overlay)
            output = result.stdout
            if (result.returncode == 0 or "--- FAIL: " + test not in output
                    or assertion not in output or "panic:" in output
                    or "[build failed]" in output):
                raise SystemExit(f"ALIVE/invalid {name}\n{output}")
            print(f"KILLED {name}: {test} failed its regression assertion", flush=True)
    print(f"Killed {len(selected)}/{len(selected)} quota mutants", flush=True)


if __name__ == "__main__":
    main()
