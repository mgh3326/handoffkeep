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
expect stale-runner-starved no-rerun retry-decision
expect test-failure no-rerun retry-decision
expect attempt-two no-rerun retry-decision
expect non-main no-rerun retry-decision
expect dispatch no-rerun retry-decision
expect superseded-cancelled skip-superseded promote-decision
expect tip-cancelled continue promote-decision
expect superseded-recovered continue promote-decision
expect invalid-main-tip continue promote-decision

tmp=$(mktemp -d)
trap 'rm -rf "$tmp"' EXIT
cat > "$tmp/gh" <<'EOF'
#!/usr/bin/env bash
printf '%s' "${FAKE_GH_STDOUT:-[]}"
exit "${FAKE_GH_STATUS:-0}"
EOF
chmod +x "$tmp/gh"
got=$(PATH="$tmp:$PATH" FAKE_GH_STDOUT='{"message":"HTTP 500"}' FAKE_GH_STATUS=1 "$script" annotations example/repo 123)
[[ "$got" == '[]' ]] || { echo "failed annotation lookup: got $got, want []" >&2; exit 1; }
echo "annotation lookup error: []"
got=$(PATH="$tmp:$PATH" FAKE_GH_STDOUT='[{"message":"runner annotation"}]' FAKE_GH_STATUS=0 "$script" annotations example/repo 123)
[[ "$got" == '[{"message":"runner annotation"}]' ]] || { echo "successful annotation lookup: got $got" >&2; exit 1; }
echo "annotation lookup success: $got"
