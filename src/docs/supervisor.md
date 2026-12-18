# Supervisor Agent

Author: RawNuke

The supervisor agent is the hive's internal health-and-orchestration agent. It runs under the same agent machinery as the workers, but its policy keeps it in advisory, no-GitHub mode: it coordinates agents, reads beads and health state, and reports operator-facing status instead of writing code or acting on GitHub directly.

## What the supervisor does

On each governor kick, the supervisor follows its configured policy template and work order. In the built-in ACMM packs this means it:

- Monitors all configured agents for stalls, rate limits, login problems, and other anomalies.
- Reads agent health with `hive-status faults`, which reports a fault only for a `False` watchdog condition on an enabled, unpaused agent. It does not judge health from bead activity or parse `/data/hive-state.json`.
- Reports faults through the advisory beads hive writes for it: one per fault, titled `<agent> <Condition>=False` and kept per agent, refreshed while the fault holds and closed when it clears ([#20445](https://github.com/hivecommons/hive/pull/20445)). The supervisor writes no fault bead itself, because `bd create` matches titles by their letters only and would fold `scanner-2 Ready=False` and `scanner-3 Ready=False` into one bead ([#20373](https://github.com/hivecommons/hive/issues/20373)). Hive writes these beads only into the store of the agent named `supervisor`, or else the first agent with `bead_role: supervisor`, so give the agent running this policy one of those. It does not kick agents: the governor does that on each agent's cadence.
- Reads at most the 20 open fault-shaped beads confirmed least recently (`bd list --status=open --sort seen --brief`, filtered to `<agent> <Condition>=False` titles before the cap so delegation beads cannot fill the slice), and with `bd close` closes only fault-shaped beads (`<agent> <Condition>=False`) whose fault `hive-status faults` no longer prints. It never closes a delegation bead or a fault still printed, and closes nothing when `hive-status` fails or prints nothing. Then it ends the turn with a short reply.
- Coordinates agent lanes so duplicate or conflicting work is surfaced early.
- Delegates code, issue, pull request, and repository analysis to specialist agents, using beads as the only channel.
- Produces sweep reports and health assessments for the dashboard/operator.

The supervisor is an orchestrator, not a fixer. Its policy forbids forge interaction, including issue and pull request reads, API calls, `gh`, and forge relays on GitHub, Forgejo, or other forges.

## Supervisor vs. governor

The governor and supervisor are different layers:

| Layer | Component | What it does |
|-------|-----------|--------------|
| Scheduler | Governor (Go binary) | Evaluates queue depth on a timer. Selects idle, quiet, busy, or surge mode. Applies configured agent cadences, including `pause` and time-of-day/cron cadence objects. Controls *when* agents are kicked. |
| Orchestrator | Supervisor (AI agent) | Reviews agent health with `hive-status faults`, detects stalls, coordinates lane boundaries, and routes work to specialist agents. Controls *what operational guidance* agents receive. |

The governor can kick the supervisor like any other enabled agent. In the ACMM packs, the supervisor then performs a health sweep and reports what it finds. The governor, not the supervisor, kicks the workers. Agents have no kick route: `POST /api/kick/{agent}` is owner-only, because a kick types text into the target agent's CLI ([#6557](https://github.com/hivecommons/hive/issues/6557)), so the supervisor policy tells it not to look for one ([#19891](https://github.com/hivecommons/hive/issues/19891)).

## When to enable the supervisor

Enable the supervisor for multi-agent deployments where agents have overlapping responsibilities or where operators are not continuously watching the dashboard. It helps detect stalled sessions, rate limits, stale beads, and duplicate work.

A small hive can run without it when one or two simple agents are watched manually. Keeping it enabled costs one extra agent session and model usage, but gives the system a dedicated health sweep lane.

### Cadence and budget considerations

Supervisor cadence is configuration-driven:

- `hive.yaml.example` defines a supervisor agent, but its sample governor table does not assign supervisor cadences.
- Built-in ACMM packs set supervisor cadences. L2 through L5 use `5m` in all four modes (idle, quiet, busy, and surge); L6 pauses the supervisor in all four modes.
- Cadences may be plain intervals, `pause`/`off`, or the time-of-day and cron cadence objects supported by the governor.

At each eligible check, the governor skips the supervisor kick if the fault set matches the last delivered scheduled kick and less than six hours have passed. It reports that skip under `agents_skipped`. A new or cleared fault, or six hours since the last delivered scheduled kick, lets the kick proceed at the next eligible check. Manual kicks are not gated by the fault set.

## `bead_role: supervisor` vs. `bead_role: worker`

The `bead_role` field controls how the dashboard partitions and sorts agent beads:

| Field | Value | Dashboard/config effect |
|-------|-------|-------------------------|
| `bead_role` | `supervisor` | `GetSortOrder()` defaults to `0` when no explicit `sort_order` is set; supervisor beads are grouped as supervisor beads. |
| `bead_role` | `worker` | `GetSortOrder()` defaults to `100` when no explicit `sort_order` is set; worker beads are grouped as worker beads. |

Known-agent defaults also populate metadata. For the built-in `supervisor` agent, the code default is `bead_role: supervisor` and `sort_order: 10`; `hive.yaml.example` also sets `sort_order: 10`. Explicit `sort_order` always wins.

## Policy modes: `supervisor-nogithub.md` and `supervisor-advisory.md`

Two supervisor policy files exist:

- `src/policies/supervisor-nogithub.md`
- `src/policies/supervisor-advisory.md`

They currently contain the same no-forge advisory rules. The built-in ACMM pack files (`src/pkg/config/packs/level-2.yaml` through `level-6.yaml`) use `supervisor-nogithub.md` for the supervisor. Older documentation may still mention `supervisor-advisory.md`; the current pack source is authoritative.

Both templates enforce:

- No forge interaction: no `gh`, forge relays, API calls, or issue/PR reads.
- Internal orchestration only: monitor health, read beads, and coordinate the pipeline. The supervisor reports; the governor kicks.
- No kicking: no dashboard kick API, `hive` binary, `pluk-send`, or tmux. A stale or stuck agent goes into one advisory bead with the agent name and the evidence.
- No beads with an `--external-ref`, so no forge item references such as `gh-*` or Forgejo items.
- Delegation of analysis and code actions to specialist agents, with beads as the only channel for it.
- One bounded pass: `hive-status faults`, no fault beads of its own and at most 5 new beads in all, the 20 open beads confirmed least recently, and a reply of at most 6 lines with no tool call. The policy names every command the supervisor may run and forbids the process list, `/proc` and the file system.

The ACMM mode remains advisory for the supervisor at every level. `${GH_AUTH}` is only injected for measured, hold-gated, and full templates, so the supervisor does not receive GitHub credentials through the policy template path.

## How the supervisor interacts with other agents

The supervisor checks agent health with `hive-status faults` (and `hive-status agents --json` for one agent's detail), not bead activity: many agents are disabled or idle on purpose and write no beads. Cumulative counters such as `restart_count` and `turn_loss` are not faults. If `hive-status` exits non-zero, the supervisor writes no health bead, says so in its reply, and does not look for another source such as `/data/hive-state.json`. When it finds a problem, it records it in an advisory bead and does nothing further for that agent. It does not kick, restart, or type into another agent's session.

The supervisor never restarts agents, at any ACMM level. It stays no-GitHub and delegates code or repository actions; runtime restart behavior is controlled by agent configuration such as `restart_strategy`, not by GitHub access.

## Configuration reference

The supervisor entry in `hive.yaml.example` is:

```yaml
agents:
  supervisor:
    enabled: true
    backend: claude
    model: claude-sonnet-4-6
    beads_dir: /data/beads/supervisor
    clear_on_kick: true
    display_name: Supervisor
    description: Orchestrates all agents — sweeps, enforces cadence, monitors health
    sort_order: 10
    bead_role: supervisor
```

ACMM packs may override these values. For example, the pack definitions define `backend: copilot` (though the effective backend is subject to the allow/deny fallback), `kick_template: supervisor-nogithub.md`, `clear_on_kick: false`, and level-specific `stale_timeout` values.

## What to read next

- **[Agent Configuration](agent-configuration.md)** — every agent field, methods, model pinning, cadences, and ACMM packs.
- **[ACMM Policy Matrix](acmm-policy-matrix.md)** — the full per-level, per-agent policy table.
- **[Architecture](architecture.md)** — the process model, governor loop, and how the supervisor drives agents.
- **[Dashboard route and health checks](health-checks.md)** — listener probes and alert behavior for stuck sessions and restart loops.
