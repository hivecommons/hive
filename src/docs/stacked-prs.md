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
`mode` or a `max_layers` below 1 is a load error.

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
default branch, and the family's upper layers stack on it as usual. The comparison metrics are not built yet.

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

### A bottom layer that closes without merging

With `mode: dependent` or `family`, when the lowest open layer of a native
stack closes without merging, the layer above it still targets the closed
layer's branch and could never land. On its next pass the hive moves that
layer's base to the stack's base branch (the closed layer's own base)
([#22847](https://github.com/hivecommons/hive/issues/22847)). The layers
above it keep targeting the layer below them, as before.

Checks that were green on the layer's head ran against the old base, so they
do not count. Every automerge lane refuses the layer with
`stack-retargeted-awaiting-ci-from-#N` until each latest check run and
commit status on its head started after the move and succeeded. A push to
the layer counts the same way: its runs start after the move. The hive does
not re-run CI itself: a re-run repeats the old merge commit, so the fresh run
comes from a workflow that runs on a base change (`pull_request` type
`edited`), from GitHub re-stacking, or from the next push.

Only a stack the hive built qualifies: the closed layer and the next one were
both opened by the hive's App, the next one from a branch in the repository.
A stack a person built is left to its author. The base change and its label
are the write-back kind `stack_retarget`, which only ever acts on the hive's
own PRs and posts no comment. A merged bottom layer is left to GitHub, which
re-stacks the next layer, and the bottom-up flow above goes on unchanged.

The wait survives a restart. Before it moves the base, the hive labels the
layer `hive/stack-retargeted`; if the label cannot be added, the base is not
moved. Every automerge lane refuses a PR carrying the label, whether or not
the running hive remembers the move. After a restart the hive rebuilds the
wait from the PR's last `base_ref_changed` event (or, failing that, from when
the label went on), and it takes the label off once the layer is green on the
new base. A bottom layer that closed while the hive was down is found on the
first pass after start: a hive layer whose base is the branch of a hive PR
that closed without merging is re-targeted the same way.

## Trust

A `Carries:` / `Stack:` line sidelines another PR, so it is believed only from a non-draft stack PR whose head branch is in the repository itself and whose author the hive trusts (the `reporter_trust` rule that decides whether an issue author is trusted). From anyone else it carries only PRs opened by the same login. Head-SHA containment needs no declaration and is not affected.
