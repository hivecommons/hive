# Prometheus Monitoring Kustomize Component

This opt-in Kustomize component configures Prometheus Operator monitoring for
Hive.

It provides:
- A `ServiceMonitor` (`monitoring.coreos.com/v1`) targeting Hive's `/metrics`
  endpoint on the `dashboard` port (3002).
- A Deployment patch enabling metrics collection via `HIVE_METRICS_ENABLED=true`
  and wiring `HIVE_METRICS_TOKEN` from the dedicated `hive-metrics-token` Secret
  (marked optional so a missing token fails closed with 403 rather than crashing the pod).
- Bearer token authentication for the scraper via `authorization.credentials`
  referencing `HIVE_METRICS_TOKEN` in `hive-metrics-token`, so the Prometheus
  Operator can be granted read access to that Secret alone and never needs
  `hive-secrets` (GitHub token, App key).

## Prerequisites

- **Prometheus Operator**: The `ServiceMonitor` CustomResourceDefinition must be
  installed on the cluster (e.g. via `kube-prometheus-stack`). With
  `kube-prometheus-stack` default values Prometheus only selects ServiceMonitors
  labelled `release: <your-helm-release>`; add that label (e.g. via a `labels:`
  patch in your overlay) or set
  `prometheus.prometheusSpec.serviceMonitorSelectorNilUsesHelmValues=false`.
  The same `release` label caveat applies to the `PrometheusRule` via
  `ruleSelectorNilUsesHelmValues`.
- **kube-state-metrics** (bundled with `kube-prometheus-stack`) for the six
  `hive-unattended-jobs` alerts and `HiveClankerAutoscalerRestarting` below:
  they read standard `kube_job_status_failed`,
  `kube_cronjob_status_last_successful_time` and
  `kube_pod_container_status_restarts_total` series rather than Hive's own
  `/metrics`. Without kube-state-metrics those seven alerts simply never fire;
  the nine `hive` group alerts are unaffected.
  `HiveClankerAutoscalerRestarting` additionally needs the
  [clanker autoscaler](../../../../docs/clanker-autoscaler.md) running in
  `hive-clankers` on the same cluster as this Prometheus.
  The two `HiveCephUsageReport*` alerts additionally need the
  `ceph-usage-report` CronJob (applied separately via
  `src/deploy/vllm-d/ceph-usage-report`, by default to the storage cluster)
  running on the same cluster as this Prometheus; on any other cluster their
  series never appear and they stay silent.
- **Metrics Token**: Create a dedicated `hive-metrics-token` Secret in the
  `hive` namespace with a `HIVE_METRICS_TOKEN` key (commented template at the
  end of `src/deploy/k8s/secret.yaml`). The ServiceMonitor and the base Hive
  Deployment (`src/deploy/k8s/deployment.yaml`) both read the token from it,
  so scraper and server always agree, and `hive-secrets` (GitHub token, App
  key) never has to be readable by the scraper.

```bash
kubectl -n hive create secret generic hive-metrics-token \
  --from-literal=HIVE_METRICS_TOKEN="$(openssl rand -hex 32)"
```

**Migrating from `hive-secrets`**: earlier versions of this component and of
the base Deployment read `HIVE_METRICS_TOKEN` from `hive-secrets`. Copy the
existing value into the new Secret before upgrading, otherwise `/metrics`
answers 403 until you do:

```bash
kubectl -n hive create secret generic hive-metrics-token \
  --from-literal=HIVE_METRICS_TOKEN="$(kubectl -n hive get secret hive-secrets \
    -o jsonpath='{.data.HIVE_METRICS_TOKEN}' | base64 -d)"
```

Afterwards the `HIVE_METRICS_TOKEN` key can be removed from `hive-secrets`
(see [monitoring.md](../../../../docs/monitoring.md) for the exact command).

## Usage

The component patches the Hive Deployment, so it only applies to overlays that
include the `k8s/` base (`standalone`, `openshift`, `kind`). The policy-only
overlays (`openshift-netadmin`, `backup-exec-restriction`) fail with
`no matches for Id Deployment.v1.apps/hive.hive`.

Add the component to the overlay's `kustomization.yaml`:

```yaml
components:
  - ../../components/monitoring
```

