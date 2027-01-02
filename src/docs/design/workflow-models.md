# Workflow models

**Status: implemented on v5 and v6** — every phase of
[#17620](https://github.com/hivecommons/hive/issues/17620) merged (v6 via top-up
[#17747](https://github.com/hivecommons/hive/pull/17747)), with the follow-ups
[#18354](https://github.com/hivecommons/hive/issues/18354)–[#18357](https://github.com/hivecommons/hive/issues/18357)
closed; a hive's built-in lifecycle is untouched until a repository is bound to a model. Binding
a repository turns its workflow on; `workflow.enabled: false` is the hive-wide emergency stop
([#28680](https://github.com/hivecommons/hive/issues/28680), see
[The switch is an emergency stop](#the-switch-is-an-emergency-stop)).

## What this is

A deterministic reading of how a repository already delivers software — its GitHub Actions
workflows and its Tekton / OpenShift Pipelines resources — expressed as one model
(`workflow.hivecommons.dev/v1alpha1`) that hive can render, diff, store and, later, run as a
hive's lifecycle. No LLM is involved in the ingest: two YAML definitions that mean the same thing
produce the same content hash.

The model has two layers:

- **Process graph** — the states an issue moves through (open → actionable → claimed → PR in
  progress → review ∥ CI → merge queue → merged, then optionally main CI → release → deploy →
  done), with guards on the transitions. With no pipelines bound this is exactly the hive default
  (`HiveDefault` in `pkg/workflowmodel/defaults.go`) and renders today's Activity Monitor columns.
- **Pipelines** — each workflow or Pipeline as an execution DAG (jobs / tasks / reusable
  workflows as nodes, `needs` / `runAfter` / result references as edges), with matrix,
  concurrency, environment, `finally` and `when` recorded on the nodes and the triggers that
  start it.

`Bind` joins them: a pipeline's **role** (derived from its triggers — `pull_request` /
`merge_group` ⇒ PR verify, `push` to branches ⇒ push verify, tags or `release` ⇒ release,
environments or deployment events ⇒ deploy, otherwise scheduled / manual / other) decides which
state it fills. One workflow serving several triggers binds to each role its triggers imply
(`BindingRoles`), so `on: [pull_request, push]` appears under both *CI / Review* and *Main CI*.

## Packages

| Package | Role |
|---|---|
| `pkg/workflowmodel` | types, `Validate`, `Hash`, `HiveDefault`, `Bind`, topological `Levels`, `Compile` → `Profile` |
| `pkg/workflowmodel/hivedefault` | `Model()`: the `hive-default` model from its file, `hive-default/1.json`, built into the binary; `Profile()` compiled; `Generate()`: the same model from `stagelabels.Table` + `stageengine.DiagramEdges()`, which a test compares the file with |
| `pkg/stageengine` (`workflow.go`) | `DeriveFromModel(profile, kind)`: builtin delegation or the rules evaluator; `Options.Workflow` |
| `pkg/workflowmodel/githubactions` | `.github/workflows/*.y*ml` → pipelines |
| `pkg/workflowmodel/tekton` | Pipeline / PipelineRun / Task (+ Pipelines-as-Code annotations) → pipelines |
| `pkg/workflowmodel/ingest` | `Repository(scope, files)`: route files to ingesters, compose, bind |
| `pkg/workflowmodel/render` | `Columns` (Activity Monitor), `Diff` against the default, `Mermaid` |
| `cmd/workflow-survey` | walk a corpus of repositories, write per-repo model / columns / diagram and a summary |

Everything the ingest could not represent is a **finding** on `spec.coverage` with a stable code
(`reusable-only`, `secrets-inherit`, `no-trigger`, `environment-dynamic`, `yaml-parse`, …) and a
severity, never a guess.

## Column derivation

- PR-verify pipelines fill the `ci` region; their merged topological levels become sub-stages of
  *CI / Review* (at most six, names truncated past three per level).
- Push-verify adds *Main CI*; release adds *Release*; deploy adds one *Deploy: \<env\>* column per
  literal environment (or a single *Deploy* when the environment is an expression); the chain
  ends in *Done*. *Merged* stops being the final state only when a post-merge chain exists.
- Scheduled, manual and other pipelines bind to no state and are listed, not rendered.

## Proving corpus

`pkg/workflowmodel/testdata/corpus/<owner>__<repo>/` holds real CI files copied from public
repositories (argo-cd, cilium, envoy, konflux-ci, tektoncd/pipeline, serverless-operator) with a
golden summary per repository; `go test ./pkg/workflowmodel/ingest -update` rewrites the goldens
after an intended change. The full 317-repository CNCF-landscape survey and its collector live
outside the repository; the results are on #17620.

## Lifecycle half and the compiler (RFC phase 1)

The RFC (#17620) asks for one engine that derives under any model. The decision that keeps v5/v6
byte-identical is that **`hive-default` derivation stays in Go**: its file
([#28654](https://github.com/hivecommons/hive/issues/28654)) is what `hivedefault.Generate()` builds
from the stage table, the engine's expected edges and the monitor's column anchors, and
declares `derivation: builtin`. `stageengine.DeriveFromModel` then delegates to `IssueDeriver` /
`PRDeriver` and only checks coverage — a stage the model has no state for abstains with
`workflow: not covered` instead of writing a label the model does not know. The parity test
(`TestDeriveFromModelHiveDefaultParity`) runs every PR stage golden and an issue sweep through both
and requires identical `Decision`s.

Custom models declare `derivation: rules`: ordered rules, each a conjunction of predicates over the
fact vocabulary in `workflowmodel.Facts` (`open`, `merged`, `draft`, `labels has stage/*`,
`author.kind is human`, `pr.checks is green`, `pr.review is approved`, `issue.covered`, …); the
first rule whose predicates all hold names the state, and an item no rule matches is not covered.
An initial state is selected only when a rule matches it; it is not a fallback for unrelated items.
Rules reach only the facts the engine already computes; no LLM is ever in the derivation path.
`testdata/models/techdocs.json` is the hand-written reference model (cncf/techdocs engagement).

Use `spec.derivation.mode: overrides` to keep built-in derivation and change selected stages.
Put the exception in `spec.derivation.rules`. The first rule matching the item kind and all
predicates selects the state. If none matches, built-in derivation and coverage apply.
The evaluator keeps built-in holds, human asks, readiness and actions, including the repository's
ACMM cap. Rules can use `author.kind` to match the kind of opener across forges.

A workflow can declare its own stage in the reserved range 200–299. Set the state's
`lifecycle.number` and provide a matching `lifecycle.stageLabel` such as
`stage/200-follow-up`. Declare the item kinds the state applies to and use its state ID as
the rule's target. A merged change request can match a rule on the `merged` fact while
retaining its completed action.

### Time as a condition (hivecommons/hive#28728)

A workflow declares time under `spec.time`. A workflow that declares nothing keeps its hash, so
hive-default's golden file and transcript do not change.

```json
"time": {
  "zone": "America/New_York",
  "windows": [
    {"id": "release-day", "days": ["tue"], "from": "09:00", "to": "17:00"},
    {"id": "year-end", "start": "2026-12-20", "end": "2027-01-05"}
  ],
  "freeze": ["year-end"],
  "restartOnPush": true
}
```

- **Time in a state** is the rule fact `state.age`, tested with `atLeast` or `under` and a Go
  duration (`48h`) or whole days (`2d`). It counts from the time the hive's own stage record says
  the item entered the stage it is recorded at. The record outlives a restart of the hive and a
  label taken off and put back. With `restartOnPush`, a new commit starts the count again. An
  unknown time is "not yet": a lost record or a missing time makes `atLeast` false and `under`
  true, so an item waits instead of skipping its soak.
- **A schedule** is the rule fact `time.window`, tested with `in` or `outside` and a window id.
  A weekly window names days and an optional `from`/`to` clock range (from inclusive, to
  exclusive). An absolute window names `start` and `end`, either RFC 3339 times or dates and
  times read in the zone. Clock times are read in `zone`, which is required as soon as a window is
  declared, so a change of clocks moves the window with local time. Durations are real elapsed
  time.
- **A freeze** names windows in which the hive moves no item on its own. The item keeps the stage
  it carries and the verdict waits (`wait`, for `freeze`). A person's act still shows: closing or
  merging, a hold, triage and a hand-off to a person pass through, and an item with no stage yet
  may take its first one. A freeze window holds back what the hive does. It does not stop a person
  from merging on the forge, and it is not a scheduled Actions run.

Only derivation rules may test time facts. An event on one is refused with `bad-time`, and so is a
window the rule names but `spec.time` does not declare, as well as an unreadable zone, day, clock
time or duration. Because time conditions only select a rule's state, a wait that ends allows
nothing the ACMM level does not. Where a person has to act, time only makes the item ready for
them.

`state.age` counts from entering the *recorded* stage. A rule that moves an item on after a soak
must therefore also check that the item is still at the soaking stage (`labels has
stage/201-soaking`), and the stage it moves to needs a rule that keeps it there. Otherwise the
new stage's age starts at zero and the item falls back. The conformance suite runs this pattern
for every shipped workflow: a 48 hour soak that ends on a Tuesday release window, a freeze, a
change of clocks and a restart of the hive between passes.

`Compile` refuses (error diagnostics, no profile): `state-no-exit`, `gate-no-owner`,
`agent-no-human-gate` (every path from an agent-granted state to a terminal outcome must cross a
transition gated by a role with `human: true`; closure edges — the item closed unmerged — are
observations and exempt), `duplicate-event-fact`, `state-no-column` / `unknown-column`,
`duplicate-stage-number`, `unknown-fact` / `bad-op`, `no-rules`, `no-version`,
`bad-review-perspective`. Elements marked
`confidence: inferred` compile with an `inferred-element` warning the editor shows. A gate whose
`minApprovals` is above one compiles with a `gate-not-enforced` warning, whatever the gate's id —
the field is plain `minApprovals` on every gate, and `review` is only the id the GitHub
branch-rules ingest gives the gate it generates: nothing evaluates the count yet, so merging
follows the hive-wide `auto_merge` and `review` settings and the gate's own count is ignored
(hivecommons/hive#28660).

`spec.review.perspectives` declares which review perspectives a workflow's repositories are
reviewed with (hivecommons/hive#28661): a list of `{name, focus}` entries, checked at compile time
by the same rules as the hive config's perspective selection — a built-in name may omit `focus`, a
custom name needs it, and an empty name, a duplicate, or a set the perspective rules refuse (a bad
custom name, over the perspective limit) fails with `bad-review-perspective`. An empty or absent
list means the hive's own `review.perspectives` setting applies; `hive-default` ships the five
built-ins for display, and resolution ignores them, since the built-in workflow always reviews with
the hive-wide setting. Operator-facing behaviour: [Review swarm](../review-swarm.md#perspectives).

### Worker mode, clocks, cadences and role policies (hivecommons/hive#28663)

A workflow may declare the settings its repositories' worker lane, agents and prompts run with.
Each field mirrors one hub or governor setting; a workflow that declares none of them keeps the
hive's settings, so its hash does not change and `hive-default`'s golden file and transcript do
not move.

```json
"worker": {
  "mode": "simple",
  "simpleParkedFix": true,
  "prWaitOwnDraftIdle": "45m",
  "prWaitOfferLimit": "20m",
  "prWaitRecheck": "2h",
  "prCopyAfter": "15m",
  "prStuckAfter": "45m",
  "prRetryPauseMax": "12h",
  "prTakeoverLimit": 2
},
"cadences": {
  "modes": {
    "idle": {"scanner": "30m", "guide": "pause"},
    "busy": {"scanner": {"times": ["09:00"], "days": ["mon"], "tz": "UTC"}}
  }
},
"rolePolicies": {
  "policies": {"scanner": "scanner-holdgated.md", "quality": "quality-measured.md"}
}
```

- **`spec.worker`** is the worker lane: `mode` is `simple` or `detailed` (`hub.workflow_mode`),
  `simpleParkedFix` mirrors `hub.simple_parked_fix`, and the `pr*` fields mirror the hold and
  takeover clocks of the same names — a Go duration, or `off` where the hub setting accepts it
  (`prWaitOwnDraftIdle`, `prCopyAfter`, `prStuckAfter`). An unreadable mode or clock fails with
  `bad-worker`. The clocks keep the hub settings' coupling: a copy clock that is off, or a
  takeover limit below zero, switches the clocks after it off.
- **`spec.cadences`** mirrors `governor.modes`: per governor mode (`surge`, `busy`, `quiet`,
  `idle`), the cadence each agent runs on, in the same lexical forms the governor setting takes —
  an interval (`"15m"`), a pause (`"pause"`, `"off"`), `"continuous"`, or an object with `times`,
  `days`, `tz` or `cron`. An unknown governor mode or an unreadable cadence fails with
  `bad-cadence`; a cadence the hive's governor refuses falls back to the hive's own for that
  agent. Within a declared mode the cadence is looked up for the agent, else for its base agent
  (a replica shares its base's cadence), else for the agent in the `idle` mode.
- **`spec.rolePolicies`** names the policy template each agent runs with, resolved by the hive's
  own lookup (the writable override directory, the user-saved copy the dashboard's prompt editor
  writes, the cloned policy repository, a configured local directory, then the embedded
  defaults). A name that is empty, not a `.md` template, or not a plain file
  name (it contains a directory separator or `..`) fails with
  `bad-role-policy`, and a workflow that names a policy the hive does not have does not run for
  its repositories — the engine stops them, as it does for any unusable binding, rather than let
  an agent run without its rules.

Two caps hold over every bundle (the owner's decision of 2026-12-30): a cadence or a role policy
from a bundle never gives an agent more than its mode at the repository's ACMM level — a cadence
may only change when an agent wakes, and never summons an agent the hive's own cadence table does
not run (a table entry that pauses or switches an agent off cannot be un-paused by a bundle
either); a role policy that names a rung of the mode ladder above the agent's mode in force does
not apply — a rung is named by the template's filename suffix (`-advisory`, `-issues`,
`-holdgated`, `-automerge` or `-full`, as in `scanner-holdgated.md`), and a name with no known
suffix, like the `quality-measured.md` example above, names no rung and applies uncapped: the
write-mode seams around the prompt hold whatever the template says. The hive's budget limits stay
above any bundle: the governor's budget gate vetoes a due kick whatever declared its cadence. For
one kick of an agent that serves repositories on two workflows, the least frequent cadence among
them applies — a cadence with no period to rank by, `continuous` above all, counts as the most
frequent — and a workflow that pauses the agent pauses the shared kick; a repository's own kick
(governor `cadence_scope: per_repo`) uses its own workflow's cadence alone.

The worker lanes (the listing, the claim check and the fix queue), the governor's timer and the
scheduler's kick-template resolution still read the hive-wide settings until they read the
workflow's own answers
([#28659](https://github.com/hivecommons/hive/issues/28659)); the resolvers above
(`config.Config.SimpleWorkflowFor`, `PRWaitOwnDraftIdleAfterFor` and the other clock resolvers,
`CadenceFor`, `RolePolicyFor`) are the seam that change reads. The conformance suite runs the
worker-lane scenarios for every shipped workflow at every ACMM level and for the scenario
table's openers (`pkg/workflowmodel/conformance/worker_lane_test.go`).

Built-in stage numbers in a model come from `stagelabels.Table`, so a bound repo's
labels, tracker anchors and replies keep working; a state whose number does not apply to the item
kind is not covered. Models are whole (no inheritance) through phase 4.

A numbered state may spell its own stage label in its number band with `lifecycle.stageLabel`
(hivecommons/hive#19611): `{"number": 20, "stageLabel": "stage/020-accepted"}` makes items in that
state wear `stage/020-accepted` instead of the built-in `stage/020-claimed`. The label must be
`stage/NNN-<slug>` with `NNN` the state's zero-padded number (a built-in or reserved workflow number) and a
slug of lowercase letters, digits and single hyphens; a retired spelling (`stagelabels.Renames`) or
a label on an unnumbered state is refused with `bad-stage-label`. Everything that reads a stage
reads it by number (`stagelabels.StageOfLabel`, `stagelabels.Current`), so the stage store,
tracker, anchors and replies treat both spellings as the same stage. The writer
(`stagelabels.Plan` via `Desired.StageLabel`) swaps an item still wearing the built-in spelling
for the model's on its next pass without recording a stage change; the claim hooks
(`stagelabels.EnforceStage`) keep a model spelling of the stage they set. The labels are
provisioned on bind with the model's other labels (`Profile.LabelDefs`) and reclaimed by the
label GC when a rebinding drops them. A state without `stageLabel` keeps the built-in label, so
hive-default and every model that does not declare one are unchanged.

When a rules model selects an unnumbered state, it carries no built-in `stage/*` label, even if
the state is nonterminal; its model-state labels still apply. The stage store treats the move to
`None` as leaving the built-in pipeline: it forgets the previous stage and regression history
(preserving an unblock timestamp when present), rather than recording a regression. A later
numbered state starts a new built-in stage record.

## Branch and release streams (hivecommons/hive#28729)

A workflow may declare **streams**: sets of base branches that belong to one release line, each
with its own merge method and gates. Bluefin-shaped processes (`testing`, `next`, `lts`,
`release/*`) get one document instead of several.

```json
"streams": [
  {"id": "main",     "branches": ["main"],               "mergeMethod": "squash"},
  {"id": "testing",  "branches": ["testing"],            "mergeMethod": "merge",  "gates": ["maintainer-approve"]},
  {"id": "lts",      "branches": ["lts", "release/*"],   "mergeMethod": "rebase", "gates": ["maintainer-decision"]}
]
```

- **Branches** are names or patterns (`release/*` matches any suffix, the same shape label
  patterns use; names match exactly). A bare `*` is refused: a branch that matches no stream
  follows the strictest rules in the workflow, and a catch-all would make that unreachable.
- **Label** (`label`, optional) is the stream's human name, carried for the surfaces that name a
  stream to a person; the `id` is the stable key, and diagnostics and resolution reasons cite the
  `id` today.
- **Merge method** is the forge-neutral vocabulary of `pkg/forge`'s merge strategies — `merge`,
  `squash`, `rebase`; empty leaves the merge to a person. A method the target forge's adapter does
  not offer is warned about at bind or import time (`stream-merge-method-unavailable`, the #28760
  warning) and leaves the merge to a person; it never refuses.
- **Gates** select from the model's own `spec.gates`; the stream only names them.

**An item follows the stream of its base branch** (`Profile.StreamFor`): exactly one match gives
the item that stream's gates and merge method; **no match — or two** — gives it the strictest
rules in the workflow, the union of every stream's gates with no merge method, and the reason says
which case it is, so a row can show it. A pull request to a release branch can therefore never
silently follow a looser main-branch stream. An issue has no base branch and follows no stream.

**A backport names the item it comes from**: the `pr.backport_of` fact carries the origin item
(`owner/repo#number`, empty when the item is no backport), so a stream's gates can be read against
the origin's evidence once the evaluator enforces merge rules from the bundle (#28660). The
simulate surface fills it by hand (`backportOf` on the PR facts) and returns the stream resolution
of the item's base branch; reading it from the item's text in the enumeration is follow-up wiring.

**The ACMM cap holds for the whole repository** (#28660's owner decision): a stream can be
stricter than the level, never looser, and a stream cannot name or raise a level — the field does
not exist and a strict reader refuses it.

`Compile` refuses: `duplicate-stream`, `stream-empty-id`, `stream-no-branches`, `stream-bad-branch`
(blank entry or catch-all), `stream-bad-merge-method`, `stream-unknown-gate`,
`stream-branch-overlap` (the same branch or pattern spelled in two streams). Two patterns that can meet only show up at resolution,
failing closed. A stream that declares a merge method or gates compiles with a `stream-not-enforced`
warning in the `gate-not-enforced` style (#28682): the resolution is computed and reported, but
merging still follows the hive-wide `auto_merge` and `review` settings until #28660's evaluator
lands. A model that declares no streams — every model shipped today, hive-default included —
grows no `streams` key, keeps its spec hash and behaves exactly as before; the conformance suite
pins that (`TestShippedWorkflowsDeclareNoStreams`) and runs the stream scenarios for every shipped
workflow that declares them.

## Known gaps (phase 1)

- Prow (`kubernetes/*`) is a third syntax not read; those repos render the default columns.
- `pull_request_target`-only bot workflows (labelers, welcome bots) count as PR verify and inflate
  the first CI level; the editor (phase 2) is where a maintainer deselects them.
- Pipelines-as-Code `on-cel-expression` triggers are recorded as `cel` events. When the expression
  contains `event == "pull_request"` or `event == "push"` (that exact spelling), the pipeline also
  gets a plain `pull_request` or `push` trigger and is classified as PR verify or push verify. The
  CEL is not evaluated further, so a tag push written in CEL is classified as push verify and
  still produces no *Release* column.
- Bare Tekton `Pipeline` library files (catalogs) have no trigger and bind nowhere (`no-trigger`).
- A Tekton post-merge PipelineRun observer exists (`tekton.Observe`, configured per pipeline by
  `tektonRuns` on the model, [#18646](https://github.com/hivecommons/hive/issues/18646)). Since
  [#28725](https://github.com/hivecommons/hive/issues/28725) the post-merge observation calls it:
  a pipeline's runs are listed once and attributed into every post-merge state that binds it —
  or, when its `tektonRuns.column` names one state, only into that state — and a column two
  systems report on takes the better-evidenced verdict. The column walk itself
  (`workflowmodel.ResolvePostMergeStatus`) is forge-neutral and shared with the GitHub Actions
  half. A Tekton read that fails fails the whole observation, so `pipeline.status` stays
  `unknown` rather than being derived from half the declared evidence.

## Store, bindings and engine wiring (RFC phase 2)

- **Store** (`pkg/workflowmodel/store`): `<DataDir>/workflows/<name>/<version>.json` plus an
  `index.json` rebuilt on write; names/versions are regex-guarded, writes are atomic.
  `hive-default` ships inside the binary as a file and is read-only; if that file cannot be used,
  the hive logs it and runs the same model from the generator. Drafts (models that do not compile) save but
  `Profile()` returns `ErrNotCompiled`.
- **Binding** (`pkg/config/workflow_binding.go`): `project.workflow_bindings: [{repo, name,
  version}]`, mirroring `repo_policies`. `WorkflowBindingFor` is keyed like repo pauses
  (lowercased, org-qualified) and reads the live config, so a PUT takes effect without a
  restart. Binding requires the model to compile; deleting a bound model is a 409. A binding
  whose name or version is missing does not fail the config (hivecommons/hive#28666): it is an
  unusable binding, and the repository gets the same treatment as one bound to a workflow that
  is missing or does not compile, while every other repository carries on.
- **API** (`pkg/dashboard/api_workflows.go`): `GET/POST /api/workflows`, `POST
  /api/workflows/compile`, `GET/PUT /api/workflows/bindings`, `GET/PUT/DELETE
  /api/workflows/{name}/{version}`. Writes need the owner role and are audited; 503 when no
  store is configured.
- **Engine**: `stageengine.Options.WorkflowFor(owner, repo) *Profile` and `DeriveForRepo` (a
  per-profile deriver cached by the profile's name, version and hash) route bound repositories
  through `DeriveFromModel`; unbound repositories and `workflow.enabled: false` take the builtin
  path unchanged. An unusable binding (missing, unreadable or non-compiling model) warns once and
  stops its own repository: nothing there is staged and its items are withheld from the generic
  kicks until the model is fixed or the repository is unbound. Review dispatch still plans from
  the raw actionable set, so a reviewer can still be kicked for a stopped repository's pull
  request. Other repositories carry on. A binding to any version of `hive-default` is the
  built-in workflow and never stops. With `workflow.unbound_path: false` (default `true`) an
  unbound repository runs through the `hive-default` bundle instead of beside the workflow path
  ([#28655](https://github.com/hivecommons/hive/issues/28655)); stages, labels and hand-outs are the
  same either way.
- **Tracker**: the response gains `workflows: {default: {...}, repos: {<repo>: {name, version,
  columns, numbers, error}}}` (nil when nothing is bound). The JS labels the model column,
  renders a per-row column strip by stage number, and shows an amber "Not covered" chevron for
  abstentions. Settings → Repos has a per-repo Workflow select that PUTs the binding.

### Follow-up actions

A compiled model may bind `bookkeeping` to an event with one of four actions:
`add-label`, `remove-label`, `comment`, or `assign`. Label actions name a label in
that model's `labels.entries`; comments carry `params.body`; assignments carry
`params.login`. Any other action, a missing parameter, a label the model does
not own, a merge-control label (`lgtm`, `approved`, `hold`, `do-not-merge/*`,
`needs-human`, `ready-for-review` and the rest of `stagelabels.IsMergeControl`,
even when the model lists it), a label a guarded event names as human-gated input, a stage label
(an item's stage is the stage engine's to write), a comment body over 2000
bytes or containing an `@` (a follow-up comment cannot ping a user or team),
or an assignment `params.login` that is not a valid GitHub login is a
`bad-bookkeeping-action` compile error — the label guards mirror what the
engine's writer applies to state-bound labels, and the comment and login
guards keep an ingested model from spending the hive's credentials on
arbitrary text or assignees. The forge adapter refuses merge-control labels
again and re-checks the comment guards at write time (capping the body and
neutralising any `@` as `(at)`), the same defense in depth as its action-name
check. The runtime never interprets
arbitrary commands or offers merge, close, release, or issue-creation operations.

The stage reconciler runs the list only for the transition that declares the
effect's event. Each declaration is journalled in the stage store before the
forge adapter runs it, keyed to the item's model-state visit: duplicate observations
and restarts do not repeat it, while leaving the state and entering it again gets
a new visit. A label change made by a follow-up is remembered so the resulting
state is not itself an action source: a transition counts as the action's echo
only when the event that fires it is the label the action changed or the claim
it left, so a transition an unrelated fact fires still runs its follow-ups, and
two actions cannot trigger a loop.

Every real write uses the write-back kind for the operation: `stage_label` for
labels, `gate_comment` for comments and `claim_comment` for assignment, with the
repository's effective policy and level. Below that level the gate holds the
action: it is journalled and logged as held (`held` on the journal entry), not
run, so an operator reading the record can tell the two apart. A write that
returns an error is journalled with its message (`failed` on the entry) and a
later pass in the same state retries it, so a transient forge error neither
drops the action nor reads as one that ran; a retry the gate holds is
journalled held like a first run, its failure mark cleared. Every admitted entry is journalled
`pending` and the mark is cleared only when the action ran, was held or
failed, so a crash between the journal flush and the forge write is retried
after a restart instead of silently dropped; execution is serialized per item
across the sweeps' and the stage-facts reconcilers, so a racing observer
cannot run one action twice. The hive-wide
`workflow.follow_up_actions: false` is the rollback switch: actions are still
journalled and logged but nothing is written, on the sweeps' reconcilers and the
out-of-cycle stage facts both. The same key can be set below
`workflow.per_workflow.<name>` to stop one workflow only.

## Ingest → lifecycle (RFC phase 3a)

`ingest.Repository` (phase 0) is unchanged and still produces the process half. `ingest.Lifecycle`
composes on top of it:

1. Start from `hivedefault.Model()` — the compiled hive-default lifecycle, `derivation: builtin`.
2. Copy the ingested pipelines, sources and coverage; `meta.source` is the system(s) read,
   `meta.provenance` is `ingested-unreviewed`, `meta.version` is `1` (the store assigns later
   versions).
3. PR-verify pipelines are bound to every state in the CI / Review column, each with a citation to
   the file the pipeline came from.
4. Every post-merge state the process half produced (main CI, release, `deploy-<env>`, done)
   becomes a state in its own column after Merged, `confidence: inferred`, with the environment
   guards carried over. The chain's transitions fire on `pipeline-succeeded` =
   `pipeline.status is green`. A GitHub Actions post-merge run observer exists
   (`githubactions.ObservePostMerge`, [#18645](https://github.com/hivecommons/hive/issues/18645)),
   wired into Simulate (`POST /api/workflows/{name}/{version}/simulate` on a merged PR read from
   the forge fills `pr.pipeline` from it) and, since
   [#28725](https://github.com/hivecommons/hive/issues/28725), into the Activity Monitor's
   post-merge follow: the tracker build kicks a bounded background refresh (at most one every
   five minutes, at most fifteen merged pull requests, newest first, each within a day of its
   merge and only until its status reads green) that observes the merged pull requests of every
   repository bound to a model with post-merge pipelines and carries the facts on the payload's
   merged lists (`post_merge` on each entry) — the hook a merged row's column strip reads. The
   stage engine itself still does not derive post-merge states (they carry no stage numbers), so
   a bound ingested model derives exactly like hive-default until that half lands; the extra
   columns render, and the follow's facts now land in them.

The compiler warns once per inferred element; a human confirming them in the editor (phase 4)
is what moves provenance to `local`/`curated`.

`POST /api/workflows/ingest` is the spoke entry point (owner role): `{repo}` fetches the default
branch through `FetchDefaultBranchTree`, `ingest.ReadTree` keeps GitHub Actions workflows, YAML
under Tekton directories and pipeline-named YAML that looks like Tekton (the survey collector's
rules), and the checkout is removed. `{files}` accepts pasted definitions. `save: true` stores the
result at the next integer version under `name` (default: the repository slug). The model carries
a `metadata.lineage` block naming the forge and repository read, the commit, every input file and
the ingest tool ([#28760](https://github.com/hivecommons/hive/issues/28760)); a pasted-files
ingest records no forge. Binding or importing such a model reports one warning per lineage
assumption the forge's adapter does not report — warnings, never refusals. hive-default carries a
block too: made for GitHub, generated from the engine's tables, and what it assumes there
([#28654](https://github.com/hivecommons/hive/issues/28654)).

`cmd/workflow-survey` now compiles every corpus repository's lifecycle model (`lifecycle.json`
alongside `model.json`) and reports pass/refusal counts by diagnostic code.

## Workflows tab (RFC phase 3b)

Settings → **Workflows** is the spoke's home for models (`static-src/js/config-workflows-library.js`,
`css/workflows.css`). It has two sub-views and a detail page, all built from `GET /api/workflows`
and `GET /api/workflows/{name}/{version}`:

- **Library** — one row per `name@version`: provenance badge (`built-in` for hive-default
  and any read-only entry, else `meta.provenance`), compile badge (`compiles`,
  `compiles · N warnings`, `does not compile`, with the diagnostics as the tooltip), source,
  states / columns, and the repositories bound to it. Built-in rows sort first. Owners get
  Duplicate (saves a copy under a new name at version 1, or the next free version when
  that slot is taken — an existing workflow is never overwritten — provenance `local`, the copy's
  `metadata.lineage` recording what it was copied from and inheriting the source's forge, inputs
  and assumptions with `editedSince` false, [#28760](https://github.com/hivecommons/hive/issues/28760))
  and Delete; Delete is
  withheld while anything is bound (the API returns 409 anyway) and the row says `bound` instead.
  Export shows the model JSON in-app (copy to clipboard) for everyone.
- **Derivation switch** — the Library header carries an owner-only toggle, *Derive stages from
  bound models* (`renderWorkflowEnabledToggle`, `PUT /api/workflows/enabled {enabled}`), so a
  hosted hive with no `hive.yaml` access can turn `workflow.enabled` on or off. It is the
  emergency stop: off is shown as such on the page. Off: a binding
  only changes the Activity Monitor's columns. On: a bound repository's stages are derived by its
  model's rules and the model's labels are provisioned. Turning on asks for confirmation (it
  changes derivation for every bound repository and creates labels in them); turning off is
  immediate. The handler sets `Config.Workflow.Enabled`, saves `hive.yaml`, audits
  `workflow_enabled` / `workflow_disabled`, and — on the way on — calls
  `Dependencies.WorkflowProvisionLabels` for each binding (cmd/hive wires it to
  `automerge.Engine.EnsureStageLabels`, the sweep's memoised `ensureStageLabels` path over the
  shared stage-engine options and tracker), so the bound models' labels exist at once rather than
  on the next PR that needs a label write; a repository that fails is returned in `warnings[]`
  and the next sweep retries. No reload hook is needed: `stageEngineWorkflowFor` and the tracker
  read `cfg.Workflow.Enabled` on every call, and the hive.yaml reloader mutates the same
  `*Config` in place. The Repos binding row shows *columns only — turn on derivation in
  Workflows* when a binding exists while the flag is off.
- **Detail** — facts, the diagram, diagnostics, citations and the raw model/profile JSON.
  `workflowDiagramSvg(model, profile)` is a pure function: the compiled profile's columns are lanes
  in display order, each state is a chip carrying its padded stage number, transitions are bezier
  edges (same-lane edges bow to the right, backward edges are styled `back`), inferred states are
  dashed, the initial state and terminal column are marked. Duplicate and dangling transitions are
  dropped rather than drawn.
- **Ingest** — pick a configured repository (or type `owner/repo`), optionally a name (default: the
  slug), then Preview or Ingest-and-save; both call `POST /api/workflows/ingest`. The result shows
  the compile outcome, files read, pipelines found, and opens the saved entry.

The tab never binds: binding stays on Settings → Repos so the per-repository decision sits next
to the repository's other policy. The Activity Monitor's model badge deep-links here via
`openWorkflowLibraryEntry(name, version)`. Every HTML builder is a pure function of its inputs so
`workflows_library_ui_test.go` runs them under node without a DOM. Editing is phase 4.

## Simulate (RFC phase 3c)

"Paste or pick a real issue/PR and see which state the model puts it in and why, using the same
`Facts` the engine would use" — the operator's confidence check before binding. Nothing is
written; any logged-in role may simulate.

`POST /api/workflows/{name}/{version}/simulate` takes

```json
{ "kind": "issue" | "pr", "facts": { ...SimulateFacts... }, "repo": "owner/repo", "number": 123 }
```

`facts` is a lowerCamel JSON mirror of `stageengine.Facts` (`SimulateFacts` in
`pkg/dashboard/api_workflows_simulate.go`): `labels`, `open`, `merged`, `draft`, `origin`,
`author{login,kind,selfAuthored,role}`, `park{holds,needsHuman,…}`, `issue{bucket,…}` and
`pr{checks,review,dco,conflicting,changesRequested,humanApprover,lane,backportOf,…}`. Enumerations use the
engine's name helpers so a response can be pasted back as a request: `author.kind`
hive|clanker|human|unknown, `pr.checks` green|red|pending|unknown, `pr.review`
approved|changes_requested|pending|unavailable|requires_human, `pr.dco` yes|no|unknown
(`stageengine.ParseAuthorKind/ParseChecks/ParseReview/ParseDCO` are the inverses of the name
helpers). `park.holds` left null is derived from the labels with `stagelabels.Holds`.

The handler loads and compiles the stored model exactly as `GET` does, converts the facts, and
calls `stageengine.Explain(profile, kind, facts)`, which returns the same `Decision` as
`DeriveFromModel(...).Derive` plus a trace:

```json
{
  "decision": { "state": "accepted", "column": "Accepted", "stage": 20, "label": "stage/020-accepted",
                "reason": "rule accepted", "abstain": false, "covered": true, "terminal": false },
  "trace": [ { "id": "requested", "state": "requested", "evaluated": true, "matched": false,
               "predicates": [ { "fact": "label", "op": "has", "value": "techdocs/request", "holds": true, "known": true },
                               { "fact": "label", "op": "not", "value": "techdocs/accepted", "holds": false, "known": true, "actual": "techdocs/accepted" } ] },
             { "id": "accepted", "state": "accepted", "evaluated": true, "matched": true, "predicates": [ … ] },
             { "id": "pr-review", "state": "review", "kind": "pr", "evaluated": false, "matched": false, "skipped": "kind pr" },
             { "id": "later", "state": "done", "evaluated": false, "matched": false } ],
  "facts": { …normalized echo… }, "filled": [], "unknown": [], "notes": [],
  "stream": { "stream": { "id": "lts" }, "gates": ["maintainer-decision"], "mergeMethod": "rebase",
              "strictest": false, "reason": "base branch release/6.1 follows stream lts" }
}
```

Trace semantics: for `derivation: rules` every rule appears in order; rules for the other item
kind are `skipped`; rules are `evaluated` until the first `matched` one, each with its predicates'
`holds`/`known` verdicts and the actual value when it differs; rules after the match are listed
with `evaluated: false`. The uncovered case has no matched rule and the decision carries
`abstain: true, covered: false, reason "workflow: not covered…"`. For `derivation: builtin`
(hive-default and ingested models) the trace is a single `{builtin: true, state, reason}` entry,
because the built-in derivers are not rule lists. With `overrides`, an unmatched rule list
is followed by the built-in trace entry. `column` is looked up from the profile and
`stage` from the state's `lifecycle.number`; a built-in decision of Stage None (for example a
draft PR) returns `covered: true` with an empty `state` and the deriver's reason.

Built-in PR derivation reads lane facts the engine's lane observers normally supply. When the
request carries no `pr.lane`, `stageengine.SimulatedLane` synthesizes one from the other facts
(self-authored / trusted-author / contributor lane; reason from merged, closed, draft, conflict,
changes requested, holds, needs-human, red or pending checks, missing review, untrusted role) and
the response says so in `notes`. Give `pr.lane{lane,reason}` explicitly to override it.

Best-effort fill: `repo` + `number` without `facts` fetches the item through the hive's GitHub
client (`github.Client.WorkflowItemSnapshot`: the issue, the PR when it is one, its mergeable
state and the head commit's check summary) and fills `labels`, `open`, `merged`, `draft`,
`author.login`, `author.role` (from `role/*` labels), `park.holds`, `origin`, and for PRs
`pr.checks`, `pr.dco`, `pr.conflicting`, `pr.headSHA`, `pr.baseRef`. `filled` lists what came
from the forge and `unknown` what stayed at its default — `author.kind`, `pr.review`,
`issue.bucket` and the claim/covering-PR facts need the engine's own observers and are not
fetched; edit them in the form before running. `kind` may be omitted and is taken from the item;
a mismatch is a 400. Without a wired GitHub client the endpoint answers 422 rather than guessing.

The UI (`renderWorkflowSimulate`, `renderWorkflowSimulateResult` in
`config-workflows-library.js`) lives in a collapsed **Simulate** section of the model detail page:
a `owner/repo#123` picker with Fetch facts, an issue/PR radio, and a facts form generated from the
declarative `WF_SIM_FIELDS` table (so the builder, the form reader and
`workflows_simulate_ui_test.go` share one definition). Run posts the form, shows the decision chip
(state · column · stage · reason or **Not covered**), the trace as an ordered list with the
matched rule highlighted and each predicate as `fact op value → ✓/✗/?`, and
`wfSimMarkDiagram` tags the resulting state's chip in the diagram (`.wf-dg-state.simulated`).

## Versions, diff, confirm and label regeneration (RFC phase 4, backend)

Phase 4's definition of done is "the TechDocs model can be changed from the diagram and the change
regenerates labels and commands". The backend half gives the editor the primitives for that; the
diagram UI lands separately on top of it.

### Structural diff — `workflowmodel.Diff`

`Diff(a, b *Model) ModelDiff` is pure and deterministic: spec only (metadata never counts),
every list sorted by key, the same pair always yields the same JSON. It compares five keyed
collections plus `spec.meta`:

| Set | Key | Fields compared |
|---|---|---|
| `columns` | column id | label, hint, states, terminal |
| `states` | state id (regions flattened, with `parent`) | label, owner, type, parent, guardRef, pipelines, origin, column, number, kinds, waiting, replies, confidence |
| `transitions` | `from>to` (`from>to@on` when the pair occurs more than once) | on, guardRef, gateRef, note |
| `labels` | label name | color, description, state |
| `rules` | rule id, else `rules[i]` | kind, state, when (rendered predicates), reason |
| `meta` | — | version, author, description, license, source, provenance, derivation mode |

Each set is `{added, removed, changed:[{key, fields:[{field, from, to}]}]}`; `summary` is one
line (`+2 states, −1 transition, 3 changed`; `no changes` when `empty`). Lists are rendered as
comma-joined strings so a field change is always a flat string pair.

### Confirm inferred → local — `workflowmodel.Confirm`

`Confirm(m, by)` returns a deep copy with every `confidence: inferred` element (states at any
depth, events, gates) marked confirmed, `meta.provenance = local`, `meta.version` cleared so the
store assigns the next integer version, and `metadata.annotations["workflow.hivecommons.dev/confirmed-by"]`
set to the caller. `meta.source` is kept: the model still says where it was ingested from. The
input is never modified; `Inferred(m)` counts what is left to confirm. The store gained
`NextVersion(name)` (largest integer version + 1, never a taken one) for this.

### API

| Route | Role | Answer |
|---|---|---|
| `GET /api/workflows/{name}/versions` | any | `{versions: []Entry}` newest save first; hive-default returns its one virtual entry; 404 unknown |
| `GET /api/workflows/{name}/diff?from=V1&to=V2[&fromName=&toName=]` | any | `{from: Entry, to: Entry, diff: ModelDiff}`; 400 when `from`/`to` missing, 404 when either side is unknown. `fromName`/`toName` let a local model be diffed against `hive-default` |
| `POST /api/workflows/{name}/{version}/confirm` | owner | 201 `{entry, confirmed, from}` — the confirmed copy saved as the next version; 409 for hive-default (read-only); audited `workflow_confirm` |
| `GET /api/workflows/{name}/{version}/labels` | any | `{name, version, hash, prefix, labels: []LabelDef{name,color,description,state}, commands: [{state, verbs}], stages: [{state, number, label}]}` — the regeneration preview; 400 with diagnostics for a draft that does not compile |

`labels` is `Profile.LabelDefs(stagelabels.StageColor)`: the model's `spec.labels.entries` with
the stage colour filled in where an entry names none, the state's label as description where an
entry has none, and descriptions clamped to GitHub's limit, followed by the stage labels numbered
states declare with `lifecycle.stageLabel` (state label as description). `commands` is
`Profile.Replies` (the human-gate verbs per state) in column order. `stages` is the stage label
each numbered state writes: its `stageLabel` when it declares one, else the built-in label at its
number; custom model state labels are also reconciled onto items.

### Label regeneration on bind

`automerge.Engine.ensureStageLabels` provisions the built-in family once per repository per
process. It now also asks `stageengine.Options.WorkflowFor` (the P2 lookup cmd/hive wires from
the bindings and the store) for the profile bound to the repository; for a bound, non-hive-default
profile it creates or recolours that profile's `LabelDefs` in the same pass, after the built-in
family, reusing the one label list call. The memo is per repository *and* profile hash
(`StageTracker.ensuredWorkflow`), so a rebinding, an unbind, or a new version of the bound model
changes the hash and the next pass re-lists and provisions only what is missing. No reload hook is
needed: the dashboard's binding edit mutates the live config, `WorkflowFor` reads it on every call,
and the hash comparison does the rest. An unbound repository (or one bound to hive-default) takes
exactly the pre-P4 path: one list, the built-in family, no model labels.

### Known gaps (phase 4 backend)

- Labels are only ever created or recoloured, never deleted: unbinding or removing an entry leaves
  the label in the repository (same policy as the built-in family). Removal needs an explicit
  operator action, not a sweep side effect.
- Ingested template and triage labels are also input evidence, so the engine preserves them when
  an item moves to another model state. Operators remain responsible for removing those inputs.
- A model without a `labels` block regenerates nothing (TechDocs as shipped); the preview still
  shows its commands and the built-in stages its numbered states land on.

## Editor (RFC phase 4, UI)

The owner's brief was "the editor needs to be a good design tool too": a design surface in the
spirit of a lightweight draw.io for state machines, not a form over the JSON. Settings → Workflows
grows an **Editor** nav item (`config-workflows-editor.js`, `workflows-editor.css`, registered
right after the library module), and the library rows and detail page grow **Edit** (owner) or
**Edit a copy** (hive-default and other built-ins, which are read-only); an ingest result gains
**Open in editor** so an ingested draft can be reviewed on the canvas before it is saved.

**Layout.** Toolbar · left templates palette · centre SVG canvas · right inspector · bottom
tabbed drawer (Problems · YAML · Diff · Simulate). With no model loaded the Editor shows a start
screen: New blank model, Duplicate hive-default, Open from Library, From Ingest, Marketplace
(disabled placeholder for phase 7).

**Canvas.** Columns are vertical lanes: `+ Column` adds one, double-click the header renames it,
drag the header horizontally to reorder, drag its right edge to resize (snapped to an 8px grid,
`view.laneWidths`), terminal lanes are shaded and dashed. States are chips inside lanes: drag
within or between lanes (rewrites `columns[].states` and `lifecycle.column`), double-click to
rename the label, Delete/Backspace removes the selection and its transitions (confirmed when more
than one), marquee on empty canvas, shift-click to extend, arrow keys nudge order. Each chip has
a right-edge port; dragging it onto another chip creates a transition with `on: ''`, selects it
and focuses the inspector's `on` field; clicking an edge selects it. Pan with space+drag, middle button or wheel; zoom with
ctrl/⌘+wheel or the toolbar ± / Fit; a minimap appears when the model outgrows the viewport.
**Auto-layout** orders lanes by BFS depth from the initial state (terminal lanes last), drops
unassigned states into the nearest lane by depth, and sorts each lane by stage number then
label. Compile diagnostics appear as badges on chips (error red, warning amber, tooltip text);
inferred states are dashed with a one-click ✓ **Confirm** that sets `confidence: local` locally,
and a toolbar **Confirm all inferred** that, for a stored ingested version, also calls
`POST /api/workflows/{name}/{version}/confirm` after saving. The initial state carries a marker.

**Edge layer: quiet by default, detail on focus.** A real model (hive-default has 22 states and
~90 transitions) turns a naive one-bezier-per-transition drawing into a knot, so the canvas and
the read-only library diagram share one pure router (`wfRouteEdges` in
`config-workflows-library.js`) and a set of rules:

- *No labels by default.* Every edge renders its event as a floating pill, but CSS shows it only
  while that edge is hovered or selected. A toolbar **Labels** toggle shows labels for the
  exceptional events only — the model's most common `on` (e.g. `stage-change`, detected by
  `wfEdgeCommonEvent`) is never worth labelling and stays quiet.
- *Orthogonal routing through gutters, bundled per lane pair.* Edges leave the source chip's
  right port, run into the gutter between the lanes, drop vertically in a channel reserved for
  that (from-lane → to-lane) pair and enter the target's left port with rounded corners
  (`wfOrthoPath`). Edges that share a lane pair share one vertical trunk, so the Actionable →
  Claimed bundle is one line that fans out at both ends. Same-lane edges hug the lane's right
  margin, stacked by distance. Edges that skip lanes run below the lanes in a corridor row;
  backward edges between adjacent lanes run down the shared gutter (both ports face it), and
  backward edges that skip lanes route around the *outside* above the lane headers, dashed and
  muted. `wfEdgeChannels` counts the corridor rows so the layout reserves that space.
- *Focus mode.* Hovering or selecting a state dims every edge not incident to it
  (`--wf-edge-dim`), lifts the incident edges into a front layer in the accent colour with
  arrowheads (`fill="context-stroke"`), and outlines the neighbouring chips; hovering an edge
  highlights it and both end chips and reveals its label. The hover handler
  (`wfEdgeFocusHover`) is DOM-only and shared by the editor canvas and the library diagram.
- *Fan-out collapse.* More than four transitions from one state into the same lane collapse to
  one trunk with a **+N** badge at the source port; hovering expands the fan, and in the editor
  clicking the badge pins it open (`view.fansOpen`).

Ports, drag-to-connect, arrowheads and the initial/terminal styling are unchanged; every colour,
opacity and size is a token so the style ratchet stays green.

**Pure core.** Everything that mutates or lays out the model is a pure function over plain JSON
(never mutates its input, deterministic), so the undo stack is a snapshot list and the core is
unit-tested under node (`workflows_editor_ui_test.go`): `wfEdNewModel`, `wfEdNormalize`,
`wfEdAddColumn` / `wfEdMoveColumn` / `wfEdRenameColumn` / `wfEdRemoveColumn(model, id,
moveStatesTo)`, `wfEdAddState` / `wfEdMoveState` / `wfEdRenameState` (rewrites transitions,
initial, label entries, derivation rules, lanes and agent grants) / `wfEdRemoveState`,
`wfEdAddTransition` / `wfEdRemoveTransition`, `wfEdUpdate(model, path, value)` with paths like
`spec.states[id=open].lifecycle.number` (empty value deletes), `wfEdUniqueId` (slug + `-N`),
`wfEdAutoLayout`, `wfEdLayout(model, profile, view)` → lanes/chips/edges/fans geometry (edges via the shared `wfRouteEdges` / `wfOrthoPath` / `wfEdgeChannels` router),
`wfEdLaneAt` / `wfEdSlotAt` for drops, `wfEdLocalProblems` (mirrors the compiler's refusals —
`state-no-exit`, `state-no-column`, `unknown-column`, `unknown-state`, `column-empty`,
`no-terminal-column`, `duplicate-stage-number`, `unknown-event`, `inferred-element` — for
instant feedback before the server answers), `wfEdDiff(a, b)` (the client twin of
`workflowmodel.Diff`: keyed change sets for columns, states, transitions, labels and rules plus
meta field changes and a summary), `wfEdSvg(model, layout, state)` and `wfEdMinimapSvg`.

**Runtime.** `_wfEd = {model, saved, history[], future[], selection, view{panX,panY,zoom,
laneWidths}, compile{busy,profile,diags}, drawer, sim, yaml, …}`. `wfEdCommit(next)` pushes a
deep-copy snapshot (cap 200), bumps a revision, re-renders only the affected regions and
schedules a live compile: 300 ms after the last change the model is posted to
`POST /api/workflows/compile` and the toolbar pill reads `compiles` / `N warnings` / `does not
compile`. Pointer interactions attach once per render (`wfEdAttach(root)`, idempotent) to the
canvas root; every other control is a delegated `data-action`. Cmd/Ctrl-Z, Shift-Cmd-Z and Cmd-S
work when the editor has focus. Leaving the editor with unsaved changes asks via `hiveConfirm`.

**Drawers.** *Problems* lists diagnostics (click selects the element). *YAML* is a textarea
bound two-way through the new `POST /api/workflows/yaml` (`{model}` → `{yaml}` and `{yaml}` →
`{model, error?}`; model→YAML refreshes while the tab is visible and the textarea is not focused;
Apply parses back and commits; parse errors show inline). *Diff* shows the client-side
`wfEdDiff` of the working copy against the last save as grouped lists, and, for a stored
version, the stored-versions diff (`GET …/diff?from&to`) against any earlier version. *Simulate*
uses the library's declarative `WF_SIM_FIELDS` form and posts `{model, kind, facts}` to the new
`POST /api/workflows/simulate`, which compiles the unsaved body and runs `stageengine.Explain`
(422 with diagnostics when the model does not compile); the decided state is highlighted on the
canvas (`.wf-ed-sim-hit`, others dimmed) and the reason and trace render below the form.

**Persistence.** *Save* posts the model with `meta.version: ''`, which `handleWorkflowSave` now
resolves through `store.NextVersion(name)`, then reloads the library and reopens the saved entry
in the editor. *Save as…* prompts a new name (version 1, provenance local). *Revert* restores the
last saved snapshot. hive-default opens read-only with an *Edit a copy* button.

**Export.** SVG (the canvas serialized with the CSS custom-property values resolved via
`getComputedStyle`, so it is self-contained), PNG (drawn to a canvas and shown in a dialog with
open-in-new-tab — no forced download), model JSON and model YAML, all through
`hiveExportViewer`.

**Deferred.** Editing events, gates, roles and derivation rules (they round-trip untouched and
are editable through the YAML drawer); nested regions beyond flattening; marketplace (phase 7);
keyboard-only lane reorder; collaborative/locking semantics; server-side layout persistence
(lane widths live in the session).

## Ingest: intake, triage, roles and branch rules (RFC phase 5)

`ingest.Lifecycle` now reads the repository's process conventions next to its pipelines and adds
an *intake half* to the draft: how work enters, who triages it, who approves a change and what the
forge requires before merge. `ReadTree` keeps the files below in addition to the CI definitions
(`ingest.IsIntakePath`); the dashboard seam (`WorkflowRepoFiles`) is unchanged. Everything this
half adds is `confidence: inferred` and cites where it came from; the compiler warns once per
element and a human confirms them in the editor exactly as for the pipeline half. Trees with none
of these inputs produce the byte-identical model as before (`TestLifecyclePipelineOnlyUnchanged`).

### Heuristics

| Input | Read as | Proposes |
|---|---|---|
| `.github/ISSUE_TEMPLATE/*.{yml,yaml}` (issue forms), `*.md` and `.github/ISSUE_TEMPLATE.md` (front matter) | `name`, `labels` (list or comma string) | One `requested-<slug>` state per distinct label set in an **Intake** column after Open; event `issue-opened-with-template:<slug>` = `labels has <bind label>` (the template's first label that is not a triage label and not already bound); transitions open→requested, requested→triage (or →actionable when no triage label exists) and requested→closed; a `labels.entries` row per template label pointing at the state. |
| `.github/ISSUE_TEMPLATE/config.yml` | `blank_issues_enabled` | Annotation `workflow.hivecommons.dev/blank-issues: disabled` when false (every issue arrives through a template). |
| Labels seen in templates, `.github/settings.yml` (probot `labels:`), `.github/labels.yml` (sequence, `labels:` wrapper or mapping), `.github/labeler.yml` (top-level keys), `CONTRIBUTING.md` (backticked labels, or hyphen/slash labels at word boundaries) | Triage vocabulary: `needs-triage`/`triage/needed`/`status/needs-triage`/…; `triage/accepted`/`triage-accepted`/`accepted`; `triage/declined`/`wontfix`/`invalid`/`not-a-bug`; conventions `good first issue`, `help wanted` | A `triage` state in a **Triage** column after Intake; events `triage-requested` (`labels has <needs>`), `triage-accepted` (`labels has <accepted>`, or `labels lacks <needs>` when there is no accepted label), `triage-declined`; gate `triage-decision` released by `approver` when one exists, else `maintainer`, with reply `/label <accepted>`; transitions open→triage, triage→actionable (gated), triage→closed; label rows `needs → triage`, `accepted → actionable`, `declined → closed`; convention labels as plain rows. |
| PR template (`.github/PULL_REQUEST_TEMPLATE.md`, `PULL_REQUEST_TEMPLATE.md`, `docs/…`, `.github/PULL_REQUEST_TEMPLATE/*.md`) | `- [ ]` / `* [ ]` / `[x]` items | `checks` entries `pr-template-<slug>` of kind `manual`, `source: path:line`. Duplicates by id are dropped. |
| `CODEOWNERS` (root, `.github/`, `docs/`) | Every owner on every rule (users and `org/team`) | Role `approver` of kind `members` (params `members`, `source: path:line,…`). |
| root `OWNERS`, `OWNERS_ALIASES` (Prow) | `approvers`, `reviewers`, `filters[".*"]`, aliases | Roles `approver` and `reviewer`; the review gate's reply is `/approve`. |
| `MAINTAINERS`, `MAINTAINERS.md` (root, `.github/`, `docs/`) | `@handle` and `github.com/handle` spellings (plain list, markdown table or prose; names and e-mail addresses are not identities) | The hive-default permission-based `maintainer` role becomes kind `members` listing those handles (`source: path:line`); when no `approver` role exists, the review gate is released by `maintainer`. |
| `kind/*`, `priority/*`, `type/*`, `area/*`, `severity/*`, `size/*` labels declared in `labels.yml`, `settings.yml`, `labeler.yml`, templates or backticked in `CONTRIBUTING.md` | Classification vocabulary triage applies | Plain `labels.entries` rows (no state), sorted by name, so the triage gate's vocabulary is visible in the editor. |
| Any `approver` role | | Gate `review` released by `approver` (condition `pr.review is approved`) attached to the hive-default edges from CI / Review into the admitted Merge-queue states (`awaiting-merge-admission`, `ready-for-human-merge`, `pre-merge-soak`, `merge-queue`), so the compiler's "gate with no owner role" refusal is satisfied by a real role. |
| Branch rules: `GET /repos/{o}/{r}/branches/{b}/protection`, falling back to `GET /repos/{o}/{r}/rules/branches/{b}` (repository and organisation rulesets); or probot `.github/settings.yml` `branches[].protection` when the API gave nothing | required status checks, required approving reviews, code-owner review, dismiss stale reviews, enforce admins, linear history, signed commits | `checks` entries `check-<slug>` of kind `ci`, `required: true`; guard `required-checks` (params `contexts`) on the same merge edges; `review.minApprovals: N`; gate `codeowner-review`; safe `comment` bookkeeping effects on `merged` for the other merge-shape facts, with the source in their params. |

The forge half arrives as a synthetic file at `ingest.BranchRulesPath` (`.hive/branch-rules.json`,
`ingest.BranchRules`): `cmd/hive`'s `workflowRepoFiles` fills it through `Client.FetchBranchRules`
when ingesting by `repo`, so pasted `files` and the survey corpus can carry the same reading.
`ingest.LifecycleOptions` accepts the rules explicitly, overriding the file.

### Citations

Every element cites `path:line` for file-derived facts (`Citation.Path`/`Line`; `checks[].source`,
`guards[].source`, `roles[].params.source` and `bookkeeping[].params.source` carry the same
`path:line` string) and `api:<endpoint>` — for example `api:repos/cncf/techdocs/rules/branches/main`
— for facts read from the forge. `meta.source` becomes `issue-templates` (or
`github-actions+issue-templates`) once a template was read.

### What `cncf/techdocs` proposes

With its current `main` (no issue templates yet; `.github/settings.yml` declares `needs-triage`,
`triage/accepted`, `triage/declined`, `good first issue`, `help wanted`; the org ruleset requires no
checks or approvals): columns `open · triage · actionable · claimed · pr-in-progress · ci-review ·
merge-queue · merged`, the `triage` state citing `.github/settings.yml:129/132/135`, the three
triage events, the `triage-decision` gate released by `maintainer`, and the five label rows. The
intake form on the pending `build/03-intake` branch (`assessment-request.yml`, labels `Docs analysis`
+ `needs-triage`) adds `intake[requested-documentation-assessment-request]` before Triage — the
fixture under `pkg/workflowmodel/ingest/testdata/techdocs` carries both.

### Limitations

- Heuristics prefer precision: a template without labels, or whose labels are all triage labels or
  already bound to another intake state, yields a `issue-template-no-labels` / `issue-template-merged`
  finding rather than a state. Label names are matched from a fixed table; a repository's own
  triage word (`status: new`) is not recognised.
- Only the root `OWNERS` is read (nested owners files scope by path, which the model does not
  express); CODEOWNERS owners are all `approver`, since the file has no reviewer notion.
- `codeowner-review` is informational: the engine does not observe which files a PR touches.
- The engine still derives through the built-in stage table; nothing lands in Intake or Triage
  until the label-driven engine half of phase 4 writes model labels onto items.
- Branch protection needs `administration:read`; without it the rulesets endpoint is used, which
  omits legacy protection settings such as `enforce_admins`.

### Intake hook: reference repos from a request issue

A model may declare, in `spec.intake`, which issue-form headings name repositories the work is
*about* ([#18139](https://github.com/hivecommons/hive/issues/18139)). This is a model capability,
not a hive setting: binding a model that declares it is what turns derivation on for that repo.

```yaml
spec:
  intake:
    referenceRepoFields:          # headings whose values name repositories in scope
      - "Website or documentation repository"
      - "Other repositories or sites in scope"
    outOfScopeFields:             # headings whose repositories are excluded
      - "Out of scope"
```

`Intake{ReferenceRepoFields, OutOfScopeFields}` (`json:"intake,omitzero"`, `pkg/workflowmodel/model.go`)
is omitted on every existing model, so stored hashes are unchanged and the strict curated decoder
keeps accepting the current files; setting it changes the spec hash. The entries are the rendered
`### <label>` headings as they appear in a request issue body, not the form's field ids, because the
hive only ever sees the body. CamelCase follows the rest of the model (`guardRef`, `workTypes`).

The pure parser lives in `pkg/refderive`: `ParseIssueForm` reads the body into heading/value
fields, `ReposInText` extracts `owner/repo` from URLs on the hive's host anywhere in the text and
from bare slugs only when the slug is a whole line or list item, and `Derive` returns one
`issues+prs` `config.ReferenceRepo` per in-scope repo with `DerivedFrom: owner/repo#N`. It refuses
with a typed error when the issue is closed, lacks `triage/accepted`, the label's applier is
unknown, lacks write access or is a bot, or the model declares no intake fields. Everything that
talks to GitHub (listing candidates, reading the label applier from the timeline, resolving the
credential) is in `cmd/hive` and `pkg/github`; the operator view is in
[agent-configuration.md](../agent-configuration.md#reference-repos-derived-from-an-accepted-request).

TechDocs is the first model to declare the hook: `cncf-techdocs-assessment@curated-2026.11.2`
([techdocs-assessment.md](../workflows/techdocs-assessment.md#reference-repos-from-the-request)).
Curated files are never edited in place, so `curated-2026.11.1` stays without the block and a hive
bound to it derives nothing. The fixture `pkg/refderive/testdata/techdocs-395.md` (trimmed
`cncf/techdocs#395`) yields `hivecommons/docs`, `hivecommons/hivecommons.github.io` and
`hivecommons/hive`.

## Release candidates (hivecommons/hive#28730)

A workflow can declare a third kind of item next to issues and pull requests: the release
candidate, for workflows where the release itself is the work (Bluefin: the thing that is
tested, waits and is promoted is an image). `spec.candidates` says which tags or releases count
(glob patterns; an image digest a registry reports is a name like any other, so `sha256:*`
counts digests and the registry stays a source of its own, separate from the forge that holds
the code), carries the candidate rules — ordered, first match wins, over the same fact
vocabulary, whose `candidate.*` entries a candidate record carries — and names the promoted
state. A model with no `spec.candidates` (hive-default and every unedited copy of it) declares
none of this and behaves exactly as before.

A candidate is one record per image digest or tag, holding the change requests it contains
(which follows from the commits between two builds, not from generated release notes) and its
own test results, which count for the digest only if they name it. `stageengine.CandidateEngine`
keeps the records and derives each one's state under the repository's workflow; observing a new
digest ends every earlier candidate of the repository that is still open, promoted ones aside,
so a newer digest replaces a candidate that is still being tested and a new digest starts again
— results for one digest never count for another. A candidate is not a forge item, so it carries
no stage label and no numbered state; its states sit in the model's columns like any others and
are pinned by the conformance suite's release-candidate script, which runs for every shipped
workflow and adds a section only to the transcripts of workflows that declare candidates.

The ACMM cap: the hive promotes nothing by itself, at any level. The `candidate.promoted` fact
is the observed evidence that a person promoted the digest (the release or stable tag points at
it); nothing the hive does sets it. The compiler refuses a rule that reaches the promoted state
without that fact (`candidate-promotion-not-human`), and a transition into the promoted state
that no gate a human role releases. It also refuses a candidates section that names no tag or
release (`candidate-no-sources`), one with no rules (`candidate-no-rules`), a state that says it
is for candidates while the model declares no `spec.candidates`
(`candidate-not-declared`), a candidate rule that puts candidates in a state that is not one of
the candidate states (`candidate-not-candidate-state`), and a stage number on a candidate state
(`candidate-numbered-state`): a candidate is not a forge item, so no stage label can be written
to a digest.

Nothing feeds the engine live yet: the registry observer is a later step, like the live
post-merge sweep of [#28725](https://github.com/hivecommons/hive/issues/28725), so the records
live for the engine's lifetime and the conformance scenarios are the proof.

## Label GC and model commands (RFC phase 4, follow-up)

Two of the phase-4 backend gaps close here: stale model labels are now reclaimed, and a bound
model's `replies` reach the human gate as commands.

### Label garbage collection on unbind / rebind

`ensureStageLabels` already provisions a bound model's `LabelDefs` after the built-in family. It
now also remembers what it provisioned and reconciles on change
(`automerge_stage_labels_gc.go`):

- **Record.** After each provisioning pass the engine writes one JSON record per repository,
  `workflows/provisioned/<owner>__<repo>.json` under `data.workflows_dir`
  (`workflowmodel.ProvisionedLabels{repo, model name@version, hash, labels[]}`, through the
  `workflowmodel.ProvisionedStore` interface the workflow store implements). The record is the
  hive's memory of which labels *it* created or adopted by recolouring for a model; a label the
  repository already had for its own reasons is never in it.
- **Diff.** When the profile hash differs from the record's — a rebind, a new version of the bound
  model, or an unbind (lookup returns nil or hive-default) — the engine computes
  `previous − current` model labels. A rebind to a model that is missing or does not compile is
  not a diff: the repository is stopped instead, the reconcile is skipped, and the previous
  workflow's labels stay until the model is fixed or the repository is unbound.
- **Delete, only when safe.** A stale label is deleted only if it is in the record, is not in the
  built-in family (`stagelabels.LabelDefsFor` plus the retired spellings in `stagelabels.Renames`),
  and no open issue or PR wears it (one `label:"x" is:open` search per label; a failed search keeps
  the label and logs it). Anything kept stays in the record so the next pass retries it. Every
  deletion is audited as `workflow_label_removed` with the repository, label and the model key it
  belonged to.
- **Owner.** The record names, per label, the workflow (`name@version`) that provisioned it
  (`ProvisionedLabels.Owners`; a record written before it attributes every label to its own
  model). A label kept past a rebinding stays the previous workflow's, so its clean-up follows
  that workflow's `label_gc` and its deletion is audited under that workflow's key, never the
  workflow bound now ([#28680](https://github.com/hivecommons/hive/issues/28680)).
- **Knob.** `workflow.label_gc` (`WorkflowConfig.LabelGC`, default `true`), or the owning
  workflow's `workflow.per_workflow.<name>.label_gc`. `false` keeps every
  label and logs what would have gone; the record is still maintained, so turning it back on
  reclaims what accumulated. The knob is yaml-only (no Settings control; allowlisted in
  `settings_parity_allowlist.txt`).
- **Zero change for unbound repositories.** With no `ProvisionedStore` wired, or for a repository
  that was never bound, nothing is remembered and nothing is deleted; the pre-P4 path is unchanged
  and its tests are byte-identical.

### The switch is an emergency stop

[#28680](https://github.com/hivecommons/hive/issues/28680). Binding a repository turns its
workflow on for that repository. `workflow.enabled` (`WorkflowConfig.Enabled`, a `*bool` read
through `IsEnabled`) stays only as the hive-wide emergency stop: an explicit `false` stops every
bound workflow at once and the built-in engine derives their stages, as before a binding.

- **Missing means on, except where it meant off.** Before #28680 a missing key meant off. A hive
  whose config has bindings, or `unbound_path: false`, and no value is pinned to an explicit
  `false` on load (`Config.PinWorkflowEnabled`, logged once) and saved that way, so the upgrade
  turns nothing on that was off. The Workflows page shows the stop on, and an owner lifts it there.
- **Binding writes true.** `SetWorkflowBinding` writes `enabled: true` on a hive with no value, so
  a binding made after the upgrade is not mistaken at the next load for one made while the switch
  was off. It never lifts an explicit `false`: binding under the stop records the binding only.
- **Per-workflow settings.** `workflow.per_workflow.<name>` sets `label_gc`, `sticky_label_removal`,
  `follow_up_actions` and `handoff_retry` for one workflow (keyed by the bound model's name, without
  `@version`); a setting left out, and each `handoff_retry` field left out, takes the hive's value. `GET
  /api/workflows` lists what each bound or configured workflow runs with as `per_workflow`.
- **Roll back.** Setting `workflow.enabled` by hand works as it did: `false` stops, `true` runs.

### Sticky label removal

A bound model's whose-turn labels (`labels.entries` bound to a state) are kept in step with the item
by the stage reconciler, so a label a maintainer removes would come back on the next pass. With
`workflow.sticky_label_removal` (default `true`; `WorkflowConfig.StickyLabelRemoval`) the hive
leaves it off.

- **Detection.** After each pass the reconciler remembers which of the state's model labels were on
  the item and under which *fingerprint* (head SHA, model state, stage, open/merged/draft). A label
  that was there and is missing from a later read, with no hive write in between, was removed by
  someone else, so it is recorded as a suppression keyed by (item, label). Facts read before the
  hive's own last write are ignored, and labels the hive removes itself are never remembered as
  expected, so they never suppress.
- **Who, when, state, head.** Each record keeps the time (`removed_at`), the workflow state and
  head SHA the removal was bound to (mirrored out of the fingerprint), and who took the label off.
  The reconciler compares label reads, which cannot tell a maintainer's removal from a bot's, so
  when it records a new removal it reads the item's timeline for the newest `unlabeled` event for
  that label and stores its actor: `removed_by` is the login when a person removed the label, and
  `removed_by_bot` marks an automation actor (a `[bot]` account, including the hive's own App)
  with no `removed_by`. An unreadable timeline or an unresolved actor leaves the removal recorded
  with neither field, never failing the pass. The read uses the sweeps' existing GitHub client and
  permissions.
- **Effect.** While the fingerprint is unchanged the label is left out of what the reconciler
  writes. Stage labels (`stage/*`), roles, gates and labels the model does not bind to a state are
  unaffected. A person putting the label back clears the suppression.
- **Per workflow.** `workflow.per_workflow.<name>.sticky_label_removal` sets it for the items one
  workflow derives; a workflow with no entry takes the hive's value
  ([#28680](https://github.com/hivecommons/hive/issues/28680)). An item whose workflow has it off
  forgets its own suppressions only.
- **Clears** when the head SHA or the model state changes, the item is merged, or the setting is
  turned off (turning it off forgets the suppressions of every item it applies to). `workflow.sticky_label_removal` is a
  boolean with no mode: a state change and a new commit each clear the override, whichever happens
  first.
- **Persistence.** Suppressions live in `sticky-label-removals.json` under the workflows data root
  (`data.workflows_dir`, `HIVE_WORKFLOWS_DATA_DIR`), survive restarts, and an item untouched for 30
  days is dropped.
- **Settings.** Settings → Repos, under the first bound repository's workflow row; owners only,
  `PUT /api/workflows/sticky-label-removal {enabled}`, applied on the next pass with no restart.

### Model replies as human-gate commands

A model's `replies[state]` lists the verbs a human may answer the gate with. They now flow through
three places, all for a repository bound to a non-default model only:

- **Lookup.** `Profile.RepliesForNumber(stage)` returns the verbs for the state at a stage number;
  `Profile.ReplyForNumber(stage, verb)` resolves one to a `ReplyEffect{Verb, From, To, Label}` —
  the transition the model declares with that verb as its `on` event (if any), the target state,
  and the label `labels.entries` maps to that state (if any). `NormalizeReply` folds case, inner
  whitespace and a leading slash so "Approve Analysis", "approve  analysis" and "/approve analysis"
  are one verb.
- **Comments.** The `/hive` parser (`parseUnparkCommandFor`) tries the model's verbs first —
  multi-word, longest match wins, trailing punctuation trimmed, the rest of the line is the
  decision text — then the built-ins. With no verbs it *is* the old parser, so `/hive approve` on
  an unbound repository is exactly what it was. On a parked issue the sweep answers a model verb
  with `applyIssueModelReply`: the parking labels are cleared as for `/hive approve`
  (`approved-direction` added, `needs-human` lifted), the mapped label is applied when there is one
  (audited `hive_label_applied` with `reply=<verb>`), and one reply comment is posted that begins
  with the same `Decision:` sentence the decision history reads, then says what the model did
  ("moves the item from `a` to `b`; `label` applied" / "…the model maps no label to that state" /
  "is recorded; the model declares no transition for it"). Answered replies are idempotency
  watermarks like the built-ins. cmd/hive passes the stage engine's `WorkflowFor` to the un-park
  sweep so comments see the same binding the labeller does.
- **Dashboard.** The tracker payload's `workflows.repos[<repo>].replies` maps stage number →
  verbs (hive-default's block carries none). `stageTrackerHumanGateVerbs` appends them after the
  built-in verbs, deduped by label, as `wf:<verb>` actions; choosing one prompts for an optional
  note and POSTs `{"decision":"model-reply","reply":"<verb>","comment":…}` to
  `/api/repos/{repo}/items/{n}/decision`. The handler resolves the bound profile
  (`workflowProfileForRepo`), refuses unbound repositories and verbs the model does not offer at
  the item's state with 409, and otherwise runs the same `applyIssueModelReply`
  path, audited `repo_item_decision_model_reply`. On a pull request
  (`hivecommons/hive#28667`) the pill offers the verbs too and the handler records the
  reply where the item sits (`applyOperatorPRModelReply`): the mapped label is applied and one
  answer comment posted, no park label lifted — the same thing the comment path does for a
  `/hive <verb>` on a PR. A closed pull request is refused with 409 before any write.

### Known gaps (phase 4 follow-up)

- Model replies act on **parked issues** and on **pull requests at one of the model's states**.
  Un-parked issue states with replies are not answered — the reply needs a gate to answer.
- The pill offers model verbs only where it already shows a human gate; a model state with replies
  but no `needs-human` / needs-decision label on the item shows nothing extra.
- Label GC trusts the provisioned record: labels created by an earlier hive build (before the
  record existed) are adopted into the record on the next provisioning pass only while the model
  still declares them; labels a model dropped *before* this change shipped are never reclaimed
  automatically.

## Agent dispatch

A model's agent grants (`spec.agents`) say which profile may act in which states. The compiler
also resolves where the hive **hands an item to** a profile, and the compiled `Profile` carries
the result as `dispatch` (state id → `DispatchTarget`, `pkg/workflowmodel/dispatch.go`) next to
the grants themselves (`agents`).

**Where and when.** A grant may declare it:

```yaml
agents:
- profile: techdocs-verifier
  states: [drafting]
  produces: [comment]
  dispatch:
    states: [drafting]       # subset of states; [] = never dispatch automatically
    reply: /verify           # empty: once on entering the state
    instructions: Post the fact-check report as one PR comment.
```

Without a `dispatch` block the convention applies: the grant's **first** state is its entry
state. A profile that produces a pull request or a push is dispatched once on entering it. A
profile that produces neither (a verifier, a reviewer) is dispatched on the reply that releases
the gate out of its entry state into a non-terminal state, when the state declares that reply.
For the curated `cncf-techdocs-assessment` model this gives, with no new field:

| State | Profile | Trigger |
|-------|---------|---------|
| `accepted` (issue) | `techdocs-drafter` | on entry (`triage/accepted`, no covering PR) |
| `drafting` (PR) | `techdocs-verifier` | the reviewer's `/verify` |

Two profiles dispatched in one state, or a dispatch state outside the grant, refuse the compile
(`duplicate-dispatch`, `unknown-state`); a dispatch reply the state does not declare is a
`dispatch-reply-undeclared` warning. The built-in `hive-default` model never dispatches: its
grants describe the fleet that already runs it. A copy of it (`meta.source: built-in`,
`derivation.mode: builtin`) dispatches only from a grant with a `dispatch` block. The same holds
wherever a model carries one of those grants unchanged and without a `dispatch` block
(`workflowmodel.HiveDefaultAgents`), as every workflow the marketplace generates from a
repository's CI does: its issues are worked the way hive-default works them, including entries
published before the rule. Adding a `dispatch` block to such a grant, or editing it, makes it
live (hivecommons/hive#28697).

**Deliverable.** For a profile that produces a pull request, the target also names the
deliverable: the first pull-request state among the grant's later states, with the labels and
draft flag that state's first derivation rule requires (TechDocs: a draft PR labeled
`Docs analysis`, landing in `drafting`). The dispatch prompt asks for exactly that.

**Who fills a profile.** A model names roles; a hive names agents. `workflow.dispatch` maps one
to the other (`config.WorkflowDispatchAgent`), scoped to the workflow: the key is
`<workflow>/<profile>`, so two workflows with a profile of the same name each get their own
agent, prompt and off switch (hivecommons/hive#28666). A key with no `/` is the bare profile
name and applies to every workflow that has no `<workflow>/<profile>` entry of its own, so a
setting stored before the scoping keeps working:

```yaml
workflow:
  dispatch:
    enabled: true            # default; dispatch also needs workflow.enabled
    profiles:
      cncf-techdocs-assessment/techdocs-drafter:
        agent: writer        # default below
        prompt_template: ""  # default: the built-in prompt
      techdocs-verifier:     # bare name: every workflow without its own entry
        disabled: true       # never dispatch automatically
    handoff_retry:           # see Hand-off retries below
      max_attempts: 3        # hand-offs of one item and state in all, the first included
      cooldown_s: 1800       # wait before handing it back to the same agent; doubles per attempt
      max_cooldown_s: 14400  # the doubling stops here
```

An unset `agent` resolves to an enabled agent named after the profile, else the first enabled
agent (by name) whose role is `writer`, then `docs`, then `feature`, then the last resort
described under **Which agent fills a profile** below. A configured agent that does not exist,
is disabled, or may not do what the profile needs fills nothing: a typo never falls back to
another agent. Replica overlays are never chosen; the base agent is kicked.

**A grant describes a role; it grants a session nothing.** The model's `tools` and `produces`
say what the profile's work is (`AgentGrant`: "which agent profile may act in which states"),
and the compiler uses them to decide where a profile is dispatched and what its deliverable is.
They are not an authorization. A hive agent acts with the mode and capabilities its own config
gives it (`mode:` and `converse:` in the agent config, else the default for its name at the
hive's ACMM level), which the agent manager writes to the session's mode and capability files
and the write gates enforce: `hive-open-pr` and the push relay refuse an agent whose mode is not
push-capable (`Manager.AuthorizePROpen`, `AuthorizePushBranch`) or that the repository's
effective ACMM level does not allow (`Config.PRRepoPolicyRefusal`), and a comment needs
`ISSUES_ONLY` or the `converse` capability. Dispatch therefore **selects an agent that already
holds what the profile needs**; it never widens a session for the hand-off. Applying a scoped
grant to the kicked session was considered and rejected: mode is the hive owner's decision per
agent and per ACMM level, and a model imported from a marketplace must not be able to raise
it. The hand-off prompt says the same thing to the agent: the model's description of the role,
then the mode its own session runs in, and what to do if that does not cover the deliverable
(hivecommons/hive#18749).

**The dispatch pass** (`pkg/scheduler/workflow_dispatch.go`, `cmd/hive/workflow_dispatch.go`).
Every eval cycle, with `workflow.enabled` on:

- `scheduler.WithholdWorkflowOwned` removes every issue and pull request whose bound model
  hands its current state to a profile, and every item of a repository whose bound workflow is
  stopped, from the set the generic kicks (and manual kicks from the cache) are built from. This
  holds whatever `workflow.dispatch` says: the item is the profile's, and a stopped repository's
  items are not the generic lanes' to hand out under another workflow.
- With `workflow.dispatch.enabled` on, the owned items (the enumerated ones, plus the open
  drafts of repositories whose model dispatches a pull-request state: the enumeration leaves
  drafts out) are planned by `scheduler.PlanWorkflowDispatch`: the agent that fills the
  profile, the triggering reply for a reply-started profile (`github.LatestDispatchReply`: the
  newest unedited comment whose first line opens with the reply, by a human with write
  access; cached on the item's `updated_at`), and the idempotency key
  `<ref>|<workflow>|<profile>|<state>[|<comment id>]`. The workflow is part of the key
  (hivecommons/hive#28666): after a repository moves to another workflow, a hand-off the
  previous workflow made does not count as already made there; a new version of the same
  workflow keeps the key. Keys written before the workflow joined the key no longer match, so
  on upgrade an item still waiting in a dispatched state is handed off once more.
- An issue is claimed for that agent on the issue-claims ledger first (agent claim, 8 h); a
  claim someone else holds stops the hand-off. A pull request is not claimed.
- The kick goes ahead of the governor kicks (a lane takes one kick per pass). On delivery the
  key is written to `workflow-dispatch.json` under the workflow store root as a **pending**
  hand-off (`status: handed_off`) and a `workflow-dispatch` audit row is recorded; a failed or
  deferred kick frees the key for the next pass, and an in-flight mark lapses after 30 minutes.

**A delivered kick is not a started hand-off** (hivecommons/hive#18749,
`pkg/scheduler/workflow_dispatch_handoff.go`, `cmd/hive/workflow_dispatch_handoff.go`). An agent
can decline, or end its turn having done nothing, and a record that counted the delivery would
hide that for good. Each pass therefore reviews every pending record whose item is still in the
state it was handed off in (`scheduler.ReviewWorkflowHandoff`) against the deliverable the model
requires for that state:

| Profile | Deliverable seen when |
|---------|-----------------------|
| produces a pull request or a push | the item leaves the state (the pull request covers the issue); an item still in the state has none yet |
| reviews | the item's `updated_at` moves past the hand-off (its comment) |

A pending record whose item is missing from the dispatched items on three consecutive
passes that enumerated the repositories (`workflowHandoffLeftPasses`; one short enumeration
settles nothing) is settled as `started` (`scheduler.WorkflowHandoffLeftState`): the
deliverable landed or a person moved the item on. If the item later returns to the state (a discarded
draft) it is not handed off again on its own; that retry stays a person's choice.

The hand-off is recorded `not_started`, with the reason, when:

- the recorded agent may not do what the profile needs (a record written before the resolver
  checked that; see recovery below);
- the agent declined. Three signals, all read from the agent manager's status of the agent's
  most recent kick, and only when that kick is the hand-off: the kick-refusal flag the pane
  watcher raises on a model's refusal (the dashboard's `agent_declined`,
  `src/docs/kick-refusals.md`), a turn the kick-outcome classifier ended as a stand-down (the
  prompt asks an agent whose session cannot do the work to end on a `STAND DOWN` line with
  the reason), or as a question or a nothing-produced report;
- the agent's turn ended and the deliverable has not shown up within 15 minutes
  (`WorkflowHandoffGrace`: the pull-request relay opens the pull request after the turn, and
  the item is read from a cache). A later kick delivered to the agent also proves the turn
  ended;
- nothing is known about the turn (a restart forgets it) and 2 hours have passed
  (`WorkflowHandoffCeiling`).

A hand-off that was not started releases the issue claim its agent took, logs
`workflow dispatch: hand-off not started` with the reason, what the agent last showed
(`last_output`) and what comes next, and is no longer "done" (`WorkflowDispatchLog.DoneUnder`),
so the next pass plans it again (see **Hand-off retries** below). The retry's prompt names the
earlier agent and the reason. A hand-off to an agent that could never have done the work
counts as no attempt and does not exclude the agent, so it is picked once its mode allows.

**Recovery of records from before this was tracked.** A record with no `status` is a hand-off
whose kick landed and of which nothing more is known. It blocks re-planning as before until
the pass reviews it under the same rules. In particular a record for an agent that may not do
what the profile needs (an Accepted request "dispatched" to an advisory scanner) becomes
`not_started` on the first pass after the upgrade and the item is handed to the agent that
qualifies, with no owner action.

`GET /api/workflows` lists the not-started hand-offs whose item still waits under each
profile (`dispatch[].not_started`, each with `max_attempts`, `last_output`, `same_agent_retry_at` while
an automatic attempt is left, and `parked_at` once parked), and the tracker payload carries them per repository as
`workflows.repos[repo].handoffs` keyed by item number, so the workflow row on Settings → Repos
and the item's Activity Monitor row (`not started: <profile>` badge) both show them
(`Dependencies.WorkflowDispatchHandoffs`).

**A replayed reason is labelled with where it came from** (hivecommons/hive#18916). The ledger
keeps the last reason an agent gave, and the planner prints it on every pass while the item
waits, so the text can outlive the session that wrote it. Each record therefore stores
`reason_at` (when the reason was decided) and `reason_session` (the hand-off that decided it:
the agent and the delivery time, ids only). The `workflow dispatch: item not handed off` line
and the `not_started` entries carry `reason_at`, `reason_age` and `reason_session`, and a reason
is marked **stale** (`reason_stale` in the log, `stale` in the API) once a newer hand-off of the
same item exists under any key. A stale decline is history: the dashboard shows it as an earlier
hand-off's decline, the log line says `stale (not current)`, and it never counts as the item's
state now. A record written before provenance was kept shows its session as `unknown (before
provenance was recorded)` and takes its age from the time it was last reviewed.

**Which agent fills a profile.** `Config.ResolveWorkflowDispatch(workflow, profile, need,
manual)` is the one resolver (hivecommons/hive#18690); workflow is the bound model's name, and
the profile's settings are read from `workflow.dispatch.profiles.<workflow>/<profile>`,
falling back to the bare `workflow.dispatch.profiles.<profile>` when the workflow has no entry
of its own (hivecommons/hive#28666). Every step accepts only an enabled agent that may do
what the profile needs in the item's repository (hivecommons/hive#18749,
`pkg/config/workflow_dispatch_capability.go`): a target that produces a pull request or a push
needs a push-capable mode (`ISSUES_AND_PRS` or above) and the repository's ACMM level to allow
the agent, the same two checks the pull-request relay applies; a reviewing target needs
comment rights (`ISSUES_ONLY` or above, or `converse: true`). In order: the pin
`workflow.dispatch.profiles.<workflow>/<profile>.agent` (a pin that names no enabled agent, or
an agent that may not do what the profile needs, is a problem, never a fallback and never a
silent pick); an agent named after the profile; the first `writer`, `docs` or `feature` agent;
then the last resort, which needs the item (`need`), among the agents whose `repos:` scope
serves the item's repository (`AgentServesRepo`): for a target that produces a pull request or
a push the issue worker (`WorkflowDispatchIssueWorkerRole`, the `scanner` role, kept equal to
`classify.DefaultLane` by a test), for a reviewing target the `reviewer` role, and failing
that the first agent by name that qualifies. On a hive whose scanner runs `ADVISORY` and
whose `quality` agent runs `ISSUES_AND_PRS`, the drafter is `quality`. The result carries
`Agent`, `Source` and the agent's `Mode`, or `Problem`: one sentence saying why nothing fills
the profile. When no agent may do the work it reads
`no agent on this hive may open pull requests in <repo>; agents are advisory-only`.
`Config.WorkflowDispatchCandidates(need)` lists every pinnable agent with its mode and whether
it qualifies, and why not; `GET /api/workflows` carries it per profile (`candidates`) so the
picker lists the agents that do not qualify as unpickable, with the reason. The pass logs it
with the profile; `GET /api/workflows` lists it per bound repository and profile (`dispatch`,
with the pickable `agents` and the `workflow` each profile belongs to) for the workflow row on
Settings → Repos, whose picker saves the pin through
`PUT /api/workflows/dispatch/profiles {workflow, profile, agent}`
(`Config.SetWorkflowDispatchAgent`); and the tracker's dispatch block carries `agent` /
`problem` so the row wears a `no agent for <profile>` badge (`stageTrackerWorkflowGapHtml`).

**Send to a profile.** The tracker payload's `workflows.repos[repo].dispatch` maps a stage
number to `{profile, state, kinds, reply, agent, problem}`; a row in such a state offers the owner **Send to *profile*** in its ⋯ menu (`stageTrackerWorkflowDispatchAction`), which posts
`POST /api/workflows/dispatch {repo, number}`. cmd/hive's `WorkflowDispatchPrepare` reads the
item fresh (`github.WorkflowDispatchForRef`), resolves the agent with the manual form of
`Config.ResolveWorkflowDispatch` (a profile `disabled` for automatic dispatch still
resolves; when nothing fills it the error gives the reason and names the picker), claims an issue first and renders the prompt; the handler kicks the agent and, once
the kick lands, records the hand-off under the automatic key, so the pass does not repeat it.

The built-in prompt names the item, model, state and trigger, the state's guidance
(`dispatch.instructions`, waiting reasons, column hint), the role as the model describes it
(the grant's tools and outputs, stated as a description that grants the session nothing), the
mode the kicked agent's own session runs in and what that lets it do, how to decline when the
session cannot do the work, and the deliverable: for a PR-producing profile a (draft) pull request labeled with
the deliverable state's labels plus the item's stateless model labels, `hive-open-pr --issues
N` and `Refs #N`; for a reviewing profile one comment on the item. Gate labels (`GuardedLabels`)
are never to be applied. `prompt_template` replaces it; placeholders: `${REF}`, `${REPO}`,
`${NUMBER}`, `${TITLE}`, `${URL}`, `${KIND}`, `${MODEL}`, `${STATE}`, `${STATE_LABEL}`,
`${PROFILE}`, `${AGENT}`, `${AGENT_MODE}`, `${TRIGGER}`, `${INSTRUCTIONS}`, `${DELIVERABLE}`.

### Hand-off retries

`workflow.dispatch.handoff_retry` (hivecommons/hive#20877,
`config.WorkflowHandoffRetryConfig`, `scheduler.WorkflowHandoffRetryPolicy`) bounds how often a
hand-off that was not started is made again. Every field is optional; zero takes the default.

| Key | Default | Bound | Meaning |
|-----|---------|-------|---------|
| `max_attempts` | 3 | 10 | Hand-offs of one item and state in all, the first included |
| `cooldown_s` | 1800 (30 minutes) | 7 days | Wait before handing the item back to the same agent, counted from when the hand-off was found not started. It doubles with every attempt already made |
| `max_cooldown_s` | 14400 (4 hours) | 7 days | The doubled wait stops here |

The owner edits them on Settings → Repos, in the **Hand-off retries** row under the workflow
dispatch profiles (shown once, under the first bound repository whose model hands items to a
profile), saved through `PUT /api/workflows/dispatch/retry`; `GET /api/workflows` carries the
configured, effective, default and largest values as `handoff_retry`. The next pass reads the
live config.

One workflow can set its own under `workflow.per_workflow.<name>.handoff_retry`
([#28680](https://github.com/hivecommons/hive/issues/28680), `Config.WorkflowHandoffRetryFor`):
each field it sets replaces the hive's, each one it leaves out takes the hive's. The pass reads
the workflow from the hand-off's key (`scheduler.WorkflowDispatchKeyWorkflow`), so a record
written before the key named its workflow follows the hive's values. The Settings row edits the
hive's values only; `GET /api/workflows` lists each workflow's in `per_workflow`.

The pass plans a not-started hand-off again as follows:

1. A **different** agent that qualifies (`WorkflowDispatchNeed.Exclude` names the agents that
   already tried) gets it at once.
2. When no other agent qualifies (a hive where only `quality` may open pull requests in the
   repository, as on cncf/techdocs#335), it goes back to the agent the profile resolves to,
   once the cooldown has passed (`WorkflowHandoffRetryPolicy.SameAgentRetryAt`). It does not
   while that agent is paused or gated (`Eligible`), nor while the item carries a hold label or
   `needs-human`. Until then the `item not handed off` line carries `same_agent_retry` with the
   time it is due. The prompt tells the agent it was handed the item before and what the last
   turn ended on.
3. When `max_attempts` hand-offs were not started (`WorkflowDispatchEntry.Exhausted`), the item
   is **parked** for a person: the pass labels it `needs-human` (the hive's existing park label,
   which every lane already leaves alone) and posts **one** comment
   (`scheduler.WorkflowHandoffParkComment`) with the number of hand-offs, the agents, the last
   reason, what the agent last showed, and how to resend. The record keeps `parked_at`, so the
   comment is posted once per run of attempts; a park that failed (a GitHub error) is tried
   again on the next pass, and at most five items are parked per pass. No comment is posted
   per attempt.

**Send to *profile*** starts the count over: the owner's send is recorded as attempt 1 under the
same key the governor's pass uses (hivecommons/hive#18902), and when the item was parked the
`needs-human` label is removed once the kick lands. Removing the label by hand does not resend
the item.

**Why the agent did not start it.** When a kicked turn ends, the agent manager keeps the last
eight lines the agent showed, without CLI chrome or the kick's own echo, masked by
`logscrub.RedactPaneTokens` and cut to 600 characters (`crux.KickOutcome.Tail`). A hand-off
found not started stores that excerpt, or the stand-down line when there is no excerpt, as
`last_output` on its record in `workflow-dispatch.json` (scrubbed again and bounded to 600
characters, `WorkflowHandoffLastOutputMaxRunes`). It appears on the `hand-off not started` and
`item parked` log lines, in `dispatch[].not_started[].last_output` on `GET /api/workflows`, on the
Settings → Repos line, and in the park comment.

## Ingest from cluster and from written specs (RFC phase 6)

Two more ways into a draft model, beside the repository ingest of phase 3a. Both end in the
same place — a `WorkflowModel` with `meta.provenance: ingested-unreviewed` that has been through
`Compile` — and both are owner-only, audited as `workflow_ingest`, and advertised by
`GET /api/workflows/ingest/capabilities` (`{cluster, clusterReason, contexts[], spec: {llm, model}}`)
so the Ingest view can grey out what the spoke cannot do.

### Tekton from a live cluster — `pkg/workflowmodel/ingest/cluster`

The hive has no Kubernetes client library; everything that talks to a cluster shells out to
`kubectl`, and this package does the same through a `Runner` seam (`Kubectl{Kubeconfig}` in
production, a table-driven fake in tests). `Fetch` runs
`kubectl [--context C] get <plural> -o json (-n NS | --all-namespaces) [-l SELECTOR]` for
`pipelines`, `tasks` and `pipelineruns` in `tekton.dev` and `eventlisteners`, `triggers`,
`triggertemplates` and `triggerbindings` in `triggers.tekton.dev`, keeps the newest
`RunsPerPipeline` runs per pipeline (default 3, max 20), serialises every object to YAML under
`cluster/<namespace>/<kind>/<name>.yaml` and hands that file set to the **existing** file-based
Tekton ingester. There is one Tekton parser; citations in the resulting model point at those
virtual paths.

Runs never become lifecycle elements. The last run per pipeline is reported in the response
(`runs[]: {pipeline, namespace, run, status, completed}`), recorded on the model as an
`observed` annotation (`workflow.hivecommons.dev/observed-run/<pipeline id>`) and as a
`CodeObservedRun` coverage finding — so a reviewer sees "this pipeline last Succeeded" without
the model claiming anything it did not read from a definition.

Failure modes map to explicit errors and statuses: no Tekton CRDs → `ErrNoCRD` (422), RBAC
denied → `ErrForbidden` (403), unknown context → `ErrNoContext` (404), no namespace and no
`allNamespaces` → `ErrNamespaceRequired` (400), no kubectl/kubeconfig on the spoke →
`ErrNoRunner` (422), caps exceeded → `ErrTooLarge` (413). Caps: 25 namespaces, 20 runs per
pipeline, 500 objects after run trimming, 8 MiB of YAML, 60 s per kubectl call.

```
POST /api/workflows/ingest/cluster {context?, namespace | allNamespaces, selector?, runsPerPipeline?, repository?, save?, name?}
→ {model, compiled, diagnostics, profile, files, pipelines, source: "cluster:<ctx>/<ns>", runs[], namespaces[], entry?}
```

### Written spec — `pkg/workflowmodel/ingest/spec`

Input is markdown or plain text up to 256 KiB — pasted, read from a repository's default branch
through the forge client, or fetched from an `https` URL on a public host (the contribute SSRF
guard applies). `Split` cuts it into heading-delimited sections with line ranges; a section's
reference is `spec:<heading>#L<start>-L<end>` and every citation in the output uses one.

**Stage 1 — deterministic, no LLM.** `Extract` reads numbered and bulleted step lists into
states in order; a small hint table maps words such as *triage*, *intake*, *request*, *review*,
*approve*, *merge*, *publish*, *deploy* onto column hints; *if / when / after / unless*
sentences within a step become transition guards; role nouns (*maintainer*, *reviewer*, *TOC*,
*author*, …) become roles, and a step that names a role becomes a gate released by it. The
skeleton always compiles: `Extract` is the fallback for everything below.

**Stage 2 — LLM refinement, optional.** When a model gateway is configured (the same reviewer
endpoint the owner-delegate decider and chat grounding use, through a `TurnRunner` with an
8 000-token completion budget) and the caller leaves `useLLM` on, `Ingest` prompts it with the
spec, the section references, the skeleton, a schema derived by reflection from the Go types,
the fact vocabulary and the compiler's refusal rules (`prompt.go`, `schema.go`), asking for one
Model JSON object. The answer is accepted only if it survives, in order:

1. `json.Unmarshal` with `DisallowUnknownFields` into `workflowmodel.Model`;
2. `Mark` — apiVersion/kind/name forced, `meta.version "1"`, `meta.source spec:<origin>`,
   `meta.provenance ingested-unreviewed`, **every** state, event and gate set to
   `origin: ingested` and `confidence: inferred`, every citation checked against the section
   references (unknown ones replaced by a whole-document reference and reported as
   `spec-llm-citation-replaced`), `pipelines`/`sources`/`agents` stripped;
3. `Compile`.

A failure at any step is fed back once (`MaxAttempts = 2`) as diagnostics appended to the
prompt; a second failure falls back to the skeleton and reports `spec-llm-fell-back`. When the
gateway's answer is used, the model carries the annotation
`workflow.hivecommons.dev/llm-assisted: "LLM-assisted (model <id>)"` so the editor can show it.

The boundary this keeps: **the LLM is consulted only here, only to draft, and only through the
`Completer` seam of this package**. Nothing in derivation, compile, the engine or the other
ingesters imports a gateway. Its output cannot carry `confidence: confirmed`, cannot cite
anything but the spec, cannot add pipelines, and cannot bypass the compiler; the worst it can do
is be ignored.

```
POST /api/workflows/ingest/spec {text | repo+path | url, useLLM?, repository?, save?, name?}
→ {model, compiled, diagnostics, profile, source: "spec:<origin>", llm: {used, model, attempts, accepted, error?}, sections[], entry?}
```

`useLLM` defaults to "a gateway is configured"; asking for it without one is a 422 rather than a
silent deterministic run.

### Ingest view

`static-src/js/config-workflows-ingest-sources.js` appends two collapsible panels to the Ingest
view through one guarded hook at the end of `renderWorkflowIngest`: *From a cluster* (context
from the capabilities route's list or a text field, namespace, selector, all-namespaces, the
observed-run list) and *From a written spec* (paste, URL or repository file; a *Use AI
assistance* checkbox rendered only when the spoke reports a gateway; the LLM note and section
list in the result). Both reuse the repository ingest's result block, diagnostics and diagram.

## Bundles and marketplace (RFC phase 7)

Phase 7 lets a model leave the hive it was authored on. Three pieces: a signed
**bundle** format (`pkg/workflowmodel/bundle`), an immutable **catalogue** on the
hub (`pkg/hub/marketplace*.go`), and the spoke's **import / publish / browse**
surface (`pkg/dashboard/api_workflows_marketplace.go`, Settings → Workflows →
Marketplace).

### Bundle — `pkg/workflowmodel/bundle`

```
{ apiVersion: "workflow.hivecommons.dev/v1alpha1-bundle", kind: "WorkflowBundle",
  model: <Model>, profile: <compiled Profile>, hash: <sha256>, createdAt, createdBy, tier }
```

- `Export(m, by, now)` compiles the model and refuses on compile errors; the hash is
  `CanonicalHash(m)` — sha256 of the model's canonical JSON (sorted keys, no
  insignificant whitespace, `apiVersion/kind/metadata/spec` only).
- `Encode`/`Decode` are canonical and strict (`DisallowUnknownFields`); the bundle
  bytes themselves are deterministic so a store can compare them byte-for-byte.
- `Verify(b)` recomputes the hash **and recompiles the model locally**, comparing the
  result structurally with the published profile. The comparison is one-directional,
  so it stays compatible across compiler versions: every field the published profile
  carries must match the local compile exactly — a changed value, an extra key, or a
  different list length is `ErrProfileMismatch` ("published profile does not match
  local compile") — while any key missing from the published profile is tolerated
  wherever it appears, at the profile root or nested in a column, state or rule, so
  a bundle published by an older hive (before `initial`, `agents` or `dispatch`
  existed) still verifies (#28696). A key deleted from a current profile is
  indistinguishable from an older publisher and is accepted; that costs no integrity
  because nothing downstream ever trusts a published profile: the receiving side
  always recompiles.
- Tiers are provenance for the catalogue: `built-in`, `curated`,
  `ingested-unreviewed`, `local`, `local-published`. `Export` derives the default tier
  from `spec.meta.provenance`.
- `IndexEntry`/`Index` are the shared wire types for the catalogue index (below) so the
  hub and spoke agree without the hub importing dashboard code.

### Hub catalogue — `pkg/hub/marketplace*.go`

Storage is a directory under the hub data dir:

```
/data/marketplace/
  workflows/<name>/<version>.bundle.json   immutable; refuse overwrite of name@version
  index.json                               derived; rebuilt from the bundles if missing
  refresh/<owner>__<repo>.json             last ingest run per repository
  last-refresh.json                        summary of the last completed run
```

Entries are keyed `name@version` plus hash. Publishing the identical bundle again is a
no-op (`200`); different content under an existing key is `409`. The index carries
`{name, version, hash, tier, description, source, states, columns, publishedAt,
publishedBy, sourceSHA?, newerIngestAvailable}`. `ETag` is the sha256 of the index bytes.

Routes (see [hub-server.md](../api-reference/hub-server.md)):

| Route | Who | Notes |
|---|---|---|
| `GET /api/marketplace/workflows` | public | index; `If-None-Match` → `304` |
| `GET /api/marketplace/workflows/{name}/{version}/bundle` | public | one bundle, `Cache-Control: immutable` |
| `POST /api/marketplace/workflows` | spoke bearer or hub admin | publish; hub re-verifies |
| `POST /api/marketplace/refresh[?repo=]` | spoke bearer or hub admin | on-demand ingest; spokes rate-limited (`429`) |
| `GET /api/marketplace/status[?verbose=1]` | public (`verbose`: spoke bearer or hub admin) | last refresh, counts by tier, failing repos with their errors; `verbose` adds pending repos |

**Who may publish what.** A spoke authenticates with its heartbeat bearer bound to the
`X-Hive-ID` header (the same per-hive key the heartbeat and NPS lanes verify) and may
assert `local`/`local-published` (normalised to `local-published`) or
`ingested-unreviewed`. `curated` and `built-in` require a hub-admin session with
same-origin CSRF evidence. The hub never stores a bundle it did not itself `Verify`.

**Curated seeding.** Reviewed models ship with the hub binary under
`pkg/hub/marketplace/curated/*.yaml` (`go:embed`; loader `curated.Load`). On startup —
before any ingest, and without a GitHub token — and again at the start of every refresh
run, `seedCuratedModels` decodes each file strictly (unknown fields refused), checks the
curated invariants (`spec.meta.provenance: curated`, a `spec.meta.version`, zero
`inferred` elements), compiles it through `bundle.Export`, sets `Tier=curated` and
`Publish`es it when that `name@version` is absent. A file that fails any step is logged
(`marketplace: curated model refused` / `does not compile` / `not published`) and
skipped; the rest of the catalogue still seeds and the error appears in the run's
`errors` as `curated: …`. Seeded keys are reported in `lastRefresh.curated`, not
`published`. Entries are immutable: re-running is a no-op, and editing a file without
bumping its version is a `409` conflict at seed time, so **a new version is a new file**
(`cncf-techdocs-assessment.yaml` carries `curated-2026.11.1`; the next revision is a
second file with `curated-2026.12.1` or similar — the catalogue keeps both and the spoke
pins what it imported). To add a curated model: write the YAML (start from
`ingest.Lifecycle` + `spec.Ingest` output, confirm every inferred element, cite the
source document in `workflow.hivecommons.dev/source*` annotations and the element
`citations`), drop it in that directory, and add rules-evaluator cases to
`curated_test.go` — `TestLoadEmbedded` already refuses anything that does not compile
clean. The first curated model is the CNCF TechDocs assessment,
[docs/workflows/techdocs-assessment.md](../workflows/techdocs-assessment.md).

**Refresh.** The corpus is the CNCF survey list, now embedded as
`pkg/workflowmodel/ingest/corpus` (`corpus.json`, 262 projects / 299 repositories;
`cmd/workflow-survey` falls back to it when no `projects.json` is given) plus the
operator-added non-landscape list `extra.json` in the same package (`{"name",
"category", "repos", "why"}` per entry; `cncf/techdocs` is there so its
`ingested-unreviewed` version exists next to the curated one) plus
`HIVE_HUB_MARKETPLACE_EXTRA_REPOS`. For each repository the hub fetches the default-branch
tarball through its GitHub identity and streams it (`ingest.ReadTarball`): only the paths
`ingest.ReadTree` would select are kept (per file ≤ 1 MiB, ≤ 32 MiB in total), everything
else is discarded as it streams, so a monorepo's source size never matters. It then
records `{format, sourceSHA, filesHash, files, checkedAt}`. Unchanged hash → no-op. Changed →
`ingest.Lifecycle` → `bundle.Export` → publish as `ingested-YYYYMMDD.N`, tier
`ingested-unreviewed`, with the source SHA in an annotation. Curated versions are never
touched; `marketplaceNormaliseIndex` flags a curated entry `newerIngestAvailable` when a
later ingest of the same name exists. The crawl is sequential in sorted repository order
with a short pause between repositories, logs progress every 25, honours
`X-RateLimit-Remaining`/`Reset` and sleeps on a `403`/`429` with `Retry-After` (secondary
limits). It runs nightly at `HIVE_HUB_MARKETPLACE_REFRESH_SCHEDULE` (HH:MM UTC, default
`03:00`, empty disables) and on demand. `HIVE_HUB_MARKETPLACE_DISABLED` turns the routes off
(`404`).

**Seeding is resumable.** Each repository's record is persisted as the crawl goes, so a
run interrupted by a hub restart (releases roll several times a day) loses nothing. At
start, after a short delay and when a GitHub token is present, the hub ingests every corpus
repository that is *due*: no record, a record older than the nightly interval (24 h) or in
an older `format`, or an error older than one hour. A hub that restarts repeatedly
therefore only re-crawls what is missing instead of hammering GitHub, and a catalogue that
seeded one entry before a roll fills in on the next boot. Bumping
`marketplaceRecordFormat` forces a full re-ingest when the ingest itself changes (format 2:
tarball extraction recognises git's `pax_global_header`, without which the wrapped
directory was not detected and almost every repository read as having no pipeline files).
The last run's summary is persisted (`last-refresh.json`) so `status.lastRefresh` survives a
restart.

**Refresh auth.** `POST /api/marketplace/refresh` takes the same credentials as publish: a
hub-admin session (same-origin CSRF evidence) or a registered spoke's heartbeat bearer +
`X-Hive-ID`, so a hive owner's **Refresh catalogue** button works through the spoke proxy.
Spokes are rate-limited across all hives — one full run per hour, ten `?repo=` runs per
minute — and get `429` with `Retry-After`; admins are not limited. A run already in flight
is `409`. The spoke relays the hub's `401/403` as `403`, keeps `429`/`409`, and maps other
failures to `502`, always with the hub's message in the body.

### Spoke — import, publish, browse

Config (`hive.yaml`):

```yaml
workflow:
  marketplace:
    enabled: true          # default true; false hides the tab and 404s the routes
    url: ""                # default: hub.url
    refresh_interval: 15m  # how long the spoke trusts its cached index before revalidating
```

Routes (`pkg/dashboard/api_workflows_marketplace.go`):

- `GET /api/workflows/{name}/{version}/bundle` — export a stored model as a bundle (any role).
- `POST /api/workflows/import` (owner) — body is a bundle; `Verify` → recompile → `store.Save`
  pinned to the bundle's version when free, else the next free version; `201 {entry,
  verified:true, assumptions[]}` where `assumptions` carries one warning per lineage assumption
  the hive's forge does not report ([#28760](https://github.com/hivecommons/hive/issues/28760))
  and one `stream-merge-method-unavailable` warning per stream whose merge method that forge
  does not offer ([#28729](https://github.com/hivecommons/hive/issues/28729));
  `422` when verification fails. Audit `workflow_import`.
- `GET /api/marketplace/workflows` — proxy to the hub with `If-None-Match`; response
  `{index, stale, etag, fetchedAt, error?}`. Hub unreachable → `502` with the cached index
  and `stale:true` so the UI can still render.
- `POST /api/marketplace/workflows/{name}/{version}/import` (owner) — fetch the bundle from
  the hub and import as above. Audit `workflow_import`.
- `POST /api/marketplace/workflows/publish {name, version}` (owner) — export and POST to
  the hub with the spoke's heartbeat credential; `201 {published, hash, tier}`. Audit
  `workflow_publish`.
- `POST /api/marketplace/refresh[?repo=]` (owner) — forwards to the hub with the spoke's
  heartbeat credential; the hub's `429` (rate limit, with `Retry-After`) and `409` (run in
  progress) pass through with its message, `401/403` → `403`. Audit
  `workflow_marketplace_refresh`.

Imported models are pinned `name@version`; a newer catalogue version is a new library entry
and **bindings never move automatically** — rebinding stays an explicit act on Settings →
Repos. Built-in names cannot be imported over.

UI: Settings → Workflows → **Marketplace** (`config-workflows-marketplace.js`) lists the
catalogue with tier badges, search, a tier filter, the `newer ingest available` flag,
**Import** (→ verified, compiled, library
entry opened), **Reload**, and for owners **Refresh catalogue**; library rows and the detail
view gain **Publish** (confirmed via `hiveConfirm`). A stale banner shows when the proxy
served cached data.

### Known gaps (phase 7)

- ~~`adoption`, `ratings`, `benchmarks` are reserved and empty; nothing collects them yet.~~
  Decided (#28314, option C): the reserved fields and the placeholder Adoption/Rating
  columns are dropped, and the marketplace is **catalogue-only by design**. Curation
  (the `curated` tier, `pkg/hub/marketplace/curated/`) is the quality signal; the hub
  collects no adoption, rating or benchmark metadata. Collecting adoption would mean
  spokes reporting what operators run to the hub, which needs operator consent first —
  reopen only if the marketplace gains real use that asks for it.
- Hub-side marketplace settings are environment variables, not hub YAML.
- The hub logs publishes/refreshes through its structured logger; it has no audit store.
- Ingest versions are per-day sequence numbers, not semantic; curation (promoting an ingest
  to `curated`) is a manual admin publish of a reviewed model or a new file under
  `pkg/hub/marketplace/curated/`.
