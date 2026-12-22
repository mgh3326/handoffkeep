#!/usr/bin/env bash
# Apply the handoffkeep alert rules and operations board to Grafana.
# Run by hand after a merge that changes them; nothing applies them by itself.
#
#   ./apply.sh --dry-run     # prints each request; reads no credentials
#   GRAFANA_CLOUD_URL=… GRAFANA_CLOUD_SA_TOKEN=… ./apply.sh
#
# The token is a Grafana service-account token with the Editor role. It goes to
# curl through a file descriptor, never on the command line. PROM_DATASOURCE
# names the Prometheus data source that scrapes handoffkeep (default prom-oci).
# Both writes overwrite by uid, so a second run changes nothing. Needs curl, jq.
set -euo pipefail
cd -- "$(dirname -- "${BASH_SOURCE[0]}")"
folder=fleet-observability
group=handoffkeep
dry=0
case "${1:-}" in
--dry-run) dry=1 ;;
"") ;;
*) echo "usage: apply.sh [--dry-run]" >&2; exit 2 ;;
esac

if [ "$dry" = 1 ]; then
	url=https://grafana.invalid ds=PROM_DATASOURCE_UID
else
	: "${GRAFANA_CLOUD_URL:?is required}" "${GRAFANA_CLOUD_SA_TOKEN:?is required}"
	url=${GRAFANA_CLOUD_URL%/}
fi

call() { # METHOD PATH [BODY]
	if [ "$dry" = 1 ]; then
		printf '### %s %s%s\n%s\n' "$1" "$url" "$2" "${3:-}"
		return
	fi
	local args=(-sS --fail-with-body -m 30 -X "$1" -H 'Content-Type: application/json' -H 'X-Disable-Provenance: true')
	[ -n "${3:-}" ] && args+=(--data-binary @-)
	printf '%s' "${3:-}" | curl "${args[@]}" -H @<(printf 'Authorization: Bearer %s\n' "$GRAFANA_CLOUD_SA_TOKEN") "$url$2"
}

if [ "$dry" = 0 ]; then
	ds=$(call GET /api/datasources | jq -er --arg n "${PROM_DATASOURCE:-prom-oci}" '[.[]|select(.type=="prometheus" and .name==$n)|.uid]|if length==1 then .[0] else error("expected one Prometheus data source named \($n)") end')
	# The folder is shared and the receiver "empty" lives in the shared policy;
	# neither is created here.
	call GET "/api/folders/$folder" >/dev/null
fi

fill() { jq --arg ds "$ds" 'walk(if . == "${PROM_DATASOURCE_UID}" then $ds else . end)' "$1"; }

board=$(fill grafana-dashboard.json | jq -c --arg f "$folder" '{folderUid:$f,overwrite:true,message:"handoffkeep deploy/observability/apply.sh",dashboard:.}')
rules=$(fill grafana-alert-rules.json | jq -c .)
call POST /api/dashboards/db "$board"
echo
call PUT "/api/v1/provisioning/folder/$folder/rule-groups/$group" "$rules"
