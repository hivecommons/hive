# Spektacular (Spek) stage runner

The Spektacular (Spek) stage runner is the Hive side of long-running runs
(hivecommons/hive#8303, part of the #8290 umbrella). A run moves through the
`spec`, `plan`, and `implement` stages on one task lease. Spek owns the
state of each artifact; Hive owns the workflow: it asks Spek whether the
current artifact is finished and advances the lease when it is.

The runner is OFF by default. With `runs.spektacular.enabled` unset or `false`
Hive never starts a Spek process and every existing lease behaviour is
unchanged.

Retained Spek runs are listed in [Runs](runs.md) (`GET /api/runs` and
`GET /api/runs/{key}`). The old campaign projection (`/api/campaigns`), campaign
Jam and campaign recheck were retired together with inception campaigns in
favour of [Inception (spek) sessions](dashboard-sections/workflow-and-agents.md#inception-spek).
On the first start after the upgrade Hive writes a one-time, read-only export of
any campaign archives and Jam data it finds; see
[Inception: retired campaigns export](inception.md#retired-campaigns-export).

## Hub executor lifecycle

The hub cancels a running stage on the next executor tick after its lease is
removed or its stage/generation changes. Its worktree remains protected until
the worker and status poller exit. Shutdown stops new launches, cancels owned
process groups, and waits up to 20 seconds for workers. Replacing an executor
also stops the old instance.

On Unix, each run has a stable `.executor.lock` beside its `work/` directory.
The executor holds an exclusive file lock through preparation, execution, and
capture; the agent inherits the lock descriptor. If the hub dies while the
agent survives, a new hub skips launching or sweeping that worktree until the
old process releases the lock. Do not delete these lock files to force a
restart: terminate the surviving agent first. Once a run has no active lease
and its worktrees are swept, the sweep removes the lock (while holding it) and
the empty run directory, so finished runs do not accumulate on the workspace;
a fence whose lock file was unlinked or replaced after it was opened is
retried on the current file. Hub execution fails closed on Windows, where
inheritable worktree fencing is not implemented.

Admission and the executor reject a run `repo` that is absolute or contains
empty, `.` or `..` segments, so the shared clone path cannot leave the
executor workspace.

CLI output streams to the scrubbed stage log; only the last 64 KiB stays in
memory for diagnostics and transcript capture. The on-disk log is capped at
32 MiB per generation (output past the cap is dropped and a marker line is
appended), and `GET /api/runs/{key}/log` reads at most the last 4 MiB of it
before taking the requested tail. Artifact slugs derived from run keys are
capped at Spektacular's 64-character name limit, keeping the trailing
run number. Sweeps discard held-generation
and activity entries for obsolete generations once their workers have exited.

The agent CLI receives an allowlisted environment: `PATH`, locale/terminal
variables, `HTTP(S)_PROXY`/`ALL_PROXY`/`NO_PROXY`, and the proxy CA paths
`NODE_EXTRA_CA_CERTS`/`GIT_SSL_CAINFO` (not `SSL_CERT_FILE`), plus the
backend's credentials. On Linux, when the hive process holds inheritable or
ambient capabilities (the image entrypoint grants `NET_ADMIN`), the CLI is
launched through `setpriv --inh-caps=-all --ambient-caps=-all --no-new-privs`;
if `setpriv` is missing or the capability sets cannot be read, the stage is
not launched. The executor writes its prompt and stage log as fresh files
(never through a symlink in the reused worktree), and transcript capture only
reads regular `.spektacular` files that resolve inside the worktree, scrubbing
their contents like CLI output. When seeding a fresh stage worktree from a
previous generation's `.spektacular` directory, it ignores symlinked
`.spektacular` roots, opens both source and destination through `os.Root`, and
copies only regular files and directories (skipping symlinks, FIFOs, and
devices). Clone credential files
(`.hive-git-credentials-*` beside the shared clones) older than one hour are
removed on each sweep, covering a hub that died during clone or fetch.

With per-agent UID isolation active (the entrypoint wrote a UID map), the CLI
does not run as the hive uid. The entrypoint allocates a UID for the executor
identity (`hive-<identity>`, e.g. `hive-hive-spek`) when
`runs.spektacular.enabled` is set, and the executor launches the CLI through
`su-exec` as that user with the executor `HOME` and `umask 002`. That user
cannot read the GitHub App key or clone credential files, its `:443` traffic
goes through the proxy redirect and is attributed to the executor identity,
and cancellation kills its process group through `su-exec`. Like regular
agents, the CLI is also pointed at the egress proxy explicitly:
`HTTP(S)_PROXY` is set to the local proxy (replacing any forwarded value),
`HIVE_PROXY_AGENT` names the executor identity, `GIT_TERMINAL_PROMPT=0`, and
`NODE_EXTRA_CA_CERTS`/`GIT_SSL_CAINFO` default to the proxy CA when the hive
process does not export them. Before launch the
executor grants group write on the worktree and `HOME` (never through a
symlink), leaves the worktree's `.git` entry alone and sets the sticky bit on
the worktree root so the CLI cannot swap the gitdir pointer; after exit it
restores group write on whatever the CLI created. If the map has no UID for
the identity (Spektacular enabled after boot; restart hive) or `su-exec` is
missing, the stage is not launched.

The launch command itself carries the same tool denylist the tmux launch path
applies in every agent mode: `copilot --allow-all` is launched with the
`--deny-tool='github-mcp-server(...)'` set and `claude
--dangerously-skip-permissions` with the matching `--disallowed-tools
'mcp__github__...'` plus the host-state denies, so a stage agent that runs
with every permission pre-approved still cannot author issues or pull
requests as the logged-in user through the GitHub MCP.

## Polling and timeouts

The hub polls stages on a separate serial worker every 30 seconds. Slow polls
coalesce instead of delaying contributor lease cleanup or websocket sweeps.
Each poll has a 30-second budget; shutdown cancels the active poll. Agent jobs
launched by the hub executor retain their configured stage execution timeout.

Each CLI call through the stage runner's `BinaryExec` has a 30-second deadline
(or the caller's earlier deadline), plus at most one second to drain inherited
output pipes. Timeout errors retain partial stdout and report the context
error. A poll stops visiting further stages once its context is canceled.

## Work sources

Spek runs can start from any configured Hive work source. GitHub Issues and
GitHub Projects keep the existing `owner/repo#number` behaviour; hub prompts
carry the issue description Hive captured and point agents at the GitHub REST
API rather than `gh`, which the hub executor's environment cannot authenticate. Linear and Jira items use their
source-native IDs (`owner/repo!ENG-123`, `owner/repo!PROJ-42`); Hive captures
the title, description, URL, source kind, external ID, and target repository at
admission and includes that context directly in spec/plan prompts, run detail,
campaign artifacts, and relay assignments. Gitea and GitLab adapters should work
through the same `worksource.Ref`/`WorkItemContext` interfaces when configured.

Every non-GitHub work item must resolve to a target repository (`owner/repo`) so
Hive can clone code and verify PRs. Admission fails instead of starting a broken
run when the target repo is missing. Implement completion still reports the PR
URL in the target repo; sources that implement `worksource.Commenter` (GitHub,
Linear, Jira, and compatible adapters) receive a completion comment on the
source work item.

## Enabling it

```yaml
runs:
  engine: spektacular         # default; selects the registered planning engine
  max_stage_retries: 2        # default; generations one hub-executed stage may spend
  spektacular:
    enabled: true             # default false
    binary: spektacular       # default; resolved through PATH
    poll_interval_s: 30       # default
    interview: human          # default; "auto" lets the headless agent self-answer
```

### Selecting a planning engine

`runs.engine` names the planning engine that observes `spec` and `plan`
documents (ADR-0021, #10293). It is the only engine-selection knob:

- **Unset means `spektacular`.** `EngineOrDefault` lower-cases and trims the
  configured name and falls back to `DefaultRunsEngine`
  (`src/pkg/config/runs_config.go:192`), so every existing `runs.spektacular`
  config keeps working untouched.
- **Each engine reads its own `runs.<engine>` block.** The selector does not
  move settings: the `spektacular` engine is still built from
  `runs.spektacular.binary` (`src/pkg/spektacular/register.go:17`), and the
  selected engine's `enabled` switch still decides whether a stage runner is
  installed at all (`PlanningEngineEnabled`,
  `src/pkg/config/runs_config.go:432`).
- **An unknown name fails config validation.** `ValidateEngine` rejects any
  name no engine registered and lists the registered ones
  (`src/pkg/config/runs_config.go:201`). Hive never falls back to another
  engine: if an unregistered name reaches boot anyway, `wirePlanningEngine`
  installs no stage runner and logs the registered names
  (`src/cmd/hive/spektacularwire.go:63`).
- **The engine name is recorded.** It is published on the dashboard status
  card as `spektacular.engine`, stamped on every stage receipt as
  `Engine.Name` with the engine's `ContractRevision`, and stamped as the
  imported epic's `MetaSource` (`src/pkg/dashboard/stage_leases.go:870`), so
  an epic planned by one engine is never adopted by another.

Two optional engines are registered alongside the default. Each is pinned to
a verified upstream release and shipped in the images at that version (see
[the planning-engine pins](cli-pins.md#the-planning-engine-pins)), and turns
on only when it is both selected and enabled:

| Engine | Select with | Enable with | Contract revision |
| --- | --- | --- | --- |
| Spektacular (default) | `runs.engine: spektacular` or unset | `runs.spektacular.enabled` | `spektacular-status/v2` |
| OpenSpec | `runs.engine: openspec` | `runs.openspec.enabled` | `openspec-status/v1` |
| Spec Kit | `runs.engine: speckit` | `runs.speckit.enabled` | `speckit-status/v1` |

```yaml
runs:
  engine: openspec            # or speckit; unset means spektacular
  openspec:
    enabled: true             # default false
    binary: openspec          # default; resolved through PATH
    poll_interval_s: 30       # default
  speckit:
    enabled: true             # default false
    binary: specify           # default; resolved through PATH
    poll_interval_s: 30       # default
```

In the dashboard the selector is in Settings -> Features -> Long-running runs:
a **Planning engine** select bound to `runs.engine` that lists the engines the
running build registered (Spektacular, the default, plus OpenSpec and Spec Kit
when they are linked). Below it, one compact block per optional engine carries
that engine's enable switch, binary and poll interval, so a hosted operator can
turn OpenSpec or Spec Kit on without editing hive.yaml. The Spektacular fields
stay under the existing stage-runner toggle. Selecting an engine does not turn
it on: the engine's own switch still decides whether its observer is installed.

The admin MCP `feature_settings` tool exposes the same keys, validated against
the engines the running build registered: `runsEngine`, `openspecEnabled`,
`openspecBinary`, `openspecPollIntervalS`, `speckitEnabled`, `speckitBinary`
and `speckitPollIntervalS`.

#### The OpenSpec engine

`src/pkg/openspec` adapts [Fission-AI/OpenSpec](https://github.com/Fission-AI/OpenSpec)
(pinned at `2.3.0`). Every fact arrives through the CLI; Hive never opens an
OpenSpec file. What maps cleanly:

- **Status** is `openspec status --change <id> --json`. The spec-driven
  schema's artifacts (`proposal`, `specs`, `design`, `tasks`, in dependency
  order with statuses `done | skipped | ready | blocked`) map to Hive's two
  stages: the spec stage observes `specs` (the requirements) and the plan
  stage observes `tasks` (the implementation checklist). `done` and
  `skipped` both count as final, because OpenSpec counts a skipped artifact
  as satisfied without creating it; `ready` and `blocked` are draft.
- **Slug resolution** is `openspec list --json`: an exact change-name match
  or the newest change ending in `-<slug>`.
- **Plan export** is `openspec instructions apply --change <id> --json`,
  whose `tasks[]` entries (id, description, checkbox state) become Hive
  tasks. The contract carries no dependency edges, so tasks chain to their
  predecessor: OpenSpec's apply phase executes them in document order, and
  the chain preserves that ordering.
- **Spec read** renders the structured deltas of `openspec show <change>
  --json` into the checkpoint summary's markdown body; the CLI offers no
  raw-file read verb, and the deltas are the spec content it serves.

What does not map: OpenSpec has no stale, superseded or archived document
status, so those lease refusals can never fire for this engine; the
`proposal` and `design` artifacts are OpenSpec-internal planning steps with
no Hive stage analogue; and the Spektacular-specific hub executor is not
installed (its stage prompts drive spektacular CLI verbs), so authoring
stays with the relay/contributor path.

#### The Spec Kit engine

`src/pkg/speckit` adapts [github/spec-kit](https://github.com/github/spec-kit)
(pinned at `1.4.9`, whose `specify` CLI ships as `specify-cli` on PyPI). This
one is an honest partial adapter: the specify CLI scaffolds projects and
reports its own version (`specify version --json`, which is what Probe
runs), but it has no status verb for SDD artifacts, so the engine reads the
project state Spec Kit itself documents and resolves: `.specify/feature.json`
names the active feature directory, feature directories live under `specs/`
as `<number>-<name>` or `<timestamp>-<name>`, and each holds `spec.md`,
`plan.md` and `tasks.md`. What maps:

- **Status** is artifact presence: the spec stage observes `spec.md`, the
  plan stage observes `tasks.md`. An existing file is final; a missing one
  is draft with the authoring command (`/speckit.specify`, `/speckit.tasks`)
  as the current step.
- **Slug resolution** is the active feature's directory name, or the newest
  `specs/` directory matching the slug under either naming scheme.
- **Plan export** parses the documented checkbox task format of `tasks.md`
  (`- [ ] T001 [P] [US1] Description` under `## Phase N:` headings).
  Dependency edges come only from the `(depends on T004)` annotations the
  tasks template defines; the `[P]` parallel marker means no edge, and
  unannotated tasks carry none.
- **Spec read** returns `spec.md` with its frontmatter stripped.

What does not map, precisely: Spec Kit has no document lifecycle at all, so
an artifact exists or it does not and the stale, superseded and archived
refusals can never fire; the checkbox state of `tasks.md` is implementation
progress, not plan completeness, so the plan stage advances when the
checklist exists and Hive's plan approval remains the gate; `plan.md` (the
design document) has no Hive stage analogue; and, like OpenSpec, the hub
executor is not installed, so authoring stays with the relay/contributor
path.

As of v6, the Hive hub/spoke image, hub image, and contributor-agent image
ship a pinned `spektacular` release binary in `/usr/local/bin`, verified against
the release `checksums.txt` during the image build. Operators may still override
`runs.spektacular.binary` to point at another executable. The hub executor uses
this executable for project initialization, status probes, and the commands in
its spec/plan agent prompts. Use an absolute path for an executable outside PATH.
The same images also ship the pinned `openspec` and `specify` binaries for the
two optional engines, so `runs.openspec.binary` and `runs.speckit.binary`
resolve on PATH with no config.
At boot, when
`runs.spektacular.enabled` is true, Hive probes `<binary> --version`, logs the
found or missing binary, and exposes
`spektacular: {engine, present, version, binary, hub_executor}` in `/api/status`,
where `engine` is the selected planning engine's name
(`src/pkg/dashboard/server.go:546`).

Hosted hives with no config file can set this from **Settings → Extensions →
Spektacular**. That card exposes the toggle, binary path, poll interval, stage
retry budget, checkpoint gates, triage labels/options, and the run-stage work
source flag. When Spektacular is enabled from the dashboard, Hive also sets
`governor.work_source.run_stages=true` because staged leases must be visible to
the work-source loop. The same backward-compatible keys remain accepted by
`PUT /api/config/governor/features` (`spektacularEnabled`,
`spektacularBinary`, plus the newer poll/retry/triage/checkpoint fields). The
runner is installed at boot (`cmd/hive`, `wireSpektacularRunner`) and rewired
when a dashboard save changes `runs` config (`rewireSpektacular`, #9172): the
binary is re-probed, the stage runner and hub executor are rebuilt from the new
settings, and turning Spektacular off removes them. A hub executor that is
running a stage is never swapped out from under it; the change is deferred and
retried on every stage worker tick until the executor is idle. The save
response's `spektacularApply` field reports `live`, `deferred`, or `restart`
(nothing wired to rewire; the change takes effect on the next boot), and the
dashboard warns on the last two. A save the config volume refuses returns 500
rather than reporting success.

Spek-enabled hives also enable the hub-resident executor by default:

```yaml
runs:
  spektacular:
    enabled: true
    hub_executor:
      enabled: true          # default when Spek is enabled
      backend: copilot       # or the hub default agent backend when known
      model: ""              # optional
      reasoning_effort: ""   # optional; the model's own default when empty
      timeout_seconds: 1800
      identity: hive-spek
      max_concurrent: 1
```

The dashboard exposes `spektacularHubExecutor`,
`spektacularHubExecutorBackend`, `spektacularHubExecutorModel`,
`spektacularHubExecutorReasoningEffort`, and
`spektacularHubExecutorTimeoutS`, and
`spektacularHubExecutorMaxConcurrent` through
`PUT /api/config/governor/features`; read them from the `features` key of
`GET /api/config/governor` (there is no `GET` route on the `/features` path).

On hosted hives the same no-file path is used to start work. Operators can:

- click **Start spec run** on an issue or campaign detail, which calls
  `POST /api/runs/spec` and creates the same first `spec` stage lease as the
  `run/spec` label path;
- use chat (`!runs spec owner/repo#123`, `!runs status`, `!runs approve`,
  `!runs reject`, `!runs list`) for the same run lane; or
- set the Experiment Lab campaign output mode to **Spektacular Run**. When a
  pending repo campaign is approved, Hive reads its `owner/repo#number` target,
  calls the same `AdmitRun` lease path, and records the resulting run key back
  onto the campaign/pending proposal so the dashboard detail links to the run.

Package layout: `pkg/spektacular` owns the CLI boundary, the poll loop, and
the receipt; `pkg/dashboard` exposes its lease registry as a primitives-only
surface on `*Server` (`VisitActiveStageLeases`, `AdvanceStageLease`,
`RetryStageLease`, `RefuseStageLease`, `EscalateStageLease`, `ImportRunPlan`)
and drives whatever `StageRunner` was installed with `SetStageRunner` from the
contribute hub's stage worker. The dashboard never imports `pkg/spektacular`
(its internal-import ratchet); `pkg/spektacular.NewHubRunner` takes the
server through the `LeaseRegistry` interface.

## Design mode

On v6, design mode is admitted through the same run machinery as `!runs spec`.
`hive-design`, the dashboard 📐 button, and `!runs design <owner/repo#n>` create
or find the work item's Spektacular `spec` lease and link it to the Hive epic
bead. GitHub issues use `owner/repo#N`. The dashboard 📐 button and
`!runs design` (which posts to `/api/runs/spec`) accept only that
`owner/repo#N` target and reject anything else. Jira and Linear items use the
source-neutral `<repo>!<external-id>` key, but only the label loop carries that
external id through, so non-GitHub design runs start from the label loop alone. The Spec checkpoint is the design-approval gate: when
`runs.checkpoints.spec` is enabled (the fail-closed default, including an absent
key), a final Spec parks the lease at `stage=spec`, surfaces
`waiting_on=human` / `waiting_reason=checkpoint_enabled` in `/api/runs`, and
requires an owner to approve or reject the `/api/runs/{key}/checkpoint` payload
before Plan can start. Until the Spec receipt exists the run is still drafting
and the checkpoint cannot be decided. Rejecting re-mints the Spec generation
and marks the design `requested` again, and forgets the rejected artifact
digest so the redrafted spec is posted to the work item even when its text is
unchanged, so a revised spec is drafted. Approving moves the reviewed spec generation to Plan
first, then marks the design approved and applies the approved label/status on
the work item. A failed label or status write does not undo or fail the
approval: it is logged, audited as `design_signal_failed`, and recorded on the
run's timeline. The design artifact comment posted when the Spec stage advances
is best-effort in the same way: a forge write that fails does not block the
advance, is retried on the next one, and is logged, audited as
`design_artifact_failed`, and recorded on the run's timeline. An owner reset
back to `spec` also forgets the artifact digest, so the re-run Spec stage posts
its artifact again even when the text is unchanged. The same checkpoint holds runs admitted without a design epic
(a triage `spec` verdict, `POST /api/runs/spec` outside design mode, nous or
inception): their parked Spec receipt surfaces the same `waiting_on=human`
projection, approval advances the lease to Plan and records a `stage_approval`
timeline event, and rejection re-mints the Spec generation so the stage is
offered again. Disabling the checkpoint records an `auto` approval, marks the
design approved, and advances to Plan without a human. A final Plan import materializes child beads
under the epic using the existing planning decompose path. For Spek runs,
`runs.checkpoints.<stage>` governs the interactive checkpoints first: the absent
key still means hold. The ACMM pack's `plan_auto_approve` applies to
label-planned epics, and applies to run epics only when `runs.checkpoints.plan`
is explicitly `false`; that disabled-checkpoint path records `auto` approval
provenance (including the ACMM level) before Plan advances to Implement.

The design document remains one artifact with two views: the Spek/Jam artifact
and a source-native comment posted back through the work-source adapter. GitHub
uses labels/comments; Jira and Linear use labels or configured workflow states
plus comments. Gitea/GitLab do not currently have `work_source` adapters in
Hive (they are SCM/forge integrations only), so Spektacular design write-back
does not target them until those adapters exist.

## Publish hand-off

Spek can also run the other way round: a finished spec or epic is
**published** as an RFC plus child issues into the hive's work source — GitHub
Issues, Jira or Linear — so Hive picks the children up from its normal queue
whether Spek ran standalone or in-hive
([spektacular#109](https://github.com/hivecommons/spektacular/issues/109),
[spektacular#114](https://github.com/hivecommons/spektacular/issues/114)). No
new input path is involved: the children are enumerated, staged and claimed
exactly like human-filed items. What Spek adds is one hidden marker in every
body it files:

```
<!-- spek:publish name=<name> artifact_id=<id> target=<github|jira|linear> [task=<id>] [rfc=<url>] -->
```

`name` and `artifact_id` identify the spek, `target` the work source. `task`
is the plan task / member spec id and is present on every **child**; the
**RFC** itself carries the marker without it. `rfc` is the RFC's URL. Values
are bare tokens (optionally quoted) separated by whitespace; a marker missing
`name`, `artifact_id` or a known `target` is malformed and is ignored as a
whole, and `rfc` is kept only when it parses as an http(s) URL — nothing in
the marker is echoed into a kick as free text. The parser is
`pkg/spekmarker`.

Hive reads the marker in four places, none of which needs configuration:

| Behaviour | Where | Effect of the marker |
|---|---|---|
| Triage | `runs.triage` (below) | A marker-carrying item is **never** routed into a new `spec` run, whatever `spec_labels` or complexity tier it carries; it takes the direct-fix path as `run/fix` does (signal `marker:spek:publish`). `run/spec` still overrides. |
| Clarity gate | `runs.triage.clarity_gate` | Not scored, the same way `approved-direction` is skipped: the item is already specified. |
| Kick context | kick issue list | A child's line gains `↳ specified by Spek: RFC <url> (spek <name>, artifact <id>, task <id>) — build against the spek's acceptance criteria …` and the instruction that the PR body must say `Fixes #<child>`. |
| Umbrella | `governor.claims.never_claim_labels`, `IsTrackerIssue` | A marker **without** `task=` is the RFC: it is treated like `epic` — refused by every automated claim producer (`never-claim label: spek:publish`), never staged 020/030 from a stray claim, and flagged `[TRACKER]` — even when the repo has no `epic` label. |

Everything else in the handshake is unchanged and documented where it lives:
enumeration and the hard-suppress labels ([labels-and-control-signals.md](labels-and-control-signals.md)),
reporter trust (`issue_filter.reporter_trust`: publish as a trusted identity
or expect the `triage/accepted` step), the prior-art gate (expected to fire on
the RFC title, not the children), native sub-issue / blocked-by relations
([hive-open-issue.md](hive-open-issue.md)) and the Jira / Linear source
filters ([work-sources.md](work-sources.md)). The in-hive stage runner is not
involved in a publish; a published issue is ordinary work.

## Triage

The runs triage pass is separate from the Spek runner and is also OFF by
default. When `runs.triage.enabled: true`, the scheduler classifies each
incoming actionable GitHub issue before a direct-fix kick:

- `run/spec` always admits a `spec` run.
- `run/fix` always leaves the issue on the normal direct-fix path.
- An issue whose body carries the Spek publish marker (`<!-- spek:publish … -->`,
  see [Publish hand-off](#publish-hand-off)) likewise stays on the direct-fix
  path: it is already specified.
- Complex issues, or issues carrying `spec_labels` (default `kind/feature`,
  `Epic`, `architecture discussion`), admit a `spec` run by creating the first
  stage lease. The lease is keyed as the run-stage work source expects: the
  repository plus the run key and `:spec` suffix (see
  [work-sources.md](work-sources.md)).
- Simple issues, medium issues, or issues carrying `fix_labels` (default
  `kind/bug`, `good first issue`) stay on the existing direct-fix path.
- Short bodies (`min_body_chars`, default 80), unchosen option lists, and
  unsubstituted template placeholders get one marker comment (`hive-triage`)
  asking the reporter for the missing details and are skipped for that cycle.

The decision is stored on the stage lease as `triage_verdict` and
`triage_rationale`, surfaced by `GET /api/runs` and run detail, and copied into
the first stage receipt timeline event. Owner reset with reason `triage_fix`
retires a run in the `spec` stage so the issue can return to the direct-fix path.
The retirement is persisted in the lease ledger; automatic design-label admission
also respects it instead of minting a fresh run on the next governor cycle.
An explicit `run/spec` override may re-admit a triaged direct-fix issue.

```yaml
runs:
  triage:
    enabled: false             # default
    spec_labels: [kind/feature, Epic, architecture discussion]
    fix_labels: [kind/bug, good first issue]
    min_body_chars: 80
    clarify_comment: true
```

### Clarity gate

`runs.triage.clarity_gate` ([#13577](https://github.com/hivecommons/hive/issues/13577))
pushes back on vague issues before an agent claims them. It is OFF by default
and independent of `runs.triage.enabled`. When on, the scheduler scores every
human-filed, unclaimed GitHub issue in the kick list, without a model call:

| Signal | Points | Found when the body has |
|---|---|---|
| Goal | 25 | a goal/problem/summary heading, or a goal sentence (`should`, `expected`, `so that`, `fails`, …) |
| Acceptance criteria | 35 | an `Acceptance criteria` / `Definition of done` / `Expected behavior` heading or line, or a `- [ ]` checklist |
| Scope | 20 | a code span, a path or file name, or a scope word (`component`, `command`, `page`, `out of scope`, …) |
| Detail | 20 | 300+ characters (10 at `min_body_chars` or more) |
| Open choice | −30 | an unchosen `high/medium/low` list, an unfilled `<placeholder>`, `TBD`, `???`, `not sure if`, `or maybe` |

An issue scoring under `threshold` (default 60, Settings → Features →
Incoming issue triage → **Clarity threshold**) is withheld from the kick. Hive
posts one comment carrying `<!-- hive:clarity-gate -->` with one short question
per missing signal and adds the `needs-spec` hard-suppress label (the first
label of `project.issue_filter.hard_suppress_labels.needs_spec`). The issue then
derives `stage/045-needs-decision` ("parked on a person: needs-spec"), leaves
enumeration and is refused by the claim gate. The marker is never posted twice.
If the comment posts but the label write fails, the issue stays withheld and the
label is retried on the next kick; a restart in between does not lose the
retry, because the gate reads the issue's label history and tells a park that
never landed from one a person removed.

The issue resumes on its own once somebody answers
([#13588](https://github.com/hivecommons/hive/issues/13588)). While the gate is
on, a resume sweep (every 5 minutes, at most 10 issues per pass) looks at open
issues carrying `needs-spec` and lifts it when all of these hold:

- the issue has a `<!-- hive:clarity-gate -->` comment written by one of the
  hive's own accounts (a pasted marker does not count);
- the newest `needs-spec` label event is by the hive, so a `needs-spec` a
  person added, with or without an older gate comment, is never lifted;
- after both, the issue author, or a person other than the hive with write,
  maintain or admin permission on the repo (checked live), commented.

The sweep removes `needs-spec` and records the un-park on the stage engine, so
the issue re-derives `stage/010-actionable` and re-enters the queue. Removing
`needs-spec` by hand resumes it too. Either way the gate sees the marker and
does not ask again, however the issue scores. Issues filed by Hive or an agent,
issues already claimed, issues carrying `approved-direction` and Spek-published
issues (body marker `<!-- spek:publish … -->`) are not scored.

```yaml
runs:
  triage:
    clarity_gate:
      enabled: false           # default
      threshold: 60            # 0-100; 0 uses the default
```

### Prior-art gate

`runs.triage.prior_art` ([#13575](https://github.com/hivecommons/hive/issues/13575))
answers "does this already exist?" before any agent claims a feature request.
It is ON by default and independent of `runs.triage.enabled`. For every
unclaimed GitHub issue of a gated kind (`kinds`, default `feature`, `rfc`,
`epic`, `enhancement` — matched as a bare or `kind/`-prefixed label, or as a
leading `[RFC]` / `RFC:` / `Epic:` title tag; anything labelled `bug` is never
gated) the scheduler derives the issue's key terms (backticked identifiers,
config keys and `--flags` weigh 4, title words 3, the most frequent body
words 1) and asks, without a model call:

| Source | What it searches | Hit kind |
|---|---|---|
| knowledge | the hive's knowledge layers (`SearchAll`, deprecated/superseded facts dropped) | `knowledge` |
| settings | the dashboard Settings search index, as the `rfc_existing_check` does | `setting` |
| merged_prs | merged PRs in the repo from the last 12 months | `merged PR` |
| closed_issues | closed issues in the repo (declined `not_planned` ones skipped unless `duplicate`) | `closed issue` |
| docs | `README*`, `CHANGELOG*`, `docs/` in every `project.repos` checkout under `checkouts_dir`, by identifier and top terms (local `pkg/codeindex` snapshot) | `doc` |
| code | source files in every registered checkout, by identifier only (local `pkg/codeindex` snapshot) | `code` / `setting` |
| search | past review verdicts, reviewer findings, sentinel hits and beads in the portfolio search index (`pkg/search`, [#14639](https://github.com/hivecommons/hive/issues/14639)), by identifier and top terms; only when `search.enabled` is set | `review` |

Each candidate's confidence is the share of the issue's weighted terms it
contains; a candidate needs two shared terms including a title term or an
identifier to count at all. Every source is optional and soft (a failed
search drops its candidates only), a missing, dirty or partly indexed
checkout is called out as "checkout missing/partial for <repo>" instead of
being read as no prior art — in the gate comment when one is posted, and as a
`prior-art-gate-coverage-gap` audit entry otherwise; reports with a
still-building index are not cached, the whole search is bounded (20s, one
query per source) and the report is cached per issue content hash, so an
unchanged issue costs nothing on later cycles.

When the best finding reaches `threshold` (default **70**: deliberately
high because a park costs a person a round trip — 70 means the finding
covers about three quarters of the issue's weighted vocabulary including a
title term) what happens depends on who filed the issue:

| Author | Detected by | What the gate does |
|---|---|---|
| a person | `author/human`, or the enumerator's human verdict | one `<!-- hive:prior-art-gate -->` comment quoting up to `max_findings` (default 5) findings with links and a one-line quote, the `stage/017-possible-existing` park label, and a `discoverability: <feature> was asked for though it exists` advisory bead so the docs can be improved. Never auto-closed. |
| the hive's own agent | `author/hive`, the App login, or an `agent/*` / `origin/*` label | **never parked** — a `<!-- hive:prior-art-findings -->` note is attached once and the issue carries on; the claiming agent must open its claim comment with a *Gap vs existing* paragraph. At filing time the `hive-open-issue` relay enforces it for feature kinds: a high-confidence match is refused naming the existing item and recorded as a knowledge bead; a medium one is refused unless the body has a *Gap vs existing* section, and is then filed with the findings note attached. |
| a clanker (another hive, a contributor CLI, an external bot) | `author/clanker`, or a `[bot]` / non-human, non-hive login | parked like a person, with notice that silence closes it: after `bot_close_ttl` (default 72h) with no reply the resume sweep closes it `not_planned` with the `already-exists` label. Reopenable. |

While an issue carries `stage/017-possible-existing` no agent claims it
(it is a hard suppress, like 045). The resume sweep (every un-park cadence)
answers the author's or a maintainer's reply:

- `/hive decision proceed — <what is missing>` lifts the label, appends a
  **Scope vs existing** section with the delta to the issue body as
  acceptance criteria, and records the un-park so the issue re-derives
  `stage/010-actionable`;
- `/hive decision exists` adds `already-exists`, closes the issue
  `not_planned` and replies with a pointer at the findings;
- a plain reply lifts the label too (the claiming agent is told to state the
  gap first).

The gate's marker keeps it from asking twice; a `stage/017` a person added by
hand is never lifted by the sweep. At most `max_parks_per_cycle` (default 5)
issues are parked per enumeration cycle, so turning the gate on against a
backlog never floods a repo.

```yaml
runs:
  triage:
    prior_art:
      enabled: true            # default
      threshold: 70            # 0-100; 0 uses the default
      max_findings: 5
      kinds: [feature, rfc, epic, enhancement]
      max_parks_per_cycle: 5
      bot_close_ttl: 72h       # clanker parks only; negative disables auto-close
```

## What the runner does

Every 30 seconds (the contribute hub's stage worker) the runner looks at every
lease that carries a stage. For each `spec` or `plan` stage whose poll interval
has elapsed it first resolves the lease's repository working directory: the
hub executor's single run worktree at `$HIVE_WORKSPACE_DIR/runs/<runKey>/work`
when present, the relay-style per-stage worktree at
`$HIVE_WORKSPACE_DIR/runs/<runKey>/<stage>-<generation>` when present, otherwise
the contributor's shared checkout at `$HIVE_WORKSPACE_DIR/<owner>/<repo>`. The
CLI is executed with that directory as `cmd.Dir`, so Spektacular finds the
`.spektacular/` project belonging to the artifact instead of the hub process
cwd. If neither checkout exists, Hive records a `missing_workdir` refusal and
parks the lease for operator action rather than polling in an unrelated cwd.

The first `spec` lease that admission creates (`run/spec` label, triage,
`POST /api/runs/spec`, `!runs spec`) is owned by `hive-triage` and has no
checkout yet by construction. While the hub executor is enabled (the default
whenever Spektacular is enabled and `hub_executor.enabled` is unset), spec and
plan stages are deliberately hidden from relay worksource offers
(`PendingRunStages`), so a relay cannot claim them first. When
`runs.spektacular.hub_executor.enabled` is true, the hub claims the unclaimed
admission lease as `hive-spek`, clones the repository under
`/data/agents/hive-spek/<owner>/<repo>`, creates one detached worktree per run
under `/data/agents/hive-spek/runs/<run>/work`, initializes a `.spektacular/`
project if needed (`spektacular init <agent> --name <name>`, where the name is
the repo basename lowercased with every character outside `a-z0-9_-` replaced
by `-` and leading `-`/`_` dropped, so `hive.github.io` becomes
`hive-github-io`), runs `spektacular migrate` on a project that already exists
(committed to the repo or copied from an earlier generation, possibly by a
different Spektacular version, which otherwise fails every verb with
`upgrade_required`; a failed migrate is logged and preparation continues), and runs the configured agent CLI headlessly with
instructions to author the spec or plan only.

By default (`runs.spektacular.interview: human`), Spektacular interview,
clarification, question, confirmation, or stakeholder-gathering steps are
human-in-the-loop instead of headless. The hub prompt tells the agent not to
invent stakeholder answers. When it reaches such a step without matching human
answers, it writes `.hive/spek-interview-request.json`:

```json
{
  "schema_version": "hive-spek-interview/v1",
  "stage": "spec",
  "artifact": "repo-1234",
  "step": "interview",
  "questions": [
    {"id": "scope", "text": "What scope should this spec cover?", "context": "Needed before drafting."}
  ]
}
```

Hive then keeps the same stage generation leased but marks the run
`waiting_on=human`, `waiting_reason=interview_questions`. `GET
/api/runs/{key}/interview` returns pending questions plus answered history, and
owner-only `POST /api/runs/{key}/interview` accepts
`{"request_id":"<from GET>","answers":[{"id":"scope","answer":"..."}]}`.
The request ID is optional for older clients; supplying it rejects stale forms
with HTTP 409. Identical retries for the current round return HTTP 200 without
rewriting attribution or waking the executor again. The dashboard Runs and Campaigns
cards show "Spek has N questions for you" with an in-app form; after submit Hive
writes `.hive/spek-interview-answers.json`, wakes the executor, and the
relaunched agent receives the answer JSON in its prompt. Answers pass through
`ioscan.EnforceInput` under the configured input policy before storage, with
secret-safe block auditing and fail-closed rejection where configured. Answers
are bound to the request content and modification time, so reused question IDs
cannot inherit previous answers. Legacy unstamped answers require resubmission.
After the CLI returns, Hive removes the consumed request and answers, preserving
any new round written during that launch. Operators who
prefer the old fully headless behavior can set `runs.spektacular.interview:
auto`.

The CLI transcript is captured in
`.hive/spek-stage-<stage>-<generation>.log` inside that worktree. Before the
worktree can be swept, Hive also snapshots the final Spektacular artifact into
the run receipt directory as `<stage>-gen<N>.transcript.json` (schema
`spek-stage-transcript/v1`) plus `<stage>-gen<N>.<stage>.md` for the primary
markdown document. The transcript sidecar stores the prompt, bounded agent
stdout/stderr, observed status/step transitions, extracted interview Q&A, and
artifact files so `/api/runs/{key}/detail` can render prose instead of raw
receipt JSON. Session captures are marked `capture: "session"`; a later
already-final probe for the same stage/generation only appends the final status
snapshot and never overwrites the real session output. If Hive first sees a
document after it is already final, the sidecar is marked
`capture: "already_final"` so the UI can explain that no agent session was
captured for that pass. The poll runner then observes that same worktree on the
next tick and advances the lease when Spek reports `document_status: final`.
Reusing the run worktree preserves `.spektacular/` artifacts across retry
generations. If the hub executor is disabled, an unclaimed run stays parked
until a relay declares the `run-stage` capability.

Hub executor activity is visible in the normal run timeline/progress surfaces:
Hive records `progress` events when the worktree is prepared, the CLI launches
and exits, an artifact id is resolved, Spek status/current-step changes are
observed, a retry generation is minted, or a blocked reason is recorded. The
Campaigns card and Runs page summarize the latest event instead of showing "no
activity", and `/api/runs` includes `artifact_id`, `document_status`, and
`current_step` for the current Spek document. Operators can fetch the captured
CLI output through `GET /api/runs/{key}/log?stage=<stage>&gen=<generation>&tail=200`;
the endpoint is read-authenticated, serves only
`.hive/spek-stage-<stage>-<generation>.log` under the run worktree, and returns
the requested tail as plain text.

It then runs

```
spektacular status <name> --format json
```

(the per-kind `spektacular <spec|plan> status <name>` the runner used before
was removed upstream in 0.25.0; see [the spektacular pin](cli-pins.md#the-spektacular-pin))
where `<name>` is a Spektacular-safe artifact slug. For GitHub issue runs
(`owner/repo#N`) Hive binds the run to
`spektacular.RunArtifactName(runKey)`, for example
`kubestellar/console#23735` becomes `kubestellar-console-23735` (lowercase
ASCII, `[a-z0-9-]`, collapsed dashes). Legacy file-address keys still use the
bare-name rule (`000057_git-commit`, never `000057_git-commit.md` or
`000057_git-commit/plan.md`) via `spektacular.ArtifactKey`. `status` prints
a readable tree by default, so the runner always passes `--format json`. The
report lists the spec (or, for a spec in an epic, every member spec), each
with its `plan` (null until one is written) and the workflow in progress; the
runner reads the entry whose `name` is the artifact: the spec's
`document_status` / `current_step` for the spec stage, its plan's for the plan
stage (a spec with no plan yet is `artifact_not_found`). Then:

Spektacular may persist artifacts with timestamped ids such as
`20260925163042-kubestellar-console-23725` even though Hive admitted the run as
`kubestellar-console-23725`. When a direct status call reports
`artifact_not_found`, Hive lists/inspects the Spektacular project and resolves
the newest artifact whose id equals the slug or ends in `-<slug>`; that resolved
id is cached for the stage and used for subsequent status/export calls.

- `document_status: draft` leaves the lease alone. An empty `document_status`
  (an artifact without that frontmatter key) counts as `draft`.
- `document_status: final` writes a stage receipt
  (`/data/runs/receipts/<runKey>/<stage>-gen<gen>.json`, the
  `stage-receipt/v1` shape from `pkg/outputschema`), records a `stage_receipt`
  timeline event carrying the receipt digest and path, and calls the same
  `advanceLeaseStage` path the API uses. That fires the `stage_completed` hook
  and CEL trigger and records the `lease_stage_advanced` audit entry exactly
  as a manual advance would.
- `document_status: stale` means Spek strict mode invalidated the plan
  after the spek changed. Hive refuses the plan-to-implement advance, parks the
  run with `waiting_on=human` and `waiting_reason=stale_plan`, and records a
  `blocked` timeline event. The lease is not retried; recovery is a fresh
  plan/re-approval.
- `document_status: superseded` refuses with reason `replaced_document` and
  `document_status: archived` refuses with reason `archived_document`; both
  park the lease for an explicit reset.
- A `final` plan whose task list cannot be exported or imported (for example
  an unparseable export or no bead store for the import) refuses with reason
  `plan_import_failed` and parks the lease instead of re-exporting every poll;
  it is polled again once its generation changes.
- The bare `name` is the join key Hive stores in receipts and stage
  attributes; the report carries no separate artifact id.
- Progress is decided by `document_status`, `current_step` and
  `completed_steps` only. `completed_steps` and `updated_at` come from the
  report's `workflow` block, and only while that workflow is this kind working
  on this name; the block is `null` when nothing is in progress. `updated_at`
  is never read for a progress or staleness decision, and the report carries
  no per-document creation or close date, so a receipt starts and ends at the
  advance instant. Whether
  a stage generation is spent is decided by the hub executor that ran it
  (below), never by the artifact's timestamps. `TestUpdatedAtNeverDecides` in
  `pkg/spektacular` keeps it that way.
- The retry budget is owned by the hub executor, the one component that knows
  when a generation has been spent (#9143). A generation is spent when its
  agent CLI fails (including a failed post-exit status check) or exits with
  the document still not final — Hive
  logs the exit/output tail at WARN and records
  `hub_executor_cli_exited_nonfinal` or `hub_executor_failed` on the run
  timeline. Each generation is launched exactly once, so
  `max_stage_retries` has one meaning: the number of generations (agent
  launches) one stage may spend, the first included. While budget remains the
  executor mints a retry generation through `retryLeaseStage` (a new generation
  of the same stage, `lease_stage_retried` in the audit log, a
  `retry_generation_minted` progress event) and launches it on the next tick.
  The generation that spends the last of the budget raises an escalation with
  `decision` severity instead: `lease_stage_escalated` in the audit log and a
  `blocked` timeline event with `severity=decision`, `attempts` and `budget`.
  At the default of 2 the stage runs once, is retried once, and the second
  spent generation escalates. No generation past the budget is ever minted.
  The escalated lease is not dropped: it stays in `/api/runs`, kept alive like
  every hub-held stage lease, with `waiting_on=human`,
  `waiting_reason=stage_budget_exhausted` and `waiting_since` set to the
  escalation, so the run-wait escalation sweep (`runs.wait_timeout_seconds`,
  `runs.wait_severity`) routes it to the configured escalation sinks. A
  generation is marked escalated only when at least one sink admits that
  severity: with the default `decision` and only push/chat sinks (floor
  `page`), the sweep waits rather than spending the generation on nothing.
  The executor never relaunches it; an owner can reset the stage with
  `POST /api/runs/{key}/reset {"to":"spec","reason":"resolved escalation"}`
  (use the actual current stage), or abandon the run with
  `POST /api/runs/{key}/abandon {"reason":"no longer needed"}`.
  Same-stage reset is allowed only for an escalated lease and mints a fresh
  generation with a fresh stage budget; non-escalated leases still require a
  strictly earlier target. Abandonment removes the stage leases and persists a
  non-expiring retirement in the same atomic ledger. Automatic run triage and
  design admission do not restart an abandoned run, even with `run/spec`.
  Abandonment is terminal for this run key, including explicit owner starts;
  there is no reset, restart, or reversal operation for an abandoned key.
  It does not close the source issue.
  The generations spent (`stage_retries`) and the escalation
  (`stage_escalated_at`) are persisted on the lease, so a restart neither
  refunds the budget nor relaunches an escalated stage.
- Lease expiry never spends the budget. The cleanup loop keeps hub-held stage
  leases alive so a run waiting on a taker never ages out, and the poll runner
  only advances on final or refuses; it never retries or escalates. An
  interview round waiting for a person does not spend a generation either, nor
  does an agent exit that leaves the plan `stale` (that run is parked as
  `stale_plan`, above). A relay-held stage whose relay vanishes is re-offered
  at the same generation when its lease lapses; that is not a spent
  generation. Hub shutdown cancels a running agent job without recording a
  failure or spending its generation. Nor is a generation the hub cancels
  because its lease was removed or reset, or because the executor is being
  replaced, nor a launch skipped because another process still holds the
  run's `.executor.lock` ([Hub executor lifecycle](#hub-executor-lifecycle));
  Tick tries a fenced generation again once the lock is released.
- Infrastructure failures before the agent launches — a failed claim, token
  mint, `git clone`/`fetch`/`worktree add`, `spektacular init`, or building
  the executor environment — do not spend a generation either (#10077). The
  executor records `last_error` and a `workspace_unavailable` progress event
  and retries the same generation after a backoff that doubles from 1 minute
  up to 30 minutes, so a short GitHub or network outage no longer escalates
  every queued run.
- The post-exit status check runs after the agent's stage timeout with its own
  2-minute bound, so an agent that exits with a final document right at the
  deadline is not failed by its own check (#10110).
- If persisting a spent generation's settlement fails (for example the lease
  ledger is unwritable), the lease rolls back and the executor retries the
  settlement on every tick until it persists or the lease goes away, instead
  of holding the generation in memory until a restart (#10108).
- The hub executor also treats a live lease already owned by its own identity as
  restartable work when no in-flight process is tracked for that lease
  key/generation and the generation is not escalated.
- The `implement` stage has no Spek document. The runner never polls
  it; its completion is the existing hold-gated PR flow.

Ticks are idempotent per lease generation: once a generation has advanced it
is never polled or advanced again, a generation change (a retry, or the
successor stage of an advance) keeps the poll pacing instead of earning an
extra status call, and a second tick at the same instant is a no-op.

A retry names the generation it replaces and is refused if the lease has
already moved past it, so a spent generation is settled at most once. Unlike
an advance, a retry is also accepted on an expired lease and receives a fresh
window under its new generation.

### Plan import

When a `plan` reaches `final` the runner reads its task list from the same
`spektacular status <name> --format json` report: a task-format plan carries
`specs[].plan.tasks`, each `{"id", "title", "milestone", "repo": {"name",
"location"}, "depends_on", "execution": {"type": "agent"|"human", "reason"},
"completed"}` (Spek's `plantask.ExportTask`). The runner admits them through
`planning.DecomposeFromOutput` with `AutoApprove: false`, rendered verbatim
into the planner's task-list shape (`[<id>] title [repo:<repo>] (depends:
<id>) [agent_suitable|human_required]`); no model is asked to redecompose an
already-structured plan. The repo is `name` when it is `owner/repo`,
otherwise an `owner/repo` derived from a GitHub `location`, otherwise `name`.
An execution type other than `agent` or `human` is a contract error, so a
task meant for a person is never defaulted to an agent.

A plan without task structure (no `tasks` in the report, such as a phase
plan) falls back to the plan document, read through Spek's store boundary:

```
spektacular plan file read <name> plan
```

(two arguments; the joined `<name>/plan.md` is refused with
`unexpected_extension` since 0.25.0). Hive parses the document's phase
headings, or else a deliberately small task-list convention:

```markdown
- [T1] Add encoding helpers (repo: hivecommons/hive) [agent_suitable]
- [T2] Wire helpers into the parser (depends: T1)
```

`repo`, `depends`, and the trailing execution marker are optional; a missing
task id is assigned in order (`T1`, `T2`, ...). If the fallback yields no
task list, the final plan stays parked and the runner logs the import error.

The epic is found by its `run_key` metadata (or created with it, bound to the
run key as its external ref). Its plan is a DRAFT: the run-stage work source
lists `implement` only after `ApprovePlan` (`POST /api/plans/{id}/approve`)
sets `plan_status` to `approved`. Importing the same plan again is a no-op,
but a regenerated plan replaces the previously imported children and returns
the epic to draft for review. An owner reset back to `plan` (or earlier)
returns an approved plan to draft, so the re-run plan stage is held at the
checkpoint again. An epic that already carries children from another planner
is not re-imported.

## Continuous convergence (retired)

Campaign recheck (scheduler-owned recheck revisions, outward discovery and the
`POST /api/campaigns/{id}/recheck` endpoint) was retired with inception
campaigns. `runs.spektacular.recheck` is still accepted in `hive.yaml` so an
existing file keeps loading and validating, but it has no effect and Hive logs a
one-line deprecation warning; remove the block. The design history is in
[ADR-0020](adr/0100-spek-continuous-convergence.md).

## Defensive handling of the open questions

The #8227 questions were answered on jumppad-labs/spektacular#45. The runner
encodes the answers and still handles the alternatives it cannot rule out:

- **The bare artifact name is the join key.** The stable key across spek,
  plan and implement is the artifact name itself (`000057_git-commit`),
  shared by convention across the spek file, the plan directory and the
  changelog record, and recorded as the workflow's `data.name`. It is NOT the
  `spec:` / `plan:` frontmatter cross-references: those are almost never
  populated, and the runner never joins on them. Every spelling of an address
  (`<name>.md`, `<name>/plan.md`) reduces to the bare name before it reaches
  the CLI. If the status report lists no spec under the requested name (the
  name resolved to an epic, or a plan whose frontmatter names another spec),
  or the spec's plan carries a different name, the runner treats it as a
  contract violation and does not advance.
- **Invalidation after `final`.** If `document_status` goes from `final` back
  to `draft` under the same name, the runner treats the artifact as a stale
  plan: it refuses to advance, logs, and records `lease_stage_refused` with
  reason `stale_plan`. If the artifact the lease is bound to disappears after
  having been observed (a new document with a new name replaced it), the
  runner refuses with reason `replaced_document` and parks the lease for an
  explicit reset. It never rebinds a lease to a document it was not minted
  for. A parked stage is polled again only after its generation changes.

## What Hive never does

Hive never reads a Spek document body to decide progress. Status facts about an
artifact reach the runner through the CLI boundary (`Runner.Exec`), which is
also the seam tests replace. The only filesystem fallback is timestamped-id
discovery: when `status <slug>` says `artifact_not_found`, Hive may inspect
`.spektacular/specs` or `.spektacular/plans` file names to find an id equal to
the slug or ending in `-<slug>`, then asks the CLI for that resolved id. When
several ids share a slug, the file modification time ranks them (newest wins;
ids reported only by `file list` carry no time and lose to a file with one);
this is selection among name matches, never progress or staleness, which stay
with the status document. A failing `file list` is reported by the resolver
rather than treated as "not found" when the directory walk finds nothing.
`TestNoDirectFileAccess` in `pkg/spektacular` keeps direct body reads out of
the runner.

## Contract and the fake CLI

The contract is spektacular `PinnedVersion` (`pkg/spektacular/runner.go`,
documented once in [cli-pins.md](cli-pins.md#the-spektacular-pin)). Real
output of that release is recorded under
`pkg/spektacular/testdata/status-0.35.0/` (a draft spec with its workflow in
progress, a draft, final and stale plan, a final plan without tasks and its
document, `artifact_not_found`, and the refusals of the removed per-kind
status verb and the joined plan address), and `status_recorded_test.go`
parses each one. The `spektacular-real-cli-smoke` workflow runs
`TestRealSpektacularCLISmoke` against the pinned release binary: init, spec
new, slug resolution, spec read, the refused `spec status`, a final spec, a
written task-format plan and its task list.

History: the runner was first written against the per-kind
`spektacular <spec|plan> status <name>` verb (jumppad-labs/spektacular#45)
and an assumed `plan export <name> --format json`. Spek 0.25.0 replaced the
per-kind verb with the top-level `status` report, dropped `--format` from
`plan export` (the command is gone by 0.35.0) and moved plan documents to a
two-argument address. Hive kept pinning 0.22.0 for runs while Inbox -> RFC
needed `publish` from 0.30.0, and each image installed both versions to the
same path ([#20838](https://github.com/hivecommons/hive/issues/20838)); the
runner now speaks the pinned release's CLI and each image installs it once.

What still holds from #45: a missing artifact exits non-zero and prints the
JSON error envelope `{"error": true, "code", "message", "resource",
"next_action"}` on stdout with code `artifact_not_found` (the `file` verbs use
`not_found`; both are typed as `NotFoundError`, and the parser still accepts a
string-valued `error` defensively); returning a `final` document to `draft`
flips `document_status` on the same document, so `stale_plan` is the normal
invalidation path and `replaced_document` the exception.

`pkg/spektacular/testdata/spektacular-fake/spektacular` is a shell fake of the
same CLI: `--version`, `init`, `<kind> new`, `<kind> file list|read` and
`status <name> --format json`. Scenarios: `draft-final` (draft, draft, final),
`never-final`, `final-then-draft`, `final-no-updated-at` (final with a `null`
workflow block), `stale-plan`, `superseded`, `archived`, `missing`, selected
through `SPEK_FAKE_SCENARIO`; the scripted `document_status` applies to the
spec and its plan. With a `.spektacular/` store in the working directory the
answers are store-backed: ids are timestamped, a bare slug is
`artifact_not_found`, the plan is null until its document exists and carries
tasks only when the document has `Task:` headings. The fake answers
`artifact_not_found` for a name spelled with an extension or a document path,
`unexpected_extension` for such a `file read` address, and
`unknown_subcommand` for the removed `spec status` / `plan status`.

## Writing a planning engine

A planning engine is a Go package that implements `planengine.Engine`
(`src/pkg/planengine/engine.go:18`) and registers a builder for it. The
interface is deliberately small: an engine answers questions about documents
and nothing else.

```go
package myengine

import (
	"context"
	"log/slog"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/planengine"
)

type engine struct{ /* engine-owned settings */ }

func (e *engine) Name() string             { return "myengine" }
func (e *engine) ContractRevision() string { return "myengine-status/v1" }

func (e *engine) Probe(ctx context.Context) (planengine.ProbeResult, error) { /* ... */ }
func (e *engine) Status(ctx context.Context, dir, kind, artifact string) (planengine.ArtifactStatus, error) { /* ... */ }
func (e *engine) ResolveArtifact(ctx context.Context, dir, kind, slug string) (string, error) { /* ... */ }
func (e *engine) ExportPlan(ctx context.Context, dir, artifact string) (planengine.Plan, error) { /* ... */ }
func (e *engine) ReadSpec(ctx context.Context, dir, artifact string) (string, error) { /* ... */ }

// Registering the same name twice panics, so an engine registers itself once,
// from init(), and cmd/hive links the package.
func init() {
	planengine.Register("myengine", func(cfg config.RunsConfig, logger *slog.Logger) (planengine.Engine, error) {
		return &engine{}, nil
	})
}
```

- `kind` is `planengine.KindSpec` or `planengine.KindPlan`, and `dir` is the
  stage's already-resolved `WorkDir`; the engine never resolves one itself.
- A missing artifact must be reported as `*planengine.NotFoundError`
  (`src/pkg/planengine/errors.go:15`) so the observer can re-resolve it rather
  than park the run.
- Implement `ArtifactNamer` (`src/pkg/planengine/engine.go:47`) only if your
  artifacts are not named by the run key, and `VersionedEngine`
  (`src/pkg/planengine/engine.go:54`) to stamp a version other than the engine
  name on receipts.
- Register the builder once, from `init()`, and link the package from
  `cmd/hive`; `Register` panics on a duplicate name because two builders for
  one name would make the selected engine depend on link order
  (`src/pkg/planengine/registry.go:24`). Then operators select it with
  `runs.engine: myengine`.
- Engine-specific settings belong in that engine's own `runs.<engine>` block;
  the `Builder` receives the whole `RunsConfig`
  (`src/pkg/planengine/registry.go:13`).

### Invariants Hive keeps, not the engine

These are the properties the registry exists to preserve (ADR-0021). An engine
cannot opt out of them, and new engines should not try to re-implement them.

1. **Lease ownership.** The engine never sees lease identity, task ID,
   generation, or a registry handle, and it never advances a lease. Only the
   observer calls `Advance` / `Refuse` / `RecordStageProgress`
   (`src/pkg/planengine/observer.go:113`). `Unclaimed` admission leases are
   left to the relay, `RelayHeld` leases are left to the contribute websocket
   (`src/pkg/planengine/observer.go:53`), and a stage with an empty `WorkDir`
   is refused as `missing_workdir` before any engine call
   (`src/pkg/planengine/observer.go:102`).
2. **Receipts.** Hive builds the `StageReceipt` from the engine's
   `ArtifactStatus` and the lease (`src/pkg/planengine/receipt.go:18`). The
   engine cannot supply receipt bytes, the input digest, or the
   `ExecutionKey`; it contributes only its `Name`, its version, and its
   `ContractRevision`. The input hash still excludes `updated_at`, so two
   observations of one final document hash the same.
3. **Plan import.** The engine returns a `Plan`
   (`src/pkg/planengine/types.go:85`); Hive renders it with `RenderTaskList`
   (`src/pkg/planengine/tasklist.go:11`) and imports it through the unchanged
   `ImportRunPlan` (`src/pkg/planengine/adapter.go:54`): the epic is created
   DRAFT with `AutoApprove: false`, the import is idempotent by task-list
   digest, a regenerated plan replaces the previous one and returns the epic
   to draft, and there is no work fan-out until a human approves. Only a
   `final` plan is ever exported, and the epic's `MetaSource` is the engine's
   name, so an epic planned by another engine is left alone.
4. **Retries.** Retries are not part of the engine interface. The retry budget
   `runs.max_stage_retries` stays with the hub executor; an engine error is
   counted and retried on the next poll, not turned into a refusal.

The failure mapping an engine's return values produce — which outcomes are
refusals (`stale_plan`, `replaced_document`, `archived_document`,
`plan_import_failed`, `missing_workdir`) and which are counted errors retried
on the next tick — is the table in
[ADR-0021](adr/0021-planning-engine-boundary.md#failure-mapping). Every row of
it, plus the "engine never sees an unclaimed lease" cases and a second
registered engine appearing in `Receipt.Engine.Name`, `ContractRevision` and
`MetaSource`, is exercised against a fake engine in
`src/pkg/planengine/engine_conformance_test.go:1` — the cheapest way to check a
new engine is to add it there.

Authoring is out of scope: the hub executor and design-mode paths write
documents rather than observe them and remain Spektacular-specific.

## Related

- [work-sources.md](work-sources.md): run stages as work items
  (`run_stages: true`) and the `<repo>!<runKey>:<stage>` key.
- [hooks.md](hooks.md): the `stage_completed` transition.
- [design/run-artifacts.md](design/run-artifacts.md): multi-repo waves.
- [adr/0021-planning-engine-boundary.md](adr/0021-planning-engine-boundary.md):
  the named planning-engine boundary behind `runs.engine`.
- [integrations/spektacular.md](integrations/spektacular.md): the CLI contract
  the baseline `spektacular` engine speaks.
