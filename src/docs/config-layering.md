# Spoke configuration layering

**Which layer sets this field, and where do I write to change it?**

For deployment-specific paths and an editing workflow, start with
[Editing `hive.yaml`](editing-hive-yaml.md).

Until this document existed, that question was answerable only by reading a
single line of pod boot logs. It cost real time: a GitHub Enterprise hive was
repaired on the **fourth** attempt, after patching the hub's `meta.json`, then
`clusters.json`, then the spoke's ConfigMap — three layers that are *inert* for
`github.app_id` — before patching the dashboard overlay, the layer that
actually wins.

Ask the hive instead:

```bash
curl -s localhost:3002/api/config/provenance | jq .
```

For a complete, diffable snapshot rather than the compact provenance report,
owners can download:

```bash
curl -sOJ localhost:3002/api/config/export
```

That JSON includes the in-memory effective configuration, the seed,
dashboard overlay, per-agent overlays, `config.env`, prompt templates,
restrictions, sidebar layout, and provenance. Secret-looking fields are
redacted to `{ "redacted": true, "sha256": "<first 12 hex>" }`, so exports
can be committed or diffed without exposing tokens while still showing
rotations.

## Precedence order — highest to lowest

| Rank | Layer | Path | Writable by |
|---|---|---|---|
| 1 (wins) | `config-env` | `/etc/hive/config.env` | cluster admin (pod spec) |
| 2 | `agent-overlay` | `/data/agent-configs/<agent>.yaml` | spoke (dashboard agent edits; a pause or resume patches its `paused` key when the file exists) |
| 3 | `dashboard-overlay` | `/data/hive.yaml.dashboard` | **spoke (`Config.Save`) and hub (heartbeat)** |
| 4 (loses) | `configmap-seed` | ConfigMap `hive-config`, key `hive.yaml` | **nobody** |

Four documented exceptions where a lower layer affects the result:

