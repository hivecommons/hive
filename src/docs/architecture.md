# Hive Reference Architecture

**Developer reference, not an installation prerequisite.** Start with the
[introduction](README.md) or [first-session guide](getting-started.md).
For a concrete example, skip to [an issue becoming a merged PR](#11-end-to-end-an-issue-becomes-a-merged-pr):
Hive checks a reported problem, assigns an agent, and applies the configured
review and merge gates. That example describes a permitted workflow, not what
every ACMM level allows.

Hive is the work-governance plane for AI coding agents, not a model gateway or inference server; see [what Hive is and is not](what-is-hive.md#what-hive-is-and-is-not).

Hive is AI-agent orchestration for open-source projects. A single Go binary
enumerates GitHub issues and PRs, classifies them, and dispatches work to AI
coding agents (Claude, Copilot, Codex, Antigravity, Goose) on adaptive cadences governed by
queue depth — with layered, technically-enforced guardrails between an agent and
the outside world.

The design separates **deterministic decisions** (filtering, classification,
merge-gating, permission enforcement) from **judgment calls** (reading code,
reasoning about a fix, writing a PR). Deterministic work runs in Go and shell
before any LLM sees the task; agents only handle the judgment.

### Reading the diagrams

- **PR:** pull request; **CI:** automated build/test checks; **LLM:** language model.
- **K8s:** Kubernetes; **UID:** operating-system user ID.
- **MITM:** the checking proxy between agents and remote services; **CA:** certificate authority used to trust its certificates.
- **SSE:** server-sent events, the dashboard's live event stream.

The word **mode** names three independent settings here: governor **load modes**
(`SURGE`, `BUSY`, `QUIET`, `IDLE`) select scheduling cadences; per-agent
**permission modes** select allowed actions; `HIVE_MODE` selects the process's
deployment role (for example hub or contributor). Changing one is not changing
the other two.

> Goal decomposition, plan review, and stall-triggered re-planning are **not**
> covered on this page — they are the planning-intelligence lane. Plan review and
> the stall-replan lane run automatically (replan is on by default); decomposition
> is gated at ACMM **L5+**, because the architect that decomposes epics has no
> cadence below L5. Its final step — turning the architect's plan into child
> beads — runs in the daemon: each eval cycle ingests the plan file the architect
> wrote for a pending epic (`bd decompose` still does the same on demand).
> See [`planning-intelligence.md`](planning-intelligence.md) and
> [ADR-0006](adr/0006-planning-intelligence.md).

---

## 1. System context

Where Hive sits between the humans who run it and the services it drives.

```mermaid
flowchart LR
    maintainer["👤 Maintainer<br/>(dashboard, kicks, ACMM level)"]
    contributor["👤 Contributor<br/>(donates compute)"]

    subgraph hive["Hive (single container)"]
        core["Orchestrator<br/>+ agents"]
    end

    github["GitHub<br/>(issues · PRs · Actions)"]
    models["Model backends<br/>(Anthropic · Copilot · vLLM/llm-d · LiteLLM)"]
    hub["Hive Hub<br/>hive.hivecommons.dev<br/>(registry · leaderboard)"]
    notify["Notifications<br/>(ntfy · Slack · Discord)"]

    maintainer -->|HTTPS dashboard| hive
    contributor -->|ClankeR contributor relay| hive
    hive <-->|"REST · git (via MITM proxy)"| github
    hive <-->|inference| models
    hive -->|"heartbeat every 2 min"| hub
    hive -->|alerts| notify
```

---

## 2. Container process model

Hive ships as one container. The Docker entrypoint is PID 1 and supervises
**three long-lived processes**; the Go binary is the brain and runs most
subsystems as in-process goroutines.

```mermaid
flowchart TB
    entry["entrypoint.sh (PID 1)<br/>iptables :443 → :18443 · installs proxy CA"]

    subgraph procs["Long-lived processes"]
        direction LR
        node["Node proxy<br/>:3001 (public front door)"]
        go["Go binary 'hive'<br/>:3002 (internal API)"]
        ttyd["ttyd<br/>:7681 (web terminal)"]
    end

    subgraph goroutines["Inside the Go binary"]
        direction TB
        gov["Governor eval loop"]
        mgr["Agent manager (tmux)"]
        dash["Dashboard API + SSE"]
        mitm["MITM GitHub proxy :18443"]
        infer["Inference translator :18444"]
        hb["Hub heartbeat"]
        tok["Token collector"]
        traj["Trajectory reviewer"]
    end

    entry --> node & go & ttyd
    node -->|"rewrite /foo → /api/foo<br/>inject X-Hive-Internal"| go
    node -->|"/terminal (ws)"| ttyd
    go --- gov & mgr & dash & mitm & infer & hb & tok & traj
    ttyd -->|attach| mgr
```

| Port | Bound | Purpose |
|-----:|-------|---------|
| **3001** | node proxy | Public dashboard front door (auth, path-rewrite, SSE + ws passthrough) |
| **3002** | Go binary | Internal JSON/SSE API (`/api/*`, `/metrics`) |
| **7681** | ttyd | Web terminal onto agent tmux sessions |
| 18443 | Go (loopback) | MITM GitHub proxy — all agent egress redirected here by iptables |
| 18444 | Go (loopback) | Inference translator (Anthropic ↔ OpenAI reroute for gateway backends) |

Agents run as **tmux sessions** named `hive-<agent>`, one per agent, optionally
under per-agent OS users for UID isolation.

---

## 3. The governor loop — from queue depth to a kick

The governor is a queue-depth scheduler. Each eval cycle it enumerates
actionable GitHub work, picks a **mode** from the issue count, derives each
agent's **cadence** from that mode, and returns the agents that are due — which
the scheduler turns into kick messages the agent manager types into each tmux
session.

```mermaid
flowchart TB
    tick["Eval tick<br/>(every eval_interval_s, e.g. 300s)"]
    enum["EnumerateActionable()<br/>→ open issues / PRs / hold"]
    pipe["Deterministic pipeline<br/>(§4) pre-processes the work"]
    mode{"computeMode(issues)<br/>first threshold wins"}
    cad["updateCadences()<br/>per-agent interval for this mode"]
    due["agentsDueForKick()<br/>now − lastKick ≥ interval"]
    build["scheduler.BuildKickMessages()"]
    send["manager.SendKick()<br/>type work order into tmux"]

    tick --> enum --> pipe --> mode
    mode -->|"> surge"| SURGE
    mode -->|"> busy"| BUSY
    mode -->|"> quiet"| QUIET
    mode -->|else| IDLE
    SURGE & BUSY & QUIET & IDLE --> cad --> due --> build --> send
    send -.->|RecordKick| tick
```

**Modes** (thresholds are config/pack-driven; defaults shown):

| Mode | Trigger (open actionable issues) | Meaning |
|------|----------------------------------|---------|
| `IDLE`  | ≤ quiet threshold (0) | Nothing pressing; agents on slow cadence |
| `QUIET` | > quiet (2) | Normal load |
| `BUSY`  | > busy (10) | High load; faster cadences |
| `SURGE` | > surge (20) | Critical; fastest cadences, some agents may pause to focus fleet |

A **kick** is a work order typed into the agent's CLI prompt. If the agent has
`clear_on_kick`, the manager sends `/clear` first so each kick starts from a
clean context. A **7-day rolling token budget** gates kicks: at 90% it warns; on
exhaustion it suppresses kicks for all but explicitly-exempt agents.

---

A kick the hive or the agent refuses is explained in [Kick refusals](kick-refusals.md).

## 4. The deterministic pipeline

Before any agent is kicked, `run-pipeline.sh` runs the `pre-kick` stages defined
in `hive-project.yaml`, topologically sorted by their declared dependencies. Each
stage is a shell script that writes a JSON artifact other stages and agents
consume — so an agent is handed pre-filtered, pre-classified, merge-gated work.
For a script-by-script index of this layer, see [`../../bin/README.md`](../../bin/README.md).

```mermaid
flowchart LR
    enum["enumerate-actionable.sh<br/>→ actionable.json"]
    classify["issue-classifier.sh<br/>tier · model · lane"]
    cluster["pr-cluster-detector.sh"]
    arch["architecture-detector.sh"]
    gate["merge-gate.sh<br/>→ merge-eligible.json"]
    conflict["conflict-sweeper.sh"]
    copilot["copilot-comment-checker.sh"]

    enum --> classify --> cluster
    classify --> arch
    enum --> gate --> conflict
    enum --> copilot

    classify -.consumed by.-> scanner((scanner /<br/>architect))
    gate -.only PRs here<br/>are mergeable.-> scanner
```

- **Classification** (also mirrored in Go, `pkg/classify`) tags each issue with a
  complexity **tier** (Simple/Medium/Complex → haiku/sonnet/opus), a **lane**
  (which agent owns it), and a cluster key for bundling related work.
- **Merge-gating** produces `merge-eligible.json`; agents may merge **only** PRs
  on that list (required CI green — ignoring Playwright/Tide/visual checks — not
  draft, and either AI-authored or community-authored with an approving review).
- **Enforcement** is the always-on `gh` wrapper (`/usr/local/bin/gh`): it injects
  the scoped App token and blocks writes that exceed the agent's permission
  tier — the shell-level twin of the network-level MITM proxy (§6).

---

## Archetypes for long-running work

<details>
<summary>Optional advanced branch: long-running stages, receipts, and convergence contracts</summary>

The numbered walkthrough continues at [Layered guardrails](#5-layered-guardrails-defense-in-depth).
This branch is for implementers of stage-based work, not first-time operators.

Long-running runs use the settled archetype vocabulary recorded in
[#7620](https://github.com/hivecommons/hive/issues/7620) and implemented through
the #8290 runs work. The names describe roles in the existing architecture, not
new machinery: the receipt schema, adapter, effect, and proof contract have
landed, so these terms are now the design record rather than provisional labels.

**Oracle** is the source-of-truth observer for actionable work. In Hive that is
the `pkg/worksource` seam: it normalizes GitHub issues, Linear/Jira items, and
run-stage work into source-neutral records with stable keys and current state.

**Generator** is the stage-specific producer of proposed artifacts: a spec,
plan, implementation wave, audit finding, or other output that can be reviewed.
The generator is usually an agent or external workflow runner; its Hive-side
package mapping is `pkg/outputschema`, where stage receipts and artifact records
describe what the producer emitted. Hive records the stage and generation on the
run lease rather than giving the generator a separate store.

**Executor** is the mutation boundary that applies one authorized external
effect. `pkg/convergence/mutation.Executor` binds the durable claim ledger and
operation journal around that effect so retries and reassignments are fenced or
recorded according to the resolved convergence mode. Every external write of
the process goes through the claim ledger (`claims.json` in the mutation state
directory), so its cost is bounded
([#26208](https://github.com/hivecommons/hive/issues/26208)): the file is
re-read only when another writer changed it (size, modification time and
inode), Released entries leave it an hour after their window ended, and at most
4096 entries are kept, oldest Released first. Pruning never reuses an epoch:
the highest epoch a pruned entry carried is persisted as `epoch_floor`, and a
key with no entry is acquired above it. ActiveMutation and Waiting entries are
never pruned. A ledger call that takes 5 seconds or longer, its wait for the
ledger included, logs `mutation claim ledger is slow: external writes are
queueing on it` (at most once a minute), and `GET /api/health` carries the
ledger's load as `mutation_ledger`.

**Gate** is the admission decision. `pkg/convergence.Evaluate` turns an
authoritative observation into a tri-state decision (`True`, `False`, or
`Unknown`) before a stage advances or a mutation is allowed. Proof and Outcome
are Gate inputs rather than peer archetypes: `pkg/convergence/proof` supplies
bounded receipts for declared predicates, and `pkg/convergence/outcome` is the
staged ledger that will compare predicted decisions with observed results once
it is wired.

| Run stage | Oracle | Generator | Gate inputs | Executor |
| --- | --- | --- | --- | --- |
| Spec | `pkg/worksource` identifies the run item and current stage. | Spec interview or external workflow emits the spec artifact. | Admission reads stage/generation state; missing or stale evidence is `Unknown`. | None unless the approved spec records an external effect. |
| Plan | `pkg/worksource` exposes the same run key with `Stage=plan`. | Planner emits a revisioned plan, allowed scope, effects, and assumptions. | Proof receipts and outcome observations bind the plan revision and approved scope. | Mutation executor journals any approved issue/comment/metadata effects. |
| Implement | `pkg/worksource` exposes `Stage=implement` for the lease generation. | Agent or external runner performs an implementation or report-only campaign. | Gate evaluates proof and outcome evidence before publication or stage completion. | Mutation executor applies authorized effects; a report-only audit campaign may exercise the path without opening a PR. |

</details>

---

## 5. Layered guardrails (defense in depth)

An agent's permissions are enforced at three independent layers, all keyed off
the same per-agent **mode** (`ADVISORY` → `ISSUES_ONLY` → `ISSUES_AND_PRS` →
`ISSUES_PRS_MERGE`) that the ACMM level assigns. A bug in one layer is caught by
the next.

```mermaid
flowchart TB
    agent["AI agent (tmux session)"]

    subgraph l1["1 · CLI tool deny"]
        tools["--deny-tool / --disallowed-tools<br/>gated by agent mode at launch"]
    end
    subgraph l2["2 · Scoped credentials"]
        token["Per-agent GitHub App token<br/>least-privilege by trust tier<br/>(0600, per-UID)"]
    end
    subgraph l3["3 · MITM network proxy :18443"]
        rules["(method, path) → MinMode<br/>first-match-wins · repo allowlist"]
    end

    agent --> l1 --> l2 --> l3 --> ghapi["api.github.com"]

    traj["Trajectory reviewer"] -. "periodically reads transcript vs. intent;<br/>pauses agent on drift (fails open)" .-> agent
```

**MITM proxy rule table** (first match wins; a write below its `MinMode` gets a
`403 X-Hive-Proxy-Blocked`):

| Request | Minimum mode required |
|---------|-----------------------|
| `PUT …/pulls/{n}/merge` | `ISSUES_PRS_MERGE` |
| `POST …/pulls`, `PATCH …/pulls/{n}`, reviews, `git-receive-pack`, ref writes | `ISSUES_AND_PRS` |
| `POST/PATCH …/issues`, issue comments, labels | `ISSUES_ONLY` |
| GraphQL mutations | `ISSUES_ONLY` |
| all `GET`/`HEAD`, fetch, GraphQL queries | `ADVISORY` |

Agent **identity** is derived from the connection's owning UID (`/proc/net/tcp`
→ UID → agent name), and the agent's mode is read from a hot-reloadable file
`/tmp/.hive-mode-<agent>`. A **repo allowlist** additionally blocks writes to any
repo outside the configured set. Only `api.github.com` is inspected; `github.com`
(OAuth, git smart-HTTP) is tunneled opaquely.

### Structural dependency ratchets

Some guardrails are intentionally mechanical ratchets rather than immediate
decomposition work. `internal/testutil/sleep_ratchet_test.go` prevents fixed
test sleeps from regrowing, and
`internal/testutil/dashboard_import_ratchet_test.go` does the same for
`pkg/dashboard` coupling: it scans the top-level dashboard package's non-test Go
files, collapses internal imports to `github.com/hivecommons/hive/pkg/<x>`, and
compares them to `internal/testutil/dashboard_import_allowlist.txt`. New
top-level `pkg/` dependencies must route through an existing seam or be added to
the allowlist with PR justification, while stale allowlist entries must be
removed so the dependency surface only shrinks.
`pkg/dashboard/shape_admission_test.go` ratchets the dashboard package root's
own shape the same way: it pins three frozen baselines — fields on the
`Server` struct, methods with a `Server` receiver, and non-test `.go` files
directly in the package root — so growth must either land in a
`pkg/dashboard/` subpackage or arrive as a visible entry in review: one file
per pull request under `pkg/dashboard/testdata/shape_admission.d/`, added to the
baselines by the test, so two growing pull requests never edit the same lines.
Extraction and shrinking only tighten the counts.
`pkg/github/shape_admission_test.go` ratchets the github package root's shape
the same way, on the counts its god-package history makes the risky ones:
fields on the `Client` struct, `Set*` methods with a `Client` receiver (the
configuration seam wired from `cmd/hive`), and non-test `.go` files directly
in the package root — so a new GitHub-facing subsystem must land in a
`pkg/github/` subpackage (the `automerge/` and `requestwatch/` pattern) or
arrive as a visible entry in review: one file per pull request under
`pkg/github/testdata/shape_admission.d/`, added to the baselines by the test,
so two growing pull requests never edit the same lines.
`internal/testutil/package_shape_ratchet_test.go` generalises those two
tests to the whole root module, so a package no longer gets a ratchet only
after a finding: every package with more than 50 non-test root files, or a
type with more than 50 methods, is gated on its root-file count and on the
methods and fields of each such type (`pkg/hub`'s `HubServer`, `pkg/config`'s
`Config`, …). The admitted shape is the sum of the package's own entries under
`testdata/shape_admission.d/`, starting from the `29366-baseline.txt` each
gated package received when the ratchet landed; a package that newly crosses
the floor fails until its shape is admitted by such an entry. Since
hivecommons/hive#29576 the package-size ratchet
(`scripts/check-go-package-size-ratchet.sh`, baseline
`.go-package-size-ratchet.txt`) caps the five packages already over 200
non-test root files — `pkg/dashboard`, `pkg/github`, `cmd/hive`, `pkg/hub`,
`pkg/config` — so for those five a `root-files +N` entry no longer admits
growth past the package's baseline entry in `.go-package-size-ratchet.txt`:
the entry still passes both gates while the package's count stays at or
under that line, and growth beyond it is not admissible at all; method and
field counts, and the root files of every package under the cap, keep the
entry path above.

---

## 6. ACMM — controlling agent autonomy

The **AI Codebase Maturity Model** connects a codebase's tests, coverage,
review practice, and security safeguards to agent autonomy. It is not a
mandatory progression or a rule that every work item must become a PR.
`DefaultAgentMode` supplies defaults; ACMM packs set explicit per-agent modes,
and narrower repository policy still applies. These modes set the guardrails
in §5. Raising the level is always a human decision.

```mermaid
flowchart LR
    L1["L1 Inception<br/>advisory only"]
    L2["L2 Advisory<br/>observe + report"]
    L3["L3 Quality-Gated<br/>quality opens PRs"]
    L4["L4 Security-Aware<br/>more agents file/PR"]
    L5["L5 Semi-Autonomous<br/>delivery PRs, hold gated"]
    L6["L6 Autonomous<br/>auto-merge switches on"]
    L1 --> L2 --> L3 --> L4 --> L5 --> L6
```

| Level | Name | Effect on agents |
|-------|------|------------------|
| L1 | Inception (Assisted) | Advisory beads + project inception only |
| L2 | Advisory (Instructed) | Workers observe and report beads; reviewer can post COMMENT-only reviews. No new issues, PRs, approvals, or merges |
| L3 | Quality-Gated (Measured) | `quality` opens PRs gated by literal `hold` about testing gaps, coverage, and CI health; others advisory. This measurement foundation is what earns automation at higher levels |
| L4 | Security-Aware (Adaptive) | Scanner and guide file issues; quality, ci-maintainer, and sec-check can open PRs gated by literal `hold`. Supervisor and brainstorm stay advisory; reviewer comments |
| L5 | Semi-Autonomous (Semi-Automated) | Delivery lanes propose issues and held PRs for human review; specialist lanes retain their narrower rights |
| L6 | Autonomous | Scanner gets merge capability; most delivery agents still propose PRs. Hive's separate auto-merge path can merge eligible PRs after checks/gates pass. Switching to L6 enables auto-merge for active repos, owners may toggle afterward, and cross-repo outreach remains held |

`supervisor` and `brainstorm` stay advisory. Reviewer never merges;
adjudicator never merges; dedupe remains recommendation-only. Telemetry and
operations are paused opt-ins at L5/L6 and never merge their own PRs.
Existing level holds are not automatically removed by a level change.
The full matrix is in
[`acmm-policy-matrix.md`](acmm-policy-matrix.md).

---

## 7. Beads — the work ledger

Each agent has a durable, git-backed JSON ledger (`bd` CLI) that lets agents
coordinate without a central queue. Beads are typed work items with priorities,
dependencies, and free-form metadata; agents scope their view with `--actor` and
pull ready work with `bd ready`.

```mermaid
flowchart LR
    gh["GitHub issue"] -->|scanner files| bead["Bead<br/>type · priority · actor<br/>external-ref · metadata · deps"]
    bead -->|"bd ready --actor X"| claim["Agent claims<br/>(status: in_progress)"]
    claim -->|opens PR| pr["Pull request"]
    pr -->|merged| close["bd close"]
    bead -.->|"dep add"| bead2["Blocking bead"]
    gov["Governor"] -.->|"Reload() each cycle"| bead
    gov -->|"route approved plan child"| routed["Routed copy in worker's store<br/>plan_route=approved · origin_bead"]
    routed -->|"bd ready --actor X"| claim
```

- **Types:** `bug · feature · task · epic · chore · decision · advisory`
- **Status:** `open · in_progress · blocked · done · closed`
- **Location:** `/data/beads/<agent>/beads.json` (+ archived `archive.jsonl`)
- **Plan children are routed, not hoisted.** `Decompose` creates an epic's
  children in the architect's store, where no worker's `bd ready` can see them.
  Once the plan is approved, the governor's plan-child sweep copies each
  `agent_suitable` child that is dependency-ready into an eligible worker's
  store (`plan_route=approved`, `origin_bead=<origin id>`), so that worker's
  own `bd ready --actor <name>` claims it. The origin child is marked
  `plan_routed_to` (idempotent), the copy is re-gated if the plan is rejected,
  and `/api/plans` counts the routed copy through `origin_bead` so the plan
  view shows progress across stores (hivecommons/hive#24362).
- Blocked writes and other findings land as `advisory` beads that the governor
  folds into its digest — the ledger is internal state, never mirrored to GitHub.

---

## 8. Hub & spoke

Every hive is a **spoke**; one hosted instance
([hive.hivecommons.dev](https://hive.hivecommons.dev)) runs as the **hub**. Both
are the same image (`HIVE_MODE=hub` selects the role). Spokes push a heartbeat;
the hub answers with callbacks — the control channel that works even for spokes
the hub can't reach directly (firewalled clusters).

```mermaid
sequenceDiagram
    participant S as Spoke (a hive)
    participant H as Hub (hive.hivecommons.dev)
    loop every 2 minutes
        S->>H: POST /api/heartbeat<br/>(id, org, repos, ACMM level,<br/>agent + governor summary, tokens, health)
        H-->>S: callbacks: upgrade-to-SHA ·<br/>GitHub-App config · banner ·<br/>visibility · switch-branch · authorized-users
    end
    Note over H: registry · leaderboard · fleet-stats
    H->>S: (reachable clusters) provision via kubectl
```

The hub also serves the public **registry**, cross-hive **leaderboard**, and the
**contributor** flow: community members donate compute to a spoke via **ClankeR**,
the contributor relay — starting rate-limited and auto-promoting through trust
tiers as tasks complete — their credentials never leave their machine.

---

## 9. Model backends & cost

Agents can run against Anthropic (Claude Code), GitHub Copilot, or any
OpenAI-compatible gateway (vLLM, llm-d, LiteLLM, named gateways). Gateway traffic
is routed through the in-process **inference translator** (:18444), which
reroutes Anthropic-shaped calls to OpenAI-shaped endpoints where needed.

**Cost** is a list-price estimate, not a billing feed: the token collector scans
each backend's **session JSONL** files (plus a live proxy sniff of Copilot's
usage block) and multiplies token counts by a dated per-model price table. This
feeds the dashboard's live cost, hourly spend, and per-agent/model attribution.
See [Token collection and usage tracking](token-tracking.md) for the data shape,
`/api/cost`, and hub `/api/saas/usage` rollups.

---

## 10. Dashboard & observability

```mermaid
flowchart LR
    browser["Browser"] -->|:3001| node["Node proxy"]
    node -->|:3002| api["Go dashboard API"]
    api -->|"GET /api/status"| status["Fleet + governor snapshot"]
    api -->|"GET /api/events (SSE)"| stream["Live push each eval cycle"]
    api -->|"GET /api/health · /livez"| probes["K8s probes"]
    node -->|"/terminal (ws)"| ttyd["ttyd :7681"]
```

- `/api/status` — full fleet + governor state (`BuildFrontendStatus`).
- Dashboard timestamps are sent as machine-readable UTC/RFC3339 fields where the
  UI needs absolute time (for example `governor.nextKickAt` and agent
  `nextKickAt`) and formatted in the browser through the shared display-timezone
  helper. Users can choose **Settings → Appearance → Display timezone**:
  browser local time (default), the hive server timezone from `/api/status`,
  UTC, or an IANA zone. **Time format** beside it picks the clock for every
  dashboard time: the browser locale (default), 12-hour, or 24-hour. Both are
  kept per browser in `localStorage`.
- **Settings → Appearance → Dashboard layout** picks one section at a
  time (default) or one long page, also per browser; see
  [One section at a time](dashboard.md#one-section-at-a-time).
- `/api/audit` — recent audit entries for read-write users: dashboard config changes, logins, GitHub App setup changes, and agent lifecycle events such as start, stop, launch failure, pause/resume/kick, add/remove, backend changes, and model changes. Entries are kept in memory and, when `/data` exists, appended to `/data/audit.jsonl` with lumberjack rotation (5 MB files, 3 backups, 90 days).
- The machine-readable dashboard API reference is [dashboard/openapi.json](../../dashboard/openapi.json).
- `/api/events` — Server-Sent Events; the dashboard is pushed a fresh snapshot on
  every eval cycle (and a lighter agent-only update on the fast poll).
- `/api/health`, `/api/health/deep`, `/api/livez` — readiness and liveness; the
  `livez` probe catches the "HTTP up but eval loop / heartbeat stalled" case.
- Notifications (`ntfy` / Slack / Discord) fire on budget warnings, SLA breaches,
  trajectory-drift pauses, and other governor events.
- Optional OpenTelemetry export is configured with an `otel:` block in
  `hive.yaml` and is off by default. When enabled, Hive exports OTLP/HTTP spans
  for governor eval cycles, agent kicks, and recorded lifecycle/PR events; agent spans use
  GenAI semantic convention attributes such as `gen_ai.system`,
  `gen_ai.request.model`, and token usage fields when that data is available,
  plus Hive attributes like `hive.agent`, `hive.lane`, `hive.acmm_level`, and
  `hive.governor.mode`.
- Log output is wrapped by `pkg/logscrub`, which redacts recognized GitHub token and JWT-like strings from messages and textual attributes (strings, errors, Stringers, TextAppenders, and TextMarshalers), resolving LogValuers and recursively scrubbing slog groups. See [Security notes](security.md) for guarantees and limits.
- Network exposure and TLS termination are documented in [Network and port requirements](network-requirements.md) and [TLS setup](tls-setup.md).
- `/terminal` is served by `ttyd`, which invokes `deploy/ttyd-tmux.sh` to attach to the selected `hive-<agent>` tmux session as the socket-owning UID. This is required when agents run under per-agent users and tmux rejects attaches from the proxy user.
- `deploy/hive-panes.sh` backs a read-only peer-observation workflow: it reads pluk JSONL logs from `/var/run/pluk/logs`, skips the calling agent, strips terminal escapes, and prints recent output without opening another agent's tmux socket. See [Agent peer-awareness logging](agent-logging.md) for the log format, attachment conditions, and retention.

---

## 11. End-to-end: an issue becomes a merged PR

Putting the pieces together for a single unit of work at L6.

```mermaid
flowchart TB
    issue["New GitHub issue"] --> enum["Governor enumerates it"]
    enum --> pipe["Pipeline: classify → lane → tier/model"]
    pipe --> bead["scanner files a bead"]
    bead --> kick["Governor kicks scanner<br/>(cadence for current mode)"]
    kick --> agent["Agent reads code, writes fix"]
    agent --> proxy{"MITM proxy:<br/>mode ≥ required?"}
    proxy -->|no| block["403 blocked → advisory bead"]
    proxy -->|yes| pr["Opens PR (scoped token)"]
    pr --> gate{"merge-gate:<br/>CI green + eligible?"}
    gate -->|no| wait["Wait / human review"]
    gate -->|yes| merge["Auto-merge on green (L6)"]
    merge --> close["bd close · governor re-evaluates"]
    agent -.-> traj["Trajectory review<br/>(drift → pause)"]
```

---

## Data stores at a glance

| Store | Path | Role |
|-------|------|------|
| Beads ledger | `/data/beads/<agent>/beads.json` | Per-agent work items (source of truth for tasks); see [SQLite state backend](../../examples/sqlite-state.md) for a single-machine alternative |
| Running config | `/data/hive.yaml.dashboard` (overlay) + `/data/hive.yaml.runtime`; seed `/etc/hive/hive.yaml` | Authoritative runtime config lives on the PVC; precedence is documented in [config layering](config-layering.md) |
| Pipeline outputs | `/var/run/hive-metrics/{actionable,merge-eligible,pipeline-run}.json` | Deterministic pre-kick artifacts |
| Knowledge graph | `/data/graph/knowledge.db` + `/data/vaults/` | Facts, primers, inception scaffolds |
| Secrets | `/secrets/gh-app-key.pem`, `/data/gh-user-token`, `/data/proxy-ca.pem` | GitHub App key, user token, MITM CA |
| Per-agent mode | `/tmp/.hive-mode-<agent>` | Hot-reloadable proxy enforcement mode; per-agent `gh` wrapper denials are configured with [restriction files](../../config/restrictions/README.md) |

---

*See also: [docs index](README.md) ·
[agent-configuration.md](agent-configuration.md) ·
[acmm-policy-matrix.md](acmm-policy-matrix.md) ·
[security-threat-model.md](security-threat-model.md) ·
[ADR index](adr/README.md) ·
[roadmap.md](roadmap.md) ·
[landscape.md](landscape.md) ·
[manual-provisioning.md](manual-provisioning.md) ·
[cross-cluster-migration.md](cross-cluster-migration.md) ·
[trajectory-review.md](trajectory-review.md) ·
[design/knowledge-system.md](design/knowledge-system.md)*
