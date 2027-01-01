# Hive troubleshooting

This guide covers the containerized Go service (code under `src/`, including
the current v5 line). Start with the dashboard and service logs, then choose
the symptom and access level below.

Hive supervises agents **inside the `hive` process**: the governor loop,
health checks, login detection and notifications are not a separate systemd
supervisor. **Podman Quadlet systemd units are supported** for the container
lifecycle; that is a different layer.

The separate `bin/supervisor.sh` loop, `hive-healthcheck.service` timer,
`/etc/hive/agent.env`, `AGENT_LOOP_PROMPT`,
`AGENT_AUTO_APPROVE_PHRASE`, and `install.sh`/`uninstall.sh` belong to the
legacy v1 host install and do not apply here.

## Choose a symptom and access level

| Symptom / task | First check | Access for repair |
|---|---|---|
| Hive unavailable / startup failing | [Running service logs](#find-the-running-service-logs) | Deployment host or Kubernetes admin; hosted owners request operator help |
| Config rejected or crash-looping after an edit | [Config load/save](#config-fails-to-load-or-save), then `hive validate` against the real overlays | Deployment/container shell; do not validate only a copied seed file |
| GitHub work disabled | [Credentials](#github-credentials-are-missing-or-invalid) | Dashboard owner; App installation changes need the GitHub installation owner |
| Workflow-file push rejected | [Workflows permission](#workflow-file-pushes-are-rejected-by-github-app-tokens) | GitHub organization/App owner, not a coding agent |
| Hosted hive gone permanently | [Hosted hive recovery](#hosted-hive-disappeared-or-its-url-times-out) | Hosted owner requests a new hive |
| Agent idle, paused or not scheduled | [Agent card](#start-on-the-agent-card-not-in-tmux) | Dashboard operator first; container shell only if needed |
| CLI restarted at an empty prompt | [Resume-kick diagnosis](#cli-restarted-at-an-empty-prompt) | Dashboard operator |
| Repeated CLI deaths but no pod restart | [Memory-kill diagnosis](#cli-dies-without-a-pod-restart) | Host/cluster admin for memory limits; operator for concurrency |
| Need logs without host access | [No-shell route](#no-shell-on-the-host) | Admin MCP is **v6-only**, not assumed available on v5 |
| Notifications absent | [Notification checks](#notifications-ntfy--slack--discord-never-arrive) | Dashboard operator; outbound-network test needs container shell |
| Agent committed but no remote branch/PR | [Publication diagnosis](#an-agent-session-completes-but-no-branch-or-pr-appears) | Container shell, with the agent's UID/HOME |
| Login repeats or Copilot licensing fails | [Login loop](#an-agent-says-please-run-login-but-logging-in-changes-nothing), [license check](#every-copilot-agent-says-you-are-not-licensed-to-use-copilot), [one Copilot agent ignores the login](#one-copilot-agent-stays-at-the-login-prompt-after-a-dashboard-login), [every Claude agent revoked at once](#every-claude-agent-says-oauth-token-revoked--please-run-login-at-once) | Backend account owner; container admin for file-access repair |
| Browser terminal frozen | [Terminal recovery](#the-terminal-looks-frozen--no-new-output-and-reopening-it-doesnt-help) | Browser/dashboard first; container shell only for deeper diagnosis |
| Agent behavior/model unexpected | [Reasoning logs](#an-agent-runs-but-not-the-way-i-expect--why-did-it-do-that), [model selection](#switching-an-agents-model) | Dashboard operator |
| Dashboard access or API startup delays | [Auth/access](#dashboard-auth-and-access-problems), [startup response](#the-api-says-service-starting-up-please-retry), [health endpoints](#health-endpoints) | Dashboard owner or deployment admin, according to the failing layer |
| Dashboard default skin broken | [Skin rollback](#the-dashboards-default-skin-is-broken-or-unreadable) | Dashboard owner |
| Request/effect operation stuck | [Ledger diagnosis](#the-dashboard-shows-issue-request-stuck-or-effect-ledger-op-stuck) | Dashboard evidence first; deployment admin for deeper repair |
| Upgrade failed or Podman service will not start | [Upgrade status](#the-version-badge-says--auto-update-failed-or--auto-update-retrying), [Quadlet failure modes](#podman-quadlet-deployments-failure-modes-docker-does-not-have) | Host admin or cluster admin for the deployed runtime |
| Intentionally erase and rebuild state | [Clean reset](#clean-reset) | Deployment admin; **destructive, back up first** |

Commands labelled Docker/Podman require the deployment host's runtime access;
`kubectl` commands require cluster credentials and the correct namespace.
`tmux`/agent credential-file checks require a shell **inside the Hive
container**, not an unrelated host session. Do not print credential contents.

## Find the running service logs

Docker Compose deployments define `hive` and `gateway` services in `src/docker-compose.yaml`. The Hive process healthcheck calls **both** of the container's listeners — `http://127.0.0.1:3002/api/health` (the Go API) and `http://127.0.0.1:3001/api/health` (the Node auth proxy the gateway actually reaches). The gateway publishes `3001` and proxies to Hive. Start with:

```bash
docker compose -f src/docker-compose.yaml ps
docker compose -f src/docker-compose.yaml logs hive --tail=200
docker compose -f src/docker-compose.yaml logs gateway --tail=100
```

**Access: Kubernetes admin.** The standalone manifests use namespace `hive`,
Deployment `hive`, Service `hive`, and probes on `/api/health` and `/api/livez`
in `src/deploy/k8s/deployment.yaml`; hosted namespaces can differ:

```bash
kubectl -n hive get deploy,pod,svc,pvc
kubectl -n hive logs deploy/hive --tail=200
kubectl -n hive describe pod -l app.kubernetes.io/name=hive
```

Podman (Quadlet) deployments run the same two containers as **systemd units**: `hive.service` and `hive-gateway.service`, generated from `src/deploy/quadlet/` (plus `hive-network.service` and `hive-data-volume.service`). Ask systemd first, not `podman logs`:

```bash
# rootless — drop --user for a rootful install
systemctl --user status hive.service hive-gateway.service
journalctl --user -u hive.service -n 200 --no-pager
journalctl --user -u hive-gateway.service -n 100 --no-pager
```

**Why the unit and not the container.** `hive.container` sets `Notify=healthy`, so the unit stays in `activating` until `/api/health` answers — the unit's state, not the container's, is what tells you whether Hive is *serving*. And a start that times out is deleted: the generated `ExecStart` carries `--rm`, so a failed start leaves no container for `podman logs` to read, while the journal still holds why. `podman ps` / `podman logs hive` remain useful once the unit is `active`, for output the process wrote after it came up.

The process also writes `hive.log` under the configured logs directory (default `/data/logs`, from `governor.logging.dir`, falling back to `data.logs_dir`), and tees the same lines to stdout — so `docker compose logs` / `kubectl logs` show everything the file does. The older per-agent `AGENT_LOG_FILE` heartbeat file from v1 is not used.

### No shell on the host?

Operators without direct host shell access can read Hive's logs, auth proxy output, early startup output, request logs, agent terminal and kick logs, and restart/crash/memory evidence through the admin MCP (available on v6). Start with `log_sources` and `log_read` in [`admin-mcp.md`](https://github.com/hivecommons/hive/blob/v6/src/docs/admin-mcp.md). See also [`admin-mcp.md` § What still needs a host shell](https://github.com/hivecommons/hive/blob/v6/src/docs/admin-mcp.md#what-still-needs-a-host-shell).

## Config fails to load or save

Hive reads `/etc/hive/hive.yaml` by default, or `HIVE_CONFIG`/`--config` when set. Startup logs `failed to load config` when `config.LoadWithDashboardOverlay` fails. Common validation strings in `src/pkg/config/` include:

- `project.org is required`
- `at least one agent must be configured`
- `github.token, github.app_id or github.forge is required`
- `agent <name>: invalid caveman_mode ...`
- `agent <name>: replicas must be between 1 and <max_agent_replicas>` (the fleet replica cap, default 5)
- `governor mode <mode> cadence for <agent>: ...`

In Kubernetes, edit the ConfigMap/Secret source and restart the pod; dashboard edits are stored in the `/data` PVC overlay. In Docker Compose, edit the bind-mounted `src/hive.yaml` or the dashboard overlay and restart `hive`.

**`at least one agent must be configured` after you fixed the seed.** The seed (the ConfigMap or the mounted `hive.yaml`) is only read on the first boot. After that, `/data/hive.yaml.runtime` wins, and a stale `/data/hive.yaml.bak` is the fallback when the runtime file is missing. A seed with no `agents` block can leave a runtime file with no agents too, so adding agents to the seed alone does not fix the next boot. After you add an `agents` block to the seed, delete both `/data/hive.yaml.runtime` and `/data/hive.yaml.bak` from the `/data` volume and restart, so the next boot reads the fixed seed again. Deleting them drops any settings saved from the dashboard, which a hive that never started has none of. See [Agent configuration](agent-configuration.md) for which file wins at each boot.

### Validate without booting: `hive validate`

**Access: deployment/container shell.** Validate before applying a config,
without starting the service. `hive validate` (alias
`hive --config-check`) loads the config byte-for-byte the way a real boot does
— `config.LoadWithDashboardOverlay`, so the dashboard overlay
(`/data/hive.yaml.dashboard`) **and** the per-agent overlay files under
`data.agents_dir` (`/data/agent-configs/*.yaml`) are included — then exits
without starting anything. Validating only `hive.yaml` would miss exactly the
failure mode that motivated the command: in #6024 the contradiction that
bricked a spoke lived in an agent overlay file, and once the spoke was
crash-looping, the dashboard API that is the supported way to fix the config
was served by the very process the config was killing.

```console
$ hive validate
config OK: /etc/hive/hive.yaml
  agents (3): [guide quality supervisor]
    supervisor <- /data/agent-configs/supervisor.yaml
```

- **Config path** — same resolution as a real boot: `/etc/hive/hive.yaml` by
  default, overridden by `HIVE_CONFIG` or `-config <path>`.
- **Exit code** — `0` when valid; `1` when not, deliberately the same code as
  a boot-time config failure, so a CI step or pre-flight init container needs
  no special casing. On failure it prints `config INVALID: <path>` and the
  first error.
- **Provenance** — the `<agent> <- <file>` lines name which overlay file each
  surviving agent entry came from, so you can see entries that arrived from
  files you might not have thought to look at. Overlays dropped by the
  invalid-overlay guard are already gone from the reported roster and were
  logged at `ERROR` during the load — see
  [Config layering](config-layering.md#what-makes-an-overlay-valid).

Run it inside the deployment that holds the real overlay files, not against a
local copy of `hive.yaml`:

```bash
docker compose exec hive hive validate          # Docker Compose
kubectl exec deploy/hive -- hive validate       # Kubernetes
podman exec hive hive validate                  # Podman
```

### Report configuration risks: `hive doctor`

`hive doctor [-config path] [-json]` loads the config the way `hive validate` does and reports findings without gating on them (exit 1 only when the config does not load). The `review_fixer` check reports whether `review.fixer_agent` names an enabled, unpaused, push-capable agent, whether each `review.fixer_fallback_agents` entry is usable, which push-capable agents exist, why any configured fixer would be refused, and the YAML to fix it. Severity is `warn` when a red PR could go unrepaired (the same condition as the startup `review fixer config` warning), `info` when only fallbacks resolve, and `ok` otherwise. It uses the same classifier as the no-push-capable-fixer escalation comment ([hivecommons/hive#24923](https://github.com/hivecommons/hive/issues/24923)).

## GitHub credentials are missing or invalid

When no token or App credentials are usable, Hive starts the dashboard but disables write-capable GitHub work. The code logs these exact messages from `src/cmd/hive/main_github_app.go` depending on the state:

- `no GitHub token configured (set github.token or github.app_id in config) — starting in dashboard-only mode`
- `GitHub App configured without credentials — hive starting in dashboard-only mode. Install the app and provide installation_id + key to enable agents.`
- `persisted user token is invalid or expired`

Check the configured `github:` block, the `HIVE_GITHUB_TOKEN` secret/env var, or the GitHub App `app_id`, `installation_id`, and `key_file`. For App setup, use the dashboard banner or `/gh-setup`; details are in [GitHub App setup](github-app-setup.md). Note the dashboard calls this the **Forge App** — the app for your forge (your source control system, e.g., GitHub, GitHub Enterprise, GitLab, or Gitea) — under Governor Config → Forge App. GitLab, Gitea, and Forgejo are **not supported for running a hive** today; see [Forge setup: GitLab, Gitea, and Forgejo](forge-app-setup.md).

## Workflow-file pushes are rejected by GitHub App tokens

This rejection means the GitHub App installation has not accepted the
repository **Workflows** permission:

```text
! [remote rejected] <branch> -> <branch> (refusing to allow a GitHub App to create or update workflow `.github/workflows/<file>.yml` without `workflows` permission)
```

The branch and filename vary, but the trigger is any push authenticated with a
GitHub App installation token that creates or updates a file under
`.github/workflows/`. The failure happens during `git push`, before
[`hive-open-pr`](hive-open-pr.md) can request a PR, so an otherwise healthy
agent may finish with local commits but no remote branch or PR.

The in-repo token tiers are deliberately asymmetric:

- `contributor` tokens request issues, contents, and pull-requests write, but
  do **not** request Workflows. This keeps ordinary PR-capable agents from
  modifying GitHub Actions workflows.
- `trusted` and `merger` tokens request `workflows:write` so trusted-tier
  agents can publish workflow fixes. If the App installation has not granted
  Workflows yet, GitHub refuses that token mint; Hive logs the missing grant,
  retries without Workflows, and the later workflow-file push is rejected by
  GitHub.

Only an organization owner or App owner can fix the grant. A PR cannot change
GitHub App permissions. Remediation:

1. Open the Hive GitHub App settings in GitHub:
   **Settings → Developer settings → GitHub Apps → `<hive app>`** (or the
   owning organization's GitHub App settings).
2. Open **Permissions & events**.
3. Under **Repository permissions**, set **Workflows** to **Read and write**,
   then save the App permission change.
4. Re-authorize every affected installation. Existing installations keep their
   old grants until an owner accepts the updated permission request, typically
   from the installation's GitHub prompt or **Settings → Integrations/GitHub
   Apps → `<hive app>` → Review request**.
5. Re-run the agent or re-push the branch after the installation has accepted
   the new grant.

Until the installation grants Workflows read/write, workflow changes from
agents must be delivered as a patch on the tracking issue for a maintainer to
apply with their own credentials. Include the target branch, every changed
workflow path, a complete unified diff, and the verification command/output a
human should run after applying it.

## Hosted hive disappeared or its URL times out

Hosted hives that never complete setup or go inactive are **reaped on a timer**: the hive vanishes from the hub's Usage view and the old `https://<id>.hive.hivecommons.dev` URL times out permanently. This is expected reclamation, not an outage. Recovery:

1. **Request a new hive** from the hub's `/get-started` wizard (hosted hub: `https://hive.hivecommons.dev/get-started`, the **Request a hive** button). The old URL will not come back.
2. **Install the Forge App immediately** on the new hive — the GitHub App on GitHub.com, or the same app on your GHE host for enterprise. See [GitHub App setup](github-app-setup.md) and the [getting-started guide's Step 0](getting-started.md#step-0--before-you-start-do-this-first).
3. An installed Forge App plus regular heartbeats keeps the new hive from being reaped again.

On GitHub Enterprise, a 404 from the install link usually means the hive is pointed at github.com instead of your GHE host (or vice versa) — check which source control host is configured under Governor Config → Forge App.

### A new hive is stuck in `provisioning` after a hub restart

The hub's provisioning queue is in memory, so a hub restart can drop a job that
was queued but had not started yet. The hive record under
`/data/saas/hives/<id>/meta.json` is the source of truth for recovery, and the
hub recovers automatically:

- On startup, before the provision watcher starts timing anything out, the hub
  scans records that are still `status: "provisioning"` with no
  `dashboard_token_hash`. A record whose deployment is already serving one
  replica is marked `running` and is **not** re-applied. Any other such record
  is requeued once, using the same idempotent manifests.
- A job records `provision_attempt_at` when it actually starts. The five-minute
  timeout applies only to a record with an attempt marker; a record with no
  attempt is requeued instead of being failed.
- Recovery is bounded by `provision_requeues`. After three requeues a record is
  marked `error` instead of being retried forever.

The record's `error` text tells you which path ran:

| `error` | Meaning |
|---|---|
| `provisioning queue lost; requeued` | The job never started (typically a hub restart) and is back on the queue. Transient. |
| `requeue failed: provisioning retries exhausted` | The record was requeued the maximum number of times without ever starting. Escalate: inspect hub logs for repeated restarts or an unreachable cluster. |
| `requeue failed: no cluster config for <id>` | The record names a cluster that is not in `/data/saas/clusters.json`. Fix the cluster registry, then delete and recreate the hive. |
| `provisioning timed out` | A provision attempt actually ran and did not converge within five minutes. This is a real apply failure, not a lost queue entry. |

Diagnose with:

```bash
kubectl -n <hub-namespace> exec <hub-pod> -- cat /data/saas/hives/<id>/meta.json
```

Look at `status`, `error`, `provision_attempt_at`, `provision_requeues`, and
`dashboard_token_hash`. A queued-but-never-started record has an empty
`provision_attempt_at` and no `dashboard_token_hash`.

## A hive Deployment is stuck at 0 replicas after config surgery

A break-glass config edit drained the Deployment and the restore did not fire
([#21167](https://github.com/hivecommons/hive/issues/21167)). The surgery flow
records its restore target on the data volume at
`/data/.config-surgery.json` and on the Deployment annotations
(`hive.io/config-surgery-prior-replicas` and friends), so recovery is
deterministic. First check whether the independent watchdog already handled it:
`kubectl -n <namespace> get cronjob hive-surgery-watchdog` and its recent Jobs.
It restores the Deployment once the recorded window passes. If it is absent or
has not run, continue:

1. Read the marker: `kubectl -n <namespace> exec <pod> -- cat /data/.config-surgery.json`
   (or run `hive config-surgery status` in a pod that mounts the volume). It
   names the Deployment and the `prior_replicas` to restore.
2. Let the tool restore: `hive config-surgery restore` from a pod with the
   hive image, `hive-sa`, and the `hive-data` volume. It is idempotent and
   clears the marker after the scale succeeds.
3. If the API is unreachable, scale manually:
   `kubectl -n <namespace> scale deployment/hive --replicas=<prior_replicas>`.
   The next hive start consumes the marker and clears it without touching the
   running replica count.

A hive that starts while a marker is pending will also consume it. If the
marker is unreadable or from a newer schema, Hive logs
`config surgery marker unreadable` and leaves it in place rather than guessing.
The surgery itself is documented in
[Editing `hive.yaml`](editing-hive-yaml.md#break-glass-surgery-draining-a-hive-with-a-guaranteed-restore).

## Agents are stuck, paused, or need CLI login

### Start on the agent card, not in tmux

Since v4.1.0 ([#5594](https://github.com/hivecommons/hive/issues/5594)) the dashboard agent card states **every** reason an agent will not run at once, so read it before reaching for `tmux`. Under the card state (and on the ops-center detail panel) is a blockers line with three segments:

- **`session`** — `up` (live tmux session), `down` (no live session; `↻ restart` asks the supervisor to respawn it), or `disabled` (disabled in config; the governor never starts it). Since [#7223](https://github.com/hivecommons/hive/issues/7223) re-enabling is one click: flip the **0/1 master-power switch** shown on the agent card, the ops-center detail panel, and the config dialog — it writes the agent's `enabled` flag (`PUT /api/config/agent/{name}/general`). Enablement is a separate axis from pause: disabling removes the agent from scheduling in every mode, so a disabled agent deliberately offers no pause/resume toggle — the power switch is its only control.
- **`scheduling`** — the governor cadence for the current mode when the agent is kickable, or **every** live reason it is not, joined together (for example `paused + off in surge mode`). All of the listed reasons must be cleared; fixing one is not enough. On-demand agents show `on demand`.
- **`next kick`** — an ETA (`in 12m`, `due now`) rather than a wall-clock time, or `never` while any scheduling blocker exists.

Two more card behaviors remove the old one-reason-per-click treasure hunt:

- **Zero cadence is named.** An enabled, governor-kickable agent with no cadence in *any* mode that has never been kicked shows a `⏱ never scheduled — set cadences` chip; clicking it opens the agent's Cadences tab. This is the per-agent form of the fleet-level "never kicked" banner — both are driven by the same predicate, so they cannot name different agents.
- **A cadence in the wrong mode is named too** ([#7474](https://github.com/hivecommons/hive/issues/7474)). An agent that *some* mode schedules but the current one does not — no entry for the current mode, and none in `idle`, which every other mode inherits — is not kicked until the mode changes, and would otherwise read as healthy: enabled, session up, a cadence configured, not on-demand. The card renders it in the same hollow-green "off" state as a governor-paused agent, the `scheduling` segment reads `no cadence in busy (only in surge)`, and the fleet banner `agent(s) reviewer (cadence only in surge) not scheduled in the current busy mode …` names the same agents. The shape to look for is a cadence **only in `surge`**: the agent runs while the backlog holds the fleet in surge, and its own success — driving the backlog below the threshold — removes its schedule. Add an entry for the mode the fleet is in, or an `idle` entry to cover every mode. An explicit `pause`/`off` entry is not this: that is an operator choice, and the card reports it as `off in <mode> mode`.
- **Crash-restarted at an empty prompt:** follow the [resume-kick checks](#cli-restarted-at-an-empty-prompt).
  If the banner says `OOM-killed (container hit its memory limit)`, use the
  [memory-kill checks](#cli-dies-without-a-pod-restart) instead; another kick
  does not repair memory exhaustion.
- **A paused agent's primary action is always its pause toggle.** With a live session the button is `▶ resume`, and its tooltip names anything resuming will *not* clear. If the session is also down, the one button reads `▶ start & resume` and clears both flags in a single click — client-side chaining of the two existing endpoints (`POST /api/resume/{agent}` first, so the fresh session is never born paused, then `POST /api/restart/{agent}`). No new API surface; scripts can chain the same two calls. A paused agent never offers a bare Start.

A "Kick failed" toast or a `kick_refusal` health warning is explained reason by reason in [Kick refusals](kick-refusals.md).

If the card says the agent should be running (session up, scheduling shows a cadence, next kick has an ETA) and it still misbehaves, *then* drop into the session as described below.

### CLI restarted at an empty prompt

**First check — dashboard access:** read the agent card and fleet banner.
Hive relaunched the CLI after a mid-turn crash, but an early **resume kick**
(the prompt to continue work) can be refused by the governor.

| What you see | Meaning | Next action |
|---|---|---|
| Banner says the resume-kick gate refused an early kick | `interval_throttle`: a second crash within the same cadence interval | Kick from the agent card now, or wait for the next scheduled slot |
| No per-agent banner; card shows pause, no schedule, on-demand or time-of-day scheduling | Idle by configuration | Change only the intended scheduling/pause setting; restarting the CLI does not change it |
| Fleet-wide `token budget exhausted` banner | Budget refused the kick | Resolve the budget condition; do not treat it as a missing session |

**Limits:** at most one resume kick per cadence interval; none while the mode
pauses or does not schedule the agent, for on-demand/time-of-day agents, or
while the budget is exhausted.

<details>
<summary>Exact logs and banner reconciliation (diagnostic reference)</summary>

- Throttle: `restarted agent NOT resume-kicked (cadence/budget gate); it idles until its next scheduled slot`,
  with `reason=interval_throttle`.
- Configuration refusal (info, with `reason=`):
  `restarted agent NOT resume-kicked (cadence/budget gate); idle by configuration`.
- Budget refusal: `...; budget exhausted, kicks suspended`.
- Only throttling raises the per-agent fleet banner:
  `agent scanner is idle at a fresh prompt: its CLI crashed and was restarted, but the resume-kick gate refused an early kick (one resume kick per cadence interval) - kick it from the agent card now, or wait for its next scheduled slot`.
- Every evaluation reconciles that banner. It clears when a scheduled/manual
  kick reaches the agent; the agent is operator-paused, disabled or removed;
  its session is busy/working; a non-throttle gate would now refuse it (such
  as a mode change to pause); or it is older than two cadence intervals
  (6h when the interval is unknown).

Background: [resume gate #2573](https://github.com/hivecommons/hive/issues/2573)
and [refusal reporting #9612](https://github.com/hivecommons/hive/issues/9612).

</details>

### CLI dies without a pod restart

**First check — dashboard/log access:** look for
`OOM-killed (container hit its memory limit)` on the agent banner and
`agent crash coincides with cgroup OOM kills` in the logs (before/after
counts). A **cgroup** is the kernel's resource-accounting group; **OOM**
means out of memory.

**Repair — deployment admin plus operator:** inspect/raise the pod's memory
limit or reduce concurrent sub-agents. New hub-provisioned spokes use 16Gi
for this reason; do not assume an existing spoke has that limit. Another
kick does not solve memory pressure.

**Why Kubernetes can look healthy:** the kernel can kill an agent CLI inside
the container without killing its main process, so there is no pod restart
and no Kubernetes `OOMKilled` status. With container-shell access, the
confirming counter is `oom_kill` in `/sys/fs/cgroup/memory.events`
(or cgroup v1 `memory/memory.oom_control`).

### Inspecting the session

**Access: shell inside the Hive container/pod.**

Agents run in tmux sessions named `hive-<agent>` managed by Hive's agent manager. There is no v1 `bin/supervisor.sh` loop: the manager drives each agent by delivering a *kick* (its next work prompt) directly into the session and, once running, auto-dismisses the CLI's own startup consent screens.

The login detector (`scanForLoginRequired` in `src/cmd/hive/main.go`) scans recent tmux pane output for the regexes in `governor.sensing.login_patterns`. On a match it logs `login required detected`, pauses the agent, and sends a high-priority notification telling you to attach to `hive-<agent>` and run that backend's login command. For a `claude` agent running on the operator's long-lived token (`HIVE_CLAUDE_OAUTH_TOKEN` or its `_FILE` source) the notification is titled `Claude token rejected: <agent>` instead and omits the login command, since `/login` cannot fix a rejected token; follow [Replace a Claude operator token](backend-auth-recovery-runbook.md#replace-a-claude-operator-token) in the runbook.

Useful checks from inside the Hive container/pod:

```bash
tmux ls
tmux capture-pane -t hive-scanner -p -S -80
tmux attach -t hive-scanner
```

Detach from tmux with `Ctrl+B`, then `D` — the session keeps running.

To recover a paused agent:

1. Complete the CLI login for that backend outside the pause. Attach to the session (`tmux attach -t hive-<agent>`) and run the login command shown in the notification: `claude login`, `copilot auth login`, `gemini auth login`, or the backend-specific command. The picker expects an interactive OAuth/browser flow, so complete it from a terminal you control rather than leaving the unattended session blocked on it.
2. Resume the agent from the dashboard, or `POST /api/resume/{agent}`. If the pause outlived its session, the card offers a single `▶ start & resume` instead — see [Start on the agent card, not in tmux](#start-on-the-agent-card-not-in-tmux).

For `claude` agents you rarely need step 2. A successful dashboard Claude sign-in (the agent card's **Sign in Claude for all agents** button, which is one fleet-wide sign-in, not a per-agent login) resumes every claude agent that the login detector paused. It resumes only those: a pause with any other trigger, such as an operator's (`dashboard-api`), the fleet breaker's or a hook's, stays as it is. Each resume is in the Audit Log as `resume` with `trigger=claude-sign-in`, and the sign-in's `claude_auth_complete` entry lists the agents it resumed. The sign-in also re-links any agent whose credential link a token refresh had broken; such an agent's card says **credential bridge broken (private stale file)** until then (see [the agent watchdog notes](agent-watchdog.md#some-claude-agents-stay-on-login-expired-after-a-sign-in)).

If an agent returns to "needs login" immediately after resuming, the credentials themselves are the problem (expired token, revoked API key, or an account-level sign-out). Re-authenticate that backend's CLI as the agent user, then resume again so the fresh session is picked up.

## A permission prompt seems to block an agent

On the containerized runtime you normally do **not** need to configure an auto-approve phrase. Claude Code agents launch with `--dangerously-skip-permissions` (`src/crux/agent/manager_launch.go`). Hive seeds `skipDangerousModePermissionPrompt: true` into the Claude settings each agent reads (the shared `/data/home/.claude/settings.json` for `claude` agents, the per-agent HOME and `--settings` file for inference backends) so the "WARNING: Claude Code running in Bypass Permissions mode" screen does not appear at all. If it appears anyway, a kick that finds it selects "Yes, I accept" before delivering instead of restarting the CLI, and the watcher re-runs the `dismissInferencePrompts` routine for any `claude` or inference agent that stays on a consent screen for more than 30 seconds. That routine also dismisses the custom-API-key prompt and generic "Enter to confirm" menus without a hardcoded phrase list. A hive log line `stuck on consent screen, restarting before kick` means the screen could not be accepted in place.

Inference backends (`litellm`, `vllm`, `llm-d`) run Claude Code with an isolated per-agent `HOME`. Hive pre-seeds that HOME's `.claude.json` with onboarding complete and workspace trust entries for `/data/agents/<agent>` and any repo/worktree directories already present below it, then repairs those entries before each Claude launch. This keeps fresh pods from stopping on Claude Code's "Quick safety check: Is this a project you created or one you trust?" dialog.

`claude` agents signed in with a subscription get the same two answers in their own per-agent HOME (`/data/home/agents/<agent>/.claude.json`) before each launch, so an agent switched to the `claude` backend does not open on the "Security notes … Press Enter to continue" screen or the trust dialog. This seed only adds `hasCompletedOnboarding` and the trust entries. It keeps every other key, including the signed-in account, and the file's owner and mode. A file hive cannot read (for example an agent-owned `0600` file on a hive that does not run as root), cannot parse, or cannot replace with the same owner is left as it is, with one `claude first-run seed skipped` warning in the hive log. In that case the trust watcher still presses Enter on the security notes and answers the trust dialog with "Yes, I trust this folder". Agents with no per-agent UID, and hives using `HIVE_SHARED_AGENT_HOME=1`, are not seeded: their `.claude.json` is the hive process's own, or one file shared by the whole fleet.

If an agent still looks wedged on a prompt, capture the pane (`tmux capture-pane -t hive-<agent> -p -S -80`) and check the `hive` logs. A prompt whose selected default is negative (for example "No, exit") is navigated away from before Enter is sent; a genuinely novel prompt that the routine does not recognize is the case to report, along with the captured pane text.

## Notifications (ntfy / Slack / Discord) never arrive

Notifications are sent in-process by the notifier (`src/pkg/notify/notify.go`), configured under the top-level `notifications:` block in `hive.yaml`, not by a systemd healthcheck timer:

```yaml
notifications:
  ntfy:
    server: https://ntfy.sh
    topic: my-hive-alerts
```

The Docker Compose `NTFY_SERVER` / `NTFY_TOPIC` environment variables are just passthrough for this block and, when set, override the YAML values. Fields are `notifications.ntfy.server` and `notifications.ntfy.topic` (both required); Slack and Discord use `notifications.slack.webhook` and `notifications.discord.webhook`. See [Notifications](notifications.md) for the full schema.

To debug:

```bash
# 1. Does the outbound path work at all? (posting to the same topic Hive uses)
curl -d "test" "https://ntfy.sh/my-hive-alerts"

# 2. Is the block actually loaded? Grep the running config / logs.
kubectl -n hive logs deploy/hive | grep -i notif
```

A blank or misspelled `topic` is the most common cause of "posted but nothing arrives." Note that a notification only fires on an actual event — budget warning/exhausted, an SLA breach, a login-required detection, or a fix-loop escalation — so silence when nothing is wrong is expected. There is no periodic "log went stale" ping in v4.

## An agent writes a heartbeat but its work is obviously broken

Liveness is judged by the governor's in-process health check, so an agent that keeps its session alive but silently no-ops its actual work can still look healthy. Two defensive habits:

1. **Read the work counts, not just liveness.** If an agent reports "Issues triaged: 0" cycle after cycle in the logs, that is the signal — `kubectl -n hive logs deploy/hive | grep <agent>` or attach to the session.
2. **Cross-check an external surface.** Confirm the effect the agent is supposed to produce (a GitHub API query for the PRs/issues it claims to have handled) rather than trusting its self-reported state.

## An agent session completes but no branch or PR appears

The agent ran, the session ended cleanly, the fleet view shows it healthy — and there is no PR and no branch on the remote. Often the agent's own summary says so plainly, in words like "branch committed locally but push failed due to git authentication issue."

This is not the agent deciding no work was needed. The work was done; it could not be published. The fleet view cannot tell you which, because from the governor's point of view the session *is* healthy — the agent hit an auth error, correctly refused to manipulate git credentials, and wrote an honest summary. See [kubestellar/hive#5343](https://github.com/hivecommons/hive/issues/5343).

There are two distinct causes with the same symptom, and they are distinguishable.

### First: confirm the work exists and is unpublished

```sh
# Does the branch exist on the remote at all?
gh api "repos/<owner>/<repo>/git/ref/heads/<branch>" 2>&1 | head -3

# Did the agent commit it locally? (per-agent HOME, not the dev user's)
ls -d /data/home/agents/<agent>/* 2>/dev/null
```

A 404 from the first command plus commits in the agent's working copy is this scenario. If the branch *is* on the remote, the problem is downstream — go to [`hive-open-pr`](hive-open-pr.md#diagnosing-a-pr-request-that-never-opens) instead.

### Cause 1 — the credential helper is not reachable from the agent's UID

The helper is invoked per-UID, and agents do **not** share the dev user's `$HOME`: each per-agent UID runs with its own `$HOME` under `/data/home/agents/<name>`, which has no `.gitconfig`. `git config --global` writes to the *caller's* `$HOME`, so wiring the helper that way makes it invisible to every agent. The helper is therefore wired **system-wide in `/etc/gitconfig`**, written from the entrypoint's root phase — see [#5343](https://github.com/hivecommons/hive/issues/5343) for the original defect and [#5352](https://github.com/hivecommons/hive/pull/5352) for the fix.

Check the layer that actually matters, from a process with no per-user config — this is the same probe the entrypoint runs at boot:

```sh
# Inside the hive container. Empty output = the helper is invisible to agents.
HOME=/nonexistent XDG_CONFIG_HOME=/nonexistent \
  git config --get-regexp '^credential\.' | grep git-credential-hive.sh

# Or ask as the agent UID directly:
su -s /bin/sh hive-<agent> -c 'git config --get-regexp credential'

# The file that supplies it — must exist and be world-readable (0644).
ls -l /etc/gitconfig
```

Each should list `/usr/local/bin/git-credential-hive.sh`. The boot log records the same verdict, so you can also just read it back:

```sh
kubectl -n hive logs deploy/hive | grep 'git credential helper'
```

- `git credential helper VERIFIED reachable without a per-user .gitconfig` — this cause is ruled out. Go to cause 2.
- `WARN: git credential helper is NOT reachable ...` — this is your cause. Every agent on this hive will commit branches it cannot push. Restart the hive so the entrypoint's root phase rewrites `/etc/gitconfig`; if that phase never ran (a boot that could not become root), only the dev user's global config exists and no agent will ever push.

Also confirm the agent's own scoped token is present and readable by its UID — the helper needs it:

```sh
su -s /bin/sh hive-<agent> -c 'test -r "$HIVE_AGENT_TOKEN_CACHE" && echo readable || echo MISSING'
```

Never print the file's contents.

### Cause 2 — the credential went stale mid-task (silent refresh failure)

Contributor-relay tasks are pushed with a scoped token the hub re-mints periodically, a few minutes before its TTL expires. When a re-mint **fails**, the hub logs a warning and keeps the old token; the relay is told nothing. See [kubestellar/hive#5447](https://github.com/hivecommons/hive/issues/5447).

The signature is different from cause 1, and it is a timing signature:

| | Cause 1 (helper unreachable) | Cause 2 (refresh failed) |
| --- | --- | --- |
| Which agents | **all** agents on the hive | usually one long-running task |
| When the push fails | the **first** push of any task | roughly an hour in, after earlier pushes in the *same* task succeeded |
| Boot-log probe | `WARN: ... NOT reachable` | `VERIFIED reachable` |
| Where it is recorded | entrypoint boot log | hub log only — nothing agent-side |

So: **a task whose earlier pushes worked and whose later ones did not is cause 2, not cause 1.** Confirm from the hub log:

```sh
kubectl -n hive logs deploy/hive | grep -iE 'token.*(refresh|mint)'
```

A short task that never pushes successfully at all is cause 1.

### If neither fits

Read what the PR-request watcher itself concluded. It probes the repository and then the head ref before blaming a push, and writes its verdict to the request's result file — the shapes and where to find them are in [`hive-open-pr`](hive-open-pr.md#diagnosing-a-pr-request-that-never-opens).

```sh
kubectl -n hive logs deploy/hive | grep 'pr-request watcher'
```

## "HIVE_AGENT_TOKEN_CACHE unset, no read credential available"

This advisory means an agent tried to read the primary GitHub repository with
`gh`/Git and no scoped App token (or native-install `gh` login) was available.
It is **not** expected on normal per-UID Kubernetes deployments: those agents
inherit `HIVE_AGENT_TOKEN_CACHE`, the entrypoint pre-creates the cache, and the
manager mints it before launch. Writes can still work through the hive's App
write gate while reads fail, because advisory agents do not receive
`GITHUB_TOKEN` directly.

Common causes:

- **The persisted UID map is empty or truncated.** The boot log shows
  `[entrypoint] WARN: Failed to build UID map` (older images) or
  `WARN: persisted UID map /data/.hive/uid-map.json unreadable … rebuilding`,
  followed by `no UID map found, agents will share dev UID`. A 0-byte
  `/data/.hive/uid-map.json` is what an unsynced rename leaves behind when the
  node crashes mid-boot (seen on CephFS-backed `/data`). Current images recover
  automatically from directory ownership; on older images delete the empty
  file and restart the pod:

  ```sh
  kubectl -n <ns> exec deploy/hive -c hive -- sh -c 'test -s /data/.hive/uid-map.json || rm -f /data/.hive/uid-map.json'
  kubectl -n <ns> rollout restart deploy/hive
  ```

  A Kubernetes or Podman hive in this state also reports a failing
  `uid_isolation` health check (dashboard health summary and
  `/api/health/deep`), which the hub surfaces as a `health-check-failing`
  fleet alert ([#11713](https://github.com/hivecommons/hive/issues/11713)).

- The agent is running in a deployment that does not use the per-UID manager
  path (native/systemd, Compose/Quadlet, or a Kubernetes pod whose UID
  isolation did not initialize), so `HIVE_AGENT_TOKEN_CACHE` is legitimately
  absent. On native installs, use the native `gh auth login` fallback.
  For App-identity deployments that intentionally share a UID (for example,
  OpenShift `restricted-v2`), set `github.shared_uid_read_token: true` and
  restart the hive. With App auth configured, the manager mints and refreshes
  per-agent caches under `/var/run/hive-metrics/agent-tokens/`, owned by the
  shared UID with mode `0600`, and exports `HIVE_AGENT_TOKEN_CACHE`. Tokens
  grant only metadata, contents, actions, checks, pull requests and issues
  **read** access, regardless of agent role; writes continue through relays.
  This is default-off because shared-UID agents can read each other's caches.
  The boot log reports the opt-in next to `no UID map found`.
  Ensure the shared UID can write the cache directory. This option does not
  restore UID isolation or clear the `uid_isolation` health alert.

- **Writes blocked with `proxy: agent could not be identified`.** The proxy
  could not attribute the write to an agent, so it fails closed to ADVISORY
  (this is not an agent-mode misconfiguration, and the proxy never trusts a
  self-asserted `Proxy-Authorization` name instead). The log line's `reason`
  field says why: `shared_uid_mode` (a UID map with no per-agent UIDs and no
  forced egress, the OpenShift `restricted-v2` shape; fix by granting the
  NET_ADMIN SCC per [net-admin-requirement.md](net-admin-requirement.md)),
  `no_uid_map` (no `uid-map.json` was loaded when the proxy started; see
  below), `port_not_in_socket_table` (the peer
  port is not visible in `/proc/net/tcp{,6}`), `uid_not_in_map` (the socket
  owner's UID, logged as `peer_uid`, belongs to no agent) or `no_peer_port`.
  The fleet reporter files this as the operator-action class
  `proxy_writer_unidentified`, not as a fleet bug, except for `no_uid_map` and
  `shared_uid_mode`: those are the deployment shape, not a defect, and stay in
  local logs only (#20496).

  For `no_uid_map`, look for `no UID map found, agents will share dev UID` and
  `proxy: no UID map` in the startup log. The proxy and the agent manager read
  `/var/run/hive/uid-map.json` once, at startup. A map that is missing then
  stays missing until the next restart, so the proxy cannot later switch to
  trusting a self-asserted identity (#18184). The two usual causes:
  - **The container booted with no agents in `hive.yaml`.** The entrypoint's
    root phase creates the per-agent users, writes `uid-map.json` and sets up
    forced egress only for the agent names it finds in `hive.yaml` at boot.
    Agents added after that run under the shared `dev` UID and cannot be
    attributed. Restart the hive once its agents are configured. The startup
    log should then show `UID map written to …`.
  - **No entrypoint root phase ran at all** (local dev, a native or systemd
    install). No map can exist, so blocking writes is the correct result.
    Run the container image, or set `HIVE_PROXY_ADVISORY_OK=true` to
    deliberately accept the self-asserted `Proxy-Authorization` identity.

- **`proxy upstream dial failed` for `api.github.com:443`.** The proxy could
  not open its TLS connection to GitHub. The log's `error_class` field says
  `timeout`, `refused`, `dns`, `unreachable`, `reset`, `tls` or `other`, next
  to `host` and `error`; a burst of these is a flaky egress path on the
  cluster and stays in the logs only. If it persists for over an hour the
  reporter raises the operator-action class `proxy_upstream_degraded`; check
  cluster egress, DNS and any outbound proxy toward GitHub.
- The cache file exists but is empty, unreadable, or was not pre-created by the
  entrypoint as `dev:hive-<agent> 0640`. When the hive had to create the file
  itself (owner-only `0600`, which the agent cannot read), every token write
  for that agent logs the `not pre-created` warning (with `existing=true` on
  the writes after the first) and `per-agent token cached ...
  pre_created=false`. The next restart creates the file for the agent's
  private group, as long as the entrypoint lists the name: a configured agent,
  its declared replicas, or an autoscale lane's replicas up to the cap.
- The GitHub App is not installed on the repo, or token minting failed for the
  installation/repository. A hosted hive whose `project.org` is still the slot
  placeholder (`available-…`) logs `app <id> has no installation for
  "available-…"` every poll and runs with no GitHub credentials at all; set the
  real org in the dashboard so installation auto-discovery can succeed.
- On GitHub Enterprise (for example `github.ibm.com`), the hive is missing the
  enterprise host setting, so `gh`/Git are looking at the wrong host credential.

Check from inside the hive container:

```sh
su -s /bin/sh hive-<agent> -c 'printf "%s\n" "${HIVE_AGENT_TOKEN_CACHE:-unset}"; test -r "$HIVE_AGENT_TOKEN_CACHE" && echo readable || echo MISSING'
```

Never print the file contents. On an intentional shared-UID App deployment,
check the opt-in above and the manager's token-mint logs; no personal login or
shared full-privilege token fallback is needed. For a native install using a
personal login, check that `gh auth status --hostname github.ibm.com` succeeds
after launch. For GitHub Enterprise, set the primary
GitHub host/base URL so agents inherit `GH_HOST=github.ibm.com`, and
install/authorize the GitHub App on the target repo (`Jaedon-Paget/kie` in the
reported case). On per-UID Kubernetes, `unset` or `MISSING` points to a broken
entrypoint/UID-isolation setup; restart the pod and inspect the boot log for the
agent token-cache creation lines.

The wrapper intentionally does **not** fall back to the shared full-privilege
App token: doing so would let an advisory agent read/write with fleet-wide
installation permissions instead of its tier-scoped credential.

## An agent says "Please run /login" but logging in changes nothing

Check whether the same line carries **`API Error: 403`**. If it does, the agent is
**already logged in** and `/login` cannot help.

Claude Code prefixes *every* API error with its login hint, so an upstream refusal
renders like this:

```
● Please run /login · API Error: 403 {"type":"error","error":{"type":"api_error",
  "message":"inference backend returned 403: {"error":{"message":"team not allowed
  to access model. This team can only access models=['gemini-2.5-pro',
  'gcp/gemini-3.1-pro-preview', 'aws/claude-sonnet-4-6', ...]"}}
```

While Claude Code is still retrying, its TUI clips this line to one pane row and
shares it with a right-aligned `Retrying in Ns · attempt N/M` countdown, so the
message is cut off until every retry is exhausted. Hive's inference proxy built
that message, so the agent's dashboard card shows the **full** text it returned
(the red inference-backend banner) as soon as the failure happens (#11761).

The status is the tell:

| status | meaning | fix |
| --- | --- | --- |
| **401** | authentication — the caller is not identified | `/login` |
| **403** | authorization — the caller *is* identified and is not permitted | not `/login` |

The usual cause on an inference backend (`litellm`, `vllm`, `llm-d`) is that the
agent's **model id does not match what the gateway entitles**, exactly. Read the
allowed list out of the error and compare it character by character with the
agent's configured model — separators and prefixes both matter:

```
configured:  claude-sonnet-4.6
entitled:    aws/claude-sonnet-4-6
                 ^^^^         ^
```

`.` versus `-`, and a missing `aws/` prefix, are each enough for a 403. For plain
`vllm`/`llm-d` backends hive passes model ids through **verbatim** on purpose — the
server is the only thing that knows its own naming — so fix drift there in the
agent's `model:` setting.

For **`litellm`** gateways this drift now self-heals
([#4400](https://github.com/hivecommons/hive/issues/4400)): hive learns the key's
entitled model set (from a key-info probe, or from the first team-scope 403 itself)
and, when the configured id differs from **exactly one** entitled id only by
separator (`.`/`-`), case, or provider-prefix drift, forwards that exact entitled id
instead. The first request after a fresh start may still 403 (that 403 is what
teaches the entitled set); subsequent requests resolve. An id that matches nothing —
or matches more than one entitled id — is still sent verbatim, so correct the
agent's `model:` setting to an id from the allowed list in that case.

**Why one agent fails and another with "the same" model does not:** they are not the
same string. Compare the two agents' configured `model:` values directly rather than
the model each was *meant* to use — a single separator differs and only one of them
matches the gateway. (Note the dashboard's model dropdown matches tolerantly, so both
agents can *display* the same selection while their stored ids differ.)

Before [#4400](https://github.com/hivecommons/hive/issues/4400) hive read that line as
a login prompt: it badged the agent 🔑, and — because a valid token was on disk —
auto-restarted it straight back into the same 403, which looked like the agent
crash-looping. Hive no longer treats a 403 as a login signal; a 401 still is.

## An agent shows "model … rejected by the CLI"

```
● There's an issue with the selected model (claude-sonnet-5.5). It may not exist or you may not have access to it. Run /model to pick a different model.
```

That is Claude Code refusing the model id the agent was launched with. The agent's login is fine, which is why its AUTH badge still says logged in; the model id is the problem. Usually it is a typo, such as `claude-sonnet-5.5` where the id is `claude-sonnet-5-5`, or a model this account cannot use.

What hive does about it:

- The agent card shows **blocked: inference (model_rejected): model `<id>` rejected by the CLI: …**, and `/api/status` carries the same text in the agent's status evidence and `lastError`.
- Kicks back off instead of re-sending work into the same refusal. The first wait is 2 minutes and it doubles after each refusal, using the same backoff as other provider errors (`HIVE_PROVIDER_ERROR_BACKOFF_BASE` and `HIVE_PROVIDER_ERROR_BACKOFF_MAX` in [env-vars.md](env-vars.md)). Automatic restarts are held for the same window, because a restart relaunches with the same `--model` and cannot fix it.
- After **3 refusals of the same id in a row** (one per kicked turn), the agent is paused with trigger `model-rejected` and the reason `model <id> rejected by the CLI 3 times in a row; set a valid model for this agent (the change resumes it)`.

To fix it, set a valid model for the agent (the model picker on its dashboard card or its settings dialog, `PUT /api/config/agent/{name}/models`, or `hivectl agent model-set`). Changing the model or the backend resumes an agent with the `model-rejected` pause and restarts it on the new model, so you do not need to resume it as well; the audit log records the resume with trigger `model-change`. A change does not lift any other pause: an agent you paused yourself stays paused. Picking a different model also clears the backoff at once. If you resume without changing the model, the agent gets three fresh tries and is paused again if the CLI still refuses it, and the same happens if the new model is refused too.

Before this, nothing classified the refusal. Each relaunch cleared the agent's last error, the card showed a healthy, logged-in agent, and the agent kept cycling between kicks and restarts (502 restarts in 24 hours on one hive).

## Claude agents sit at `Please run /login` although the credential file looks valid (login revoked)

Symptom: every Claude agent shows `Please run /login`, the shared
`.credentials.json` still holds an access token and a refresh token with future
expiries, and the hive log shows the pane poller restarting agents into the same
prompt a few times before `giving up on token-triggered restart`. Before the fix
for [#18732](https://github.com/hivecommons/hive/issues/18732) the login detector
also logged `login pattern matched but the backend credential is valid — leaving
it to the token-restart heal` on every cycle and did nothing else, so the fleet
stayed down until someone looked.

Cause: the Claude OAuth grant was revoked (or otherwise killed) at the provider.
Revocation does not touch the file, so every on-disk check ("is there an access
token, is it unexpired, is there a refresh grant") keeps answering yes while the
provider refuses every token in it. A restart re-reads the same dead file.

What the hive does now: "valid" means the provider accepts the token. When a
Claude agent sits at a login prompt and its credential file passes the on-disk
check, the hive sends the live access token to the provider's read-only usage
endpoint (the same call the headroom probe makes, one call per two minutes per
credential file, shared by every agent on that file) before choosing a heal.

- HTTP 200: the existing bounded token-triggered restart runs as before.
- HTTP 401: the agent is marked `revoked`. Log line:
  `Claude login revoked: the provider rejected the stored credential — no restart
  will be attempted; sign in again from the dashboard`, once per agent. The
  dashboard shows a red "Claude login revoked: sign in again" banner naming the
  agents, the hub's health verdict and remediation say the same, the login
  detector pages the operator once (`login revoked detected`), the agent card's
  error says so, and the agent is left running at its prompt. No restart fires
  and the 3-per-24h restart budget is not spent.
- Anything else (an aged-out access token the CLI would refresh on start, 403,
  429, 5xx, network error) is inconclusive and leaves the previous behaviour.

Fix: sign in to Claude again from the dashboard. The sign-in lifts the `revoked`
mark, clears the banner, and restarts every agent still at the login prompt once
within the next 15 minutes, even when its 24h restart window is already
exhausted. The operator's login is a new signal, not another retry. Nothing else
is needed; if an agent is still at the prompt a minute after the sign-in, read
its terminal (`tmux attach -t hive-<agent>`).

Token contents are never logged; the detail recorded is the HTTP status only.

## One Copilot agent stays at the login prompt after a dashboard login

Symptom: the dashboard's Copilot device-flow login succeeds and every other
Copilot agent keeps working, but one agent stays at the Copilot CLI login
prompt. Before the fix for
[#18443](https://github.com/hivecommons/hive/issues/18443) the hive restarted
it a few times and then gave up (`giving up on token-triggered restart`).

Cause: each per-agent `~/.copilot/config.json` is a symlink to the shared
`/data/home/.copilot/config.json`, which is where the dashboard login and the
token sync write. The Copilot CLI saves its config by writing a temp file and
renaming it over `config.json`. That replaces the symlink with a private
regular file, and from then on the agent never sees a new login. An agent whose
private copy holds no login sits at the prompt. Agents whose private copy still
holds an older token keep working until that token expires. A leftover
`config.json.tmp.*` in the shared `.copilot` folder is the trace of such a save.

Automatic repair: at every agent launch and restart, the hive checks the
agent's `~/.copilot/config.json`. When it is a regular file instead of the link,
the hive moves it aside to `config.json.bak-<UTC timestamp>` (keeping only the
newest backup) and links it back to the shared file. The log line is
`copilot config bridge: a private config.json had replaced the shared-login symlink; re-linked`.
The credential check behind the token-triggered restart now looks at the file
the agent actually reads: a private copy that holds no login, or that differs
from the shared file, does not count as logged in. When the pane poller sees a
Copilot agent stuck at the login prompt with such a copy, it relinks it first,
so the one restart that follows starts a CLI that reads the shared login. File
contents are never logged.

The repair leaves the private copy in place when it holds a login and the
shared file holds none (it may be the only login the hive has); the log says
`copilot config bridge: repair not applied`. Sign in from the dashboard to fill
the shared file and the next launch relinks the agent.

Launch also removes leftover `config.json.tmp.*` files older than one hour from
the shared and per-agent `.copilot` folders; younger ones may belong to a save
in progress. Set `HIVE_COPILOT_CONFIG_TMP_MAX_AGE` (a Go duration such as
`30m`) to change the threshold.

Manual workaround (hives without the fix, or to force it now): inside the hive
container, move the agent's private copy aside, then restart only that agent.

```bash
mv /data/home/agents/<agent>/.copilot/config.json \
   /data/home/agents/<agent>/.copilot/config.json.bak-manual
curl -X POST -H "Authorization: Bearer $HIVE_DASHBOARD_TOKEN" \
   http://localhost:3002/api/restart/<agent>
```

The restart recreates the link to the shared login. Do not open or copy the
config file's contents: it holds the Copilot token.

## Every Claude agent says "OAuth token revoked · Please run /login" at once

Symptom: on a per-UID hive, every Claude agent reports
`OAuth token revoked · Please run /login` within a minute or two of each
other, the hive restarts each a few times and then gives up
(`giving up on token-triggered restart`), and the credential watchdog logs
`reason=CredentialMissing` or `login expired`. The word is *revoked*, not
*expired*: a re-login is the only recovery for the credential on disk.

Cause: every Claude agent's `~/.claude/.credentials.json` is a symlink to the
shared `/data/home/.claude/.credentials.json`, so the fleet runs on one OAuth
grant. Claude Code refreshes its access token itself and Anthropic rotates the
refresh token on every use. Because all N agents hold the same access token
they reach its expiry together and refresh within seconds of each other: the
first refresh rotates the grant, the rest present the now-dead refresh token,
and the authorization server treats that reuse as a stolen token and revokes
the whole grant, the fresh one included
([#18731](https://github.com/hivecommons/hive/issues/18731)).

Prevention: the hive is the one refresher. On a timer (every minute, checked;
`HIVE_CLAUDE_SHARED_REFRESH_INTERVAL`) it redeems the shared grant itself when
the access token has a quarter of its lifetime left (about two hours of the
eight; `HIVE_CLAUDE_SHARED_REFRESH_LEAD` sets the lead directly, e.g. `3h`),
using the same refresh grant and public client id Claude Code sends, and
writes the result atomically to the shared file. The CLIs then always find a
token with hours of life left and never refresh it themselves. The log line
is `claude shared login: refreshed the shared Claude credential ahead of
expiry`, and the audit log records `claude_credential_refreshed` with
`outcome=success`. If a CLI still refreshes first, the per-agent credential
bridge promotes its copy exactly as before (`kept=agent`). File contents are
never logged. `HIVE_CLAUDE_SHARED_REFRESH=off` turns the central refresh off.

Kill switch: with `HIVE_CLAUDE_SHARED_REFRESH=off` the hive never calls the
token endpoint for the shared login. Each CLI then refreshes for itself, and
the only protection is the after-the-fact repair by the agents' credential
bridge and the session adopt-back, which cannot stop N CLIs from racing one
refresh token. Use it only if the hive's own refresh misbehaves; a pending
grant left by an earlier run is still adopted at boot with it off.

The new refresh token must not be lost. The provider kills the old refresh
token the moment it answers, so the hive saves the new grant to
`.credentials.pending` (mode 0600, fsynced, beside the shared file) before it
writes the shared file, holds it in memory, and retries the write with backoff
(5 s doubling to 5 min, with no overall limit) without calling the token
endpoint again. After a restart a pending grant newer than the shared file is
adopted at boot; an older one is deleted. If the write keeps failing the hive
logs `claude shared login: the hive redeemed the shared Claude grant but could
NOT save the new one`, records `claude_credential_refreshed` with
`reason=new grant could not be saved`, and raises the dashboard banner
"The hive refreshed the shared Claude login but cannot write the new one",
which names the time the login the agents read expires. Fix the disk space or
ownership of `/data/home/.claude`, or sign in from the dashboard, before then.
This closes the window while the process lives; across a crash it narrows it to
the milliseconds between the provider's answer and the pending file's fsync,
or to the case where both files fail and the process dies before either
recovers. A refused grant is also not final while a newer one exists: before
marking the login rejected the hive publishes any newer credential from an
agent or session home and compares the shared file again.

Everything that writes the shared login (this refresher, the agents' bridge
promote-on-race, the session adopt-back) goes through one function under one
lock, which writes only a usable credential that expires strictly later than
the current one. Only the typed token block is ever written; any other content
in the file is dropped, as the dashboard sign-in does, on purpose.

Live check (a real CLI is needed; the unit tests cannot cover it). The hive
assumes a running Claude CLI re-reads the rewritten file through its
credential symlink instead of refreshing with a refresh token it cached; if
it does not, its later refresh presents a dead token and trips the provider's
reuse detection. The hive does not restart agents on a refresh. To confirm, on
a hive with at least two Claude agents:

1. Note each agent's pane and set `HIVE_CLAUDE_SHARED_REFRESH_LEAD` to a value
   just under the current remaining lifetime so the next minute's pass refreshes
   (or wait for the natural pass).
2. Watch for `claude shared login: refreshed the shared Claude credential`
   and the `claude_credential_refreshed` audit entry with `outcome=success`.
3. Leave the agents running past the OLD access token's expiry and send each a
   task. They must keep working with no `OAuth token revoked`, no login prompt,
   and no `claude credential bridge ... re-bridged` entry with `kept=agent`
   (that entry means a CLI refreshed on its own).
4. If any agent shows the prompt, or a `kept=agent` entry appears, a running
   CLI is not picking the file up: set `HIVE_CLAUDE_SHARED_REFRESH=off` and report it.

If the shared grant is already dead, the hive's own refresh is rejected too:
the log says
`claude shared login: the authorization server rejected the shared refresh grant`
and the audit log records `claude_credential_refreshed` with `outcome=failed`
and `reason=refresh grant rejected`. Nothing on disk can mint a token any more;
sign in once from the dashboard. The sign-in writes a new shared credential,
relinks any agent whose link a private refresh had replaced, and the refresher
takes over from there. A transient failure (network, 5xx) is retried after five
minutes and recorded with `reason=transient`; it needs no action unless it
persists.

Operator-token hives (`HIVE_CLAUDE_OAUTH_TOKEN`) are not affected: their
agents do not use the shared file and nothing is refreshed.

## Every Copilot agent says "You are not licensed to use Copilot"

```
 ✗ You are not licensed to use Copilot. (Request ID: CF24:249477:13194BA:1505534:6AA2A42E)
```

The wording points at your GitHub seat, but the whole fleet failing **at once**,
against an entitlement nobody changed, usually means the hive is presenting a
Copilot token the account no longer owns — not that your licence lapsed
([#6500](https://github.com/hivecommons/hive/issues/6500)). Check the seat first
at <https://github.com/settings/copilot>; if it is active, this is the hive's
problem, and the recovery is:

1. Open any agent's Terminal and run **`/login`** with a currently-licensed
   identity. This writes the new token into the Copilot CLI's shared
   `config.json`.
2. Wait about 30 seconds for the session reconciler's next tick.

Within that tick the hive **promotes** the token you just logged in with to its
durable store and then moves the fleet onto it: agents whose `backend_auth`
reads `unlicensed`, `token-expired`, or `forbidden` (see
[fleet-health.md](fleet-health.md#agent-backend-auth-health-canary-6558)) are
relaunched onto the new credential, and healthy agents get it pushed into their
session environment for their next relaunch. You should not have to restart
agents by hand.

**Start by reading which credential was refused.** The model dropdown's
`(Copilot seat not licensed)` suffix is GitHub's verdict on whichever
credential the hive actually presented, which is not necessarily the login you
just did ([#7302](https://github.com/hivecommons/hive/issues/7302)). Hover the
dropdown (or read the `copilot model discovery rejected by upstream` log line's
`credential` field): it names the source — `the dashboard Copilot login`, `the
COPILOT_GITHUB_TOKEN environment variable`, `an in-agent /login promoted from
the shared Copilot CLI config`, or `the Copilot CLI's own stored login` — and,
when GitHub answers `/user`, the account (`GitHub account @name`). If that is
not the account you expected, the hive is running on a different credential
and a dashboard re-login with the right one is the fix; if it *is* your
account, GitHub is refusing that account for the Copilot CLI/API integration —
an org-managed seat can be licensed for the IDE while org policy blocks the
CLI — so check the seat and your org's Copilot policy rather than the hive.

Two log lines tell you which way it went:

| line | meaning |
| --- | --- |
| `promoted in-agent login token to the durable store` | your `/login` won; the relaunch onto it follows immediately |
| `replaced stale CLI identity with authoritative token` | the hive overrode your `/login` with a token it considers authoritative — that token is the one being refused |

If you see the second line, the offending credential is the hive's own
configured one: re-run the dashboard's Copilot login (or fix
`COPILOT_GITHUB_TOKEN` in the deployment) rather than logging in inside an
agent, because a dashboard login is authoritative and an in-agent one is not.

Relaunching is deliberately limited to panes that have actually been refused, so
a token rotation never destroys an agent's in-flight work.

## The terminal looks frozen — no new output, and reopening it doesn't help

You are almost certainly **scrolled back**, not looking at a halted agent.

The browser terminal is a live `tmux` attach, and the mouse wheel scrolls by entering tmux's copy-mode. **While a pane is in copy-mode it stops following live output.** Copy-mode is state held by the tmux server, not the browser, so closing the tab and reopening it re-attaches to the same scrolled-back pane and still shows nothing new — which is what makes it look like the agent died.

Look at the right-hand end of the status bar:

```
[SCROLLBACK 812/4837 lines back - not following live output - press q to resume]   now 14:22:07
[live]                                                                             now 14:22:07
```

Press **`q`** (or `Esc`) to leave copy-mode and resume following output.

**The timestamp there is a clock, not a content timestamp.** It is the time *now*, which is why it never lines up with any particular line of scrollback. The `812/4837 lines back` counter is your scroll position: how many lines back from live you are, out of the total retained history.

**If you still see an unlabelled black-on-yellow box in the top-right of the pane** (e.g. `12:41 [812/4837]`), your hub predates the fix that hides it. That box is tmux's built-in copy-mode marker: the `[812/4837]` is the same scroll position, and the time next to it is the moment the **top visible line** was written — a reference point nothing on screen points at, which is why it never seems to correspond to the top or the bottom consistently. Current hubs hide that marker and carry the position, labelled, in the status bar instead.

If the status bar shows `[live]` and output really has stopped, the agent is idle between kicks — check its next scheduled kick on the dashboard before assuming a fault.

## Copying text out of the browser terminal

The browser terminal is a live `tmux` attach rendered by ttyd/xterm.js, which means **two** things own the mouse and neither is your browser:

1. **tmux mouse mode owns an ordinary drag** (it is what makes the scroll wheel page back through history). Hold **⇧ Shift** (on macOS, **⌥ Option**) while dragging to bypass it and make a normal terminal selection.
2. **xterm.js keeps that selection in its own model, not in the page**, so until [#9941](https://github.com/hivecommons/hive/issues/9941) the browser's Copy command had nothing of the pane to copy — ⌘C appeared to work and pasted whatever the clipboard already held, most visibly in Firefox.

With the selection made, **⌘C** (macOS) or **Ctrl+Shift+C** (Linux/Windows) copies it; the terminal page now answers that gesture itself, as it does the browser's Edit ▸ Copy. A plain **Ctrl+C** is deliberately left alone — it is still SIGINT for the agent's pane. Pasting in is the browser's own: **⌘V** or **Ctrl+Shift+V**.

**An ordinary drag inside an agent CLI selects in the CLI, not the terminal.** Agent CLIs turn mouse reporting on, so tmux hands a plain drag to the application, which copies its selection with an OSC 52 escape (and may toast a tmux paste hint). The browser terminal now forwards that copy to your clipboard ([#9941](https://github.com/hivecommons/hive/issues/9941)); if your browser refused the write, press ⌘C or Ctrl+Shift+C once on the terminal and the CLI's last copy is put on the clipboard from inside that keystroke.

**In an Inception (spek) session a plain drag copies nothing.** Sessions keep tmux's `set-clipboard off`, so a session can never write to a viewer's clipboard, and the CLI's OSC 52 copy is dropped ([#23444](https://github.com/hivecommons/hive/issues/23444)). Select with Shift-drag (Option-drag on macOS) and press Ctrl+Shift+C or ⌘C, as the hint under the terminal says, or press **View as text** next to that hint: it opens the session's last 5000 lines of scrollback as plain text you can select or copy whole, which also reaches content that spans many screens.

**For a login URL, prefer the dashboard's 🔑 *Copy login URL* button** on the agent card. It captures the pane server-side and rejoins wrapped lines, so the OAuth URL arrives whole; a Shift-drag selection of a wrapped URL copies the wrap's newlines with it and the link silently fails at the identity provider.

## The dashboard says the next kick is later, but the agent is visibly working now

The agent-card **last kick** / **next kick** fields describe when work is *started*, not how long it runs. A kick sends one prompt into the agent's CLI; the resulting work pass then runs as long as it needs — often hours for a deep quality or scan pass. So an agent visibly busy at 01:47 with `last kick 8:12 PM` and `next kick 2:12 AM` is not off schedule: it is still working through the pass that began at 20:12. (These fields were labelled "last run" / "next run" before [#4399](https://github.com/hivecommons/hive/issues/4399), which invited exactly this misreading.)

Every kick path — scheduled cadence, manual restart, crash-resume, CEL event triggers — records itself in `last kick` and the 🕘 *past kicks* archive, so a timestamp that has *not* moved is positive evidence that no new kick happened.

## The card says "working" but the pane is sitting at a prompt

A kick is recorded when the prompt is *delivered*, not when the agent produces anything, and a running process is not evidence of work. Once the agent's CLI is back at its idle prompt after a kick, the hive classifies how that turn **ended** ([#7421](https://github.com/hivecommons/hive/issues/7421)) and the card stops saying `working`:

| Card | What happened | What the hive does |
|---|---|---|
| **asked for direction** | The agent ended its turn asking the operator what to do (`What should I focus on?`, `Awaiting your kick or specific task assignment.`). The kick already told it; this is a defect. | Re-kicks the agent ~5 minutes later instead of waiting out the cadence — once per hour, so a model that answers every kick with a question cannot turn the cadence into a loop. |
| **blocked** — `policy stand-down: …` | The agent stood down on a policy condition (`STAND DOWN.`). A legitimate refusal. | Recorded as blocked with the stand-down line as the reason; the cadence is unchanged — fix the condition it names. The reviewer lane (`role: reviewer`, the L5/L6 `adjudicator`) is the exception: when it is dormant or has nothing to adjudicate its scheduled kick is skipped rather than sent. The lane has two halves — the escalated queue and the items that ask a person ([#28818](https://github.com/hivecommons/hive/issues/28818)) — and it sits idle, not blocked, only when both are empty, so an adjudicator kicked with nothing escalated is answering the half that asks a person ([#11046](https://github.com/hivecommons/hive/issues/11046)). |
| **no-op** | The agent reported `no issue opened, no PR opened, no bead created` without standing down. | Recorded as a no-op. |

The verdict is also stamped on the kick history (`outcome` / `outcomeReason` on each entry), so the 🕘 *past kicks* list distinguishes a kick that produced work from one that did not. A turn with none of these signatures is recorded as `ended` — which means only that no no-op was recognised, not that work was done. The hive can prove from a pane that nothing happened; it cannot prove that something did.

## An agent runs, but not the way I expect — why did it do that?

Agents are told to act, not narrate: every policy carries an "Output Rules —
Terse Mode" block, and on inference backends the agent manager appends an
explicit `EXECUTE, DO NOT NARRATE` instruction to each kick. That rule earns
its keep — weak models otherwise answer a kick with a plan for someone else to
run — but it means the log shows *what* an agent did and never *why*, which is
the one thing you need when the behaviour is wrong rather than absent.

**Turn on explain mode for that one agent.** It asks the agent to record the
reason for each tool call without relaxing the rule for anything else:

```yaml
agents:
  scanner:
    backend: claude
    explain_mode: brief     # off | brief | full
```

`brief` adds one `EXPLAIN:` line before each tool call. `full` adds a closing
block covering the goal as understood, the approach chosen, and the
alternatives rejected. To turn it on for every agent at once, set the hive-wide
default in Settings → Governor → General (`governor.explain_mode` in
`hive.yaml`); `HIVE_EXPLAIN_MODE` on the deployment is the fallback when that is
unset. Either applies only to agents that leave the field unset.

The explanation lands in the agent's ordinary log behind an `EXPLAIN:` prefix,
so it is a read-time choice rather than a second stream:

```sh
# Just the reasoning
curl -s "$HIVE/api/agents/<name>/log?explain=only"

# The log as it would read with explanation off
curl -s "$HIVE/api/agents/<name>/log?explain=hide"
```

`grep EXPLAIN:` works the same way on a log you have already downloaded.

Two things worth knowing before you reach for it:

- **It costs tokens on every kick**, which is why it is per-agent and off by
  default. Turn it on for the agent you are debugging, not for the fleet.
- **The agent still has to act.** A response containing only explanation is a
  failure, and the prose-only watchdog still fires — explain mode does not
  license narrating instead of working.

Full reference, including the tri-state inheritance rules:
[agent-configuration.md](agent-configuration.md#explain-mode-debugging-agent-behaviour).

## Switching an agent's model

Model selection is a per-agent config field (`agent.<name>.model`), applied at **launch time** as the CLI's `--model` flag (`src/crux/agent/manager.go`). There is no live in-session `/model` slash command sent over tmux; changing the model means changing the config and relaunching the agent. Do this through the supported paths, which handle the restart for you:

```bash
# CLI
hivectl agent model-set <agent> <model>
```

Or from the dashboard (which calls `POST /api/model/{agent}/{model}`). Both persist the new value, mark it operator-owned, and restart the agent session so the new `--model` takes effect (`handleModelSet` in `src/pkg/dashboard/api.go`).

Two gotchas:

- **Slug spelling is backend-specific.** The Claude CLI expects hyphens (`claude-opus-4-8`); Copilot uses dots (`claude-opus-4.8`). A mis-normalized slug is rejected by that backend. The dashboard offers candidate ids from live `/v1/models` discovery, with a static fallback list in `src/pkg/dashboard/cli_models.go`. On the `claude` backend a dotted `claude-…` id is refused when you save it (`400`, with the dashed spelling suggested); see [Model ids are checked when you save them](agent-configuration.md#model-ids-are-checked-when-you-save-them).
- **A change that is not operator-owned reverts on restart.** If the model appears to "come back" to the pack default, it was set through a path that did not mark it operator-owned. The `hivectl` and dashboard routes above set operator ownership precisely to prevent that reconciliation.

## Dashboard auth and access problems

The dashboard config lives under `dashboard:`. `dashboard.auth_token` protects non-public dashboard/API paths; health/liveness, snapshot/style, contribute, leaderboard, user-auth negotiation, SSO, the login provider picker (`/login`, `/login/{provider}`), and GitHub App setup paths are intentionally public in `isPublicPath`. `dashboard.authorized_users` controls direct-route user login allowlists; `dashboard.hub_proxied` means trusted hub/nginx headers identify the caller.

If API calls fail, check whether the request is going through the gateway on port `3001` or directly to Hive on `3002`, then inspect the response and Hive logs. Dashboard handlers return concrete messages such as `X-Hive-Role header required`, `insufficient access`, `owner access required`, and `only the owner can back up this hive` for role/header failures.

## The dashboard's default skin is broken or unreadable

When the hive-wide default skin (`dashboard.skin`) renders badly or cannot be read, an owner can reset it from a terminal without editing config by hand:

```bash
hivectl skins rollback --yes
```

This clears `dashboard.skin`, so the default becomes the look derived from `dashboard.theme`; saved skin documents and the hive-wide, per-person and per-device selections under `dashboard.skins` are not changed. It needs an owner token and `--yes`. See [hivectl skins](hivectl.md#skins--validate-pack-inspect-and-preview-skin-documents).

## The API says `service starting up, please retry`

`{"error":"service starting up, please retry","ok":false}` is not an application
response — it is synthesized by the nginx gateway (`src/deploy/nginx.conf`,
`@api_error`) when it has **no upstream body to relay**. Since
[#6494](https://github.com/hivecommons/hive/issues/6494) that means exactly two
conditions, both gateway-origin:

- **502** — the upstream (the auth proxy on `:3001`, which fronts the Go API
  on `:3002`) is unreachable.
- **504** — the upstream accepted the connection but timed out.

Every other JSON error body — **including a 503** — comes from the running
application itself and should be read verbatim. The Go dashboard and Node proxy
return deliberate, actionable 503 bodies (for example `/api/terminal/handoff`:
`terminal handoff requires terminal signing key and hive id`), and the dashboard
toast renders them as-is. Before #6494 the gateway intercepted those too, so a
hive that had been up for a day could still claim to be "starting up"
([#6489](https://github.com/hivecommons/hive/issues/6489)); if you see that
symptom, update.

What to do when the synthesized message persists beyond startup: the upstream
really is unreachable, so run the paired probes in
[Health endpoints](#health-endpoints) below — `:3002` failing means the Go API
is down; `:3002` healthy but `:3001` failing means the auth proxy refused to
start.

One related status is also nginx-origin but never wears this body: **429** on
`/api/auth/token` and the `/api/gh-user-auth/` device-flow paths is the
gateway's `limit_req` rate limiter, not a service failure — back off and
retry after the window.

## The dashboard shows `issue request stuck` or `effect ledger op stuck`

These are self-report classes (see [fleet-report.md](fleet-report.md)) for
work the hive is silently not doing: a relay request file that keeps failing,
or a journaled external effect the mutation boundary refuses to retry because
its last attempt ended `Unknown`. Both appear on the Fleet report card and,
when self-reporting is enabled, as a `[selfreport]` issue.

- **`issue_request_stuck`** — the key is the request file name under the
  issue-requests queue
  (`kubectl -n hive exec deploy/hive -- ls /var/run/hive-metrics/issue-requests/`).
  Read the sibling `.result.json` for the last error. A placeholder or
  malformed request (`repo: "owner/repo"`, title `t`) will never succeed: move
  it aside (`mv x.json x.failed`) and the condition clears on the next scan.
  A request refused by the write-back gate (`writeback: unsolicited write
  suppressed: ...` in its `.result.json`) is quarantined as `.failed` on the
  first attempt and never raises this report: change the gate policy (for
  example `writeback.unsolicited.backfill`) and re-submit instead of waiting
  for a retry. A request for an operator-paused repo stays queued on backoff
  until the pause lifts, without raising this report (#19400).
- **`effect_ledger_op_stuck`** — the key is the op's logical ID in the
  mutation journal (`/data/convergence/mutation/journal.json` in the pod). Check whether the effect
  exists on GitHub; the owning call site reconciles it on its next pass, or
  the op resolves once the request behind it is removed. A watcher retrying
  a doomed request keeps the op pinned, so fix the request first. An
  `issue_create`, `issue_comment`, `label_mutation`, `review_submit` or
  `branch_update` op still refused after 1h is expired to NotApplied by the
  boundary itself and the report clears.
- **`unclassified_error_repeated`** — any WARN/ERROR line repeated five times
  in ten minutes. The report's message is the normalised line; grep the log
  for it (`kubectl -n hive logs deploy/hive | grep -F "<message>"`) to find
  the component.

## Health endpoints

Use the same endpoints as the probes:

```bash
curl -fsS http://127.0.0.1:3002/api/health   # the Go API
curl -fsS http://127.0.0.1:3001/api/health   # through the auth proxy — what the gateway reaches
curl -fsS http://127.0.0.1:3002/api/livez
```

Run both of the first two. They are the two halves of the container health probe, and they fail independently: a hive whose auth proxy refused to start answers the first and refuses the second ([#4476](https://github.com/hivecommons/hive/issues/4476)). Neither needs a credential — only mutating methods are authenticated.

`/api/livez` is deliberately process-focused: the Kubernetes manifest notes that stale hub heartbeat state belongs in deeper health reporting and should not crash-loop a healthy pod.

## The version badge says `⚠ auto-update failed` or `⟳ auto-update retrying`

These two badges next to the version SHA surface the spoke's own self-upgrade
bookkeeping ([#6765](https://github.com/hivecommons/hive/issues/6765)). A spoke
that is instructed to upgrade (by the hub, or via **Self Upgrade**) records the
attempt at `/data/upgrade-requested` on the PVC and restarts its pod; the marker
is removed on the boot that actually lands the new image. A marker that is still
present therefore always describes an upgrade that has **not** landed, and the
badge renders its state:

- **`⟳ auto-update retrying n/5`** — the pod restarted on the *same* image, so
  the previous attempt failed; the spoke is retrying with exponential backoff
  (2 minutes before retry #2, doubling per attempt, capped at 30 minutes).
- **`⚠ auto-update failed`** (red) — the retry budget of 5 attempts is
  exhausted for this (current → target) pair, the spoke has given up, and it
  has reported the failure to the hub. It will not retry until a **new** target
  is armed — a new target always gets a fresh budget, so a fix that arrives
  late (an RBAC Role applied after the fact, a registry blip) still converges
  on the next instructed upgrade.

While a marker exists, the `Queued for auto-upgrade` hint is suppressed — an
upgrade that is actively failing is not "queued", and before
[#6765](https://github.com/hivecommons/hive/issues/6765) those two states were
indistinguishable.

Both badge tooltips carry the target SHA, the attempt count, the first-requested
time, and the last error. The same data is available without the dashboard:

```bash
# Through the API — the upgradeMarker field of /api/version
curl -fsS http://127.0.0.1:3002/api/version | jq .upgradeMarker

# The consolidated auto-update status (#6962/#6963) — state, whether it is
# healthy, the configured schedule, how far behind, and any failure reason.
# state is one of disabled/up_to_date/behind/retrying/failed/unknown, and
# healthy is false for anything other than up_to_date/disabled, so a stuck or
# unknown update is never mistaken for a healthy one.
curl -fsS http://127.0.0.1:3002/api/version | jq .autoUpdate

# Or read the marker itself off the PVC
kubectl -n hive exec deploy/hive -- cat /data/upgrade-requested
```

The two dominant causes, in order:

1. **The spoke cannot patch its own Deployment.** Self-upgrade works by the
   spoke get/patching the `hive` Deployment in its own namespace, which needs
   the `hive-self-upgrade` Role and RoleBinding on the spoke's ServiceAccount.
   The retry log (`self-upgrade retrying after a failed attempt`) and the
   terminal error (`self-upgrade FAILED: giving up after repeated attempts`)
   both carry the last error and this hint. The manifests are in
   [manual-provisioning.md](manual-provisioning.md) (RBAC section).
2. **The Deployment tracks a tag that can never deliver the target SHA** — for
   example a pinned digest or a stale floating tag, so patching the Deployment
   rolls the pod onto the same image every time. Check what the Deployment's
   image field tracks against the armed target, and see
   [release-channels.md](release-channels.md) for how targets are resolved
   through the tracked tag.

A failed self-upgrade also exits the process with code **17**
(`selfUpgradeFailureExitCode`) rather than 0, so the failure is visible in the
container's termination state instead of looking like a clean shutdown.

### Upgrade stuck: cannot unmarshal string "dashboard" into json.Number

Every self-upgrade attempt fails, and the retry log or the `⚠ auto-update
failed` tooltip shows:

```text
patching deployment <namespace>/hive: decoding startup probe before upgrade: json: cannot unmarshal string "dashboard" into Go value of type json.Number
```

Builds that include [#18010](https://github.com/hivecommons/hive/pull/18010)
read the hive container's readiness and liveness probes before upgrading, so
they can add a missing startupProbe. Those builds expected a numeric
`httpGet.port`. A Deployment whose probes use the named container port
`dashboard` failed to decode, and the whole upgrade aborted. Builds with the fix
for [#18479](https://github.com/hivecommons/hive/issues/18479) accept named
ports, and they never let a probe decode problem block the image upgrade.

The bug is in the running binary, so an affected hive cannot upgrade itself to
the fixed build. Change the probe ports to the numeric dashboard port once
(replace `<namespace>` with the hive's namespace; `oc` takes the same
arguments as `kubectl`):

```bash
kubectl -n <namespace> patch deployment hive --type=strategic -p \
  '{"spec":{"template":{"spec":{"containers":[{"name":"hive","readinessProbe":{"httpGet":{"port":3002}},"livenessProbe":{"httpGet":{"port":3002}}}]}}}}'
```

The patch rolls the pod once. When it is Ready again, let the upgrade retry: the
next instructed upgrade (from the hub, or **Self Upgrade** on the dashboard)
decodes the numeric ports and lands. If the retry budget was already spent, the
next new target gets a fresh budget, as described above.

## Podman (Quadlet) deployments: failure modes Docker does not have

These are specific to running Hive as systemd units. Everything else in this guide applies unchanged; the install-side counterpart is the **Traps** section of [podman-standalone-quadlet.md](podman-standalone-quadlet.md).

Commands are shown rootless. For a rootful install drop `--user` from `systemctl`/`journalctl`, and read `%E/hive` as `/etc/hive` rather than `~/.config/hive`. The examples below use `$CONF` for that configuration directory:

```bash
CONF=~/.config/hive     # rootful: CONF=/etc/hive
```

### It will not start at all

Run the preflights before reading anything else — they diagnose most of the causes, and they are read-only:

```bash
export HIVE_DEPLOY_RUNTIME=podman   # WITHOUT this they exit 0 having checked nothing
bin/hive-podman-preflight.sh        # engine, root mode, cgroups
bin/hive-podman-preflight-ids.sh    # subordinate IDs, graphroot, networking
HIVE_SRC_DIR="$CONF" bin/hive-podman-preflight-host.sh   # SELinux labels, config, secrets, port 3001
```

Docker is the default runtime, so with `HIVE_DEPLOY_RUNTIME` unset all three print `Podman preflight: skipped` and return success — which reads exactly like a pass.

### `systemctl start` hangs, then fails five minutes later

The unit sits in `activating` for the whole `TimeoutStartSec` (300s for `hive.service`, 120s for the gateway) and then gives up. `Notify=healthy` is doing its job: it holds the unit until the healthcheck passes, so a healthcheck that will never pass costs the full budget in silence.

The measured cause ([#4367](https://github.com/hivecommons/hive/issues/4367)) is a **port mismatch between the config and the unit's `HealthCmd`**: the unit's first probe is `http://127.0.0.1:3002/api/health`, while `src/hive.yaml.example` ships `dashboard.port: 3001` for local source runs. Install the example unchanged and Hive serves on 3001, the probe never answers, and `--rm` deletes the container that held the evidence.

```bash
grep -A1 '^dashboard:' "$CONF/hive.yaml"    # must be 3002, or absent (3002 is the default)
journalctl --user -u hive.service -n 100 --no-pager
```

The other frequent cause is a missing `HIVE_DASHBOARD_TOKEN` in `%E/hive/hive.env`. The Node auth proxy refuses to start without one unless the hive is hub-hosted, and `Notify=healthy` turns that refusal into the same silent `activating` wait. The journal carries the `[SECURITY]` line:

```bash
journalctl -u hive.service | grep '\[SECURITY\]'
```

**This one used to look different, and older notes may still describe it that way.** Until [#4476](https://github.com/hivecommons/hive/issues/4476) the probe read the Go API alone, so `hive.service` went `active` with its container `healthy` while the proxy was dead; the only red arrived 120s later on `hive-gateway.service`, as an nginx `connect() failed (111: Connection refused)` naming neither the port nor the variable. The probe now covers both listeners, so the wait and the journal line are on the same unit.

### `systemctl is-failed` says `activating`, not `failed`

Do not key monitoring on `failed` for these units. Measured in [#4378](https://github.com/hivecommons/hive/issues/4378): `Restart=always` moves the unit from a `TimeoutStartSec` expiry straight to `activating/auto-restart` and into the next attempt, so `is-failed` reports `activating` at every point during a bad update and `ActiveState` never reaches `failed`. An alert keyed on `failed` does not fire.

What does move is `Result=timeout` during the auto-restart window, and `NRestarts` climbing — though not immediately, so a single sample that reads `NRestarts=0` has not shown the unit is healthy:

```bash
systemctl --user show hive.service -p ActiveState -p SubState -p Result -p NRestarts
```

For boot persistence specifically, `systemctl is-enabled` is not evidence either — it reports `generated` regardless. Use `bin/hive-podman-lifecycle-probe.sh check`; see [podman-quadlet-lifecycle.md](podman-quadlet-lifecycle.md).

### `systemctl cat hive.service` does not show my drop-in

Expected. Quadlet merges `hive.container.d/*.conf` into `hive.container` **before** generating the service, so `systemctl cat` prints the merged result and never names the drop-in file that produced it. To see what is actually in force, read the generated `ExecStart` and the drop-in directory separately:

```bash
systemctl --user cat hive.service | grep -m1 '^ExecStart='
ls -l ~/.config/containers/systemd/hive.container.d/
```

This matters most when an image pin is not taking effect — [podman-quadlet-update-rollback.md](podman-quadlet-update-rollback.md) covers the pin, and `bin/hive-podman-update.sh status` prints the pinned digest, the running container's digest, and the unit state together.

### SELinux denials on `/data` or the secrets directory

On an enforcing host a mislabelled bind mount fails in ways that do not name SELinux — and a private-category denial records **no AVC at all**. The bind mounts carry `:Z` and the named volume deliberately carries **no** relabel suffix; adding `:Z` to the volume is the trap.

Do not weaken SELinux to test the theory. The measured behaviour, including the restore, is in [podman-selinux-avc-evidence.md](podman-selinux-avc-evidence.md) and [podman-volume-persistence.md](podman-volume-persistence.md); `bin/hive-podman-preflight-host.sh` reports the labels and the secrets group-traverse check directly.

### `tar: can't open '/backup/…': Permission denied` restoring or migrating an archive

Rootless, and the archive was written by a root process — anything from Docker's daemon, or anything taken under `sudo`. The `:z` on the `/backup` mount is supposed to relabel it to `container_file_t`, but relabelling needs ownership or `CAP_FOWNER`, and a rootless user has neither over a root-owned file. Podman skips it without saying so and the container is denied. The file's mode is a red herring: it is usually `0644` and perfectly readable from your own shell.

`sudo chown "$(id -u):$(id -g)" <archive>` and re-run the identical command. Not `chmod 777`, which changes nothing here, and not `setenforce 0`. Full mechanism and the Docker → Podman procedure it belongs to: [backup-restore.md](backup-restore.md#docker--podman-migration).

### Auto-update rolled back, or is not updating

Auto-update is opt-in and off by default. If it rolled back, the published image is bad and **will be retried on the next timer firing** — the unit's own state stays green throughout. If it reports success but changes nothing, a digest pin is probably in force. Both are covered in [podman-auto-update.md](podman-auto-update.md).

## Clean reset

**Access: deployment administrator.** This is data deletion, not a routine
restart or login repair. Stop work and make a recoverable backup first;
hosted dashboard owners must ask their hub operator.

There is no `uninstall.sh`/`install.sh` on the containerized runtime. To start from a clean state, remove the process and its `/data` state, then bring it back:

```bash
# Docker Compose (deletes the named /data volume — see Backup & restore first)
docker compose -f src/docker-compose.yaml down -v
docker compose -f src/docker-compose.yaml up -d

# Kubernetes (deletes the PVC-backed state)
kubectl -n hive delete deploy/hive
kubectl -n hive delete pvc -l app.kubernetes.io/name=hive
# then re-apply the manifests

# Podman / Quadlet (rootless; drop --user for a rootful install)
systemctl --user stop hive-gateway.service hive.service
#  ⚠ DESTRUCTIVE — this line deletes all persisted Hive state. Everything
#    else here is reversible; this is not. Back up FIRST (see below).
podman volume rm hive-data
systemctl --user start hive-gateway.service
```

The Podman volume removal is the counterpart of `down -v`, and it is separated onto its own line for the same reason: stopping and starting the units is routine, and `podman volume rm hive-data` is not. `systemctl stop` alone does **not** delete the volume — the units can be stopped and started freely without losing state. To remove the units and every labelled resource as well, use [`bin/hive-podman-teardown.sh`](../../bin/hive-podman-teardown.sh), which selects by the `io.kubestellar.hive.*` ownership labels.

`/data` holds the dashboard config overlay, persisted tokens, logs, and other state; deleting it discards dashboard edits and cached credentials. Back up first if you need any of it — see [Backup & restore](backup-restore.md).

### "backup encryption key is not configured on this hive, so a backup would be unencrypted; refusing"

Expected, and deliberate: the archive carries this hive's GitHub App private keys, so hive refuses to build one without a key. Set one in **Governor Config → Security → Backup → Set key** (`openssl rand -hex 32`) and retry — no deployment or cluster access is needed. `HIVE_BACKUP_KEY` on the deployment still works as a fallback for self-hosted hives. Escrow the key: it is not inside the archive, so a backup without it cannot be restored.
