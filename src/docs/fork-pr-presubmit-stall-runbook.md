# Fork PR stalled on Prow presubmits — recovery runbook

A fork PR from a contributor agent who is not an org member can pass every
GitHub Actions check and still sit unmerged: Tide reports
`Not mergeable. Jobs <names> have not succeeded` and the board shows a check
such as `CI 10/11 · 'verify PR…'` with no link
([#17451](https://github.com/hivecommons/hive/issues/17451), seen on #17359,
stuck about four hours). Two independent gaps cause it; this runbook is how an
operator clears each by hand until they are closed in code.

## 1. Confirm the diagnosis

```bash
gh pr view <n> --repo <org>/<repo> --json labels,reviewDecision,statusCheckRollup
gh pr view <n> --repo <org>/<repo> --comments | grep -i -E "tide|not mergeable|restricted to collaborators|NOT APPROVED"
```

| Symptom | Meaning |
|---|---|
| Tide says `Jobs X, Y have not succeeded` and `X`/`Y` are absent from the PR's checks | Prow never ran the presubmits: the PR has no `ok-to-test` label. This is a missing check, not a failing one. |
| Prow replied `changing LGTM is restricted to collaborators` or `NOT APPROVED … please assign <owner>` to a comment posted by the hive App | A dashboard-relayed `/lgtm` or `/approve` posted by the App itself is ignored: the App is neither a collaborator nor in `OWNERS`. A person's dashboard approval is different — the approver is checked as Prow would check them (write access, an OWNERS approver of every changed path, not the PR's author) and told plainly when their approval changes nothing on GitHub (see [the activity monitor's Prow paragraph](dashboard-sections/activity-monitor.md)); with `review.operator_approval_labels.label_write` on — the owner's confirmation, off by default — an approver the checks take ends with `lgtm` and `approved` on the pull request. |

## 2. Start the presubmits

The merge sweep also applies the `ok-to-test` label itself, once per head, to a non-draft, non-held fork PR from a human author after a short soak; see [Fork PR automation](fork-pr-automation.md) for the conditions, skip reasons and kill switch. Check its audit lines before acting by hand.

The contributor lane now posts `/ok-to-test` itself, once per head, on a fork PR it admitted whose author is not an org member or collaborator ([#17474](https://github.com/hivecommons/hive/issues/17474); see [hive-merge.md](hive-merge.md)). This step is needed only when that did not help: the PR carries the hive's `needs-human` note saying Prow rejected the App (`Cannot trigger testing until a trusted user`, or cncf/prow-github-actions' `Cannot /ok-to-test because …`) or that an earlier post had no effect (no `ok-to-test` label and no presubmit after 10 minutes), or the lane did not admit the PR.

A human with write access comments on the PR. This is Prow's `/ok-to-test` (trigger plugin, shows as Tide `Jobs X, Y have not succeeded`), not the same-repo `hive-ok-to-test` GitHub Actions workflow (shows as `workflow-approval-required:<ctx>`; see [github-app-setup.md](github-app-setup.md)), which never covers fork heads:

```text
/ok-to-test
/test all
```

Tide cleared within about 90 seconds in the observed case. Re-check after every
push: the label persists, but confirm that the jobs Tide named now appear on
the head commit.

## 3. Apply the approvals as a person

Do not rely on the dashboard's "approve" action for a Prow-gated repository
until it reports Prow's reply. Post `/lgtm` and `/approve` yourself, as a user
who is a collaborator and listed in `OWNERS`, then confirm the `lgtm` and
`approved` labels exist on the PR. If Prow answers `please assign <owner>`,
ask that owner to comment `/approve`.

## 4. Permanent fixes (not done by this runbook)

- Done in #17474: the contributor lane posts `/ok-to-test` once per head on an
  admitted non-member fork PR. Making the hive App (or contributor agents) a
  Prow trusted user remains a Prow configuration choice; until then Prow
  rejects the App's command and step 2 applies.
- Done in #18608: once Prow has refused the App anywhere in a repository, the
  lane skips the first `/ok-to-test` on later fork PRs there and leaves the
  needs-human note directly; step 2 applies to those PRs too.
- Relay `/lgtm` and `/approve` with the approving human's token, or add the
  hive App to `OWNERS`; surface Prow's rejection reply on the board instead of
  showing "approved".
- Link Tide's status description on the board so a missing presubmit is
  distinguishable from a failing check.

These are tracked in #17451; remove the matching manual step above when each
one lands.