| # | Field | Behaviour |
|---|---|---|
| A | `hub.is_public` | The seed's value is applied over the overlay's. The **only** unconditional seed-wins assignment in the merge. |
| B | `acmm_level` | The seed is a **fallback only**, used when the overlay has no level at all (issue #1856). |
| C | `github.*` | The seed wins only as an **anti-wipe ratchet**: when the seed holds real App credentials and the overlay's look like a placeholder. A safety catch, not precedence. |
| D | agent `backend` | A base-layer `backend:` with **no** `backend_owner:` line beats a `backend_owner: pack` value in `agent-overlay` or `dashboard-overlay` when the two differ and the base backend passes the Governor allow/deny check (issue #13221). It is treated as a hand edit: the merged entry keeps an empty owner so the next pack apply stamps it `operator` instead of reconciling it. A base entry that carries any `backend_owner:` line (`pack`, or `operator` once `Config.Save` has written the stamp back) gets no exception — delete the owner line along with the `backend:` edit. |

Everything else: the highest layer that sets the field wins.

On a Kubernetes load that applies the dashboard overlay, the overlay's `agents.<name>` entry replaces the per-agent file's entry, except that a `paused: true` and a `sandbox:` block in `/data/agent-configs/<agent>.yaml` are carried forward over it (`/api/config/provenance` names that file as `agent-overlay`); an explicit overlay `converse` still wins. While `meetings.quorum.mode: pod` is on, a `sandbox:` block that would move the agent into the hive pod is not carried: the agent keeps its other layers' sandbox settings and the log names the file (see [Quorum in its own pod](meetings.md#quorum-in-its-own-pod)). To unpause, resume the agent from the dashboard: the resume sets `paused: false` in the per-agent file as well as in hive.yaml and the overlay, so the agent stays running after the next restart (#20628). Any resume clears it, including an automatic one (fleet breaker release, ACMM pack sweep), so to keep an agent paused by hand, pause it from the dashboard. Dashboard edits of an agent never write `paused` into its file; they keep the value the file already has. While the file holds the pause, the agent's pause details show the trigger `agent-config-file` and name the file. A replica is paused and resumed through its base agent's file. The `review` and `agent_sandbox` blocks and every other top-level block are not per-agent and come from the dashboard overlay (`/data/hive.yaml.dashboard`) over the seed — `agent_sandbox` unconditionally, `review` under the who-edited-last rule of the next paragraph.

For the other top-level blocks (`ask`, `chat`, `customers`, `dashboard`, `review` and the rest, apart from the seed-owned `variables`, `github`, `hub`, `acmm_level` and `hive_id`), which file wins is decided by content, not by modification time. Every save writes a first line to the overlay, `# hive-overlay-base: sha256:<hash>`, which records the config file content written by the same save. On a load, if the config file still has that content, nobody has edited it since the save. The overlay's version of a block then wins, so a hand edit to the overlay is picked up, and a boot-time copy of the same config file does not count as an edit. If the config file content has changed, the config file wins and a block missing there counts as removed. The same applies when the overlay has no header line, for example one written by an older version. Leave the header line in place when you edit the overlay by hand ([#20066](https://github.com/hivecommons/hive/issues/20066)). The `review` block follows this rule since [#29504](https://github.com/hivecommons/hive/issues/29504): before that, an edit of `review.*` in the config file was silently reverted by the overlay's older review block on every reload — the trap that held `review.reviewers.autoscale.max` at 1 through the 2027-01-01 outage while the scanner lane's top-level block kept the same edit.

## The ConfigMap decides almost nothing, and nothing can write it

This is the most important and least obvious fact about the system.

Measured on the live fleet — ConfigMap seed vs running config:

| Hive | Seed | Running | Seed share |
|---|---|---|---|
| `hosted-aslom-hive-agent` | 559 B | 12,380 B | 4.5% |
| `hosted-projectbluefin-knuckle` | 1,661 B | 14,609 B | 11% |
| `hosted-kubestellar-console` | 1,051 B | 17,564 B | 6% |

The seed omits whole top-level blocks (`policies`, `data`, `knowledge`,
`notifications`, `hive_id`) that the running config carries.

Its one exclusive field, `hub.is_public`, is owned by a component that
**cannot write this layer**:

- **hub → ConfigMap**: one reference in `pkg/hub`
  (`saas_provision.go:1282`), and it is a `get`. There is no write path.
- **spoke → ConfigMap**: the spoke Role (`saas_provision.go:1478-1518`) grants
  `deployments` and `secrets`. `configmaps` appears in no rule.

The hub also re-asserts `is_public` over the heartbeat
(`server.go:2567` pushes on disagreement; `server.go:2192-2194` keeps a hub-set
public flag from being reverted), so the seed's win survives at most one beat.

**Consequence:** editing the ConfigMap and restarting usually changes nothing.
It looks authoritative — it is the only layer visible to `kubectl` without
`exec`ing into a pod — and it is not. This is the trap the GHE incident fell
into.

It also explains why every config fix this week travelled by heartbeat into the
PVC overlay: #2354 (ACMM), #2360 (forge), #2363 (GHE App IDs). The overlay is
the only writable channel. The bespoke per-field delivery latches are a
rational response to having one road, not duplicated effort.

## Where to write to change a field

| Field | Winning layer | Write here |
|---|---|---|
| `acmm_level` | dashboard-overlay | overlay, or hub `RequestedACMMLevel` |
| `github.app_id` | dashboard-overlay | overlay (hub source is `clusters.json`) |
| `github.installation_id` | dashboard-overlay | overlay |
| `github.key_file` / PEM | hub (cluster PEM) | `/data/saas/app-keys/<cluster>.pem` |
| `github.app_slug` | hub push | cluster config |
| `github.api_url` / `base_url` | spoke; hub pushes via forge latch | `handleSwitchForge` |
| `github_host` | spoke reports, hub adopts | `handleSwitchForge` |
| agent list | union of seed + overlay + agent-configs | see caveat below |
| agent `model` / `backend` | dashboard-overlay | dashboard (ownership-guarded, #2340); `backend` only: an unowned base `backend:` wins over a pack-owned overlay value — exception D |
| governor thresholds | dashboard-overlay | dashboard |
| `governor.labels.stage.engine.mode` (`shadow` / `enforce`, default `enforce`) | dashboard-overlay | Settings → Labels, or `hive.yaml`; the sweeps re-read it before each pass, no restart |
| `hub.is_public` | **configmap-seed** | hub (the seed is not writable) |

> **Caveat — agent deletion.** `MergeAgentOverrides` unions its three sources
> and only ever *adds*, so a deleted agent reappears on the next config reload.
> Tracked in #2361.

### `config.env` keys

`/etc/hive/config.env` (or a `config.env` next to the loaded `hive.yaml`) is a
flat `KEY=VALUE` file. It is applied on top of whichever file the hive boots
from, including `/data/hive.yaml.runtime`, so it is the cluster admin's way to
pin these fields on a running Kubernetes hive. Only these keys are read:

| Key | Field |
|---|---|
| `PROJECT_ORG` | `project.org` |
| `PROJECT_NAME` | `project.name` |
| `PROJECT_REPOS` | `project.repos` (space-separated) |
| `PROJECT_AI_AUTHOR` | `project.ai_author` |
| `PROJECT_PRIMARY_REPO` | `project.primary_repo` |
| `PROJECT_OPEN_PRS` | `project.open_prs` (`true` / `1` / `yes`) |
| `AGENTS_ENABLED` | enables the named agents (space-separated) |
| `DASHBOARD_PORT` | `dashboard.port` |
| `DASHBOARD_AUTH_TOKEN` / `HIVE_DASHBOARD_TOKEN` | `dashboard.auth_token` |

## `hive.yaml.runtime` — an input everywhere, seeded from the ConfigMap on Kubernetes

This file was called `hive.yaml.bak` until the rename. The old name implied
"the restorable backup", which is true of only half its behaviour, and the
ambiguity cost real debugging time.

**On Kubernetes it is the boot input after the first boot** (#2392). When a
non-empty `/data/hive.yaml.runtime` (or the legacy `hive.yaml.bak`) exists, the
binary boots from it, either directly through the `/etc/hive/hive.yaml` link
(on a spoke whose `copy-config` init container carries the #17468 `ln -sf`;
the entrypoint then skips the copy) or, on a spoke not yet linked (older init
command, or legacy `hive.yaml.bak` only), by the entrypoint copying the runtime
config over the config path. Either way the ConfigMap seed
is not used and the overlay merge does not run. Only when neither exists (first
boot, or a hive reprovisioned onto a PVC without one) does the entrypoint start
from the seed, merge `/data/hive.yaml.dashboard` over it, and *write* the result
to `hive.yaml.runtime`. `Config.Save()` rewrites it on every save. With neither
file and no seed, the entrypoint exits 1. The `copy-config` init container only
seeds the config path when the PVC has no runtime config (#2402).

**Outside Kubernetes, `hive.yaml.runtime` is a live boot input, and the source of truth.** There is no
ConfigMap and no overlay in that mode, so the entrypoint restores this file over
the config path on every boot (or points `HIVE_CONFIG` straight at it, and
pins the same path into the launch argv as `--config`, when the config path is
read-only — the argv half is required, because the image's `CMD` passes an
explicit `--config` that would otherwise outrank the variable, [#4973](https://github.com/hivecommons/hive/issues/4973)). It is also the only reason a dashboard save survives
a container recreation: `Config.saveDashboardOverlay` deliberately early-returns
outside Kubernetes because this file already plays that role.

> An earlier version of this section was headed "`hive.yaml.bak` is a backup,
> not an input" and mentioned Docker only in passing. That was wrong for every
> non-Kubernetes hive, where the file is precisely an input.

**Which file to edit on a hosted spoke** ([#17468](https://github.com/hivecommons/hive/issues/17468)).
`/etc/hive` is an `emptyDir`, so nothing written there survives a restart on
its own. The three files are:

| File | Role | Survives restart |
|---|---|---|
| `/data/hive.yaml.runtime` | the persisted boot source after first boot; `Config.Save()` writes it on every save | yes (PVC) |
| `/data/hive.yaml.dashboard` | secret-free overlay merged over the ConfigMap seed **only** on a boot with no runtime config (first boot, reprovision) | yes (PVC) |
| `/etc/hive/hive.yaml` | the config path the binary loads; once a runtime config exists, the init container makes it a **symlink** to `/data/hive.yaml.runtime` | only through the link |

On a spoke provisioned (or whose deployment manifest was re-applied) after
#17468, editing `/etc/hive/hive.yaml` edits the runtime config, and `kubectl
rollout restart` keeps the change. `Config.Save()` writes the config path in
place (no temp-file rename), so saves do not replace the link. The link exists
only where the init container carries the `ln -sf`: it is written into the
provision manifest, and hub upgrades (`kubectl set image`) do not rewrite the
init command, so spokes provisioned earlier keep the old `cp`-only command and
lose edits to `/etc/hive/hive.yaml` on restart. A spoke carrying only the
legacy `hive.yaml.bak` is never linked (that file is never written), and on
first boot the path is a plain copy of the seed until the next restart.

To check, read the `boot: config source of truth` log line: if `boot_source`
differs from `persisted_path`, the path is **not** linked, so edit
`persisted_path` instead. To pick up the new init command, re-apply the
deployment; inspect the current one with the jsonpath one-liner in
[HUB_DISASTER_RECOVERY.md](../../docs/HUB_DISASTER_RECOVERY.md). The binary logs `boot: config source of truth` at startup
with `loaded_from`, `boot_source` (symlinks resolved) and `persisted_path`, and
`/api/config/export` reports the same file as `metadata.persisted_path` —
edit that one.

### Which mode am I in?

There is no Docker-specific or Podman-specific code path. The entrypoint and
`config.IsKubernetesPod()` both ask one question — *is this a Kubernetes pod?*
— and everything that is not one takes the same branch:

```sh
# src/deploy/entrypoint.sh
if [ -n "${KUBERNETES_SERVICE_HOST:-}" ] || [ -f /var/run/secrets/kubernetes.io/serviceaccount/token ]; then
  IS_KUBERNETES=true
```

So **Docker, Podman (rootful or rootless) and LXC all behave identically here**,
as does any other container runtime and a bare binary on a host. This document
says "outside Kubernetes" rather than naming runtimes, because naming a subset
of them is how a Podman operator concludes the section is about someone else's
deployment ([#5220](https://github.com/hivecommons/hive/issues/5220)).

Ask the running hive which file actually decides a field:

```bash
# Same endpoint as above; use whichever port this hive serves the dashboard on
# (3002 direct, or 3001 when an nginx gateway fronts it).
curl -s localhost:3002/api/config/provenance | jq '.fields[] | select(.field=="acmm_level")'
```

```jsonc
{
  "field": "acmm_level",
  "layer": "configmap-seed",        // the layer's stable contract name…
  "path": "/data/hive.yaml.runtime", // …but outside Kubernetes this is the real file (#4971)
  "writer": "spoke (Config.Save)",
  "writable": true,
  "value": "4"
}
```

Note the `layer` name stays `configmap-seed` on a host that has no ConfigMap:
the layer identity is a stable part of the provenance contract, while `path`
and `writer` are the environment-aware fields that tell you where to write.
Trust `path`, not the layer name.

Two consequences worth stating outright for a non-Kubernetes hive:

- **The bind-mounted seed at `/etc/hive/hive.yaml` goes stale and stays stale.**
  A dashboard change to `acmm_level` is written to `/data/hive.yaml.runtime`;
  nothing writes it back to the seed. Reading the seed to find out what level a
  hive is running will mislead you. This is by design (issue #1856 — letting
  the seed win reverted a hive to its provisioned level on every restart), not
  drift to be repaired.
- **`/data` is the only copy of the live config.** Losing that volume reverts
  the hive to whatever the seed was provisioned with, silently downgrading
  every hold-gated agent. Back up the volume, not just the seed file.

### Safety gates do not survive a seed boot — but the boot says so

A boot from the ConfigMap seed (no runtime config on the PVC, or one moved
aside during a recovery) runs with whatever gates the *seed* has, which on a
long-lived hive is usually none: `review.require_labels`,
`project.paused_repos`, `writeback.per_repo` and
`project.issue_filter.require_labels` all live in the overlay. On the a1 spoke
that silently re-enabled reviews on every unlabelled PR for four hours
([#16438](https://github.com/hivecommons/hive/issues/16438)). The Go binary now
compares the loaded config against any previous overlay still on the PVC
(`hive.yaml.runtime`, `hive.yaml.runtime.bak`, `hive.yaml.dashboard`) and logs
`WARN safety gate dropped: …` once per gate with the previous value; the same
list is served as `config.gate_regressions` on `/api/status` and shown as a
banner at the top of Settings. `config.refuse_gate_regression: true` turns the
warning into a refusal to start. Nothing about how the gates are *enforced*
changes; the entrypoint's choice of boot source is unchanged too.

### The config-drift reconcile reads these layers too

The files this document describes are not only boot inputs: since
[#29523](https://github.com/hivecommons/hive/issues/29523) the hive re-reads
them every 15 minutes and compares them against the running config — the
config-drift reconcile, a report-only sweep born of the day the reviewer
autoscale ran at `max=1` while every persisted layer said `max=5` because a
past overlay write had stripped the key. It reads exactly the layers a restart
would (`config.LoadIntendedForReconcile`): the boot-input file
(`/data/hive.yaml.runtime`, else the resolved config path) and the dashboard
overlay, parsed the way the boot parses them (env-expanded) and resolved the
way the boot merges them (the highest layer that *carries* a key wins, so an
explicit `enabled: false` in the overlay reads as the off switch it is). An
overlay the running config and a restart would not apply — unparsable, failing
the plausibility guard above, or stale under the who-edited-last rule (its
`hive-overlay-base` header no longer matches the boot-input file, so the
config file was edited after the overlay was saved and neither the reload nor
a restart of an established hive runs the overlay's blocks) — is ignored here
too, with the reason logged. Findings are never
repaired: they surface as `config.drift[]` on `/api/status`, one
`config_drift:<field>` health row per divergent field, and the Governor
board's config-drift tile ([health-status-events.md](api-reference/health-status-events.md)).

### Migration

The rename is **copy-forward, never destructive**. Writers emit
`/data/hive.yaml.runtime`; readers prefer it and fall back to
`/data/hive.yaml.bak` when it is absent. Nothing renames or deletes the legacy
file on a PVC — outside Kubernetes it is the single copy of the live config, so
mutating it at boot could lose owner customisations with no warning.

A hive booting new code with only the legacy file present therefore boots
normally from that file, and gains the new name on the next config save (on
non-Kubernetes, the entrypoint also copies it forward immediately). Backups capture
both names for the same reason. The legacy fallback can be removed one release
after every live hive has written the new name.

## Reading the provenance report

```jsonc
{
  "fields": [
    {
      "field": "github.app_id",
      "layer": "dashboard-overlay",
      "path": "/data/hive.yaml.dashboard",
      "writer": "spoke (Config.Save) and hub (via heartbeat delivery)",
      "writable": true,
      "value": "5686",
      "also_set_by": ["configmap-seed"]   // a losing, stale value
    }
  ],
  "overlay_rejected": false,
  "identity_issues": []
}
```

- **`also_set_by`** names lower layers that set the field and lost. A
  `configmap-seed` entry here means the ConfigMap holds a stale value that
  looks authoritative and is not.
- **`overlay_rejected`** is the alarming one. It means the overlay failed the
  plausibility guard and was discarded, so the hive is running on the bare
  seed — which, per the table above, can be a small fraction of the real
  config, including a fraction of the agent roster. A rejection is also logged
  at `ERROR` naming the specific cause.
- **`last_good_used`** means a rejected overlay was replaced by the rolling
  last-good config (`/data/hive.yaml.bak`) rather than by the sparse seed. The
  config in effect is then neither the overlay the operator last wrote nor the
  seed, so it is reported explicitly.

### What makes an overlay valid

The guard catches a **truncated or corrupt** overlay — not an unusual one.
To check a config — overlays included — before booting into it, run
[`hive validate`](troubleshooting.md#validate-without-booting-hive-validate):
it loads exactly what a real boot would and exits `0`/`1` without starting
anything.

| Overlay | Verdict |
|---|---|
| `project.org` + one or more agents | valid |
| Zero agents **with** `removed_agents` tombstones | **valid** — a deliberate deletion (#2361) |
| All agents paused | valid |
| Missing `policies` / `data` / `knowledge` / `hive_id` | valid — all optional |
| No `project.org` | rejected — truncated write |
| Zero agents **and** no tombstones | rejected — truncated write |

The tombstone distinction matters: before it existed, deleting your last agent
produced a zero-agent overlay that the guard called corrupt, so the hive booted
from a seed that still listed the deleted agents — silently undoing the
deletion.
- **`identity_issues`** names inconsistencies in the GitHub identity set.

## The GitHub identity set is atomic

`app_id`, `app_slug`, `api_url` and `base_url` are **one identity**. No valid
mixture exists.

| Forge | `app_id` | `app_slug` | `api_url` |
|---|---|---|---|
| GHE | `5686` | `hivecommons-hive-ghe` | `https://<your-ghe-host>/api/v3` |
| Public | `3568013` | `hivecommons-hive` | empty (defaults to `api.github.com`) |

Delivering a GHE `app_id` **without** `api_url` leaves `api_url` empty, which
defaults to public GitHub, and every token request fails:

```
POST https://api.github.com/app/installations/<id>/access_tokens
404 Integration not found
```

This happened on live hives. `identity_issues` in the provenance report names
the condition directly.
