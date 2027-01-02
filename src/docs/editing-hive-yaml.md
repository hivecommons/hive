# Editing `hive.yaml`

Use **Settings** if it has an editable control for your key. If it does not,
change the deployment's YAML. On a hosted hive with no shell or deployment
access, ask the hosting operator to make that change; viewing or exporting the
config does not let you write it back.

## What Settings can change

Search Settings using the full dotted key (for example,
`governor.labels.stage.engine.mode`). The [Settings guide](settings.md) lists
controls by tab, and the [operator reference](operator-reference.md#configuration-blocks)
explains the YAML keys. Common examples:

| Settings tab | Example editable YAML keys |
| --- | --- |
| General | `acmm_level` |
| Labels | `governor.labels.stage.engine.mode` |
| Repos | `project.repos`, `repos.<repo>.parent_autoclose` |
| Budget | `governor.budget.usd` |
| Dashboard | `dashboard.port`, `dashboard.subscription_gauge_header` |

The [Settings parity allowlist](../pkg/dashboard/settings_parity_allowlist.txt)
records per-key exceptions to the dialog coverage check, with comments on why
an exception exists. It is not a permissions list or an exact list of all
file-only keys: the check looks for YAML key references in the dialog, and some
keys have read-only displays or are set through another control. Check for an
editable control on your running version.

**`review.analysis_factcheck.*` is YAML-only.** The review controls in
Settings do not enable it. If you only have the dashboard, send the hosting
operator the [TechDocs YAML example](workflows/techdocs-assessment.md#independent-fact-check-before-a-person-reviews-optional)
with your drafter, reviewer and qualifying label; do not send your whole YAML.

## Find the file that survives restart

| Deployment | First-boot input | Where to edit an existing hive |
| --- | --- | --- |
| [Kubernetes](kubernetes-deployment.md) | `hive-config` ConfigMap, key `hive.yaml`, staged at `/etc/hive/hive.yaml` | `/data/hive.yaml.runtime` on the persistent volume. On newer manifests `/etc/hive/hive.yaml` links there; on older ones it is a copy. |
| [Podman / Quadlet](quickstart-podman.md) | `~/.config/hive/hive.yaml` (rootless) or `/etc/hive/hive.yaml` (rootful), mounted at `/etc/hive/hive.yaml` in the container | `/data/hive.yaml.runtime` in the `hive-data` volume. The seed mount is read-only. |
| [Docker Compose](quickstart-docker-compose.md) | `src/hive.yaml` in the checkout (`./hive.yaml` relative to `src/docker-compose.yaml`), mounted at `/etc/hive/hive.yaml` in the container | `/data/hive.yaml.runtime` in the Compose `hive-data` volume. The entrypoint can copy it over the bind-mounted file at boot. Docker Desktop on macOS follows this same rule. |
| Native `hive` binary on macOS or Linux | `/etc/hive/hive.yaml` by default, or the file specified at launch | The same file. For example, `hive --config ./hive.yaml` uses the file relative to the process's working directory. |

The repository's [macOS LaunchAgent example](../../launchd/com.hive.plist.example)
runs the agent supervisor, not the native `hive` server. It does not set the
server's config path.

`HIVE_CONFIG` sets the binary's default path; an explicit `--config` takes
precedence. The container entrypoint also honors `HIVE_CONFIG` and can redirect
the binary to the persisted file when the seed mount is read-only. For a
running deployment, check `metadata.persisted_path` in the JSON export or the
`boot: config source of truth` log, which also shows `loaded_from` and the
symlink-resolved `boot_source`. An older volume can still boot from
`/data/hive.yaml.bak` if the runtime file is absent. Do not delete either file
to force Hive to pick up a seed edit.

## View YAML or export effective config

On the **hive's** dashboard, sign in as an owner and open the avatar menu:

- **View hive.yaml** (`GET /api/config/download`) shows the raw YAML read
  from `HIVE_CONFIG` or `/etc/hive/hive.yaml`. The viewer lets you copy it;
  the endpoint also serves it as an attachment. It is not the merged config
  and can contain secrets. Do not paste it into an issue or share it publicly.
- **Export effective config (JSON)** (`GET /api/config/export`) shows the
  in-memory `effective` config. `layers` shows the seed, dashboard overlay,
  per-agent overrides and `config.env`, with paths and presence markers.
  `side_files` shows adjacent inputs such as prompt templates, restrictions
  and sidebar layout, not YAML merge layers. `provenance` reports field origins
  from the layer merge; check `effective` to see what the process is actually
  using. The export redacts secret-looking values, but review it before
  sharing. It is neither an import file nor a [disaster recovery backup](backup-restore.md#config-export-is-not-a-backup).

On a new Kubernetes volume the dashboard overlay is merged over the ConfigMap
seed to create the runtime file. After that, the runtime file is the entrypoint's
boot input. The Go loader can still apply selected dashboard-overlay fields and
per-agent overrides, and `config.env` can pin certain values. See
[configuration layering](config-layering.md) for the precedence and exceptions.

## Edit, validate, and apply

1. Plan a maintenance window for manual edits. Back up the files you will
   change, keep the copies private, and coordinate with anyone saving
   Settings. The running hive does not write over a manual edit: it records
   a content hash of each config file it loaded or saved, and a save that
   finds the file changed since then writes nothing, logs
   `config persist skipped: ... changed on disk`, and reloads the file
   instead. The governor tick and the graceful-shutdown persist reload a
   changed file before they save (`reloading it before the persist`), so
   the edit is what they write back. A Settings save made while your edit
   is still being reloaded fails; retry it after the reload.
2. Change only the intended key in the persisted YAML, preserving permissions
   and any environment references. Update the existing YAML block rather than
   adding a duplicate. On Kubernetes, if `/data/hive.yaml.dashboard` already
   supplies an overriding block, update the field in that block too: while
   the overlay's `# hive-overlay-base` header still matches the config file,
   the loader takes `review` as a whole from the overlay, so a runtime-only
   `review.analysis_factcheck` edit is masked until the next save. An edit
   of the config file made after the last save wins instead — the header no
   longer matches — and the next save writes it to the overlay (see
   [configuration layering](config-layering.md)). Do not replace the
   secret-free overlay with the runtime file.
3. Validate with the deployed version of `hive`, in the same environment
   and with the same config layers available: `hive validate -config /path/to/hive.yaml`
   (substitute the edited YAML path). This loads and validates the config
   without starting another hive. Do not restart on a validation error.
4. Check when the setting takes effect. Settings saves may apply immediately,
   on a later sweep, or only at startup, depending on the field. For example,
   the stage engine reads `governor.labels.stage.engine.mode` on its next
   pass, while the dashboard listens on a new `dashboard.port` only after a
   restart. For a manual edit, Hive watches the **loaded file** (and, on
   Kubernetes, `/data/hive.yaml.dashboard`), not every input in the export.
   Both an in-place rewrite (`cat new > file`) and a rename onto the file
   (`mv`, most editors) are seen. Check for `config reloaded from file` or
   `config reload failed` in the logs. An edit whose file does not load is
   left untouched (`config file changed on disk but does not load`): fix it,
   and the next reload picks it up. A reload can update live readers but
   cannot reinitialize every boot-time service. If the edited file is not
   the watched file, the setting is startup-only, or live reload is not
   documented for the setting, restart through your deployment manager
   without replacing the data volume. For changes to process environment or
   mounts, reapply the deployment so the process receives them.
5. Verify the effective value in a fresh JSON export (or the setting's
   runtime behavior) and check startup or reload logs. If the value did
   not change, check for an overriding layer before editing again.

## Break-glass surgery: draining a hive with a guaranteed restore

Some changes cannot be made while the hive process is running, and the edit
needs the data volume without a live hive writing it. The supported way to do
that on Kubernetes is `hive config-surgery`; do **not** scale the Deployment to
0 with `kubectl scale` and start a pod that sleeps. That older ad-hoc flow has
no owner for the restore, and it left two hives at `replicas=0` on
2026-12-02/03 ([#21167](https://github.com/hivecommons/hive/issues/21167)).

Run the surgery from a temporary pod that mounts the hive's `hive-data` PVC and
uses the hive's service account (`hive-sa`, or `hive-surgery-watchdog` on a
self-hosted install). Its `hive-self-upgrade` Role grants `get`/`patch` on both
`deployments` and `deployments/scale`, which is what `begin` and the restore
need. Use the same image tag as the Deployment.

Do **not** run `config-surgery begin`/`run` from inside the hive's own pod (for
example through `kubectl exec`): draining the Deployment deletes the pod that
owes the restore, and only the durable marker would remain. Use a separate
temporary pod.

The restore has a second owner that does not die with the surgery pod. See
[The surgery watchdog](#the-surgery-watchdog) below.

```yaml
apiVersion: v1
kind: Pod
metadata:
  generateName: hive-config-surgery-
spec:
  restartPolicy: Never
  serviceAccountName: hive-sa
  containers:
    - name: surgery
      image: ghcr.io/hivecommons/hive:<same tag as the Deployment>
      command:
        - hive
        - config-surgery
        - run
        - --
        - sh
        - -c
        - |
          sed -i 's/old-key:.*/new-key: value/' /data/hive.yaml.runtime
          hive validate -config /data/hive.yaml.runtime
      volumeMounts:
        - {name: data, mountPath: /data}
  volumes:
    - name: data
      persistentVolumeClaim: {claimName: hive-data}
```

`config-surgery run` guarantees the restore:

- **Before draining**, it writes `/data/.config-surgery.json` with the current
  replica count, and mirrors the same target onto the Deployment annotations
  (`hive.io/config-surgery-prior-replicas`, `-window-end`, `-id`). If the
  annotation cannot be written, `begin` refuses to drain. `begin` also refuses
  if the hive is already at 0, so 0 can never become the recorded restore
  target.
- **It drains and runs the command**, then restores in a `defer`: a failed,
  timed-out or interrupted command still scales the Deployment back. The
  restore retries the scale (4 attempts, 2 seconds apart, bounded at 3
  minutes) and uses a fresh context, so cancelling the edit does not cancel
  the restore.
- **It consumes the marker only after the scale succeeds.** If the process is
  killed (SIGKILL, node loss, evicted pod), the marker survives on the PVC and
  the next hive start restores and clears it; `hive config-surgery restore`
  does the same explicitly and is idempotent.
- **A second surgery is refused** while a marker exists, so two drains cannot
  overlap and lose the first restore target.
- **It never scales a running hive down**: if the Deployment is already at or
  above the recorded count, the restore only clears the marker.

Check state with `hive config-surgery status`. If the API is unreachable and
the tool cannot restore, the manual fallback is:

```bash
kubectl -n <namespace> scale deployment/hive --replicas=<the prior count in /data/.config-surgery.json>
```

The next hive start sees the marker with a running Deployment and clears it.
Delete `/data/.config-surgery.json` by hand only after confirming the
Deployment is running, since that marker is the only record of the prior
count.

### The surgery watchdog

`config-surgery run` restores in a `defer`, but a `defer` dies with its pod, and
a hive at 0 replicas has no process that could read the PVC marker. The restore
therefore has an owner outside the Deployment: a `hive config-surgery watch`
CronJob that runs every five minutes.

- **Where it runs.** The self-hosted kustomization ships it in
  `deploy/k8s/surgery-watchdog-cronjob.yaml`; the hub adds a
  `hive-surgery-watchdog` CronJob to every spoke it provisions. The hub's own
  namespace runs the same manifest.
- **What it reads.** The restore target is on the Deployment annotations that
  `begin` writes, so the watchdog needs no data volume and never contends for a
  ReadWriteOnce PVC.
- **When it acts.** Only once the recorded surgery window has passed, so it
  cannot race a still-running `config-surgery run`. It never scales a running
  hive down, and it clears stale annotations and markers on a hive that is
  already up.
- **When it alerts.** A Deployment at 0 replicas with no recorded restore
  target (the old ad-hoc flow, or a deliberate pause) is reported and the Job
  exits non-zero, so the standard CronJob-failure alerting fires. It never
  guesses a replica count.

Run a single pass by hand with `hive config-surgery watch -once`; the output
names the action (`running`, `waiting`, `restored`, `cleared` or `alert`).
