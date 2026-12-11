# ADR-0029: An enforcing review gate requires review fan-out

Status: Accepted

## Context

The self-merge review gate reads the swarm verdict for a PR's **current head**
from `review-verdicts.json` and classifies the head as `approved`,
`awaiting-review-approval`, `changes-requested:<perspectives>`,
`requires-human`, or `no-review-bundle`. In `enforce` mode anything but
`approved` holds the merge with reason `review-gate:<outcome>`.

`no-review-bundle` is only meaningful if something is dispatching reviewers
for that head. The producer is the review planner. Two states break that
assumption, and both leave the gate reading a reason that promises work which
will never happen:

- **The planner is off while the gate is on.** The planner dispatches only
  when both `review.require_approval` and `review.fan_out` resolve on
  (`src/cmd/hive/main_sweeps.go:3148` on v6: `answeredOnly :=
  !cfg.Review.RequireApproval || !cfg.Review.FanOut`; v5 at
  `src/cmd/hive/main_sweeps.go:2799` returns an empty plan outright). An
  operator who sets `require_approval: true` and leaves `fan_out` unset turns
  enforcement on and the producer off, so no verdict artifact can ever be
  written and every green head sits at `no-review-bundle` forever. Both keys
  default false, so this is not reachable from defaults alone, but it is a
  silent upgrade trap: nothing tells the operator the gate is waiting on a
  subsystem it turned off.
- **The planner is on but has no capacity.** With one reviewer and the
  one-kick-in-flight rule, a head the planner leaves waiting for a free
  reviewer gains a wait record and nothing else: no TTL, no redispatch budget,
  no escalation. The gate reports `no-review-bundle` while the truth is "no
  reviewer is ever free".

The verdict artifact is keyed by `owner/repo#number@headSHA`, so a
post-review push invalidates the bundle. The planner does re-dispatch for a
new head, but under capacity starvation that new head also waits, and the
gate's reason stays the same.

## Decision

An enforcing review gate requires review fan-out.

1. **`require_approval` implies `fan_out`.** The resolved config sets
   `FanOut=true` when `RequireApproval` is true and logs one prominent warning
   naming both keys. The operator's saved YAML is not rewritten; every
   consumer of the resolved config sees the same value, including the
   event-driven derivation, so the planner, the stage tracker, the contributor
   lane, and the merge gate cannot disagree about whether reviews are running.
2. **The gate names the disabled producer.** When the planner is not
   dispatching and a head has no verdict, the outcome is
   `review-dispatch-disabled`, not `no-review-bundle`. It still holds; it just
   stops implying a review is on its way.
3. **A live dependency must carry a live signal.** Any hold reason that
   depends on another subsystem carries a signal that the subsystem is
   running, or the hive files its own issue. For this gate: a head starved of
   a reviewer past `review.stall_report_cycles`, or dispatch disabled with
   green PRs present, produces one deduped observation report through the
   existing fleet-report channel, and the observation ledger closes it when
   the condition clears. The reviewer lane's queue depth also reports PRs at
   `stage/050-review-pending`, not the issue count that always read zero.

`changes-requested:<perspectives>` is unchanged: it keeps blocking, and the
human-approval override is unchanged.

## Consequences

- Correctly configured hives see no behaviour change: `require_approval` and
  `fan_out` both on dispatch exactly as before, and both off stays review-off.
- A misconfigured hive becomes loud instead of silently stuck: the warning,
  the `review-dispatch-disabled` reason, and the self-report all name the
  keys to change.
- The invariant is enforced three ways, and the owner should know which is
  which:
  - **code-enforced:** `require_approval` implies `fan_out`; the gate emits
    `review-dispatch-disabled`; the self-report fires and dedupes; reviewer
    lane depth counts PRs.
  - **test-enforced:** a table over `{require_approval, fan_out}` asserts the
    "enforcing + no dispatch" combination is unreachable, and the gate,
    stall-report, and lane-depth behaviour are pinned.
  - **documentation-only:** the operator rule in `docs/hive-merge.md` and
    `docs/review-swarm.md`.
- A new gate reason that depends on another subsystem is now expected to ship
  with either a "is that subsystem running" signal or a self-report trigger.
  A reason that can be true indefinitely with no producer is a defect.
- The self-report reuses the fleet-report observation path, so it inherits its
  dedupe (one issue per cause and repository), its rate limits, and its
  automatic close. It does not invent a second reporting channel.
