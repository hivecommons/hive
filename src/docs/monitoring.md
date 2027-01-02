# Monitoring a hive with Prometheus and Grafana

This page is for operators who want to scrape a hive's Prometheus `/metrics` endpoint, chart it in Grafana and alert on it. The endpoint is implemented in `pkg/dashboard/metrics_prometheus.go`.

## Turning metrics on

`/metrics` is off by default: the route is not registered, so scrapes return 404. Two settings turn it on (both listed in [env-vars.md](env-vars.md) and the [operator reference](operator-reference.md)); the base Deployment reads each from an optional Secret key:

1. `HIVE_METRICS_ENABLED=1` (`1`, `true`, `yes` or `on`) registers `GET /metrics` on the dashboard port (3002). Read from the `hive-secrets` Secret.
2. `HIVE_METRICS_TOKEN` holds the bearer token scrapers must present. Read from the **dedicated `hive-metrics-token` Secret**, not from `hive-secrets`, so the scraper (for example the Prometheus Operator) can be granted read access to that one token and never to the hive's GitHub credentials or App key.

Set the flag in `hive-secrets` and create the token Secret, for example:

   ```sh
   kubectl -n <namespace> patch secret hive-secrets --type merge \
     -p '{"stringData":{"HIVE_METRICS_ENABLED":"1"}}'
   kubectl -n <namespace> create secret generic hive-metrics-token \
     --from-literal=HIVE_METRICS_TOKEN="$(openssl rand -hex 32)"
   ```

`src/deploy/k8s/deployment.yaml` maps those keys to environment variables (`secretKeyRef`, `optional: true`, so a missing `hive-metrics-token` Secret makes `/metrics` fail closed with 403 rather than crash-looping the pod). A commented template of the Secret sits at the end of `src/deploy/k8s/secret.yaml`. Roll the hive pod afterwards (`kubectl -n <namespace> rollout restart deployment/hive`) so the environment is re-read. If you deploy from a custom manifest, add the same two `secretKeyRef` env entries yourself; files mounted at `/secrets` are not exported as environment variables.

**Migrating from `hive-secrets`**: before this change the Deployment read `HIVE_METRICS_TOKEN` from `hive-secrets`. Copy the existing value into the new Secret before rolling out the new manifest, otherwise `/metrics` answers 403 until you do; afterwards the key can be dropped from `hive-secrets`:

   ```sh
   kubectl -n <namespace> create secret generic hive-metrics-token \
     --from-literal=HIVE_METRICS_TOKEN="$(kubectl -n <namespace> get secret hive-secrets \
       -o jsonpath='{.data.HIVE_METRICS_TOKEN}' | base64 -d)"
   # optional, once the new Secret is in place:
   kubectl -n <namespace> patch secret hive-secrets --type json \
     -p '[{"op":"remove","path":"/data/HIVE_METRICS_TOKEN"}]'
   ```

### Why `/metrics` is fail-closed

The series include estimated cost, token and per-agent data. `/metrics` bypasses dashboard session auth, so the token is its only guard. Therefore:

| Situation | Response |
|---|---|
| Enabled, token configured, correct `Authorization: Bearer <token>` | 200 with the series |
| Enabled, token configured, missing or wrong bearer | 401 with `WWW-Authenticate` |
| Enabled, **no** `HIVE_METRICS_TOKEN` | 403 for every request, plus a startup warning in the hive log |
| Not enabled | 404 |

Enabling metrics without a token never serves the data unauthenticated.

## Adding the monitoring component to an overlay

The opt-in `monitoring` component under `src/deploy/kustomize/components/monitoring/` ships a `ServiceMonitor` for `/metrics`, a Deployment patch that sets `HIVE_METRICS_ENABLED=true`, and a `PrometheusRule` with the alerts below. Its `ServiceMonitor` takes the bearer token from the `hive-metrics-token` Secret key `HIVE_METRICS_TOKEN`, the same Secret the Deployment reads, so scraper and server always agree. Add it to the `components:` list of any overlay that includes the `k8s/` base:

```yaml
components:
  - ../../components/monitoring
```

Full prerequisites (Prometheus Operator CRDs, release label selectors) and the Secret setup are in the [component README](../deploy/kustomize/components/monitoring/README.md). Without the Prometheus Operator, use the plain `scrape_config` below.

