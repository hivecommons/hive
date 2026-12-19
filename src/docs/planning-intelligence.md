# Planning Intelligence

**Planning intelligence** turns a big, vague GitHub issue into an ordered,
reviewable plan of small sub-tasks — and gates that plan behind a human approval
before any agent starts work. It is how Hive handles work that is too large for a
single agent kick: instead of one agent thrashing on an epic, the **architect**
lane decomposes it into a DAG of child beads, a human reviews the plan, and only
then are the children released to the fleet.

The feature has four moving parts:

1. **Decompose** — the architect breaks an epic into ordered, dependency-linked,
   execution-tagged sub-tasks (child beads).
2. **Plan-review gate** — a decomposed plan starts as a **draft**; its children
   are withheld from `Ready()` (no agent can claim them) until a human approves.
3. **Stall-replan** — if an approved plan stops progressing, the governor
   re-kicks the architect to revise the unfinished work, bounded by a replan cap.
   Each replan records a fingerprint of the plan (its unfinished children and
   their states); if the next scan finds the same fingerprint, the replan produced
   no new plan and the lane escalates to a human at once instead of spending the
   rest of the cap on identical kicks.
4. **The issue entry point** (this page's focus) — how a GitHub issue *becomes*
   an epic to plan, by label or by a dashboard click.

## Planning a GitHub issue

There are now two explicit labels, plus two dashboard buttons:

- **`hive-plan`** — break this issue down into a reviewable plan (Gate 2 only).
  This is the same flow as the dashboard **📋 Plan** button.
- **`hive-design`** — run the design gate first (Gate 1), then break down only
  after a human approves the design. The dashboard **📐 Design** button is
  owner-gated because it applies this label with the hive's GitHub credentials.
- **`design-approved`** — a human approval signal for Gate 1 after a design has
  been requested/posted. Applying this label (or clicking **Approve design** in
  the dashboard as an owner) lets the next eval cycle proceed to breakdown.

> ⚠️ **Default labels changed** in RFC hivecommons/hive#7993: the old implicit
> `plan` / `epic` defaults are no longer triggers. The defaults are
> `hive-plan`, `hive-design`, and `design-approved`. Configure aliases if your
> repository wants different labels.

Hive never auto-detects epics. A watched issue enters planning only when a
maintainer applies one of the configured labels or a user clicks a dashboard
button.

### 1. The `hive-plan` label or **📋 Plan** button

Add **`hive-plan`** to any issue in a watched repo, or click **📋 Plan** on the
issue pill. On the next eval cycle Hive:

- mints an **epic bead** from the issue (idempotently — labeling the same issue
  twice never creates a second epic),
- marks it `plan_status=draft` and `decompose_pending`, so it shows up
  immediately in the dashboard as queued, and
- hands it to the architect to decompose.

The architect's kick prompt names the epic and issue URL, asks it to read the
issue, and write the task list to `$BD_DIR/plans/<epic-id>.plan` (the `plans/`
directory of the bead store that holds the epic), via a temp file and rename so
it appears whole. `$BD_DIR` is only in an agent's environment when that agent
has a configured `beads_dir` (see [env-vars.md](env-vars.md)); the prompt tells
an architect without it to run `bd decompose <epic-id> --plan <file>` instead,
so give the architect a `beads_dir` if you want the daemon to close the loop
on its own. Hive ingests that file on the next eval cycle once it has been
unmodified for `planning.PlanFileSettleAfter` (a file still settling, or dated
ahead of the daemon's clock, is logged as deferred each pass; one dated more
than `planning.PlanFileFutureSkewTolerance` ahead is read as settled rather
than waited on forever): it creates the child beads, clears
`decompose_pending`, and renames the file to `.plan.ingested`, so the plan
lands even if the architect never runs a command. Once the children exist,
the plan appears in the plan-review view for your approval.

**Rejected plans.** Ingested and rejected files are kept under `plans/` as a
record and are never pruned; delete them when you no longer need them. A file
that yields no tasks (or is empty, over 1 MiB, or not a regular file) is
renamed to `.plan.rejected` and the cause is recorded on the epic as
`decompose_failed_reason`; so is a plan with more than `planning.MaxPlanTasks`
tasks, since every child is a full rewrite of the store. The plan review panel
shows the reason at once; the plan list badge shows it once the epic is marked
stuck.

**Store write failures.** A store write that fails during the ingest is not
blamed on the plan: the children built before the failure are detached and
closed, the file stays in place and the next pass retries the whole plan. If
only the final write fails (clearing `decompose_pending` after the children
exist), the children stand and the file also stays in place: a daemon restart
before that write reaches disk reads the epic as an abandoned claim, rolls the
children back and rebuilds them from the file; otherwise the file is simply
left behind, and you can delete it once the plan shows in review.

**Links.** `plans/` and the plan files are opened without following symlinks.
A symlinked `plans/`, or a `plans/` whose mode the daemon cannot enforce, is
refused for the whole store: the refusal is logged and nothing in that store is
ingested that pass. A symlinked plan file, or one with more than one hard link,
fails only its own epic: it is rejected like any other unusable plan file, and
the store's other epics are still ingested.

**Claims.** Ingest only acts on epics still pending: one that already has
children only has its marker cleared, with or without a plan file; one without
children is materialized, and the switch out of pending is an atomic claim on
the epic decided against the store's current state, so a re-run or a
concurrent `bd decompose <epic-id> --plan <file>` never duplicates the
children. A claim older than `planning.DecomposeClaimStaleAfter` (its writer
died mid-way) is taken over by whichever reclaimer reaches it first: the next
ingest pass hands it back to pending, and a `bd decompose` or a dashboard
run-plan import of the epic takes it over directly (even while planning is
disallowed), so the epic is not left stuck. Either way, any children that
writer created after taking the claim are a fragment of the plan, so they are
detached and closed (tagged `plan_rolled_back_from`) while the reclaimer holds
the claim. Children older than the claim are kept; if none are left the whole
plan is materialized again, and if any are, the epic counts as already
decomposed (the ingest clears its marker, `bd decompose` exits with `already
has plan children`). If closing the fragment cannot be written to the store,
the abandoned claim is left in place and nothing is built on top of it: the
ingest logs the epic as deferred and retries next pass, and `bd decompose`
exits with the error.

**Visibility.** While a claim is held the epic still counts as queued in the
plan list and on the PLANNING tile, and the auto-approve sweep leaves its draft
alone; once the claim is stale the epic shows as stuck, so an epic whose claim
was abandoned while planning is disallowed (and the ingest does not run) is
still visible. The ingest pass also creates `plans/`, even when nothing is
pending, so it exists before any kick made from an eval cycle; an architect
kicked from the dashboard before a freshly upgraded hive has run its first
cycle can find it missing.

**When the prompt names `bd decompose`.** The prompt asks the architect to run
`bd decompose` only when it cannot use the file: for an epic whose ID cannot
name a file under `plans/` (an imported bead with a path separator in its ID;
the ingest logs that every pass), and when `$BD_DIR` is not set in its
environment. Otherwise it is told to write the file and not to run
`bd decompose` as well. Operators can still run it on a plan file to
materialize the children immediately; once the daemon has ingested an epic a
later `bd decompose` of it is refused (`decomposed_at` stays on the epic)
rather than building a second child set.

The label trigger does **not** kick the architect every cycle. A pending epic is
kicked once, then left alone for 30 minutes (`planning.DecomposeRekickAfter`)
before it may be kicked again, and after 3 kicks with no children
(`planning.DecomposeMaxAttempts`) it is marked **stuck** (`decompose_failed`),
with the reason in `decompose_failed_reason`: the rejected plan file, or that no
plan arrived.
Stuck plans show as **⚠** on the PLANNING tile and first in the plan list;
clicking **📋 Plan** on the issue again resets the budget and kicks immediately.

The label trigger is gated to ACMM **L5+** (where the architect is scheduled).
The dashboard button has the same L5+ gate and also runs ioscan on the submitted
issue body; at fail-closed levels, a critical injection finding returns HTTP 422
and records an audit event instead of sending the text to the architect.

### 2. Design gate (Gate 1): `hive-design` or **📐 Design**

For labeled epics that need architecture review before task breakdown, apply
**`hive-design`** or click **📐 Design** on the issue pill. Hive mints the same
epic bead, enters Gate 1, and asks the architect to post a design comment on the
GitHub issue — **not** to implement and **not** to decompose.

Design flow:

1. `hive-design` is present → the architect posts `## Design` as a new issue
   comment.
2. A human reviews the design in the issue thread or dashboard.
3. A human with triage applies **`design-approved`** (or an owner clicks
   **Approve design**, which applies that label) → Gate 1 is approved.
4. The normal breakdown/review gate (Gate 2) proceeds.

Revisions are label-driven: remove `hive-design`, discuss changes, then
re-apply it to request another design. Because the GitHub comment relay cannot
edit an existing comment, every revision is a **new** comment titled
`## Design (revision N)`; this is an intentional deviation from an edit-in-place
workflow. The default revision cap is 3. Past the cap the epic becomes
`design_status=needs_human`, shows as stuck in the dashboard, and waits for a
person to intervene.

Concurrency is capped too: at most 3 designs may be in `requested` at once by
default. Extra design-labeled epics stay `queued` until capacity opens, so a
large backlog label sweep does not monopolize the architect.

The dashboard surfaces Gate 1 state everywhere planning state appears: issue
chips use `✎`, the plan review modal shows design status and revision, and the
PLANNING tile's “Needs you” tooltip names designs waiting for approval or stuck
on the revision cap.

```yaml
planning:
  plan_from_label: true
  plan_labels: [hive-plan]
  design_labels: [hive-design]
  design_approved_label: design-approved
  max_design_revisions: 3
  max_concurrent_designs: 3
```

## The architect is a shared agent — and its pause is respected

Decomposition is driven by the **architect** agent, which is a *general-purpose*
lane with its own pre-existing job (RFCs, refactor and performance scans).
Decomposition is just one more thing it does, so:

> **If you have paused the architect, Hive does NOT auto-unpause it and does NOT
> silently drop your plan request.** The epic is minted and queued
> (`decompose_pending`), and it waits until you resume the architect.

When a plan is queued because the architect is paused, Hive tells you clearly —
in the **⧉ Plan** toast, and on the governor **PLANNING** tile:

> ⏸ Architect is paused — this plan won't be built until you resume the architect agent.

You paused it deliberately; this message makes sure you know that is *why*
nothing is happening, and points you at the fix. Resume the architect (or let its
cadence fire) and it writes a plan file for every queued plan on its next
cycle; the daemon's ingest then materializes the children and clears the
`decompose_pending` marker, and the normal plan-review flow takes over.

Everything here drives the architect through the same out-of-band kick path the
governor already uses (`SendKick` / `IsPaused`); it never touches the
agent-launch mutex.

## Reviewing and approving a plan

A decomposed epic is a **draft**: its child beads are hidden from `Ready()`, so no
agent can start the work yet. In the plan-review view you can:

- inspect the ordered children with their execution tags (`agent_suitable` /
  `human_required`) and dependency edges,
- **retag** or **remove** a child before approving,
- **approve** — releasing the children through `Ready()` so the fleet can claim
  them (every agent's `bd ready` also reads the architect store's approved
  `agent_suitable` children), or
- **reject** — returning the plan to draft (re-gating the children) so the
  architect can revise it.

Approval does two things. First it sets the epic's `plan_status` to `approved`,
which releases the children through `Ready()` **in the architect's own bead
store**. That alone is not enough: every agent has its own ledger, and `bd
ready` only reads the caller's store, so an architect-owned child is invisible
to a worker. The governor therefore runs a **plan-child routing sweep** each
eval cycle (hivecommons/hive#24362):

1. It re-gates copies whose origin plan left "approved" (reject or
   re-decompose): `plan_route` is cleared on the copy, which re-gates it
   fail-closed and writes a `plan_child_unrouted` audit record. The copy is
   closed — even mid-turn — so a rejected plan stops work outright. Closing is
   retried every cycle until it succeeds; only then are the origin child's
   `plan_routed_to` markers cleared, so a plan that is rejected and later
   re-approved can route the step again instead of leaving it permanently
   unclaimable.
2. It propagates completion: when a routed copy finishes in its target store
   (status `done` or `closed`), the sweep closes the ORIGIN child and writes a
   `plan_child_completed` audit record. This is what unblocks dependent steps —
   `depends_on` resolves only against the origin store, so without the
   propagation every dependent would stay blocked forever and the plan would
   stall after its first wave.
3. It draws candidates from `Ready("")` in each store — the all-actor call,
   because plan children are created with actor `architect`. `Ready` already
   applies the plan gate and dependency resolution, so a child is considered
   only when its epic is approved and every `depends_on` target is done or
   closed.
4. It keeps `agent_suitable`, not-yet-routed children.
5. It copies one child into an eligible worker's store. Eligible means a
   worker-role agent that is not paused or operator-stopped and has no turn in
   flight; the architect is never a target, and a target receives at most one
   claimable routed child at a time. Each route writes a `plan_child_routed`
   audit record naming the epic, child, copy and target agent.
6. The copy carries `plan_route=approved`, `parent_epic=<epic>`,
   `origin_bead=<child>` and `origin_store=<agent>`. `Ready()` honors
   `plan_route` only together with the origin link, so `bd ready --actor
   <target>` in the target's store claims the copy without a local epic, while
   a bare `plan_route`/`parent_epic` pair written through some other metadata
   path cannot release a gated child; the origin child is marked
   `plan_routed_to` so it is never routed twice.

`/api/plans` and `/api/plan/{id}` aggregate across stores through the
`origin_bead` link: each origin child is counted once, and its progress is read
from the routed copy, so a claimed or closed copy moves the plan from
`executing d/N` toward `done` without double-counting. If no eligible agent
exists, the child stays open and the sweep reports the deferred count each
cycle — nothing is silently dropped.

The sweep is on at ACMM L5+ (the levels that plan at all). Set
`planning.child_routing: false`, or the emergency env override
`HIVE_PLAN_CHILD_ROUTING=off`, to disable it. Draft plans are never routed:
`RoutePlanChild` refuses any child whose epic is not approved, and a draft
plan's children are still hidden from `Ready()`.

High-maturity ACMM packs may enable `plan_auto_approve`, which approves a decomposed draft plan during the eval cycle (Gate 2 off). ACMM L5 deliberately keeps Gate 2 on (`plan_auto_approve: false`); L6 enables auto-approval. Spek runs add an outer checkpoint policy: `runs.checkpoints.<stage>` governs run checkpoints, and an absent key still holds for a human. The ACMM pack's `plan_auto_approve` applies to label-planned epics and to run epics only when `runs.checkpoints.plan` is explicitly `false`; that run path records `auto` approval provenance with the ACMM level.

Each child row also shows **who is on it** and **where the work is**: the
task's `claimed_by` metadata and its PR link (`pr_url` metadata, or the bead's
`external_ref` when that is a PR URL). Agents and people record these with
`bd update <id> --claim --set-metadata claimed_by=<name>` and
`bd update <id> --set-metadata pr_url=<url>`; nothing is shown until they do.

### Seeing plan state from the issue itself

Once an issue has a plan, its pill in **PROJECTS** stops showing the
⧉ Plan button and shows a **state chip** instead — the same lifecycle the Plans
modal uses, compressed to fit next to the issue number:

| chip | state | meaning |
|------|-------|---------|
| `✎` | design / design_review | design queued or posted, waiting for approval |
| `✎⚠` | design_stuck | design revisions exhausted — needs a human |
| `⧗` | queued | accepted, waiting for the architect to break it into tasks |
| `⚠` | stuck | the architect exhausted its attempts, its last kick is over 12h old (`DecomposeStuckAfter`) with nothing built, or a materialization claim was abandoned (older than `DecomposeClaimStaleAfter`) — click to retry |
| `● N` | review | N tasks drafted, waiting for your approval |
| `▶ d/N` | executing | approved; d of N tasks done |
| `✓ N` | done | approved and every task closed |

Clicking the chip opens that plan's review view. The chip is driven by
`planning.issues` on the status payload (one entry per issue-sourced epic), so
it needs no extra fetch and updates with the governor cycle.

### Mirroring the plan onto the issue (opt-in)

People who never open the dashboard can still see the plan. With
`planning.mirror_to_issue: true`, **approving** a plan posts its task list as a
GitHub checklist comment on the epic's source issue — ticked for closed tasks,
with claimant and PR where known, and a `#plan=<epicId>` link back to the
dashboard review. The comment is a snapshot taken at approval (the beads remain
the source of truth) and is marked `<!-- hive-plan-mirror -->`. It is off by
default because it writes to the issue thread; a failed post is logged and
audited (`plan_mirror_failed`) but never fails the approval.

## The PLANNING governor tile

The governor's **PLANNING** metric summarizes plan state across all bead stores:

- **active** — epics that have been decomposed (draft or approved),
- **review** — drafts awaiting human approval,
- **queued** — issue-sourced epics not yet built by the architect
  (`decompose_pending`),
- **⚠N** — plans stuck: the architect's attempt budget ran out, its plan file
  was rejected, or a materialization was abandoned mid-way,
- and a **⏸** marker plus a warning tooltip when queued work is blocked on a
  paused architect.

The tile's tooltip also lists **which** plans are waiting on a person
(`planning.waiting_on_human`): one line per plan, including `● review`, `⚠ stuck`,
`✎ design`, or `✎ stuck`, with its `owner/repo#N` and title — so "what does the
hive need from me?" is answered on hover. The Plans modal lists the same items
first.

When there is no planning activity at all, the tile's tooltip nudges you toward
the feature: *click 📋 Plan on any issue, or add the `hive-plan` label on GitHub.*

## Configuration reference

```yaml
# Auto-plan issues carrying configured labels. Even when true it only fires at ACMM L5+.
planning:
  plan_from_label: true
  plan_labels: [hive-plan]
  design_labels: [hive-design]
  design_approved_label: design-approved
  max_design_revisions: 3
  max_concurrent_designs: 3
  # Post an approved plan's checklist on the source issue. Off by default.
  mirror_to_issue: true

# Tier-classification keywords (used to pick a model per issue) are config-driven
# and shown in the dashboard governor-config view. Empty/absent keeps the
# built-in defaults, so behavior is unchanged when unset.
classifier:
  backend: keywords # keywords (default) | jev
  jev:
    provider: openrouter
    model: typesafe/jev-1.13
    endpoint: ""          # optional; defaults to OpenRouter /systemone
    api_key_env: JEV_API_KEY # falls back to the configured openrouter gateway key
    min_confidence: 0.8
    timeout: 2s
    decisions: [lane, tier, triage]
  simple_keywords: [typo, i18n, rename, const, label, badge, tooltip, placeholder, aria, "alt text"]
  complex_signals: ["race condition", deadlock, "memory leak", performance, "api change"]

# Stall-replan lane (Phase 3): re-kicks the architect on stalled plans.
governor:
  replan:
    enabled: true
    interval_s: 1800        # scan cadence (default 30m)
    stall_threshold_s: 21600 # no child progress for 6h → stalled
    max_replans: 5          # cap for a plan that keeps changing without converging
```

A replan counts against `max_replans` only when it is actually worth another
architect kick. The lane stores `replan_fingerprint` on the epic at every replan:
a digest of the unfinished children (plan ref, title, state, bead ID). When the
next scan computes the same digest, nothing the architect can be asked twice
about has changed, so the lane raises the `replan-no-progress` escalation
immediately, with the unfinished-task count and the stall duration in the
message. That is usually one scan interval after the stalled plan was first
detected, not after the whole budget is burned. Any real movement (a child
starting or finishing, a new child, a re-titled task, a human re-plan) changes
the digest and the loop resumes normally, up to the cap.

`max_replans` therefore bounds only the case where each replan produces a
different plan that still does not converge: `max_replans × interval_s` is the
wall-clock budget (2.5h at the defaults). The dashboard alert
(`plan-stall-<epic>`) is reasserted every scan, with the stall duration frozen
at the first emission of the current action (it resets when the action changes
or the plan stops being stalled), and the out-of-band notification is sent once per action change, so a plan that
stays stuck does not page the operator every interval.

### Optional Jev typed-decision backend

Set `classifier.backend: jev` to ask TypeSafe AI's Jev model one batched
typed-decision question per issue for lane, tier, and run triage. Jev never
changes routing: keyword/label rules remain authoritative while Jev records
agree/disagree/fallback counters at `GET /api/classifier/stats`, keeps a bounded
set of recent disagreement examples, and proposes deterministic keyword edits
that operators can approve. Errors, missing keys, timeouts, disabled decisions,
and low-confidence answers count as fallback. With `provider: openrouter`, Hive
uses the configured `api_key_env` first and otherwise falls back to the connected
`openrouter` model-gateway key. Each request sends the issue's repository, number,
title, full body, labels, author, and `updated_at` to the configured provider,
including for private repositories — see
[Data sent to the provider](jev-smart-classifier.md#data-sent-to-the-provider).

The same rollout controls are discoverable in the spoke dashboard under
**Settings → Smart classifier**. The panel explains the lane/tier/triage
decisions and expected Jev cost (about `$0.00002` per issue, input tokens only),
checks whether OpenRouter is connected or `JEV_API_KEY` is present without ever
displaying a key, links to the existing OpenRouter connect flow, and saves
`classifier.backend`, `classifier.jev.min_confidence`, and
`classifier.jev.decisions` through the owner-gated config-save path. It also
shows live agree/disagree/fallback counters, recent disagreement examples,
suggested deterministic rule updates with **Apply** buttons, and estimated spend
from `GET /api/classifier/stats`.

For the full operator guide — concept, prerequisites, every config key/default,
cost, rollout, observability, and troubleshooting — see
[Jev smart classifier](jev-smart-classifier.md).

## Safety properties

- **Idempotent**: an issue maps to exactly one epic (keyed by a stable issue
  ref); the label trigger and repeated clicks never duplicate it.
- **Respects pause**: a paused architect queues plans, it is never force-resumed.
- **Gated**: draft-plan children are unclaimable until a human approves.
- **No launch-path mutex**: all architect interaction is via `SendKick`/`IsPaused`
  from the governor tick or an HTTP handler — never the agent-launch path.

## v6: design mode via Spektacular

On v6, when `runs.spektacular.enabled: true`, the `hive-design` path is a thin
adapter over Spektacular instead of a bespoke architect prompt. The label, the
📐 dashboard button, and `!runs design <owner/repo#n>` all start or resume the
same Spek `spec` campaign and link the epic bead with `run_key` plus
`design_via=spektacular` metadata. The plan chip and plan modal show “design via
Spektacular” and link back to the run.

The Spec checkpoint is Gate 1. Approving design from the dashboard or run
checkpoint applies the configured approval signal and advances the run to Plan;
approving inside a Spek/Jam surface mirrors the same `design-approved` signal
back to the work item. The bridge keys runs by the source-neutral work item ref,
so Jira and Linear items with string ids are admitted as `<repo>!<external-id>`
instead of being rejected as non-GitHub issues. Final Spec artifacts are posted
back through the work-source comment adapter and marked with their receipt digest
so runner retries do not duplicate comments.

`planning.design_requested_status` and `planning.design_approved_status` may be
set to source-native workflow states. Jira and Linear adapters only attempt a
status transition when their work-source `transitions` map is configured; labels
remain the default signal. When Spek is disabled, v6 falls back to the legacy
flow described above; v5 is unchanged.
