# Fork PR automation

Two failures on pull requests whose head lives in a fork used to need a
person every time:

1. Prow runs presubmits on a fork PR only after a trusted user or a PR
   wearing `ok-to-test` releases them. Sixteen fork PRs arrived in two weeks
   and eleven waited for a hand-added label.
2. `native-queue-policy` validates a hive-posted `verify PR contents` status
   against the creator login it reads from a repository variable. A
   fork-originated `pull_request` run cannot read repository variables, so
   the check fails structurally on some fork heads. Six PRs were re-authored
   by hand because of it.

Both actions run once per sweep pass, over every watched repository, in
`SweepForkPRAutomation` (`pkg/github/automerge/automerge_fork_pr.go`). They
are independent of the merge lanes.

## Part A: automatic `ok-to-test`

For an open PR whose head repository differs from its base repository, Hive
applies the `ok-to-test` label when all of these hold:

| Condition | Skip reason |
| --- | --- |
| The PR is from a fork | `not-fork` |
| It is not a draft | `draft` |
| It is open | `not-open` |
| The head SHA is known | `head-unknown` |
| The author is not a bot (GitHub `Bot` type, `[bot]` suffix, or this hive's App) | `bot-author` |
| No `hold`, `needs-human`, `wip`, or `do-not-merge/*` label | `held:<label>` |
| No `WIP`, `[WIP]`, or `DRAFT:` title prefix | `wip-title` |
| It does not already wear `ok-to-test` | `already-labelled` |
| Hive has not already applied the label to this head | `already-applied-head` |
| The PR is at least `min_age_minutes` old | `soaking` or `age-unknown` |

The applied head is remembered per PR. A force-push is a new head and earns
exactly one new label; repeated passes on the same head write nothing. The
write goes through the write-back gate as `writeback.KindCIRerun`, so a repo
mode, ACMM level, or opt-in label that refuses the write keeps the label off
and logs the gate's reason.

## Part B: re-home a structurally blocked fork PR

A PR is re-homed only when every failing check on its head is a fork guard
(`pkg/github/fork_guard.go`) and `native-queue-policy` is one of them. The
structural cause is matched on that check's own annotations:

- `Hive status provider is not configured`
- `Missing hive verify PR contents status`

Any other `native-queue-policy` failure is a content failure and is left to
the normal lane. So is any head with a second failing check that is not a
fork guard.

Guardrails, checked before any CI read:

- never a bot author;
- never a draft;
- never a `hold`, `needs-human`, `wip`, or `do-not-merge/*` label;
- never an unresolved review requesting changes;
- at most `max_per_pass` re-homes per pass (default 1).

A re-home uses the existing supersede/adoption machinery: it creates
`hive/adopt-<n>` in the base repository at the fork head (the contributor's
commits and sign-off are unchanged), opens a superseding App PR whose body
names the original author and carries the original `Closes` lines, and
records the adoption on the stage store. The close-first path posts the
supersede marker on the original and closes it. The note and close are both
unsolicited writes on the contributor's PR, so they ask the write-back gate
(`writeback.KindContributorAdopt`) first. A refusal writes nothing: Hive does
not open a copy that it cannot explain on the original. Nothing is pushed to
or edited on the fork.

## Configuration

```yaml
auto_merge:
  fork_prs:
    ok_to_test:
      enabled: true          # default on
      min_age_minutes: 5     # default 5
      repos: []              # empty means every watched repository
    rehome:
      enabled: true          # default on
      max_per_pass: 1        # default 1
```

`HIVE_FORK_PR_AUTOMATION=0` (also `false`, `off`, `no`, `disabled`) is the
process-wide kill switch for both actions.

## Audit lines

- `fork-pr ok-to-test label applied` with `repo`, `pr`, `head`, `author`.
- `fork-pr ok-to-test withheld by the write-back gate` with the gate reason.
- `fork-pr re-homed from fork head` with the guard checks and the adoption
  reason `fork-gate-rehome`.
- Every skip is a debug line with its stable reason from the tables above.
