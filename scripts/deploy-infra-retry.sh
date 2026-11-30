#!/usr/bin/env bash
set -euo pipefail

usage() {
	echo "usage: $0 retry-decision | promote-decision" >&2
	exit 2
}

[[ $# == 1 ]] || usage
mode=$1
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
		  if .ci.conclusion == "cancelled" and .target_sha != .main_tip then
		    "skip-superseded"
		  else
		    "continue"
		  end
		' <<<"$input"
		;;
	*) usage ;;
esac
