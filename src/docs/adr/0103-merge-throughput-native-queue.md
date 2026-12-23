# ADR-0103: More than one merge per CI cycle comes from the native merge queue, not hive-side stacking

Status: Accepted

## Context

On a base governed only by the hive's own current-base rule, where a
behind pull request is refreshed unless the base delta is changelog-only
and untouched by the pull request (`behindOnlyByChangelog` in
`src/pkg/github/automerge/automerge_current_base.go`; there is no
config toggle for this), every merge leaves every other open pull request behind,
and a behind pull request is not merged without a CI run on the new base.
The base therefore merges **one pull request per CI cycle** (C): N ready
pull requests cost N × C wall time and one refresh head each.
[#26315](https://github.com/hivecommons/hive/issues/26315) (part of
[#26250](https://github.com/hivecommons/hive/issues/26250), after
[#26258](https://github.com/hivecommons/hive/issues/26258) and
[#26306](https://github.com/hivecommons/hive/pull/26306)) asked whether
the hive can merge more than one pull request per CI cycle without ever
merging something that was not tested on the base it lands on, and
evaluated two stacked-testing designs:

- **Stack on the pull request branches:** merge member 1's head into
  member 2's branch, and so on, then run CI on each stacked head.
- **Stack on throwaway refs:** build `tip + squash(1)`,
  `tip + squash(1) + squash(2)`, … on temporary refs, run CI there, then
  land the tested commits so each pull request reads as merged.

### Measurements (2026-12-22 to 2026-12-23)

| Base and merge writer | Merges per CI cycle | Extra heads per merged PR | Tested on the base it lands on? |
| --- | --- | --- | --- |
| Current-base rule, hive lanes only (live measurement in #26306, 2026-12-22) | 1 by construction; a single refresh slot held 18–38 waiting pull requests for up to 127–216 minutes | 1 per member (the refresh) | yes |
| `hivecommons/hive` default branch `v6`: ruleset requires pull requests, not up-to-date branches; landing shared by prow Tide, maintainers and the hive's lanes | 51 landings in 8 h 6 m (one per 9.5 min; the longest required suite, v2 Tests, takes about 8 min), with clusters of up to 8 landings in 12 min and many pairs one minute apart | 23 of the 25 most recently merged pull requests carried no base-refresh commit; the pull requests the hive's own lanes merged in the same window each carried one or more | **no** for the clustered landings: their suites had run hours earlier on each member's own head |
| Native merge queue (GitHub) | up to k per cycle at build concurrency k | 0 | yes: each entry is tested together with the entries ahead of it, on the exact ref it lands on |

The `v6` cluster evidence, concretely: on 2026-12-22, pull request
[#26233](https://github.com/hivecommons/hive/pull/26233)'s `v2 Tests`
ran 17:14Z–17:22Z on its head; it landed 18:56Z, six landings behind the
tip its tests saw, and nothing re-ran in between — the checks that
immediately preceded landing were the sub-minute policy checks (DCO,
changelog-fragment-guard, native-queue-policy). In the 16:32Z–16:44Z
cluster, eight pull requests landed whose suites had run at 12:50Z–13:26Z
on their own heads. The throughput is real; it is bought by landing
pull requests on bases their tests never saw, which is exactly the trade
the current-base rule exists to refuse.

No repository in the organization runs a native merge queue today: a
scan of every organization repository's rulesets on 2026-12-23 found no
`merge_queue` rule, and #26268's 2026-12-22 read of the organization
agreed. The queue row above is therefore construction, not measurement;
the pilot rollout in
[native-merge-queue.md](../native-merge-queue.md) is how those numbers
get produced. The CI side is prepared: 4 of 113 workflows already
trigger on `merge_group`, including the required suites
(`v2-ci.yml`, `v2-tests.yml`, `go-security-analysis.yml`) and
`native-queue-policy`, and the hive's App opens pull requests and
executes merges on this repository today, so the App transport the
enqueue path needs is in use.

## Decision

1. **Native queue only.** Wherever the hive's App can enqueue, more than
   one merge per CI cycle is delivered by GitHub's merge queue
   (`auto_merge.native_merge_queue`,
   [native-merge-queue.md](../native-merge-queue.md)): it tests each
   entry together with the entries ahead of it on the exact ref it lands
   on, never pushes a head to any pull request branch, and already has
   its admission hand-off and required-check mapping designed. Trains
   enter it in the hive's order
   ([#26273](https://github.com/hivecommons/hive/pull/26273)). The
   measured comparison #26315 asks for — merges per CI cycle and heads
   per merged pull request on a queue base, against a base under the
   hive's own rule — is taken from that pilot once an owner enables a
   queue on one base; there is no expansion beyond the pilot before
   those numbers exist.
2. **The pull-request-branch stack is rejected.** On a repository that
   squash-merges — the hive's own does — member 2's branch then carries
   a second copy of member 1's commits after member 1 lands, so member 2
   conflicts or shows member 1's diff. Every head move owes review and
   sign-off evidence again, the diff a reviewer approved is no longer
   the diff on the branch, and it multiplies heads — the number this
   work exists to cut.
3. **No hive-side throwaway-ref queue.** It re-implements the native
   queue piece by piece: CI that triggers on the temporary refs, a
   landing step that keeps per-pull-request merged attribution on a
   protected base, and a bisect rule for a failed stack — a project of
   its own, not a setting. Where the native queue cannot be used (no App
   transport, or a base that cannot meet its three conditions), the
   designed alternative is the train pull request of
   [#26268](https://github.com/hivecommons/hive/issues/26268), and the
   current-base baseline is already improved by #26306's drain rules. A
   hive-side queue is revisited only if the pilot numbers show both that
   bases without the native queue remain throughput-bound after the
   drain rules — and then as #26268's train pull request, not as a queue
   re-implementation.

## Consequences

- The one-merge-per-CI-cycle limit on a current-base repository stands
  until a base runs the native queue. It is the price of the guarantee
  that nothing merges untested on the base it lands on; the `v6`
  measurement above shows what dropping the guarantee buys and what it
  costs, so the limit is not lifted by weakening the hive's own
  current-base gate or the drain rules' cap.
- No hive code change follows from this decision. The enqueue side for
  trains is #26273; the pilot is an owner step recorded in
  [native-merge-queue.md](../native-merge-queue.md); the train pull
  request for bases without a usable queue stays designed, not built,
  until the pilot numbers say otherwise.
- Stacked testing on branches remains out of bounds for any future merge
  throughput work, on any repository, not only those that squash-merge:
  the review and head costs apply everywhere.
