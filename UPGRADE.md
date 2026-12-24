# Hive Upgrade Guide

This document records operator steps for major-version upgrades. It is a
planning artifact until the target release ships; the deployment manifests and
entrypoint in `src/deploy/` remain the source of truth.

---

## v4 → v5

> **Status**: v5 is released — v5.0.0 shipped 2026-09-21; the line is
> feature-frozen since 2026-12-23 and reaches end-of-life on 2027-02-05, with
> security and critical fixes only until then
> ([#26018](https://github.com/hivecommons/hive/issues/26018); see
> [ROADMAP.md](ROADMAP.md#v5-lifecycle-decided-2026-12-23) and the
> [v5 → v6 migration guide](src/docs/migration-v5-v6.md)). The release
> channels were re-based the same day (`latest` and `candidate` followed v5,
> `edge` followed v6); they have since moved again with the #23260 re-cut —
> `candidate` follows v6, `edge` follows v7, and `latest` follows the v6
> `stable` digest; v5 now publishes only `v5-latest` (#23194, #25615; see
> `src/docs/release-channels.md`). v4 reached its EOL on 2026-12-21 and is
> closed — retired from CI on 2026-12-11, no further releases, retags, or
> fixes. For the operator runbook, see the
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
Last updated: 2026-10-23. Tracking issue: [#5554](https://github.com/hivecommons/hive/issues/5554).*
