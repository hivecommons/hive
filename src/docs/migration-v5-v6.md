# Migrating a deployment from v5 to v6

This guide is for operators whose Hive deployment still runs a `v5` build:
`v5-latest`, a v5 short-SHA tag or digest, or manifests copied from the `v5`
branch. It covers the move to `v6`, the line that owns `stable`, `candidate`
and `latest` since the [#23260](https://github.com/hivecommons/hive/pull/23260)
re-cut ([release channels](release-channels.md)).

Every claim below is sourced from this repository or from the public tracker
issues linked inline. Where the repository does not document a path, this guide
says so rather than inventing one.

## The short version

v5 is **feature-frozen since 2026-12-23** and reaches **end-of-life on
2027-02-05**, 90 days after the v6 line cut on 2026-11-07 (`CHANGELOG.md`
dates the v6.0.0 release 2026-11-08). The owner decision is
recorded on [#26018](https://github.com/hivecommons/hive/issues/26018) and the
lifecycle in [ROADMAP.md](../../ROADMAP.md#v5-lifecycle-decided-2026-12-23).
Until the EOL date v5 gets security and critical fixes only; after it, no
further `v5.x.y` tags or `v5-latest` retags are produced
([#26400](https://github.com/hivecommons/hive/issues/26400)), and v5 is then
retired from CI ([#26401](https://github.com/hivecommons/hive/issues/26401)).

If you track `stable`, `candidate` or `latest`, **you already run v6** and
nothing in this guide applies to you: those tags have followed v6 since the
re-cut, and v5 stopped writing `candidate` with
[#23194](https://github.com/hivecommons/hive/pull/23194) and `latest` with
[#25615](https://github.com/hivecommons/hive/pull/25615)
([#25245](https://github.com/hivecommons/hive/issues/25245)). One exception:
`hive-mx:latest` is written by no line any more and stays frozen at its last v5
build, so pin `hive-mx` by `v6-latest` or digest
([release channels](release-channels.md)).

| Area | v5 | v6 |
| --- | --- | --- |
| Channels published | `v5-latest` and short-SHA tags only | `candidate` on every green merge; `stable` and `latest` by digest after soak; plus `v6-latest` |
| New features | none since the 2026-12-23 freeze | all feature work lands here |
| Fixes | security and critical only, until 2027-02-05 | all |
| `/data` volume | — | the same volume is reused; keep it mounted |

## Who needs to migrate

- Deployments whose image reference is `ghcr.io/hivecommons/hive:v5-latest`
  (or the `kubestellar` mirror), a v5 short-SHA tag, or a digest that came
  from a v5 build.
- Hosted spokes the hub has on the `v5` branch rather than a channel.
- Local builds from a `v5` checkout.

The dashboard version pill shows which line you run: a `v5-latest` image
renders as `<sha> · v5 · floating`, a channel image as `<sha> · stable (v6) ·
floating` ([release channels](release-channels.md)).

## Configuration deltas

Comparing `src/hive.yaml.example` on `upstream/v5` with `upstream/v6` (as of
2026-12-23) found **no removed or renamed documented key**: every key the v5
example documents is still documented on v6, and v6 adds opt-in or defaulted
keys. One default changed meaning:

- **Sandbox Job GitHub read relay** (`agent_sandbox.job.github_read_proxy`).
  On v5 it was off unless `enabled: true` was set. On v6 it is on wherever it
  is configured ([#24715](https://github.com/hivecommons/hive/issues/24715)):
  setting `listen_addr` and `endpoint` enrolls every Job, and `enabled: false`
  is the explicit opt-out. A v5 config that set `listen_addr` and `endpoint`
  but left `enabled` off now turns the relay on; add `enabled: false` if you
  want it to stay off. A config with no `listen_addr` is unaffected. See
  [sandbox isolation](sandbox-isolation.md).

The comparison covers the documented example and is not a substitute for
reading the v6 entries in [CHANGELOG.md](../../CHANGELOG.md) for features you
use.

## Before upgrading

1. Back up the persistent `/data` volume or PVC
   ([backup and restore](backup-restore.md)) and keep the same volume across
   upgrade and rollback.
2. Record the current image reference and its digest. A moving tag is not
   proof of what is running.
3. Compare your local overlays with the v6 deployment assets you use:
   `src/deploy/k8s/`, `src/docker-compose.yaml`, or the
   [Docker Compose](quickstart-docker-compose.md) and
   [Podman](quickstart-podman.md) guides.

## Kubernetes deployment

Two manifest changes between `v5` and `v6` under `src/deploy/k8s/` matter when
you re-apply them:

- **`secret.yaml` is no longer a kustomize resource.** It is a commented
  template for the `hive-secrets` Secret you create yourself
  ([#11776](https://github.com/hivecommons/hive/issues/11776)): a
  kustomize-owned Secret with no keys made every `kubectl apply -k` delete the
  keys you had created. Create `hive-secrets` outside `apply -k`, as the
  template's header shows.
- **`HIVE_METRICS_TOKEN` moved to its own Secret**, `hive-metrics-token`, so a
  Prometheus scraper can be granted read access to that token alone. If you set
  `HIVE_METRICS_TOKEN` in `hive-secrets`, copy it into `hive-metrics-token`
  (template at the end of `src/deploy/k8s/secret.yaml`). The reference is
  optional: without the Secret, `/metrics` answers 403 instead of the pod
  crash-looping.

Then:

1. Update the image to `ghcr.io/hivecommons/hive:stable` for production,
   `:candidate` for a canary, or `ghcr.io/hivecommons/hive@sha256:<digest>` for
   reproducibility. Keep the existing `/data` PVC mounted.
2. Apply and wait for the rollout:

   ```bash
   kubectl apply -k src/deploy/k8s/
   kubectl -n hive rollout status deployment/hive
   ```

3. For a hosted spoke managed by a hub, switch it through the hub instead —
   the channel switcher or `POST /api/saas/hives/{id}/switch-branch` with
   `{"branch":"stable"}`
   ([release channels](release-channels.md#switching-a-hive-to-a-channel)) — so
   the hub records the selected channel.

The repository documents no Helm chart; if you keep a private one, apply the
same image, Secret and ConfigMap changes to it.

## Docker Compose and Podman

Change the image from `v5-latest` (or the v5 digest) to
`ghcr.io/hivecommons/hive:stable`, `:candidate` or a digest, leave `/data`
mounted unchanged, and recreate the service:

```bash
docker compose -f src/docker-compose.yaml pull hive
docker compose -f src/docker-compose.yaml up -d hive
```

For Podman Quadlet, update `Image=` in the unit or its drop-in, then
`systemctl --user daemon-reload`, restart the unit, and run
`bin/hive-podman-lifecycle-probe.sh check` ([Podman](quickstart-podman.md)).

## Verification

1. `curl -sf https://<your-hive-host>/api/health` answers `{"status":"ok"}`.
2. `curl -sf https://<your-hive-host>/api/version` reports `branch` `v6` and
   the `channel` or `imageRef` you chose.
3. `/api/status` `releaseLineLag` is measured, not `unknown`.
4. The dashboard version pill reads `stable (v6)`, `candidate (v6)` or
   `v6 · pinned`, and the agent and repository cards show the same org, repos
   and state as before.

## Rollback

Until 2027-02-05 you can roll back to the v5 digest you recorded. Follow
[release-rollback.md](release-rollback.md): roll back by digest, never by tag,
for `hive`, `hive-contributor` and `hive-hub`, and keep the same `/data`
volume. Hosted spokes should pin through the hub with
`POST /api/saas/hives/{id}/pin-digest`. After the EOL a v5 digest receives no
fixes, so treat a rollback to it as a stopgap only.

## Getting help

File issues in [hivecommons/hive](https://github.com/hivecommons/hive/issues)
with your deployment shape, the target image ref, and the `/api/health`,
`/api/version` and `/api/status.releaseLineLag` output.

## Limits

- No production v5→v6 upgrade was performed to write this guide. It summarizes
  the checked-in example config, deployment manifests and docs on the two
  branches, and the tracker issues named above.
- The config statement covers the documented `hive.yaml.example` keys, not
  private keys in an operator's own config.
