#!/usr/bin/env bash
set -euo pipefail

root=$(cd "$(dirname "$0")/.." && pwd)
script="$root/scripts/deploy-infra-retry.sh"

expect() {
	local fixture=$1 want=$2 got
	got=$("$script" "$3" < "$root/scripts/testdata/deploy-infra-retry/$fixture.json")
	if [[ "$got" != "$want" ]]; then
		echo "$fixture: got $got, want $want" >&2
		exit 1
	fi
	echo "$fixture: $got"
}

expect runner-not-acquired rerun-failed retry-decision
expect no-steps-started rerun-failed retry-decision
expect test-failure no-rerun retry-decision
expect attempt-two no-rerun retry-decision
expect non-main no-rerun retry-decision
expect dispatch no-rerun retry-decision
expect superseded-cancelled skip-superseded promote-decision
expect tip-cancelled continue promote-decision
