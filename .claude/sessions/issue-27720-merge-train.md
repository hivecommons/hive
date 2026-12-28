# Session: issue-27720-merge-train (hivecommons/hive#27720)

Branch `issue-27720-merge-train` off `upstream/v6`, PR against `v6`.

## What the issue asked for

Merge trains were switched on for v6 on 2026-12-28; three train pull requests
formed and none landed. Five defects: an approval writes the labels Tide merges
on (dashboard approve + `/hive approve` + the self-satisfy pass), nothing keeps
Tide off a pull request a train will land, a member whose checks only re-run
ends the train, a closed train pull request says nothing, and a red batch of
two does not name its culprit without another build.

## What this branch does

- `hive/merge-train` Tide-hold label (const `TrainPRTideHoldLabel` in
  `pkg/github/train_pull_request.go`), applied by the train build to the train
  pull request and every member, by the self-satisfy pass on a served base
  instead of `lgtm`+`approved`, and by the queue-approval path. Hygiene in the
  self-satisfy pass removes it when the pull request leaves the merge stages
  or the base is no longer served; a member of an open session keeps it.
- Queue path (`QueuePRAutoMergeWithNoteResultAtHead`): on a served base the
  approval is recorded (review/comment) with the hold label, no Tide labels, no
  prow/lgtm binding; `PRAutoMergeQueueResult.TrainQueued` and the dashboard
  answers "approved, lands with the next merge train". Oracle
  `SetTrainPullRequestBases` wired in `syncAutoMergePolicyToGitHubClient`.
- `trainPRMemberEligible` classifies not-green member checks as
  `checks-running` unless a check completed failing; an open session waits
  (bounded by proof TTL, then close + proof cooldown) instead of voiding; a
  running member at build time stops the batch without losing its seat.
- `trainPRVoid` posts one plain comment saying why (all call sites pass their
  reason; "" when the hive did not close the pull request).
- Bisection memory on the session (`BisectFrom`/`BisectCheck`, in the marker):
  when a bisected half merges green and the complement is one pull request, it
  is the culprit — verdict `required-check-failing:<check>` + a comment naming
  the check; the singleton culprit gets the same comment.

## Notes for follow-ups

- The label only binds Tide once it is added to `missingLabels` of the Prow
  query covering the organisation (outside this repository); until then the
  approval changes are what hold.
- Culprit verdicts are per-lane (`noteMergeTrainOutcome`), same as the existing
  singleton-culprit mechanism.
