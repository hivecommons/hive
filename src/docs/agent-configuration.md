# Agent Configuration

A hive **agent** is an AI worker. Hive keeps its coding-tool session alive, sends it a work prompt (a **kick**) on a schedule (a **cadence**), and watches for stalls, rate limits, and expired logins. Its configuration chooses the engine, model, and allowed behavior.

Start with a name, backend (the engine's configuration ID), and model. A **pin** prevents automatic engine/model changes; **beads** are local work records; a **lane** groups matching work. **tmux** is the terminal-session manager Hive uses. **ACMM** selects a policy-level roster and human gates; configuration here does not replace the [ACMM policy](acmm-policy-matrix.md).

For labels that route or gate agent work, see [Hive Labels and Control Signals](labels-and-control-signals.md).

## The smallest agent that works

Before trying this, you need an operator account on a running hive, an installed and authenticated backend, and repository access configured for that hive. This example uses Copilot; importing YAML does not supply a subscription or log it in.

```yaml
agents:
  scanner:
    backend: copilot
    model: claude-sonnet-4-6
```


For the portable agent definition YAML format, see [`../AGENT-DEFINITION.md`](../AGENT-DEFINITION.md). For a complete portable `AgentDefinition` that exercises advanced display, channel, tool, and connection fields, see [`../examples/agents/customized-agent.yaml`](../examples/agents/customized-agent.yaml).

That is a complete, valid agent. Defaults fill in the rest at load time:

- `enabled: true` (unless you explicitly write `enabled: false`)
- `clear_on_kick: true` — the session context is cleared before each kick
- `id` and `role` default to the agent's name (`scanner`)
- `bead_role: worker`, `beads_dir: /data/beads/scanner`
- Well-known names (`scanner`, `ci-maintainer`, `architect`, `supervisor`, `sec-check`, `quality`, `guide`, `strategist`, `experimenter`, `outreach`, `telemetry`, `operations`) also get a default emoji, color, aliases, and lane keywords, so a bare `scanner:` entry already shows up in the dashboard as 🔍 with sensible triage keywords.

You almost never write a full roster by hand: applying an ACMM level (below) generates one for you, and the dashboard edits it live.

**Where to put it and how to check it:**

- **Existing hive:** use the dashboard's agent controls or import a portable definition. Do not paste this snake_case `agents:` entry into the portable import dialog; the formats differ. Do not overwrite an existing `scanner` entry to try the example.
- **New file-based deployment:** merge the entry under `agents:` in the Hive configuration that deployment loads (`--config`/`HIVE_CONFIG`; container default `/etc/hive/hive.yaml`). Before starting it on real repositories, review its permissions and cadence; add `enabled: false` if you want to configure it before allowing startup.
- Apply file changes through that deployment's normal reload/restart process. Check the dashboard roster for the name and effective backend/model, then the agent session for successful login and the next kick. A saved entry alone does not establish a working backend. Use the dashboard to disable a trial agent afterward.

The [ownership table](#where-configuration-lives) below explains why editing a mounted seed may not change an already-running hive.

| Next task | Read |
| --- | --- |
| Choose what it may do | [Behavior](#behavior--what-it-may-do-and-when); permissions remain subject to the ACMM policy and hold gates |
| Change when it receives work | [Cadences and the governor](#cadences-and-the-governor); pausing a cadence is not disabling an agent |
| Change its model or engine | [Atomic backend/model changes](#changing-backend-and-model-together-use-the-atomic-endpoint); update both together to avoid an invalid pairing |
| Understand a surprising work choice | [Explain mode](#explain-mode-debugging-agent-behaviour) before changing permissions or removing gates |
| Keep a definition linked to its source | [Live-linked definitions](#live-linked-agent-definitions-definition_source); a linked refresh can replace definition-owned fields, but not operator lifecycle state |

The formal-verification quality-lane opt-in (`quality.formal`), long-running run checkpoint policy (`runs.checkpoints`, `runs.wait_timeout_seconds`, `runs.wait_severity`), and the persona learning opt-in (`persona.learning.enabled`, see [hosted-hub.md](hosted-hub.md#persona-learning-default-off)) also live in the dashboard under Settings -> Features.

In Go, `agents:` and the other runtime-owned blocks (`backends`, `providers`, `tool_approval`, `agent_sandbox`, `turn`, `repeat_failure`, and the `governor.{watchdog,litellm,vllm,llm-d,bob,trajectory,kick_limits,gateways,rotation,provider_budget}` keys) are grouped under `config.AgentRuntimeConfig` / `config.AgentRuntimeGovernorConfig` in `crux/config/agent_config.go`, aliased by `pkg/config` — the configuration surface of the Crux agent runtime ([#13536](https://github.com/hivecommons/hive/issues/13536)). The grouping does not change where anything is written in `hive.yaml`; see [Agent-runtime blocks](operator-reference.md#agent-runtime-blocks-configagentruntimeconfig).

## Where configuration lives

**Use the dashboard for settings you own.** Hive saves them on persistent storage (a disk volume that survives container replacement). Do not edit `/data/hive.yaml.runtime` by hand. A *seed* is starting configuration, not necessarily the file that wins at the next boot.

### Boot input: first boot versus restart

These are the container entrypoint paths; a directly launched binary uses the configuration path passed to it. A Kubernetes **ConfigMap** supplies seed text; a **PVC** supplies the persistent disk; an **init container** performs setup before Hive starts.

| Deployment | No persisted runtime file (first boot/reprovision) | Runtime file already exists (later boot) |
| --- | --- | --- |
| Kubernetes | The init container seeds `/etc/hive/hive.yaml` from the ConfigMap. The entrypoint merges an existing `/data/hive.yaml.dashboard` over that seed, then writes `/data/hive.yaml.runtime`. | The entrypoint boots from nonempty `/data/hive.yaml.runtime` (legacy `hive.yaml.bak` fallback). It does **not** re-merge the ConfigMap seed. |
| Docker, Podman, LXC | The mounted configuration seeds `/data/hive.yaml.runtime`. | The entrypoint restores runtime configuration over the config path, or reads the runtime file directly when the mount is read-only. There is no Kubernetes dashboard-overlay boot merge. |

During the Kubernetes **seed-plus-overlay fallback** only:

| Setting | Winner |
| --- | --- |
| Ordinary dashboard settings | Overlay over seed |
| `acmm_level` | Overlay when present; seed is a fallback, not an unconditional platform override |
| `hub.is_public` | Seed when set; the hosting hub can also reassert publication policy by heartbeat |
| GitHub App credentials | Overlay, except a real installed App in the seed is protected against a placeholder overlay wiping it |
| `review` and `agent_sandbox` blocks | Overlay when it carries the block (adopted whole, on boot and on every reload that starts from the seed); the seed is the fallback only when the overlay has none |
| `variables.security` | Seed only. The overlay's `variables` block is never adopted |

For example, changing `acmm_level` in the ConfigMap of a hive with a runtime file will not apply a new pack on restart. Use the dashboard's pack controls or the hosting hub's supported controls instead. Public-hosting policy remains the hosting administrator's responsibility, not an arbitrary agent setting.

### Saved settings and secrets

| Path | Purpose |
| --- | --- |
| `/data/hive.yaml.dashboard` | Dashboard changes on Kubernetes; an overlay means saved changes layered over starting configuration. |
| `/data/agent-configs/<name>.yaml` | Dashboard-managed, imported, and pack-generated per-agent entries, merged over the agent map at load time. Use dashboard controls rather than racing file synchronization. |
| `/data/hive.yaml.runtime` | Persisted effective runtime configuration, rewritten by saves and used as a later boot input. Never hand-edit it. |
| `/data/policies/agents/` | Kick templates and per-agent policy Markdown. |

For environment overrides, ownership diagnostics, and detailed exceptions, see [Spoke configuration layering](config-layering.md). In particular, `/etc/hive/config.env` and per-agent overlays can affect the final loaded values after boot input selection.

- **Secrets never enter YAML.** `hive.yaml` stores only env var *names* (`api_key_env`) and key file *paths* (`api_key_file`, `governor.backup.key_file`) — never key values. Values live in `/data/secrets/` (dashboard-entered) or `/secrets/` (Kubernetes Secret mounts). Because `Config.Save()` writes the whole config back to disk, a key value in YAML would be persisted in plaintext — so the code refuses the pattern entirely.

## Anatomy of an agent

Every field below exists in the config schema today. Grouped by what it does:

### Identity — how the agent appears

```yaml
agents:
  scanner:
    display_name: scanner        # dashboard label (defaults to the YAML key)
    description: "Triages issues and opens PRs gated by `hold`."
    emoji: "🔍"                  # dashboard badge
    color: "#3498db"             # dashboard accent color
    role: scanner                # behavioral role; defaults to the agent name
    queue_effect: produces       # produces | resolves | gates; defaults per agent (see "Queue categories")
    sort_order: 20               # dashboard ordering (supervisors default to 0, others 100)
    aliases: [sc]                # short names accepted in dispatch/commands
    bob:
      session_label: hive-scanner # bob backend only: overrides governor.bob.session_prefix + name
```

`agents.<name>.bob.session_label` gives a bob-backed agent a Bob session label
without renaming the agent. If it is unset, `governor.bob.session_prefix` can
prefix every bob agent (for example `hive-` makes `scanner` report as
`hive-scanner`). Hive passes the label to Bob as `--instance-id` and exports it
to the bob pane as `HIVE_BOB_SESSION_LABEL`; `HIVE_AGENT`,
`HIVE_AGENT_DISPLAY_NAME`, tmux session, workdir, beads directory, claims, token
buckets, and Hive token attribution stay keyed to the real agent name. Labels
may contain up to 64 ASCII letters, digits, `-`, `_`, or `.` characters.

Renaming agents is a migration, not a display-only change. The YAML key is the
agent identity: changing it splits tmux session/socket names,
`/data/agents/<name>`, `/data/logs/kicks/<name>`, default `/data/beads/<name>`,
claim holders, dashboard/token buckets, hub heartbeat names, and defaults that
literally use the agent name. Prefer `display_name` for dashboard presentation
and Bob `session_label` / `session_prefix` for Bobalytics tagging.

The legacy flat `bob_display_name` spelling is still accepted as an alias for
older overlays, but new configs should use `bob.session_label`.

### Engine — what powers it

```yaml
    backend: copilot             # the method: claude | copilot | goose | codex | pi |
                                 #   bob | aider | omp | openhands | omnigent, or an inference backend:
                                 #   vllm | llm-d | litellm | watsonx | named gateway
    model: claude-sonnet-4-6     # model id for that method
    reasoning_effort: high       # reasoning effort, for methods that have one:
                                 #   codex (minimal|low|medium|high|xhigh, passed
                                 #   as -c model_reasoning_effort), agy
                                 #   (low|medium|high, passed as --effort), claude
                                 #   (low|medium|high|xhigh|max, passed as --effort),
                                 #   omp (per selected model; passed as --thinking),
                                 #   litellm (per selected model; sent as
                                 #   reasoning_effort on each gateway request),
                                 #   and copilot (per selected concrete model;
                                 #   passed as --reasoning-effort; none for auto).
                                 #   Omit for the method's own default.
    cli_pinned: true             # pin the CLI so nothing auto-switches it
    launch_cmd: "/usr/bin/copilot --allow-all --model claude-sonnet-4-6"
                                 # explicit launch command (optional — hive builds
                                 #   one from backend + model + mode when omitted).
                                 #   Must launch the CLI named by `backend`; see
                                 #   "launch_cmd and backend" below.
    agent_spec: /data/agent-specs/reviewer
                                 # optional BYO-agent spec file or directory.
                                 #   When set, Hive loads agent.yaml/spec.yaml
                                 #   and applies its backend, model, mode,
                                 #   launch_cmd, prompt, tools, and skills at launch.
```

The dashboard API can update this field through [`POST /api/effort/{agent}/{effort}`](api-reference/agents-and-controls.md).

The dashboard shows a reasoning-effort dropdown next to the model picker for every method that has an effort control (`codex`, `agy`, `claude`, `omp`, `litellm`, and `copilot`). The value is validated at set time against the method's own set, so a `codex`-only level such as `minimal` is refused for a `claude` agent rather than stored and dropped at launch. For `omp`, the dropdown is per selected model: Hive reads `omp models --json` and uses that model's `thinking` levels, hiding the control for models that report no thinking support. For `litellm`, the dropdown is also per selected model: Hive reads the gateway's `/model/info` and offers the dropdown for models whose `supported_openai_params` include `reasoning_effort` (or that list `reasoning_effort_levels`), using the advertised `reasoning_effort_levels` or `low`, `medium` and `high` when that list is empty. The chosen value is sent as `reasoning_effort` on each of that agent's gateway requests, so two agents on the same gateway model can run at different efforts ([#21416](https://github.com/hivecommons/hive/issues/21416)); other models keep the current UI with no dropdown. For `copilot`, the dropdown is per selected concrete model too: Hive keeps the `supportedReasoningEfforts` and `defaultReasoningEffort` the Copilot SDK catalog reports for each model, offers exactly those levels (not Claude Code's), labels `default` with the model's advertised default, and launches the next session with `--reasoning-effort <level>`. The effort only applies to a new session, so setting it restarts the agent. `auto`, shown as **Copilot Fusion (Auto)**, has no effort dropdown: Fusion picks the model per task, and the Fusion tier and Auto routing profile are separate Copilot settings, not reasoning efforts. Switching a `copilot` agent to a model that does not offer its stored effort (or to Fusion (Auto)) clears the effort and says so in the response warning. A backend override that moves an agent configured for another method onto `copilot` does not carry that method's effort, so the session runs at the model's own default. When the CLI catalog has not been discovered yet, setting an effort is refused with that reason rather than stored unverified ([#23087](https://github.com/hivecommons/hive/issues/23087)). Picking `default` clears the stored value; for `claude` and `omp` that means no effort flag at all and the CLI's own default, and for `litellm` it omits `reasoning_effort` so the gateway's default applies. The dropdown persists through the same path as the model picker (`hive.yaml` plus the per-agent overlay under `agents_dir`), which is the durable path on a hosted spoke: a hand edit of the agent's file is reverted by the next sync, the dashboard write is not. Each dropdown change is recorded in the audit trail as `set_reasoning_effort` with the new value, like the other per-agent setting changes. The effort the agent was actually launched with is what the run rows and the `- hive:` PR trailer report, so a `claude` agent at `xhigh` shows `effort=xhigh` there and an agent with no stored effort shows none.

**agy Orchestrator planner and executor.** An `agy` Orchestrator model id (`gemini-pro-orchestrator`, `gemini-pro-orchestrator-neon`, `gemini-pro-orchestrator-argon`) runs a planner model and an executor model, each with its own effort. In agy 1.5.30 these are not CLI options: they are saved agy settings, chosen with `/model` inside agy (pick the Planner, then press Tab for the Executor, agy 1.5.14 and later) or in the Antigravity app, and stored under `~/.gemini/antigravity-cli/`. That directory is bridged from every per-agent HOME to the shared `/data/home` copy (see [Per-agent homes: what is shared and what is private](#per-agent-homes-what-is-shared-and-what-is-private)), so the saved planner and executor are shared fleet-wide by default: a `/model` change made as any agent applies to every `agy` agent on the hive. Hive has no planner or executor setting of its own, because agy exposes no flag for them. To change them, run `agy` (as any agent, or as the shared `/data/home` user) and use `/model` there. The hive records the saved pair on the attribution trailer (`orchestrator_planner`, `orchestrator_executor` and their efforts; a literal `unknown` when the pair could not be read, never a guess) and shows it in model stats as `Orchestrator (<planner> planner, <executor> executor)`, so `Neon + Hydrogen` and `Opus + Sonnet` runs are counted separately ([#23594](https://github.com/hivecommons/hive/pull/23594)). For review independence an Orchestrator run's families are its planner's and executor's families when both are recorded: a Claude planner or executor makes a Claude reviewer same-family, and the run counts as Gemini only when both members are Gemini. With no recorded pair the family is `unknown` (never `gemini`), because the saved planner or executor may be a different vendor's model ([#23588](https://github.com/hivecommons/hive/pull/23588)).

#### Claude setup-token

For `backend: claude`, an operator can use a long-lived token instead of the
dashboard sign-in. Run `claude setup-token` interactively as the licensed
operator and complete the prompts. The resulting token lasts about a year and
is inference-only; it is not a general-purpose account credential. See
[Claude Code authentication](https://code.claude.com/docs/en/authentication).

Supply it to the Hive process as the secret `HIVE_CLAUDE_OAUTH_TOKEN`, or mount
it in a secret file readable by Hive. Set `HIVE_CLAUDE_OAUTH_TOKEN_FILE` to
that file's path, or use the default `/secrets/claude-oauth-token`. The
non-empty environment variable wins over the file. Do not put the token in
`hive.yaml`, shell history, logs, issues, or agent panes.

Hive passes the token to Claude agents as `CLAUDE_CODE_OAUTH_TOKEN` at launch,
even when a credentials file exists. It takes precedence over dashboard sign-in;
signing in again on the dashboard does not replace it. Each agent retains its
own Claude home and private state; sharing the token does not require sharing
the whole home. Without an operator token, dashboard sign-in works as before.

To see which mode is live, read `GET /api/claude-auth/status` or the admin MCP
`claude_auth_status` tool: `mode` is `long-lived token` or `dashboard sign-in`.
Neither shows the token or any part of it. When Claude answers 401 to the
long-lived token, Hive reports `Claude token rejected: generate a new one with
claude setup-token` rather than asking for `/login`. The token cannot read the
Claude usage API, so Claude usage headroom reads as unknown in this mode.

To replace an expired or revoked token, run `claude setup-token` again, update
the configured secret source, then recreate or restart Hive to load the new
token and restart the affected Claude agents so their new sessions receive
the replacement. Verify an agent completes a turn. See the
[backend auth recovery runbook](backend-auth-recovery-runbook.md).

#### Oh My Pi (`omp`) hub agents

`backend: omp` launches the OMP CLI as a first-class dashboard method. Hive gives each agent its own durable HOME under `/data/home/agents/<name>`, so `~/.omp/agent/agent.db` can hold several provider sign-ins for that one agent (for example `openai-codex` for the primary model and `anthropic` for an advisor) without sharing refresh-token writers across agents. Select models with their provider prefix (`provider/model`). The dashboard model probe runs `omp models --json` once per omp agent, with `HOME` set to that agent's home, and unions the results; omp lists only models whose provider has a credential in the HOME it runs under, so an agent that is not signed in contributes nothing. When no agent has a sign-in, the dropdown serves a static fallback list, flagged `fallback: true` in the models API and logged at `WARN` with the HOME probed; sign an agent in to see its real models. Each model's `thinking` list drives the effort dropdown. At launch Hive passes `--approval-mode ${HIVE_OMP_APPROVAL_MODE:-yolo}`, `--model <id>`, and `--thinking <effort>` when set.

##### Signing an omp hub agent in

omp stores credentials in the SQLite store `~/.omp/agent/agent.db` (table `auth_credentials`, one row per provider: OAuth records for subscriptions such as ChatGPT Plus/Pro and Claude Pro/Max, and stored API keys). There is no `auth.json`. Hive has no file-based credential probe for omp, so the dashboard cannot show a signed-in badge; the pane text is the only signal.

1. Open the agent's pane from the dashboard. A fresh agent HOME starts omp's setup wizard ("Setup step 1 of 5 — Sign in to your providers"). With `OMP_SKIP_SETUP=1` omp starts its normal TUI instead; type `/login` to open the provider picker.
2. Pick the provider. For a subscription, omp runs a browser or device OAuth flow and prints a URL in the pane: open it, approve, and paste the returned code into the dashboard login-code box (or into the pane). For an API key, choose the provider's API-key option and paste the key; omp stores it in `auth_credentials`.
3. Repeat for every provider the agent needs (for example `openai-codex` for the primary model and `anthropic` for an advisor).
4. Repeat for every omp agent: each hub agent has its own HOME under `/data/home/agents/<name>`, so sign-ins are not shared.
5. Provider API keys that omp reads from the environment (`ANTHROPIC_API_KEY`, `OPENAI_API_KEY`, `GEMINI_API_KEY`, ...) are not forwarded to agents: the manager's agent environment (`crux/agent/manager_env.go`) exports only Hive's own variables, and `ANTHROPIC_API_KEY` there is a placeholder for inference-routed backends. Use the stored API-key sign-in above.
6. Sign-ins survive container restarts only because `/data` is the persistent volume (`Volume=hive-data.volume:/data` in `src/deploy/quadlet/hive.container`); `/home/dev` is not persistent.

After signing in, the model picker lists the agent's real models on its next poll.

Sign-in is per agent: each omp hub agent signs in to its providers in its own terminal, since its `~/.omp` lives in that agent's HOME. If omp opens its first-run setup wizard ("Setup step 1 of 5", "Sign in to your providers"), Hive detects the wizard and its browser/auth-code hand-off as a login-needed state rather than a ready prompt, so no task is typed into it; complete the sign-in (or skip the wizard and use `/login`) from the agent terminal.


#### Omnigent (`omnigent`) agents

`backend: omnigent` launches the Omnigent CLI as an experimental T3 backend. Omnigent provides an open-source meta-harness layer orchestrating underlying agent engines (Claude Code, Codex, Cursor, Pi, and custom harnesses). On contributor local launches, Omnigent has no OS sandbox wired by Hive, so local mode refuses by default without `HIVE_OMNIGENT_DANGEROUSLY_RUN_UNCONFINED=1`. Container mode is the default and recommended boundary. Every launch is `omnigent run --server local [--model <id>]`: `run` opens the agent REPL (bare `omnigent` only starts a background server) and `--server local` pins a local Omnigent server, so remote-server mode is unsupported. Omnigent's internal policy engine and sandbox evaluate additively, while Hive's proxy remains authoritative on all repository writes. See [`backend-omnigent-cli-contract.md`](backend-omnigent-cli-contract.md).

> The dashboard also offers **gemini** as a live method (with live model discovery); as a persisted `backend:` value in `hive.yaml`, stick to the validated list above.

### Reviewer independence

Reviewer agents can declare an ordered `review_models` pool so a PR is reviewed
by a model independent from the one that authored it. The reviewer still receives
one queue kick; each PR line carries `review_with=<backend>/<model>`, and the
reviewer delegates that PR to an in-session Agent/task sub-agent with the listed
model override:

```yaml
agents:
  reviewer:
    backend: copilot
    model: claude-fable-5
    review_models:
      pool:
        - {backend: copilot, model: gpt-5.6-terra}
        - {backend: copilot, model: gemini-3.7-flash}
        - {backend: copilot, model: claude-opus-4-6}
      exclude_author_model: true
      exclude_author_family: false
      fallback: pinned
```

`exclude_author_model` defaults to true. `exclude_author_family` compares the
normalized vendor prefix before the first dash (`claude`, `gpt`, `gemini`,
`grok`, ...), after dropping a provider path and `:variant` suffix, so
`anthropic/claude-opus-5-5` and `claude-sonnet-5` are the same family. A bare
CLI alias counts as the family it resolves to: `opus`, `sonnet`, `haiku` and
`fable` are `claude`, and `pro`, `flash` and `flash-lite` are `gemini`; `auto`
and agy Orchestrator ids without a recorded planner/executor pair have no known family, so with `exclude_author_family`
enabled an unknown author or candidate family fails closed to `fallback`; an Orchestrator id whose trailer recorded both pair models compares as the pair's families instead (a candidate matching either member's family is excluded). If no
pool entry is eligible, `fallback` is `pinned` (use the
agent's configured `model`), `skip` (omit the PR from that kick), or
`requires_human` (keep the PR visible with a human-review marker). Reviewers
record the delegated sub-agent's model as `review_model` in the verdict artifact,
which feeds the author/reviewer model-pair metrics.

The same pool drives the **review swarm** ([#13243](https://github.com/hivecommons/hive/issues/13243)).
Each `[review-perspective:…]` kick (and the combined kick on non-fan-out hives)
is planned against the PR's author model, taken from `pr.HiveModel`: the
`-- hive:` footer in the PR description. (The model statistics read the audit
log's author record first and the footer only when there is none, and evidence
bundles read the audit log alone; review planning does not read that record.) The perspective prompt
carries the same `## Independent review — run this review with <backend>/<model>`
section the queue kick's PR lines do. Pool selection, `exclude_author_model`,
`exclude_author_family` and `fallback` behave exactly as above; in the swarm
`skip` withholds that perspective's kick (reported in the dispatch plan's
`skipped_review_models`) and `requires_human` places a human hold on the PR
instead of dispatching. Every perspective prompt also states the author model,
and the planner stamps `author_model` and `review_model` (the pool choice, else
the reviewer's launch model) into the pending record so collected verdicts carry
both even when no pool is configured.

`review.perspective_models` pins a model to one perspective, overriding the
pool for that perspective only. The agent's exclusions and fallback still
apply, so a pinned model that matches the author family under
`exclude_author_family` falls back like any other:

```yaml
review:
  fan_out: true
  perspective_models:
    security: {backend: copilot, model: gpt-6-astra}
    correctness: {backend: copilot, model: gemini-4-argon, effort: high}
```

A pool or `perspective_models` entry may also name an `effort`
([#21582](https://github.com/hivecommons/hive/issues/21582)). The swarm kick's
independent-review section then tells the reviewer to run the sub-agent at that
reasoning effort as well as on that model. For a backend with a CLI effort
control (`ReasoningEffortsByBackend`: `claude`, `codex`, `agy`, `cline`) the
value must be one that backend accepts; for any other backend it must be a level
on the shared ladder (`none`, `minimal`, `low`, `medium`, `high`, `xhigh`,
`max`). The cadence queue kick's `review_with=` annotation does not carry it. A
`review.bot_author_model` route that replaces the model also drops the effort.
`review.final_review` uses the same pin for its one pre-merge pass; see
[Final review before merge](review-swarm.md#final-review-before-merge).

The dashboard's Evidence → Accuracy card and `/api/evidence/summary` add a
per-author-family breakdown (`outcomes_by_author_family`, `by_author_family`,
`by_family_match`) and each stored verdict carries `author_model` and
`same_family`, so same-family vs cross-family accuracy is visible as soon as a
pool is enabled.

### BYO-agent specs

`agent_spec` wires ADR-0012's bring-your-own-agent contract into the launcher.
Point it at a YAML file, or at a directory containing `agent.yaml`,
`agent.yml`, `agent-spec.yaml`, `agent-spec.yml`, `spec.yaml`, or `spec.yml`:

```yaml
agents:
  reviewer:
    agent_spec: /data/agent-specs/reviewer
```

```yaml
# /data/agent-specs/reviewer/agent.yaml
name: reviewer
backend: claude
model: claude-sonnet-4-6
mode: suggest
launch_cmd: /opt/reviewer/bin/reviewer --stdio
prompt: "Start with the external reviewer checklist."
tools:
  preset: advisory
skills:
  - review-checklist
```

At launch time Hive loads the spec with `skillreg.LoadAgentSpec`; the spec's
backend, model, mapped mode (`observe` → `ADVISORY`, `suggest` →
`ISSUES_AND_PRS`, `autonomous` → `ISSUES_PRS_MERGE`), `launch_cmd`, `prompt`,
`tools`, and `skills` become the agent's effective launch configuration. If the
spec omits `launch_cmd`, Hive still builds the backend command normally.

### Behavior — what it may do, and when

```yaml
    enabled: true                # default true; set false to keep it configured but off
    mode: ISSUES_AND_PRS         # GitHub interaction tier: ADVISORY | ISSUES_ONLY |
                                 #   ISSUES_AND_PRS | ISSUES_PRS_MERGE
                                 #   (NO_GITHUB is a legacy alias for ADVISORY; the
                                 #   dashboard lists it only for an agent that has it)
    converse: true               # let this agent comment on issues/PRs and leave PR
                                 #   reviews, INDEPENDENTLY of mode. Off by default.
                                 #   See "Conversation is not a tier" below.
    bead_role: worker            # worker | supervisor (supervisors sort first,
                                 #   monitor the others); default worker
    kick_template: scanner-holdgated.md
                                 # named work-prompt template in the policies dir
    include_repos: true          # append the project repo list to each kick (default true).
                                 #   Prompt text only — it authorizes repos, it does
                                 #   NOT clone, mount, or provision anything on disk.
    task_mcp:
      drop_stuffed_context: false # default false. When this agent has the hive-task
                                  #   MCP server, render ISSUE_LIST/PR_LIST and
                                  #   MERGE_ELIGIBLE as repo#N refs only and rely on
                                  #   context_bundle / related_work for full context.
                                  #   Only an agent launched as Claude Code has the
                                  #   server (docs/design/task-mcp.md); on any other
                                  #   backend the flag is ignored and the lists stay
                                  #   complete.
    repos: [console]             # WHICH repos this agent serves. Omit (the default) for
                                 #   the whole hive. Naming repos makes the agent a
                                 #   specialist: it is only handed work on these, its
                                 #   $HIVE_REPO/$HIVE_REPOS follow, and writes elsewhere
                                 #   are REFUSED by the proxy and the hive-open-pr /
                                 #   hive-merge / hive-open-issue relays — not merely
                                 #   discouraged. See docs/per-repo-agents.md.
    on_demand: false             # true = never kicked by the governor timer;
                                 #   only triggered explicitly (e.g. by you)
    continuous: false            # legacy shorthand: continuous in every
                                 #   non-quiet governor mode; prefer per-mode
                                 #   cadence: surge: continuous
    continuous_cooldown: 60s     # optional cool-down before that re-kick;
                                 #   default 60s, exponential backoff on
                                 #   undeliverable kicks
    continuous_budget_pct: 80    # optional token-budget guard; default 80%
                                 #   of governor.budget.total_tokens
    continuous_turn_ceiling: 45m # optional; if a kicked turn reports no end
                                 #   within this bound the governor presumes
                                 #   it over and re-arms; default 45m, -1 off
    clear_on_kick: true          # default true; false keeps session context across kicks
    stale_timeout: 28800         # seconds of silence before the agent counts as stale —
                                 #   must exceed its longest cadence
    busy_no_activity_threshold: 30m
                                 # surface Working/no-transcript activity after repeated
                                 #   undeliverable kicks; default 30m. At twice
                                 #   this silence the session is restarted (also
                                 #   when the live CLI pane shows no input prompt
                                 #   at all, or, on non-inference backends, sits
                                 #   on a consent/blocking menu); a
                                 #   kick_failed_repeatedly self-report is filed
                                 #   only if kicks still fail after that restart
    max_turn_duration: 0s        # optional visibility-only Working ceiling; 0 disables
    session_recycle:             # optional override of the fleet agents.session_recycle
      max_rss_mb: 1536           #   policy: recycle this agent's CLI session (a normal
      max_age: 6h                #   restart) once idle at the prompt and over the RSS
      min_idle: 2m               #   or age budget; enabled: false turns it off
    cli_memory:                  # optional override of the fleet agents.cli_memory
      auto_memory: false         #   policy: CLI auto-memory (Claude MEMORY.md, Codex
      clear_on_kick: false       #   memories, Copilot memory) off; wipe before each kick
      drain_to_knowledge: false  #   first turn each memory fact into a draft knowledge entry
      drain_on_write: false      #   and drain a Claude memory write at once (PostToolUse hook)
    restart_strategy: immediate  # how to bring a dead session back
    beads_dir: /data/beads/scanner   # work-record (bead) storage; default per-agent
    replicas: 3                  # materialize scanner, scanner-2, scanner-3 (max 5)
    lane_keywords: [bug, triage, fix]   # routes matching issues into this agent's lane
    detect_keywords: [scanner, triage]  # attributes GitHub activity back to this agent
    cadence_scope: per_repo      # aggregate (default) | per_repo — opt this agent into
                                 #   one governor timer PER WATCHED REPO instead of one
                                 #   hive-wide timer. Only effective when the hive-level
                                 #   governor.cadence_scope is also per_repo; see
                                 #   "Repo-scoped cadences" below.
```

#### Conversation is not a tier

`mode` is a ladder: each rung is a strict superset of the one below, from
"observe only" up to "merge on green CI". `converse` is not on that ladder. It
grants exactly two things — posting a comment on an issue or PR, and leaving a
PR review — and nothing else moves.

It exists because those two operations had nowhere sensible to sit
([#4492](https://github.com/hivecommons/hive/issues/4492)). Commenting was
bundled with `ISSUES_ONLY`, alongside creating issues, editing issue bodies and
relabelling; leaving a PR review was bundled with `ISSUES_AND_PRS`, alongside
pushing branches. Both bundles are wrong in both directions:

- An **ADVISORY** agent that spots something on a thread could not reply. It
  could only emit a bead nobody outside the hive ever sees.
- Letting it reply meant promoting it to `ISSUES_ONLY`, which also handed it the
  ability to rewrite issue bodies and relabel — and a reviewer who wanted
  comment-only had no way to ask for it.

With `converse` those are separable:

| What you want | Configuration |
|---|---|
| An agent that observes and can reply, but files and edits nothing | `mode: ADVISORY` + `converse: true` |
| An agent that files issues but never speaks on a thread | `mode: ISSUES_ONLY` (the default — `converse` is off) |
| A merge-capable agent that also reviews at ADVISORY-level trust | not expressible; reviews come with `ISSUES_AND_PRS` anyway |

**It only ever widens.** `converse` is checked *beside* the mode tier, not
instead of it, so an agent already at a tier that permits an operation keeps it.
Turning `converse` on can never take anything away, and it cannot reach anything
the tier ladder does not already gate: issue creation, editing, relabelling,
pushing, opening a PR and merging all stay exactly where they were. The
hard-denied routes (direct PR creation, direct merge) are unreachable by any
capability at all.

**It is off everywhere by default**, at every ACMM level, so a hive that does
not mention it behaves exactly as it did. The only way an agent starts talking
is an operator writing `converse: true`.

Enforcement is the MITM proxy, over both REST and GraphQL — which matters,
because `gh issue comment` and `gh pr review` send GraphQL, not REST. On the
GraphQL side the grant is evaluated over the *whole* document: a mutation that
comments **and** edits an issue, or comments and merges, is not conversation and
is refused at the tier the non-conversational half requires.

For prompt file resolution and the complete built-in `${VAR}` reference, see
[Policy and prompt templates](../policies/README.md).

### Sandbox settings (`agents.<name>.sandbox`)

An agent's `sandbox` block (image, runtime, Job fields) is editable from its General tab under "Sandbox settings: image, runtime and Job", and through `PUT /api/config/agent/<name>/general` with `sandboxImage`, `sandboxRuntime`, `sandboxTimeoutS` (the agent's run deadline; 0 inherits `agent_sandbox.timeout_s`), `sandboxJob` and `sandboxCopyFrom` (hivecommons/hive#18797, #21425). The run deadline is the 45-minute default that cuts a long kick short; `sandbox.job.ttl_seconds` only keeps a finished Job for inspection, and `continuous_turn_ceiling` only bounds how long continuous mode waits for a turn-end signal. See [sandbox-isolation.md](sandbox-isolation.md#running-sandboxed-kicks-as-kubernetes-jobs). A blank value inherits the hive-wide `agent_sandbox` default, which is set under Settings, Security. "Copy sandbox settings from..." copies another agent's complete block, Secret names included and never values. Enabling a sandbox that resolves no image is refused with the field named. The full set of controls and keys is in [sandbox-isolation.md](sandbox-isolation.md#setting-up-a-sandbox-from-the-dashboard). `sandbox.job.admission_policy` has no dashboard control yet: set it in `hive.yaml`, as does `sandbox.job.namespace` ([#27248](https://github.com/hivecommons/hive/issues/27248), the namespace kick Jobs run in; hive-wide, a per-agent `job` block cannot set it). `sandbox.job.image_pull_secrets` (Secret names only, at most 32; a per-agent block that sets none inherits `agent_sandbox.job`) adds registry pull secrets to the Job pod beside hive's own and the Job service account's; the API field is `sandboxJob.imagePullSecrets` ([#18819](https://github.com/hivecommons/hive/issues/18819), see [Private-registry images](sandbox-isolation.md#running-sandboxed-kicks-as-kubernetes-jobs)).

### Declarative extensions

Three optional blocks replace hardcoded behavior with declarations:

```yaml
    channels:                    # how the agent gets triggered. Omit = governor timer.
      - type: kick               # kick is the only supported type (see below)
    tools:                       # tool permissions. Omit = the mode field governs.
      preset: issues-only        # advisory | issues-only | issues-prs | full
      allow: [Read, Edit, Bash, Grep, Glob]  # built-in tool allowlist (see below)
      rules:                     # per-tool allow/deny overrides on top of the preset
        - pattern: "mcp__github__create_issue"
          action: allow
          reason: "advisory issues are fine"
    connections:                 # external integrations
      - name: github-mcp
        type: mcp                # mcp | api | knowledge
        uri: "stdio:///usr/local/bin/mcp-github"
      - name: tasks
        type: mcp
        uri: "https://tasks.example.com/mcp"
        auth:
          type: env
          env_var: TASKS_MCP_TOKEN  # sent as "Authorization: Bearer <value>"
```

Presets map onto modes (`advisory` denies issue and PR creation, `issues-only` denies PRs, `issues-prs` and `full` deny nothing), and an explicit `allow` rule overrides a preset `deny`.

#### Built-in tool allowlist (`tools.allow`)

`tools.allow` is the launch-side allowlist ([#26696](https://github.com/hivecommons/hive/issues/26696)): when it is set, the agent's CLI starts with **only** the built-in tools it names, and every built-in tool it does not name is absent from the session. An agent whose list leaves out `WebFetch`, `Write` or `Task` cannot fetch a web page, write a file or spawn a subagent, whatever its policy file says it may — a list that keeps `Bash` can still run commands (see the caveat below).

- **Claude backend only** (and the inference backends that launch through it): the list is passed to the CLI as `--tools`, a removal that still holds under `--dangerously-skip-permissions` — allow rules in a settings file would not. Other backends (copilot, codex, agy, …) have no equivalent flag and ignore the list.
- **Fail-closed by construction.** A name the CLI does not know is never enabled, so a typo narrows the agent instead of widening it. Config validation still rejects entries that would silently mean something else: `mcp__…` names (MCP tools are not governed by `--tools` — use `tools.rules` or `connections`), rule patterns like `Bash(git status:*)` (those belong in `tools.rules`), and `default` (which would restore the CLI's full default set; omit `allow` for that).
- **Empty or omitted** keeps the CLI's default tool set. Nothing changes for existing configurations.
- An allowlist composes with `preset` and `rules`: the preset and deny rules still govern the tools that remain.

What an allowlist cannot do on its own: it removes tools, but a remaining `Bash` can still run any command, including a `gh api` the policy text forbids. Hold a lane to its kick on the GitHub side with [`read_surface.block_issue_listing`](policy-enforcement.md#blocking-issue-listing-for-a-lane), [`read_surface.block_pr_listing`](policy-enforcement.md#blocking-pull-request-listing-for-a-lane), [`read_surface.block_unlisted_repos`](policy-enforcement.md#blocking-reads-of-unlisted-repositories-for-a-lane) and [`write_surface.enforce`](github-write-surface.md#enforcing-the-write-surface); see [policy-enforcement.md](policy-enforcement.md) for which policy rules the runtime enforces and which are advice.

#### MCP connections

The `claude` backend, and the inference backends that launch through it, load every `type: mcp` connection. Hive passes them to the CLI as one `--mcp-config` argument, keyed by connection `name`:

| `uri` | Server entry |
|---|---|
| `http://…` or `https://…` | `{"type": "http", "url": "<uri>"}` |
| `stdio:///path/to/bin arg1 arg2` | `{"type": "stdio", "command": "/path/to/bin", "args": ["arg1", "arg2"]}` (split on whitespace) |

Hive skips other schemes. For an HTTP server with `auth.type: env`, the entry gets `"headers": {"Authorization": "Bearer ${ENV_VAR}"}`. Hive exports the variable from its own environment into the agent's tmux session with `tmux set-environment`. The Claude CLI expands `${ENV_VAR}` when it connects. The token never appears in the launch command, the pane, or the logs. `auth.type: file` is not applied to MCP connections. A stdio server inherits the agent's environment, so it can read the exported variable itself.

The `bob` backend gets the same connections as a workspace `.bob/mcp.json` that Hive writes at launch, with secrets as `${env:VAR}` references and `tools` deny rules translated to Bob's own settings; see [restricting a Bob agent](bob-agent-restrictions.md). Other backends (copilot, codex, gemini, …) ignore `type: mcp` connections for now.

### Replicated agents

**Dashboard:** open **Settings → Agents**, click the agent's name, and set **Replicas** on its **General** tab. The file-level equivalent is `replicas: N` on the declared agent in `hive.yaml`.

Set `replicas: N` on a declared agent to run a small pool with the same prompt, backend, model, mode, channel, tool, and metadata settings. `N` defaults to `1` and is capped at the fleet-wide replica ceiling, the top-level `max_agent_replicas` knob (default `5` when unset); config load fails if it is outside `1..max_agent_replicas`. Hive materializes derived names as `<base>-2`, `<base>-3`, ... (`scanner`, `scanner-2`, `scanner-3`). Do not declare those derived names yourself: a real `scanner-2` entry collides with `scanner: { replicas: 2 }` and is rejected. Derived replicas get their own IDs and bead directories (`/data/beads/scanner-2`) but inherit the base agent's kick template/prompt selection. Runtime-derived replicas are stripped before saving and recreated on the next load. Two lanes can scale at runtime and use the declared `replicas` only as the seed of their initial size, clamped into `[min, max]`: the reviewer lane via `review.reviewers.autoscale`, and the scanner lane via `scanner.autoscale` (see [review-swarm.md](review-swarm.md#reviewer-autoscale-reviewreviewersautoscale) and [review-swarm.md](review-swarm.md#scanner-autoscale-scannerautoscale)). Both are off by default; with either off the lane runs exactly its declared pool. The scanner lane's demand signal excludes issues already claimed, held or hard-suppressed, trackers, other-lane issues, and issues an open PR already covers ([#21427](https://github.com/hivecommons/hive/issues/21427)); see [review-swarm.md](review-swarm.md#scanner-autoscale-scannerautoscale). A replica added at runtime is an ordinary derived replica, so it needs no per-agent configuration beyond what the base declares. A model or effort change on the base agent applies to every replica and restarts them (paused and stopped replicas are not woken, and a replica with a model pin keeps its pinned model and is not restarted by a model change alone); the same change aimed at a replica through `POST /api/model` or `POST /api/effort` is refused. The two lanes must scale different agents; pointing both at one agent fails config load.

### Trigger channels

`channels:` declares how an agent is woken. If the block is omitted, governor timer kicks work as usual. `kick` is the only supported type; declaring it just makes the default explicit.

| Type | Required fields | Behavior |
|---|---|---|
| `kick` | none | Keep ordinary governor timer kicks. |

The former `webhook`, `bead`, `schedule`, and `discord` types were declarative-only: the trigger runtime meant to serve them (`pkg/channels`) was never wired into the binary and was removed (#5591). Declaring one of them used to validate cleanly and then silently suppress governor kicks, leaving the agent permanently dormant — config validation now rejects them instead.

Rounding out the schema — fields you will rarely touch:

| Field | What it does | Default |
|---|---|---|
| `id` | Stable identifier | agent name |
| `acmm_levels` | ACMM levels this agent participates in | all |
| `caveman_mode` | Prompt-compression experiment: `lite`, `full`, `ultra`, `wenyan`; see below | empty (disabled) |
| `jev_mode` | Give the agent the Jev typed-decision tool: `off`, `assist`; see below | empty (off — nothing installed, no Jev calls) |
| `explain_mode` | Ask the agent to report why it made each tool call: `off`, `brief`, `full`; see below | inherit the hive default |
| `metrics_collector` | Named metrics source for the stats panel | none |
| `stats_display` | Custom sidebar metrics (key, label, source, field, style, optional icon/target). The Diagnostics **Quality stats** card mirrors the `quality` agent's configured entries. A `pct`/`pct-bar` stat with no measurement renders `—`, not `0%`. | none (an agent starts with no stats unless it is a built-in with defaults) |
| `hidden` (packs only) | Keep a pack agent out of the default roster view | false |

If a kick to an agent fails or an agent is flagged `kick_refusal`, see [Kick refusals](kick-refusals.md).

## Explain mode (debugging agent behaviour)

Agents are told to act, not narrate. Every policy carries an "Output Rules — Terse Mode" block, and on inference backends the agent manager appends an explicit `EXECUTE, DO NOT NARRATE` instruction to each kick. That rule earns its keep — weak models otherwise answer a kick with a plan for someone else to run instead of running it — but it also means that when an agent does the wrong thing, there is nothing in the log saying *why*.

`explain_mode` buys that visibility back for one agent at a time, without relaxing the rule for anything else.

| Mode | What the agent is asked to add | Cost |
| --- | --- | --- |
| `off` | Nothing. Identical to the behaviour before this option existed. | none |
| `brief` | One `EXPLAIN:` line before each tool call, giving the reason for that specific call. | small, per tool call |
| `full` | `brief`, plus a closing `EXPLAIN:` block: the goal as understood, the approach chosen, alternatives rejected and why, and what evidence would have changed the decision. | larger, per kick |

```yaml
agents:
  scanner:
    backend: claude
    explain_mode: brief
```

### What it does and does not change

- **The agent still acts.** The instruction states that tool execution remains the requirement and that a response containing only explanation is a failure. It is appended *after* the `EXECUTE, DO NOT NARRATE` block, so it reads as a qualification of that rule rather than a replacement for it.
- **Terse mode is suspended on `EXPLAIN:` lines only.** A caveman-compressed explanation would be useless to the human reading it, but the agent's real output — log lines, bead titles, PR descriptions — keeps whatever compression you configured.
- **It is per-kick, not a prompt edit.** Nothing in `src/policies/` or `examples/*/agents/*.md` changes, so toggling it does not alter any agent's actual instructions and does not require a redeploy.

### Reading the explanation

Explanation lands in the agent's ordinary log, tagged with the `EXPLAIN:` prefix. Agent logs are tmux pane scrapes, so there is no second channel to write to — but the prefix makes the split a read-time choice:

| URL | Shows |
| --- | --- |
| `/api/agents/<name>/log` | The log as always: work and explanation interleaved. |
| `/api/agents/<name>/log?explain=only` | Just the reasoning. |
| `/api/agents/<name>/log?explain=hide` | The log as it would read with explanation off. |

`grep EXPLAIN:` works the same way on a downloaded log.

### Fleet-wide default

To turn explanation on everywhere without editing each agent, set the hive-wide default. It lives in governor config, so it is settable from the dashboard:

**Dashboard** — Settings → Governor → General → **Default explain mode**. The field also reports which mode is in force right now and where it came from, and takes effect on the next kick; no restart.

**`hive.yaml`**

```yaml
governor:
  explain_mode: brief   # off | brief | full — omit for "no hive default"
```

**Environment** — `HIVE_EXPLAIN_MODE=brief` on the deployment still works, as the fallback consulted when `governor.explain_mode` is unset. Prefer the config field: the env var is set on the deployment, which a hosted hive's owner has no access to.

| `governor.explain_mode` | `HIVE_EXPLAIN_MODE` | Hive default |
| --- | --- | --- |
| unset | unset | `off` |
| unset | `full` | `full` |
| `brief` | `full` | `brief` — config wins |
| `off` | `full` | `off` — an explicit `off` in config is a choice, not "unset" |

The per-agent field is a tri-state, and the difference matters:

| `explain_mode` | With a hive default of `full` | Meaning |
| --- | --- | --- |
| unset | `full` | Inherit the hive default. |
| `off` | `off` | Explicit opt-out; a fleet-wide default does not override it. |
| `brief` | `brief` | Explicit per-agent choice wins. |

An unrecognized value in any of these places resolves to `off`, so a typo degrades to the previous behaviour rather than to a mode nobody asked for. Hive injects the *resolved* mode into each agent process as `HIVE_EXPLAIN_MODE`, so an agent's own skills and scripts can branch on it without re-deriving the precedence rules.

Leave it off outside of debugging: the explanation is extra output tokens on every kick.

## Caveman prompt compression

`caveman_mode` installs the upstream `JuliusBrussee/caveman` skill/proxy for supported backends before an agent starts. It is optional and experimental; leave it empty for maximum output fidelity.

| Mode | Dashboard description | When to use |
| --- | --- | --- |
| `lite` | Removes filler while preserving normal language. | Lowest-risk token reduction for routine agents. |
| `full` | Converts output toward terse "caveman-speak". | Use when cost matters and operators accept rougher prose. |
| `ultra` | Telegraphic compression. | High-volume lanes where compact summaries are more important than nuance. |
| `wenyan` | Classical Chinese-style compression. | Specialized/experimental mode; use only when readers and downstream tools can tolerate it. |

Implementation notes:

- Config validation accepts only `lite`, `full`, `ultra`, `wenyan`, or empty.
- `claude`, `copilot`, and `gemini` are auto-wired before first message.
- `goose`, `codex`, and `aider` get the skill installed and then receive `/caveman <mode>` after the CLI reaches an input prompt.
- Unsupported backends log that caveman is not supported and continue without compression.
- The UI describes the feature as roughly 65% output reduction, but exact savings vary by prompt, backend, and task.

## Jev typed decisions (`jev_mode`)

`jev_mode: assist` gives an agent **Jev** (TypeSafe AI's confidence-scored
typed-decision model) as a tool, so quick yes/no, pick-one and rubric-score
judgments — duplicate checks, "which of these N issues is relevant", "does
this diff touch secrets", rubric scoring before posting a review, gating
low-value actions — are answered by a cheap model billed on input tokens only
instead of frontier-model reasoning. It is per agent and off by default,
mirroring `caveman_mode`.

```yaml
agents:
  scanner:
    jev_mode: assist      # off (default) | assist

jev:                       # hive-wide client; all optional
  provider: openrouter     # openrouter (default) | typesafe
  model: typesafe/jev-1.13 # default per provider (typesafe: jev-latest)
  endpoint: ""             # override the provider's systemone URL
  api_key_env: JEV_API_KEY # falls back to the connected OpenRouter gateway key
  timeout: 5s
```

Toggle it per agent from `hive.yaml`, the agent's General settings panel
("Jev Mode", next to Caveman Mode), or `hivectl agent jev-mode-set <agent>
assist`. The dashboard select stays disabled with a hint until the hive can
resolve a Jev key (`JEV_API_KEY`, or an OpenRouter gateway connected under
Settings → Governor → Model Gateways).
Because the skill and env are applied at launch, saving a change of
`jev_mode` from the dashboard or `hivectl` restarts the agent (as a model or
backend change does); editing `hive.yaml` by hand takes effect on the agent's
next start.

What turning it on does:

- **Skill.** Before the CLI starts, the manager writes the embedded
  `jev-decide` `SKILL.md` into the agent's CLI home (`~/.claude/skills`,
  `$CODEX_HOME/skills`, `~/.copilot/skills`, `~/.gemini/skills`,
  `~/.config/goose/skills`), as the agent user. The skill tells the agent
  when Jev is the right tool and that it must never be used to generate code
  or prose. Backends without a known skills directory still get the CLI and
  env below.
- **Tool.** `hive jev decide --type choice|score|probability --question …
  [--option name[=description]]… [--level …]… [--state json]` prints
  `{"answer","confidence","probabilities","model","input_tokens"}`. `choice`
  picks one of 2–32 options; `score` returns a position along 2–10 ordered
  rubric levels; `probability` returns P(yes) for a statement (TypeSafe's
  *Noul*; confidence is derived as |2·P − 1| because the provider reports
  none for it).
- **Proxying.** The CLI only ever talks to the hive's loopback decision
  endpoint (`127.0.0.1:18446`). The hive identifies the caller from the
  socket UID **only** (the unforgeable half of the egress proxy's check — the
  self-asserted `Proxy-Authorization` fallback the proxy allows under
  `HIVE_PROXY_ADVISORY_OK` is deliberately not honoured here), refuses any
  agent whose live `jev_mode` is not `assist`, attaches the Jev key, and
  forwards to the provider. Agents never see the key. Consequence: Jev
  requires per-agent UID isolation (the entrypoint's `uid-map.json`); on a
  shared-UID or advisory-only deployment every call is refused as
  unidentified.
- **Budget and audit.** Input tokens are recorded against the agent through
  the same inference token sink the governor budget reads, and every call is
  written to the audit log as `jev_decision` with `question_type`,
  `confidence`, `input_tokens` and `model` — never the question or state.
- **Env.** `HIVE_JEV_MODE=assist` and `HIVE_JEV_ENDPOINT` are exported to the
  agent only when the mode is on.

Config validation accepts only `off`, `assist`, or empty; the dashboard and
`hivectl` writes apply the same gate.

## Repeat-failure check: the shell route (`repeat_failure`)

The repeat-failure check ([#14550](https://github.com/hivecommons/hive/issues/14550)) is off by default; the switch and its thresholds are described under [Agent-runtime blocks](operator-reference.md#agent-runtime-blocks-configagentruntimeconfig). While `repeat_failure.enabled` is false Hive adds nothing to an agent's environment or home.

When it is on, backends that run every shell command in a fresh, non-interactive bash (claude, codex, goose, pi, gemini, bob, opencode, kilo, and the inference backends, which drive Claude Code) share one Hive-owned route:

- At each launch Hive writes `~/.hive/repeat-failure/bash_env.sh` (in the agent's 0700 record directory) and launches the CLI with `BASH_ENV` pointing at it and `SHELL=/bin/bash`.
- For a `bash -c` / `bash -lc` command the script installs one `EXIT` trap that appends a single record (the command from `$BASH_EXECUTION_STRING` and its exit status `$?`) to `~/.hive/repeat-failure/records.jsonl`. Scripts the command runs and nested `bash -c` shells are not recorded: the first recording shell exports `__HIVE_RF_PID` with its own PID and only that shell records. A wrapper that ends in `exec /bin/bash -c '<cmd>'` (Codex) keeps the PID and records `<cmd>` exactly once.
- The trap and the `__HIVE_RF_PID` marker are the only things a command can see. The command's output and exit status are unchanged, including under `set -euo pipefail` and an exported `SHELLOPTS`. A missing script or an unwritable record file means no record and nothing else. A command that sets its own `EXIT` trap replaces Hive's and is not recorded. Under `bash -x` the script's few startup lines appear in the trace.
- A `BASH_ENV` already in Hive's environment is chained, not overwritten: the script sources it after installing the trap, so it still runs.
- **bob shell change:** bob runs commands with `$SHELL -c`, falling back to `/bin/sh` (dash in the agent image). With the check on Hive exports `SHELL=/bin/bash`, so bob's commands run in bash instead of dash. opencode and kilo also follow `$SHELL`. This change of shell is accepted and only applies while the check is on.

Turning the check off removes the script at each agent's next launch and drops a Hive-set `BASH_ENV` from the agent's tmux session; a pane shell that still holds the old variable points at a missing file, which bash skips silently. Each backend-specific route similarly removes only what it added.

### Backend-specific routes

Backends whose shell commands never reach a fresh `bash -c` get their own route instead of the script above; all of them write the same record format into `~/.hive/repeat-failure/records.jsonl`, and all are inactive while the check is off. The per-backend status is the [repeated-failure coverage table](backend-support-tiers.md#repeated-failure-check).

- **copilot** keeps one long-lived shell per session, so Hive reads Copilot's own session log (`~/.copilot/session-state/<id>/events.jsonl`) on each collection and records every completed shell tool call with its exit code. Nothing is written into Copilot's files. A log that already exists when Hive starts, or when the check is turned on, is read from its end: calls logged before that point are not replayed.
- **omp** strips `BASH_ENV`, so at each launch Hive writes its own extension to `~/.hive/repeat-failure/omp_extension.ts` and loads it with `--extension`; the extension records each bash tool result. omp's `config.yml` is never touched. With the check off, the next launch passes no flag and removes the file Hive wrote.
- **openhands** keeps one interactive bash open, so Hive reads the conversation events the OpenHands CLI saves (`~/.openhands/conversations/<id>/events/event-*.json`) on each collection and records every finished `terminal` command with its `exit_code`. Nothing is written into OpenHands' files or launch. A conversation that already exists when Hive starts, or when the check is turned on, is read from its end; a command that timed out or is still running is not recorded.
- **agy** (headless launch only) records each `run_command` step from the `agy-turn` output; the TUI launch has no route.
- **aider** (tmux only) runs commands with an interactive shell that reads `~/.bashrc` rather than `BASH_ENV`, so Hive replaces the agent's `~/.bashrc` with a per-agent file that sources the shared rc file and then (only in a `-c` shell) the Hive-owned BASH_ENV script. With the check off, the next launch removes the file and restores the bridge.

## Methods: subscription CLIs vs self-hosted inference

`backend:` picks one of the CLI or inference families below. Hosted execution
is a separate `runs.external.<engine>` binding and is never a `backend:` value:
it has no local binary, CLI login, or live model discovery.

| Method | Family | Auth | Model discovery |
|---|---|---|---|
| `claude` | CLI | log in once per method | maintained list (Anthropic exposes no "list my models" API) |
| `copilot` | CLI | log in once per method (GitHub device flow) | **live** — entitlement-filtered `/models` on your plan's API host |
| `gemini` | CLI | API key (`GEMINI_API_KEY`) | **live** — Google models API, filtered to `generateContent` |
| `goose` | CLI | provider-configured (`GOOSE_PROVIDER`) | curated per-provider list |
| `vllm` | inference | endpoint + optional key — no login | **live** — `/v1/models` |
| `llm-d` | inference | endpoint + optional key — no login | **live** — `/v1/models` |
| `litellm` | inference | endpoint + API key — no login | **live** — `/v1/models`, entitlement-filtered per key |
| `openrouter` (gateway name) | inference | Model Gateway key or scan-to-fund flow — no CLI login | **live** — OpenRouter `/v1/models`, plus curated fallback |
| `claude-managed-agents` | hosted | API key reference (`api_key_env` or `/data/secrets` `api_key_file`) — no CLI login | pinned agent/model version; no discovery |

Two rules of thumb:

- **CLI methods are subscriptions.** You log in once per method from the dashboard, and every agent using that method shares the login. For `claude`, sharing is not instantaneous: the OAuth token is shared immediately through the per-agent home bridge, while the session identity (`~/.claude.json`, which is what decides whether the CLI shows a login menu) is adopted from an already-signed-in agent the next time each other agent launches or is restarted. So on a fresh install, expect the remaining agents to clear their 🔑 badge on their next start rather than the moment you finish logging in.

  When you sign in to Claude from the dashboard, hive also reads the plan behind the new token (the same `GET https://api.anthropic.com/api/oauth/profile` call Claude Code makes after its own login) and stores it as `subscriptionType` and `rateLimitTier` in `/data/home/.claude/.credentials.json`. Without them, Claude Code labels a Pro/Max session "Claude API" / "API Usage Billing" in its banner even though it runs on the subscription. If that read fails, the sign-in still succeeds: the token is saved without the two fields, and the hive log shows a `WARN` starting `Claude sign-in: could not read the plan behind the new token`. The plan already on file is kept only when hive recorded it for the same account and organization (hive stores that identity as `hiveSignInAccount` in the same block); otherwise signing in again later fills it in.
- **Inference methods are endpoints.** You configure a base URL and a key *reference* (env var name or key-file path — the value goes in `/data/secrets/`, never in YAML). Agents on `vllm`/`llm-d`/`litellm` launch the Claude CLI routed through hive's inference translator, so there is no separate login.

  Only `POST /v1/messages` is translated into an OpenAI `/v1/chat/completions` call. The Claude CLI also talks to its Anthropic host for housekeeping — telemetry batches (`/api/event_logging/...`), error reports, `POST /v1/messages/count_tokens` — and none of that has a meaning to an OpenAI-compatible gateway; forwarding it used to cost a gateway `400 Missing required parameter: 'messages'` per call, charged against the provider's request rate limit (roughly two failures per real completion in practice). The translator and the MITM reroute now answer those locally: `count_tokens` returns a chars-based estimate, anything under `/api/` returns `{}`, and any other path is a 404 in Anthropic error shape with a `WARN` log line naming the method and path, so a new CLI endpoint shows up in the hive log rather than as gateway noise. Inference-routed `claude` sessions are additionally launched with `DISABLE_TELEMETRY=1`, `DISABLE_ERROR_REPORTING=1`, `CLAUDE_CODE_DISABLE_NONESSENTIAL_TRAFFIC=1`, and `CLAUDE_CODE_AUTO_MODE_SERVER=0`; subscription sessions are not. The last one matters for Claude Code's [auto-mode classifier](https://code.claude.com/docs/en/auto-mode-classifier-billing): the CLI otherwise asks the inference host for a server-side safety verdict (`safeguards` field in, `safeguard_results` out) that an OpenAI-compatible gateway can never return, then halts the session on an interactive "this session isn't eligible because your requests go through 127.0.0.1:18444 … Enter to continue" notice. With the variable set the CLI runs its own classifier requests through the translator like any other call. Should the notice still appear (for example from a settings file that re-enables the server check), the lifetime prompt watcher presses Enter for it.

### Context window for inference-routed agents

Claude Code sizes auto-compaction from the model ID. It does not know gateway or local IDs such as `vllm/Qwen3.8-27B`, and for those it assumes a 1M-token window (it shows `Model "..." isn't recognized · context assumed to be 1m tokens`). On a model server with a smaller context, a conversation can then grow past the server's limit before the CLI compacts, and the server refuses the turn (#19913).

Hive tells the CLI the real window with `CLAUDE_CODE_MAX_CONTEXT_TOKENS` when it knows one. It uses, in order:

1. The agent's `max_context_tokens` setting (tokens). Set it when the model server enforces a window that its `/v1/models` listing does not report, or reports wrongly:

   ```yaml
   agents:
     quality:
       backend: litellm
       model: vllm/Qwen3.8-27B-Q8_K_XL
       max_context_tokens: 262144
   ```

2. The window the inference translator discovered from the endpoint's `/v1/models`: `max_model_len` (vLLM), then `context_length` (gufo, OpenRouter), then `max_input_tokens` (used by some gateways). A listing entry is used only when its `id` matches the model, or when the listing has a single model. When the listing names no window, as LiteLLM's own `/v1/models` does not, Hive asks the gateway's `/model/info` next and uses `model_info.max_input_tokens` of the entry whose `model_name` is the model. LiteLLM reports that value for models it knows, and for others when the LiteLLM config sets `model_info.max_input_tokens` on the deployment; otherwise set `max_context_tokens`. The discovery runs in the background when the route is set, so a window learned for a model applies from the next launch of an agent on that model. Learned windows are kept in memory only, so after a hive restart the first launch on each model gets no discovered window. Set `max_context_tokens` when the window must apply from the first launch. The `inference route max context length resolved` log line records a learned window.

`max_context_tokens` describes the agent's configured `model`. It is not applied while a model override (a dashboard switch or pin) runs another model, and a review head on a different model does not inherit it; those fall back to discovery.

#### Earlier auto-compaction (opt-in)

Claude CLI agents, direct or inference-routed, can opt into an earlier compaction window:

```yaml
agents:
  quality:
    auto_compact_window_tokens: 160000
```

The per-agent `auto_compact_window_tokens` is a token count; `0` or omission
leaves it unset, and a nonzero value below `100000` is rejected. It takes
priority over `HIVE_INFERENCE_AUTO_COMPACT_PERCENT`. The CLI caps the effective
window at `CLAUDE_CODE_MAX_CONTEXT_TOKENS` when declared, or `1000000` otherwise,
and floors it at `100000`. It subtracts 33000 tokens from that effective window
to calculate the compaction trigger.

Alternatively, set `HIVE_INFERENCE_AUTO_COMPACT_PERCENT` to an integer from
`1` to `100` to opt in hive-wide. The CLI compacts at that percentage of
`(effective window - 20000)`; the 33000-token adjustment does not apply.
Unset or invalid values leave this option off. This fallback requires a known
exported context window, so it inherits the discovery, model-ID, and
`HIVE_INFERENCE_PASS_CONTEXT_WINDOW` limitations above and below. The explicit
per-agent setting does not depend on the context-window export and also works
for Claude model IDs. It describes the configured model and is dropped for a
review head using a different model. Sandbox Job kicks receive the same context
and compaction settings as pane launches.

#### Setting the windows

Use the **Context window (tokens)** and **Auto-compact window (tokens)** fields in the agent's Settings dialog (General section) for `max_context_tokens` and `auto_compact_window_tokens`. Saving writes the config file, the dashboard overlay and `/data/agent-configs/<agent>.yaml` together and restarts the agent, because the CLI reads both values at launch. An empty field or `0` clears the key. A hand edit to the agent file or to the agent's block in the config file also takes effect at the next boot or reload: on a Kubernetes spoke a non-zero value in either layer is no longer replaced by an older dashboard overlay entry for the agent that does not set the key, and a non-zero value in the agent file wins over the overlay. Because `0` means unset, clearing a value in the dashboard does not override a non-zero value in a read-only ConfigMap seed; remove it there.

Hive does not export the variable for model IDs that contain `claude` (for example `anthropic/claude-sonnet-5-5`), because the CLI already knows those windows. Set `HIVE_INFERENCE_PASS_CONTEXT_WINDOW=0` to turn the export off for the whole hive.

### Per-agent homes: what is shared and what is private

Each per-UID agent runs with its own durable `HOME` under `/data/home/agents/<name>`. "One login authenticates the fleet" is implemented by *bridging* — symlinks from the per-agent home back to the same path under the shared `/data/home` — and the bridge list is deliberately narrow:

| Path under the agent home | Kind | Shared? | Why |
|---|---|---|---|
| `.config/`, `.codex/`, `.cache/` | whole directory | yes | credential/config state only (gh `hosts.yml`, goose keys, codex auth) and tool caches; codex session state lives under a per-agent `CODEX_HOME` |
| `.claude/.credentials.json`, `.claude/settings.json` | file | yes | the Claude OAuth token and the fleet-wide settings hive seeds |
| `.claude/projects/`, `.claude/todos/`, `.claude/history.jsonl` | per-agent | **no** | transcripts, todos, and Claude Code's auto-memory (`projects/-data-agents-<name>/memory/MEMORY.md`, keyed by the agent's cwd) |
| `.gemini/antigravity-cli/`, `.gemini/settings.json`, `oauth_creds.json`, `google_accounts.json`, `installation_id` | dir / file | yes | agy and Gemini CLI sign-in and settings |
| `.gemini/GEMINI.md`, `.gemini/tmp/` | per-agent | **no** | Gemini's saved memory and session checkpoints |
| `.bob/settings.json`, `.bob/settings/` | file / dir | yes | the auth-method/provider pins hive asserts for every bob agent |
| `.bob/tmp/`, `.bob/trustedFolders.json`, `.bob/db/` | per-agent | **no** | chat recordings, folder trust, and the bobshell 2.x task store (`bob.db`, the kick log transcript source) |
| `.copilot/config.json` | file | yes | the Copilot CLI token map |
| `.copilot/session-state/` | per-agent | **no** | Copilot CLI transcripts |
| `.claude.json`, `.bash_history`, `.npm/`, `.local/`, `.gitconfig` | per-agent | **no** | contended session identity, shell history, npm cache, XDG data/state, git identity |

Before [#17031](https://github.com/hivecommons/hive/issues/17031) `.claude`, `.gemini` and `.bob` were bridged whole, so every agent's CLI state sat in one tree that any agent could read and rewrite: the user-level `~/.claude/CLAUDE.md`, `history.jsonl` and `todos/` were a single shared copy, and each agent's cwd-keyed auto-memory (`projects/-data-agents-<name>/memory/MEMORY.md`, per-agent by path) was writable by every other agent and persisted on the PVC forever. Provisioning now retires those whole-directory bridges on the next launch, keeps only the login/settings entries above, and never deletes or moves anything under `/data/home`: a pre-existing shared memory store is left in place and logged once (`shared CLI home still holds a persistent memory store …`) so you can review or drain it ([#17033](https://github.com/hivecommons/hive/issues/17033)) before removing it by hand. The dashboard's token/cost scanners (`data.claude_sessions_dir`, `data.bob_sessions_dir`, `data.copilot_sessions_dir`) walk the shared path **and** every `/data/home/agents/*/…` sibling, attributing each per-agent tree to its owner, so cost accounting does not regress. `HIVE_SHARED_AGENT_HOME=1` restores the legacy single shared `HOME` for every agent (and with it the shared memory).

#### When a Claude token refresh breaks the credential link

The `.claude/.credentials.json` bridge is a symlink, and Claude Code does not write through it. About every 8 hours the CLI refreshes its OAuth token by writing a temp file in `~/.claude` and renaming it over `.credentials.json`. The rename replaces the symlink with a private regular file, owned by the agent's uid with mode `0600`. That agent now runs on its own copy: a later dashboard sign-in rewrites the shared file and never reaches it, and if its private token is revoked it answers every kick with `Login expired · Please run /login` or `OAuth token revoked`.

Claude Code has no supported way to keep the link. `CLAUDE_CONFIG_DIR` moves the whole config directory (settings, transcripts, auto-memory), which would undo the per-agent split above, and a bind mount cannot be renamed over. So hive detects and repairs the replacement instead, in three places:

- at every agent launch;
- every `HIVE_CLAUDE_CREDENTIAL_BRIDGE_INTERVAL` (default `5s`) from the credential watchdog, and again before each 5-minute probe (`HIVE_CREDENTIAL_WATCHDOG_INTERVAL`). The short cadence matters: every agent holds the same token and refreshes at about the same time, and the first refresh rotates the grant, so publishing it quickly is what keeps the siblings from failing on the old one;
- right after a successful dashboard Claude sign-in.

When the server cannot open the private file (per-UID hives: it is owned by the agent's uid, mode `0600`, and hive runs as `dev`), it reads it as the agent's own uid through the same `su-exec` seam that adopts `.claude.json` sessions.

The repair never deletes a token:

1. It moves the private file aside to `.credentials.json.stale-<UTC time>` in the agent's `~/.claude`. The file keeps its owner and `0600` mode.
2. It keeps whichever credential is newer **and** usable in the shared `/data/home/.claude/.credentials.json`. "Usable" is the rule the rest of hive uses: a live access token, or a refresh grant that has not expired. "Newer" means the access token's `expiresAt` is later. The agent's copy wins only when it is complete (access token, refresh token, recorded `expiresAt`); a failed refresh (empty tokens, `expiresAt` 0) never wins. A fresh refresh in one agent therefore becomes the fleet's login, instead of stranding every other agent on the grant it just rotated. When the agent's copy wins, the old shared file is kept beside it as `.credentials.json.stale-<UTC time>` and the new one is written `0660` with the old file's owner and group. On a tie, or when the agent's copy is not usable, the shared file stays as it is.
3. It restores the symlink.

When the file cannot be read either way (a deployment without `su-exec`), nothing is moved or relinked, the agent keeps the token it already had, and one `ERROR` per agent and file version names the path. The one exception is a dashboard sign-in: a fresh shared login is newer than anything an unreadable private copy could hold, so that trigger moves the unreadable file aside unread and relinks the agent.

Each repair writes a `claude_credential_rebridged` Audit Log entry naming the agent, the trigger (`launch`, `watchdog` or `sign-in`), which credential was kept (`shared` or `agent`) and where the moved-aside file went. It never records token material. Until the repair runs, the agent card shows **credential bridge broken (private stale file)** instead of a generic "needs login". Moved-aside files are not cleaned up automatically; remove them by hand once you no longer need them.

The repair skips an agent whose whole `~/.claude` is still the old directory symlink to `/data/home/.claude`. That happens to an agent that has been paused or stopped since before the per-agent split, because only a launch replaces the directory link. Through that link the agent's `.credentials.json` is the shared login itself, so there is nothing private to move aside. The hive log says so once per agent (`claude credential bridge: this agent's .claude directory resolves to the shared login directory`), the card does not show a broken bridge, and the agent's next launch replaces the directory link with its own `~/.claude`.

Every hive-side write to a shared login or CLI config (`.claude/.credentials.json`, `.copilot/config.json`, the durable Copilot token) goes through `crux/sharedfile`: a randomly named temporary beside the target, mode and owner set on the open descriptor, verified, then renamed into place, and only when the target is absent or a regular file inside a regular directory the server owns. Anything else at those paths is refused and logged once. The entrypoint's root permission guard applies the same rule to the files it repairs, and the shared dot-dirs carry the sticky bit so a dev-owned entry cannot be replaced by another uid. Memory, transcripts and todos stay per agent throughout; only the credential file is published.

#### Signing Codex agents in on a spoke

Every Codex agent's `CODEX_HOME/auth.json` is a link to one shared file, `/data/home/.codex/auth.json` (`codexSharedAuthFile`, linked by `setupCodexHome`), so one login serves every Codex agent of the hive. A plain `codex login` cannot finish on a cluster spoke: it waits for the browser on a `127.0.0.1` callback, which reaches the machine running the browser, not the pod. `codex login --device-auth` needs no callback (the contributor setup uses it, see [backend-setup.md](../../docs/backend-setup.md)); when device sign-in is not available for your account, sign in on a local machine and copy the login to the spoke:

1. On your own machine, run `codex login` and finish the ChatGPT sign-in. The CLI writes `~/.codex/auth.json` (or `$CODEX_HOME/auth.json` when `CODEX_HOME` is set).
2. Copy that file into the hive container over an authenticated channel, without leaving a copy in a shared place on the way:

   ```bash
   kubectl exec -i deploy/hive -c hive -- tee /data/home/.codex/auth.json >/dev/null < ~/.codex/auth.json
   ```

   `kubectl cp ~/.codex/auth.json <pod>:/data/home/.codex/auth.json -c hive` works too.
3. Give the file the owner and mode the shared directory uses. The entrypoint keeps `/data/home/.codex` owned by `dev:node`, mode `2775`, and every agent runs as its own UID in the `node` group, so each agent must be able to read and rewrite the file when its CLI refreshes the token:

   ```bash
   kubectl exec deploy/hive -c hive -- sh -c 'chown dev:node /data/home/.codex/auth.json && chmod 0660 /data/home/.codex/auth.json'
   ```

4. Restart the Codex agents (or let their next launch pick it up). An agent whose `auth.json` is a regular file rather than the link, left by a login made in its own terminal after a `codex logout`, keeps that file and logs a warning instead of being relinked ([#20002](https://github.com/hivecommons/hive/issues/20002)); move that file aside and restart the agent so it links to the shared login.
5. Delete the local copy, or at least stop using that login on your machine. From now on the spoke owns the login and the agents' CLIs refresh it. Refresh tokens rotate: whichever side refreshes first invalidates the refresh token the other side holds, and a reused refresh token is rejected, so running Codex locally on the same login logs out either your machine or the whole hive ([#18740](https://github.com/hivecommons/hive/issues/18740)). Sign in again locally if you need Codex there too.

API-key mode (`CODEX_API_KEY` or `OPENAI_API_KEY`, see [env-vars.md](env-vars.md)) needs no browser sign-in. OpenAI's Sign in with ChatGPT for apps, which would give a hive its own limited share of a ChatGPT plan, is not supported yet; see [#20272](https://github.com/hivecommons/hive/issues/20272).

Every hive-side write to a shared login or CLI config (`.claude/.credentials.json`, `.copilot/config.json`, the durable Copilot token) goes through `crux/sharedfile`: a randomly named temporary beside the target, mode and owner set on the open descriptor, verified, then renamed into place, and only when the target is absent or a regular file inside a regular directory the server owns. Anything else at those paths is refused and logged once. The entrypoint's root permission guard applies the same rule to the files it repairs, and the shared dot-dirs carry the sticky bit so a dev-owned entry cannot be replaced by another uid.

### CLI auto-memory (`agents.cli_memory`)

The `agents.cli_memory` keys have no dashboard control yet; set them in `hive.yaml`.

Subscription CLIs keep their own long-lived "memory" next to the transcripts: Claude Code's auto-memory (`~/.claude/projects/-data-agents-<name>/memory/MEMORY.md`), Codex memories (`$CODEX_HOME/memories/`), Copilot CLI's `memory` setting, and Gemini's `~/.gemini/GEMINI.md`. Hive agents already get their durable context from beads, the knowledge store, and the kick prompt, so a hidden per-CLI notebook mostly accumulates stale one-off inferences ([#17032](https://github.com/hivecommons/hive/issues/17032)). The `agents.cli_memory` block controls it fleet-wide, and each agent may override it with its own `cli_memory:` block:

```yaml
agents:
  cli_memory:
    auto_memory: false         # default false: pin every CLI's auto-memory feature off
    clear_on_kick: false       # default false: true wipes this agent's memory stores before each kick
    drain_to_knowledge: false  # default false: true drains each memory fact into a draft knowledge entry first
    drain_on_write: false      # default false: true also drains a Claude memory write at once (needs drain_to_knowledge)
```

| Key | Default | Effect |
|---|---|---|
| `auto_memory` | `false` | When false hive pins the vendor switch off at launch: Claude Code gets `CLAUDE_CODE_DISABLE_AUTO_MEMORY=1` in its environment ([docs](https://code.claude.com/docs/en/memory)); Codex gets `[features] memories = false` merged into `$CODEX_HOME/config.toml` ([docs](https://developers.openai.com/codex/memories)); Copilot CLI gets `"memory": false` in its per-agent `~/.copilot/settings.json` (`copilot help config`). `true` writes the opposite pin so an operator's own setting is never silently shadowed. Gemini CLI has no equivalent switch. |
| `clear_on_kick` | `false` | Before every non-resume kick (next to the `/clear` sent by `clear_on_kick`), remove this agent's `~/.claude/projects/*/memory/`, `$CODEX_HOME/memories*/`, and `~/.gemini/GEMINI.md`. Only the per-agent home under `/data/home/agents/<name>` is touched; nothing under the shared `/data/home` is removed, and agents running with `HIVE_SHARED_AGENT_HOME=1` or as uid 0 are skipped. Copilot memory is server-side and has no local store. |

| `drain_to_knowledge` | `false` | Before every non-resume kick, and before `clear_on_kick` wipes anything, read this agent's Claude `~/.claude/projects/*/memory/` (`MEMORY.md` plus topic files), Codex `$CODEX_HOME/memories*/` and the `## Gemini Added Memories` section of `~/.gemini/GEMINI.md`, and write each bullet or paragraph as a **draft** entry in the `bead-synth-wiki` vault (`knowledge.bead_synthesizer.vault_path`, default `/data/vaults/bead-synth-wiki`) with `source: cli-memory`, `agent: <name>`, `cli: <claude\|codex\|gemini>` and, when the Claude project slug ends in one of the agent's repos, `repo: <org/repo>`. Entries are deduplicated by a SHA-256 of the normalised text (`memhash`), so repeated drains and the same fact from several agents produce one entry, which gains an `agent:<name>` tag per draining agent; an entry an operator approved, deprecated or renamed is still a duplicate and keeps its state. A memory file whose facts did not all reach the vault (vault unwritable, 200-facts-per-drain cap) is copied to `/data/knowledge/auto-memory-spool/<agent>/` before the wipe and retried on the next drain ([#17056](https://github.com/hivecommons/hive/issues/17056)). Drafts never reach a kick until a human approves them ([#17033](https://github.com/hivecommons/hive/issues/17033)). Needs the in-process crux runtime. |
| `drain_on_write` | `false` | Needs `drain_to_knowledge`. For Claude Code, Hive always seeds a `SessionEnd` hook with `drain_to_knowledge`; this adds a `PostToolUse` hook on `Write\|Edit\|MultiEdit` that drains a memory file under `~/.claude/projects/*/memory/` as soon as it is written, for long-lived sessions. Both run `hive memory-drain --cli claude --agent "$HIVE_AGENT"`, never fail the session, and are merged into the Claude settings Hive manages without touching your own `hooks` entries ([#17210](https://github.com/hivecommons/hive/issues/17210)). |

Set `auto_memory: true` on a single agent to let it keep a private notebook while the rest of the fleet stays stateless between kicks. The knobs are independent: `auto_memory: true` with `clear_on_kick: true` gives a memory that lives for exactly one kick, and adding `drain_to_knowledge: true` is the "memory → beads" flow: the CLI may take notes during a turn, every note becomes a reviewable draft at the next kick, and the private store is then emptied. The log line per drain is `cli-memory: drained N facts from <agent> into bead-synth-wiki (dupes K, spooled S)`.

Every Model Gateway (and the bob backend) also accepts an optional `key_name` — a human-chosen LABEL for the configured key, e.g. `key_name: openrouter-prod-key`. It is safe-to-show metadata, not a secret: the dashboard's gateway row displays it as "Using key: `<name>`", or "(unnamed)" when no label is set, so operators can tell keys apart without ever seeing the value. For gateway keys, the row and settings/status APIs also expose `keySHA256`, the lowercase SHA-256 of the exact effective key string Hive will inject through the inference proxy; this lets operators compare Hive with LiteLLM/OpenRouter key-hash displays without revealing the secret. Saving a replacement key refreshes live inference proxy routes for running agents, so the next kick uses the new key without an agent restart. See [`inference-backends.md`](../../docs/inference-backends.md) for a full YAML example.

#### Where a gateway key file may live

`api_key_file` for `governor.litellm` and for every entry under `governor.gateways` is only ever read from the allowed secret dirs: `/secrets` (the Kubernetes Secret projection) and `/data/secrets` (the PVC dir the dashboard writes UI-entered keys to). Any other path is never read, a security gate that stops a config value from turning into an arbitrary file read. To use a Secret, mount it under one of those dirs, for example a `volumeMount` at `/secrets/litellm_api_key`, and point `api_key_file` at the file there.

- **Save.** The dashboard and the config API reject an `api_key_file` outside those dirs with a `400` that lists the allowed dirs and says where to mount the Secret ([#18533](https://github.com/hivecommons/hive/issues/18533)).
- **Boot.** An existing `hive.yaml` with such a path still boots, because the path was already being ignored and the hive has been running on its fallback key. Boot logs a `WARNING:` line for each one naming the field, the path, the allowed dirs and the fix.
- **Runtime.** When a configured path is skipped, the hive logs one `WARN` per path, `configured api_key_file is outside the allowed secret dirs and was skipped`, with `skipped_path` and `effective_key_source` (the source actually used: the Secret mount, the PVC copy, or an env var).
- **Dashboard and API.** The LiteLLM section of `GET /api/config/governor` and each gateway row carry `keySource` (`file:<path>` or `env:<NAME>`), `keySourceDescription` (for example `key from /secrets/litellm_api_key (configured path /secrets-cb/litellm_api_key not allowed)`) and `apiKeyFileAllowed`; the LiteLLM section also lists `allowedKeyFileDirs`. None of them carries key material.

#### Key rotation without a restart

The agent inference proxy (`127.0.0.1:18444`) no longer keeps the key it resolved when an agent's route was set ([#18532](https://github.com/hivecommons/hive/issues/18532)). For `litellm` and named-gateway routes it re-checks the key file every few seconds, and re-reads it when the file's symlink target, mtime or size changed (a Kubernetes Secret update swaps the `..data` symlink). It also re-resolves fully every 30 seconds, so a newly created key file or a changed env var is noticed too. A rotated key therefore reaches the next request without a hive restart.

When the gateway answers `401`, the proxy re-resolves the key once. If that yields a different key, it retries the request once with it, and counts an auth failure only when the retry is also rejected. An unchanged key is not retried. The `inference backend auth failure` WARN carries `key_source` (`file:<path>`, `env:<NAME>`, `static` for a route with a fixed credential such as a minted watsonx IAM token, or `none`) and `key_changed_since_start` (whether the key differs from the first key this process resolved for that backend). It never logs the key.

#### Translator timeouts and bounded retry

The inference translator that carries every agent's model calls to a gateway has no timeout and no retry for a rate limit or server error unless you opt in ([#19057](https://github.com/hivecommons/hive/issues/19057)). Everything below is **off by default**: with the block absent, or every value at its default, the translator behaves exactly as before. Settings are read once at start, so a change needs a restart.

```yaml
governor:
  inference_resilience:
    connect_timeout_s: 0           # TCP connect to the gateway; 0 = off
    response_header_timeout_s: 0   # wait for the upstream to start answering; 0 = off
    idle_stream_timeout_s: 0       # cut a response that sends no bytes for this long; 0 = off
    retry_enabled: false           # bounded retry for 429 and 5xx
    retry_max_retries: 2           # retries after the first attempt (at most 5)
    retry_base_delay_ms: 500       # first backoff step; doubles each retry
    retry_max_delay_s: 20          # cap on one wait and on an honored Retry-After
    tool_result_max_bytes: 32768   # cap on one tool_result block; 0 = the 32 KiB default
```

| Key | Environment variable | Default |
| --- | --- | --- |
| `connect_timeout_s` | `HIVE_INFERENCE_CONNECT_TIMEOUT_S` | `0` (off) |
| `response_header_timeout_s` | `HIVE_INFERENCE_RESPONSE_HEADER_TIMEOUT_S` | `0` (off) |
| `idle_stream_timeout_s` | `HIVE_INFERENCE_IDLE_STREAM_TIMEOUT_S` | `0` (off) |
| `retry_enabled` | `HIVE_INFERENCE_RETRY_ENABLED` | `false` |
| `retry_max_retries` | `HIVE_INFERENCE_RETRY_MAX_RETRIES` | `2` (maximum `5`) |
| `retry_base_delay_ms` | `HIVE_INFERENCE_RETRY_BASE_DELAY_MS` | `500` |
| `retry_max_delay_s` | `HIVE_INFERENCE_RETRY_MAX_DELAY_S` | `20` |
| `tool_result_max_bytes` | `HIVE_INFERENCE_TOOL_RESULT_MAX_BYTES` | `32768` (32 KiB) |

A valid environment variable wins over the yaml key; an invalid one is ignored and named in a start-up warning. Values are whole numbers, and seconds are capped at 3600.

- **Timeouts.** The connect and response-header timeouts apply to the request to the gateway. A non-streaming call only gets headers once the model has finished, so keep `response_header_timeout_s` above your longest healthy generation. The idle-stream timeout counts only time spent waiting for the upstream, from one byte to the next, so a stream that is slow but keeps producing bytes is never cut. A timeout is not retried: a non-streaming call gets the same `502` a dead upstream always gave, and a streaming call ends with an SSE `error` event.
- **Retry.** With `retry_enabled`, a `429` or a `5xx` other than `501` is resent up to `retry_max_retries` times, with exponential backoff (`base * 2^(n-1)`, capped at `retry_max_delay_s`) and jitter in the upper half of each step. A `Retry-After` (seconds or an HTTP date) is honored, plus jitter of up to one base step; one longer than `retry_max_delay_s` is not waited for, and the response is passed to the agent instead. A retry happens only while no byte of the upstream response has been relayed to the agent, so a stream that has started is never replayed (the keep-alive `message_start` and `ping` events below carry no upstream content). The retry resends the translated request that is already held in memory with the same headers and the route's current key, so there is no buffer to size and no body-size cap. The existing single resend after a `401` is separate and unchanged, and key resolution is untouched.
- **Mid-stream death.** A stream that dies after its first byte is logged (`inference SSE translation failed`) and ended with an SSE `error` event instead of `message_stop`, so the CLI does not take the cut response for a complete one.
- **Observability.** Each retry logs `inference upstream retrying` and each timeout logs `inference upstream timeout`, with `backend`, `status` and `agent` (and `attempt`, `delay_ms` or `kind`), never a request or response body and never a header value. Counters `crux.proxy.inference.retries` (attributes `route`, `status`) and `crux.proxy.inference.timeouts` (attributes `route`, `kind` of `connect`, `response_header` or `idle`) are exported through the OpenTelemetry meter.

#### Oversized tool results: cap and spill

On the inference backends the proxy *is* the harness: it builds the model call from the CLI's Anthropic request and forwards each `tool_result` block verbatim. One large output — a full test log, a big diff, a `gh api` dump — can push the turn past the model's context window, and the server then refuses it (the #19913 class). Claude Code and the other CLI backends manage their own context; only requests the proxy builds are touched ([#22342](https://github.com/hivecommons/hive/issues/22342)).

Each `tool_result` is capped at `tool_result_max_bytes` (32 KiB by default), measured on the serialized (JSON-encoded) content string, escapes included. An oversized result keeps a head and a quarter-sized tail around a visible marker — `… N bytes elided …` — and, when the agent's workspace resolves, the full original body is written to `<workspace>/.hive/tool-results/<sha256>.txt` (mode `0600`, content-addressed so a resent result reuses one file). The compacted block ends with `[Full tool result saved to <path>]` so the agent can read or grep the complete output on demand. A named gateway may set its own `tool_result_max_bytes` to tune one backend; `0`, or no gateway override, uses the hive-wide value above.

The workspace is the agent's own directory under the hive work dir (`<work dir>/<agent>`), which is where the manager launches it. A relative path, any `..` segment, or a name that is not a single path element is refused, and an agent whose workspace cannot be resolved gets truncation only — one `WARN` per agent (`tool result compaction: agent workspace unknown, truncating without spill`), not one per request. Requests that are not proxy-built (a CLI talking to its provider directly) are never modified.

#### Streamed responses and the Claude CLI's idle timers

Through a custom `ANTHROPIC_BASE_URL`, the Claude CLI aborts a stream that sends no bytes for 5 minutes, counting the wait for response headers, and one that sends no parsed event for 5 minutes, then retries the request ([Streaming idle watchdogs](https://code.claude.com/docs/en/network-config#streaming-idle-watchdogs)). A model that waits in a gateway queue or reasons for longer than that used to lose the whole generation this way ([#19793](https://github.com/hivecommons/hive/issues/19793)). For a request the CLI asks to stream, the translator therefore:

- answers `200` with `message_start` before it sends the request to the gateway, then writes an Anthropic `ping` event whenever nothing else has reached the CLI for 10 seconds. `HIVE_INFERENCE_STREAM_PING_INTERVAL` (a Go duration such as `5s`, read once) changes the interval; an invalid or non-positive value falls back to `10s` and is logged as a warning. Pings keep the byte-level timers alive while the gateway has not answered yet.
- forwards `delta.reasoning_content` as an Anthropic `thinking` block (`thinking_delta` events). These are parsed events, so a long reasoning phase keeps the event-level timer alive too, and the agent's transcript keeps the reasoning. The block is not sent back to the gateway on the next turn.
- flushes every event as soon as it is written.

Because the `200` has already gone out, a gateway failure on a streamed request (unreachable, a non-2xx status, or a broken stream) reaches the CLI as an SSE `error` event, not as an HTTP status. The message is the same `inference backend returned <status>: ...` or `inference backend unreachable: ...` text, and the error type follows the status: `rate_limit_error` for `429`, `overloaded_error` for `503` and `529`, `authentication_error` for `401`, `api_error` for other `5xx`. Non-streaming requests are unchanged.

If a turn is still cut, raise the CLI's own limits: `CLAUDE_STREAM_IDLE_TIMEOUT_MS` (5 to 30 minutes) lengthens the watchdogs, and `API_FORCE_IDLE_TIMEOUT=0` turns the body idle timeout off. Hive does not set either. An agent in a tmux pane inherits the hive process's environment, so setting them in the hive container's environment reaches the CLI; a sandbox Job runs in its own pod and does not inherit it.

#### Headless turns (`headless_turns`): one `claude -p` per kick

A translator-routed agent (`vllm`, `llm-d`, `litellm`, `watsonx` or a named gateway) normally runs the interactive Claude CLI resident in its pane. Anthropic counts that as interactive Claude Code even when the route ends at Anthropic with a Console API key, and the monthly API credits that come with Max, Ultra and Team plans do not pay for interactive Claude Code: the request fails with `Your credit balance is too low` while the credit sits unspent. Per Anthropic's [help article](https://support.claude.com/en/articles/17154008), `claude -p` run with an API key from the linked Console organization is billed as Agent SDK usage, which those credits do cover ([#19902](https://github.com/hivecommons/hive/issues/19902)).

`headless_turns: true` on an agent switches it to that mode. It is off by default:

```yaml
agents:
  ci-maintainer:
    backend: litellm
    model: anthropic/claude-sonnet-5-5
    headless_turns: true
```

- **What changes.** The pane holds a shell instead of a resident CLI. Each kick runs `hive claude-turn`, which starts one `claude -p --input-format stream-json --output-format stream-json` with the agent's usual launch flags (model, `--bare --settings`, the GitHub-write and host-state deny rules, tool rules, MCP flags), feeds it the prompt on stdin, and renders its output as plain pane text. The pane shows `HIVE_CLAUDE_HEADLESS_RUNNING` while a turn runs and `HIVE_CLAUDE_HEADLESS_READY` at the prompt, which the kick, busy and turn-end gates read.
- **What does not change.** The CLI still talks to Hive's translator, so the real gateway key stays out of the agent's environment, `/v1/models` discovery, metering, key rotation, the opt-in timeouts and retries, and spending-limit detection all work as before. Hive does not edit the CLI's requests or its system prompt.
- **Continuity.** The first kick after a launch starts a new session; later kicks resume it by id (`--resume`). `clear_on_kick: true` (the default) starts a new session on every non-resume kick, which replaces the interactive `/clear`. If the recorded session can no longer be resumed, the turn starts a new one and says so in the pane.
- **What is skipped.** There is no idle placeholder kick at launch (a headless turn is a full model call), no consent-screen watcher, and no post-kick "continue" or action nudges, because the pane is a shell between turns and each turn ends when `claude -p` exits. PR follow-up resume kicks are refused, as for headless agy.
- **Setting it.** Use the **Headless turns** toggle in the agent's Settings dialog (General section); saving it writes the config file, the dashboard overlay and `/data/agent-configs/<agent>.yaml` together and restarts the agent. A hand edit to the agent file or to the agent's block in the config file also takes effect at the next boot or reload: on a Kubernetes spoke an opt-in in either layer is no longer replaced by the dashboard overlay's older copy of the agent. An explicit `headless_turns: false` is kept as a real value: turning the toggle off writes `false` to the config file, the overlay and the agent file, and that overlay `false` overrides a `true` in the ConfigMap seed, which the dashboard cannot rewrite.
- **Scope.** The setting applies only to translator-routed agents; it is ignored on `claude` (subscription) and every other CLI backend, and when `launch_cmd` is set. Whether a given request is covered by subscriber credits is Anthropic's decision; Hive only changes how the CLI is started.

### Claude Managed Agents hosted execution

Claude Managed Agents is an external hosted engine, not a `backend:` value.
The prototype is linked only with `extwork_claude_managed_agents` and is
selected under `runs.external.claude_managed_agents`. It requires a Claude
`self_hosted` environment in the contributor-private spoke with
`forced-egress` or `proxy-only` policy. The worker receives its environment key
and per-session work secret; it never receives `ANTHROPIC_API_KEY`.

```yaml
runs:
  external:
    claude_managed_agents:
      enabled: false
      mode: shadow                         # report-only is the dispatch posture
      endpoint: https://api.anthropic.com
      workflow_version: claude-managed/2026-04-01
      agent_id: agt_private
      agent_version: 1
      toolset_version: hive-tools/1
      environment_id: env_private
      environment_type: self_hosted
      network_policy: forced-egress
      api_key_env: ANTHROPIC_API_KEY       # reference only; never the value
      model: claude-sonnet-4-6
      state_dir: /data/extwork/claude-managed-agents
      daily_budget_cents: 2500             # hard USD 25/day maximum
      github_write_path: none
```

The adapter performs an authenticated `GET /v1/environments/{id}` before
creating a session, pins the agent/toolset versions, sends the bounded prompt
and repository workspace, and records `span.model_request_end` token events in
`data.metrics_dir`. Event IDs are deduplicated across restarts. Session
`list_cost`, active seconds, and web-search counts are kept in the durable
managed-agents ledger; the session budget is the remaining daily cents. Set
`github_write_path` to `none` or `proxy` for a report-only spoke. Any other
value (a direct GitHub resource, vaulted secret, GitHub MCP path, or
`direct_github_write`) is rejected when the adapter is built. `endpoint` must
be `https` unless its host is loopback, because the vendor API key is sent on
every request. The hosted worker has no GitHub path in this prototype; the
`POST /pulls` and `PUT /pulls/{n}/merge` proxy denial tests from #14124 are not
yet covered.

Kubernetes manifests for deploying inference backends (vllm Deployment, EPP RBAC, kustomization) are in [`deploy/inference/`](../deploy/inference/).

Agents can inspect peer panes with `hive-panes [lines]` when the deployment includes `src/deploy/hive-panes.sh`. It reads pluk JSONL logs from `/var/run/pluk/logs`, skips the calling agent named by `HIVE_PROXY_AGENT`, strips terminal escapes, and prints the last N raw-output lines for every other agent. Use it for situational awareness; it is read-only and does not attach to another agent's tmux session. See [Agent peer-awareness logging](agent-logging.md) for the pluk log format, when it's available, and its retention behavior.

Every discovery probe is best-effort: a failed or absent probe falls back to a current static list, so a model dropdown is never empty. Fallback entries are marked "unverified" in the UI.

An agent whose backend is a model gateway (OpenRouter, LiteLLM, vLLM, llm-d, watsonx or a custom OpenAI-compatible endpoint) does not use a CLI's static list at all. It inherits the gateway's live `/v1/models` list: the model dropdown, the Default Model picker and auto-heal all read what the gateway currently serves. The same holds for any CLI you point at a gateway, because its model is then whatever id the gateway accepts. Only the CLI-native backends (claude, copilot, codex, gemini, goose, agy, omp, bob, pi) ever fall back to a static list.

Static lists drift as vendors ship models, so two checks keep them honest:

- `TestStaticModelListsShape` (in `src/pkg/dashboard`) fails a PR if any static list is empty or has duplicates, or if a first-paint copy in `static/index.html` disagrees with its Go list.
- The weekly [Static model list freshness](../../.github/workflows/static-model-freshness.yml) workflow compares the lists with public, keyless sources. It reports on every release line that ships the lists, one section per line: v5 (which still ships the lists and publishes only `v5-latest`, [#25245](https://github.com/hivecommons/hive/issues/25245)) and the repository's default branch, v6 (which owns `candidate` and the `stable`/`latest` promotion; `edge` is built from `v7`), so drift on the branch new work lands on is never hidden by a hardcoded checkout. The OpenRouter catalog is used directly for the curated OpenRouter suggestions, and for Claude, Gemini and OpenAI ids mapped onto `anthropic/`, `google/` and `openai/`. A curated OpenRouter id missing from that catalog is verified drift and keeps the tracking issue actionable; a miss or a newer same-family id in a CLI fallback list is only a hint, because confirming it needs the CLI's own catalog, so it appears under "Needs a human check (not actionable)" and does not count as drift. npm release versions of the CLIs are included as context. The workflow keeps one tracking issue (label `static-model-freshness`) up to date. Catalogs that need auth (Claude OAuth `/v1/models`, the Copilot SDK, the Codex app server, Kiro, agy, omp, goose, bob) are not compared; the CLIs are probed live at runtime instead.

### Model pinning and auto-switching

Each agent shows a 📌 pin on its CLI and its model in the dashboard. The semantics are deliberately narrow — a model changes out from under you in exactly two cases:

1. **Unpinned + governor.** The governor may auto-select a different model (budget, mode). A pin blocks this — and *only* this. Your own explicit switch always goes through; it simply retargets the pin to the new model, so the agent stays pinned.
2. **Discovery says the model is gone.** When a *genuine* (non-fallback) discovery returns a model set that no longer contains an agent's selected model — a key swap or endpoint change stripped the entitlement — the agent is switched to the first available model, with a toast. A static-fallback list never triggers this, and a model that is still present is never re-selected.

Pin a model when reproducibility matters more than the governor's budget optimizations. Leave it unpinned when you want the hive to manage cost for you.

### Disabling a backend spoke-wide

A top-level `backends:` block restricts which backends agents on this spoke may be placed on ([#11310](https://github.com/hivecommons/hive/issues/11310)):

```yaml
backends:
  allow: [claude, codex]   # empty or omitted = every backend is allowed
  deny: [copilot]          # deny wins over allow
```

Names compare case-insensitively; an empty `backend:` (the hive default) is always allowed. The list is enforced where placements are decided:

- **ACMM pack apply** never places an agent on a disallowed backend. A pack agent whose pack backend is disallowed gets the first allowed `allow` entry instead (or the hive default when `allow` is empty), without the pack's model, so the replacement backend uses its own default model. A pack-owned agent already on a now-disallowed backend is moved the same way on the next apply, and so is an agent whose hand-set backend (no `backend_owner:` line) is disallowed — that one is logged at WARN because it overrides an operator's edit. Backends an operator explicitly chose (operator-owned) are left alone; the deny list is checked when the backend is set, not on later applies.
- **ACMM pack agents follow the hive's inference gateway** ([#14678](https://github.com/hivecommons/hive/issues/14678)). When every backend you picked yourself (operator-owned — and any inference backend or gateway name with no `backend_owner`, e.g. one written straight into `hive.yaml`, since a pack never writes one) names the same inference backend or configured gateway, and more than half of the other enabled agents already run on it, a pack agent whose pack backend is a subscription CLI is placed on that gateway instead, with no `model:` so the gateway's default model applies — or, when the gateway has no default model, with the model your agents on it run (from their `model:` or the model picked on their dashboard card; the most common one if they differ), so it never launches without a model. An agent the watchdog paused for crash-looping without a model is resumed once it gets one. This applies to agents a level creates and, on every apply (each restart), to existing agents whose backend is still pack-owned — so after an upgrade the L2 `supervisor`/`brainstorm` may move from `copilot` onto your LiteLLM gateway alongside the new `reviewer`. An operator-owned `backend:` or a legacy `backend:` without an owner is never moved, a hive with an operator-picked CLI agent or with only a minority of agents on a gateway is left as is, and a pack that itself names a gateway or whose backend the `backends:` list replaced is not redirected.
  If no operator model is available on a later apply, a model already written on a pack-placed gateway is retained until an operator model or gateway default becomes available. If no operator backend pick remains (for example after runtime overrides are lost), gateway placements retained on two or more pack-owned agents still count toward the hive's gateway, so agents added at a later level follow it too ([#16740](https://github.com/hivecommons/hive/issues/16740)). The same unanimity, majority, and `backends:` allowlist checks apply. A new operator backend pick takes precedence over retained placements, and a new operator model takes precedence over retained models. Runtime overrides remain separately stored in hive-state.json.
  When reconciliation changes a gateway-routed agent's model, the log identifies the previous value as `old_model` and the replacement as `gateway_model`.
- **`PUT /api/config/agent/{name}/models`** rejects a placement onto a disallowed backend with `400` and a message naming it.

### Switching many agents at once (Governor bulk switch)

To move several agents to another provider or model — for example claude ↔ copilot and back — open **Settings → Governor → Agents**, tick the agents (the header checkbox selects every agent matching the filter box), and use the action bar: **Switch backend…**, **Switch model…** or **Undo last switch**. The dialog lists each agent's current backend/model → new backend/model with a per-agent verdict before anything is written; **Apply** changes only the valid rows, and rejected rows (disallowed or unauthenticated backend, a model the target backend does not offer) are listed with the reason rather than skipped silently. When the target backend has an equivalent of the agent's current model (Claude ids are rewritten between the claude and copilot spellings), it is kept; otherwise pick a model, or leave it empty to keep the model where valid.

```
POST /api/config/agents/bulk-models      {"agents": ["scanner","architect"], "backend": "copilot", "model": "", "dry_run": true}
POST /api/config/agents/bulk-models      {"undo": true}
GET  /api/config/agents/bulk-models/last
```

The endpoint is owner-only and runs every agent through the same validation as `PUT /api/config/agent/{name}/models`, including the `backends.allow`/`deny` list, so results match a single edit. The config is saved once and each changed agent is applied live without a restart of the hive; as with the single endpoint, an agent whose backend or model changed is restarted, so a kick in flight is interrupted rather than finished on the old backend. Each changed agent gets an `agent_models_bulk` audit entry with before and after. The previous assignment of the last switch is stored in `/data/bulk-models-last.json`; **Undo last switch** restores exactly those agents and is itself recorded, so pressing it again switches forward again.

### Changing backend and model together: use the atomic endpoint

Three API routes can change an agent's method or model. If you are changing **both**, use the single atomic one:

```
PUT /api/config/agent/{name}/models     {"backend": "codex", "model": "gpt-5-codex"}
```

The other two set one field each and are fine on their own — but using them **in sequence** to change both is a live footgun ([#5698](https://github.com/hivecommons/hive/issues/5698)):

```
POST /api/switch/{agent}/{backend}      # then
POST /api/model/{agent}/{model}
```

There is no transaction across those two calls. If the second fails, times out, or is simply never made, the agent is left with the new backend and the **old** backend's model — a pair like `codex --model claude-opus-5` that cannot launch. The failure does not surface at set time; it surfaces later as a dead pane.

The three routes differ in ways that matter here:

| | `switch` + `model` (two calls) | `PUT .../models` (one call) |
|---|---|---|
| Backend and model applied together | **no** — separate requests | **yes** |
| Backend value validated | yes | yes |
| Model value validated | yes, but see below | shape only — see [Model ids are checked when you save them](#model-ids-are-checked-when-you-save-them) |
| Restarts the agent | yes, **once per call** | yes, **once**, when the backend, model or effort changed |
| Claims operator ownership | yes | yes |

Two consequences worth knowing:

- **Model validation does not save you here.** `POST /api/model/...` checks the model against the agent's *current effective* backend, and deliberately fails **open** when that backend's model list cannot be enumerated (see `validateModelForAgent`). Codex is exactly such a backend, so `switch` to codex followed by `model` set to a Claude id is accepted. Reverse the order and the model is validated against the backend you are about to leave. Neither order gives you a checked pair.
- **The atomic route restarts the agent once.** It persists the pair, applies it to the live launch configuration, and restarts the agent a single time when the backend, model or effort changed ([#7374](https://github.com/hivecommons/hive/issues/7374)). The two-call path pays for two restarts. A save that changes nothing restarts nothing.

### Model ids are checked when you save them

Every path that sets an agent's model checks the id against the backend it will launch on: `PUT /api/config/agent/{name}/models`, the Settings dialog (`PUT /api/config/agent/{name}/general`), `POST /api/model/{agent}/{model}` (the card dropdown, `hivectl agent model-set` and the admin MCP `agent.model` operation), and adding an agent with a model.

The rule has two levels, because no model list is ever complete:

| The id is… | Example | Result |
|---|---|---|
| Malformed for the backend | `claude-sonnet-5.5` on `claude` | **Refused** with `400` and the dashed spelling suggested. Anthropic model ids are dash-separated, and Claude Code refuses the dotted form. |
| Well-formed but not in hive's list | `claude-sonnet-9-9` on `claude` | **Saved**, and `PUT .../models` adds a `warning` field to its response. The id may be a model newer than the list. |
| In the list | `claude-sonnet-5-5` on `claude` | Saved, no warning. |

The shape rule applies only to bare `claude-…` ids on the `claude` backend. The dotted spelling is correct elsewhere: Copilot's ids for the 4.x and 5.5 families are dotted (`claude-sonnet-5.5`), and inference backends and gateways pass ids through verbatim (`anthropic/claude-opus-4.8` on OpenRouter). Bedrock (`us.anthropic.claude-…`) and Vertex (`claude-…@date`) ids are not affected.

The "known list" for the warning is the backend's last model discovery result, or the static fallback list in `src/pkg/dashboard/cli_models.go` when there is none. Saving never runs a discovery probe. `POST /api/model` keeps its stricter rule: when a live, authoritative list is cached, an id not on it is refused.

If the CLI refuses a model anyway, the agent shows the error and backs off instead of restart-looping. See [An agent shows "model … rejected by the CLI"](troubleshooting.md#an-agent-shows-model--rejected-by-the-cli).

### When an agent config save fails

`PUT /api/config/agent/{name}/general`, `.../cadences` and `.../models` answer `200` only once the change is written to the config file ([#19847](https://github.com/hivecommons/hive/issues/19847)). They validate the whole request first and change nothing in memory when the request is refused:

- **`400`** for an invalid value, including a cadence for a governor mode the hive does not define.
- **`409`** when the hive has no writable config source, so the change would be lost on the next restart.
- **`500`** when the write fails. The message names the error, and the in-memory config is put back as it was.

### Switching the method or model of an agent that is not running

`POST /api/switch/{agent}/{backend}` and `POST /api/model/{agent}/{model}` accept a change for any **configured** agent, not only a live one ([#18905](https://github.com/hivecommons/hive/issues/18905)). An agent can be configured but absent from the runtime (stopped, held back by the ACMM level gate) or present but paused:

- **Not in the runtime (stopped or gated):** the choice is persisted to both config layers (`hive.yaml` and the per-agent overlay, see [config-layering](config-layering.md)), marked operator-owned, and nothing is restarted. The model is validated against the agent's saved backend and a backend against the supported list or a configured gateway name, exactly as for a running agent.
- **Paused or stopped in the runtime:** the override is set and persisted as usual, but the agent is **not** restarted, so a model change does not wake a paused agent.

In both cases the response is `{"ok": true, "applied": false, "message": "saved; applies when <agent> starts", ...}` and the dashboard shows that message instead of "session restarted". A live switch is unchanged and carries no `applied` field. A name that is neither running nor configured still fails with `400` and `agent <name> not found (valid agents: ...)`.

On the dashboard, switching an agent's method, model or reasoning effort keeps the page where it was: the re-render re-pins the window to the same agent card, returns focus to the dropdown you used (including after the model list reloads), and never re-sorts the cards ([#18906](https://github.com/hivecommons/hive/issues/18906)).

### `launch_cmd` and `backend`

`backend` is the operator-owned field; `launch_cmd` is derived from it. The two must agree: a `launch_cmd` whose executable is a different agentic CLI than `backend` names (say `backend: codex` next to `launch_cmd: /usr/bin/bob …`) is rejected by config validation, because the agent would be launched as one CLI and health-checked as another. Hive enforces this on every path that can move the two apart:

- **Changing the backend clears a contradicting `launch_cmd`.** `POST /api/switch/{agent}/{backend}`, `PUT /api/config/agent/{name}/models` with a `backend`, and an ACMM pack apply that moves an agent's backend all drop a `launch_cmd` that launches the *previous* CLI, and log `launch_cmd cleared on backend switch` with the agent, the previous command and the new backend. The agent then launches on the new backend's default command. A `launch_cmd` that already launches the new backend, or a wrapper script that does not name a CLI, is kept.
- **Saves refuse the contradiction.** `hive.yaml` and per-agent overlay writes validate the pair and return an error (surfaced as a 400 and a dashboard alert) rather than persisting a config the next boot would reject.
- **Boot degrades instead of failing.** If a hive still boots with the contradiction in its base config (written by a version before this check), the loader drops that agent's `launch_cmd`, keeps `backend`, logs `config: dropped launch_cmd that contradicts the agent's backend …` at ERROR, and raises a dashboard alert per affected agent. The hive stays up; save the agent once from the dashboard (or fix the file) to clear the alert. A contradiction in a *per-agent overlay* is handled by the older rule: the overlay file is skipped and the agent falls back to its `hive.yaml` entry.

## Cadences and the governor

Agents don't schedule themselves. The **governor** evaluates the work queue every `eval_interval_s` (default 300s), computes a mode from queue depth — **idle → quiet → busy → surge** (default thresholds: quiet > 2, busy > 10, surge > 20 **per watched repo**; override with `threshold:`) — and kicks each agent on the cadence that mode assigns it:

```yaml
governor:
  eval_interval_s: 300
  modes:
    busy:
      threshold: 16        # queue depth that activates this mode
      supervisor: 5m       # per-agent kick interval in this mode
      scanner: 15m
      reviewer:
        times: ["09:00", "17:00"]
        days: ["mon", "tue", "wed", "thu", "fri"]
        tz: America/New_York
      release:
        cron: "30 9 * * 1-5"
        tz: America/New_York
      ci-maintainer: 1h
      architect: pause     # "pause" stops kicks for this agent in this mode
```

- **Thresholds scale with repo count.** The *default* thresholds above are per-repo bases, multiplied by `len(project.repos)` — so `surge` is 20 on a 1-repo hive and 780 on a 39-repo one, and the mode ladder means the same thing at any hive size. A `threshold:` you set yourself is used verbatim and never scaled. Tune the curve with `governor.threshold_scaling` (`linear` default, `sqrt`, `none`). See [Governor mode thresholds](governor-thresholds.md), which also covers the ACMM-pack interaction.
- **Mutually exclusive modes.** Each per-agent, per-mode cadence is either an interval (`5m`, `2h`, `pause`) or a time-of-day schedule — never both. Config load and API writes reject mixed forms with a 400/error.
- **Time-of-day schedules.** Use `times: ["HH:MM"]` with optional `days` (`mon` … `sun`) and a required IANA `tz`. The timezone is stored explicitly and displayed with the schedule; it does not float with the viewer.
- **Advanced cron.** Power users can provide a constrained five-field cron expression plus `tz`. Hive evaluates these with robfig/cron and schedule-local timezone handling.
- **Governor-mode semantics.** Time-of-day schedules fire at their exact wall-clock times. Governor mode only selects whether that mode's schedule is active; quiet/busy/surge multipliers do not scale exact times. `pause`/`off`, paused agents, on-demand agents, non-kick channels, and budget gates still suppress kicks.
- **Downtime catch-up.** If Hive was down at a scheduled time, restart/eval grants at most one catch-up kick when the missed occurrence is within the last 10 minutes. Older missed occurrences are skipped and the next future occurrence is used.
- **Per-agent, per-mode intervals.** Anything Go's duration parser accepts works (`5m`, `2h`) for interval mode.
- **Pausing.** To stop one agent entirely, use **⏸ pause** on its card on the **Agents** page (**▶ resume** brings it back). To pause it in one governor mode only, open **Settings → Agents**, click the agent's name, and choose **Off** for that mode on its **Cadences** tab. The file-level equivalent is the cadence value `pause` (or `paused`), which suspends an agent for that mode without disabling it.
- **On-demand agents** (`on_demand: true`) are skipped by the governor timer entirely — they run only when explicitly triggered (`brainstorm` works this way).
- **Continuous agents** take another work prompt after their current turn finishes and a cooldown expires. Configure this per mode in the dashboard's **Cadences** form; see the settings and diagnostics below.
- **Budget.** When the weekly token budget is exhausted, kicks are suppressed hive-wide (exempt agents excepted) until the period rolls over.

Set `stale_timeout` with your cadences in mind: an agent kicked every 4h with a 30-minute stale timeout will look dead between kicks. The shipped packs use "longest cadence × 2".

Cadences are not the only way an agent gets kicked: the additive `triggers:`
config key declares CEL rules that kick a named agent directly off a
source-control event (issue opened, PR opened, a label applied, a comment
posted), independent of the governor's queue-depth cadence. See
[CEL-based agent triggers](cel-triggers.md).

### Queue categories and mode policies

Every agent has a **queue category** (`queue_effect`) describing what it does to the work queue:

| Category | Built-in agents |
| --- | --- |
| `produces` — opens new work | strategist, outreach, architect, quality, sec-check, redteam, telemetry, guide, operations |
| `resolves` — drains existing work | scanner, adjudicator, dedupe, ci-maintainer |
| `gates` — reviews or checks work | reviewer, final-review, supervisor |

These are the same classes as in [Queue-effect classes, Drain mode and the auto-balancer](#queue-effect-classes-drain-mode-and-the-auto-balancer). The default comes from the agent's name, then its `role`; set `agents.<name>.queue_effect` to override it, and replicas inherit their base agent's value. An agent that matches none of these and sets no `queue_effect` has no category, and mode policies leave it alone. `/api/status` reports the effective category on each agent as `effect` (`unknown` when uncategorised), and Drain mode and the auto-balancer act on that same value.

The class also decides what a contributor relay holding the role is handed. A relay whose role is `produces` and has no item lane to claim from (for example `redteam` or `strategist`, whose lane is the cadence lane: its one item is the role's due turn, which a lane worker claims, never the websocket selector; see the lane column in [clanker-hive-agent-roles.md](clanker-hive-agent-roles.md)) is never given issue or pull request fix work, pulled or pushed: its turns come from its own cadence, so a request for work is answered at once with `task_unavailable`, reason `agent_role_no_work_lane` and a message beginning "nothing due". To let such a role take fix work, set `agents.<name>.queue_effect: resolves`; it is then no longer a producer and is offered fixes like any other relay ([#26207](https://github.com/hivecommons/hive/issues/26207)). Such a relay is idle in the coverage sense: after the two-minute window described under `contributor_first` below it stops covering its role, so its presence alone never withholds the resident agent's kicks. A role that is not a producer but still gets `agent_role_no_work_lane` — the selector refuses a lane to any role whose work is not issues, for example `ci-maintainer` — is answered by that refusal instead and counts as idle the same way.

A mode can then set cadences for a whole category in one line with `policies`:

```yaml
governor:
  modes:
    surge:
      threshold: 20
      policies: {produces: pause, resolves: keep, gates: keep}
      scanner: 90m         # not the level pack's value: a hand-tuned cadence wins over the policy
```

Each policy value is `keep` (leave the category's cadences as configured), `pause`, `continuous`, or an interval such as `30m`. When the config loads, the policy sets that cadence for every agent in the category unless that agent (or its base agent) already has an explicit cadence in that mode, so hand-tuned cadences keep their behaviour. A cadence is explicit when an operator owns it (one set in the dashboard's Governor grid or agent editor, recorded under `governor.cadence_owners`) or when it differs from the cadence the active `acmm_level` pack seeds for that agent and mode. A cadence equal to the pack's seed is treated as pack-owned and the policy replaces it; in the example above, `scanner: 4h` would be replaced at levels 2–5, whose packs seed exactly that, while `90m` is kept. With no `acmm_level`, every cadence already in the mode wins. A save writes the `policies` line back, together with the cadences it replaced, not one compiled cadence per agent, so removing the policy restores them. A config without `policies` behaves exactly as before.

### Continuous scheduling: configure and verify

Set the mode's cadence to `continuous` (case-insensitive), for example `agents.scanner.cadence.surge: continuous`, with `busy: 1h`, `quiet: 6h`, and `idle: off`. No name, including `scanner`, receives special behavior. The legacy `continuous: true` shorthand enables continuous scheduling in every non-QUIET mode; prefer per-mode values for new configuration. An active cadence entry is still required in the current mode.

The manager waits for the CLI to return to its input prompt, records the turn end, and schedules the next kick at `ended_at + continuous_cooldown` (default `60s`). Enabling continuous on an idle agent, including by entering a continuous mode, schedules the first kick after one cooldown. When a non-continuous mode is selected, pending continuous work is cleared; an agent configured continuous only in other modes reports `continuousBlocked: "not_in_mode"`.

**Timed boost.** An owner can run selected agents continuously, in whatever mode the governor is in, for a limited time. By default a boost selects every `scanner`-role agent and its replicas; `agents` may name other agents or roles, such as `reviewer`, and `autoscaleMax` also runs their autoscaled lanes at `autoscale.max`. The duration defaults to 24 hours and may be 1–72 hours. A boost is runtime state with an end time, not a config edit: it survives a restart, and ending it restores the configured cadences without changing saved configuration. It is temporary and costs tokens at the continuous rate; holds, pauses, quota and rate-limit backoff, provider budget gates and every merge rule still apply.

A boost ends at the first of:

- its end time;
- an empty contributor queue: no actionable issues, and for a selected agent that is not a scanner, no open PRs either;
- the token budget reaching `continuous_budget_pct` for every agent it selects. When `governor.budget.total_tokens` is 0 the subscription usage gauge, the most-used provider's plan usage, is the budget;
- an owner stopping it.

Owner-only API: `GET /api/governor/boost` reads the state (`active`, `startedAt`, `expiresAt`, `startedBy`, `agents`, `autoscaleMax`, and `issuesTaken`, the kicks delivered to boosted agents since the start); `POST /api/governor/boost` with `{"duration":"2h","agents":["scanner"],"autoscaleMax":false}` starts or replaces the boost, answering `400` for a duration outside the range or an unknown agent or role; `DELETE /api/governor/boost` stops it. The admin MCP write operation `governor.boost` starts (`duration`, optional `agents` and `autoscale_max`) and stops (`stop: true`) through `write_preview` / `write_confirm`, and `hive_status` reports the boost state. Every start, stop and end is written to the audit log as `governor_boost_started`, `governor_boost_stopped` (`reason=operator`, `queue_empty` or `budget`) or `governor_boost_expired`, with `started_by` naming who started the boost; an automatic end is recorded under the user `system`.

Dashboard: owners see a **Boost for** control on the Governor card, a duration picker (1h to 72h, default 2h) and a **Boost** button that calls `POST /api/governor/boost`. While a boost runs, the card shows a banner with the end time, who started it, the issues taken so far, and a **Stop** button that calls `DELETE /api/governor/boost`. The control is hidden for non-owners.

**Check it:** agent settings expose per-mode **Continuous**. The read-only Governor cadence table shows `∞ continuous`. `/api/status` reports `lastKickEnd`, `idleSince` while waiting, and the per-agent `continuousModes`, `continuousKicks`, and `continuousTokens` counters.

**The same safety gates still apply.** Continuous never interrupts a busy turn and respects `enabled: false`, operator/fleet-breaker pause, mode `pause`/`off` (including QUIET pauses), on-demand, non-kick channels, token/provider holds, rate-limit/quota backoff, and upgrade/restart holds. Failed deliveries, such as “CLI did not reach input prompt,” use capped exponential backoff.

| Setting | Default | Operational effect |
| --- | --- | --- |
| `continuous_cooldown` | `60s` | Wait after a completed turn before trying another kick. |
| `continuous_turn_ceiling` | `45m`; `-1` disables | If the most recent kick has no reported outcome by this time, warn, record `presumed-ended`, increment `presumedTurnEnds`, and re-arm after the cooldown. Delivery still refuses to type into a Working pane, so this is not permission to interrupt a long turn. |
| `continuous_budget_pct` | `80` | At this percentage of `governor.budget.total_tokens`, stop only the continuous loop and resume normal cadence. Status reports `continuousBlocked: "budget"`. |

<details>
<summary>Scheduler timing and recovery reference</summary>

The run loop wakes at the cooldown time, bounded to one early evaluation per 30 seconds, rather than waiting for `eval_interval_s` / `eval_interval_webhook_s`. If evaluation skips the agent for a gate the governor does not track (dashboard pause, first-scan deferral, provider-budget gate, upgrade drain), that wake backs off 1m, 2m, … up to 15m until the schedule changes.

This avoids leaving a continuous reviewer idle until the next webhook-healthy spoke evaluation, which may be 15 minutes away. Turn-end detection is a terminal-pane heuristic. Missing that signal previously left an idle continuous agent with no further kicks until restart; the turn ceiling now bounds that failure. Re-arming schedules an attempt, not a bypass of delivery checks.

</details>

### Repo-scoped cadences (`cadence_scope`)

By default the governor runs ONE mode for the whole hive: total queue pressure
picks idle/quiet/busy/surge, and every agent gets one timer. On a many-repo
hive that aggregate can mislead in both directions — one hot repo drags every
repo's agents into surge cadences, or a hot repo's backlog is diluted below
the (repo-count-scaled) thresholds by dozens of quiet repos. `cadence_scope`
(#6932) lets the governor resolve a mode **per repo** instead. The hive-wide switch is **Settings → Thresholds → Cadence mode scope** (`governor.cadence_scope`); the per-agent `agents.<name>.cadence_scope` opt-in has no dashboard control yet and is set in `hive.yaml`. File-level equivalent:

```yaml
governor:
  cadence_scope: per_repo   # aggregate (default) | per_repo

agents:
  scanner:
    cadence_scope: per_repo # per-agent opt-in — only agents that ask get split timers
```

- **Two switches, both required.** `governor.cadence_scope: per_repo` turns on
  per-repo mode resolution; each agent still keeps its single aggregate timer
  unless it *also* sets `cadence_scope: per_repo`. Replicas inherit the base
  agent's setting. Either value may be `aggregate` (or omitted) to keep the
  historical one-timer behavior.
- **Base thresholds, unscaled.** In per-repo scope each repo's own actionable
  queue depth (issues + PRs) is compared against the **base** thresholds —
  repo-count [threshold scaling](governor-thresholds.md) does not apply,
  because the comparison is already per-repo.
- **One timer per repo.** An opted-in agent gets a cadence entry — and
  last-kick bookkeeping — per successfully scanned repo, keyed `agent|repo`.
  Repos in different modes kick the same agent at different intervals.
- **Live control.** The owner-only `GET`/`PUT`
  `/api/config/governor/cadence-scope` routes read and set the hive-level
  scope at runtime; see the [API reference](api-reference.md).

### Budget pace offload

When the inference budget is on pace to run out before the window resets, the
governor can suggest a hive agent role that a connected contributor could take.
This is advice only: it never moves a role. To have contributors do a role's
work on their own inference, use
[contributor-first lanes](#contributor-first-lanes-contributor_first).

```yaml
governor:
  budget:
    pace_offload: recommend      # off | recommend (on is accepted and means the same as recommend)
    pace_offload_policy:
      upper_ratio: 1.2           # recommend a role while actual / expected spend is above this
      lower_ratio: 1.0           # stop recommending below this; must be below upper_ratio
      max_roles: 2               # roles recommended at once
      min_step_minutes: 30       # minimum time between two recommendation changes
      never_offload: [ci-maintainer] # roles never recommended
      stopped: false             # stops the recommendation entirely
      min_elapsed_pct: 5         # no pace before this much of the window has passed
      role_cooldown_steps: 4     # step cool-downs before a role is recommended again
```

The pace compares the spend so far with the spend expected at this point of the
window (`governor.budget.total_tokens` over `period_days`): a ratio of 1 is on
pace, 1.5 is spending half as fast again. Each tick the governor ranks hive
agent roles by spend (the supervisor is never offered) and picks the connected
contributor relays that could take one: online, with a model the hive accepts,
in an approved tier (`trusted`, `merger` or `advisor`) and not already working
that role. It logs the step it recommends whenever that changes.

**Advice only.** In every mode, `on` included, the governor only shows the
recommendation. Read it at
`GET /api/governor/budget-pace` or with the admin MCP's `budget_pace_read`;
`acting` is `false` and, under `on`, `note` says so. With no token budget
(`total_tokens: 0`), the pace uses the longest account-wide window the
subscription reports, usually the weekly one, and `source` is `usage_gauge`.

The mode, both ratios and `never_offload` can also be set in **Settings →
Governor → Budget** or with the admin MCP's `budget.update`.

## Queue-effect classes, Drain mode and the auto-balancer

Every agent belongs to one of three queue-effect classes ([#22459](https://github.com/hivecommons/hive/issues/22459)). The class is derived from the agent's role, so replicas (`scanner-2`) inherit it from their base name; an unclassified agent is `unknown`. Set `agents.<name>.queue_effect` to override it (see [Queue categories and mode policies](#queue-categories-and-mode-policies)).

| Class | Agents | What it does to the queue |
| --- | --- | --- |
| `produces` | strategist, outreach, architect, quality, sec-check, redteam, telemetry, guide, operations | Adds work: proposals, findings, reports |
| `resolves` | scanner, adjudicator, dedupe, ci-maintainer | Removes or advances work: decisions, dedupe, CI fixes, verification and closure |
| `gates` | reviewer, final-review, supervisor | Judges work without changing the queue: reviews, watchdogs |

`guide` and `operations` were `gates` and `resolves` before [#26131](https://github.com/hivecommons/hive/issues/26131). Their turns file issues, so they are producers now. Besides Drain mode, three things follow from the class on a hive that does not override it: a mode `policies.produces` line now sets their cadence (and `policies.gates` / `policies.resolves` no longer do), the auto-balancer may suggest pausing them in surge and restoring them in quiet, and they show the `P` badge and count under the Producers chip. To keep the old class on a hive, set `agents.guide.queue_effect: gates` or `agents.operations.queue_effect: resolves`. `brainstorm` has no built-in class.

The left-menu agent list shows each agent's class as a one-letter badge (`P`/`R`/`G`), and `/api/status` carries the class as `agents[].effect`. The classes exist so the single "pause everything that produces" control has a definition to act on.

### Drain mode (producer hold)

**Drain mode** is the producer kill switch. It pauses every producer in one click so the backlog can empty: the hive's own `produces` agents, **in every governor mode**, and every Clanker producer ([#26131](https://github.com/hivecommons/hive/issues/26131)). Agents that resolve or gate work keep running; draining is what they are for. It lives at the top of the **Agents** list in the left menu: a toggle with a `2h` / `8h` / `until off` duration selector and an optional reason. While engaged the until-time shows inline, and a system alert carries one **Resume** button. Settings → Agents shows the same state in the header.

What it holds, and how:

| Producer | How Drain mode holds it |
| --- | --- |
| A hive agent whose queue effect is `produces` | Its cadence is set to `pause` in every governor mode, so it is not kicked. A turn already running is not stopped, but it can no longer file: the issue relay (`hive-open-issue`) refuses a new issue from a producing agent with `producer_drain` and the deadline. Comments, closes, labels and claims still go through. |
| A Clanker relay whose role is `produces` | The hive hands it no task. A request for work is answered `task_unavailable` with reason `producer_drain` and a message naming Drain mode and its deadline (the operator's free-text reason is owner-only and never part of it); a fix is not pushed to it either. `GET /api/contribute/role-work` for that role answers 200 with no items, `offerable_total: 0`, `refusal: "producer_drain"` and a `drain` block, and a new claim is refused with status `drained`. A task the relay already holds is not revoked, and renew and release keep working. |
| A one-shot Clanker turn of a producer role (`bin/producer-entrypoint.sh`, typically one scheduled job per role) | The hive cannot stop a scheduled job, and the turn files on GitHub with the contributor's own token, so no hive route sees the write. The entry point is therefore the control point: before it stages a credential it asks `GET /api/contribute/producer-allowed?role=<role>`, and when the answer is `refusal: "producer_drain"` it exits 0 without running a turn and logs `PRODUCER_RESULT role=<role> status=drained until=<deadline>`. See [Producer turns and Drain mode](clanker-hive-agent-roles.md#producer-turns-and-drain-mode). |

**What Drain mode holds.** Every agent and role whose queue effect is `produces`, including an `agents.<name>.queue_effect` override, minus the exempt list. With the built-in classes that is `strategist`, `outreach`, `architect`, `quality`, `sec-check`, `redteam`, `telemetry`, `guide` and `operations`. `architect` is held like every other producer: an architect relay is handed nothing during Drain mode, fix-PR rework included, whether it asks or the hive would have pushed it. That rework stays queued for the contributor's relays that resolve work (a scanner relay, for example) and is offered to the architect relay again when Drain mode ends.

**What Drain mode never holds.** Roles that resolve or gate work, and the roles in `governor.drain_exempt_roles`. The list defaults to `brainstorm`, which is therefore never paused by Drain mode on any path (its in-pod cadence, a relay, a one-shot turn, the issue relay) and never shows the drain marker, even if it is configured `queue_effect: produces`. An exemption is matched on the agent's name, its base agent for a replica, and its role. A configured list replaces the default, so `drain_exempt_roles: []` exempts nothing:

```yaml
governor:
  drain_exempt_roles:
    - brainstorm
```

The list is edited in `hive.yaml`; `GET /api/producers/hold` reports the list in force as `exempt`.

A scheduled one-shot turn is decided by the same rule: the role's class, not the script or job that launched it. A turn of a held role is refused; a turn of a role that resolves or gates work is allowed, so the duplicate consolidation sweep (`dedupe`) and an `adjudicator` turn run through Drain mode with nothing to configure; and a turn of an exempt role is allowed and answered with `exemption: "drain_exempt"`.

`dedupe` and `adjudicator` are drain class (`resolves`): Drain mode never holds them on any path, they count under the Drainers chip, and they never show the drain marker.

**In "All agents"**, every producer Drain mode is holding, hive agent or Clanker, is dimmed and carries a pause marker with "paused by drain until HH:MM" and, for the owner, the reason. The **Producers** chip shows how many are paused, and the **Paused** chip counts them apart from manual pauses, for example `Paused 6 + 9 by drain`. The marks come from the status payload, so they clear on the next status frame when Drain mode ends, without a reload. A producer the operator paused by hand, or whose cadence was already `pause` before the hold, is not marked: that pause is not Drain mode's, and it is still in place after Drain mode ends.

In `/api/status`, `governor.producer_hold` is `{engaged, until, saved_count}` for everyone and additionally `{reason, set_by}` for a verified owner. A held hive agent carries `agents[].pauseSource: "drain"` and `agents[].pauseUntil` (RFC 3339, absent for a hold with no deadline), and a held Clanker row carries the same two fields under `clankerAgents[]`. `pausedBy` is a different field: it names the person behind a manual pause.

- **Exact restore.** The first engage saves the cadence every `(mode, agent)` producer had in `governor.producer_hold.saved`; Resume (or the automatic expiry) writes each one back byte-for-byte and clears the snapshot. It is a recorded cadence edit, not a process stop: the dashboard, heartbeats and polling keep running. The engage scan runs only on the first engage, so a producer that appears later — a hold already engaged across an upgrade that newly classes `guide` and `operations` as producers, or an operator changing a `queue_effect` or the exempt list while the hold is on — is caught by the status reconcile: it pauses any held producer whose cadence still runs, saves that cadence the same way and reports it `via reconcile`, so the roster marks it and a release restores it.
- **Idempotent and concurrency-safe.** A second engage while already engaged is a no-op that returns the current state and never overwrites the saved originals, so two clicks or two tabs converge instead of fighting. Passing `"extend": true` updates an engaged hold's supplied fields without overwriting the saved originals: omitting both `for_s` and `until` preserves the current deadline (`for_s: 0` clears it to unbounded), and omitting `reason` preserves the existing reason. Release while not engaged is likewise a no-op.
- **Bounded or unbounded.** `for_s` sets a duration, `until` sets an explicit RFC 3339 deadline, and neither means "until released". Producers resume by themselves at the deadline: every gate above compares the clock with `until`, so relays are handed work and producer turns are admitted from that instant, and the saved cadences are restored on the next status reconcile, audited as `expired`.
- **Survives a restart unchanged.** The state, including the absolute `until`, is in `governor.producer_hold` in `hive.yaml`. A restarted hive reads the same deadline back: the window is neither lost nor extended.
- **Audited.** `producer_hold` / `producer_release` record the span paused/restored, `via` (`dashboard`, `admin-mcp`, or `expired`), and any conflict: a cadence a person or the balancer changed while the hold was engaged is still restored to its saved value, and the conflict is logged and counted.
- **Never automatic.** The auto-balancer below never engages Drain mode; at most it suggests a pause.

Owner-only API: `GET /api/producers/hold` reports `{engaged, until, reason, saved_count, set_by, set_at, producers, exempt}`; `POST /api/producers/hold` takes `{"action":"hold"|"release","for_s":7200,"until":"<RFC3339>","reason":"...","extend":false}` and returns the current state either way. The admin MCP reads the full Drain mode state through the owner-only `settings_read` section `producer_hold` (while `hive_status` and `fleet_status` carry only the reduced `{engaged, until, saved_count}` summary under `governor.producer_hold` when engaged), and engages, extends, or releases it through the `governor.producer_hold` write operation (`via=admin-mcp`).

### Governor cadence for Clanker-run roles

The governor paces the hive's own agents by cadence per mode. A role run outside the pod by a Clanker follows the same cadence ([#26195](https://github.com/hivecommons/hive/issues/26195)): a scheduled one-shot turn (`bin/producer-entrypoint.sh`) and a relay holding the role both start a turn only when the cadence the governor gives that role in its **current mode** has elapsed since the role's last turn. Drain mode is the on/off hold; this is the graded control.

**One source of truth.** The cadence of a role is resolved with the same chain the governor's own timer uses for the hive agent of that role (`config.ResolveModeCadence`), from the same config:

1. the current mode's cadence for the role (`governor.modes.<mode>.<role>`), which includes a cadence the mode's `policies` line compiled for a configured agent;
2. for a role with no `agents` entry (one that only Clankers run), the current mode's `policies` line for the role's class, for example `policies: {produces: pause}`;
3. the idle mode's cadence for the role, then the idle mode's `policies` line, as the fallback when the current mode names nothing.

On top of that, a hive agent of that role an operator paused by hand pauses its Clanker turns too, and Drain mode is decided first and wins. A mode change takes effect on the next ask: nothing is cached.

| Cadence in the current mode | What a Clanker-run producer role does |
| --- | --- |
| An interval such as `30m` | One turn per interval, counted from the start of the role's last turn. Until then: `governor_cadence`, with `next_allowed_at`. |
| `pause` or `off` | No turn in this mode: `governor_paused`. It resumes when the mode or the cadence changes. |
| `continuous` | A turn whenever one is asked for. |
| A `times` or `cron` cadence | A turn when a scheduled slot has passed since the last turn, with the same catch-up window the governor uses. |
| A value the governor cannot run | No turn (`governor_cadence_invalid`): the governor gives the hive agent no timer kicks for it either. |
| No cadence in any mode | The governor does not pace the role: every ask is allowed, as before this feature. |

A role whose hive agent is `on_demand` is not paced either: the governor sets it no cadence to follow.

**Which classes are enforced.** The cadence is resolved, recorded and shown for every role; it is enforced only on the classes in `governor.clanker_cadence_classes`. The default is producers only:

```yaml
governor:
  clanker_cadence_classes:
    - produces
```

A configured list replaces the default, and `clanker_cadence_classes: []` turns the gate off. Drainers and checkers (`scanner`, `adjudicator`, `dedupe`, `ci-maintainer`, `reviewer`) are not held to a cadence by default, because their work is bounded by the queue and not by a timer. The exception is `dedupe` on its cadence lane, where the unit of work is the turn itself: a lane worker follows its cadence whatever this list says ([the cadence lane](clanker-hive-agent-roles.md#the-cadence-lane-a-producer-turn-as-one-lane-item)). Adding `resolves` to the list holds them to it with no other change; before doing that, read what it means for relay selection and lane claims in [Producer turns and the governor's cadence](clanker-hive-agent-roles.md#producer-turns-and-the-governors-cadence). The list is edited in `hive.yaml`.

**The cadence is per role, for the whole hive.** The hive keeps one turn record per role, so two contributors scheduling the same role share one cadence, and a relay and a scheduled job of the same role do too. That is what the governor's cadence means for the hive agent: one turn of that role per interval.

**Turns are recorded durably.** The hive keeps each role's last turn (started, finished, status, issues filed, who ran it) in `role-turns.json` in the contributors data directory, next to the other Clanker ledgers, so the answer is the same after a restart. An unreadable ledger starts empty: the cost is one early turn per role, never a refused one.

**Issues per turn.** The governor has no per-mode cap on issues per turn. It paces how often a turn runs. For a scheduled one-shot turn (`bin/producer-entrypoint.sh`), the cap on how much one turn files is the LOWER of the hive's `governor.producer_max_issues` (with its per-role override `governor.producer_max_issues_by_role`) and the job's own `HIVE_PRODUCER_MAX_ISSUES`, so whoever runs the machine keeps the final say ([#28748](https://github.com/hivecommons/hive/issues/28748)). The hive's number travels on the `producer-allowed` answer every scheduled turn already asks, as `producer_max_issues`; the worker uses its own number alone when the hive states none (the field is absent), which is also what a hive older than the field answers. The hive's own producer agents get the same number in their kick. A produce turn run on the cadence lane instead (a lane-worker Deployment, [the cadence lane](clanker-hive-agent-roles.md#the-cadence-lane-a-producer-turn-as-one-lane-item)) does not ask `producer-allowed`: that turn is capped by the worker's own `HIVE_PRODUCER_MAX_ISSUES` alone, and the hive's number does not reach it — set the Deployment's own variable to cap lane turns. While the hive states a number, the worker autoscaler leaves `HIVE_PRODUCER_MAX_ISSUES` alone and says so in its log, so two controllers never steer the same knob. Unset means today's behaviour; an explicit `0` is refused at load, because unset already means "the hive states no number":

```yaml
governor:
  producer_max_issues: 3
  producer_max_issues_by_role:
    scanner: 1
```

A role with no per-role entry reads the global number. A per-role entry replaces the global for that role — it may raise the cap above the global as well as lower it — and with no global set, a role without an entry has no hive-stated cap at all. Role names in the per-role map are matched case-insensitively (`Quality` and `quality` name the same role), so two spellings of one role are refused at load.

**Which repository a producer works on.** By default every scheduled producer turn takes the next repository of its own list, so each gets the same number of turns, however full it is. With weighting on, producers favour the repositories with room ([#28991](https://github.com/hivecommons/hive/issues/28991)):

```yaml
governor:
  producer_repo_weighting:
    enabled: true            # default false
    free_hours: 3            # up to this much work, full weight
    held_hours: 8            # from this much work, held back
    held_weight_percent: 5   # what a repository that is held back still gets; 0 is nothing
    min_in_flight: 10        # with fewer items than this it always has room
    window_hours: 24         # the time merges are counted over
    full_list_roles:         # their prompt always names every repository
      - sec-check
```

The owner can change it while the hive runs, without editing `hive.yaml`: `PUT /api/config/governor/producer-repo-weighting` with any of these keys, for example `{"enabled": true}`. It takes effect with the next producer turn. `GET /api/producers/repo-weights` shows the settings in force.

The hive estimates how many hours a new item would wait in each repository: its items in flight divided by its merges an hour, plus the time in checks and in review where [Buzzsaw](buzzsaw-panel.md) reports them. When 5 or more changes are open and half of them have been open for longer than that, their age is used. Between `free_hours` and `held_hours` the weight falls in a straight line, and it rises again as the repository catches up. Buzzsaw's durations are used for the one repository its panel is set up for; the others are weighed without them.

A turn's focus repository is drawn by weight, and its prompt no longer names the repositories that are held back. A role in `full_list_roles` keeps the whole list, and only its focus follows the weights. For its [producer limit](clanker-autoscaler.md) the worker autoscaler then counts only the issues agents can work on, in the repositories with room. A role that resolves work, such as `dedupe`, is not weighted. `GET /api/producers/repo-weights` shows every weight and why, also while the setting is off.

This reaches scheduled turns that run this version's `bin/producer-entrypoint.sh`. It does not reach the hive's own producer agents or a producer turn on the cadence lane, and a deployment with its own copy of the script rotates as before until the copy is replaced.

**In "All agents"**, a Clanker row shows its role's cadence the way a hive agent row does: the cadence and mode with the next allowed time (`30m (busy mode) · next 15:30`), `paused by governor (surge mode)`, or `due now`, and the hover names the last turn, the next allowed time and the hive's reason for waiting. A role run as scheduled turns holds no connection between turns; once the hive has heard from it, its row reads `scheduled turns` with the same cadence line instead of `no runner registered`. While a scheduled turn runs it has a row of its own (`producing for 2m`, or `producing on hive for 2m` when its worker names the repository it focuses on), named after its worker once that reports the start, and the role line counts it (`1 producing · 1 idle`); a turn that never reports its end is dropped after 50 minutes, one the worker never confirmed after 10. Under it, `last turn 18:45: filed 1 issue, opened 1 pull request` says what the role's last finished turn came to; the hover names those items and the opened row links them, when the worker named them. In `/api/status`, `clankerRoleCadences[]` carries one decision per role (`role`, `mode`, `queue_effect`, `enforced`, `cadence`, `source`, `interval_seconds`, `paused`, `due`, `refusal`, `reason`, `next_allowed_at`, `kicked_at`, `last_turn`, `last_finished_turn`, `last_asked_at`), and each `clankerAgents[]` row repeats the essentials as `cadenceMode`, `cadence`, `cadenceSource`, `cadenceEnforced`, `cadenceWait`, `nextAllowedAt` and `lastTurnAt`.

Not applied to a Clanker-run role, unlike the hive agent: a governor boost, the weekly budget gate, and per-repository modes (`cadence_scope: per_repo`). A Clanker-run role is paced by the hive-wide mode.

### The deterministic auto-balancer

`governor.flow_balance` watches the same queue depth the governor uses and suggests cadence changes by class ([#22459](https://github.com/hivecommons/hive/issues/22459)). It is deliberately **not** a model: the same inputs always yield the same suggestion, every rule is a named constant, and it applies nothing by itself — save in the Flow panel's **Auto** position, where the hive applies the advice itself within bounds (below). When it has a suggestion the dashboard shows a `flow-balance` alert with the reasons and each change ("pause strategist in surge") and one **Apply** button.

The rules:

- **Surge** (depth over the surge threshold): pause every producer whose surge cadence is not already paused.
- **Quiet** (depth under the quiet threshold): restore a paused producer to its busy cadence.
- **Your-turn share** (`NeedsHuman` over its share of open issues): speed `adjudicator` to `30m` and `reviewer` to `continuous`.

Noise controls keep a steady hive silent: a suggestion is repeated only when its **fingerprint** (the depth band, the paused/active shape of each class, and the human-share band) changes, and never more often than **`interval_s`** (default 4h). Same inputs produce the same suggestion id.

```yaml
governor:
  flow_balance:
    enabled: true      # nil/true = on
    interval_s: 14400  # minimum spacing between suggestions (4h)
```

With a merge, in-work or waiting target set under `governor.flow_balance.targets`, these depth rules stay silent and the [Flow panel](flow-panel.md) gives the advice instead. The panel's switch also has an **Auto** position (`governor.flow_balance.mode: auto`, with what it may change under `governor.flow_balance.bounds`): the hive then applies the panel's advice itself, at ACMM level 5 and 6 only — see [the Flow panel](flow-panel.md#auto). With `governor.flow_balance.bounds.reviewers: true` it may also add a reviewer above `review.reviewers.autoscale.max` while review is the limit, written as `review.reviewers.autoscale.flow_added` and taken back when nothing waits ([reviewer capacity](flow-panel.md#reviewer-capacity)).

Owner-only API: `GET /api/flow-balance` returns the outstanding suggestion or `{"none":true}`; `POST /api/flow-balance/apply {"id":"..."}` applies it through the same cadence write path as the Governor grid, refuses a stale id with `409` and the current suggestion, and is audited as `flow_balance_apply`. The id also names a Flow panel advice: the panel's one button sends the plan's own id, which is stable while the plan is. Every applied plan, from either adviser, is recorded in the Flow panel's change log with who, what, from, to and why; `POST /api/flow-balance/undo {"id":"..."}` puts one entry's values back, refusing with `409` when somebody changed a value since, and is audited as `flow_balance_undo`. Auto's own applies are audited as `flow_auto_apply` and recorded the same way, as the flow controller. The last-suggestion memory is in-process only, so a restart may let the balancer speak once more.

## ACMM levels: agent rosters as packs

You don't have to design a roster. Hive ships six **ACMM packs** (see [What is a pack?](acmm-policy-matrix.md#what-is-a-pack); `level-1.yaml` … `level-6.yaml`, embedded in the binary and forkable) that pair a curated agent roster with governor cadences and a merge policy:

| Level | Name | Posture |
|---|---|---|
| L1 | Inception (Assisted) | inception: brainstorm + guide, everything conversational |
| L2 | Advisory (Instructed) | advisory beads only; agents observe, humans act |
| L3 | Quality-Gated (Measured) | quality opens issues and test PRs gated by literal `hold`; the rest stay advisory |
| L4 | Security-Aware (Adaptive) | scanner/guide file issues; quality, ci-maintainer, and sec-check can open PRs gated by literal `hold` |
| L5 | Semi-Autonomous (Semi-Automated) | issues **and** PRs; PRs are gated by literal `hold`; humans batch-approve |
| L6 | Autonomous | auto-merge on green CI; no level hold, except cross-repo outreach PRs (target repo not managed by this hive) remain held |

Applying a level **reconciles the whole roster**, not just the diff: missing agents are created (as overlay files in `/data/agent-configs/`), existing agents are merged — pack values fill blanks, but your explicit `backend:`, `model:`, and `enabled: false` always win — and the level's `kick_template`, `mode` and `on_demand` are updated so the agent's *policy* matches the level (an `on_demand` you toggled yourself in the agent's settings dialog is operator-owned and left alone; leaving on-demand starts the agent, entering it stops it). One caveat for `backend:` edited by hand in `hive.yaml` or `hive.yaml.runtime` after a pack has been applied: the edit is honoured only when that agent entry carries **no** `backend_owner:` line, so delete the owner line (`pack` or `operator`) alongside your `backend:` change, and the next apply stamps the kept backend `backend_owner: operator` (#13221). A failed agent doesn't abort the rest; the level is only recorded as cleanly applied when every agent reconciled. One exception to "pack values fill blanks": a `backend:` the pack itself wrote may be moved onto the hive's inference gateway, as described under [Disabling a backend spoke-wide](#disabling-a-backend-spoke-wide) ([#14678](https://github.com/hivecommons/hive/issues/14678)). A failed agent doesn't abort the rest; the level is only recorded as cleanly applied when every agent reconciled.

The L5 roster is the canonical worked example — thirteen agents, nine on the governor timer, three opt-in agents paused in every governor mode, plus one on demand:

| Agent | | Mode | Cadence (all governor modes) |
|---|---|---|---|
| supervisor 👑 | health monitor, sweeps | ADVISORY | 5m |
| scanner 🔍 | triage + fix PRs | ISSUES_AND_PRS | 4h |
| ci-maintainer 🔧 | CI + dependencies | ISSUES_AND_PRS | 4h |
| quality 🧪 | test coverage | ISSUES_AND_PRS | 2h |
| guide 🧭 | documentation | ISSUES_AND_PRS | 4h |
| sec-check 🛡 | CVEs, vulnerabilities | ISSUES_AND_PRS | 4h |
| reviewer 🔬 | repo-grounded PR review; routes to a human, never merges | ADVISORY | 30m |
| architect 🏗 | RFCs, refactors | ISSUES_AND_PRS | 4h |
| strategist 🧠 | cross-agent coordination | ISSUES_AND_PRS | 4h |
| experimenter ⚗️ | self-improvement experiment campaigns through an engine (default Nous, inline); never files issues/PRs, never promotes | not in any pack — opt in by hand | 24h suggested |
| telemetry 📡 | managed-project instrumentation | ISSUES_AND_PRS | paused |
| operations 🚨 | managed-project operational practice | ISSUES_AND_PRS | paused |
| redteam 🎭 | measured attacks on hive defenses ([red-team agent](redteam.md)) | ISSUES_AND_PRS | paused |
| brainstorm 💡 | ideation | ADVISORY | on demand |

At L5, every agent PR gets a `hold` label automatically. The system proposes; it does not merge autonomously.

The quality lane has an additional opt-in formal-verification capability at
L5/L6. Set top-level `quality.formal: true` to let quality identify
protocol-shaped subsystems and author Spin/Promela models, their executable
property contract, and reporting-only CI. The setting is inert below L5 and
does not turn modeling into a default for every repository. See
[Formal verification](formal-verification.md) for the admission, artifact,
reporting, and maintenance rules.

Telemetry and operations are L5/L6-only agents. They stay absent below L5 and remain paused at L5/L6 until an operator deliberately opts in. Their lane keywords are disjoint: telemetry owns instrumentation and observability terms, while operations owns health, SLO, runbook, incident, rollback, and alerting terms.

Configure that opt-in under **Settings → Project Observability**. This tab is
for the managed project's target stack; the **Features** tab separately controls
Hive's own OpenTelemetry export. Selecting platforms persists them under
`governor.project_observability` — and nothing else. The tab does not enable
either agent (#7261 removed its enable toggles): it shows a read-only status
line per agent (the agent card's `Enabled` flag plus its real per-mode
cadences), and actually un-pausing an agent is done from **Settings → Agents** → the agent's
**Cadences** tab
(a conservative `24h` per mode is a good starting point).

```yaml
governor:
  project_observability:
    open_source: [opentelemetry, prometheus, grafana]
    kube_native: [servicemonitor]
    commercial: [honeycomb]
    references:
      honeycomb:
        endpoint_env: OTEL_EXPORTER_OTLP_ENDPOINT
        credential_secret: observability/honeycomb-key
```

Reference fields accept names only: an environment-variable name or a
`secret-name/key` reference. Literal endpoints, tokens, and API keys are
rejected. With no selected backend, the policies fail closed: agents may detect
the existing stack and report recommendations, but may not add an exporter or
new external data flow.

After an initial telemetry advisory run, platforms mentioned in its findings are
preselected as suggestions in the tab. They remain unsaved until an operator
reviews them and clicks **Save**; after that, the persisted declaration governs
future telemetry and operations work.

Redteam is also L5/L6-only and paused until an operator opts in from **Settings → Agents** → the agent's **Cadences** tab. Unlike any other agent it also needs a `repos:` scope: without one it is refused every repository. See [Red-team agent](redteam.md#turning-it-on).

## Live-linked agent definitions (`definition_source`)

An agent can be linked to a whole portable `AgentDefinition` YAML file living in a GitHub repo, so an edit to that file propagates into the agent's config on the next reload or startup — no redeploy, no dashboard edit. This is the whole-agent analogue of `promptTemplate`/prompt-source live-linking (see [Policy and prompt templates](../policies/README.md)); both are implemented as graceful-fallback resolvers in `src/pkg/promptsrc` and `src/pkg/defsrc` respectively.

```yaml
agents:
  scanner:
    backend: copilot
    model: claude-sonnet-4-6
    definition_source:
      type: github          # only "github" is supported; defaults to it when repo is set
      owner: my-org
      repo: agent-definitions
      path: scanner.yaml
      ref: main              # optional; branch/tag/SHA — omit for the default branch
```

`definition_source` is `DefinitionSourceConfig` (`src/crux/config/agent_runtime.go:62`), the `DefinitionSource` field (`src/crux/config/agent_config.go:292`) on `AgentConfig` (`src/crux/config/agent_config.go:112`). `owner`, `repo`, and `path` are required for the source to be considered set (`IsSet()`, `src/crux/config/agent_runtime.go:88`); `ref` is optional and falls back to the repo's default branch. `url` is a fifth, informational-only field the dashboard import UI uses to round-trip the pasted `github.com` blob URL — it plays no part in fetching.

### What it does

On startup and on every config reload, `defsrc.ApplyToConfig` (`src/pkg/defsrc/defsrc.go:432`) walks every agent that has `definition_source` set, fetches the file's content from GitHub, and merges the parsed `AgentDefinition`'s operator-safe fields over the agent's baked config in place. It is wired at two call sites in `src/cmd/hive/main.go`:

- **Startup**, line 1363 — applied once before the first kick, so a repo edit made while the hive was down is already reflected.
- **Config reload**, line 3299 — re-applied on every reload, before `initAgentConfigDrivenSystems`, so downstream systems see the merged config.

Both call sites build the same `defsrc.Resolver` (`main.go:1356`), gated by `func(slug string) bool { return cfg.GitHubDefinitionAllowed(slug) }` (`main.go:1358`).

### What fields the live definition can change

`mergeAllowedFields` (`defsrc.go:170`) is an explicit **allow-list**, not a deny-list: only fields it names are copied from the fetched `AgentDefinition` onto the baked `AgentConfig`. A field not in this list — including any privilege- or security-relevant field added to `AgentConfig` later — is preserved from the baked config by construction; a new field is safe-by-default rather than accidentally live-sourced.

| `AgentDefinition` field (YAML tag) | Applied to `AgentConfig` field |
|---|---|
| `metadata.displayName` | `DisplayName` |
| `metadata.description` | `Description` |
| `metadata.emoji` | `Emoji` |
| `metadata.color` | `Color` |
| `spec.backend` | `Backend` |
| `spec.model` | `Model` |
| `spec.role` | `Role` |
| `spec.mode` | `Mode` |
| `spec.sortOrder` | `SortOrder` |
| `spec.beadRole` | `BeadRole` |
| `spec.staleTimeout` | `StaleTimeout` |
| `spec.restartStrategy` | `RestartStrategy` |
| `spec.clearOnKick` | `ClearOnKick` |
| `spec.includeRepos` | `IncludeRepos` |
| `spec.laneKeywords` | `LaneKeywords` |
| `spec.detectKeywords` | `DetectKeywords` |
| `spec.aliases` | `Aliases` |
| `spec.cadences` | `Cadences` |
| `spec.promptTemplate` | `KickTemplate`/prompt template |
| `spec.channels` | `Channels` |
| `spec.tools` | `Tools` |
| `spec.connections` | `Connections` |

Two merge rules to know before you rely on this:

- **A blank field never clears a baked value.** For most fields, an empty string or empty slice in the fetched definition is skipped, so a minimal definition can't silently wipe presentation you set elsewhere. `ClearOnKick` and `IncludeRepos` are the deliberate exceptions — their zero value (`false`) is a legitimate setting, so the definition's value is taken as authoritative whenever the source resolves live (`defsrc.go:212-216`).
- **Everything else on the agent is preserved untouched**, explicitly including: `Enabled`/`Paused`/`Managed` (operator lifecycle state), `ID`, `BeadsDir`, `MetricsCollector`, `ACMMLevels`, `OnDemand`, `CavemanMode`, `JevMode`, and — critically — the `definition_source`/`prompt_source` pointers themselves. A live definition cannot re-point the agent at a different repo (`ApplyToConfig` re-asserts this at `defsrc.go:437-440` even though the merge already excludes it). Nothing under the hive-level `variables.security` block is reachable either — it isn't part of `AgentConfig` at all.

### The trust boundary: allowlisted repos are seed-only

`definition_source` is gated by `Config.GitHubDefinitionAllowed(slug)` (`load.go:565`), which simply delegates to `Config.GitHubPromptAllowed(slug)` (`load.go:545`) — the **same** seed-only gate used by `prompt_source`. On the seed path, fetching requires both (the owner approval for managed repos is [below](#owner-approval-for-the-hives-own-managed-repos)):

```yaml
variables:
  security:
    allow_github_prompt: true              # default false (deny)
    github_prompt_allowlist:
      - my-org/agent-definitions           # exact "owner/repo" slugs only
```

This is the property operators most need to understand before enabling the feature: **`variables.security` is honored only from the trusted config seed.** `LoadWithDashboardOverlay` never merges the dashboard overlay's `Variables` block (`load.go:183`, `load.go:246-248`), so:

- A dashboard save cannot turn `allow_github_prompt` on if the seed has it off.
- A dashboard save cannot add a repo slug to `github_prompt_allowlist`.
- A compromised or malicious dashboard overlay can neither widen the set of readable repos nor repoint an agent's `definition_source` at an arbitrary repo — only a seed edit (ConfigMap in Kubernetes, bind-mounted file under Docker, Podman or LXC) can do either.

An empty allowlist denies every repo even with `allow_github_prompt: true` — the allowlist is required, not merely advisory.

### Owner approval for the hive's own managed repos

The seed edit is still the only way to allow a repo outside the hive. For one of the hive's **own managed repos** (an entry of `project.repos`, qualified with `project.org`), the hive owner can approve it from the dashboard instead of editing the volume ([#18490](https://github.com/hivecommons/hive/issues/18490)):

- **Settings → Security → Prompt sources** lists each managed repo and whether `prompt_source` / `definition_source` may read from it. **Approve…** opens a confirm that names the trust implication: anyone who can merge to that repo can change what the hive's agents are told to do and how they are defined. **Revoke** removes the approval.
- The API is `GET /api/config/prompt-sources` and `PUT /api/config/prompt-sources/owner-repos` with `{"repo": "org/name", "allowed": true, "acknowledge_trust": true}` (`"allowed": false` revokes). Both are owner-only: read, read-write and merger sessions get 403. A repo outside `project.repos` is refused with a 400, and an approval without `acknowledge_trust: true` is refused.
- Each approval covers that one repo only. It does not need `allow_github_prompt` and does not turn it on, so nothing on `github_prompt_allowlist` starts loading because of it.
- Approvals are stored in the running config as `variables.security.owner_github_prompt_repos` (`repo`, `approved_by`, `approved_at`), written by the dashboard Save to the PVC runtime config, so they survive a restart. Every change is audit-logged as `config_prompt_source_repo`.
- The dashboard overlay still cannot approve a repo: its `variables` block is never merged, so only the owner endpoint (or a seed edit) writes the list.
- An approval counts only while its repo is still in `project.repos`. Removing the repo from the hive lapses the approval; the Prompt sources panel shows it as inert until it is revoked.

`Config.GitHubPromptAllowed(slug)` (and `GitHubDefinitionAllowed`, which delegates to it) admits a repo when either the seed gate or an owner approval allows it, so every caller (prompt, definition and review-perspective resolvers) honors both paths without change.

`review.perspectives_source` (the live-linked review perspective set; see [review-swarm.md](review-swarm.md#live-linked-perspectives-reviewperspectives_source)) uses the same seed-only gate: the resolver is allowed to read a repo only when `GitHubPromptAllowed` permits it, it resolves at the same resolve points (startup and every reload), and it follows the same fallback shape as `Resolve` above (last-known-good, then the inline config).

### Fetch failures never blank an agent

`Resolve` (`defsrc.go:283`) never propagates an error to the caller: a reload must proceed even when GitHub is unreachable. On any failure it falls back, in order:

1. **Denied** (not allowlisted) — logs a warning, keeps the baked config, `Source: "denied"`.
2. **No fetcher** (token-mode boot without a GitHub App client) — uses the last-known-good cached document if one exists, else keeps baked, `Source: "no-client"`.
3. **Fetch error** (timeout, network, 404, etc.) — falls back to the last-known-good cached document if one exists, else keeps baked, `Source: "error"`. Fetches are bounded to 8 seconds (`defaultFetchTimeout`, `defsrc.go:47`) so a hung GitHub call cannot stall a reload.
4. **Malformed document** (bad YAML, wrong `kind`, missing `metadata.name`) — keeps baked, `Source: "error"`. A document is cached for fallback only after it parses cleanly (`defsrc.go:325-329`), so a later failure never falls back to a corrupt document.

A fetched file is capped at 512 KiB (`maxDefinitionBytes`, `defsrc.go:43`); an oversized file is truncated (and likely then fails to parse) rather than consuming unbounded memory.

The per-agent `prompt_source` (a kick template fetched from GitHub by `pkg/promptsrc`) has a tighter, token-oriented cap and a stricter failure mode ([#12130](https://github.com/hivecommons/hive/issues/12130)): 128 KiB by default (`promptsrc.DefaultMaxPromptBytes`, >2× the largest shipped template; `HIVE_PROMPT_SOURCE_MAX_BYTES` overrides), and a body over it is **rejected whole, never truncated**. The kick falls back to the last successfully fetched copy, then to the normal `kick_template` chain, with a logged warning naming the repo, path, size and cap; the dashboard's save/bake flow fails with the same message instead of writing a cut-off policy. See [operator-reference.md](operator-reference.md#notable-fields).

### Validating a source before saving it

`defsrc.FetchOnce` (`defsrc.go:372`) does a single gated fetch — bypassing the resolver's cache — and returns a parse error to the caller. This is what the dashboard's import/"keep linked" flow uses to surface a bad `owner`/`repo`/`path`/document to the operator at save time, rather than only discovering the problem silently on the next reload.

### Format reference

The fetched file must be a valid portable `AgentDefinition`: `kind: AgentDefinition` and a non-empty `metadata.name` are required (`ParseDefinition`, `defsrc.go:138`); everything else is optional. For the full schema and a worked example, see [`../AGENT-DEFINITION.md`](../AGENT-DEFINITION.md) and [`../examples/agents/customized-agent.yaml`](../examples/agents/customized-agent.yaml).

## Agents declared in a managed repo (`.hive/agents/`)

A managed repo can declare agents itself: each `.hive/agents/<name>.yaml` on its default branch is a portable `AgentDefinition`, and the hive picks it up without a hive config edit ([#18491](https://github.com/hivecommons/hive/issues/18491)). Nothing a repo declares runs until an owner approves it.

**Which repos are scanned.** Every repo in `project.repos` (a bare name is qualified with `project.org`) that passes the repo-sourced prompt allowlist, `Config.GitHubDefinitionAllowed`, the same gate as `definition_source` and `prompt_source`: the seed allowlist or an owner approval of the repo (see [Owner approval for the hive's own managed repos](#owner-approval-for-the-hives-own-managed-repos)). A repo off the allowlist is never read, and its existing entries are left as they were. Files are read through the hive's GitHub App client, the same path the live definition resolver uses; with no App client, discovery is off.

**When.** Once at startup, then every 15 minutes (`HIVE_REPO_AGENTS_INTERVAL`, a Go duration, at least `1m`), and on a push webhook to a repo's default branch that touches `.hive/agents/` (a push that lists 20 or more commits always rescans, since GitHub truncates the list). A repo holds at most 50 definition files; extras are ignored with a warning.

**What an owner sees.** **Agents → Import → Declared in your repos** in the config dialog lists each file with a status (`GET /api/agents/discovered`):

| Status | Meaning |
|---|---|
| `pending` | Parsed cleanly and waits for an owner. |
| `invalid` | Not a valid `AgentDefinition` (or unreadable); the error is shown. Fix the file and the next scan makes it `pending`. |
| `approved` | Registered as an agent. |
| `rejected` | An owner declined it. It stays declined until the file is removed. |
| `orphaned` | Approved, but the file was removed. The agent is **paused, not deleted**. |

**Approving** (`POST /api/agents/discovered/approve`, owner only) re-reads the file through the allowlist gate and creates the agent exactly like a keep-linked import, with:

- `definition_source` pointing at the file, with `discovered: true`;
- `prompt_source` pointing at a sibling `.hive/agents/<name>.md` when the repo has one (otherwise a `spec.promptTemplate` is saved as the kick template, as an import does);
- **backend, model and mode from the owner**, never from the file. They come from the approval request (backend defaults to `copilot`; model and mode stay unset unless given) and can be changed later in the agent's settings. **Tools** start unset for the owner to grant.

Because `discovered: true` is set, every later reload re-applies the file's other allow-listed fields (the table above) but keeps backend, model, mode and tools as the owner set them (`defsrc.KeepOwnerControlledFields`). A keep-linked import without that marker behaves as before.

**Removing a file** marks an approved entry `orphaned` and pauses its agent, recorded with trigger `repo-agent-discovery`. The agent and its config are kept: if the file comes back, the entry is tracked again, but the agent stays paused until an owner resumes it. Removing a pending, invalid or rejected file simply drops the entry. A failed directory listing never orphans anything.

Entries persist in `/data/repo-agents.json` (`HIVE_REPO_AGENTS_STATE` overrides the path). `POST /api/agents/discovered/refresh` rescans now; `POST /api/agents/discovered/reject` declines an entry.

## Kick templates: what an agent is told to do

`kick_template` names a Markdown file resolved from the hive's policies checkout (`/data/policies/examples/kubestellar/agents/`, or the directory your `policies:` config points at), falling back to the defaults embedded in the binary (`src/pkg/policies/defaults/`). It is the agent's **periodic work prompt**: on every kick, the template is loaded, variables like `${ISSUE_LIST}`, `${PR_LIST}`, `${REVIEW_PERSPECTIVES}`, `${AGENT_NAME}`, `${PROJECT_ORG}`, and `${KNOWLEDGE}` are substituted, and the result is dispatched to the agent's session. `${NEW_RELEASES}` renders the upstream releases the [release-feed watcher](release-feeds.md) found for the agent and has not yet delivered (empty otherwise). The shared kick preamble always tells agents that the governor-supplied issue/PR lists are authoritative and that `gh pr list`, `gh issue list`, and `gh search` must not be used to discover work. It also says that a keyword `gh search` for an existing issue or PR before filing one is allowed unless the agent's policy forbids it, so [trajectory review](trajectory-review.md), which reads the kick as the assigned intent, does not take that lookup for work discovery. That sentence is advice to the model; [which policy rules the runtime enforces](policy-enforcement.md) says what stops an agent that ignores it.

Resolution order: the agent's explicit `kick_template` wins; otherwise the ACMM pack's template for that agent at the current level; otherwise convention — `/data/agents/<name>/CLAUDE.md`, then `<name>.md` in the policies checkout, then the embedded default. Pack templates carry the level's policy in their names — `scanner-holdgated.md` is scanner-at-L5; the same scanner at L6 gets `scanner-automerge.md`.

A `kick_template` that names a file which exists nowhere in that chain is a **dangling** template, and it is not silent ([#7390](https://github.com/hivecommons/hive/issues/7390)): the hive logs `config: kick_template does not resolve` at boot and `config kick_template not found; falling back` on every kick — both naming the agent, the fallback the kick actually uses, and every path tried — the agent's Prompt Template tab shows `⚠ template not found: <name> (falling back to …)` instead of an empty editor and renders no repo link for a file the repo does not ship, and the General tab refuses to *set* a new name that does not resolve. Saving text in the Prompt Template tab creates `/data/policies/<name>`, which then resolves; clear `kick_template` to keep the fallback instead. The value must be a bare file name (`scanner-holdgated.md`), never a path — a path is rejected at config load and by the per-agent overlay guard. Agents whose prompts are built in Go rather than from a template (the review swarm's `[review-perspective:…]` kicks) should carry no `kick_template` at all.

### The reviewer lane's template, and what an override cannot change

One agent reaches its template by **role** rather than by `kick_template`: an agent with `role: reviewer` runs the escalated-PR adjudication lane ([#5480](https://github.com/hivecommons/hive/issues/5480)) and renders `reviewer-lane.md`. An operator enables that lane by adding a cadence agent with that role, under any name and with no `kick_template`, so the ordinary resolution order above never reaches it.

`reviewer-lane.md` resolves through the same paths as every other template, so the contract **is** editable — the operator-saved copy wins, then the policies checkout, then the embedded default. That matters because this contract governs an agent acting on PRs sitting in a human queue, so three decisions are deliberately **not** in the template and cannot be changed by editing it ([#5617](https://github.com/hivecommons/hive/issues/5617)):

| Decision | Where it lives | Why |
|---|---|---|
| Is the lane awake? | Go, before any template is read | Below ACMM L5 the lane is dormant: scheduled kicks are skipped (logged as `dormant below ACMM 5`), and a forced kick is a stand-down. The gate reads the hive's own level; a repository held below it does not sleep the lane — its rows are filtered instead (next row). An edited template must not be able to wake a lane on a low-trust hive. |
| Is there work? | Go, before any template is read | The lane has two halves: the escalated queue, and the items that ask a person ([#28818](https://github.com/hivecommons/hive/issues/28818)) — the same your-turn set an external adjudicator is offered. Scheduled kicks are skipped (logged as `nothing to adjudicate`) only when both are empty, and a forced kick then is a stand-down with no repo-rotation instructions ([#11045](https://github.com/hivecommons/hive/issues/11045), [#11046](https://github.com/hivecommons/hive/issues/11046)). The queue holds only escalated PRs one of the hive's own identities authored, so PRs the contract tells the agent to skip do not count as work ([#23127](https://github.com/hivecommons/hive/issues/23127)). The queue also reads the level in force for each repository ([#28677](https://github.com/hivecommons/hive/issues/28677)): a repository a repo policy holds below L5 keeps its needs-human queue for people, so its escalated PRs are filtered out before the queue is counted — a lane whose only escalations sit in such repositories has an empty escalated half and stands down only when no item asks a person. A template must not be able to manufacture a contract with nothing to adjudicate. |
| May this agent close a PR? | Go, rendered into `${REVIEWER_CLOSE_AUTHORITY}` | Closing is operator-only below ACMM L6. The level read is the one in force for the PR's repository ([#28677](https://github.com/hivecommons/hive/issues/28677)): on a higher hive, a repository held below L6 is adjudicated without close authority — its rows carry a `close: operator-only` note in the work list, and the close-authority clause says that note wins. Whether an agent may close a human-queued PR is a trust decision, not wording. |

So the worst an override can do is change the *wording* of a kick that was already going to be sent. The template-specific variables are `${REVIEWER_WORK_LIST}`, `${REVIEWER_YOUR_TURN_LIST}` (the items that ask a person, the your-turn half of the lane [#28818](https://github.com/hivecommons/hive/issues/28818)), `${REVIEWER_MAX_PRS}`, `${REVIEWER_PASSED_LABEL}`, `${REVIEWER_RECOMMEND_CLOSE_LABEL}`, `${REVIEWER_HANDOFF_LABEL}`, `${REVIEWER_HANDOFF_PREFIX}`, `${REVIEWER_CLOSE_AUTHORITY}` and `${REVIEWER_MERGE_AFTER_GREEN}` (what happens to a repaired PR once its checks are green: at ACMM L5 it carries `ready-for-review` and waits for a maintainer, at L6 the sweep merges it — except a PR in a repository the hive holds at a hold-gated level below its own, which carries `ready-for-review` whatever the hive's level does for its own repositories, [#28677](https://github.com/hivecommons/hive/issues/28677)), alongside the usual built-ins.

Do not confuse it with `reviewer-queue.md`, which belongs to the pack-defined `reviewer` agent in the L5/L6 packs: that agent wakes on a 30-minute cadence, works the open PR queue in advisory mode and routes `requires_human` / `reject` verdicts to a maintainer via the triage label itself. Because a `kick_template` shadows the role-based routing, that agent never reaches this lane; the L5/L6 packs therefore ship a separate template-less `adjudicator` agent (`role: reviewer`, `mode: ISSUES_AND_PRS`, 30-minute cadence) to work escalated PRs ([#9477](https://github.com/hivecommons/hive/issues/9477)). Its work list covers every escalated hive PR the hub lists — the escalated rows of `ci_failing` plus the `escalated` list in `ci-failing.json`, which carries conflicted, green, and pending escalations that have no failing check. Only PRs that one of the hive's own identities authored are listed: the GitHub App bot, `project.ai_author`, or a `github.additional_bot_logins` entry. The contract tells the adjudicator to skip any other author, so an escalated PR opened by another bot, such as a `github-actions[bot]` workflow PR, is never offered to it. A lane whose only escalations are such PRs is idle, and its scheduled kick is not sent unless an item asks a person ([#23127](https://github.com/hivecommons/hive/issues/23127), [#28818](https://github.com/hivecommons/hive/issues/28818)). The 30-minute cadence is a ceiling, not a fixed interval: when rows are waiting in the adjudication lane, the governor re-kicks the adjudicator early — never faster than one turn every five minutes, with every gate that precedes a scheduled kick still applying — so a backlog is adjudicated within minutes of appearing instead of at the next cadence tick ([#28822](https://github.com/hivecommons/hive/issues/28822)).

Portable agents bundle everything — config plus a `promptTemplate` — in a single `AgentDefinition` YAML you can import from a URL in the dashboard. The reference schema is [`../AGENT-DEFINITION.md`](../AGENT-DEFINITION.md), and a worked example lives at [`../examples/agents/customized-agent.yaml`](../examples/agents/customized-agent.yaml).

### Writing guide: how issues and PRs should read (`project.writing_guide`)

**Dashboard:** owners edit the guide at **Settings → Labels → Writing guide → Project writing guide**. The editor writes `project.writing_guide` through the same config-save path as the required-labels policy, so the change takes effect on the next kick, survives restart, and appears in the downloaded `hive.yaml`. The `project.writing_guide` key in the snippet below is the file-level equivalent.

Every default template that files an issue or PR carries the variable `${WRITING_GUIDE}` immediately before the body template it tells the agent to fill in (`--body "## Finding …"`, `--body "## Test Improvement …"`). It expands to the text of `project.writing_guide`, wrapped in a short header that says who set it and that it governs how the body or review comment *reads* — wording, plainness, length, tone — not what the policy requires it to contain. The body template stays authoritative: every section, field and piece of evidence appears in the template's order, and the guide never drops, renames or reorders a section. If the guide asks for a high-level summary, the agent writes it at the top, before the template's first section, as an addition ([#9747](https://github.com/hivecommons/hive/issues/9747)). That opening paragraph and the title are written for a newcomer who does not know the codebase — what the thing is, what the problem or change is, why it matters to a user, in plain words and with no unexplained internal names, paths or jargon; the technical detail follows unchanged in the template's sections below ([#9926](https://github.com/hivecommons/hive/issues/9926)). It is **empty by default**, and an empty guide renders nothing — a hive that never sets it gets byte-identical prompts.

```yaml
project:
  writing_guide: |
    A person who was not in your head will read this. Write for them.
    Open with two or three short sentences: what changed, why, and what
    to look at. Short sentences. One idea per bullet. Use the project's
    own words. Put evidence under a <details> block and keep it to about
    300 words outside that block.
```

Why a setting and not `AGENTS.md` ([#7667](https://github.com/hivecommons/hive/issues/7667)): a style rule in a repo's `AGENTS.md` reaches the agent as background knowledge, lower in the prompt than the policy's own body template, and when the two disagree the agent follows the template. The variable puts the owner's rule *next to* the template, which is the only position that changed anything when tried. The alternative — editing each template in the prompt editor — saves a full copy of that policy to `/data/policies/` that then shadows every upstream update to it, per agent, for a style preference.

Where you will see it: the agent's Prompt Template tab renders the guide where the kick will place it, so you can confirm the setting took. Prompts built in Go take the rendered guide as a parameter rather than expanding `${WRITING_GUIDE}` themselves. That includes the **contributor relay's task prompt**, since [#8124](https://github.com/hivecommons/hive/issues/8124), immediately before the instruction that tells the agent to open the PR. The guide travels with the *assigning* hive, so a relay subscribed to two hives gets each hive's guide on that hive's tasks; see [`contributor-relay.md`](contributor-relay.md#the-assigning-hives-writing-guide-travels-with-the-task). The **review swarm** also carries it in review prompts, so posted review comments use the same editorial voice as issue and PR bodies.

### Writing issues for the weakest model contributors use (`issues.write_for_floor_tier`)

An issue the hive files for contributors is often picked up by a weaker model than the one that wrote it. With this switch on, the agents that file work items are shown the models contributors actually ran and asked to write each issue so the weakest of them can finish it on the first try.

```yaml
issues:
  write_for_floor_tier: false   # default
```

The key kept its first name when the feature moved from capability tiers to model names, so a hive that already set it keeps working.

**The models it writes for.** The filing kicks list the distinct models contributors ran in task mode (the runs that pick up issues) in the last 30 days, from the contributor task-run log: the data behind `GET /api/contribute/run-stats/models` and the admin MCP's `contributor_model_stats_read`, with the same run statistics. A model is its backend and model name, plus the reasoning effort when the run recorded one, so `claude/big-model, high effort` and `claude/big-model, low effort` are listed apart. Each line gives the run count, the verified-PR rate and the failure rate.

- The list keeps at most 10 models, most runs first. Up to 3 of the 10 places are kept for models with fewer than 5 runs, since a rarely used model is quite likely the weakest. When more models ran, a last line says how many were left out.
- The agent writing the issue decides which listed model is the weakest. It picks it by the model itself, its name and size, not by its rates. The hive maps no model to a capability class and reads no standby setting.
- A model with fewer than 5 runs in the window shows `too few to judge` instead of its rates, and the block tells the agent to judge it by its name.
- With no contributor runs in the window, the block says so and asks for issues a small, weak model can finish on the first try. When the list cannot be read (the run log is unreadable, or the dashboard is not up yet), the block says the list is not available yet and asks for the same.
- Model names come from the contributors' relays, so the hive cleans them before they reach a prompt or an issue: only letters, digits, `. _ : / + -` and single spaces survive, and each field is cut to 64 characters.

**The rates are one-way.** Detailed issues make a cheap model succeed, which raises its verified-PR rate; a writer that then wrote less would make the same model fail again. So the block says plainly that the rates can only add detail: a low verified-PR rate or a high failure rate means writing more explicitly for that model, and a high verified-PR rate or a low failure rate is never a reason to write less, because it mostly reflects how detailed that model's issues already were. The checklist below is always required, whatever the rates say.

**The writing checklist.** Every default policy that files an issue already renders `${WRITING_GUIDE}` ahead of its body template. With the switch on, that variable also carries the model list and a short checklist, after the owner's [writing guide](#writing-guide-how-issues-and-prs-should-read-projectwriting_guide) when one is set. The block's text lives in one place in the code (`pkg/issuewriting`), not in each policy. It asks for:

1. the exact files, with file:line for each place to change;
2. the current behaviour and the wanted behaviour;
3. numbered steps, with no design decision left open;
4. the tests to add or change, and how to run or check them;
5. what is out of scope;
6. one task per issue: one coherent change each, and never one change split into several issues; independent tasks are filed as separate issues, with `--parent` only when a parent issue already exists, and a new parent filed to group them carries `hive/tracking`.

With the switch off the expansion is byte-identical to the writing guide alone. The Prompt Template tab's preview shows the owner's guide only; the block is added when the kick is built, because the model list is live contributor data.

**The issue writers.** Next to the switch, whether it is on or off, the General tab reminds you that the resident agents that write issues should run stronger models than your contributors, and lists those agents with the backend and model each runs now. An issue writer is an enabled resident agent whose kick template renders `${WRITING_GUIDE}`, found through the same template chain a kick uses, so the list is exactly the agents whose kicks get the block. A contributor working in one of those roles gets the same block in its task guidance. The hive shows the facts only: it ranks nothing and warns about nothing. The list is cheap to read: it never fetches an agent's `prompt_source` (it uses the cached copy, and with none the template the kick would fall back to) and is kept for 60 seconds or until an agent's template settings change. `settings_read` section `general_advanced` returns the same list as `write_for_floor_tier_writers` (`[{agent, backend, model}]`), and the admin MCP's preview for turning the switch on repeats the reminder and the list.

**The missing-parts note; never a refusal.** The issue relay [always files the issue](hive-open-issue.md#missing-parts-note-for-the-weakest-model-contributors-use): agents file with `gh issue create`, which returns before the relay runs, and most policies never read the relay's result, so a refused draft would be a lost finding. On a genuinely new work item (after the exact-title, rejected-twin and consolidation decisions) the relay includes the marker `<!-- hive:written-for-models models=claude/big-model:high,codex/small-model -->`, naming the models the issue was written for (at most 10 and 600 characters, `models=none` when no contributor ran in the window, `models=unknown` when the list could not be read), so PR outcomes by model can later be compared with it. When the body has no file references, no tests or acceptance section or no out-of-scope section, it also adds one visible line such as `_Missing for a weaker model: tests, out of scope._` and records `agent_issue_floor_tier_incomplete` in the audit log. Issues people file, decision questions, owner steps, issues an agent claims for itself, trackers, self-reports and advisories get neither; work labelled security, roadmap, RFC or epic, or with a critical or high severity, gets the marker but no note.

**What it never changes.** This switch changes how issues are **written** and nothing else. It never changes who may take an issue, it reads no standby floor or item-tier setting, and it adds no label that routes work.

Owners turn it on at **Settings → General → Write contributor issues for the weakest model contributors use**, with `issues.write_for_floor_tier: true` in `hive.yaml`, or through the admin MCP's `governor.general_settings` operation with `{"write_for_floor_tier": true}`. `settings_read` section `general_advanced` shows it. A change applies from the next kick and the next issue request, with no restart.


### Hive-authored issue decision policy (`project.agent_issue_decision_policy`)

`project.agent_issue_decision_policy` controls what happens when Hive's own agents try to park an issue with `hive-open-issue --needs-decision`, `hive-open-issue comment … --needs-decision` or `label … stage/045-needs-decision`. A typed `--step-kind` owner step is exempt and always parks. The default is `resolve`: Hive-authored issues do **not** park for sequencing, naming, numbering, config-shape, scope, or "approach A vs B" engineering questions. The agent should pick the simplest additive, backward-compatible option and record the choice in the issue body as `Decision taken by hive: …`; the relay downgrades a park to `stage/010-actionable` and writes an audit entry only when the request positively classifies as an engineering question; text that matches neither a risk category nor an engineering term still parks (fail closed). Set `escalate` to preserve the older behavior where every Hive-authored decision request parks.

Parking remains for risk categories: security posture, data loss, irreversible or public-facing behaviour, governance/policy/licensing, spend, credentials/secrets/infra the hive cannot access (owner-only), or a question about a human's intent that cannot be inferred. Parked issue bodies should include `Risk: <category>` so the maintainer can see why a person is needed. Human-origin issue filings are unaffected.

`project.agent_issue_decision_policy` has no dashboard control yet; set it in `hive.yaml`.

One exception applies under either policy: a Hive-filed create whose Summary `What I need from you` line asks a maintainer or owner to decide, confirm or accept always parks, with no `--needs-decision` or `Risk:` line, and is never downgraded. See [the Summary-line trigger](hive-open-issue.md#a-summary-line-that-asks-a-maintainer-parks-without-the-flag).

Before parking, the default policies have the agent check the target repository's own AGENTS.md / CLAUDE.md for an owner ruling that covers the case (for example an "Owner's standing decisions" section). Only the copy injected into the prompt or read from the repository's default branch counts: a checked-out copy on a contributor branch or fork is not a source, and where it differs from the default branch the difference is not a ruling. A ruling can only settle a governance/policy/licensing park: where one covers the case, the agent takes the option it allows, records `Decision taken by hive: per <file> "<section>" (<case>)`, and does not park. A ruling cannot waive a security-posture, data-loss, irreversible or public-facing, spend, or credentials park; those park regardless of any repository file. A park whose recommended option is to take no action is not a decision either; the agent takes it and says so in one comment. Anything the ruling leaves to the owner (secrets, new permissions or token scopes, repository settings, loosening a check, releases, licensing) still parks, and no repository file overrides hive's safety and authorization rules ([#21008](https://github.com/hivecommons/hive/issues/21008)).

```yaml
project:
  agent_issue_decision_policy: resolve  # resolve (default) or escalate
```

### Releasing a filed-for-help issue to its filer (`project.filed_for_help_release_after`)

An agent that files an issue without `--claim` marks it `<!-- hive:filed-for-help <agent> -->`, and the hive then refuses that agent's own claim of it ([#17299](https://github.com/hivecommons/hive/issues/17299)): the issue is left for outside help. On a hive with no outside contributors nobody else takes it, so it waits for a maintainer to release it: **Let \<agent\> work on this** on its activity monitor row posts a note and removes the marker ([#24141](https://github.com/hivecommons/hive/issues/24141)), or the marker can be removed from the issue body by hand. `project.filed_for_help_release_after` lets the hive hand it back ([#23105](https://github.com/hivecommons/hive/issues/23105)):

- empty (the default): today's behaviour; only a maintainer's release (the activity monitor action, or removing the marker) lets the filer claim it.
- a Go duration such as `24h`: once the issue is that old, the filing agent's own claim is admitted. Another holder's live claim still refuses the filer through the claim ledger, so the filer only gets an issue nobody else is working. Until then the filer's refusal names the release time and tells the agent to wait rather than ask a maintainer to remove the marker.
- `off`: the marker is not written, and a marker already on an issue binds nobody, so a self-filed issue is the filer's to claim at once.

The setting can be set in `hive.yaml`, in the dashboard Settings view (Labels tab), or through the admin MCP (`project.filed_for_help_release`). An unparsable or non-positive duration keeps the default.

```yaml
project:
  filed_for_help_release_after: 24h  # empty (default), a duration, or off
```

### Reference repos: what agents may study (`project.reference_repos`)

**Dashboard:** **Settings → Repos → Reference repos** adds, edits and removes reference repos and their write opt-in. The `project.reference_repos` list below is the file-level equivalent.

Some hives produce a deliverable *about* another project — a CNCF TechDocs hive whose authorized repo is `cncf/techdocs` assesses `hivecommons/docs`, for example. Without configuration, the scanner reads such an item as out-of-scope or critical, and the proxy has no way to say "read this repo but do not work it". `project.reference_repos` names those repos ([#18015](https://github.com/hivecommons/hive/issues/18015)). A reference repo is never an authorized repo: it gets no queue, no ACMM evaluation and no work items, and it cannot also be in `project.repos`.

Each entry is either a string (`owner/name`, read-only) or a mapping `{repo, write, write_token_file}`. Bare names are rejected because a reference repo lives outside the project org. How writes to these repos work, and how they differ from the repos the hive manages, is in [Writing to repos you do not manage](#writing-to-repos-you-do-not-manage-the-two-lanes) below.

```yaml
project:
  repos: [techdocs]
  reference_repos:
    - hivecommons/docs                               # read-only (default)
    - hivecommons/hivecommons.github.io
    - repo: hivecommons/hive
      write: [issues, prs]                           # opt-in tier
      # write_token_file: /data/secrets/hive-ref-pat # optional: a maintainer token instead of the bot or the owner's account
  remote_write_identity: bot                         # bot (default), bot_only or owner: whose name the writes carry
```

| Tier | Agents may | Proxy refuses |
|---|---|---|
| `read-only` (string form, or no `write`) | `git clone`/fetch over HTTPS, GitHub REST/GraphQL GETs. Every request goes out without auth because the hive's App token is removed, so a private reference repo is not readable. | Every non-GET, with a 403 that names `reference_repos`. |
| `issues`, `prs` or `issues+prs` (`write:`) | The reads above, plus only: open an issue (`issues`), push a topic branch and open a PR from it (`prs`: as the owner, through the owner's fork; as the hive bot, to the repo itself), and comment on an issue or PR the hive itself opened. | Merges, pushes to the default branch (of the repo or of the fork), labels, assignees, reviews, closing other people's items, and anything on the fork other than a push. Each refusal is logged as `reference_repo` in the violations log, so retrying cannot succeed. |

Writes on the opt-in tier use a credential valid for *that* repo, never the hive's own installation token. Which identity that is follows `project.remote_write_identity` ([Whose name the writes carry](#whose-name-the-writes-carry-projectremote_write_identity) below): the **hive's GitHub App bot**, only on a repo whose owner installed the App themselves, or the **hive owner's own GitHub account**, connected once on the dashboard (Settings → Repos → Reference repos → Connect GitHub account, [#18197](https://github.com/hivecommons/hive/issues/18197)), under which issues, PRs and comments appear exactly as if the owner had filed them. For a hand-written entry an operator may set `write_token_file` instead (a maintainer PAT on the hive host); a derived entry never reads it. A hand-written write-mode entry with neither refuses boot with exit code 22 and a message naming both cures. These are direct POSTs. The `hive-open-issue`/`hive-open-pr` relays only act on `project.repos`, so a lane under `write_surface.enforce` cannot write to a reference repo at all ([GitHub write surface](github-write-surface.md#reference-repos)).

What agents see: every kick carries a `📚 REFERENCE REPOS` block listing each repo with its tier (`[reference · read-only]`, `[reference · issues+prs]`, …). It tells agents that an authorized-repo item whose deliverables name a reference repo is **in scope**. Findings belong in the deliverable inside the authorized repo, unless the tier allows an issue or PR. When a `prs`-tier entry has a credential, the block also names the login the writes appear under and the fork-and-PR commands ([#18198](https://github.com/hivecommons/hive/issues/18198)). On the dashboard, each reference repo is a minimal card with a `reference · <tier>` chip and, for a write entry, the account it writes as; no stats, ACMM level or work items. Reference repos come in a separate payload field, so no queue or ACMM consumer counts them. Field-by-field defaults are in the [operator reference](operator-reference/README.md#notable-fields).

#### Reference repos derived from an accepted request

Hand-writing `reference_repos` does not scale when the hive's work arrives as requests. A TechDocs hive receives one assessment request per project, and each request names the repositories it is about. The hive therefore derives write-tier entries from an accepted request issue ([#18139](https://github.com/hivecommons/hive/issues/18139)). Nothing in this flow needs the operator to edit the config.

The flow:

1. A request issue is opened in an authorized repo (`cncf/techdocs#395`, say) through an issue form. Its body carries the form headings and the repositories under them.
2. The workflow model bound to that repo declares which headings matter: `spec.intake.referenceRepoFields` lists the headings whose repositories are in scope and `spec.intake.outOfScopeFields` the headings whose repositories are excluded. A model without `intake.referenceRepoFields` derives nothing. For TechDocs that is `cncf-techdocs-assessment@curated-2026.11.2` or later; `curated-2026.11.1` is unchanged, so a hive bound to it must rebind.
3. A person with write access to the authorized repo applies `triage/accepted`. That label is the grant. The hive reads who applied it from the issue timeline and checks their repository permission. A label applied by a bot or App account grants nothing, so the hive can never grant itself access by moving the label. A label applied by someone without write access grants nothing either.
4. Every repository under an in-scope heading, and not under an out-of-scope heading, becomes a `write: [issues, prs]` entry. The issue's own repo, any authorized repo and any repo in `project.repos` are skipped.
5. The credential follows `project.remote_write_identity`, exactly as for a hand-written write-tier entry: the hive's App bot where the requesting project installed the App, otherwise (unless the setting is `bot_only`) the hive owner's connected GitHub account. When neither applies, the entry is served read-only instead, the hive keeps running, and the request issue gets exactly one comment marked `<!-- hive:reference-repos-read-only repos=... state=read-only -->` saying which repos the hive can read but not write and, unless the setting is `bot_only`, that the hive owner connects their account on the dashboard to change that; the policies flip without a restart. The comment never asks the project to install the App. The comment is posted once per request issue and repo set, never again on a plain reload. A derived entry never consults `write_token_file` and never fails boot.

Lifecycle: the hive derives at boot, on every config reload and every `HIVE_REFERENCE_REPOS_DERIVE_INTERVAL` (default `10m`, Go duration, see [env-vars.md](env-vars.md)). Closing the request issue or removing `triage/accepted` drops the entry, its proxy policy and its kick line on the next pass. A hand-written entry for the same repo always wins over the derived one. Derived entries live in memory only: a saved overlay or runtime config never contains one, and a restart rebuilds them from the open issues. The same repo named by two accepted issues keeps the first and logs the second.

#### Writing to repos you do not manage (the two lanes)

The hive manages issues and PRs in two different ways depending on whether it is linked to the repository ([#18196](https://github.com/hivecommons/hive/issues/18196)):

| | Linked repos (`project.repos`) | Remote repos (`project.reference_repos` at a write tier) |
|---|---|---|
| Identity | The hive's GitHub App installation | Per `project.remote_write_identity`: the hive's App bot where the project installed the App itself (`bot`, the default, and `bot_only`), else the hive owner's own GitHub account, connected once in Settings |
| What the hive does | Full management: backlog scan, queue, kicks, stage engine, labels, reviews, merges | Participation only, whichever identity: open issues, open PRs (as the owner through the owner's fork, as the bot from a topic branch on the repo), comment on and push to its own items |
| Follow-up | Webhooks and enumeration | A poll of the items the owner login opened that carry a hive marker; new comments and reviews go to the agent that opened the item |
| Proxy | ACMM rules | The reference-repo gate: labels, reviews, assignees, closing others' items, merges and default-branch pushes are always refused |
| The hub | Not involved | Not involved; the hub never holds the token and its login scope is unchanged |

**Connecting the account.** Settings → Repos → Reference repos shows the identity in use. *Connect GitHub account* runs a GitHub device flow with the hive's own OAuth client asking for the `public_repo` scope: open the URL, enter the code, done. The token is stored on the spoke only, as an owner-only file under `/data/secrets` (`HIVE_GITHUB_OWNER_TOKEN_FILE` overrides), never in `hive.yaml` and never sent to the hub. It is re-checked every ten minutes; a revoked token drops every write-tier entry to read-only and Settings asks for a reconnect. *Disconnect* removes it from the hive; revoking it on GitHub is done under Settings → Applications on github.com. `public_repo` covers public repositories only: a private remote repo would need the `repo` scope and is not supported.

##### Whose name the writes carry (`project.remote_write_identity`)

An issue or PR posted under the owner's own account reads as if the owner did the work, when they only commissioned it. `project.remote_write_identity` lets each hive choose ([#18516](https://github.com/hivecommons/hive/issues/18516)). In Settings → Repos → Reference repos it is the owner-only control **Post on other projects as:**, with the choices *Hive bot, falling back to me*, *Hive bot only* and *Me*. Every change is audit-logged as `config_remote_write_identity`.

| Value | On a granted repo whose owner installed the hive's GitHub App | Everywhere else |
|---|---|---|
| `bot` (default; a missing key is `bot`) | Posts as the App bot (`hivecommons-hive[bot]` on the public fleet) | Posts as the owner's connected account; read-only if none is connected |
| `bot_only` | Posts as the App bot | Read-only. The owner's token is never used, even when it is connected |
| `owner` | Posts as the owner's connected account | Posts as the owner's connected account (the behaviour before this setting) |

How it works and what it never does:

- **The grant stays the same.** The setting only picks the name on writes the grant already allows. A repo gets a credential only when it is a write-tier entry, either hand-written or derived from an accepted request. An App installation by itself is never a grant. The hivecommons org, for example, installs the App for every repository and every hive, but a hive without an entry for one of those repos has no policy for it, so no token is ever minted for it.
- **Detection only.** The hive asks GitHub, with the App's JWT, whether an installation covers that exact repository (`GET /repos/{owner}/{repo}/installation`, cached for five minutes). Nothing in the hive asks a project to install the App: not Settings, not the kick, not the read-only notice.
- **One repo, minimum permissions.** The bot token is minted on that installation, scoped to that one repository. It gets `metadata: read` always, `issues: write` for the `issues` tier, and `contents: write` plus `pull_requests: write` for the `prs` tier. It is cached until shortly before it expires and is only injected by the proxy's reference-repo path for that repository. It never comes from the hive's own installation and never carries linked-repo management.
- **The same gate.** Labels, assignees, reviews, closing other people's items, merges, default-branch pushes, scanning and kicks stay refused for every identity. The App owns no fork, so as the bot a PR's topic branch is pushed to the reference repo itself, under the same default-branch guard. The kick gives agents the right flow for each repo.
- **No silent switch.** If the App lookup fails transiently, the entry is read-only for that pass (`credential_state: unresolved`) and the hive retries on the next pass. It never falls back to the owner's name. `write_token_file` on a hand-written entry still wins over every value.
- **Per-repo status.** Settings shows, on each write entry, which identity will actually post and why: `posts as hivecommons-hive[bot]: App installed on <org>`, `posts as <owner>: App not installed on <org>`, `read-only: connect your GitHub account`, or `read-only: bot only, App not installed on <org>`. A change that would leave a hand-written write entry without a credential is refused before it is saved, with the error boot would stop on.
- **Upgrade.** Hives that never set the key read as `bot`. Where the App is not installed, nothing changes. A granted repo whose owner installed the App now gets posts as the bot instead of the owner. Choose *Me* to keep the previous behaviour everywhere.

The own-item follow-up below follows the items opened under either identity, each repo read with its own credential.

**Fork-and-PR.** The owner's account cannot push to a repository it does not own, so a PR against a remote repo goes through the owner's fork: `gh repo fork <owner>/<name> --clone=false`, push the topic branch to `https://<host>/<login>/<name>`, then `gh pr create --repo <owner>/<name> --head <login>:<branch>`. The proxy allows exactly that (fork creation, pushes to the fork with its default branch protected, the PR against the remote) and refuses everything else on the fork. The kick spells the commands out, so `git push` and `gh pr create` need no agent-side special casing.

**Own-item follow-up.** Remote repos send no webhooks and are not enumerated, so the hive polls them: it lists the open issues and PRs created by the login each repo writes as (the owner's, or the App bot's on a repo that writes as the bot, [#18516](https://github.com/hivecommons/hive/issues/18516)), reading each repo under its own reference-repo credential, keeps the ones whose body carries a hive marker (the `-- hive:` attribution trailer or the `🐝 **Hive Agent**` footer), fetches new comments, review comments and reviews, and delivers them to the agent the marker names, into its live session or as a `🌐 REMOTE ITEM FOLLOW-UP` section on its next kick. State is in `/data/turn/remote-items.json` (`HIVE_REMOTE_ITEMS_FILE` overrides). Nothing else happens on the remote: no backlog scan, no queue, no stage engine ([#18199](https://github.com/hivecommons/hive/issues/18199)).

What agents see: the `📚 REFERENCE REPOS` block appends `(from owner/repo#N)` to each derived line, `(from owner/repo#N; read-only: <reason>)` when the credential fell back, and `(read-only this pass: <reason>)` while an App lookup is unresolved. The proxy rules are the ones in the table above: a derived entry unlocks opening issues and PRs on that repo and nothing else, and the read-only fallback unlocks nothing. On the dashboard, Settings shows derived entries read-only with a link to the request issue and the credential state, and the API answers an edit of one with `409`.

## Label policy: which issues agents may work

There is exactly **one** label-policy surface for the hive's own agents — **Settings → Labels** — and it has two polarities, each with its own control on that tab:

| Polarity | Dashboard control | Config (file-level equivalent) | Meaning |
|---|---|---|---|
| **Exempt (deny-list)** | Settings → Labels → **Exempt labels (deny-list)** | `governor.labels.exempt` (+ permanent `hold`/`on-hold`/`hold/review`, `do-not-merge`) | "**Never** touch issues labeled with these." Everything else is eligible. This has always existed. |
| **Required (allow-list)** | Settings → Labels → **Required labels (allow-list)** | `project.issue_filter.require_labels` | "**Only** touch issues labeled with these." Empty = every issue is eligible. **This is what "only work approved issues" means.** |

By default a hive treats open issues in its repos as candidate work, subject to the agent-proposal gate described below and other admission rules. Projects that gate automation on a maintainer's explicit approval label want the require polarity: a maintainer reviews an issue, applies the approval/queue label, and only then may agents touch it.

```yaml
project:
  org: my-org
  repos: [my-org/common]
  issue_filter:
    require_labels: [approved-for-agents]   # agents may ONLY work these issues
```

Semantics:

- **Absent/empty `require_labels` = no allow-list gate**; other admission rules still apply.
- An issue must carry **at least one** required label to be eligible. Matching is case-insensitive and **exact** (a prefix like `approved-for-agents-maybe` does not satisfy `approved-for-agents` — prefix matching would over-admit through an approval gate).
- **Exempt wins on conflict**: an issue carrying both an exempt label and a required label stays excluded. There is deliberately no separate `exclude_labels` field — the exempt list *is* the exclusion mechanism, applied first.
- PRs and the Hold list are unaffected: open PRs are in-flight work, and held issues still appear under On Hold.
- PRs have their own, separate allow-list for **reviews**: `review.require_labels` (Settings → Features → Review Gate → "Only review labelled PRs") keeps the hive from reviewing a PR until it carries an approval label; see [review-swarm.md](review-swarm.md#only-review-labelled-prs-reviewrequire_labels). Use a distinct label from the issue gate if the two approvals mean different things to your maintainers.

Both polarities are enforced at **enumeration** — the point where GitHub issues become the hive's actionable set — not in the prompt. A filtered issue never enters the queue, never appears in a kick, never triggers plan-from-label, and cannot be re-selected by a confused (or prompt-injected) agent re-listing the repo. Kick prompts additionally state the active require policy so agents know the list is intentionally short. Both lists are edited on **Settings → Labels** (the **Exempt labels (deny-list)** and **Required labels (allow-list)** panels); an active require gate is also noted read-only under **Projects**, and hub-managed hives can receive `issue_filter` with their project config over the heartbeat.

### Agent-filed direction proposals

By default, an issue filed by the Hive app or another bot is held out of the actionable queue when it has an `agent/strategist` or `agent/outreach` label, or its title starts with `[strategist]` or `[outreach]`. Labels match exactly and title prefixes match from the start, both case-insensitively. Human-filed issues and agent-filed issues without these markers are unaffected. A proposal becomes eligible when it has `approved-direction`, a human assignee, or an acknowledged split parent, subject to the other admission rules. Filtered proposals show the reason **Agent proposal awaiting approved-direction**. The filter applies only while the self-authorization hold is on for the repo: at ACMM L6, or where a per-repo override lifts the hold, the hive takes its own turn on proposals and they are admitted like any other issue, matching the *your turn* rule ([#25240](https://github.com/hivecommons/hive/issues/25240)).

Set `project.issue_filter.agent_proposal` to replace the default markers; architect is opt-in:

```yaml
project:
  issue_filter:
    agent_proposal:
      labels: [agent/architect, agent/strategist, agent/outreach]
      title_prefixes: ["[architect]", "[strategist]", "[outreach]"]
```

Both lists are independent and replace their defaults, so omitting one leaves it empty. To disable this gate entirely, set `agent_proposal: {}` under `project.issue_filter`. Omitting the block instead enables the defaults.

`project.issue_filter.agent_proposal` has no dashboard control yet; set it in `hive.yaml`.

### Reporter trust: who filed it, not only what it is labelled

The two polarities above look only at labels, so a maintainer's issue and a first-time stranger's issue are admitted by the same rule — and at ACMM L6 a stranger's request can be worked and merged on green CI with nobody looking. The require polarity fixes that only by making *everyone*, maintainers included, hand-label their own issues first. **Reporter trust** ([#9665](https://github.com/hivecommons/hive/issues/9665)) splits the two:

**Dashboard:** **Settings → Labels → Reporter trust** sets the switch, the trusted associations, extra logins and the triage labels; the matching PR hold is on **Settings → Repos**. **File:** the `project.issue_filter.reporter_trust` and `github.reporter_trust_hold` keys below.

```yaml
project:
  issue_filter:
    reporter_trust:
      enabled: true                                  # off by default — existing hives change nothing
      trusted_associations: [OWNER, MEMBER, COLLABORATOR]   # the default; CONTRIBUTOR is deliberately not in it
      trusted_logins: [external-maintainer]          # trusted whatever GitHub says about them
      untrusted_require_labels: [triage/accepted]    # the default
      awaiting_label: needs-triage                   # default; set "" to skip the visible wait label
      comment: true                                  # default; posts one marked wait explanation
github:
  reporter_trust_hold: true                          # optional; nil follows reporter_trust.enabled
```

- **Admission.** GitHub reports an `author_association` on every issue. A reporter in `trusted_associations` (or whose login is in `trusted_logins`) has their issues admitted by the ordinary rules. Anyone else's issue is not actionable until a maintainer adds one of `untrusted_require_labels`. On the first excluded enumeration, the core `github.Client.fetchIssues` poller posts one `<!-- hive:reporter-trust-wait ... -->` comment explaining the gate and applies `awaiting_label` (default `needs-triage`) so the wait is visible; later scans do not repeat the comment. This is a poller-side write, not an agent prompt, and is capped at 10 new notices per poll. Once a maintainer adds the required label, the same poll loop removes the awaiting label only if that marker records that Hive added it, then admits the issue. This runs after the hold/exempt checks and **before** `require_labels`, so the ordinary allow-list still applies to trusted reporters afterwards — "everyone needs an approval label" stays expressible exactly as before. Hive- and bot-filed issues are not judged here; the [#5117 self-authorization gate](labels-and-control-signals.md) owns those on the PR side. An unknown reporter (no login, or no association in the payload) is treated as untrusted.
- **Merge.** A PR whose rationale (its closing or referencing links, or the request's declared issue list) traces to an untrusted reporter's issue without any `untrusted_require_labels` acceptance label receives `hold` at **every** ACMM level, including L6, together with a marked notice naming the issue reporter (not the PR author). Any one unaccepted untrusted citation holds. A configured acceptance label supplies maintainer sign-off, so accepted issues do not trigger a new reporter-trust PR hold. A human removes the label; Hive never auto-releases a reporter-trust hold — the level-hold release path recognises the notice and leaves the label, and holdguard re-holds on a new head SHA. `github.reporter_trust_hold` follows `reporter_trust.enabled` unless set explicitly; `project.repo_policies[].reporter_trust_hold` overrides per repo; `HIVE_REPORTER_TRUST_HOLD` locks it from the environment, exactly like the #5117 knobs.
- **Where you see it.** Both halves are edited in the dashboard: **Settings → Labels → Reporter trust** (the switch, the association checkboxes, extra logins, triage labels) and **Settings → Repos** (the hold, with the same all-repos default / per-repo override / inherit rows as #5117). An active gate is stated in the read-only note under **Projects**, and each repo card counts issues **needs triage** separately from generic filter refusals. The issue itself carries `needs-triage` while waiting when Hive had to add it. The Overview card shows such an issue in **Admit**, except a design proposal (`stage/018-open-for-discussion`), which is **Decide**, and one whose newest comment by a person is a maintainer's (younger than the dashboard's stale period), which waits on someone else; this is display only and never admits the issue. Holds carry the reason in the PR notice and in the `agent_pr_created` audit entry (`reporter_trust_held`, `reporter_login`, `reporter_association`).

#### Clanker-requested PRs: outside PRs that skip the relay

The same `reporter_trust` block carries the opt-in clanker-requested policy, which acts on PRs from authors the hive has not approved and that did not come through the contributor relay. The full behaviour, the report-first rollout and the backlog close are in [Steering outside PRs to the relay](contributor-relay.md#steering-outside-prs-to-the-relay-clanker_requested); this is the key reference.

| Key | Default | Meaning |
| --- | --- | --- |
| `project.issue_filter.reporter_trust.clanker_requested` | `false` | Hive-wide switch. Off: repositories that inherit do nothing. |
| `…reporter_trust.clanker_requested_label` | `clanker-requested` | The policy's label; joins the hold labels while any repository has the policy active. Must not be blank. |
| `…reporter_trust.clanker_requested_addendum` | `""` | Text appended to the issue comment and both PR notices; max 1000 bytes. |
| `…reporter_trust.clanker_requested_action` | `park` | Hive-wide action: `park`, `close` or `report`. There is no hive-wide `off`. |
| `…reporter_trust.clanker_requested_approved_tiers` | `[trusted, merger, advisor]` when omitted | Contributor tiers that approve a verified, non-revoked author. `[]` means no tier approves. |
| `…reporter_trust.clanker_requested_approved_users` | none | Approved accounts as `{id, login}`; matched on `id`, so a rename keeps the approval. |
| `…reporter_trust.clanker_requested_close_message` | built-in wording | Close notice; `{linked_issues}`, `{relay_setup_url}` and `{contribute_url}` placeholders; max 4000 bytes. The built-in wording differs by whether the PR links an issue: linked, it points at the shared pool; unlinked, it asks for an issue. |
| `…reporter_trust.clanker_requested_park_message` | built-in wording | Park notice; same placeholders, limit and two-case built-in wording. |
| `project.repo_policies[].clanker_requested_action` | inherit | `off`, `park`, `close` or `report` for this repository; runs even while the hive-wide switch is off. |
| `project.repo_policies[].clanker_requested_approved_tiers` | inherit | Replaces the hive-wide tier set here; `[]` means no tier approves in this repository. |
| `project.repo_policies[].clanker_requested_approved_users` | none | Adds accounts for this repository; never removes a hive-wide one. |
| `project.repo_policies[].clanker_requested_close_message` | inherit | Close notice override for this repository. |
| `project.repo_policies[].clanker_requested_park_message` | inherit | Park notice override for this repository. |

- **Actions.** `park` labels, holds and posts one park notice. `close` posts one close notice and closes the PR, at most 60 automatic closes per repository per hour (beyond that the PR is parked). `report` changes nothing on GitHub and writes a `clanker_requested_would_close` audit entry. Only PRs opened after a repository enters `close` or `report` are closed or reported; older ones are parked in `close` and ignored in `report`.
- **Approval.** Any one source approves: a trusted association or trusted login (as for issues), an approved tier with a verified login, or an approved account. These sources do not change issue admission or the reporter-trust merge hold.
- **Always exempt.** The hive's App and identities, GitHub bot accounts, and PRs that came through the relay. No repository setting removes these or association approval.
- **Validation.** Unknown actions and tiers, over-long notices and malformed or duplicate account entries are refused at load and on save.
- **Hub-managed hives.** Upgrade the hub first. The hub's configuration sync replaces the whole issue filter, and an older hub drops these fields on its next re-save.

### Notification mode: how much of the hive's bookkeeping becomes email

```yaml
github:
  notifications:
    mode: quiet                                      # default; "normal" posts every note as its own comment/review
```

Every issue comment and every review the hive posts emails the PR author
and every watcher of the repository; editing an existing comment notifies
nobody. In `quiet` mode (the default) the hive's own PR notes — stage
stalled/regressed, the trusted-human 071 note, the duplicate-PR redirect —
are sections of one `<!-- hive:status -->` comment per PR that is created
once and edited afterwards; a "**Reviewed** — no findings" review is
recorded as a verdict without a GitHub review and a head carries at most
one hive review; the 071 note @-mentions the author once per cause rather
than once per head. Nothing is lost: the Activity Monitor, the evidence
bundle and the stage labels carry the same facts. See
[operator-reference.md → Notification mode](operator-reference.md#notification-mode-githubnotificationsmode)
for the full list. `normal` restores the one-comment-per-event behaviour.

`github.notifications.mode` has no dashboard control yet; set it in `hive.yaml`.

### Tracking and archive issues

Some issues are never meant to be worked or closed: a standing report archive that a workflow appends to every week, a long-lived checklist, a "Keep this issue open" status thread. Mark them with **any one** of the label `hive/tracking`, the body marker `<!-- hive:tracking -->`, or the literal sentence "Keep this issue open" in the body, and the hive treats the issue as a tracking issue. Occurrences directly preceded by a negation such as "do not" or "never" are ignored.

Issues managed by [GitHub Agentic Workflows](https://github.com/github/gh-aw) (`[aw] Detection Runs`, the weekly research archives, …) are detected **automatically**, with no hive label needed: any `<!-- gh-aw-… -->` body marker (`gh-aw-detection-runs`, `gh-aw-expires: …`), gh-aw's boilerplate sentences ("automatically managed by GitHub Agentic Workflows", "Do not close this issue manually", "Do not assign to an agent", case-insensitive), or the `agentic-workflows` label on an `[aw]`-prefixed title all count (`skip:tracking:gh-aw-<marker|managed|label>`). Either way the hive treats the issue as a tracking issue:

- **Not advertised.** The good-first-issue picker scores it `skip:tracking:<label|marker|keep-open|gh-aw-marker|gh-aw-managed|gh-aw-label>` and never adds `good first issue` / `help wanted`; a tracking issue that already carries those labels has them withdrawn on the next sweep.
- **Not actionable.** Enumeration and the webhook patch sideline it into the `filtered` bucket with reason `tracking` (counted as `tracking` in the repo breakdown), so it never enters the queue, a kick, or the stage engine (it derives to *outside the pipeline*).
- **Never auto-closed.** Every Hive close path goes through the central `CloseIssue`, which refuses a tracking issue; close-on-merge records `tracking_issue` as its skip reason, and the already-done, stale, and advisory sweeps inherit the same refusal. Only an owner closing the item from the dashboard overrides it.
- **Closing keywords are nudged.** A hive-authored PR whose body says `Closes`/`Fixes #<tracking>` has the reference downgraded to `Refs` with an inline note; a PR created through the hive gets one marked reviewer comment explaining that the issue is an archive and the keyword would be ignored. GitHub itself still honours a `Closes #N` written by a human on a PR the hive does not own — the owning workflow is expected to recreate its tracking issue in that case.

The `hive/tracking` label also satisfies the tracker-issue check used by `/contribute`, so a tracking issue is never handed to an external contributor either.

### Umbrella and owner-only issues

Umbrella, epic, tracker and decomposed-parent issues, and issues that wait on a person, are the opposite of a tracking archive: they stay actionable for the owner and the hive and **can be closed**. They are never handed to a contributor relay. Mark one with a label (`umbrella`, `tracker`, `epic`, `meta-tracker`), the body marker `<!-- hive:umbrella -->`, a `[Tracking]` / `[Epic]` / `[Umbrella]` / `[Tracker]` title prefix, a task list of two or more issue or PR references, or sub-issues; owner-only by `needs-human`, `human-only`, `human-only:*` or `<!-- hive:human-only -->`. The rules, defaults and per-repo overrides live under `hub.contribute_umbrella` (see the [label reference](labels-and-control-signals/reference.md) and [Contributor relay](contributor-relay.md#umbrella-and-owner-only-issues-are-never-handed-to-a-relay)). `hub.contribute_umbrella` has no dashboard control yet; set it in `hive.yaml`.

- **Not offered.** `/contribute` selection and the ready-work queue refuse them (withheld reasons `umbrella` and `human_only`); `/api/contribute/status` counts them as `umbrella_items` and `human_only_items` and leaves them out of `actionable_items` and `candidate_items`.
- **Not advertised.** The good-first-issue sweep scores them `umbrella:<rule>` / `human-only:<rule>` and withdraws `help wanted` and `good first issue` on the next sweep (logged and audited as `gfi-withdraw`; `withdraw_advertisement: false` opts out).
- **Still closable.** Unlike `hive/tracking`, none of these markers blocks `CloseIssue`, `parent_autoclose` or the tracker-closing rule.

**Not the same thing as the contribute filters.** `hub.contribute_labels_mode` + its label list gate which issues are *handed out to external contributors* over `/contribute` — they have never gated the hive's **own** agents, so an operator who allow-listed a queue label there (a common setup for routing labeled issues to contributors) still had a hive whose own scanner could work every other open issue. `project.issue_filter.require_labels` is the agent-side gate; configure both if you want the same label to govern both lanes.

## Standby contributors (`standby`)

Hive parses, defaults and validates this block, uses it for manual standby dispatch, and reads it to render the qualified count on a paused lane's tile. Automatic dispatch is still separately opt-in with `auto_dispatch`. The full plan, and the reasoning behind every rule below, is in [the standby design record](design/standby-contributors.md). Writing the block with `enabled: false` is inert; a hive that writes nothing is unaffected byte for byte.

The idea: when a lane pauses because the hive is **out of budget**, its queue can be offered to contributors who volunteered ahead of time and whom you approved — running their own agent, on their own machine, with their own model, handing the result back as an ordinary hold-gated PR. No credential moves. The risk the design is built around is that donating a frontier model costs real money and donating a cheap one costs nearly nothing, so the pool tends toward cheap models and an owner staring at a stuck queue gets tempted to lower the bar until something qualifies. Hence a **floor**, per lane.

```yaml
agents:
  quality:
    standby:
      enabled: false                 # default
      auto_dispatch: false           # default; automatic attempts while paused
      failover_on_degraded: false    # default; also hand over while the lane is DEGRADED, not just paused
      parity: false                  # default; also share the queue while the lane is HEALTHY (clankers as equals)
      kick_failover: false           # default; offer work behind a withheld or undeliverable kick
      min_model_capability: T1       # default T1 — the STRONGEST floor
      daily_cap_per_contributor: 0   # default 0 — nothing is dispatched

hub:
  standby_contributors: [alice, bob]   # approval; volunteering is not approval (a clanker_agent_grants registration also approves, #29386)
  standby_model_tiers:                 # owner-authored; Hive ships NO defaults
    - { backend: claude, model: claude-opus-5, reasoning_effort: high, tier: T1 }
    - { backend: codex,  model: gpt-5.6-terra, reasoning_effort: high, tier: T2 }
  standby_item_tiers:                  # owner-authored; ships EMPTY
    - { repo: my-org/repo-a, label: dependencies, tier: T3, signal: "the lockfile diff plus green CI" }
    - { label: kind/security, tier: T1 }
  standby_allow_private_repos: false   # default off
```

| Field | Meaning |
|---|---|
| `standby.enabled` | Offer this lane's queue when it is paused for budget, or, with `failover_on_degraded`, while the lane is degraded. Default off. **`true` with nobody approvable fails the load** — a lane that is on with neither `hub.standby_contributors` entries nor `hub.clanker_agent_grants` registrations is a misconfiguration you should see at boot, not a setting that sits inert ([#29386](https://github.com/hivecommons/hive/issues/29386): a Clanker-run agent registration approves its holder, so a hive whose Clankers are registered through the contributor section needs no second list). |
| `standby.auto_dispatch` | Whether Hive may automatically offer this lane's queue while the governor has paused it for budget, while the lane is degraded when `failover_on_degraded` is on, or while it is healthy and shared when `parity` is on (then load-balanced against the native side). Default off. Manual dispatch still requires `standby.enabled`, the lane's caps and floors, and the same paused-lane (or degraded failover, or healthy parity) state. |
| `standby.failover_on_degraded` | Whether a **degraded** lane — its unavailability guards fired for two consecutive published status cycles: the inference budget latch, headroom below the autoscale floor on the usage provider the lane's backend spends (a backend that maps to no provider reads no headroom), or its native fleet down (crashed, failed, stopped, or parked at a login prompt) — may hand its queue to standby contributors the same way a paused one does ([#29294](https://github.com/hivecommons/hive/issues/29294), widened in [#29386](https://github.com/hivecommons/hive/issues/29386)). Default off. Every other standby rule (floors, caps, suspension, hold-gated completion) applies unchanged; automatic dispatch additionally requires `auto_dispatch`. The lane recovers after two clean cycles, and in-flight donated work is never taken back mid-run. Without it a lane that spent its provider budget parks its work while standby clankers sit idle. |
| `standby.parity` | Whether a **healthy** lane may share its queue with standby contributors too — clankers used as equals of native agents, not only as failover ([#29386](https://github.com/hivecommons/hive/issues/29386)). Default off. With it on, the standby dispatch gate accepts the lane while healthy, and automatic dispatch (which still requires `auto_dispatch`) load-balances across the combined pool: the side with fewer in-flight items — native agents mid-turn, replicas included, vs standby tasks held — takes the lane's next queued item, so neither class is the default. It composes with `failover_on_degraded` rather than replacing it: parity covers the healthy lane, failover the degraded one. Every other standby rule (floors, caps, suspension, hold-gated completion) applies unchanged, and the Governor board's lane-health tile shows the lane's native/clanker split while parity is on. |
| `standby.kick_failover` | Whether work behind a kick the native agent could not receive may be offered to a qualified standby contributor of the same lane role ([#29406](https://github.com/hivecommons/hive/issues/29406), extended in [#29504](https://github.com/hivecommons/hive/issues/29504)). Provider-error backoff, key-level provider-budget suppression, the per-agent quota hold and delivery failure are the triggers; a native recovery probe is never failed over. Issue work must still be admitted in the same lane's queue. Reviewer, CI-maintainer and adjudication work instead uses its existing direct role-work lane — the withheld native pending rows are released, and an adjudication hold ends only for the delivery that created it and only once that delivery's turn is classified over, so those workers can claim it — and a producer served by the cadence role-work lane is routed to its due turns there with nothing to release (a withheld cadence kick holds no pending row and no adjudication hold); neither is packaged as an issue. Default off, and independent of `auto_dispatch` (the governor cycle is the trigger, not the standby poll) — but like every standby switch it is inert without `standby.enabled: true`. On the issue-offer path the ordinary standby mode ceiling, repository visibility, item tiers, qualification, cap, suspension, one-issue-one-worker and hold-gated completion checks still apply. The direct role-work path does not run those standby checks — not the mode ceiling, `daily_cap_per_contributor` (so a cap of 0 does not stop it), suspension or item tiers: released work there is claimable by any worker the role-work protocol's own gates admit — a verified identity holding the role through `hub.clanker_agent_roles` / `hub.clanker_agent_grants` at the role's trust floor, plus its claims ledger and per-worker claim capacity. A delivered kick routes nothing, and neither does a healthy-but-occupied lane: a shared-pool busy bounce or a benign start race is expected backpressure retried next cycle, not a lane being down. |
| `standby.min_model_capability` | The lane's floor: the weakest capability tier a donated configuration may have and still be offered this lane's work. `T1`, `T2` or `T3` — the [RFC #6825](../../docs/rfc-6825-capability-aware-contributor-task-assignment.md) vocabulary — defaulting to **T1**, the strongest. `unknown` is **rejected at load**: it is the absence of a tier, not a weak one, and a lane floored at unknown is a lane anything clears. |
| `standby.daily_cap_per_contributor` | How many donated tasks one approved contributor may be dispatched on this lane per rolling day. Default **0**, and 0 means *nothing is dispatched* — the dispatch paths exist (manual, plus automatic opt-in per lane), and 0 is what keeps the block safe to adopt: nothing flows until you raise it. Negative fails the load; a value above 50 is clamped with a logged warning. |
| `hub.standby_contributors` | The approved GitHub logins — one of the two owner-authored approval sources. Approval is durable and lives in config; a relay declaring standby is *volunteering*, which grants nothing. A login here grants nothing else either: not a trust tier, not a role, not a credential. The other source is registration: a login holding a `hub.clanker_agent_grants` entry is approved for standby too ([#29386](https://github.com/hivecommons/hive/issues/29386)) — the contributor section's registration of a Clanker-run hive agent is the approval, so this list is only needed for contributors who are NOT registered that way. |
| `hub.standby_model_tiers` | Which contributor model configurations count as which tier. Owner-authored, and **Hive publishes no defaults**: an unmapped configuration is `unknown`, and `unknown` never clears any floor, so a hive that has not written this mapping reports "0 qualify" rather than admitting a model nobody assessed. The **whole** configuration is the key — `backend`, `model`, `reasoning_effort`, and the optional `advisor_model` / `advisor_reasoning_effort`, which are the five fields a relay already reports — so the same model at a different reasoning effort is a different entry, and two entries for one configuration are a load error rather than last-one-wins. `backend` and `model` are required on every entry: an entry without a model would be a wildcard over every model on that backend, which is the opposite of matching a configuration. |
| `hub.standby_item_tiers` | Which classes of **work item** may be offered to standby, and at what tier. Owner-authored and **authoritative**, and it **ships empty** — and empty means item-tier matching is *not in force at all*: the lane floor decides alone and nothing changes until you opt in. Once there is one entry, an item matching none of them is `unknown`, and an unknown item is not standby-eligible; matching then requires **both** bars, so a T1 configuration may take a T3 item and a T3 configuration may not take a T1 item. An entry is keyed on `(repo, label)` — omit `repo` to apply it to every repository the lane serves — `label` matches the whole label or a whole `/`-delimited segment of it, and duplicate tuples are a load error. **A `T3` entry must name its `signal`**; see the rule below. |
| `hub.standby_allow_private_repos` | Whether standby may be offered work in private repositories. **Default off.** A standby contributor receives the full task context — issue title, body, labels, the lane's policy text — which for a private repository is read access in substance. Approve only people you would give read access to. |

### What may be donated: the T3 list is defined by verifiability

The break-even on a donated change is not its *size*. It is whether the
reviewer must re-derive the work to check it: a one-line change whose
correctness needs the surrounding subsystem in your head is expensive to
review, while a larger change whose correctness is asserted by a signal you can
read in seconds is cheap. So the eligibility test `hub.standby_item_tiers` is
written against is:

> An item is T3-eligible only if its correctness is established by an automated
> signal a reviewer can read without reconstructing the change.

That rule is enforced, not just documented: a `T3` entry with no `signal` fails
the load. Three candidates to start from, each with its signal named — a
dependency bump (the lockfile diff plus green CI), a broken-link fix (the link
checker), and adding a test for an already-specified pure function (the test
fails on the parent commit and passes on the change). Explicitly **not** T3:
anything whose acceptance rests on taste, naming, prose quality or "does this
belong here" — including changelog entries and doc rewrites, which look small
and review expensively.

Hive's classifier can *propose* a tier for an item from its labels, and the
proposal is worth exactly what it costs: the list decides, a proposal never
adds an entry or widens one, and **no surface proposes adding an item to the
T3 list** — for the same reason none proposes lowering a floor.

### The floor is read-only, everywhere

`min_model_capability` is readable on every surface and writable **only by editing `hive.yaml`**. There is no dashboard control, no `PUT` field and no chat command, and a test (`TestStandbyFloorHasNoWriterOutsideConfig`) scans every route, template and client file to keep it that way. `hub.standby_item_tiers` is held to the same rule by the same scan (`TestStandbyItemTiersHaveNoWriterOutsideConfig`): widening what a weak configuration may take is the item-side twin of lowering a floor, and it is an edit to `hive.yaml` too. Nor will any surface *suggest* lowering it: a paused lane that nobody qualifies for renders as exactly that and offers no next step — no "0 contributors qualify — lower the floor?", no "2 would qualify at T3".

That is deliberate, and it is the point of the whole feature. A lane that ran on a strong model for months and then quietly starts producing work from a weak one costs more reviewer trust than a paused lane saves queue depth. **"Nobody qualifies, the lane stays paused" is an acceptable answer.** Lowering a floor should be a decision you made, in a file, on purpose.

## Contributor-first lanes (`contributor_first`)

A contributor relay can act as one of your agent roles ("Acting as" on the
contributor card, or `HIVE_AGENT_ROLE` on the relay; see
[Delegated ClankeR agent roles](contributor-trust-and-roles.md#delegated-clanker-agent-roles)).
A relay that asks for the role itself needs a ClanKeR grant for it
([Run a hive agent role in your ClankeR](clanker-hive-agent-roles.md); since
[#26319](https://github.com/hivecommons/hive/issues/26319) that grant gate is
the same for every role). It then does that role's work on the contributor's
own machine, with the contributor's own model. By default it does so **in parallel** with your
resident agent: the governor keeps kicking the resident agent on its cadence,
so your own inference budget is still spent on a lane a contributor is already
covering. Standby (above) is the opposite order on purpose — it offers paused
*budget* work to volunteers and never fires before the budget is gone.

`contributor_first` inverts the order for one lane. While at least one
contributor relay is **acting as that role and connected, and taking work**,
the governor **withholds the resident agent's kicks**, at the same gates where it withholds them for an exhausted budget
(cadence kicks, continuous re-kicks, CEL event kicks and crash-recovery resume
kicks). The contributor is the lane's primary worker and spends their own
inference; the resident agent is the fallback. Once no relay has covered the
role for `contributor_first_grace`, the resident agent resumes on its normal
cadence. The grace exists because a relay reconnect is routine (the hub keeps
a dropped relay's lease for fifteen minutes for the same reason); without it
the resident agent would flap on and off with every socket drop.

A relay counts as covering the role only when all of these hold:

- it is acting as the role: its effective role, after any owner "Acting as"
  assignment, is that role;
- its heartbeat is fresh;
- it is signed in as a contributor with a GitHub login;
- contributions are not suspended (`hub.contribute_suspended`);
- it is not in standby mode (`just contribute-standby`). A standby relay never
  asks for ordinary work; it only takes what you dispatch to it by hand;
- it has not reported a quota hold. A relay whose quota guard is holding stops
  asking for work but stays connected. A relay new enough to know about this
  tells the hub (`quota_hold_v1`, see
  [the contributor relay guide](contributor-relay.md#a-held-relay-tells-the-hub-quota_hold_v1));
  an older relay is still counted while held;
- it is not busy on another hive. A relay subscribed to several hives works
  one task at a time; while that task belongs to another hive it stays
  connected here but asks this hive for nothing. A relay new enough to know
  about this tells every other hive it is subscribed to (`busy_elsewhere_v1`, see
  [the contributor relay guide](contributor-relay.md#a-relay-busy-on-another-hive-tells-the-hub-busy_elsewhere_v1))
  and clears it when that task ends; its next request for work here clears it
  too. A relay that this hive has also handed a task or a fix-pr task still
  counts, and an older relay is still counted while busy elsewhere;
- it is not in a failure-streak pause;
- it has not used up its hourly or daily task allowance
  (`hub.tier_limits.<tier>.max_per_hour` / `max_per_day` for the
  contributor's trust tier). The hub refuses such a relay work
  (`hourly_limit` / `daily_limit`) until the window rolls, so it covers
  nothing in the meantime. Coverage and task assignment use the same check,
  so they always agree on which limits apply and how they are counted. A
  ClankeR-run agent is sized by its grant (`max_runners`), not by
  `hub.tier_limits`, so it is never dropped for this reason
  ([#26130](https://github.com/hivecommons/hive/issues/26130));
- its access is not revoked and its trust tier is not in
  `hub.disabled_tiers`. The hub refuses such a relay work (`tier_disabled`),
  using the same check as coverage, and covers again as soon as you re-enable
  the tier;
- it is not idle on an empty queue: a relay holding no task whose every
  request for work has been answered `no_matching_work` (or `repo_unmintable`,
  the same answer when the hub had to skip a repository it cannot get a token
  for, or `agent_role_no_work_lane`, the answer for any role the selector will
  never hand work over `ready`: a producer role with no work lane, answered
  "nothing due" before the selection lock, and every other role the selector
  refuses a lane, for example `ci-maintainer`, whose work is pull requests
  served by `GET /api/contribute/role-work` rather than issues) for two
  minutes is
  connected but working nothing, so it stops covering. An idle relay asks
  again about every 30 seconds, so one empty answer between two tasks never
  drops it. A task or a fix-pr task handed to the relay ends the idle stretch
  at once. An `app_not_installed` answer (the GitHub App is missing on the
  hub) does not count as idle: it is a hub configuration state an operator
  has to fix, not an empty queue, so the relay keeps covering until the App
  is installed. An `agent_role_no_work_lane` relay never gets that ending —
  the selector will not answer its `ready` with work for as long as it stays
  connected — which is exactly why it stops covering after the window instead
  of keeping a `contributor_first` lane's resident agent withheld forever
  ([#26207](https://github.com/hivecommons/hive/issues/26207)). Before
  [#26207](https://github.com/hivecommons/hive/issues/26207) only
  `no_matching_work`-shaped answers ended coverage, so such a relay counted
  as covering its role indefinitely.

A relay that is busy on a task still counts, including one holding its
tier's `max_concurrent` tasks.

```yaml
agents:
  quality:
    contributor_first: true          # default false
    contributor_first_grace: 10m     # default 10m; how long to wait for a relay to return
```

| Field | Meaning |
|---|---|
| `contributor_first` | Make a connected contributor relay acting as this role the lane's primary worker, and withhold the resident agent's kicks while one is connected. Default off; an absent key changes nothing. **The role must be one contributors may act as** — in `hub.contribute_delegatable_roles`, or one of the default `scanner`, `quality`, `outreach` — or the load fails: a contributor-first lane nobody may claim would sit inert while you believe contributors are taking the load. That check covers only the owner's "Acting as" assignments: since [#26319](https://github.com/hivecommons/hive/issues/26319) a relay that asks for the role itself with `HIVE_AGENT_ROLE` is refused at connect unless the role is also in `hub.clanker_agent_roles` and its login holds a `hub.clanker_agent_grants` entry for it ([Run a hive agent role in your ClankeR](clanker-hive-agent-roles.md)), so grant the role to each login that should cover the lane, or assign it from the contributor card. `supervisor` is never delegatable and is rejected. |
| `contributor_first_grace` | How long kicks stay withheld after the last covering relay disappears. Default **10m**; negative fails the load. |

Both keys are also on the agent's **General** tab in Settings (**Contributor-first** and **Contributor-first grace**), so a hive owner can switch a lane without editing `hive.yaml`; the save refuses exactly what the load refuses, with the same message, and takes effect on the next governor evaluation without a restart.

What you see: the Governor section gains a **contributor-first** tile naming
each covered lane and who covers it ("quality covered by alice, resident kicks
withheld"), and during the grace it says when the resident agent resumes.
`/api/status` carries the same facts under `governor.covered_lanes`. A
withheld agent is simply idle; it is not paused, not disabled, and nothing
about its cadence or mode changes.

What does **not** change:

- **Budget and standby.** A covered lane is never reported as paused for
  budget: `suppressed_lanes` and `lane_pause_reasons` stay budget-only, so
  standby dispatch keeps its meaning. If the budget *is* exhausted, the lane
  reads as paused for budget exactly as before, and the contributor relay
  keeps working because the contributor path has never been budget-gated.
- **Who may act as the role.** Owner "Acting as" assignments are decided by the
  contributor path as before; a relay asking for the role itself needs a
  `hub.clanker_agent_grants` entry (`hub.contribute_delegatable_roles` is not
  consulted). `contributor_first` only reads the result. A relay that is busy on a task still counts as covering — it is
  draining the lane, which is the point.
- **What a relay may take.** Contributors run on their own GitHub identity and
  scoped token, so work the role does *outside* contributor task assignment
  (for example pushes to adopted branches, or merges) is not done for the
  resident agent while it is withheld. Set `contributor_first` on lanes whose
  work is issue-shaped and delegatable, which is what the delegatable-role
  gate already expresses.

## Write-back containment (`writeback`)

ACMM levels and label policy decide what *agents* may do. The `writeback`
block decides what the *platform* may say on GitHub without being asked:
sentinel alerts, hold-gate notices, stage labels, supersession and
duplicate notices, reporter-trust holds, and so on. Each kind has a minimum
level and, on PRs hive did not open, needs the review opt-in label
(`review.require_labels`, fallback `hive-review`):

```yaml
writeback:
  unsolicited:
    min_level: 5
    require_labels: true
    backfill: false
  per_repo:
    torch-spyre/torch-spyre: { mode: issues-only }
  kinds:
    sentinel: { min_level: 5, require_label: true, unlabeled_min_level: 6 }
```

Agent kicks on items already labelled for hive, hive's own PRs and issues,
and `/hive` command replies are never gated. The default matrix per level
is in [acmm-policy-matrix.md](acmm-policy-matrix.md#what-hive-will-say-on-github-at-each-level).
## When to add what

| Add… | …when |
|---|---|
| nothing (name + method + model) | you're starting. Defaults are production defaults. |
| `display_name`, `emoji`, `color` | the dashboard roster grows past a handful and you want it scannable |
| a model pin 📌 | you need reproducible behavior and the governor keeps optimizing your model away |
| `cli_pinned: true` | a CLI update broke an agent once and you never want that surprise again |
| `on_demand: true` | the agent should run only when something (usually you) explicitly fires it |
| cadence overrides | the pack's rhythm doesn't match your project — a hot repo may want `scanner: 15m`, a quiet one `4h` |
| `pause` in a mode | an agent is noisy exactly when the queue is deep (e.g. pause `architect` during surge) |
| `stale_timeout` | you changed cadences — keep it above the longest interval |
| `clear_on_kick: false` | the agent genuinely benefits from remembering previous kicks (rare; context bloat is real) |
| `channels` | Make the default timer trigger explicit; `kick` is the only supported type. For event-based work use [CEL triggers](cel-triggers.md) or [work sources](work-sources.md), not `webhook`, `schedule`, or `bead` channel types. |
| `tools` rules | one agent needs a sharper permission edge than its `mode` tier provides |
| a higher ACMM level | your review capacity, CI trust, and appetite for autonomy have all grown — raise the level and let the pack reconcile the roster |
| an inference method | you have GPUs (or a LiteLLM gateway) and want agents off subscription seats |
| a `standby` block | you expect this lane to pause for budget and you want the floor and the approved list written down before it does — the block is parsed, validated and read (manual and automatic dispatch, automatic opt-in per lane, plus the paused lane's qualified-count tile) |

## Stage receipt agent report

Agents that hand work from one stage to another can emit a `kind: stage_receipt` report at `AgentReportPath(agentName)` under `AgentReportDir`. The receipt is the validated handoff document; it uses the existing `outputschema` contract rather than a new store, CRD, or directory.

A stage receipt includes the normal report envelope (`lane`, `kind`, `findings`, `prs_opened`, `beads_filed`, and `summary`) plus a `stage_receipt` object. Version `stage-receipt/v1` requires `work_key`, `assignment_id`, `generation`, `stage`, `contract_revision`, `execution_key`, `engine.name`, `engine.version`, `input_revision`, `output_digest`, `result_class`, `started_at`, `ended_at`, `provenance`, and `artifacts`; `remote_run_id` and `remote_incarnation` are optional. `started_at` and `ended_at` are RFC3339 timestamps, and `ended_at` must not be before `started_at`.

`result_class` is one of `completed`, `no_change`, `blocked`, `failed`, or `unknown`. `completed` requires at least one artifact. `no_change` and `blocked` are separate classes, not successful completion aliases, so a `no_change` receipt with no artifacts is valid. When artifacts are inline, `output_digest` must match the stable digest of that artifact set.

## What to read next

- **[Supervisor agent](supervisor.md)** — what the supervisor does, how it differs from the governor, when to enable it, `bead_role` semantics, and policy modes.
- **[Documentation map](documentation-map.md)** — setup and the full topic-guide surface.
- **[Architecture](architecture.md)** — process model, deterministic pipeline, governor loop, guardrails, and hub/spoke design.
- **[Portable AgentDefinition format](../AGENT-DEFINITION.md)** — standalone YAML schema for agent imports, exports, and overlays.
- **[AGENTS.md repo instructions](agents-md.md)** — the per-repo instruction file format Hive's parser understands. Injected into kicks once `project.checkouts_dir` gives Hive a checkout to read it from — see the page.
- **[Dashboard route and health checks](health-checks.md)** — listener probes and alert behavior for stuck sessions and restart loops.
- **[Troubleshooting](troubleshooting.md)** — stuck sessions, login expiry, restart loops, and notification checks.
- **[ACMM policy matrix](acmm-policy-matrix.md)** — the full per-level, per-agent policy table.
- **[Config layering](config-layering.md)** — precedence for seed, dashboard overlay, agent overlays, and runtime snapshots.
- **[Cross-cluster migration](cross-cluster-migration.md)** — the manual procedure for moving a hive (and its PVC state) between clusters.
- **[Dashboard OpenAPI spec](../../dashboard/openapi.json)** — REST endpoints used by the dashboard and integrations.
- **[SQLite state backend example](../../examples/sqlite-state.md)** — single-machine alternative to beads for state queries.
- **[ACMM policy fragments](../../examples/acmm/README.md)** — per-level ACMM policy reference fragments.
