# Hive Upgrade Guide

This document records operator steps for major-version upgrades. It is a
planning artifact until the target release ships; the deployment manifests and
entrypoint in `src/deploy/` remain the source of truth.

---

## v5 → v6

> **Status**: v6 is released — `v6` has been the default branch and a release
> line since 2026-11-07, and `v6.0.0` shipped 2026-11-08 (see `CHANGELOG.md`
> for the latest v6.x.y entry). The release channels were re-based onto v6
> builds in December 2026 (dates and PRs below; see
> `src/docs/release-channels.md` for the live channel state). The v6.0.0
> changelog entry records **no `/data` schema migration** — the notes below
> cover the channel move, the new v6-era configuration keys and their
> downgrade behaviour.

### Channel re-base: which channels moved to v6, and when

The boundary an operator crosses is the channel re-base, not the v6.0.0 tag.
`v6` became a release line on 2026-11-07 while the channels still followed
`v5`; the channels moved later, in steps:

| Channel | Followed until | Follows since |
|---|---|---|
| `candidate` | `v5` builds | `v6` builds — 2026-12-11 ([#23193](https://github.com/hivecommons/hive/pull/23193)) |
| `stable` | `v5` builds | `v6` builds, promoted by digest from the `v6` candidate after the soak gate — 2026-12-12 ([#23216](https://github.com/hivecommons/hive/pull/23216)) |
| `latest` | `v5` builds | `v6` `stable` digest, moved by stable promotion since 2026-12-20 ([#25245](https://github.com/hivecommons/hive/issues/25245), [#25244](https://github.com/hivecommons/hive/issues/25244)); see the note below |
| `edge` | `v6` builds | `v7` builds (v6 plus crux) — 2026-12-13 ([#23623](https://github.com/hivecommons/hive/pull/23623); the v7 line itself came with the [#23260](https://github.com/hivecommons/hive/pull/23260) re-cut) |

**`latest` transition is over.** v5 stopped publishing `latest` on 2026-12-21
([#25615](https://github.com/hivecommons/hive/pull/25615), closing
[#25245](https://github.com/hivecommons/hive/issues/25245)); since then `latest`
is written only by v6 stable promotion. Before that, `latest` could be a v5
build between promotions, so a `latest` image pulled before 2026-12-21 may
still be v5; track `stable` if you need v6-only builds. See
`src/docs/release-channels.md` for the current channel policy.

**No operator action was or is required to cross the boundary on a floating
channel.** The project re-pointed the tags; a channel-tracking hive picked up a
v6 build on its next rollout, exactly as it picks up any channel advance.
Moving a channel tag does not update a running hive by itself — verify what
you run with the dashboard version pill (`stable (v6)`) or the image's
`org.opencontainers.image.revision` label. An operator pinning `v5` who is
deciding whether to move can switch to `stable` (or pin a `v6.x.y` tag) with
the usual rollout procedure; nothing in the v6.0.0 entry requires a config
change to boot a v6 build on a v5-era `hive.yaml`.

One self-hosted caveat: v6.0.0 moved `HIVE_METRICS_TOKEN` from the
`hive-secrets` Secret to a dedicated `hive-metrics-token` Secret. If you
re-apply the v6 manifests, copy the existing value into the new Secret first
(the command is in the v6.0.0 entry of `CHANGELOG.md`). The reference is
optional, so a hive boots without it, but `/metrics` then answers 403 and
scraping stops. Floating-channel crossings that keep the old manifest are
unaffected.

### New v6-era configuration

All of these keys are additive — an unchanged `hive.yaml` from v5 loads and
runs on v6 — and every default keeps the v5 behaviour except the stage-engine
default, noted below:

- `runs.engine` — planning-engine selector for long-running runs. Unset means
  Spektacular (the only engine in v5); `openspec` and `speckit` are selectable
  and an unregistered name fails validation (`src/docs/spektacular.md`).
- `governor.work_source.type` — work-source selector. `github` (absent or
  empty) behaves exactly like v5; v6 adds `external` (HTTP/JSON), `gitea` and
  `gitlab` sources (`src/docs/work-sources.md`).
- `project.repo_policies[].merge_strategy` — `direct` (default, the v5
  behaviour) or `hive-serialized`, which routes self-merges through the
  serialized merge lane. It decides **how**, never **whether**: auto-merge
  level, pauses and holds still apply.
- `data.nous_dir` (`HIVE_NOUS_DATA_DIR`, default `/data/nous`) — durable root
  for Experiment Lab (Nous) state. Legacy `/var/run/nous/governor` files are
  migrated forward at boot, and spoke backup/restore carries `nous/`.
- `dashboard.experiment_lab` — the renamed Strategy Lab key
  (`dashboard.strategy_lab` still loads for one release and logs a
  deprecation warning).
- `governor.labels.stage.engine.mode` — the stage engine now **defaults to
  `enforce`** (v6-branch prerelease builds defaulted to `shadow`); `shadow`
  stays selectable as a pause, and the legacy value `off` is rejected at
  config load.

### `/data` compatibility

The v6.0.0 changelog entry records no `/data` schema migration. v6 adds new
state under the volume — `/data/nous` (migrated forward from
`/var/run/nous/governor` at boot), `/data/mergelane` (serialized merge lane
front records) and, when the opt-in portfolio search indexer is on,
`/data/search` — which a v5 build does not read. Keep the `/data` volume or
PVC unchanged across the image change.

### Rollback

Roll back to the previous image keeping the same `/data` volume; for a
digest-verified rollback to one specific prior build, follow
`src/docs/release-rollback.md` (switching channels is a moving tag, not a
rollback). One key has an explicitly documented downgrade behaviour:
`project.repo_policies[].merge_strategy` is silently ignored by a Hive without
the feature, and the repo goes back to `direct` merging — plan the rollback of
a `hive-serialized` repo accordingly. No v6 release note announces a `/data`
schema migration, so the general rule from the v4 → v5 section applies: before
rolling back across any future release that announces one, verify the release
note for an explicit downgrade step.

---

## v4 → v5

> **Status**: v5 is released — v5.0.0 shipped 2026-09-21 and the v5 line was
> current at the time (see `CHANGELOG.md` for the latest v5.x.y entry). The
> release channels were re-based the same day (`latest` and `candidate`
> followed v5, `edge` followed v6); they have since moved again — `candidate`
> follows v6, `edge` follows v7 builds, and `latest` follows the v6 `stable`
> digest; v5 now publishes only `v5-latest` (#23194, #25615; see
> `src/docs/release-channels.md`). v4 reached
> its EOL on 2026-12-21 and is closed — retired from CI on 2026-12-11, no
> further releases, retags, or fixes. For the operator runbook, see the
> [v4 → v5 migration guide](src/docs/migration-v4-v5.md). The v5.0.0 changelog
> entry records **no `/data` schema migration** — the notes below on `/data`
> ownership and per-agent UIDs describe how the shipped v5 entrypoint behaves.

### Hosted hub domain cutover

The hosted Hive Hub canonical address moved from
`https://hive.kubestellar.io` to `https://hive.hivecommons.dev` on
2026-09-04. The old hostname is a legacy entry point and redirects during the
cutover, but new bookmarks, docs, and spoke heartbeat configuration should use
`https://hive.hivecommons.dev`.

Operator actions:

- For spokes that heartbeat to the hosted hub, set `hub.url` or
  `HIVE_HUB_URL` to `https://hive.hivecommons.dev`.
- For hub deployments serving the public hostname, set
  `HIVE_HUB_PUBLIC_URL=https://hive.hivecommons.dev` so OAuth/OIDC callback
  links, notification links, and hub SSO cookie scope use the new origin.
- For hub-provisioned spoke ingress, set
  `HIVE_HUB_SPOKE_DOMAIN=hive.hivecommons.dev` when the wildcard spoke domain
  has moved too.
- Contributor relays should use `wss://hive.hivecommons.dev/contribute` for
  hosted-hub registrations.

The v4 compiled fallback for `hub.url`/`HIVE_HUB_PUBLIC_URL` names the legacy
hostname; v5 builds default both to `https://hive.hivecommons.dev`
(`src/pkg/config/config.go`, `src/pkg/hub/saas_auth.go`). Set the values
explicitly anyway so the hostname does not depend on which line a spoke runs.

### Before upgrading

1. Read the target release notes and this file.
2. Back up the persistent `/data` volume/PVC with your platform snapshot tool or
   `hive-backup`.
3. If you maintain custom Kubernetes, Docker Compose, or Quadlet manifests,
   compare them with the checked-in assets before rolling the image:
   - Kubernetes: `src/deploy/k8s/deployment.yaml`
   - Docker Compose: `src/docker-compose.yaml`
   - Quadlet: `src/docs/podman-standalone-quadlet.md` and
     `src/docs/podman-quadlet-update-rollback.md`

### `/data` ownership and startup probes

The current entrypoint does **not** require operators to pre-`chown -R /data`.
It keeps the NFS/large-PVC protection by leaving the broad recursive ownership
walk guarded, then repairs the fixed set of root-phase paths non-recursively
(`src/deploy/entrypoint.sh`). Do not add an out-of-band recursive `chown` unless
a release note for the exact target version says to do so.

For Kubernetes, preserve the startup budget and capabilities from
`src/deploy/k8s/deployment.yaml` when carrying local overlays forward:

- `startupProbe` ships with `failureThreshold: 30`, `periodSeconds: 5` in the
  manifest (150 seconds of probes, plus the 10-second initial delay). On an
  image switch or rollout restart, spoke self-upgrades raise an existing `hive`
  container's threshold to at least 118, giving the hosted 10-minute startup
  budget with those timings. Set 118 (or higher) in local overlays so reapplying
  an overlay preserves that threshold. Larger thresholds, probe handlers and
  timings are preserved; containers without a startup probe are unchanged.
- The pod must retain the capabilities the entrypoint and per-agent UID switch
  use (`CHOWN`, `SETUID`, `SETGID`, `SETPCAP`, `DAC_OVERRIDE`, `FOWNER`,
  `FSETID`, plus `NET_ADMIN` unless proxy egress is explicitly advisory).

For Docker Compose and Quadlet, keep the `/data` named volume/bind unchanged
across the image change. The Compose healthcheck already gives the container a
120-second `start_period`; the Quadlet rollout/rollback docs describe the same
state-preserving update model.

### Authentication configuration

`HIVE_GITHUB_TOKEN` remains accepted for lower-autonomy/dev deployments, but
GitHub App auth is preferred and required for ACMM levels that need workflow and
org-member permissions. Carry forward the same secret layout used by the deploy
assets:

- `HIVE_GITHUB_APP_ID`
- GitHub App private key at `/secrets/gh-app-key.pem` (referenced from
  `hive.yaml` as `github.key_file`)
- optional `HIVE_GITHUB_TOKEN` only where PAT mode is intentionally retained

### Rollback

Rollback to the previous image should keep the same `/data` volume. Before
rolling back across any future release that announces a `/data` schema migration,
verify the release note for an explicit downgrade step; the current Quadlet docs
mark schema-changing rollback as not exercised.

---

## v3 → v4

No data-path breaking changes. The `/data` PVC layout is unchanged.

**Token configuration**: `HIVE_GITHUB_TOKEN` is still accepted, but GitHub App
auth (`gh-app-key.pem` + `HIVE_GITHUB_APP_ID`) is preferred and required for
ACMM levels L3 and above.

Required GitHub App permissions:

| Permission | Level |
|---|---|
| Contents (read/write) | Required at all ACMM levels |
| Pull requests (read/write) | Required at L2+ |
| Issues (read/write) | Required at L2+ |
| Workflows (read/write) | Required at L3+ |
| Members (read) | Required at L3+ (org-level installs) |

---

## v2 → v3

See `CHANGELOG.md` for the v3.0.0 entry. The `hive.yaml` schema changed in v3:
the `agents[].acmm` field replaced the former `agents[].tier` field.

---

## General upgrade checklist

- [ ] Read the `CHANGELOG.md` entry for the target version.
- [ ] Check this file for any version-specific migration steps.
- [ ] Back up `/data` before upgrading.
- [ ] Compare local Kubernetes/Compose/Quadlet overrides with the checked-in
      deployment assets.
- [ ] Review open issues labelled `kind/breaking` in the target milestone.
- [ ] Test in a staging hive before upgrading production.

---

*This document is maintained by the strategist agent and project maintainers.
Last updated: 2026-12-23. Tracking issue: [#5554](https://github.com/hivecommons/hive/issues/5554).*
