# Fork PR automation

Prow's trigger plugin used to need a person on every fork PR:

1. Prow runs presubmits on a fork PR only after a trusted user or a PR
   wearing `ok-to-test` releases them. Sixteen fork PRs arrived in two weeks
   and eleven waited for a hand-added label.

The action runs once per sweep pass, over every watched repository, in
`SweepForkPRAutomation` (`pkg/github/automerge/automerge_fork_pr.go`). It
is independent of the merge lanes.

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
| The App's own fork PR is admitted only when `app_own` is on | `bot-author` |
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

## Not configurable: re-homing a structurally blocked fork PR

`auto_merge.fork_prs.rehome` (v5's opt-in for re-homing a fork PR whose only
failing check was the structural fork-head refusal of `native-queue-policy`
onto a same-repository branch) is still accepted in config but has no
effect. v6's takeover is not a config switch and not a re-home of that kind:
a fork PR the hive cannot finish on the fork's own branch is taken over
automatically onto `hive/adopt-<n>` through `supersedeAdoptedPR` after the
`072` dwell (or once its author's relay is away past the adoption clock),
and only while every guard holds: an editable fork, a PR diff that
publishes no fenced-file change (no CI workflow / action file, workflow
boundary guard rule file, or pinned workflow golden file — the
workflow-file fence's list, [#28724](https://github.com/hivecommons/hive/issues/28724)), no sentinel alert, hold (including
`hive-pause/<id>`; a gate label `ready-for-review`/`decision-needed` counts only when a person applied it — the hive's own
gate does not hold its takeover, which only opens a copy PR that still goes through review, and one whose events cannot
be read keeps counting (the takeover is re-read every pass, so a failed read fails closed),
[#29441](https://github.com/hivecommons/hive/issues/29441)) or reviewer hand-off to a person (or a red check only the
fork guard explains), and any test-deleting
diff fence carried so the merge stays a person's. The trade-off is
deliberate (owner decision, hivecommons/hive#25415): the same-repository copy
runs the fork's code with repository secrets, and the recorded diff fence plus
the carried-fence gate are what make that safe. A head that cannot be
taken over stays with its author and escalates to a person at `085` with
`adoption-stalled:fork-rehome-refused`.

## Configuration

```yaml
auto_merge:
  fork_prs:
    ok_to_test:
      enabled: true          # default on
      min_age_minutes: 5     # default 5
      repos: []              # empty means every watched repository
      app_own: false         # default off: also label the App's own fork PRs
    rehome:                  # accepted, no effect in v6
      enabled: true
```

`app_own` (hivecommons/hive#24266) is the opt-in for the one bot author the
label can stand for: the hive App itself. When the App opens a pull request
from its fork of a repository, Prow's trigger gate holds the presubmits for
an `ok-to-test` a person had to add by hand; with `app_own: true` the sweep
releases them under the same rules as anyone else's fork PR — non-draft, not
held, once per head, after the soak, through the write-back gate. Other bots
are never labelled.

`HIVE_FORK_PR_AUTOMATION=0` (also `false`, `off`, `no`, `disabled`) is the
process-wide kill switch.

## Audit lines

- `fork-pr ok-to-test label applied` with `repo`, `pr`, `head`, `author`.
- `fork-pr ok-to-test withheld by the write-back gate` with the gate reason.
- Every skip is a debug line with its stable reason from the tables above.
