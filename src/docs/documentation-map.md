# Documentation map

Use this map when you already know the area you need and want the full Hive documentation catalog.

**New to Hive?** Use the [introduction](README.md#get-started) to choose hosting,
then [Getting started](getting-started.md) for your first session. This catalog
is a reference, not a reading order.

Descriptions below name the task; implementation keys and incident history
belong in the destination. **Operator**, **developer**, **design/proposal**,
and **historical** labels distinguish pages that are not installation steps.

Documentation for the current Hive line (branch `v6`, the default branch and the line that owns `stable` since the [#23260](https://github.com/hivecommons/hive/pull/23260) re-cut; the code and docs live under the `src/` directory). The `v2` branch was retired in August 2026 — operators upgrading a v2 deployment should start with the [v2 → v4 migration guide](migration-v2-v4.md), v4 operators should use the [v4 → v5 migration guide](migration-v4-v5.md), and v5 operators the [v5 → v6 migration guide](migration-v5-v6.md).

## Operations

### First installation

- [Hosted Hive Hub onboarding](hosted-hub.md) — signing in at `https://hive.hivecommons.dev`, requesting a hosted hive, installing the GitHub App, configuring model gateways and Copilot login, reading `/fleet`, fixing common setup problems, and graduating to a self-hosted hive.
- [Ask AI help](ask-ai-help.md) — the optional Ask panel on the hub and hive dashboards: what leaves, consent, hub relay and direct modes, configuration keys and the docs-link fallback (#19177).
- [Hub Fleet activity page](hub-fleet-activity.md) — the read-only `/activity` board of open issues and PRs across the hives you can see: per-viewer scoping, hive chips, group-by-hive freshness headers, always-visible truncation and stale-source disclosures, 15-second ETag polling, and display mode (`?kiosk=1`, `?display=1`, `am.*` views and `hub-activity` playlists).
- [Docker Compose quick start](quickstart-docker-compose.md) — default standalone installation, prerequisites, and verification.
- [Podman quick start](quickstart-podman.md) — standalone Quadlet/systemd installation, with rootless/rootful prerequisites.
- [Kubernetes deployment](kubernetes-deployment.md) — standalone cluster installation, storage, authentication, and dashboard access. Related: [health checks](health-checks.md).
- [Opening a hive that is down or upgrading](hosted-hive-upgrade-gate.md) - the hub's waiting page on `/open` and the nginx-ingress error fallback for hosted hives, with the cluster apply steps.
- [Manual provisioning](manual-provisioning.md) — **Operator:** choose standalone Kubernetes, hub-reachable provisioning, or heartbeat-only provisioning.
- [Try Hive on kind](try-hive-on-kind.md) - run a single-replica Hive on a local kind cluster with the `src/deploy/kustomize/overlays/kind/` overlay.
- [Register a self-hosted hive on a hub](register-self-hosted-hive.md) - optionally list a hive you run yourself on a hub such as hive.hivecommons.dev; the hub keeps directory metadata only.

### Configuration and day-to-day control

- [Self-hosted hub deployment](hub-deployment.md) — `HIVE_MODE=hub`, hub storage, heartbeat secrets, and SaaS spoke registration.
- [`CAP_NET_ADMIN` and self-hosted spokes](net-admin-requirement.md) — **Operator:** diagnose fail-closed startup, grant required network capabilities, or understand the explicit advisory-only opt-out.
- [Editing `hive.yaml`](editing-hive-yaml.md) — find the persisted config, choose Settings or YAML, and verify a reload or restart.
- [Config layering](config-layering.md) — how ConfigMap seed, PVC dashboard overlay, and runtime config interact.
- [Operator reference](operator-reference.md) — top-level config blocks, hive flags/env, GitHub token scopes, and image provenance.
- [Running a hive at ACMM Level 6](running-at-level-6.md) — preparation, GitHub/coverage/knowledge/Hive/ClankeR settings, weekly routine, and incident recovery.
- [Maintainer commands](maintainer-commands.md) — slash-command reference for `/hive approve`, `/hive decision`, `/hive done`, `/hive help`, `/fixed`, `/reopen`, and label/assignment helpers.
- [Inbound issue intake](issue-intake.md) - file a GitHub issue by typing an idea into a bound chat channel: operator-only allowlist, channel-to-repo or channel-to-project bindings, title/body shape, provenance and idempotency, with Discord as the first transport (#25186).
- [Token mint](token-mint.md) — the opt-in `mint:` block (`pkg/mint`): what a minted token grants, key lifecycle, and the trust boundary an operator must get right before enabling it. Companion to [ADR-0007](adr/0007-token-mint.md).
- [Changelog](../../CHANGELOG.md) — recent user-visible changes and release notes.
- [Work-source terminology](work-source-terminology.md) — glossary and audit notes for keeping user-facing copy neutral across GitHub, GitLab, Gitea, Linear, Jira, and future work sources.

### Releases and release-maintainer policy

- [Release channels](release-channels.md) — `stable`/`candidate`/`edge` moving image tags, per-line channel ownership (`v6` → `candidate`, `v7` → `edge`, the promotion workflow → `stable` and `latest`, `v5` → `v5-latest` only, `v4` → none), switching a hive to a channel, the version pill, and the timeline for when a hive follows `stable` after the tag moves.
- [Digest-verifiable rollback](release-rollback.md) — **Operator:** pin the core images (and `hive-mx`) to prior builds, stop conflicting automation, and verify running digests.
- [Outcome benchmarks](benchmarks/README.md) — compare change quality, review, timing, and cost from stored evidence; includes monthly reports and generated README cards.
- [Quality report and README badges](quality-report.md) — how the generated report behind the README badges is built, where each badge value comes from, how often it refreshes, and when it reads `unknown` or `stale`.
- [The hive-coverage contract](coverage-contract.md) — how a managed repository publishes `hive-coverage.json` (fields, basis, validation) and reuses the `coverage-report.yml` workflow, so the quality report can read coverage without parsing each repository's CI logs; the per-repo coverage collector reads the contract first, ahead of its codecov and CI log fallbacks.
- [v5 GA readiness bar](v5-ga.md) — measurable release-train, migration, safety, and governance criteria that must be evidenced before v5 can be promoted beyond the active-development `edge` channel.
- [v5 GA candidate week sequencing](v5-candidate-week.md) — dependency-ordered plan for the remaining human-gated GA-bar steps: candidate-SHA designation, candidate-pinned measurements, the two bound exercises, and the v4 freeze evaluation.
- [v6 readiness bar](v6-readiness.md) - the `v6` line's readiness record: which live exercises passed with evidence, which the operator waived at the 2026-11-14 epic close, and the bar any new v6 surface must meet.
- [v6 readiness live-exercise runbook](v6-readiness-runbook.md) - **Maintainer:** the procedure for re-running live exercises and for the waived / OIDC catch-up round-trips tracked in #28064.
- [Forge operation readiness bar](forge-readiness.md) - the per-forge conformance and live-exercise checklist that separates "adapters available" from "complete hive operation", and the proving-exercise-or-adapter-only decision it feeds ([#26029](https://github.com/hivecommons/hive/issues/26029)).
- [Stable soak and promotion policy (v6 line)](stable-soak-policy.md) — **Release maintainer:** normal promotion gates, emergency checklist, closure evidence, and per-image rollback ledger.
- [HiveCommons migration tracker](hivecommons-migration.md) — phased org/package migration status, operator promises, and sequenced closeout checklist.
- [v4 → v5 forward-port sync policy](v5-sync-policy.md) — proposed cadence, ownership, merge-commit top-up procedure, and the PR/review contract for keeping `v5` topped up with `v4`; protects the v5 GA bar from unbounded drift.
- [v4 feature-freeze execution runbook](v4-freeze-runbook.md) — **Release maintainer / migration record:** declare the freeze, redirect work, and carry eligible fixes forward.
- [v5 migration — operator announcement](v5-migration-announcement.md) — **draft, do not publish** until #7721 Phase 0 completes: the migration-week announcement text (channel table before/after, per-selection operator actions, security-fix policy while `stable` lags, rollback, key dates) and the marshal's publication checklist.
- [dibs domain cutover](dibs-domain-cutover.md) — staged operator sequence for moving dibs to `dibs.hivecommons.dev`, including DNS, Let's Encrypt quota hold, Certificate/Ingress manifests, redirect verification, and rollback.
- [Serving spokes from the fleet wildcard certificate](spoke-wildcard-tls.md) — how to point a cluster's provisioned spokes at the wildcard instead of one certificate per hive, the two cluster prerequisites that must hold first, and which hosts a wildcard cannot cover.
- [Tagged releases](releases.md) — **Release maintainer:** trigger/version rules, manual recovery, channel relationship, and release SBOM artifacts.
- [Release-feed watcher](release-feeds.md) — **Off until an agent lists a source:** kicks an agent when a tracked GitHub release/tag, PyPI package or index publishes a new version, with `${NEW_RELEASES}` in the prompt.
- [Release sentinel](release-sentinel.md) — **Opt-in; off by default:** bounded repair for failing release CI, human escalation, and separately opted-in retagging.
- [Dashboard-triggered standalone upgrades](dashboard-standalone-upgrades.md) — the dashboard upgrade button for standalone (Compose/Podman-Quadlet) hives: the `HIVE_DEPLOYMENT_RUNTIME`/`HIVE_DEPLOYMENT_PODMAN_MODE` runtime contract, the closed host-side helper (`hive-dashboard-upgrade-helper.sh`), and why an unproven runtime deliberately hides the button.
### Dashboards and integration reference

- [Work source providers](integrations/work-source-providers.md) — **Developer:** implement an adapter. To configure an existing tracker, use [Work sources](work-sources.md).
- [Forges: GitLab, Gitea and Forgejo](integrations/forges.md) — `project.forge`, the `gitlab:`/`gitea:` keys, which `pkg/forge` operations each adapter supports, which governor writes already use them, and how the dashboard shows the forge.
- [Forgejo](integrations/forgejo.md): what Hive does with a Forgejo repository on v5 today (partial, in progress), the `forgejo:` config keys, and the open work in [#19494](https://github.com/hivecommons/hive/issues/19494).
- [OpenBao Transit as the spoke keystore](integrations/openbao.md) — **Opt-in:** `HIVE_KEYSTORE_PROVIDER=openbao` seals the spoke's secrets at rest through an OpenBao transit engine; the `HIVE_OPENBAO_*` variables, token and Kubernetes auth, rotation, the refuse-to-boot failure mode and a dev-mode walkthrough.
- [Hive Labels and Control Signals](labels-and-control-signals.md) — authoritative operator reference for labels, holds, approvals, contributor skip labels, planning labels, and dashboard bands. The old [Hive issue labels](issue-labels.md) page redirects here.
- [Central stage engine implementation plan](stage-engine-plan.md) — the ADR-0025 rollout plan for `pkg/stageengine`: the PR sequence, shadow→enforce gates, and the facts/deriver/writer seams the issue and PR sweeps share.
- [RFC: a consistent, predictable issue-to-merge stage ladder](../../docs/rfc-25721-consistent-issue-to-merge-ladder.md) — proposed contract over the 20 current `stage/*` labels (plus 2 retired spellings): the owner of each stage, the one event that moves it, the authority rules for the duplicate-meaning labels, and the invariants a test must pin (RFC [#25721](https://github.com/hivecommons/hive/issues/25721)).
- [GitHub webhooks: cadence, patch and reconcile](webhooks.md) — configure event-driven updates, understand snapshot accuracy, and diagnose fallback to polling.
- [Agent-first GUI](agent-first-gui.md) — the RFC phase-1 `/ask` canvas: typed and spoken ask, composable result cards, the guardrails phase 1 keeps, and the RFC questions left open (#23416).
- [Spoke dashboard](dashboard.md) — the static dashboard FAQ panel contract: not ACMM-gated, no JS/fetch, grouped L1-L6/runs/contributors/claims/cost help, and guarded config-key references.
- [Buzzsaw CI panel](buzzsaw-panel.md) — opt-in, read-only Throughput card fed by Buzzsaw's serve API: how to enable it, what it shows, and how it behaves when Buzzsaw is off or unreachable.
- [Flow chart format](flow-chart-format.md) — the JSON shape of the Throughput flow charts, for a tool that wants to add its own: how to name its address, every field, and what Hive refuses.
- [Dashboard sections explained](dashboard-sections.md) — plain-language operator help for every dashboard section: what it shows, how its numbers are worked out, what to do about them, when it appears, and which settings change it. The **?** mark on each section title opens its entry.
- [Dashboard settings explained](settings.md) — one entry per Settings tab: what it controls and which guide explains it. The **?** mark next to each setting opens its guide or this page.
- [Dashboard feedback](feedback.md) — reporting bugs and requesting features from the spoke dashboard, including diagnostics, screenshot handling, hub relay, user-auth, and fallback issue paths.
- [Dashboard source layout](dashboard-source-layout.md) — `static/index.html` is generated from per-area CSS/JS/HTML sources in `static-src/` via `make dashboard-gen`; how to edit, add an area, and resolve merge conflicts.
- [UI render evidence](ui-render-evidence.md) — the screenshots a UI pull request carries (desktop and phone, light and dark, fixture data), the one sticky comment that indexes them, how to read them, and what they do not prove.
- [Dashboard design system](dashboard-design-system.md) — shared token catalogue, component variants, migration rules, ratchet plan, and #8536 theme override contract for spoke, contributor, and hub dashboard surfaces.
- [Skin format reference](skins-format.md) — the skin document format: surfaces, tokens, feel, per-device layouts, widget/chart choices, digests, validation codes, schema location, and limits.
- [First-skin tutorial](skins-first-skin.md) — hand-walk a person from Settings to Skin Studio to a saved, applied, per-device skin.
- [Agents guide: authoring skins](skins-agents.md) — how Bob/Claude/Copilot/Antigravity authors a skin: the bounded prompt contract (GET /api/skins/authoring), validation flow, preview/diff/confirm, no network calls.
- [Experience layers guide](skins-layers.md) — the adaptive view stack (gate, experience, look, viewer tweaks), ACMM levels × tiers, control tags, level-up reveal, untagged-control ratchet.
- [Skin review policy](skins-review-policy.md) — what a skin may and may not do (tokens not structural chrome — ADR-0018 layoutGuardCSS), marketplace/moderation expectations, and security rules (server-side compilation only, digest verification).
- [Dashboard glossary and sidebar IA](dashboard-glossary.md) — the operator-facing names used by the dashboard and the ADR-0018 sidebar information architecture.
- [The `auto-update` Compose profile](auto-update-profile.md) — what unattended Watchtower updates cost you, what the Docker socket proxy does and does **not** fix, and why Kubernetes should not use this profile at all.
- [Environment variable reference](env-vars.md) — centralized list of runtime, deployment, hub, backup, and contributor environment variables.
- [Dashboard UI map](dashboard-ui-map.md) - where each dashboard section and Setting is, by the words the screen shows.
- [Dashboard chat](dashboard-chat.md) - the browser chat panel (`POST /api/chat`) on the same chat service as Slack, Discord, Teams, Matrix and Telegram.
- [Dashboard history reads](dashboard-history-api.md) - **Developer:** how `/api/history`, `/api/cost/history` and `/api/knowledge/fact-history` cap their arrays at 512 points by default.
- [Activity monitor copy inventory](dashboard-copy-inventory.md) - **Developer reference:** the operator-visible activity monitor strings and their wording before and after [#15394](https://github.com/hivecommons/hive/issues/15394).
- [Hive on your iPhone Home Screen](ios-widget.md) - a Home Screen widget for a hive, beyond the Add to Home Screen bookmark.
- [Hive widgets on Linux desktops](linux-desktop-widgets.md) - KDE Plasma and GNOME desktop widgets with named, revocable read-only keys.
- [Monitoring with Prometheus and Grafana](monitoring.md) - **Operator:** turn on `/metrics` (off by default), scrape it, chart it and alert on it.
### Recovery, moves, and fleet health

- [Data janitor](data-janitor.md): the automatic `/data` cleanup, its size guard, the knobs, and the hub's stale-slot reset.
- [DiskPressure recovery runbook](diskpressure-recovery-runbook.md) — diagnose storage eviction, recover safely, and expand or migrate volumes.
- [Agent backend-auth failure recovery runbook](backend-auth-recovery-runbook.md) — identify affected agents, re-authenticate the backend, and clear recovered fleet reports.
- [Fork PR stalled on Prow presubmits recovery runbook](fork-pr-presubmit-stall-runbook.md) — start missing presubmits with `/ok-to-test` and apply `/lgtm` and `/approve` as a person when relayed ones are rejected.
- [Native-outage verification drill](native-outage-drill.md) — **Operator:** the controlled one-hour drill for clanker-only parity (#29504): pre-flight standby switches, degrade the native lanes (exhausted key or stopped agents), and compare the drill funnel (`/api/drill/funnel`) against the native-alive baseline.
- [Kick refusals](kick-refusals.md) — what `kick_refusal` and "Kick failed" mean in the dashboard: every reason a kick is refused, what to do, and when it is normal.
- [Troubleshooting](troubleshooting.md) — container logs, config validation, agent tmux sessions, dashboard auth, GitHub credential checks, and GitHub App workflow-permission push rejections.
- [Admin MCP reference](https://github.com/hivecommons/hive/blob/v6/src/docs/admin-mcp.md) (v6) — diagnostic reads for logs, startup output, request logs, agent terminals and kick logs, and crash/restart/memory evidence via the admin MCP: `log_sources`, `log_read` and its diagnostic read companions, and what still needs a host shell.
- [Hub MCP reference](https://github.com/hivecommons/hive/blob/v6/src/docs/hub-mcp.md) (v6), the Hub MCP endpoint at `POST /api/hub/mcp`: `list_hives` and `fleet_health` for the hives visible to a Hub session, `list_registry` and `contributor_trust_tiers` for the public registry, and `write_preview` / `write_confirm` for a few writes on one hosted hive as the caller, plus scoped read-only tokens an owner mints for one hive (`/api/hub/mcp/tokens`).
- [Community and support](community.md) — Discord, contributor portal, issue tracker, and where to ask Hive Commons questions.
- [Integration guide](integration-guide.md) — third-party extension surfaces for work source providers, ClankeR/Flue-style external execution, and Spektacular-backed Project Inception.
- [Cross-cluster migration](cross-cluster-migration.md) — the manual procedure for moving a hive between clusters.
- [Self-hosted Kubernetes cluster move](move-kubernetes.md) — moving a self-hosted (non-hub) Kubernetes hive between clusters: which PVC/Secret/ConfigMap paths hold identity and state, a generic `kubectl`-based PVC copy, target prerequisites, and verification.
- [Hub-registered hive cutover](move-hub-registered-cutover.md) — cross-cutting rules for any hub-registered hive's move: what identity is, how the hub reads heartbeat/`dashboard_url`, why source and target must never run concurrently, the required cutover order, and rollback.
- [Moving a Hive between hosts, same runtime](move-host.md) — **Documented, not executed:** preserve identity/state on Compose or Quadlet moves; stop the source before starting the target.
- [Cross-runtime moves](move-cross-runtime.md) — Podman → Docker (the reverse of `backup-restore.md`'s executed Docker → Podman migration), and Compose/Quadlet ↔ Kubernetes: volume ↔ PVC, secrets ↔ Kubernetes Secrets, and which host-bound settings must change. Documented, not executed.
- [v2 → v4 migration](migration-v2-v4.md) — upgrading a v2 deployment: the config is compatible unmodified, and what actually changes is the image tag, the published `7681` port, and the Compose/Kubernetes security settings.
- [v4 → v5 migration](migration-v4-v5.md) — upgrading a v4 deployment (v4 reached EOL on 2026-12-21): channel/tag changes, additive config deltas, Kubernetes/Compose/Podman rollout steps, verification, and digest rollback.
- [v5 → v6 migration](migration-v5-v6.md) — moving a deployment off `v5-latest` or a v5 short-SHA tag before v5's end of life on 2027-02-05: channel/tag changes, config compatibility, rollout, verification, and rollback.
- [Major-version upgrade guide](../../UPGRADE.md) — operator steps for major-version boundaries: v5 → v6 (the current line; the release channels have followed v6 since the 2026-12-12 re-cut), v4 → v5, and earlier hops.
- [Dashboard route and health checks](health-checks.md) — `dashboard-route-rbac.yaml`, `route_exists`, listener probes, and alert behavior.
- [Fleet health: the verdict and remediation hints](fleet-health.md) — read green/amber/red/unknown health states and choose the matching recovery action.
- [Fleet drift signals](fleet-drift-signals.md) — interpret deviation badges and identify whether the owner or hub operator must act.
- [Fleet self-reporting (`governor.fleet_report`)](fleet-report.md) — **Off by default:** preview or opt in to reports about failures caused by Hive. Explains sent data, duplicate-report handling, and recovery records.
- [Push-reported cluster node health](push-reported-node-health.md) — how spokes on clusters the hub cannot `kubectl` push node health in their heartbeat (`hub.cluster_id` / `HIVE_CLUSTER_ID`, the heartbeat node-health block, and how the hub merges it into cluster views).
- [Agent self-healing watchdog](agent-watchdog.md) — **Observe mode by default:** diagnose stalled/crashing agents and review proposed restarts before enabling repair.
- [Audit log format](audit-log.md) — parse action records, actors, targets, and rotation limits; lookback varies with log volume.
- [Per-repo agent pause](repo-pause.md) — pause one repository, understand enforcement, and see what reads/operator actions remain allowed.
- [Token-access audit log](token-access-log.md) — **Owner reference:** inspect credential-access records and understand retention and coverage gaps.
- [Per-repo agents](per-repo-agents.md) — scope specialists to repositories, preserve operator-owned scopes, and understand enforcement limits.

### Agent writes and network reference
- [`hive-open-pr`](hive-open-pr.md) — how agents open pull requests as the App bot instead of via `gh pr create`: the flags, the UID-ownership anchor that makes the request forge-resistant, and the asynchronous contract (exit `0` means requested, not opened).
- [`hive-merge`](hive-merge.md) — how agents merge pull requests as the App bot instead of the GitHub MCP `merge_pull_request` tool: the flags, the F4 target-binding (pinned head SHA + governor merge-eligible list), and the retry/re-engagement behavior when required checks are still red.
- [Native merge queue](native-merge-queue.md) — how the auto-merge lanes enqueue eligible PRs into GitHub's native merge queue (App auth only), the `native-merge-queued`/`native-merge-queue-*` stage reasons, and how Hive withdraws only its own entries when a gate breaks.
- [Fork PR automation](fork-pr-automation.md): how the merge sweep applies `ok-to-test` once per head after a soak and re-homes a fork PR whose only failing check is `native-queue-policy`'s fork-head refusal; the `auto_merge.fork_prs.*` keys, the `HIVE_FORK_PR_AUTOMATION=0` kill switch, and the skip reasons.
- [`hive-open-issue`](hive-open-issue.md) — **Agent/developer reference:** request issue creation, comments, or claims through the App bot, with deduplication and retries.
- [Review-bot threads on hive-mediated PRs](review-bot-threads.md) — route bot feedback back to the authoring agent while protecting human review threads.
- [Workflow applier](workflow-applier.md) - **Operator and maintainer:** land an approved `.github/workflows/` change when the App token cannot push workflow files.
- [Reviewer-stated rules from review feedback](review-feedback-rules.md): how the review-feedback sweep captures rules and sources of truth a person states on a hive PR into the knowledge store, gates them on reviewer trust, loads them into the matching agent's next runs, and proposes the text when its home is another project's repo.
- [Network and port requirements](network-requirements.md) — inbound ports, proxy paths, egress, and firewall guidance.
- [TLS, HTTPS, and certificates](tls-setup.md) — termination patterns and certificate ownership.
- [Security notes](security.md) — log scrubbing and secret redaction guarantees/limits.
- [Token collection and usage tracking](token-tracking.md) — session JSONL, `/api/cost`, and hub usage rollups.
- [Notifications](notifications.md) — ntfy, Slack, and Discord alert channels, plus the two-way [Discord bot](notifications.md#discord-webhook-vs-discord-bot) and the [Slack Socket Mode / Telegram / Matrix / Teams bots](notifications.md#chat-bots-slack-socket-mode-telegram-matrix-teams).
- [Attention episodes](attention-episodes.md) — single-admitter condition episodes, flap window, and the `github.attention` rollout controls.
- [State-triggered hooks](hooks.md) — declarative `transition → action` rules, the transition catalog, the vetted action set, and the security model (RFC #4001).
- [GitHub Actions trigger](github-actions-trigger.md) — call a hive from a workflow via the v6 comment-relay composite action, with examples for PR review and scheduled status kicks.
- [CEL-based agent triggers](cel-triggers.md) — the `triggers:` config key: declarative CEL rules that kick an agent on a normalized source-control event, additive to built-in label/governor triggering, the `event.*` field reference, and the fail-closed compile/runtime contract.

### Long-running work and external execution
- [Long-running runs](runs.md) — how a run starts through default-off triage admission into the first `spec` lease.
- [Spektacular (Spek) stage runner](spektacular.md) — **Operator; opt-in:** configure and monitor Hive's `spec` → `plan` → `implement` stages. Artifact design: [run artifacts](design/run-artifacts.md).
- [ClankeR and Flue-style external execution](integrations/clanker-flue.md) — how the contributor relay and `pkg/extwork` let an external engine receive bounded work, report status, and return digest-verified receipts without repository credentials.
- [Spektacular and Project Inception](integrations/spektacular.md) — **Developer integration:** CLI status and final-plan import; not the operator stage-runner setup above.
- [vibe-kanban mirror and dispatch](vibe-kanban.md) — default-off side-car that mirrors one repository's admitted hive queue onto a local vibe-kanban board, records board pick-ups as shadow executions, and documents the opt-in `pkg/extwork/vibekanban` report-only workspace dispatch adapter.
- [Audit campaign](audit-campaign.md) — **Owner-triggered; publication off by default:** run report-only inspections with credential guards, stage receipts, and explicit publication gates.
- [Public snapshots](snapshots.md) — read-only `/snapshot`, custom CSS, and frame-ancestor sharing.
- [CLI reference](cli-reference.md): landing page for every Hive command-line tool (`hive`, `hivectl`, `crux`, `bd`, `hive-gh`) and where each one's full reference lives.
- [hivectl](hivectl.md) — command-line client for the dashboard API, including
  [`hivectl tui`](hivectl.md#tui--live-terminal-dashboard), the full-screen
  terminal dashboard: keybindings, pane cadence, and v1 boundaries. See
  [the design record](design/tui.md) for the reasoning behind it.
- [`bd` beads CLI](beads-cli.md) — work-ledger and knowledge command reference for operators and contributors.
- [`crux` CLI](crux-cli.md) — run, list, tail, kick and stop agents through `crux.Runtime` with no governor or dashboard; definition formats, the control socket served by `crux run`, and why the runtime being in-process shapes it.
- [`crux serve`: the runtime over a local API](crux-serve.md) — **Developer:** operate the runtime server through its authenticated API, event stream, CLI, or Go client.
- [Crux work services: integration guide](crux-integration-guide.md) — **Developer:** wire an orchestrator (hive, Nous v2, a fourth consumer) onto the work services of hivecommons/crux#114 end to end — checkout → run/session → agent step → command log and signals → gate → saved results and restart — with `curl` and `crux` forms, config keys, both auth flavours, failure drills and a symptom → saved-record map.
- [Crux durable lanes](crux-lanes.md) — **Developer/operator; opt-in:** configure forge-neutral JetStream-backed events and work, project capabilities, replay, leases and explicit recovery through the Crux API; connect Hive as an ordinary participant.
- [Publishing Crux](crux-publish.md) — historical record of the mirror retired on 2026-12-14, when `hivecommons/crux` became the source of truth; what remains in this repository and why the manual sync must not be run.
### Backup and API reference

- [Backup and restore](backup-restore.md) — choose runtime-specific backups, encryption, safe restoration, and migration. Covers identity checks and rootless ownership traps.
- [Hub disaster recovery](../../docs/HUB_DISASTER_RECOVERY.md) — the hub-level runbook that goes beyond per-hive backup: hub backup and key escrow, spoke fleet recovery, Slack blast, and the full rebuild-from-zero procedure after a catastrophic loss.
- [Deployment helper scripts](deployment-scripts.md) — the all-in-one LXC setup, Proxmox LXC, and blue-green Compose helpers. All are Docker-only; the page states each script's runtime scope and where a Podman operator should go instead.
- [Streaming the Activity Monitor](streaming-the-activity-monitor.md) — put the dashboard's stage tracker on an unattended 24/7 Twitch stream: Twitch-side setup, the `hive-stream` image and Kustomize overlay, verification and troubleshooting.
- [`bin/` pipeline script index](../../bin/README.md) — map of the deterministic pipeline and operational scripts, grouped by function.
- [Dashboard API reference](api-reference.md) — pragmatic route index for dashboard and hub endpoints; one page per area under `api-reference/` (health, auth, configuration, agents, ACMM, cost, knowledge, contribute, nous, inception, beads, misc, hub SaaS, hub server).
- [Dashboard OpenAPI spec](../../dashboard/openapi.json) — machine-readable REST API reference for integrations.
- [ioscan status](ioscan.md) — the untrusted-input scanner/canary feature (live and default-on in v4).
- [Deployment scripts](../deploy/README.md) — inventory of deployment helpers, including dashboard TTY panes and `hive-panes`.

## Contributors and access

- [Getting started as a first-time contributor](../../docs/getting-started-contributing.md) — the end-to-end path for a first code or documentation contribution, tying the reference docs together and answering the Hive-specific questions they don't.
- [AI contribution policy template](ai-contribution-policy.md): a fill-in `AI_POLICY.md` for any project, with an ACMM-level section, and how Hive agents disclose AI use.
- [RFC and proposal process](rfc-process.md) — when a change needs an RFC, how to file a `📝 RFC:` issue, who decides, what accepted means, how RFCs are tracked and closed, and where to see open ones.
- [Local development](../../docs/development.md) — the local workflow for contributing to the Go codebase on `v4`: prerequisites, build, and test loop.
- [ClankeR contributor relay](contributor-relay.md) — local contributor setup, multi-hub subscriptions, moving a relay to another machine, and role requests.
- [Concurrent isolated contributor relays](contributor-relay.md#concurrent-isolated-relays) — **v6:** per-Hive backend/model setup, separate launch terminals, scoped controls, restart rules, and runtime limitations.
- [Task park and unpark: operator smoke test](task-park-smoke.md) — **v6 operator:** live procedure for `hivectl relay task park|unpark` and a relay restart with a parked task, with the recorded 2026-12-19 run.
- [Contributor console diagnostics](contributor-console-diagnostics.md) - **v6:** opt-in sharing of the launcher and relay console output with a hive: capture scope, consent, redaction limits, routing, retention, the offline limitation, and readback through MCP `log_read` and the dashboard.
- [External contributor agent enrollment](contributor-mcp-join.md) - **v6:** opt-in `contribute.external_agent_join` flow where a human sponsor authorizes an external agent through GitHub device sign-in, the hive owner approves the `sponsor/agent` identity, and the agent receives a short-lived `contributor:claim`/`contributor:submit` credential.
- [Hive-curated good first issues](good-first-issue.md) — find or configure contributor-friendly work, welcome comments, relay links, and qualification rules.
- [Contributor MCP](contributor-mcp.md) — registry/discovery entry and joining guide for an external agent (Muse and others) to work Hive tasks over GitHub per RFC [#25283](https://github.com/hivecommons/hive/issues/25283): sponsor and connect, the claim → heartbeat → fork PR → submit work loop, blocked/usage reporting, rules and caps, and dry run. **v6:** opt-in with `contribute.external_agent_join`; its tracking table says which pieces are live.
- [Backend smoke](backend-smoke.md) — **CI-maintainer reference, not an operator task:** interpret CLI integration canaries and their failure reports.
- [Fake-hub test fixture](fakehub-fixture.md) — the published fake hub and `fake-claude` backend (`ghcr.io/hivecommons/hive-fakehub`, tagged with each hive release) for clients that need end-to-end relay tests without a live hive, credentials or AI quota: fixture schema, scripted faults, and the `/_fake/state` inspection endpoint.
- [CLI pins and the automated pin bump](cli-pins.md) — **Maintainer:** update pinned CLI versions/digests through tested, labelled PRs.
- [Contributor trust tiers and delegated agent roles](contributor-trust-and-roles.md) — newcomer/contributor/trusted/merger/advisor semantics, **Acting as**, grants, and delegatable roles.
- [Contributor MCP trust tiers](contributor-mcp-trust.md) — the trust tiers, claim and filing caps, kill switch, public-endpoint rate limits and audit log the contributor MCP holds external agents to; the [tools endpoint](contributor-mcp.md) asks `Authorize` on every call.
- [ClankeR isolation](clanker-isolation.md) — **v6, opt-in:** a locked-down Kubernetes worker pod with a default-deny network policy, and a brokered reviewer worker whose credentials live in a separate pod from the process that runs model output; an opt-in Cilium host-name egress policy, an in-pod probe that checks the boundary by attempt, and the evaluated two-container layout for laptops.
- [Run a hive agent role in your ClankeR](clanker-hive-agent-roles.md) — **v6:** role eligibility checks, role work lanes and claiming, the CI lane, the reviewer verdict path and hive doctor reporting, and how the hive records a contributor-run role.
- [Simple workflow](simple-workflow.md): **v6 operator:** the five issue-to-merge rules of `hub.workflow_mode: simple`, the holds it switches off, and what still keeps an item back.
- [When the hive asks a person](one-decision-rule.md): **v6 operator:** the five decisions, the plain waits, what the hive does itself and the stuck state; the health line, the row's two buttons and three-entry menu, `decisions.one_rule` and the upgrade sweep.
- [Deploy and scale ClankeRs as hive agents](clanker-deploy-and-scale.md) — **v6 operator:** the short path to one working reviewer and one working scanner, the limits that bound throughput (replicas, `max_runners`, tier limits, verdict grants and rate limits), day-to-day operation, and a troubleshooting table.
- [Clanker autoscaler](clanker-autoscaler.md) — **v6:** sizing a fleet of ClankeR worker Deployments on Kubernetes: the single-owner rule (no KEDA `ScaledObject` or HPA on a managed Deployment), hold on a bad read, the utilisation gate, bounded scale-up steps, and every knob.
- [Credly badges](credly-badges.md) — planned integration design; currently a placeholder mapping only.
- [Battle Log and Hive of the Week](hive-of-the-week.md) — the public showpiece feed for leaderboard pages: scrubbed activity feed, the featured project with embed snippets, and the Gource log.
- [Contributor social cards](social-cards.md) — public cacheable 1200×630 SVG cards and share landing pages for players, achievements, and leaderboards.
- [Contributor registration token expiry and rotation](contributor-token-policy.md) - the issued, expiry and last-used fields on registration tokens and how rotation works.
- [Sign-off and authorship on multi-author and agent PRs](dco-multi-author-signoff.md) - which human Signed-off-by the "Sign-off survives the squash" check accepts when several people and agents push to one PR.
- [Hub login token](hub-login-token.md) - audit of the token the hub's GitHub OAuth sign-in yields: what it is used for, how long it lives, and what the empty-scope request guarantees.
- [Model rankings](model-rankings.md) - how Most effective models (`/contribute`) and PRs by model rank models from one shared aggregation.

## Workflows

- [Workflows in hive](workflows/overview.md) - the three equal ways to bring a DAG into hive (DAG workflows, GitHub Actions import, Tekton import), how they relate to lifecycle models, when to use each, and which ones hive executes.
- [Keeping one workflow's changes out of the others](workflows/isolation.md) - what belongs to a workflow and what to the shared engine, and the tests that name a workflow when a change moves it.
- [DAG workflows](workflows/dag-workflows.md) - author a DAG of agent steps that hive runs itself: the `TaskWorkflow` spec, `depends_on` fan-out and fan-in, params and prompt templates, validation rules and limits, how a run executes, retries, timeouts and `on_failure`, and a worked example. A peer of the two import guides below.
- [Importing GitHub Actions workflows](workflows/import-github-actions.md) - turn a repository's workflow files into a draft lifecycle model: dashboard and API, how jobs and `needs` map into the model, and a worked example.
- [Importing Tekton pipelines](workflows/import-tekton.md) - the same for Tekton files and for a live cluster through `kubectl`: context, RBAC, `runAfter` mapping, Pipelines-as-Code triggers and a worked example.
- [Task workflows](task-workflows.md) - configure and run a regression pipeline: agent pools, the spec, saving and enabling, runs, cron schedules, run-trigger tokens and settings.
- [Task workflows on OpenShift with Bob](task-workflows-openshift.md) - SCC, overlay, per-agent UID and sandbox Job choices for step reports, with each claim marked verified or not.
- [Secrets for task workflows](workflow-secrets.md) - Bob key, Jenkins and OpenShift tokens through Kubernetes Secrets, ESO and Vault, plus rotation.
- [App Connect pilot pack](appconnect-pilot.md) - idempotent CI triggers with run.id, ACMM permissions for workflow agents, zero-GitHub check and walkthrough.
- [Task workflow notifications](workflows/task-workflow-notifications.md) - optional, off-by-default signed run and step notifications: configuration, payload, how a receiver verifies the HMAC signature, delivery and target rules.
- [Workflow models](design/workflow-models.md) - **developer/design:** the `workflow.hivecommons.dev/v1alpha1` format, compiler, editor, Simulate, agent dispatch and marketplace.
- [CNCF TechDocs AI-assisted assessment](workflows/techdocs-assessment.md) - the first curated workflow model: intake, drafter and verifier dispatch, and human gates.

## Configuration and agents

- [Agent configuration](agent-configuration.md) — agent fields, methods, models, pins, cadences, caveman mode, ACMM packs, and live-linked `definition_source` (with its seed-only trust model).
- [Formal verification](formal-verification.md) — the optional L5/L6 `quality.formal` capability for agent-authored Spin/Promela models, reporting-only CI, and deduplicated counterexample issues.
- [Adjudicator recommendations](adjudicator-recommendations.md) — what the adjudicator records on an item that asks a person, and every fact that makes the hive refuse an approval.
- [Advisory digest](advisory.md) — what the digest shows (`max_findings`, `show_all`), how stale findings are marked unverified, and which positive signals retire findings.
- [Advisory digest staleness](advisory-staleness.md) — when the hub raises the stale-advisory pill and alert, the gates that deliberately suppress it (undelivered App, App cannot write, all agents quiet), and the admin diagnostics that measure hidden staleness.
- [Guide flow-health diagnosis](guide-flow-health.md) — the `HIVE_FLOW:` kick signal and its field contract (`surge`, `mttm_sample`, `oldest_actionable`, …), the surge-coach lens that prioritizes a documentation finding under sustained congestion, and the bucketed finding/follow-up policy, without a new agent, timer, or permission grant.
- [The Flow panel](flow-panel.md) — whether work is flowing, the one thing that matters now, and the targets behind it.
- [Governor mode thresholds](governor-thresholds.md) — how idle/quiet/busy/surge thresholds scale with repo count, the `threshold_scaling` curves, and when explicit thresholds win.
- [Large-spoke scale envelope](scale-envelope.md) — understand tested backlog scale, prompt limits, caching, and configurable versus fixed caps.
- [Supervisor agent](supervisor.md) — supervisor policy modes, bead roles, and when to enable the orchestration lane.
- [Telemetry agent](telemetry.md) — the L5/L6-only opt-in observability agent, ACMM level gating, and the `project_observability` opt-in flow.
- [NPS feedback prompt](nps.md) - the dashboard's opt-in NPS question: what is collected (no user identity), how it reaches the hub (directly, or through the opt-in relay for standalone hives), why only hub admins can read it, and the `hub.nps_enabled` / `HIVE_NPS_ENABLED` switch.
- [Operations agent](operations.md) — the L5/L6-only opt-in operational-readiness agent (health checks, SLOs, runbooks), ACMM level gating, and the `project_observability` opt-in flow.
- [Red-team agent](redteam.md) — the L5/L6-only opt-in lane that plays a malicious contributor (human, AI, or one posing as the other) follows its findings through to a fix, and rotates over eleven attack surfaces, including the `ioscan` red-team corpus, in PRs held for a person; refused every repository until its `repos:` scope is set.
- [Custom dashboard stylesheets](custom-stylesheets.md) — operator-supplied CSS for the dashboard and public snapshot.
- [Branding a hive](branding.md) — persistent per-deployment name, mark, and colours via `<data>/branding/branding.json` and `custom.css` (`HIVE_BRANDING_JSON`/`HIVE_BRANDING_CSS`); distinct from the per-request `?style=` stylesheets above.
- [Portable AgentDefinition format](../AGENT-DEFINITION.md) — standalone YAML schema for importing/exporting agent definitions.
- [How Hive injects knowledge and memory into agents](agent-knowledge-and-memory.md) — the three context layers (Hive knowledge primer, CLI conversation, CLI persistent memory), the kick-primer path and its scoping/caps, why repo `AGENTS.md` is injected rather than read natively, which per-agent home directories are fleet-shared, and what survives a kick, `/clear`, pod restart or a new agent.
- [Knowledge connectors](knowledge-connectors.md) — **Owner configuration:** connect, validate, and sync external document/wiki sources; includes scope and API reference.
- [Inbox and voice sources](inbox-voice-sources.md) — triage Plaud/Wispr Flow recordings into spektacular RFCs, dibs ideas, or knowledge only; hosted-hive Plaud sign-in.
- [Add files and links to the Inbox](inbox-uploads.md) — drop or paste md, txt, json, jsonl, yaml, csv and tsv files onto the Inbox: content sniffing, limits, retention and privacy.
- [Input methods and the Inbox](inbox-input-methods.md) — which input methods reach the Inbox today (dictation, gaze typing, switch access, through Quick note), why there is no neural source yet, and the "coming soon" list
- [Inbox transcription](inbox-transcription.md) — spoke-local Deepgram transcription of recordings without text, with the owner's own key, budget and consent gate.
- [Recording into the Inbox](inbox-recording.md) — record a meeting or note from the dashboard (● Record): consent notice before every recording, chunked upload, 5-day audio retention, browser support.
- [Meetings](meetings.md) — send hive into Google Meet, Teams, Zoom or Discord meetings to take notes, ask questions and run research; consent, setup and settings.
- [Quorum pod validation](quorum-pod-validation.md) — the repeatable cluster runbook for Quorum's own pod: the disposable test hive, the fake-meeting checks, the real Discord step and its bot-token Secret.
- [Knowledge curator](knowledge-curator.md) — configure fact extraction, sources, vaults, document imports, code maps, and retention.
- [Knowledge confidence scoring](knowledge-confidence.md) — interpret confidence badges and score explanations.
- [Knowledge lifecycle states](knowledge-lifecycle.md) — approve, deprecate, or supersede facts and keep stale knowledge out of prompts.
- [Deprecated knowledge entries](knowledge-deprecations.md) — the stale knowledge-store entries listed in #23349, their claims, and the page that now owns each one; the owner-run `hivectl knowledge state` call is separate.
- [Scoped knowledge table of contents](knowledge-toc.md) — **Developer reference:** list and read knowledge through API/MCP.
- [Public knowledge MCP endpoint](public-knowledge-mcp.md) — the owner-switched, read-only `POST /mcp/knowledge` surface that lets any external agent (Goose, Claude, Copilot) read a hive's operational knowledge without a session; what is and is not exposed, and client configuration.
- [Skill registry](skills.md) — opt agents into reusable skills; covers registry/repository lookup, live reload, and whole-skill size limits.
- [House style](house-style.md) — the short how-to-change section that opens every kick; repo `HIVE_STYLE.md` > `project.style` > built-in, size-capped and ioscan-checked.
- [AGENTS.md repo instructions](agents-md.md) — add repository instructions and skills to kicks; requires a configured local checkout.
- [Agent peer-awareness logging (pluk)](agent-logging.md) — pluk log format, `hive-panes`, availability, and retention.
- [Experiment Lab (Nous)](experiment-lab.md) — experiment lifecycle, dashboard/API configuration, fast-fail bounds, and the gate-decision flow. No `nous:` block in `hive.yaml`.
- [hive-status](hive-status.md) - the supported way for the supervisor agent to read agent health, instead of reading `/data/hive-state.json`.
- [Jev smart classifier](jev-smart-classifier.md) - **Optional:** TypeSafe AI's Jev as an advisory measurement backend for lane, tier and triage decisions.
- [Repository knowledge entries](knowledge-entries.md) - **Developer:** scoped facts about this repository under `src/docs/knowledge/`, kept out of `AGENTS.md`.
- [Hive-self background experiments (Nous)](nous-hive-self-experiments.md) — background-only self-improvement experiment mode, outcome questions (including user satisfaction), cohorts, guardrails, and auto-revert. Hidden from spoke dashboards and Experiment Lab.
- [GitHub write surface](github-write-surface.md) — inventory agent and system writes, their audit coverage, and opt-in per-lane restrictions.
- [Which policy rules the runtime enforces](policy-enforcement.md) - which rules in the policy files a component enforces, which are advice to the model, the opt-in `read_surface.block_issue_listing`, `read_surface.block_pr_listing` and `read_surface.block_unlisted_repos`, and the per-agent built-in tool allowlist `tools.allow`.
- [Outbound text: no em-dashes](outbound-prose.md) - the shared dash filter, every outbound path it covers (proxy agent writes, notifications, meetings, hub posts, commit messages), the `HIVE_AGENT_PROSE_FILTER` switch and the CI inventory guard.
- [Compact GitHub CLI reads (`hive-gh`) and one-line denials](github-cli-compact.md) — **Agent/developer reference:** compact output fields, full-read escape hatch, and denial codes.
- [GitHub App setup](github-app-setup.md) — the Forge App on GitHub and GitHub Enterprise: app creation, permissions, Setup URL, and `/gh-setup`.
- [Forge setup: GitLab, Gitea, and Forgejo](forge-app-setup.md) — **Adapter/reference only:** explains configured adapter surfaces and why a complete hive still requires GitHub.
- [ACMM policy matrix](acmm-policy-matrix.md) — capability levels and policy modes.
- [ACMM level-up advisor](acmm-advisor.md) — the advisory-only `pkg/acmmadvisor` computation behind `GET /api/acmm-recommendation`: the signals it measures, per-level thresholds, and why it never changes the applied level.
- [ACMM waivers](acmm-waivers.md) — record criteria satisfied outside the repo; a waiver can restore green status, never advance a level.
- [Inception](inception.md) — Inception (spek) sessions, what the retired inception API, watcher and brainstorm inception mode left behind, and the one-time retired-campaigns export.
- [Planning intelligence](planning-intelligence.md) — how a large GitHub issue becomes an epic the architect lane decomposes into child beads, the human plan-review gate that withholds those children until approved, and stall-replan.
- [Review swarm](review-swarm.md) — the five review perspectives, the verdict collector and its report contract, and the opt-in merge-gate integration and bounded auto-fix cycle for review findings.
- [Swarm mode](swarm.md) — focusing the hive on one repository for a bounded window: Discord announcements, theming (`swarm:` config, `HIVE_SWARM_EVENT_NAME` / `HIVE_SWARM_CALL_TO_ARMS`), the `/api/leaderboard/swarm` endpoint and scoring.
- [Review evidence bundle](review-evidence.md) — the per-PR evidence bundle schema (v1), canonical hash, Ed25519 signing, offline verification, and retention design.
- [Benchmarks](benchmarks.md) — default-on, anonymized per-PR agent/model/runtime records (opt-out `benchmarks.publish`, public-repo attribution via `benchmarks.repo_consent`), the hourly spoke→hub→hivecommons/benchmarks cadence, and the `/api/benchmarks/export`, `/api/benchmarks/ingest` and `/api/hub/benchmarks` endpoints.
- [Evidence reporting](evidence.md) — the guarded control-arm (`control_window: on|off`) evidence report: per-repository outcome comparison, the minimum-denominator rule, and why it is reporting groundwork rather than an enabled experiment (recorded dormant, #28157).
- [Portfolio search](search.md) — the opt-in (`search.enabled`) spoke-local search index over evidence, findings, sentinel hits, beads and facts: every `search.*` config key, `GET /api/search`, the report-only repo health score, and the `hivectl search` / `hivectl repo health` commands.
- [SOC 2 control mapping (not a compliance claim)](soc2-control-mapping.md) — maps common auditor change-management questions to bundle fields, with sample policy language and the gaps Hive does not cover.
- [Duplicate PR sweep](duplicate-sweep.md) — **Opt-in; recommendations only:** identify overlapping PRs and suggest which to keep. Never closes them automatically.
- [Code scanning issues](code-scanning.md) — the opt-in `code_scanning` block (per-repo `enabled`, `min_severity`, `include_tools`, `exclude_rules`, `max_new_issues_per_run`): the severity scale, the default OSSF Scorecard posture exclusions, how alerts group into one-PR issues, the hidden `hive:code-scanning` marker, closing on fixed/dismissed, the `security_events` App permission and its dashboard notice, the `/api/status` `code_scanning` block, and changing the settings from the dashboard, `GET`/`PUT /api/config/code-scanning` or the admin MCP.
- [Upstream watch](upstream-watch.md) — the opt-in `upstream_watch` block (per-repo `upstream` or the GitHub fork parent, `sources` — including the opt-in `commits` source — `branch`, `pr_labels`, `exclude_paths`, `max_issues_per_run`, `label`, `start_from`, `candidates`, `candidates_since`) and the poll loop it drives: the first-pass start point (fork point or `start_from`), the truncated-listing rule, classification, fork applicability, labelled `upstream:` issues with a hidden `upstream-ref` marker, the rolling branch sync issue, dedupe and dismissal, the opt-in `upstream-candidate` labelling of fork fixes the upstream still lacks (code-only apply check, backfill, removal), and the `/data/upstream-watch.json` state file.
- [Hold-gated review queue triage](review-queue-triage.md) — the triage-class policy for the human review queue (T0 fixes, T1 behavior-adjacent, T2 additive), the shipped `review_class` presentational sort in `last-actionable.json` and the dashboard PR list, and the open mechanism options awaiting maintainer decisions (#6183).
- [Retro lane](retro-lane.md) — the opt-in (`retro.enabled`) post-completion pass that reconstructs a record for each closed bead and flags patterns such as excessive fix attempts or kicks; deterministic by default, with LLM analysis separately opt-in.
- [Work sources](work-sources.md) — `governor.work_source`: the four `type` options (`github` default, `github_projects`, `linear`, `jira`), Jira Cloud/Data Center deployment modes, config fields, required credentials, and priority/hold-label mapping per source.
- [Linear agent integration](linear-agent.md) — joining a Linear workspace as a first-class agent member: webhook verification, the 10-second session acknowledgement, which hive agent takes sessions, and narrating completion back as agent activities.
- [Lite enrollment](lite-enrollment.md) — the zero-repo-secret on-ramp: `hivectl enroll OWNER/REPO` adds a repo to a spoke's `project.repos`, with prerequisites and the hosted lite-spoke path.
- [ACMM policy fragments](../../examples/acmm/README.md) — per-level ACMM policy references.
- [Sandbox isolation and agent guardrails](sandbox-isolation.md) — isolation layers and operator guardrail notes.
- [Validating the Bob command guard](bob-guard-validation.md) — how a team with a real Bob checks the local deny-list (`scripts/bob-guard-validate.sh`) and reads its PASS/FAIL table.
- [Restricting a Bob agent](bob-agent-restrictions.md) — MCP connections, command and tool deny rules, Job service account and egress allowlist for Bob.
- [Per-agent gh restrictions](../../config/restrictions/README.md) — file-based wrapper denials in `/etc/hive/restrictions/`.
- [Podman rootless CI](podman-rootless-ci.md) — rootless Podman contract for `contribute-hive`.
- [Podman Quadlet `.kube` compatibility spike](podman-quadlet-kube-spike.md) — why the standalone Kubernetes overlay is not a safe direct source for Podman units.
- [Podman ownership and cleanup contract](podman-ownership-cleanup.md) — the labels that mark a resource Hive-owned and the guard that keeps Podman/Buildah cleanup from reaching the operator's other containers, Distroboxes, and images.
- [Podman preflight: SELinux, mounts, secrets, and ports](podman-preflight-host.md) — read-only diagnostics for SELinux state and mount labeling, configuration/secrets readability, and published host-port availability, with remediation that never disables SELinux or widens a secret.
- [Podman preflight: subordinate IDs, graphroot, and networking](podman-preflight-ids.md) — read-only diagnostics for rootless subordinate UID/GID delegation, unsupported (NFS and other distributed) container storage, and the rootless network backend/helper, with remediation that never edits `/etc/subuid` or `/etc/subgid`.
- [CLI backend setup](../../docs/backend-setup.md) — setup notes for Claude, Copilot, Goose, Bob, Pi, Codex, and Aider.
- [Backend support tiers and acceptance bar](backend-support-tiers.md) — **Developer policy:** qualify a CLI backend's confinement, authentication, unattended operation, and required evidence.
- [Gap analysis: Claude Managed Agents](backend-gap-claude-managed-agents.md) — **Design/evaluation:** compare hosted execution with the acceptance bar; direct GitHub egress limits authority to advisory.
- [Gap analysis: OpenAI Agents API](backend-gap-openai-agents-api.md) — **Design/evaluation:** assess hosted tools, metering, and write paths outside Hive's proxy.
- [Omnigent CLI contract and policy composition](backend-omnigent-cli-contract.md) — **Experimental/unconfined backend reference:** launch contract, credentials, safety flags, refusal gate, and policy composition.
- [Inference backends](../../docs/inference-backends.md) — vLLM, llm-d, LiteLLM, and Model Gateway troubleshooting.
- [Evaluation: generic AI gateway in front of the model backend](ai-gateway-evaluation.md) — **Design/evaluation, not a commitment:** how model traffic flows today, a vendor-neutral recipe using existing gateway configuration, what that configuration cannot express, and a spike plan with named pass/fail thresholds. LiteLLM stays the supported default (#18989).
- [apiproxy](apiproxy.md) — Anthropic-compatible proxy logging and deployment notes.
- [Outreach anti-spam ruleset](../../docs/outreach-antispam.md) — the deduplication and anti-spam rules the outreach agent operates under across awesome lists, project issues, directories, and community threads.
- [v1 to v2 migration](../../docs/migration-v1-v2.md) — **historical.** Both ends of this migration are retired; v2 was retired in August 2026. Kept for operators still on v1, who should read it alongside [v2 → v4 migration](migration-v2-v4.md) above. New deployments do not need it.

## Architecture and design

- [What Hive is](what-is-hive.md) — product fit, hosting choices, concepts, permission levels, related projects, and community entry points.
- [Architecture](architecture.md) — process model, governor loop, guardrails, hub/spoke, and walkthrough.
- [Integration orchestration](integration-orchestration.md) - **Developer/design:** authoring admission above coordinated preparation and GitHub's native queue; not a merge engine, and every existing guard stays authoritative.
- [Lock helper NFS test plan](filelock-nfs-test-plan.md) — **Developer/test plan:** the `pkg/filelock` cases not yet run on a shared NFS volume (a client that disappears while holding a lock, clock skew between machines, the other state stores under contention), with setup, how to run the journal cases with the `locktest` harness (the store cases in section 3 wait on harness roles that do not exist yet), and what must hold for each to pass.
- [Automatic repo ACMM onboarding reconciler](design/repo-acmm-onboarding.md) — proposed design for per-repo ACMM targets, gap-to-work reconciliation, human hand-off, waivers, and anti-gaming controls (RFC #6235).
- [Hive federation design](../../docs/federation-design.md) — the multi-hive registry: live `/api/hives` endpoints, project onboarding, contributor flow across hubs, and what remains future design work.
- [Public roadmap](roadmap.md) — available foundations, current/future direction, release-line status, completed work, and dated decision evidence. Not a delivery promise.
- [Integrations](integrations.md) — one page of logos and status (Supported / Opt-in / In progress / Planned) for agent backends, work sources, forges, sandboxes and upstream projects.
- [Landscape and positioning](landscape.md) — how Hive's operations-plane design compares to nearby agentic orchestration tools, with public references per project. Explicitly time-sensitive; check the conducted date in its header before quoting product details.
- [CNCF sandbox onboarding status](cncf-sandbox-onboarding.md) — repo-local map of the onboarding tracker and repository evidence (LICENSE, governance, security, OWNERS, DCO).
- [CNCF reference architecture](cncf-reference-architecture.md) — CNCF submission/reference template.
- [Podman CI runner map](podman-ci-runner-map.md) — measured hosted-runner capabilities and which Podman lane goes where; SELinux is the only lane needing non-hosted infrastructure.
- [CI runner labels](ci-runner-labels.md) — how `runs-on:` picks the self-hosted fleet, why a fork must degrade to a GitHub-hosted runner, and the one variable `hivecommons` sets.
- [Contributing drift gate](contributing-drift-gate.md) - the reusable workflow that fails a repo's CI when a command it runs is not mentioned in its CONTRIBUTING.md or README.md, its exemptions file, and how a sibling repo pins it by SHA.
- [OSV lockfile scan gate](osv-lockfile-scan-gate.md) - the reusable workflow that scans a repo's lockfiles against the OSV database and fails on a known-vulnerable dependency, its exit-code verdicts (including the no-lockfile no-op), waivers via `osv-scanner.toml`, and how a sibling repo pins it by SHA.
- [Refresh-only heads](ci-refresh-only-heads.md) - which heavy CI jobs (Docker multi-arch, FOSSA, Mutation) skip a verified hive App base refresh that leaves the PR diff unchanged, and the fail-safe proof behind the skip.
- [Stacked pull requests](stacked-prs.md) - GitHub native stacks and carrier stack PRs: which PRs the governor leaves to their stack, how it detects them, and the CI re-run back-off.
- [Session taint design](design/session-taint.md) - **design/proposal:** a session-level record of what an agent has read and the rules that would hold or deny later pushes, comments and PRs against it, off by default with an observe-only first phase (RFC #18987).
- [Gate-integrity invariants for agent lanes](design/gate-integrity-invariants.md) — proposed write-gate rules for agent lanes: no history rewrites on branches a lane did not create, no sign-off on other authors' commits, and hold-gated demotion for gate manipulation.
- [Crux: the agent runtime boundary](design/crux.md) — **Design record:** runtime separation, module boundary, staged rollout, and naming decision.
- [One authorization point for writes](design/authorization-decision-point.md) - design for a single decision seam, decision events and per-decision scoped credentials across the proxy, relays and push broker (RFC #18988); the first slice, a shadow-mode check of the push broker's changed-files guard, is shipped, off by default and enforces nothing.
- [Customers: a profile per person and a customer graph](design/customers.md) — proposed design for the Customers section, the people store, the read-only graph endpoint, and inferred goals and satisfaction (RFC #18742).
- [Customers enrichment](customers-enrichment.md) - public affiliation (gitdm, crowd.dev) and activity (devstats) for confirmed customers; enrichment defaults off, with what each source sends.
- [Design documents](design/README.md) — browse records labelled shipped, partly shipped, design-only, or historical; proposals are not current behavior.
- [Discord reaction-consensus issue promotion](design/discord-issue-promotion.md) — proposed design for turning Discord reaction consensus into an audited Hive label write that composes with `project.issue_filter.require_labels` (RFC #6239).
- [GitHub @-mention triggers](design/github-mention-triggers.md) — **v6 line only:** summon agents from issues/PRs with the existing permission guards; not a v5 feature.
- [Podman Compose-provider selection spike](podman-compose-provider-spike.md) — why `podman compose` must name its provider explicitly, and which provider needs no Docker tooling.
- [Sourcing token metering from ccusage behind a tokens.Source seam](design/token-metering-ccusage.md) — accepted design for ccusage-backed token metering with attribution preservation, Bob fallback, and cutover diagnostics (RFC #6234; implementation tracked in #26111).
- [Trajectory review](trajectory-review.md) — trajectory safety lane and review signals.
- [Central stage engine implementation plan](stage-engine-plan.md) — companion to [ADR-0025](adr/0025-central-stage-engine.md): the PR-by-PR plan that landed `pkg/stageengine` as the single writer of `stage/*` labels.
- [Podman Quadlet `.container`/`.pod` spike](podman-quadlet-container-pod-spike.md) — feasibility result for explicit Quadlet units: readiness via `Notify=healthy`, the startup-timeout trap, and what the generator does not validate.

## Historical/design notes

Some documents describe planned or design-only work rather than live features. Those pages are marked at the top, for example [Credly badges](credly-badges.md). The longer-form design records under [`design/`](design/README.md) are a whole directory of these: each entry in that index carries a status, because those pages are the reference record of a decision and are deliberately not rewritten as later stages ship.

## Security (v5)

- [Securing your hive: a first-time operator's guide](securing-your-hive.md) — decision-oriented walkthrough of ACMM level, reporter trust, and repo scope: starting postures, the #9758/#9762 real-world walk-through, Q&A, a pre-L6 checklist, and a glossary.
- [Security model — agent safety inventory](security-model.md) — threat/control/verification table; runtime, context, credential, code-admission, contributor, detection, platform and human-control layers; residual gaps and running-hive audit steps.
- [Hive trust levels vs Copilot assisted permissions](copilot-permissions-comparison.md) — compare per-action permissions with Hive's levels, lanes, proxy, holds, and review gates.
- [Compliance controls](compliance.md) — map framework controls to settings, inspect posture, and understand coverage gaps. **Not a certification.**
- [Post-quantum migration ADR](adr/0101-post-quantum-migration.md) and [RSA / classical public-key inventory (CSV)](adr/rsa-inventory.csv) — **Proposed**: where hive uses RSA, ECDSA and Ed25519, who controls each algorithm, quantum exposure, and the phased migration plan including the IBM/mlca verdict.
- [Security threat model](security-threat-model.md) — actors, boundaries, layered defenses, known gaps, and reporting.
- [OSS Scanner threat model](../../.oss-scanner/threat_model.md) — the scanner-facing companion kept at the repository root with [its Dockerfile](../../.oss-scanner/Dockerfile): where untrusted input enters, which packages matter most, how to exercise a hive offline, and the severity rubric used to triage findings from [Anthropic's OSS Scanner](https://red.anthropic.com/oss-scanner/).
- [Security response process](security-response.md) — report a vulnerability, identify responders, follow handling/escalation steps, and understand commitments and limits.
- [CNCF TAG-Security self-assessment](security-self-assessment.md) — the self-assessment artifact prepared for a possible CNCF Incubation application (whether to apply is undecided — see the [CNCF maturity section of ROADMAP.md](../../ROADMAP.md#cncf-maturity)): metadata, actors/actions/goals, critical security components with file/line citations, project compliance, secure development practices, vulnerability response process, and the three most significant known weaknesses stated plainly.
- [ioscan red-team evaluation](ioscan-red-team.md) — measured adversarial/benign test results, false positives, known gaps, and containment evidence.
- [Prompt-injection defences compared with trentina](prompt-injection-trentina-comparison.md) — trentina's gateway strategies mapped to Hive's controls, with the gaps worth closing (tool-output scanning, MCP tool pinning, delimiter and exfil-URL rules, a benign corpus gate).
- [CNCF General Technical Review](general-technical-review.md) — the full Day 0/1/2 GTR questionnaire answered against this repository, cited file-by-file, with every currently-unanswerable question marked `[NEEDS OPERATOR INPUT]` rather than guessed at.
- [Heartbeat bearer cutover](heartbeat-bearer-cutover.md) — retiring the fleet-wide heartbeat bearer, whose possession proves only "some provisioned spoke" and lets any spoke heartbeat as any hive, in favour of the per-hive key — without re-provisioning the fleet, and the precondition that gates the removal.
- [Rootless Podman startup and exit-77 behavior](podman-rootless-startup-spike.md) — measured rootless matrix: fail-closed exit 77, gate installation under `--cap-add NET_ADMIN`, proven interception, and what is still unproven.
- [IPv6 egress-gate bypass](podman-ipv6-egress-bypass.md) — measured: the forced-proxy redirect is IPv4-only, so agent traffic to `:443` over IPv6 never meets it (5 IPv6 connections, 0 redirects; 5 IPv4 connections, 5 redirects, same run). Names the fix slice.
- [Rootful Podman egress-gate baseline](podman-rootful-egress-baseline.md) — the rootful baseline the rootless result is measured against: fail-closed exit 77, redirect and ambient-capability evidence, and `SO_MARK` isolated from the owner-UID exemption.
- [Podman support matrix: rootful/rootless × enforcing/advisory](podman-support-matrix.md) — the support statement for standalone Hive under Podman: which of the four combinations is supported, experimental, or a deliberate unenforced choice, what evidence settles each, and the gaps carried forward.
- [Release qualification: SELinux-enforcing Podman](podman-selinux-release-qualification.md) — **Release maintainer:** qualify mounts, labels, and secret access on an enforcing host; unavailable evidence stays UNEXECUTED.
- [`hive-data` under SELinux enforcing](podman-volume-persistence.md) — understand volume labels, ownership, persistence, destructive actions, and the difference from bind-mount relabeling.
- [SELinux AVC evidence, and the hive-launch group secret](podman-selinux-avc-evidence.md) — **Evidence reference:** inspect actual access-denial records and group-secret behavior rather than inferring safety from exit status.
- [Standalone Hive under Podman: the Quadlet units](podman-standalone-quadlet.md) — operate Hive and its gateway in either root mode; includes health, port-boundary, and Docker-free execution evidence.
- [Quadlet lifecycle: stop, start, restart, recreate, and boot persistence](podman-quadlet-lifecycle.md) — interpret lifecycle states and probe results; reboot persistence is not inferred from `is-enabled`.

- [Host-execution capability matrix](podman-host-execution-gap.md) — **Host-scoped evidence:** see measured runtime/kernel capabilities and why some reboot tests were not executed.
- [Quadlet update and rollback: moving the image, and getting back](podman-quadlet-update-rollback.md) — update or roll back by digest with the helper; includes failed-update timing and data-preservation evidence in both root modes.

- [Health-aware auto-update: whether it works on this unit, and what it costs](podman-auto-update.md) — **Opt-in:** inspect rollback behavior, recurring bad-update downtime, digest-pin precedence, and measured results in both root modes.
- [Architecture Decision Records](adr/README.md) — lightweight ADR process and records 0001-0103.
- [Intent verification](intent-verification.md) — tier-based change authorization for merge eligibility.
- [Rootless Podman CI seam](podman-rootless-ci.md) — documented test intent and static contract for contributor-container runtime handling.
- [Release-line carry-forward guard](release-line-guard.md) — the nine workflows pinned to hardcoded version-branch names, the single source of truth they are asserted against, and what to edit when a new release line is cut.
- [Branch protection runbook](branch-protection-runbook.md) — the GHSA-cjrc-j8qw-hv72 response: why contributor task keys can push an unprotected release branch, the CI guard that fails closed when v6/v7 lose protection, the checked-in ruleset definitions an admin applies with one command, and what each option breaks (release path, buzzsaw queue, Tide).