Then build the overlay, for example `overlays/standalone`:

```bash
kubectl kustomize src/deploy/kustomize/overlays/standalone
```

## Security

Hive's `/metrics` endpoint exposes sensitive operational and financial metrics,
including estimated AI model costs and token usage totals. Access is guarded by
a mandatory bearer token (`HIVE_METRICS_TOKEN`, stored in the `hive-metrics-token` Secret). If metrics are enabled without
a token, Hive fails closed and returns HTTP 403 Forbidden to any scraper.

## Alerts

The component ships a `PrometheusRule` (`prometheusrule.yaml`) with seventeen
alerts in three groups. The `hive` group uses only series Hive exports today;
the `hive-unattended-jobs` group (#26069) uses standard kube-state-metrics
series to turn the failed Jobs of the unattended CronJobs into alerts, and the
`hive-clanker-autoscaler` group (#28189) uses them to report autoscaler
restarts (see Prerequisites above). Each alert carries `summary`, `description` and a `runbook_url` pointing
at the matching section below.

| Alert | Fires when | Severity |
| --- | --- | --- |
| `HiveMetricsDown` | `up{job="hive"} == 0` for 10m | critical |
| `HiveCostBurnHigh` | `increase(hive_estimated_cost_usd_total[1h])` is above the threshold | warning |
| `HiveStageTransitionAnomalies` | `increase(hive_stage_transition_anomaly_total[30m]) > 0` | warning |
| `HiveNotificationAuthRejected` | `hive_notification_auth_rejected == 1` for 5m | warning |
| `HiveSSEEventsDropped` | `increase(hive_sse_events_dropped_total[30m]) > 0` | warning |
| `HiveSSEStreamWriteErrors` | `increase(hive_sse_streams_ended_total{reason="write_error"}[30m]) > 0` | warning |
| `HiveNotificationDeliveryFailures` | `increase(hive_notification_delivery_total{outcome=~"dropped\|queue_full"}[30m]) > 0` | warning |
| `HiveForgeStateSnapshotStale` | `hive_forgestate_stale == 1` for 30m | warning |
| `HiveForgeStateBudgetDenied` | `increase(hive_forgestate_budget_denied_total[30m]) > 0` | warning |
| `HiveNotificationPollStale` | `time() - hive_notification_last_success_timestamp_seconds{direction="poll"} > 15 * 60` | warning |
| `HiveBackupJobFailed` | a `hive-hub-backup-*` Job failed in the last hour | warning |
| `HiveBackupStale` | `hive-hub-backup` last succeeded more than 26h ago | critical |
| `HiveSurgeryWatchdogJobFailed` | a `hive-surgery-watchdog-*` Job failed in the last hour | critical |
| `HiveSurgeryWatchdogStale` | `hive-surgery-watchdog` last succeeded more than 30m ago | warning |
| `HiveCephUsageReportJobFailed` | a `ceph-usage-report-*` Job failed in the last hour | warning |
| `HiveCephUsageReportStale` | `ceph-usage-report` last succeeded more than 26h ago | warning |
| `HiveClankerAutoscalerRestarting` | the `clanker-autoscaler` container restarted in the last 15m | warning |

`HiveMetricsDown` assumes the scrape `job` label is `hive`. The Prometheus
Operator sets `job` from the Service name, which is `hive` in this repository's
manifests.

The `hive-unattended-jobs` rules live in a second group, so the
`HiveCostBurnHigh` patch path below (`/spec/groups/0/rules/1`) keeps working
unchanged.

### HiveMetricsDown

Prometheus cannot scrape `/metrics`. Check that the pod is running
(`kubectl -n hive get pods`), then that `HIVE_METRICS_TOKEN` is set in
`hive-metrics-token` and that the `ServiceMonitor` credentials point at it. A wrong
or missing token makes Hive answer 403, which also sets `up` to 0.

### HiveCostBurnHigh

Estimated LLM spend (token counts times list price) rose by more than the
threshold in one hour. The default is 50 USD per hour, high enough to stay quiet
on a normal hive. Check the dashboard Cost card or `GET /api/cost` for the model
or agent driving it, and pause that agent if the spend is unexpected.

Set your own threshold with a Kustomize patch in your overlay:

```yaml
patches:
  - target:
      group: monitoring.coreos.com
      kind: PrometheusRule
      name: hive
    patch: |-
      - op: replace
        path: /spec/groups/0/rules/1/expr
        value: increase(hive_estimated_cost_usd_total[1h]) > 10
```

### HiveStageTransitionAnomalies

Hive's stage engine rejected one or more label transitions in the last 30
minutes. The `kind`, `from` and `to` labels name the rejected transition. Look
for the matching `stage transition` warnings in the hive logs and for items
stuck in an unexpected stage.

### HiveNotificationAuthRejected

The Discord bot's polls have been answered 401/403 for 5 minutes. The `backend`
label names the delivery backend (`discord`). Check that the bot token is current
and that the bot can still read the channel (see
[notifications.md](../../../../docs/notifications.md#delivery-health)). The alert
clears on the next poll that is not answered 401/403. Route it to a receiver that
does not depend on the rejected bot. Only the Discord bot reports poll rejection:
the Slack, Telegram and Matrix bots are not covered.

### HiveSSEEventsDropped

A subscriber to the contribute live-activity stream
(`GET /api/contribute/events`) fell behind and the hive discarded events for
it: its per-subscriber buffer was full, so until the dashboard reloaded, that
client rendered stale queue data as current. The hive logs name each stream
that fell behind (a WARN starting `subscriber fell behind; events discarded`
with the count); `hive_sse_events_dropped_total` on `/metrics` is the running
total. Occasional drops on a busy hive are benign — the client is told it is
behind (a `gap` frame) and EventSource reconnects — but a hive that drops
events steadily has subscribers that cannot keep up (slow clients, a wedged
connection, a proxy buffering the stream despite `X-Accel-Buffering: no`).
Check `hive_sse_subscribers` for a subscriber count that no longer matches
real usage, and the hive logs for the same subscriber repeatedly falling
behind. The counter is process-local and resets on restart; the alert reads
`increase()` over 30 minutes, so a restart alone does not fire it.

### HiveSSEStreamWriteErrors

Contribute live-activity streams ended with a write error: the connection
broke mid-stream (a client that went quiet without disconnecting, a proxy
timeout, or a wedged connection the heartbeat exposed). Each end is logged at
WARN (`[contribute-sse] stream ended`, `reason write_error`, with the
duration) and counted in `hive_sse_streams_ended_total{reason="write_error"}`
— a healthy hive exports that series at 0. The browser's EventSource
reconnects on its own, so isolated write errors are routine; a hive whose
streams keep ending this way never shows current data for long. If the ends
cluster with short durations, suspect something between the client and the
pod (proxy timeouts, load balancer idle limits); long durations followed by a
burst suggest clients suspending (laptops sleeping, tabs backgrounded). The
counter is process-local and resets on restart; the alert reads `increase()`
over 30 minutes, so a restart alone does not fire it.

### HiveNotificationDeliveryFailures

Chat or notification messages were dropped for a reason other than an auth
rejection (`HiveNotificationAuthRejected` covers that). The `outcome` label is
`dropped` (the message exhausted its send retries or the transport refused it)
or `queue_full` (the send queue was full at enqueue). Check the hive logs for the
send warnings and the `notification_delivery` check on `/api/health/deep`, which
also names the failing backend (see
[notifications.md](../../../../docs/notifications.md#delivery-health)). The
counter is process-local and resets on restart; the alert reads `increase()` over
30 minutes, so a restart alone does not fire it. Route it to a receiver that does
not depend on the failing chat channel. `poll_failed` is not alerted: it is
visible only through the deep-health streak warning. `rate_limited` is not
alerted either: the channel's own cooldown holds the message back (neither
delivered nor rejected), and it does not count into the send-failure streak.

### HiveForgeStateSnapshotStale

A ForgeState repository snapshot has remained stale for 30 minutes. The last
reconcile did not produce a usable snapshot, so the cache keeps the previous
good snapshot as recovery data but refuses stale `ReadThrough` reads until a
later reconcile succeeds. Check the hive logs for the repository's reconcile
errors and compare
`hive_forgestate_reconcile_total{result="error"}` with the denials covered by
`HiveForgeStateBudgetDenied` below. Confirm the repository is still enabled in
the ForgeState configuration and that the hive's GitHub credentials can list
it. The alert clears after a reconcile records `hive_forgestate_stale=0`.

### HiveForgeStateBudgetDenied

The adaptive GitHub rate-limit budget denied at least one gated ForgeState
GitHub call in the last 30 minutes. The counter has no operation label, so the
page may be driven by denied reconciles, single-item reads or search calls;
the `bucket` label identifies the blocked GitHub rate-limit bucket. A denied
reconcile also leaves the affected repository snapshot stale, a denied read or
search does not, so this alert can fire without
`HiveForgeStateSnapshotStale`. On a stock deployment the default gate budgets
only the search bucket and no in-tree call uses it yet (readers adopt it
through `Store.Admit` in phase 2), so a firing alert points at a custom gate
or a phase-2 search reader being throttled. Check current GitHub rate-limit
pressure and other workloads using the same bucket, then look for the
neighboring stale-snapshot alert and reconcile errors in the hive logs. A
denial can be healthy protection when the shared budget is constrained;
repeated denials mean ForgeState is no longer keeping the cache current, so
review the budget pace and workload demand rather than disabling the gate.

### HiveNotificationPollStale

A chat bot has not completed a successful inbound poll in over 15 minutes, so
chat commands are not reaching the hive. This is the silent failure the other
delivery alerts cannot see: a poll loop that stopped records nothing, so
`hive_notification_auth_rejected` stays 0, no send is attempted or dropped, and
the `notification_delivery` check on `/api/health/deep` still reports the
channel as delivering. The frozen
`hive_notification_last_success_timestamp_seconds{direction="poll"}` is the
only trace. The `backend` label names the bot (`discord`; only the Discord bot
reports polls).

Check the hive logs for the bot's poll loop: a loop that exited when its
context was cancelled logs nothing further, and a loop that is still running
but failing every poll logs poll warnings (with `poll_failed` climbing in
`hive_notification_delivery_total`). If `HiveNotificationAuthRejected` is also
firing, fix the token or permissions first. Otherwise restart the hive pod
(`kubectl -n hive rollout restart deployment/hive`): nothing restarts a stopped
poll loop in-process. The alert clears on the next successful poll. The series
is absent until a bot's first successful poll, so a loop that never polled
after a restart does not fire it. Route it to a receiver that does not depend
on the silent chat channel. Only the poll direction is alerted: send
timestamps advance only when there is traffic, so a quiet channel would look
stale.

### HiveBackupJobFailed

A `hive-hub-backup` Job (disaster-recovery backup, `src/deploy/k8s/backup-cronjob.yaml`,
daily 03:17 UTC in `hive-hub`) exited non-zero within the last hour. The backup
binary fails the Job on purpose so this alert can fire. The newest stored
archive is unchanged. Check the Job's pod logs — image pull, spoke exec and OCI
upload are the usual causes — and confirm the next scheduled run succeeds. The
alert is edge-based (it fires for the first hour a Job is failed) and re-arms after
an hour; `HiveBackupStale` below is the persistent signal while the backup is
not succeeding.

### HiveBackupStale

The `hive-hub-backup` CronJob has not completed successfully in over 26 hours,
so at least one daily run has been missed or has failed. Backups are the only
recovery path for the hub PVC and every spoke's credentials
(see `docs/HUB_DISASTER_RECOVERY.md` in the repository root), so the newest
archive is silently aging. Check whether the CronJob is suspended
(`kubectl -n hive-hub get cronjob hive-hub-backup`), whether its Jobs are
failing (`kubectl -n hive-hub get jobs`), and whether the backup key, RBAC or
Secret references have drifted. `hive-backup verify` checks the newest stored
archive when run by hand.

### HiveSurgeryWatchdogJobFailed

A `hive-surgery-watchdog` Job (break-glass config-surgery watchdog,
`src/deploy/k8s/surgery-watchdog-cronjob.yaml`, every 5 minutes in `hive`)
exited non-zero within the last hour. Read the Job's pod logs first
(`kubectl -n hive logs job/<job_name>`, with the alert's `job_name` label).

A line starting `ALERT:` means the `hive` Deployment is at 0 replicas with no
recorded surgery target, so it is serving 503 (as in the 2026-12-02/03
incident) and nothing will restore it automatically. Scale it back by hand to
the replica count your overlay sets (the shipped manifest uses 1):

```bash
kubectl -n hive scale deployment/hive --replicas=1
```

If the 0 replicas are a deliberate pause, `hive config-surgery begin` cannot
record a target for it: `begin` refuses a Deployment that is already at 0.
Suspend the watchdog for the length of the pause instead, and silence
`HiveSurgeryWatchdogStale` and `HiveMetricsDown`, which fire while it lasts:

```bash
kubectl -n hive patch cronjob hive-surgery-watchdog -p '{"spec":{"suspend":true}}'
```

After scaling the Deployment back up, run the same command with
`"suspend":false`.

Without an `ALERT:` line the pass failed before it finished (or never ran), and
the hive may still be down, for example when the scale-up itself failed. Check
it before debugging the watchdog:

```bash
kubectl -n hive get deployment hive -o yaml
```

If `spec.replicas` is 0, this is not a deliberate pause, and the
`hive.io/config-surgery-window-end` annotation is absent or in the past, scale
it back by hand. Use the count from a `restoring hive/hive to N replicas` error
in the log or from the `hive.io/config-surgery-prior-replicas` annotation;
failing both, use the count your overlay sets. Then fix the watchdog (for
example its image, RBAC or API access), because it will not restore a drained
hive until a pass succeeds.

### HiveSurgeryWatchdogStale

The `hive-surgery-watchdog` CronJob has not completed successfully in over 30
minutes, so the last six scheduled passes have not succeeded. While it is not
completing, a config-surgery window that outlives its pod leaves the hive at 0
replicas with nothing to restore it. Check whether the CronJob is suspended or
its Jobs are failing; `HiveSurgeryWatchdogJobFailed` fires alongside this when
the passes are failing loudly rather than not running at all.

### HiveCephUsageReportJobFailed

A `ceph-usage-report` Job (CephFS usage report,
`src/deploy/vllm-d/ceph-usage-report/cronjob.yaml`, daily 06:23 UTC in
`hive-ceph-report`) exited non-zero within the last hour, so that run produced
no report: the `ceph-usage-report` ConfigMap and the ntfy notification were not
updated. The report script is read-only and fails the Job on any Ceph CLI or
Kubernetes API error. Check the Job's pod logs — keyring or ConfigMap drift,
RBAC changes and Ceph CLI timeouts are the usual causes — and confirm the next
scheduled run succeeds. The alert is edge-based like `HiveBackupJobFailed`
above; `HiveCephUsageReportStale` below is the persistent signal while the
report is not succeeding. It only fires when the report CronJob runs on the
same cluster as this Prometheus (see Prerequisites).

### HiveCephUsageReportStale

The `ceph-usage-report` CronJob has not completed successfully in over 26
hours, so at least one daily report has been missed or has failed. The report
ConfigMap and the ntfy notification are the only visibility into shared-pool
fill, per-namespace usage and orphan subvolumes, so that picture is silently
aging. Check whether the CronJob is suspended
(`kubectl -n hive-ceph-report get cronjob ceph-usage-report`), whether its Jobs
are failing, and whether the keyring Secret has drifted; the newest stored
report is in the `ceph-usage-report` ConfigMap (`summary.txt`, `report.json`).
It only fires when the report CronJob runs on the same cluster as this
Prometheus (see Prerequisites).

### HiveClankerAutoscalerRestarting

The [clanker autoscaler](../../../../docs/clanker-autoscaler.md) container
restarted in the last 15 minutes. Either its scaling loop hung and the
`livenessProbe` killed it, or the process died. While it is not completing
rounds, the `clanker-<role>` replica counts do not follow demand. Check the
pod's events (a failed probe logs `LIVENESS FAILED`) and the previous
container's log:

```bash
kubectl -n hive-clankers describe pod -l clanker-role=autoscaler
kubectl -n hive-clankers logs deployment/clanker-autoscaler --previous
```

### Validating the rules

`promtool` reads plain rule files, not the `PrometheusRule` resource.
`src/scripts/check-prometheusrule.sh` extracts `spec.groups`, runs
`promtool check rules` (the script needs `promtool` and `yq` on PATH), and runs the unit tests in `tests/` that force each
alert to fire. It also verifies that each `hive_*` series used by an alert is
exported by `/metrics`. CI runs it through
`.github/workflows/prometheusrule-check.yml`.

To see each alert fire on a kind cluster: scale the Deployment to 0 for
`HiveMetricsDown`, patch the cost threshold to `> 0` for `HiveCostBurnHigh`,
trigger a rejected transition for `HiveStageTransitionAnomalies`, give the
Discord bot a revoked token for `HiveNotificationAuthRejected`, suspend a
`curl -N` subscriber of `/api/contribute/events` (SIGSTOP) and post
contribute activity for `HiveSSEEventsDropped`, kill a subscriber
mid-stream for `HiveSSEStreamWriteErrors`, and point the ntfy notification
channel's `server` at an unreachable URL so a send fails and lands as
`outcome="dropped"` for `HiveNotificationDeliveryFailures`. For
`HiveNotificationPollStale`, block the pod's egress to `discord.com` for 15
minutes so every Discord bot poll fails. To exercise
`HiveForgeStateSnapshotStale`, make a configured repository's reconcile fail
for 30 minutes. `HiveForgeStateBudgetDenied` cannot be fired on a stock
deployment — the default gate budgets only the search bucket and no in-tree
call uses it yet — so its firing path is covered by the promtool fixtures in
`tests/prometheusrule_test.yaml` instead. For the
`hive-unattended-jobs` alerts (which need kube-state-metrics on the cluster):
break the backup command for `HiveBackupJobFailed`, suspend a CronJob past its
freshness threshold for `HiveBackupStale` / `HiveSurgeryWatchdogStale` /
`HiveCephUsageReportStale`, leave a Deployment at 0 replicas with no recorded
target for `HiveSurgeryWatchdogJobFailed`, and break the report's Ceph
credentials for `HiveCephUsageReportJobFailed` (the report CronJob must be
applied to the same cluster). For `HiveClankerAutoscalerRestarting`, set
`HIVE_URL` to an empty value in `clanker-autoscaler-config` and restart the
Deployment, so the autoscaler crash-loops.

## Grafana dashboard

The component also generates a `hive-grafana-dashboard` ConfigMap from
`hive-metrics.json`, labelled `grafana_dashboard: "1"` so the
kube-prometheus-stack Grafana sidecar imports it. It targets Grafana 11 or
later and takes the Prometheus data source from a `datasource` variable, so no
UID is hardcoded. A `hive_id` variable filters by hive.

Rows and the series they read (all exported by `/metrics` today):

| Row | Series |
| --- | --- |
| Cost (estimated) | `hive_estimated_cost_usd_total`, `hive_estimated_cost_usd_by_agent`, `hive_estimated_cost_usd` |
| Tokens | `hive_model_input_tokens_total`, `hive_model_output_tokens_total` |
| PRs, reviews and rework | `hive_prs_by_model_total`, `hive_reviews_by_model_pair_total`, `hive_pr_rework_by_model` |
| PR follow-ups | `hive_pr_followup_resumed_total`, `_deferred_total`, `_handoffs_total`, `_fallback_total`, `_skipped_total` |
| Stage engine | `hive_stage_transition_anomaly_total`, `hive_stage_duplicate_pills_healed_total` |
| Contribute SSE | `hive_sse_subscribers`, `hive_sse_events_dropped_total`, `hive_sse_streams_ended_total` |
| ForgeState cache | `hive_forgestate_stale`, `hive_forgestate_budget_denied_total` |

The cost panels are estimates (token counts times list price), not billed
spend. The `hive_pr_followup_*` series appear only once the PR follow-up feature
has written its counter file, so those panels stay empty until then. The
`hive_sse_*` series are exported only by a hive serving the contribute
dashboard (a metrics-only server without an SSE registry emits none), and
their counters reset on restart. The `hive_forgestate_*` series appear only
after ForgeState is enabled and records its first sample.

If your Grafana sidecar only watches its own namespace, set the sidecar's
`searchNamespace` to include `hive` (or `ALL`).

`src/scripts/check-prometheusrule.sh` also checks that the dashboard is valid
JSON and that every `hive_*` metric the dashboard or alerts query is one
`/metrics` exports.
