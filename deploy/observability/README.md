# handoffkeep in Prometheus and Grafana

handoffkeep serves its metrics without a token on a loopback listener (the main
README, `HANDOFFKEEP_METRICS_LISTEN`). These files collect them and show them
(hk 9833). Merging changes nothing by itself: apply them, then look.

| File | What |
| --- | --- |
| `prometheus-scrape.yml` | The scrape job for the Prometheus on the serving host. |
| `grafana-alert-rules.json` | Rule group `handoffkeep` in folder `fleet-observability`. |
| `grafana-dashboard.json` | Board `handoffkeep-operations`: requests, error rate, latency, refusal codes, the YouTrack write state. |
| `apply.sh` | Writes the rules and the board to Grafana. |

## Scrape

Append `prometheus-scrape.yml` to `scrape_configs`, then send Prometheus SIGHUP
and check that `/api/v1/status/runtimeinfo` says `reloadConfigSuccess: true`.
Of each blue/green pair one target is up. A deploy restarts the counters; the
panels use `rate` and `increase`, which allow for that. Both services report
the same YouTrack gauges from the one database, so queries take their `max`.
To undo, remove the job and send SIGHUP again.

## Alert rules

| Rule | Fires when |
| --- | --- |
| `HandoffkeepYTWriteOpUnknown` | A write is `remote_unknown` for 10 minutes: YouTrack may or may not have it. See `handoffkeep youtrack ops --state remote_unknown`. |
| `HandoffkeepYTWriteOpPendingOld` | The oldest prepared or dispatched write is over 15 minutes old, for 5 minutes. The lane alert fires at 10 minutes. |

The lane fixes these, so they are recorded in Grafana and notify nobody
(operator decision 169): their receiver is `empty`, which has no integration.
When the metrics stop arriving a rule shows `NoData`.

## Apply

```sh
./apply.sh --dry-run
GRAFANA_CLOUD_URL=… GRAFANA_CLOUD_SA_TOKEN=… ./apply.sh
```

To undo, delete the rule group `handoffkeep` and the board
`handoffkeep-operations`.
