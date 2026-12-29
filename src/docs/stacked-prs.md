# Stacked pull requests

Some repositories land work through **stacks**: several open PRs that go
through CI and the merge queue together. The governor recognises two kinds
and stops treating each stacked PR as red work of its own
([#22615](https://github.com/hivecommons/hive/issues/22615)).

## GitHub native stacks

GitHub's [stacked pull requests](https://docs.github.com/en/pull-requests/reference/stacked-pull-requests)
(public preview; `gh stack`) chain same-repository PRs: each layer targets the
branch of the layer below, checks run against the stack base, and the stack
merges bottom-up and atomically.

The hive reads a PR's place in a native stack from GraphQL
`PullRequest.stackEntry` (position, stack number and size, and the open or
merged state of every entry). It feature-detects the field once per process:
on a GitHub without it (GitHub Enterprise Server, or before the preview) the
hive uses the carrier detection below only. Positions are counted over
**open** layers, so the last open layer of a stack whose lower layers merged
is the bottom, whatever GitHub's own position number says.

For a native-stack layer the hive:

- sends a red layer's failure to the **lowest red layer** of its stack: an
  upper layer whose lower layer is also red leaves the fix lanes (no fix-pr,
  repair kick or re-run) and waits in the work view's carried bucket as
  "Stack S, layer k of n open: waiting on #N";
- never merges a layer above the lowest open one (the automerge lanes refuse
  it with `native-stack-layer-k-of-n`); GitHub's stack merge, or auto-merge
  on the top PR, lands the stack, and the next layer becomes the bottom once
  the one below merges;
- never updates, rebases or force-pushes a single layer: update-branch on a
  layer is refused as a deliberate deferral. GitHub re-stacks after a lower
  layer merges; `gh stack rebase` / `gh stack push` restack by hand;
- shows the stack and the layer's position on the PR (`native_stack`).

## Carrier PRs (fallback)

Without native stacks, or across forks, a repository can still land several
PRs through one **stack PR** that carries them. An open PR is **carried** when
another open, non-draft PR to the same base carries it:

| Signal | Setting | How |
| --- | --- | --- |
| Head containment | `head_containment` (default on) | The constituent's head commit is one of the stack PR's own commits. One paginated GraphQL query per repository reads every open PR's newest 100 commits, only when an open head changed; a stack with more commits falls back to the compare API (at most 10 calls per pass). Both are cached by head SHA. |
| Body convention | `body_convention` (default on) | The stack PR's body has a `Carries #12, #13` or `Stack: #12` line. |

`Depends-on: #N` is never a carrier signal, and it vetoes one: a PR that
declares it must land after #N is never #N's carrier, even when it contains
#N's head (a dependent PR branched off its prerequisite). The Depends-on hold
keeps the dependent PR blocked until #N merges, so treating it as #N's stack
would leave both refused by every merge lane and #N without a fix. Two layers of one native stack never carry each other. Nested
stacks report the outermost stack. A cycle of body declarations leaves its
lowest-numbered PR uncarried.

While a PR is carried:

- it is kept out of the actionable list and of held-PR CI repair, so no
  fix-pr is dispatched for it, and a fix already queued for a contributor
  relay is dropped at dispatch;
- an issue role's role-work lane (the scanner's included) lists it under
  `withheld` as `in_flight` and refuses a claim on it with `not_in_lane`,
  naming the stack pull request. A worker that already holds a claim on it can
  still extend that claim through `POST /api/contribute/role-work/renew`,
  which does not check for a carry. A member of an open train pull request, at
  the head the train carries, is withheld the same way
  ([#28122](https://github.com/hivecommons/hive/issues/28122));
- the hive's own CI re-runs (transient triage, shared-CI recovery) skip it;
- every automerge lane refuses it (`carried-in-#N`);
- stale-draft and empty-diff handling skip it;
- the work view lists it in the **carried** bucket, "Carried in #N".

The stack PR stays in the ordinary lanes and lists its constituents in
`carries`, so a red stack gets one fix instead of one per constituent. A
constituent pushed since it was classified is no longer carried until the
next pass re-checks it, because its new commits are not on the stack.

When the stack closes without merging its constituents return to the
ordinary lanes on the next pass. When it merges, `on_stack_merged` decides
what happens to constituents still open at the head the stack carried:

- `off` (default): nothing; a person decides.
- `label`: a "Landed via #N" comment and the `hive/landed-via-stack` label.
- `close`: the same, then the PR is closed.

Both writes go through the write-back gate (`supersession_notice`,
`supersession_close`).

## CI re-runs

The hive re-runs failed jobs through the API (`rerun-failed-jobs`); it never
pushes an empty or no-op commit to restart CI, and the contributor fix-pr
instruction forbids relays from doing so. Before re-running, the hive reads
the repository's queued workflow-run count (cached for a minute) and defers
the re-run while it is at or above `governor.ci.rerun_queue_limit` (default
20; 0 turns the check off). A deferred transient re-run stays owed and also
keeps the fix loop off that head.

## Configuration

```yaml
governor:
  stacked_prs:
    enabled: true          # false: every PR is standalone, as before
    head_containment: true
    body_convention: true
    on_stack_merged: off   # off | label | close
    mode: off              # off | dependent | family
    max_layers: 4          # at least 1
    per_repo:
      owner/repo: { on_stack_merged: label }
  ci:
    rerun_queue_limit: 20
```

`per_repo` keys are full `owner/name` (or a bare name), matched
case-insensitively; a field a repository leaves unset inherits the hive-wide
value.

`mode` and `max_layers` are the configuration for active stacking
([#22840](https://github.com/hivecommons/hive/issues/22840)). An unknown
`mode` or a `max_layers` below 1 is a load error. `enabled: false` turns off
detection of carried PRs and the landed action; it does not turn off active
stacking, so `mode: dependent` or `family` still builds stacks.

With `mode: dependent` (and `family`, which includes it), an issue held by
exactly one open "blocked by" dependency is offered at once when an open hive
PR in the same repository closes that blocker
([#22846](https://github.com/hivecommons/hive/issues/22846)). The kick tells
the agent to branch off that PR's head and open its PR with that branch as
the base, as the next layer of the PR's GitHub native stack; the native-stack
rules above then apply. The issue stays held, as with `mode: off`, when the
GitHub serving the hive has no `stackEntry`, when the blocker has no open PR
or more than one, when that PR is from a fork or was not opened by the hive's
App (a hive-attributed PR opened on a person's credentials does not count), when
it is a native-stack layer other than the top one, or when the new layer
would make the stack deeper than `max_layers`.

With `mode: family` the siblings of one decomposed root that the work bundler
([#22364](https://github.com/hivecommons/hive/issues/22364)) did not group
into one PR (children citing different files, a root marked `separate`, a
child held behind a sibling) become consecutive layers of one GitHub native
stack instead of separate PRs on the default branch
([#22848](https://github.com/hivecommons/hive/issues/22848)). The stack then
runs one merge-group CI, and the upper layers skip their own PR CI runs and
"Merge main" refreshes. The siblings are offered one at a time, in dependency
then issue-number order:

- with no open layer yet, the first sibling opens the bottom layer on the
  default branch, and its kick asks for `Part of #<root>` in the PR body;
- once the family's top open layer has a PR, the next sibling is offered as
  the layer above it (branch off its head, PR base its head, `Stacked on #N`);
- a stack at `max_layers` is left as it is and the next sibling opens the
  bottom of a new stack, which the following siblings build on.

The other siblings are listed under "Waiting to stack" and are not claimed.
The hive remembers which sibling it offered, and to which lane, until that
sibling's PR is open (three hours at most), so another lane is not offered a
second layer on the same top. A family layer is an open PR from the same
repository, not from a fork, opened by the hive's App, that closes a sibling
and names the root (or closes the sibling the hive is waiting on). A sibling
blocked by an issue outside the family keeps the `dependent` rules. Without
`stackEntry` the family is offered as with `mode: off`. A family sibling's
place in its family's stack takes precedence over stacking on the fix-main PR
below, with one exception: while main is red and the fix-main PR qualifies, a
family's bottom layer opens as the layer above that fix instead of on the red
default branch, and the family's upper layers stack on it as usual.

The comparison metrics ([#22849](https://github.com/hivecommons/hive/issues/22849))
start with two per-repository counters on the dashboard's `/metrics`
endpoint, labelled with the repository's configured `mode` so a repo
running stacking reads apart from one that does not:
`hive_stacked_dispatch_total` counts dependent issues the kick planner
promoted from held to offered as the next stack layer, and
`hive_stack_refresh_heads_total` counts successful hive-initiated
update-branch refreshes (refreshes an agent pushes itself are not
counted). Both reset on restart. The ci-cost report
(`GET /api/ci-cost`) additionally splits open-to-merge p50/p90 and CI
runs per merged PR by stacked cohort — PRs whose body carries the
stacked-layer marker versus the rest — joined from the same runs and
merged-PR listings it already reads, so the cohort comparison costs
no extra GitHub reads. Runs GitHub associates with a cohort's PRs
count toward that cohort; runs naming no PR (merge groups, pushes)
count toward neither.

### Stacking on the fix-main PR

While a repository's default branch is red and the red-main breaker
([#13630](https://github.com/hivecommons/hive/issues/13630)) pauses new PRs
there, `mode: dependent` or `family` lets new work start on a fixed base
instead of waiting ([#22889](https://github.com/hivecommons/hive/issues/22889)).
When the repository's red-main fact names an open fix-main PR (the primary fix
that red-main detection found: `fixes-main` label, a `Fixes` link to the
tracking issue, or overlap with the failing files), each new issue offered for
that repository is told to branch off the fix PR's head and open its PR with
that branch as the base, as the next layer of the fix PR's GitHub native stack
(`Stacked on #<fix>`). Its CI runs where the red check is fixed, and it lands
right after the fix. The red-main notice in the kick names this exception, and
hive-open-pr accepts a new PR whose base is the head branch of a detected,
App-authored, same-repository fix PR not carried by a stack PR, while it keeps
refusing every other new PR.

The guards are dependent mode's: native stacks available, the fix PR in the
same repository and authored by the hive's App (never a person's PR or a fork),
the top layer of its stack, and within `max_layers`. A fix carried by a stack
PR, the red-main tracking issue itself and work bundles are not stacked. When
any guard fails, or the fix PR is not in the kick's PR view, the kick is
exactly as with `mode: off`. PRs already held by the pause are not restacked
(that would be a force-push); they keep the single re-run of their failed jobs
once main is green. Once main is green, new work branches off the default
branch again.

### A layer closed without merging

When a layer of a stack the hive built is closed without merging, the next
layer is left targeting a branch nobody will merge
([#22847](https://github.com/hivecommons/hive/issues/22847)). On each
enumeration, for an open PR whose base is not the default branch and not the
head of any open PR, and whose body says `Stacked on #N`, the hive reads #N.
When #N was closed unmerged, its head branch is the PR's base, and both PRs
are the hive's own from branches in the repository — App-authored, or named
by the relay's ownership record (see "Contributor-relay work" below) — the
hive:

1. adds the `hive/stack-retargeted` label, before anything else, so every
   automerge lane refuses the PR (`stack-retargeted`) from then on;
2. edits the PR's base to #N's base (the stack's base branch, or the layer
   below #N when #N was mid-stack);
3. posts one note saying why, that the branch still contains #N's commits,
   and when the base changed.

On every later pass it removes the label only when every latest check run on
the PR's head started after the base change and passed (success, neutral or
skipped). A green run from the old base does not count, nor does a run still
going, and a PR with no fresh run at all stays refused.

A base change fires only `pull_request: edited`, which the default workflow
triggers leave out. So when no check run has started on the PR's head 10
minutes after the base change, the hive closes the PR and reopens it at once,
**once per re-target**: `reopened` is a default trigger, so most workflows run
at the new base. It first marks its re-target note `reopen=pending` (no mark,
no close), and it leaves alone a draft or locked PR, or one whose head or base
branch it cannot read. A reopen that fails is retried three times at once and
then on every pass, logged as an error, and is never held by the write-back
gate. After a restart the hive looks once for a closed, labelled layer whose
note is still pending, bounded to those closed within the last 24 hours: a
layer left closed by an outage longer than that is not found by the sweep and
has to be reopened by a person. This recovery runs whatever the stacking mode,
so turning `mode` off after a re-trigger does not strand a layer. Once the PR
is open again the note is edited in place to `reopen=done` with one sentence
saying so. If CI still does not run, the next push to the PR, or a person
removing the label, releases it.

A merged layer is left to GitHub, which re-stacks the next layer itself. A
stack a person built (either PR neither App-authored nor named by the relay
ownership record) is left to its author,
and with `mode: off` nothing is re-targeted; a PR that still carries the label
after `mode` is turned off is released the same way. The writes go through the
write-back gate as `stack_retarget` (hive PRs only, L≥4). A read or write that
fails leaves the PR as it is and is retried on the next pass.

### Contributor-relay work and relay-opened prerequisites

Active stacking also reaches work offered to contributor sessions through the
contributor relay ([#22903](https://github.com/hivecommons/hive/issues/22903)).

**Relay-opened prerequisites.** A relay task's PR is opened on the
contributor's own credentials, so it is not App-authored. The relay's
ownership record (the append-only list of PRs the relay opened for a lane,
`HIVE_RELAY_OPENED_PRS_PATH`) already lets hive-open-pr's person's-PR base gate
accept a base on such a PR
([#20634](https://github.com/hivecommons/hive/issues/20634)). The stack
planners read the same record
([#22907](https://github.com/hivecommons/hive/issues/22907)): a same-repo,
non-fork PR the record names counts as the hive's own prerequisite or layer,
alongside an App-authored one. The one rule serves the dependent, family and
fix-main planners for the hive's own agents and the relay planners below. A
person's PR the record does not name, including one that carries the hive
attribution trailer, never qualifies
([#20635](https://github.com/hivecommons/hive/issues/20635)). The re-target
sweep above reads the same record for both layers, so a relay-built layer on
a relay-built prerequisite is re-targeted when the layer below closes
unmerged, labelled and released on the same terms as an App layer
([#22911](https://github.com/hivecommons/hive/issues/22911)); a fork head is
never re-targeted, record or not.

**Relay selection.** For a repository with `mode: dependent` or `family`, a
relay selection pass runs the same planners
(`scheduler.PlanRelayStacks`):

- an issue withheld only by open GitHub "blocked by" edges (no bead-ledger
  edge, no unknown dependency) is offered when the dependent or family planner
  gives it a layer, and stays withheld otherwise;
- family siblings are offered one at a time; a sibling another session or
  agent is working (a relay lease or an issue claim) without an open layer PR
  yet holds the family's other siblings, since the relay has no family ledger;
- while main is red, a family's bottom layer opens as the layer above the
  fix-main PR, as in a kick, and other new work is offered as a layer on that
  PR.

A planned task's prompt bases the work on the prerequisite's head branch
(`gh pr create --base <head>`) and adds the kick's instruction: `Stacked on
#N` in the body, and never push to #N's branch. Only GitHub issues take part;
work bundles and external-execution items are offered as before. A
contributor without push access opens the layer from a fork; it is offered,
but a fork is never a prerequisite for a later layer.

With `mode: off` for every repository the relay offer is byte-identical and
the native-stack probe is not asked.

## Trust

A `Carries:` / `Stack:` line sidelines another PR, so it is believed only from a non-draft stack PR whose head branch is in the repository itself and whose author the hive trusts (the `reporter_trust` rule that decides whether an issue author is trusted). From anyone else it carries only PRs opened by the same login. Head-SHA containment needs no declaration but sidelines a PR the same way, so it is believed under the same rule: only a trusted stack PR, or a PR by the same login, carries another PR by containing its head.
