# RFC #25721: A consistent, predictable issue-to-merge stage ladder

Status: proposed. [#25721](https://github.com/hivecommons/hive/issues/25721)
remains the decision and tracking thread, per the
[RFC process](../src/docs/rfc-process.md). This record documents the stage ladder as it
ships on `v6` and specifies the contract that makes it consistent and
predictable. It adds, renames, merges and retires no stage label, and it
changes no gate, dwell, adoption or merge behaviour. Where a sentence says
**must**, it is a contract that either already holds in `src/pkg/stagelabels`
and its tests, or is filed as follow-up work this RFC links to.

The normative reference for every rule restated here is
[Stage labels: the pipeline state machine](../src/docs/labels-and-control-signals/stage-labels.md).
That page stays authoritative for behaviour; this RFC is the layer a reader
can hold in their head: for any item, **who owns it, and what one event moves
it forward.**

## Why

Operator request (2026-12-21): "i think your logic for issue->merge across
stages is a tangled mess and needs to be simplified and made much more
consistent and predictable." Earlier in the same session: "make it harder for
items to get stuck unless they need a human to approve merge or triage...
issue->merge should be as autonomous as it can be in L6."

Measured live on one managed hive's monitored repositories (2026-12-21), the
repositories carry **21 `stage/NNN-*` label objects**, and the tangle is
visible in the label set itself:

- two decision stages, `045-needs-decision` and `085-needs-decision`, both
  parking items for a human;
- two author-return stages, `071-needs-author` and `072-returned-to-contributor`,
  plus a retired `072-needs-author` spelling still present as a label object;
- two 090 spellings, `090-needs-human` (retired) and
  `090-ready-for-human-merge` (current);
- five labels that are derived conditions rather than decision points:
  `030`, `040`, `060`, `095`, `100`.

The live distribution the same day: 31 rows at `040-covered-by-pr` (a derived
condition, not a state anyone decides in), 20 open items with **no stage label
at all**, and 19 at `050-review-pending`.

The decision this RFC records: **keep the label set exactly as it is.** The
labels encode real distinctions (issue vs PR, author kind, adoption,
lane admission) that gates and dashboards already read. What is missing is
not fewer labels but a single-valued contract on top of them: one owner, one
entry predicate, one exit predicate per label; an explicit split between
states and derived markers; an authoritative side for every duplicate-meaning
pair; and invariants that a test can pin. That is what this document
specifies.

## Reading rules

These terms are used with fixed meanings throughout.

- **Owner.** The single party whose action moves the item out of the label:
  a hive agent role (scanner, review swarm, fixer, automerge lane), a
  clanker (a contributor's agent), or a human (maintainer, merger, author).
  "The hive" as an owner always names a lane or sweep, never the hive in
  general; where a clock or queue owns the move (soak, merge queue), the
  owner is that mechanism and the board says so.
- **Entry predicate.** One event, observable in the payload the sweep already
  fetched (labels, claim markers, PR references, verdicts, check digests,
  lane reasons), that puts the item in the label. If the entry needs two
  unrelated events, it is two labels' business, not one.
- **Exit predicate.** One event that takes the item out. Backward moves are
  recorded (transition history, one-line stage comment), never new labels.
- **State.** A label that is a decision point: someone owns the next move,
  and the exit is that owner's action. Items may wait in a state.
- **Derived/marker label.** A label whose presence is a *fact computed from
  other data* (a claim marker's `pr_started`, an open covering PR, a verdict
  on the head, a soak clock, lane admission). An item may wear one for a long
  time, but **nothing may rest in it as a decision point**: it never names an
  asked party, never gates a claim or a merge on its own, and its stall clock
  attributes to the underlying owner. The board renders it as progress, not
  as an ask. This is a narrower sense than the normative page's: there,
  "derived" also describes how the reconciler computes `015` and `018` from
  labels and titles instead of `010`. Those two are still decision points
  (states) in this RFC; only `030`, `040`, `060`, `095` and `100` are
  derived/marker labels here.
- **Retired spelling.** A label object that still exists in some repositories
  but that no current code writes; the engine renames it in place on the next
  write. The current spelling is authoritative for ownership; the retired
  object may not claim an item once the reconciler has seen it.

The design test, stated once and applied to every row below: *a reader can
say, for any item, who owns it and what one event moves it forward.* If a
row cannot answer both, the row is wrong, not the reader.

## The ladder

20 current labels (14 states, 1 bookkeeping stage, 5 derived/marker labels)
plus 2 retired spellings. `stage/005-excluded` shipped in v6.357.0
(2026-12-21, [#25731](https://github.com/hivecommons/hive/pull/25731)); the
21 objects counted above are the other 19 current labels plus the 2 retired
spellings.
Issue stages are `005`-`045`, PR stages `050`-`100`; the kinds are disjoint
and `stagelabels.Enforce` clamps every write to the item's kind.

| Label | Kind | Class | Owner |
|---|---|---|---|
| `stage/005-excluded` | issue | bookkeeping (off the ladder) | whoever lifts the reason it names (the holder, the blocker, the issue filter) |
| `stage/010-actionable` | issue | state | the hive's scanner (default claimant; any person, relay or agent may claim) |
| `stage/015-triage-needed` | issue | state | the triager (a maintainer's first look; any claim settles it) |
| `stage/017-possible-existing` | issue | state (park) | the issue author or a maintainer |
| `stage/018-open-for-discussion` | issue | state | the humans discussing it |
| `stage/020-claimed` | issue | state | the claimant |
| `stage/030-pr-in-progress` | issue | **derived** | the claimant (the fact: PR under way) |
| `stage/040-covered-by-pr` | issue | **derived** | the covering PR's author and its lane |
| `stage/045-needs-decision` | issue | state (human park) | an eligible maintainer |
| `stage/050-review-pending` | PR | state | the review swarm and CI |
| `stage/060-reviewed` | PR | **derived** | CI / the lane (the fact: verdict approve, gate pending) |
| `stage/070-fixing` | PR | state | the hive's fixer |
| `stage/071-needs-author` | PR | state | the human author |
| `stage/072-needs-author` | PR | retired spelling | - |
| `stage/072-returned-to-contributor` | PR | state | the contributor's clanker (adoption clock as backstop) |
| `stage/074-adopted-by-hive` | PR | state (ownership) | the hive (its fixer/scanner lanes) |
| `stage/080-awaiting-merge-admission` | PR | state | the automerge lane |
| `stage/085-needs-decision` | PR | state (human park) | a person, named by the reason |
| `stage/090-needs-human` | PR | retired spelling | - |
| `stage/090-ready-for-human-merge` | PR | state (human park) | a human merger |
| `stage/095-pre-merge-soak` | PR | **derived** | the lane's soak clock |
| `stage/100-merge-queue` | PR | **derived** | the merge queue / tide |

Terminal is no label: closed, merged or superseded items carry no stage.

### Issue bookkeeping stage

#### `stage/005-excluded`

An open issue the pipeline holds out of its lanes on purpose. It is the
explicit statement of what used to be "no stage at all": bookkeeping, never a
rung, and neither a state nor a derived/marker label in this RFC's sense.

| | |
|---|---|
| Owner | Whoever lifts the reason the stage names: the person who placed a hold, the blocking PR or outside blocker, the owner of a standing tracker, the person a recorded decision holds the work for, or the project's issue filter. |
| Entry | The enumeration buckets the open issue as held (`hold`, `do-not-merge*`, `hive-pause/<id>`), blocked, a standing meta issue, decided for a person, or sidelined by the issue filter; the stage reason names which (`held: <label>`, `blocked …`, `standing meta issue, not work: <bucket>`, `decided; remaining work held for a person: …`, `outside the pipeline: filtered`). |
| Exit | The named reason lifts (hold removed, blocker merged, required label lands); the issue re-derives its ladder stage. No move onto or off 005 is a regression. |
| Stall | none: no dwell, never stalls or nudges. The claim gate still refuses these issues by their own labels, not by this stage. |
| Board | *Open*, captioned `Open · <reason>` (a held issue reads "Open · hold"); never rendered as ejected from the pipeline or as an ask. |

### Issue states

#### `stage/010-actionable`

| | |
|---|---|
| Owner | The hive's scanner/dispatcher is the default claimant; a person, a relay contributor or a hive agent may claim instead. |
| Entry | The enumeration cycle buckets the issue as actionable: triaged or trusted reporter, no live claim, no covering PR, not held, admitted by the issue filter. |
| Exit | A claim lands (`020`, or `030` when its marker already carries PR evidence). |
| Stall | 24h dwell, then `stage/stalled`; an agent-answered issue with no PR can be parked to `045` by the stalled-010 sweep. |
| Board | *Actionable* chevron, static motion. |

#### `stage/015-triage-needed`

| | |
|---|---|
| Owner | The triager: a maintainer's first look. Not a gate: any claim settles triage, and a claim writing `020`+ removes `needs-triage` in the same write, once. |
| Entry | An untrusted or unknown reporter's issue carries the awaiting label (`needs-triage` by default), or sits in the reporter-trust gate's `reporter_triage` bucket. |
| Exit | The triage label lands (`triage/accepted`, `hive/verified-open`, `approved-direction`) or is removed; or a claim stages the issue `020`+. |
| Stall | 24h dwell. |
| Board | *Triage needed* in the Actionable column, needs-human motion. |

#### `stage/017-possible-existing`

| | |
|---|---|
| Owner | The issue author or a maintainer: confirm the gap or close it. Clanker-filed parks auto-close after `runs.triage.prior_art.bot_close_ttl`; hive-filed issues never wear it. |
| Entry | The prior-art gate found something that looks like the request already and parked the issue with the findings. |
| Exit | `/hive decision proceed - <gap>` (back to `010`), `/hive decision exists` or the `already-exists` label (close), or the bot close TTL. |
| Stall | none. |
| Board | *Possibly exists · needs author*; an issue-level hard suppress, so no agent claims it. |

#### `stage/018-open-for-discussion`

| | |
|---|---|
| Owner | The humans discussing it (community and maintainers). Not a gate: a claim stages it `020`/`030` as on any issue. |
| Entry | An open issue carries `proposal`, `kind/design` or an architecture-discussion label with no live claim (or an RFC-titled unlabelled one), and no `approved-direction`. |
| Exit | A claim lands; the discussion label or RFC title is removed (back to `010`, never a regression); or `approved-direction` is applied (past discussion, back to `010`). |
| Stall | none. |
| Board | *Open for discussion* in the Actionable column, caption naming the label. |

#### `stage/020-claimed`

| | |
|---|---|
| Owner | The claimant: a person, a relay contributor's clanker, or a hive agent. |
| Entry | A live claim (marker comment or ledger entry) with no PR evidence. |
| Exit | PR evidence arrives (`030`/`040`); the claim is released or lapses (back to `010`); or the claimant parks it (`045`). |
| Stall | 2h dwell; leaving a reservation is never a regression. |
| Board | *Claimed* chevron with the claimant shown. |

#### `stage/045-needs-decision`

The issue-side human park, and the only one: issues never wear
`stage/085-needs-decision` (owner decision 2026-10-17).

| | |
|---|---|
| Owner | An eligible maintainer. |
| Entry | The issue carries `needs-human` or a hard-suppress park label (`needs-spec`, ...) and no hold-class label. A held issue is paused, not parked: it derives `005-excluded` with a `held: <label>` reason ("Open · hold"), and the reconciler replaces a 045 the hold caught. |
| Exit | `/hive approve` or `/hive decision <text>`: the park lifts, `approved-direction` lands, the issue returns to `010`. |
| Stall | none. |
| Board | *Needs decision*; appears on Your Turn with the "What to reply" menu. |

Autonomy rule (already enforced, restated as contract): with
`project.agent_issue_decision_policy: resolve` (the default), a hive agent may
not self-park a non-risk engineering question here. A park names a `Risk:`
category or it is downgraded to `010` and audited. A human stage is for
triage a person must do, not for questions the hive can answer itself.

### Issue derived/marker labels

#### `stage/030-pr-in-progress`

| | |
|---|---|
| Class | Derived: the claim marker's `pr_started=true` (a `hive-open-pr --issues` request, or a start marker naming a branch/PR). |
| Underlying owner | The claimant. |
| Entry | The claim's marker carries PR evidence. A bare claim never wears it. |
| Exit | The PR opens (`040`); the evidence lapses while the claim lives (back to `020`, a commented backward hop); the claim ends (back to `010`); a merged full-fix PR closes the issue. |
| Stall | 90m dwell, measured like any issue stage. |
| Board | *PR in progress* chevron. |

#### `stage/040-covered-by-pr`

| | |
|---|---|
| Class | Derived: an open PR covers the issue (a closing reference in the PR body or commits, a claim-ledger entry, or an explicit hive marker - never a bare cross-reference). |
| Underlying owner | The covering PR's author and its lane. The issue waits; nobody is asked. |
| Entry | A covering PR is open. |
| Exit | The PR merges (full-fix: the issue closes; `Refs`: partial-landed back to `010`) or closes unmerged (back to `010`/`030`/`020` by the claim state). |
| Stall | n/a: the PR carries health, never the issue. |
| Board | *Covered by PR*; the reason and tracker caption name the PR and its own stage ("open PR #N covers it (PR at 060-reviewed)"). |

Contract: `040` is the PRs' queue seen from the issue side, not an inbox.
The 31 rows observed there are 31 PRs progressing (or stalling) in the PR
ladder; the board must render the covering PR's stage as the moving fact and
must never draw a `040` row as a person's ask. An untriaged or gated issue
under a covering PR is still `040` - the reporter-trust gate, not the stage,
keeps it off agent queues.

### PR states

#### `stage/050-review-pending`

| | |
|---|---|
| Owner | The hive's review swarm (the verdict owed) together with CI (the checks owed). |
| Entry | Review requested or dispatched, and no verdict exists for the current head (or CI is still pending with no verdict). |
| Exit | A verdict lands on the head: approve with a gate pending (`060`), changes requested (`070`/`071`/`072` by author kind), `requires_human` (`085`); or a hold-class label / human-only lane rule routes it (`085`). |
| Stall | 1h, and only once the verdict exists and nobody acted: waiting on the hive never stalls. |
| Board | *CI / Review* chevron, active motion; the Review cell renders the sub-states below. |

#### `stage/060-reviewed`

| | |
|---|---|
| Class | Derived: the swarm's verdict is approve on the current head, and a gate is still pending (CI running, or the soak clock on a head the lane has not admitted). |
| Underlying owner | CI, then the lane. Nobody is waited on. |
| Entry | Verdict approve recorded for the head while a gate is pending. |
| Exit | All gates green (lane admits: `095`/`100`, or `080` while admission is pending); or a new head goes red / changes requested (`070`/`071`/`072`). |
| Stall | 30m dwell. |
| Board | Merge-gate chevron, *Reviewed*; rendered as progress toward merge, never as an ask. |

#### `stage/070-fixing`

| | |
|---|---|
| Owner | The hive's fixer (the self-authored lane for `author/hive` and App-authored PRs, including in-place adoptions). |
| Entry | A red head, changes requested, DCO missing or a conflict on a hive-owned PR. |
| Exit | The fixer pushes a fixed head (back to `050`); or the attempt cap is exhausted (`085`, reason `fixer-exhausted:<N>`). |
| Stall | 2h dwell; the fixer's work list keeps cycling, so a quiet 070 is a dispatch problem, not an author problem. |
| Board | Side stage lighting *CI / Review*; *Fixing*. |

#### `stage/071-needs-author`

| | |
|---|---|
| Owner | the human author: they push or comment; no nudge machinery, no adoption. |
| Entry | The same predicate as `070`, on an `author/human` PR. |
| Exit | The author pushes a new head (back to `050`). |
| Stall | 24h dwell; the opt-in person-takeover timer and `abandon_after` clock are separate mechanisms, not stage exits. |
| Board | *Needs author* with the per-head reason note. |

#### `stage/072-returned-to-contributor`

| | |
|---|---|
| Owner | The contributor's clanker (the relay receives the nudge and a `fix-pr` task); the hive's adoption clock is the backstop owner once the grace lapses. |
| Entry | The same predicate as `070`, on an `author/clanker` PR. |
| Exit | The clanker pushes a new head (back to `050`); or the hive adopts (`074`). |
| Stall | 24h dwell; the adoption clock (`after_offline` / `after_unregistered` / `contributor_grace_online`) projects the takeover. |
| Board | *Returned to contributor*, with the nudge state and the adoption countdown. |

#### `stage/074-adopted-by-hive`

| | |
|---|---|
| Owner | The hive: its fixer/scanner lanes own the head, through pending, green, reviewed or red again. |
| Entry | Adoption: the contributor is unavailable and every guard holds (in place, or supersede). |
| Exit | The merge gate takes the head (`080`/`085`/`090`/`100`); the adoption is released (back to `072`); or the dwell escalates (`085`, `adoption-stalled:<reason>`). |
| Stall | 3h dwell measured from the head; each hive push restarts it. |
| Board | *Adopted* (supersede: "Adopted → #N"). |

#### `stage/080-awaiting-merge-admission`

| | |
|---|---|
| Owner | The automerge lane. A stall here is the hive's own bug, never the author's. |
| Entry | CI green, verdict approve, no modifiers - and the lane has not admitted the head yet. |
| Exit | The lane admits (`095`/`100`); or the head moves (back to `050`/`070`). |
| Stall | 30m dwell plus one `<!-- hive:stage-stalled -->` comment naming the lane's last skip reason, because the stall is the hive's fault. |
| Board | Merge-gate chevron. |

#### `stage/085-needs-decision`

The PR-side human park, and the only one. Every entry carries a **reason**
from a closed vocabulary, and the entry comment names the one action that
clears it.

| | |
|---|---|
| Owner | A person, identified by the reason: a merger (approve the head), a maintainer (run or admit a check, lift a hold, re-review), or the author (update a fork branch). |
| Entry | One reason from the closed vocabulary holds and the head's evidence routes here: `requires_human` verdict, no reviewer configured, workflow-approval-required, fork-guard, merge refusals, unresolved review threads, linked-issue hold, `adoption-stalled:*`, `bot-author:*`, hold-class labels, `fixer-exhausted:*`. |
| Exit | The named person acts: an approval (GitHub review, dashboard Approve, `/hive decision approve`), a decision, a hold lifted, a check run; the exit routes by the head's evidence (usually `090`, or `050`/`070` when the head says so). |
| Stall | none as a stage (the separate `abandon_after` idle clock may flag it). |
| Board | *Needs human decision*; the Decide card offers the actions the reason admits. |

#### `stage/090-ready-for-human-merge`

| | |
|---|---|
| Owner | A human merger. |
| Entry | Approving verdict on the head, green required checks, DCO, no conflicts, soak elapsed - only trust, permission or a manual-merge rule in the way. |
| Exit | The person merges (terminal); or a hold/sentinel arrives (`085`); or a new head is pushed (back to `050`). |
| Stall | none. |
| Board | *Ready for a human merge* with the evidence comment (verdict, checks, DCO, soak) and the single blocking reason. |

### PR derived/marker labels

#### `stage/095-pre-merge-soak`

| | |
|---|---|
| Class | Derived: the lane admitted the head and the soak window (`soak_minutes`, default 30) is running. |
| Underlying owner | The lane's soak clock. |
| Entry | Lane admission with the soak window open. |
| Exit | Soak complete (`100`); or the head goes red during the soak (`070`/`071`/`072`, a commented backward hop). |
| Stall | 45m (30m soak + 15m grace). A quiet 095 past its dwell is a lane bug and the stall note says so. |
| Board | *Soaking* on the merge-gate column with the time left. |

#### `stage/100-merge-queue`

| | |
|---|---|
| Class | Derived: lane admitted and soak complete - merge-eligible, waiting for tide or the merge window; includes `native-merge-queued`. |
| Underlying owner | The merge queue / tide. |
| Entry | Lane admission complete (or a native queue enqueue). |
| Exit | Merged (terminal); or the head goes red (`070`/`072`, commented); or the queue rejects the head repeatedly (`085`). |
| Stall | 3h dwell. |
| Board | *Merge-eligible*, with the queue position when GitHub's native queue holds it. |

### Retired spellings

`stage/072-needs-author` (renamed by
[#12713](https://github.com/hivecommons/hive/pull/12713)) and
`stage/090-needs-human` (renamed by
[#12528](https://github.com/hivecommons/hive/issues/12528)) are label objects
some repositories still carry. No current code writes them; the engine
renames them in place on the next write, and the reconciler treats any
`stage/*` label not in the current table as stale.

Contract: the current spelling is authoritative for ownership; a retired
spelling may not claim an item once the reconciler has seen it. The board
renders a retired spelling as its current stage. The open question in
[#25721](https://github.com/hivecommons/hive/issues/25721) asks whether a
one-shot sweep should delete the retired objects once no open item wears them
(the `MigrateClaimedByHumanLabels` pattern) instead of waiting for the
renamer.

## Duplicate-meaning pairs: who is authoritative

Three pairs read as duplicates. None of them is merged or retired by this
RFC; each gets an authority rule so two labels can never both claim an item.

| Pair | Authority | Rule |
|---|---|---|
| `045-needs-decision` vs `085-needs-decision` | `045` owns issues, `085` owns PRs | Disjoint by item kind (owner decision 2026-10-17). `stagelabels.Enforce` clamps every write to the item's kind, so an issue never wears `085` and a PR never wears `045`. The board renders the park with its side's vocabulary; an item is exactly one kind, so the pair can never meet on one item. |
| `071-needs-author` vs `072-returned-to-contributor` | neither subsumes the other | One decision point ("the author owes the fix"), routed by the mutually exclusive `author/*` label: `author/human` parks `071`, `author/clanker` parks `072`, `author/hive` parks `070`. Exactly one author kind is on a PR, so exactly one of the three can be. The board's CI / Review column prints the stage word beside the author-kind icon rather than three separate chevrons. |
| `072-needs-author` vs `072-returned-to-contributor`; `090-needs-human` vs `090-ready-for-human-merge` | the current spelling | Retired spellings, handled by the in-place renamer (previous section). |

The two *decision* labels are the pair that looked like one park too many.
The authority rule keeps them separate because they ask different people
different questions on different kinds: `045` asks a maintainer to decide
what happens to an issue; `085` asks a person to act on a PR. Collapsing them
would merge those asks; the kind clamp already guarantees the disjointness
the board needs.

## Invariants

Each invariant is stated so a test can pin it against the current labels.

1. **Exactly one stage per open item; zero is a bug.** Every open, enumerated
   item carries exactly one `stage/NNN-*` label. Items held out on purpose
   (filtered, exempt, advisory, held, blocked) carry `005-excluded` with a
   reason; only `hive/likely-done` (a merged PR awaiting confirmation) and
   terminal items stay stageless, each with an explicit no-stage reason.
   The 20 unstaged items observed are a backfill gap, not a design choice.
   *Test:* the reconciler heals any item carrying two stage labels (existing
   `healed` path, `enforce_test.go`); the stage pass plans a stage or records
   a no-stage reason for every enumerated open item, counted in a metric; the
   unstaged backfill ([#25731](https://github.com/hivecommons/hive/pull/25731))
   drives the count to zero.
2. **Every stage names an owner.** Every row of `stagelabels.Table` has a
   named owner (the Owner column of the ladder above), and the tracker
   renders that owner's word on the row. `stagelabels.Definition` has no
   owner field today, so the owner map lives in the test, not the Table.
   *Test:* a table-driven test keeps its own stage→owner side table and
   asserts it covers every row of `stagelabels.Table` (all 20 current rows, `005` included)
   with a non-empty owner; a stage added to the Table without an entry in
   the side table fails CI. Moving the owner into `Definition` is a
   possible later production change, not part of this contract.
3. **Nothing rests in a derived/marker label as a decision point.** The
   derived set is closed: `030`, `040`, `060`, `095`, `100`. No ask (a
   Needs-attention row, a Decide card, a nudge, a Your Turn entry) may name a
   derived label as the waited-on party; a derived label's dwell attributes
   to the underlying owner; the board renders derived labels with progress
   motion, never needs-human motion.
   *Test:* the routing and decision-surface code paths (`RouteHuman`, the
   tracker's needs-human set) assert the stage is not in the derived set;
   golden fixtures cover every derived label's render class.
4. **A human stage is reachable only for triage or merge approval, or a
   listed exception.** The human stages are `015`, `017`, `045`, `085`,
   `090`. Every entry to `045`/`085`/`090` carries a reason from a closed
   vocabulary, and every reason token classifies into exactly one of:
   **triage** (a person must decide what this item is: parks, prior-art,
   bot-author findings), **merge approval** (a person must approve or merge:
   `requires_human` verdicts, review-required refusals, trust hand-offs), or
   **exception** (an action only a person can perform or an exhausted
   escalation: workflow approvals, fork guards, `workflow-permission`,
   `fixer-exhausted`, `adoption-stalled`, merge-queue rejections). The
   exception list is explicit and closed; a new reason token without a class
   fails CI.
   *Test:* a classification test maps the whole reason vocabulary; golden
   fixtures for every 045/085/090 entry path carry a classified reason; the
   `agent_issue_decision_policy: resolve` downgrade (non-risk hive questions
   never park) is asserted.
5. **One writer.** Every `stage/*` write goes through
   `stagelabels.Enforce`/`EnforceStage` ([#12512](https://github.com/hivecommons/hive/issues/12512)).
   *Test:* existing; the contributor-queue `Store` wiring keeps it when it
   lands.
6. **Every entry predicate is observable in the payload.** A stage is never
   written on evidence the sweep did not fetch; a claim landing seconds after
   a snapshot is replaced, not joined, because Enforce re-reads first.
   *Test:* the ADR-0025 golden replay asserts each transition's triggering
   fact is present in the fixtures; shadow mode diffs zero before any
   derivation change ships.

## Board consistency rules

The chevron pipeline is the ladder's user-visible shape and already collapses
it correctly:
`Open → Actionable (010) → Claimed (020) → PR in progress (030/040) →
CI / Review (050) → Merge gate (060/080/095/100) → merged`, with the side
stages `070 Fixing`, `071 Needs author`, `072 Returned to contributor` and
`074 Adopted` lighting *CI / Review*, and `005-excluded` reading as *Open*
with its reason. The rules that keep it consistent:

- **Motion encodes ownership.** Static for stages the item waits in with no
  one acting; active (gentle pulse) while the hive acts; needs-human (slow
  amber-to-red) only for `015`, `045`/`085`, `071`/`072`, `090`, or a
  `stalled`/`blocked`/`needs-human`/`needs-decision`/`needs-triage`/`unauthorized`
  modifier (`STAGE_TRACKER_MOTION_HUMAN_MODS`).
  Derived labels (`030`/`040` by a hive or clanker author, `060`, `095`,
  `100`) always animate active, never needs-human: nobody is being asked.
- **Every lit chevron names its owner.** The pill carries the owner word from
  invariant 2 (*Fixing*, *Needs author*, *Returned to contributor*,
  *Adopted*, *Ready for a human merge*), and the caption names the next
  mover where the stage alone does not.
- **`040` shows the PR, not an ask.** A `040` row renders "Covered by #N
  (PR at `<stage>`)" - the covering PR's stage is the moving fact, and the
  row's motion follows that PR's author kind, never needs-human.
- **Review sub-states live inside `050`, not in new labels.** The Review cell
  derives its wording from the swarm dispatch facts and the head's CI digest:
  *Review · queued* (dispatch requested, no reviewer engaged), *Review ·
  started* (a reviewer is on the head), *Review N of M · in progress*
  (perspectives posted so far), then the settled-verdict wordings. With the
  swarm off, the same cell falls through to the derived statements (*Review ·
  waiting for CI*, *Review · not started · hive reviewer next*). No sub-state
  is a label, and none changes the stage: `050` is one state whose cell
  narrates progress, exactly as the soak countdown narrates `095` and the
  queue position narrates `100`.
- **One park vocabulary per kind.** An issue parks as *Needs decision* (045)
  and a PR as *Needs human decision* (085) or *Ready for a human merge*
  (090); the board never offers both spellings of a retired label, and the
  renamer guarantees GitHub agrees.

## Stuck-rule fixes this RFC references, not duplicates

These are separate PRs
([#25727](https://github.com/hivecommons/hive/pull/25727) and
[#25731](https://github.com/hivecommons/hive/pull/25731), both merged); they change
behaviour, this RFC does not. They are listed because they are the actionable half of the operator's
"make it harder for items to get stuck" directive, and each is an instance of
an invariant above:

- **CI-unknown admission** (invariant 6,
  [#25727](https://github.com/hivecommons/hive/pull/25727)): a head whose checks cannot be read
  is admitted or held explicitly, never parked as if a person owed
  something the hive could not observe.
- **Unstaged backfill** (invariant 1,
  [#25731](https://github.com/hivecommons/hive/pull/25731)): the open items with no stage label
  get a stage - `005-excluded` with a reason for those held out on purpose -
  or an explicit no-stage reason.
- **Claimed-review marking** (invariant 2,
  [#25731](https://github.com/hivecommons/hive/pull/25731)): a claimed item's review state is
  marked so a `050` row names its owner rather than reading as unowned.
- **Fixer-exhausted auto-handling** (invariant 4,
  [#25727](https://github.com/hivecommons/hive/pull/25727)): the `fixer-exhausted`
  park is resolved autonomously at L6 where policy allows, keeping the human
  stage for triage and merge approval.

## Rollout

Ordered, each step one PR, docs first:

1. **This RFC** - documentation only, no behaviour change. Risk: none.
   Verify: review on the RFC issue.
2. **Pin tests** - the invariant tests above (owner table, derived-set
   routing, reason classification, golden fixtures). Test-only. Risk: the
   tests may surface current violations; each violation is a bug filed
   separately, not a silent test change. Verify: CI green with the new tests.
3. **Board fixes** - any rendering that violates the consistency rules
   (a derived label animating needs-human, a `040` row drawn as an ask).
   UI-only. Risk: low; verify against the tracker payload.
4. **The stuck-rule PRs** - behaviour changes tracked on their own threads,
   each verified against its invariant (#25727 and #25731, both merged).

The three smallest follow-up PRs after this one:

1. The owner test over `stagelabels.Table` (invariant 2) - one test file
   carrying its own stage→owner side table, no production change (the
   Table gains no Owner column).
2. The derived-set routing assertion (invariant 3) - one test file over
   `RouteHuman` and the tracker's needs-human set.
3. The reason-vocabulary classification test (invariant 4) - one test file
   enumerating the closed 085/045 reason set into triage / merge-approval /
   exception.

## Not in scope

- Adding, renaming, merging or retiring any stage label.
- Changing any gate, adoption rule, merge policy, dwell threshold or lane
  behaviour.
- The stuck-rule fixes themselves.

## Open questions

Tracked on [#25721](https://github.com/hivecommons/hive/issues/25721):

- Delete the retired spellings' label objects with a one-shot sweep once no
  open item wears them, or leave them to the in-place renamer?
- Add an explicit `Derived` column to `stagelabels.Table` so invariant 3 is
  enforced in code, or keep the closed list pinned by tests?
