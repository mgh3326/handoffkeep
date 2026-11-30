#!/usr/bin/env bash
set -euo pipefail

usage() {
	echo "usage: $0 retry-decision | promote-decision | annotations <repository> <check-run-id>" >&2
	exit 2
}

[[ $# -ge 1 ]] || usage
mode=$1
shift

if [[ "$mode" == annotations ]]; then
	[[ $# == 2 ]] || usage
	if annotations=$(gh api "repos/$1/check-runs/$2/annotations" 2>/dev/null) && jq -e 'type == "array"' >/dev/null <<<"$annotations"; then
		jq -c '.' <<<"$annotations"
	else
		echo '[]'
	fi
	exit 0
fi

[[ $# == 0 ]] || usage
input=$(cat)

case "$mode" in
	retry-decision)
		jq -er '
		  .run as $run |
		  (.jobs | length) > 0 and
		  $run.event == "push" and
		  $run.head_branch == "main" and
		  $run.run_attempt == 1 and
		  $run.conclusion == "failure" and
		  ($run.head_sha | test("^[0-9a-f]{40}$")) and
		  (.main_tip == $run.head_sha) and
		  ([.jobs[] | select(.conclusion != "success" and .conclusion != "skipped")] as $failed |
		   ($failed | length) > 0 and
		   all($failed[];
		     (.conclusion == "failure" or .conclusion == "cancelled") and
		     (([.annotations[]? | .message // "" | contains("The job was not acquired by Runner of type hosted even after multiple attempts")]
		       | any) or
		      (.steps != null and ([.steps[]? | .started_at != null] | any | not)))))
		  | if . then "rerun-failed" else "no-rerun" end
		' <<<"$input"
		;;
	promote-decision)
		jq -er '
		  if (.target_sha | test("^[0-9a-f]{40}$")) and
		     (.main_tip | test("^[0-9a-f]{40}$")) and
		     .ci.conclusion == "cancelled" and
		     .target_sha != .main_tip and
		     .ci_ok_success == false then
		    "skip-superseded"
		  else
		    "continue"
		  end
		' <<<"$input"
		;;
	*) usage ;;
esac