## Metric families

All series carry a `hive_id` label. Cost series are **estimates** (token counts × list price), not a bill.

| Family | Meaning |
|---|---|
| `hive_estimated_cost_usd{model,source}`, `hive_estimated_cost_usd_by_agent{agent}`, `hive_estimated_cost_usd_total` | Cumulative estimated spend per model, per agent and overall. |
| `hive_backend_coins_total{backend,label}` | Cumulative backend coin usage, present only when an operator coin conversion is configured. |
| `hive_model_input_tokens_total{model}`, `hive_model_output_tokens_total{model}` | Cumulative tokens per model. |
| `hive_prs_by_model_total{model,outcome}` | Attributed PR outcomes per model. |
| `hive_pr_rework_by_model{model,metric}` | All-time rework evidence for merged attributed PRs. |
| `hive_reviews_by_model_pair_total{author_model,review_model,verdict}` | Review verdicts by author/reviewer model pair. A verdict whose reviewer model is missing or `unknown` is not counted. |
| `hive_review_outcome_prs{reviewed,outcome}`, `hive_review_outcome_median_hours_to_merge{reviewed}` | 30-day PR outcomes and median hours to merge, by reviewed cohort. |
| `hive_pr_followup_*` | PR follow-up routing (resumed, fallback, skipped, deferred, handoffs, pruned pointers). Appear only once follow-ups have run. |
| `hive_trajectory_*` | Trajectory review lane decisions: reviewed/skipped and the reasons, plus reviews that gave no verdict (`hive_trajectory_no_verdict_total{reason}`). |
| `hive_stage_*` | Central stage engine: derivations, rejected transitions (`hive_stage_transition_anomaly_total`), writer writes and healed duplicate pills. |
| `hive_sse_*` | Contribute live-activity stream ([#26075](https://github.com/hivecommons/hive/issues/26075)): `hive_sse_subscribers` (live subscribers, gauge), `hive_sse_events_dropped_total` (events discarded for a full subscriber buffer) and `hive_sse_streams_ended_total{reason}` (streams ended by close reason: `client_disconnect`, `write_error`, `registry_closed`). Process-local; the counters reset on restart. |
| `hive_admin_mcp_tool_calls_total{tool,outcome}` | Admin MCP `tools/call` requests answered by the HTTP endpoint, per allowlisted tool (or `unknown`) and outcome class (`success`, `invalid_request`, `forbidden`, `no_change`, `error`). The endpoint answers JSON-RPC errors with HTTP 200. An already-satisfied repository auto-merge request counts as `no_change` and logs at Info. Other tool call errors log at Warn. |
| `hive_meetings_companion_turn_hints_total{channel,outcome}` | Companion smart-turn hint requests answered by `POST /api/companion/meetings/{id}/turn` ([#29257](https://github.com/hivecommons/hive/issues/29257)). The channel is `call`, `mic` or `unknown` for a missing or invalid channel. The outcome is `accepted` (HTTP 204), `invalid` (HTTP 400 for an invalid channel, sequence number or probability) or `refused` (the meetings service rejected the hint). Each series appears on its first count and resets on restart. |
| `hive_dashboard_requests_total{method,route,status_class}`, `hive_dashboard_request_duration_seconds{method,route,status_class}` | Dashboard requests and their latency histogram. `route` is the route pattern (`GET /api/runs/{key}`), never the concrete path; `status_class` is `1xx` to `5xx`. A stream or websocket is recorded once, when it closes. |
| `hive_hub_requests_total{method,route,status_class}`, `hive_hub_request_duration_seconds{method,route,status_class}` | The same for the hub control plane, served by the hub's own `/metrics` (see [Scraping a hub](#scraping-a-hub)). The hub's WebSocket routes are not requests: each hijacked session is counted once on `hive_hub_connections_total{method,route}` instead. |
| `hive_hub_tunnel_failures_total{reason}`, `hive_hub_connections_total{method,route}`, `hive_hub_webhook_pending_dropped_total{reason}` | Hub tunnel requests the hub refused or could not deliver, by fixed reason (`gate_rejected`, `tunnel_offline`, `tunnel_unreachable`); hijacked (WebSocket) sessions by route pattern; and deferred GitHub App installation webhooks the hub discarded undelivered, by reason (`expired`, `no_hive`) ([#29018](https://github.com/hivecommons/hive/issues/29018)). Served by the hub's `/metrics` ([#28530](https://github.com/hivecommons/hive/issues/28530)); the tunnel-failure counter is the series to alert on when tunnels break. |
| `hive_forgestate_*` | ForgeState cache gauges and counters ([#28531](https://github.com/hivecommons/hive/issues/28531)): `hive_forgestate_drift{repo}` (items the last reconcile found wrong), `hive_forgestate_stale{repo}` (1 while the repo's snapshot is stale), and the counters `hive_forgestate_reconcile_total{repo,result}`, `hive_forgestate_webhook_patch_total{repo,result}`, `hive_forgestate_writethrough_total{repo,op}`, `hive_forgestate_readthrough_total{repo,result}`, `hive_forgestate_budget_denied_total{bucket}` (gate denials, any operation; a denied reconcile also leaves the repo stale). ForgeState is opt-in and no series appear until it records its first sample, so hives with it disabled expose none. |

The authoritative list is the comment block at the top of `pkg/dashboard/metrics_prometheus.go`; `curl` the endpoint to see what your hive exports.

Starting points for the ForgeState series — the two expressions the monitoring component alerts on (`HiveForgeStateSnapshotStale` and `HiveForgeStateBudgetDenied` below):

```promql
# stale ForgeState repository snapshots
sum by (hive_id, repo) (hive_forgestate_stale == 1)

# ForgeState GitHub calls denied by the adaptive GitHub budget
sum by (hive_id, bucket) (increase(hive_forgestate_budget_denied_total[30m]))
```

### Request rate, errors and latency

The request series ([#28204](https://github.com/hivecommons/hive/issues/28204)) are the OpenTelemetry instruments `dashboard.requests`, `dashboard.request.duration`, `hub.requests` and `hub.request.duration`; the hub's `/metrics` also serves its `hub.tunnel.failures`, `hub.connections` and `hub.webhook.pending.dropped` counters ([#28530](https://github.com/hivecommons/hive/issues/28530)). They need no OTLP collector; with one configured they go to both places. Counters restart at zero with the process. The monitoring component ships no alert on them, because a useful threshold depends on the deployment. Starting points:

```promql
# share of dashboard requests answered 5xx
sum by (hive_id) (rate(hive_dashboard_requests_total{status_class="5xx"}[5m]))
  / sum by (hive_id) (rate(hive_dashboard_requests_total[5m]))

# 95th percentile hub latency per route
histogram_quantile(0.95, sum by (le, route) (rate(hive_hub_request_duration_seconds_bucket[5m])))

# tunnel requests the hub refused or could not deliver, by reason
sum by (hive_id, reason) (rate(hive_hub_tunnel_failures_total[5m]))
```

### Scraping a hub

A hub (`HIVE_MODE=hub`) is a separate process with its own `GET /metrics` on the hub port. It takes the same two environment variables and fails closed in the same way, but serves only the `hive_hub_*` request, tunnel-failure, connection and dropped-pending-webhook series. The monitoring component covers the `hive` Deployment only, so set the variables on the hub Deployment and add a scrape target for it yourself. The hub port is usually reachable from the internet: use a strong token, and one that differs from the spokes'.

## Alerts and runbooks

The alert rules ship with the monitoring component (`src/deploy/kustomize/components/monitoring/prometheusrule.yaml`, [#15438](https://github.com/hivecommons/hive/issues/15438)). Each alert's `runbook_url` points at the matching section of the component README; the same alerts are summarised below, and these anchors are kept stable:

- `#alert-reference` — one subsection per alert, titled with the alert name, giving what it means and what to do when it fires.

### Alert reference

Conditions are defined in the component's `prometheusrule.yaml` ([#15438](https://github.com/hivecommons/hive/issues/15438)). The six `hive-unattended-jobs` alerts ([#26069](https://github.com/hivecommons/hive/issues/26069)) watch the unattended backup, surgery-watchdog and CephFS usage-report CronJobs through standard kube-state-metrics series (`kube_job_status_failed`, `kube_cronjob_status_last_successful_time`), not Hive's own `/metrics`; they need kube-state-metrics (bundled with kube-prometheus-stack) on the cluster and never fire without it. The two `HiveCephUsageReport*` alerts additionally need the `ceph-usage-report` CronJob (applied separately, by default to the storage cluster) on the same cluster as the monitored hive. `HiveClankerAutoscalerRestarting` ([#28189](https://github.com/hivecommons/hive/issues/28189)) reads kube-state-metrics too and needs the [clanker autoscaler](clanker-autoscaler.md) on the same cluster.

#### HiveMetricsDown

Prometheus cannot scrape the hive's `/metrics`. Check the pod is running, then `curl` the endpoint with the bearer token: 404 means `HIVE_METRICS_ENABLED` is not set, 401 a wrong token, 403 a missing `HIVE_METRICS_TOKEN` (see the table above).

#### HiveCostBurnHigh

Estimated spend (`hive_estimated_cost_usd_total`) is rising faster than the configured threshold. Compare `hive_estimated_cost_usd_by_agent` and `hive_estimated_cost_usd` by model to find the driver, and pause or reduce that agent if the burn is unexpected.

#### HiveStageTransitionAnomalies

The stage engine is rejecting transitions (`hive_stage_transition_anomaly_total` is increasing). Check the hive log for the rejected transitions and the work items involved; a sustained increase suggests a writer is emitting invalid stage changes.

#### HiveNotificationAuthRejected

The Discord bot's polls are answered 401/403 (`hive_notification_auth_rejected` is 1), so Discord chat commands do not get through. Check the Discord bot token and the bot's channel permissions. The Slack, Telegram and Matrix bots are not covered.

#### HiveSSEEventsDropped

A subscriber to the contribute live-activity stream (`/api/contribute/events`) fell behind and the hive discarded events for it (`hive_sse_events_dropped_total` is increasing): until it reloads, that client renders stale queue data as current. The hive logs name each stream that fell behind. Occasional drops are benign — the client is told it is behind and reconnects — but a steady rate means subscribers cannot keep up. See the component README's `HiveSSEEventsDropped` section for the full runbook.

#### HiveSSEStreamWriteErrors

Contribute live-activity streams are ending on write errors (`hive_sse_streams_ended_total{reason="write_error"}` is increasing): the connection broke mid-stream. The browser's EventSource reconnects on its own, so isolated errors are routine; a hive whose streams keep failing never shows current data for long. See the component README's `HiveSSEStreamWriteErrors` section for the full runbook.

#### HiveNotificationDeliveryFailures

Chat or notification messages were dropped for a reason other than an auth rejection (`hive_notification_delivery_total{outcome=~"dropped|queue_full"}` is increasing — `HiveNotificationAuthRejected` covers auth): a message exhausted its send retries or was refused by the transport (`dropped`), or the send queue was full at enqueue (`queue_full`), so chat users and operators are not receiving messages. Check the hive logs and the `notification_delivery` check on `/api/health/deep`, which names the failing backend (see [notifications.md](notifications.md#delivery-health)). See the component README's `HiveNotificationDeliveryFailures` section for the full runbook.

#### HiveForgeStateSnapshotStale

A ForgeState repository snapshot has remained stale for 30 minutes. The last
reconcile did not produce a usable snapshot, so the cache keeps the previous
good snapshot as recovery data but refuses stale `ReadThrough` reads until a
later reconcile succeeds. Inspect the reconcile error logs and whether
ForgeState can still access the repository. See the component README's
`HiveForgeStateSnapshotStale` section for the full runbook.

#### HiveForgeStateBudgetDenied

The adaptive GitHub rate-limit budget denied a gated ForgeState GitHub call
in the last 30 minutes. The `bucket` label names the constrained rate-limit
bucket; the counter has no operation label, so the page may be driven by
denied reconciles, single-item reads or search calls. A denied reconcile
leaves the affected repository snapshot stale, other denials do not, so this
alert can fire without `HiveForgeStateSnapshotStale`. Check shared budget
pressure and the stale-snapshot alert, then follow the component README's
`HiveForgeStateBudgetDenied` section.

#### HiveNotificationPollStale

A chat bot has not completed a successful inbound poll in over 15 minutes (`time() - hive_notification_last_success_timestamp_seconds{direction="poll"} > 15 * 60`, [#29557](https://github.com/hivecommons/hive/issues/29557)), so chat commands are not getting through. It catches the silent case the other delivery alerts miss: a poll loop that stopped records no 401/403 and no failed send, and `/api/health/deep` keeps reporting the channel as delivering. Check the hive logs for the bot's poll loop and restart the hive pod if the loop has stopped; nothing restarts it in-process. Route the page to a receiver that does not depend on the silent chat channel. Only the poll direction is alerted, because send timestamps advance only with traffic. See the component README's `HiveNotificationPollStale` section for the full runbook.

#### HiveBackupJobFailed

A `hive-hub-backup` Job (the disaster-recovery backup CronJob in `hive-hub`) exited non-zero within the last hour — the backup binary fails the Job on purpose so this alert can fire. Check the Job's pod logs (image pull, spoke exec and OCI upload are the usual causes) and confirm the next scheduled run succeeds. Read from kube-state-metrics, not Hive's own `/metrics`.

#### HiveBackupStale

The `hive-hub-backup` CronJob has not completed successfully in over 26 hours, so at least one daily run has been missed or has failed and the newest stored archive is aging. Check whether the CronJob is suspended, its Jobs are failing, or the backup key, RBAC or Secret references have drifted; `hive-backup verify` checks the newest stored archive when run by hand.

#### HiveSurgeryWatchdogJobFailed

A `hive-surgery-watchdog` Job exited non-zero within the last hour. By design that means a Deployment sits at 0 replicas with no recorded surgery target — a hive serving 503 — or the watchdog itself is broken. Nothing is left to restore the replica count automatically: scale the Deployment back by hand and check the Job's pod logs.

#### HiveSurgeryWatchdogStale

The `hive-surgery-watchdog` CronJob has not completed successfully in over 30 minutes (six scheduled passes). While it is not completing, a config-surgery window that outlives its pod leaves the hive at 0 replicas with nothing to restore it. Check whether the CronJob is suspended or its Jobs are failing.

#### HiveCephUsageReportJobFailed

A `ceph-usage-report` Job (the daily CephFS usage report in `hive-ceph-report`) exited non-zero within the last hour, so that run produced no report: the report ConfigMap and the ntfy notification were not updated. The report script is read-only and fails the Job on any Ceph CLI or Kubernetes API error. Check the Job's pod logs (keyring or ConfigMap drift, RBAC changes and Ceph CLI timeouts are the usual causes) and confirm the next scheduled run succeeds. Read from kube-state-metrics, not Hive's own `/metrics`; fires only when the report CronJob runs on the same cluster as the monitored hive.

#### HiveCephUsageReportStale

The `ceph-usage-report` CronJob has not completed successfully in over 26 hours, so at least one daily report has been missed or has failed, and the only visibility into shared-pool fill, per-namespace usage and orphan subvolumes is silently aging. Check whether the CronJob is suspended, its Jobs are failing, or the keyring Secret has drifted; the newest stored report is in the `ceph-usage-report` ConfigMap. Fires only when the report CronJob runs on the same cluster as the monitored hive.

#### HiveClankerAutoscalerRestarting

The clanker autoscaler container restarted in the last 15 minutes: its scaling loop hung and failed the liveness probe, or the process died. While it is not completing rounds, the worker pools do not follow demand. Check the pod's events (`kubectl -n hive-clankers describe pod -l clanker-role=autoscaler`) and the previous container's log.

## Scraping without Prometheus Operator

Use a plain `scrape_config` with `authorization`:

```yaml
scrape_configs:
  - job_name: hive
    metrics_path: /metrics
    authorization:
      type: Bearer
      credentials_file: /etc/prometheus/secrets/hive-metrics-token
    static_configs:
      - targets: ["hive.<namespace>.svc:3002"]
```

Mount the token as a file from the same value you stored in the `hive-metrics-token` Secret. Verify with:

```sh
curl -H "Authorization: Bearer $HIVE_METRICS_TOKEN" http://hive.<namespace>.svc:3002/metrics | head
```
