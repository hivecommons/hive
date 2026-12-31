# Native GitHub merge queues

## Composable capabilities, not three merge engines

1. **Conventional direct merge:** coordinated, per-repo/base refresh
   ([#15836](https://github.com/hivecommons/hive/pull/15836)) reduces competing
   refresh writers and separates ready seats from pending refreshes. It is
   independently useful without a native queue. Check that PR's merge and the
   deployed version before assuming it is available on a particular hive.
2. **Native GitHub queue:** the admission hand-off shipped in
   [#15308](https://github.com/hivecommons/hive/pull/15308). This page describes
   the accompanying CI/policy integration. It is per-repository opt-in;
   merged code, deployed code, Hive's enabled flag, and GitHub's queue rule
   are four different states. Hive controls admission and repair; GitHub is
   the sole integration/landing writer. Where more than one merge per CI
   cycle is the goal, this is the only mechanism that keeps every merge
   tested on the base it lands on; see
   [ADR-0103](adr/0103-merge-throughput-native-queue.md).
3. **Integration-aware multi-agent orchestration:** planned coordination
   layered on these capabilities, not implemented or selectable here.

Where a base cannot use the native queue and is governed only by Hive's own
current-base rule, Hive can test the next few members of a merge train
together on throwaway refs of its own; see
[Merge train tested as a stack](hive-merge.md#merge-train-tested-as-a-stack).

The existing Features settings panel shows native-queue configuration and
links here. Configuration remains in `hive.yaml`; the panel does not change
GitHub rules or activate a queue. Hive's visual train is not GitHub's FIFO
queue. A pending native group can still block later landings, and a queue's
merge limits combine CI builds only for PRs that are in the queue at the same
time; they do **not** eliminate head-of-line blocking. See
[Merge trains on a queue base](#merge-trains-on-a-queue-base) for how a
train's members enter the queue together.

## Opting in

The hand-off is **off by default** and opt-in per repository. A hive that
never sets `auto_merge.native_merge_queue` sees no behaviour change: no lane
probes a queue, enqueues, withdraws an entry or lists a paused repo's PRs, and
a queue-required base still parks at `merge-queue-required`.

```yaml
auto_merge:
  native_merge_queue:
    enabled: true                 # default false
    repos: [hivecommons/hive]     # owner/repo allow-list; empty = every watched repo
    bases: [hivecommons/hive#v5]  # exact repo#base pairs; branch case is significant
    skip_current_base_gate: false # default false — see "Current-base gate" below
    probe_ttl: 30m                # default 30m — see "API cost" below
```

| Key | Default | Meaning |
| --- | --- | --- |
| `auto_merge.native_merge_queue.enabled` | `false` | Turns the native-queue hand-off on. |
| `auto_merge.native_merge_queue.repos` | unset (every watched repo once enabled) | `owner/repo` allow-list, matched case-insensitively. Repos outside it keep the pre-queue behaviour. |
| `auto_merge.native_merge_queue.bases` | unset (all queue bases in opted-in repos) | Additional exact `owner/repo#base` allow-list. Branch names are case-sensitive. Unlisted bases never enqueue or bypass current-base refresh. |
| `auto_merge.native_merge_queue.skip_current_base_gate` | `false` | Lets a queue-enabled base bypass the `auto_merge.require_current_base` gate and the `behind` update-branch. Off keeps both gates in force on queue bases. |
| `auto_merge.native_merge_queue.probe_ttl` | `30m` | How long one base branch's `isMergeQueueEnabled` answer is reused before it is re-read. |
| `auto_merge.queue_aware_base_sync` | `shadow` | Queue-aware base sync (#22645): `off` keeps today's behaviour, `shadow` only logs and counts each base sync of a BEHIND pull request that a queue-gated base (a `merge_queue` rule whose required checks all run on `merge_group`) would make unnecessary, with an estimated runner-minute cost, and `enforce` skips that sync. The probe reads the branch rules and the newest merge group, independently of `native_merge_queue.enabled`, and caches per base for `native_merge_queue.probe_ttl`. |

Owners can configure the same policy at **Settings → Features → Auto-Merge →
Native GitHub merge queue**, then click **Save**. The enable switch and
“Queue owns freshness” switch are both **OFF by default**. Repositories,
exact repository/base pairs, and the queue-detection TTL are editable there.
Settings refuses enabling without both explicit scope lists, rejects malformed
or wildcard scopes, mismatched repositories and negative/invalid durations,
and preserves omitted fields on partial updates. `0` TTL uses the 30-minute
default. Existing YAML configurations retain their original unscoped semantics
when the optional lists are absent; the Settings enable path deliberately
requires explicit scope.

Saving changes the Hive policy only: it does **not** create a GitHub queue,
change branch protection, set the external freshness variable, deploy code or
attest that prerequisites are satisfied. Follow the pilot rollout below first.
Disabling does not drain existing GitHub queue entries: drain or withdraw them
before rollback. Trust/review/hold/CI/soak and attribution gates remain intact.

## Activity Tracker: observed operation, not a second merge engine

When enabled, **Activity Tracker → ⛓ GitHub merge queues** is a separate
rail beside the merge train rail, outside actual pipeline rows, built from the
tracker's own parts (the merge train rail's head line, the Merged/Merge queue
popover lists, badges and the shared help mark). It reads overview first,
details on demand ([#18702](https://github.com/hivecommons/hive/issues/18702)):

- **One head line for the panel:** how many PRs are queued on how many
  branches, how many test groups are running, how many branches need
  attention, and when the newest check happened. A **?** help mark carries
  every caveat once (membership never inferred from FIFO or ref names;
  candidate checks belong to the synthetic SHA, never the PR head; an empty
  list in an old snapshot does not prove an empty queue; a vanished group ref
  is not a merge or failure receipt; repo filter and page/filter references).
  The caveats are not repeated per branch or per group.
- **One status line per branch that has something to say:** `repo → base`,
  then `2 PRs queued · front #801 awaiting checks, in queue 12m · testing:
  checks running`, then `checked 9m ago`. Entry states are GitHub's own
  (`QUEUED`, `AWAITING_CHECKS`, `MERGEABLE`, `UNMERGEABLE`, `LOCKED`) in plain
  words; an unknown slug is shown as-is, never invented. Branches with
  nothing queued, no live test group and no problem are folded into a single
  `N branches with nothing queued` line (and `N not checked yet` for scopes the
  rotation has not visited), with the per-branch lines behind a click. When
  every branch is calm the panel is that head line plus the folded line.
- **Details on demand**, per branch, behind a `<details>` toggle: the full
  entry order with exact heads and page/filter words, live test groups with
  their proven members (or "members not proven") and the candidate SHA's
  required checks, finished groups as a count, and lifecycle receipts.
- **Age instead of alarm.** Evidence past the six-minute fresh window is the
  documented normal state of a rotating reader, so it reads as `checked 9m
  ago` (plus a dashed `awaiting re-check` badge only when PRs are queued),
  not as a STALE banner. Warning styling (`ham-badge` in the error colour,
  scope name in the error colour) is reserved for real problems: `refresh
  failed`, `GitHub App auth unavailable`, `not checked for 47m` (older than
  the fresh window plus two full rotations of the configured scopes), and
  `checks failed` on a live group.
- **Finished groups are history, not candidates.** A `merge_group` run whose
  synthetic ref is gone or moved is sent with `expired: true` and never drawn
  as a live validation candidate; the panel counts it as `N finished groups
  (outcome not observed)`. It does not claim the group merged or failed; only
  an observed merged receipt means merged.
- **Required-check policy on ruleset-only branches.** Classic protection
  answers `404 Branch not protected` for a branch protected only by rulesets;
  that is "no classic requirements", so the rules read supplies the policy and
  it is known. A `403` or any other classic error still leaves the policy
  unknown, and unknown is never shown as passing.

Readiness/preparation, native admission, candidate testing and an actual
merged receipt remain different states. Linked issue/PR trees are not
reparented or duplicated into pipeline rows; references say whether that exact
repository/PR/head/base is on this page, on another page, or outside the
snapshot/changed. Repository filtering applies to the rail; its references are
not silently dropped by row pagination. The panel stays read-only and performs
no API reads of its own; the observation budgets below are unchanged.

Candidate cards identify actual `merge_group` synthetic refs and SHAs from
authenticated events or Actions runs. **Membership is unknown** unless a signed
event base, the live queue chain, every exact member head's ancestry and a final
unchanged synthetic-ref read all agree. FIFO positions and PR numbers embedded
in ref names are never membership proof. Several observed candidates can appear
in parallel. The CI drilldown reads only the candidate SHA, including required
check names, status, conclusion, producer binding and available job links; it
never substitutes green PR-head checks. Classic protection and applicable rules
must both be readable before required policy is known. Missing/pending/skipped
checks or unreadable policy are never portrayed as passing.

The provider-neutral `forgestate.QueueObservation` contract is read-only and carries
no admission or merge authority. The GitHub adapter feeds an in-memory cache
from the existing governor cycle, at most once per three minutes, rotating
across two scopes per pass with one 45-second background budget. Each scope
reads at most 100 entries and 100 workflow runs; at most four recent candidate
cards and eight member ancestry checks per card are observed. Larger/incomplete
cohorts explicitly report partial coverage rather than implied completeness.
There are no per-render or per-PR observation pollers; OFF performs no
observation API reads. Evidence older than six minutes is explicitly stale;
failed refreshes retain older evidence with unavailable/stale diagnostics.
More than two configured scopes can therefore be stale while rotation catches
up. Observations need App installation read access to queues, Actions,
checks/statuses, contents and branch policy (including Administration read for
classic protection). Verify those permissions explicitly; enqueue permissions
alone do not establish this visibility. Unavailable authentication
or permissions are reported, not silently substituted with configured checks.

Authenticated `merge_group` deliveries retain candidate identities and
`destroyed` receipts. Complete consecutive entry snapshots can establish an entry's
removal, **not its reason**. Only an authenticated merged-PR delivery for a
previously observed exact queued/member head records a merged receipt and its
actual merge SHA. Failed required CI is shown on that candidate; moved/expired
refs do not prove failure, rebuild or merge. No rebuild reason, percentage or ETA
is invented. The last 32 lifecycle receipts and 16 event hints are memory-bounded,
not an exhaustive durable audit. At most 32 scope snapshots are retained;
evicted or not-yet-observed configured scopes report unknown. Missed deliveries and restart gaps remain
explicit. Configure delivery of `merge_group` and `pull_request` events to the
existing authenticated webhook endpoint for full event evidence; discovery
without a signed group base intentionally leaves member mapping unknown.

## How it works

Automerge sweeps detect a PR's target queue with GraphQL
`PullRequest.isMergeQueueEnabled`. Once the lane's existing approvals, trust,
holds, review, CI and soak gates allow a merge, Hive calls
`enqueuePullRequest` with `expectedHeadOid` set to the validated head. GitHub
runs the merge group's checks and performs the eventual merge. Branches without
a queue keep the direct REST merge path.

Hive uses its GitHub App installation transport. Static tokens (including a
workflow's `GITHUB_TOKEN`) retain the existing direct-merge behavior and
`merge-queue-required` refusal, since workflow-token events cannot reliably
start `merge_group` workflows. The App installation must grant the existing
merge permissions (`contents: write` and `pull_requests: write`). Permission
or GraphQL failures are surfaced as queue failures; Hive never falls back to
bypassing a detected queue. This change does not request wider App permissions.

Already queued PRs are left in place. The sweep reason reports
`native-merge-queued: queued (position N, STATE)` and maps to
`stage/100-merge-queue`; enqueueing does not emit a completed-merge event or
close an issue. The stage observation carries the reason to the dashboard.

When the owning lane rejects a PR because it lost merge eligibility — a hold
or `do-not-merge`/`needs-human` label, a removed merger label, a missing,
untrusted or stale queue approval, changes requested, a draft or closed PR, a
release in progress on the repository, a human-merge-path match, a workflow or
action change no owner approved on this head (unless a trusted merger queued
that exact head, or it is a branch-promotion pull request the workflow-file
fence exempts: one a GitHub App opened that carries only what its protected
`source` branch already took, where that `source`'s pull-request protection
requires at least one approving review — a `source` requiring zero approvals,
or one whose protection cannot be read, is withdrawn like any unapproved
workflow change), or a
breaking-change title or `auto_merge.human_merge_labels` label (such as
`needs-owner-merge`) — Hive rechecks the entry's enqueuer and withdraws it only if it belongs to
this App (a `Bot` enqueuer whose login matches the App's slug). Every other
reason, including transient refusals such as `behind`, `not-mergeable`, pending
checks, a moved head, API read errors, author-routing skips and Hive's own
native-queue outcomes, leaves the entry for GitHub's queue to settle. Entries
from a person or another App are preserved.
The queued sweep also withdraws this App's entries on opted-in repositories
that are paused or have automerge disabled. Every enqueue and dequeue uses the
existing mutation boundary, including its write denials. The log line
`native merge queue entry withdrawn` records every withdrawal.

Reconciliation is periodic/event-driven, so a gate change can race GitHub's
eventual merge. To narrow the window, a `pull_request` `labeled` delivery on
an open PR in a repository and base in scope wakes the lanes for that PR at
once (`queue_label_nudge` in the webhook response), with or without the
forgestate cache; labels the hive's own App adds are skipped. Before this,
a hive without the cache saw the label only on its next lane tick (about two
minutes on a twenty-repository hive, up to fifteen): projectbluefin/testsuite#1235
merged 71 seconds after a person added `hold`. The lane still needs a few
seconds and GitHub may finish the merge group first.

Every lane enqueues as the same App, so the entry alone cannot say which lane
holds it. A removed merger label or a missing, untrusted or stale queue
approval speaks only to the queued (`lgtm`) lane's own authority: the queued
lane withdraws for one of those reasons only when no other lane vouches for
the entry. A lane vouches when its last pass found the PR's current head
eligible and in the queue; its vouch lapses when that lane next finds the PR
ineligible (one of the withdrawal reasons above), or 30 minutes after the
lane last queued it. A transient outcome on the vouching lane, such as a
failed GitHub read or pending checks, leaves its vouch in place. So an approved contributor-lane PR
that also carries `lgtm` stays queued instead of being withdrawn and
re-enqueued every few minutes, which cancelled its merge group each time
([#22294](https://github.com/hivecommons/hive/issues/22294)). Vouches live in
memory, so after a restart the queued lane withdraws as before until the other
lane's next pass. A hold, a change request, a draft or closed PR and the other
eligibility losses above withdraw the entry whichever lane holds it.

A queue-required base reports `mergeable_state: blocked` (or `behind`) until
the PR merges through the queue, so on a queue-enabled base the queued lane
does not treat those states as `not-mergeable`. A failed queue read keeps the
non-queue behavior.

## Current-base gate

The `auto_merge.require_current_base` gate and the `behind` update-branch stay
in force on a queue-enabled base exactly as on any other base: a behind head
is updated (or parked) before it is enqueued. The merge group does test the
merged result itself, and a pushed head drops the PR from the queue, so an
operator who prefers to let the queue own freshness can set
`auto_merge.native_merge_queue.skip_current_base_gate: true`. That bypass is
explicit and hive-wide for opted-in repos; it is never implied by the presence
of a queue.

If GitHub's merge queue then removes the hive's own entry without merging it,
the hive remembers that head for 30 minutes and does not queue it again: a
behind head gets the update-branch the bypass skipped, and any other head
reports `native-merge-queue-rejected` until it changes or a person acts. A
removal by the hive itself or by a person is not counted. An entry somebody
else queued counts the same way when the merge queue itself removed it and
GitHub names the current head as the one that entry held. When the last good
queue read, under an hour old, reported that rejection for the head, a pass
whose queue read fails reports it again instead of the read failure (see
the merge-method paragraphs below).

"Behind" here is read from a compare of the head with its base, not only
from `mergeable_state`: a base whose rules do not require up-to-date branches
reports a behind PR as `blocked`. When the removal reason is `failed_checks`
and the head is behind, the mark does not lapse after 30 minutes. A head
stays behind until it changes, so the hive keeps trying the update-branch
instead of queueing the same head again
([projectbluefin/utah-packages#1217](https://github.com/projectbluefin/utah-packages/pull/1217)
was re-queued about every 35 minutes for 12 hours). If GitHub refuses the update,
the PR reports why, for example `workflow-permission` at
`stage/085-needs-decision`, and waits for a person to update the branch, or
for a new base to retry the update against. Any other removal reason, and a
head that is not behind, keeps the 30-minute recheck.

That recheck is the retry for a flaky merge-group check, and a head that is
not behind gets it once per base tip. Every lane that queues a PR reads the
base branch tip while it holds a rejection: the self-authored,
trusted-author and contributor lanes from the compare above, and the human
label-queued lane, which has no behind update, from the same compare made
for this alone. The hive records the tip with the rejection. When the merge
queue removes the same head with `failed_checks` a second time on the same
base tip, the mark no longer lapses after 30 minutes: a merge-group check
that fails for a reason the PR does not carry (a broken dependency, a red
base) fails the same merge every time, and each round costs a full
merge-group CI run. Once the compare has confirmed the tip (the pass after
the failure is seen; until then the base may have moved under the retry),
the PR moves to `stage/085-needs-decision` with
`native-merge-queue-rejected-repeatedly`, and its comment links the
repository's merge-group runs. The merge group runs on a `gh-readonly-queue`
ref, so the PR's own checks do not list it. The comment does not name the
failing check: that would take another GitHub call.

Nobody has to remember to queue it again. Such a failure is often fixed
somewhere else (a dependency rebuilt in another repository, an outside
service back up) while the PR and its base stay as they are, so the hive
retries the same head on its own on a slow backoff: 2 hours after the second
failure, then every 6 hours. Two hours gives a rebuild elsewhere time to
land; six hours picks a fix up within a working day for about four
merge-group runs a day, where the 30-minute loop bought about forty-eight. A
retry that passes merges as usual; one that fails again is back at
`stage/085-needs-decision` on the next pass and waits 6 hours. The backoff
is fixed in code, not a setting.

A person who knows the cause is fixed does not have to wait. Two things
make the next lane pass queue the head again, when they come after the
failure: **Retry now (the cause is fixed)** on the dashboard's 085 row
(which approves the head; Give direction and Let hive decide are off on that
row), or a `/hive decision approve` comment on the PR. A plain approving
review on GitHub does not start a retry. A push or an update-branch (a new head) retries at once too and
starts over with the 30-minute retry. A base that moves past the head takes
the update-branch path above in the lanes that have it; the label-queued
lane, and a base tip that moves without leaving the head behind, re-queue
the head at once. A first rejection whose base tip was never read (the compare
failed), and any removal reason other than `failed_checks`, keep the
30-minute recheck every time. A repeated rejection whose tip the compare
cannot confirm still reaches a person: after 10 minutes it is reported as
`native-merge-queue-rejected-repeatedly` on the last known tip.

The repeated-failure bound counts a second failure only for an entry the hive
queued itself. Another actor queueing the PR (a person, or a Prow or Tide
merge bot) is not stopped; if the merge queue removes that entry at the current
head, the hive holds the head as rejected, as above. While that entry sits in
the queue the PR reads `native-merge-queued` at
`stage/100-merge-queue`. When GitHub removes it the PR returns to 085; the
stage-flap guard can hold it at 100 for up to 15 minutes on the way back.
The same brief 100 is seen during each of the hive's own slow retries.

This also holds for a pull request the hive would not merge itself, such as
a contributor's PR at `stage/090-ready-for-human-merge` that a maintainer
approved and put in the queue by hand, on a repository and base opted in to
`auto_merge.native_merge_queue` with App authentication. GitHub stops
computing mergeability while a PR is queued, so the contributor lane sees
`mergeable_state: unknown`. It then reads the queue entry once, and when the
PR is still at the head the lane read, it reports `native-merge-queued: already queued (position N, STATE)` and
the PR moves to `stage/100-merge-queue`. The Overview card shows it under
Will merge on its own ("In GitHub's merge queue; it merges when its checks
pass."), not in Needs a person, and the Activity Monitor names GitHub's
merge queue as what moves it next, not tide. The read never queues,
withdraws or updates anything. It is skipped for a base the cached probe
says has no queue, and on the observe-only pass of a repository whose
auto-merge is off: such a PR keeps its stage there and the card's "Merge by
hand", as before. A PR whose head moved since the lane read it is not
reported as queued. (GitHub's own `headCommit` on a queue entry is the merge
group's commit, not the PR's, so it is not compared.) An entry the hive's App queued itself keeps the hive's own `native-merge-queued: queued` reason, so a rejection of it is still reported as before. The lane ran none of its gates on such a pass,
so the merge train keeps the lane's earlier verdict on the head.

When that entry leaves the queue (a merge-group check failed, or the person
took it out), mergeability is known again and the PR goes back to the stage
its gates give it, 090 for a person's merge. Going back to 090 or 085 that
way is a hand-back, not a regression: no regressed mark, no regression note
on the PR and no unexpected-transition log. Leaving the hive's own entry is
booked as before.

Gaps that remain:

- A repository or base that is not opted in, or a hive without App
  authentication: the PR stays at 090 while it is queued, and the card
  lists it under "No rule matched".
- A person-queued PR that reaches 090 before the lane looks at its
  mergeability: a contributor PR with a breaking-change title or an
  `auto_merge.human_merge_labels` label (the lane's prefilter sends it to
  090 first), and the trusted-author and self-authored
  lanes' human-merge paths (a breaking-change title, an
  `auto_merge.human_merge_labels` label, a human-merge path). Those keep
  reading 090 while queued, and the card's "No rule matched" row is
  unchanged for them.
- For up to the stage-flap guard's 15 minutes after the entry leaves, the
  PR can still read 100 and the card can still say "In GitHub's merge
  queue".

The memory is in-process, so a restart empties it. Marks that wait for a
change or a slow retry (a behind head's rejection too) are pruned only after
24 hours idle once the memory holds 1024 entries, instead of after 30
minutes.

### After a restart

A rejected head is not queued again just because the hive restarted. Two
records outside the memory survive: GitHub keeps the event for each removal
from the queue, and the hive's mutation journal keeps each of its own
enqueues with the head it pinned. On the first pass after a restart that
would queue a PR, the hive reads both. When the PR's latest removal was by
the merge queue itself, and the journal shows that the hive queued this same
head just before that removal, the head counts as rejected, as if the hive
had watched it happen:

- That pass reports `native-merge-queue-rejected` and queues nothing.
- The next pass compares the head with its base. On a lane that updates
  branches, a behind head gets the update-branch described above. A branch
  the hive leaves to its dependency bot (Renovate's, for example) is not
  updated and waits as `behind` until the bot or a person pushes a new head,
  and the hive asks the bot for that push
  ([A dependency bot's rejected behind head](#a-dependency-bots-rejected-behind-head)).
  A behind head that the queue rejected is not queued again on a timer.
  Before the hive rebuilt rejections after a restart, a restart was the
  only thing that ever queued it again.
- A head that is not behind waits 30 minutes from that first pass and is
  then queued once, as its retry.

Each time this happens the log has the line
`automerge native queue entry recognised from the mutation journal`.
It costs no GitHub call: the queue read the hive already makes returns the
PR's last two removals with their times, and the journal is a local file.

Before, the hive counted only removals it had watched, so every restart
queued each rejected head once more. A dependency bot's branch that was
behind its base, and that the hive does not update, failed the same
merge-group run after every restart.

A merge-queue removal that the journal does not account for (somebody else
queued the entry, or there is no record of the hive's enqueue) still counts
when GitHub names the current head as the one the removed entry held. The log
line is then `automerge native queue rejected head queued by another actor`.
A removal by a person or by the hive itself, and a head that changed after the
rejection, are not counted after a restart, exactly as before one.

The retry bookkeeping does not survive a restart. The other three cases below
are limits of the journal: they matter only when GitHub names no head for the
removal, and then the head is queued once more.

- **The retry bookkeeping.** Which head and base tip already spent the
  30-minute retry, and how many slow retries followed, is forgotten. A head
  parked with `native-merge-queue-rejected-repeatedly` goes back to
  `native-merge-queue-rejected`, waits 30 minutes and is queued once; if
  that fails, the slow backoff starts again at 2 hours. That is at most one
  extra merge-group run per such PR per restart (it was two).
- **Enqueues older than the journal keeps.** The journal drops an applied
  operation 7 days after its last change of state, and its oldest ones
  sooner once it holds 20000 operations. The journal cannot account for a head
  whose enqueue is older than that.
- **A hive without a journal.** With `convergence.mode: off` nothing is
  journaled. The default mode, `shadow`, journals.
- **An enqueue whose outcome was uncertain.** When GitHub's answer to an
  enqueue was ambiguous, the journal records it as unknown, not applied.

### A dependency bot's rejected behind head

The hive never updates a dependency bot's branch itself: Renovate stops
maintaining a branch once someone else has committed to it. So a bot's head
that the merge queue rejected and that is behind its base waits as `behind`
for the bot to rebase it. Renovate does not rebase a branch that is merely
behind by default, so before, such a PR waited until a person ticked its
rebase box.

The dependency-bot sweep now asks the bot to rebase that head once, as soon
as the lanes hold it: when the merge queue removed an entry for
this exact head with `failed_checks` and a lane's compare found the head
behind its base. It reads the lanes' own mark, so a rejection rebuilt from
the journal after a restart counts too, and it does not wait for
`governor.dependency_bot_rebase_after_s` or for GitHub to say `behind`
(a queue base whose rules do not require up-to-date branches says
`blocked`). The request is the one the sweep makes for a stranded branch:
it ticks Renovate's rebase/retry box, through the `bot_rebase_request`
write-back kind, and only that line of the description changes. The request
is recorded per head with the stranded-branch records, so it is made once
per head, a restart does not make it again, and the bot's new head starts
over. The log line is
`ticked Renovate's rebase/retry box on a PR the merge queue rejected as behind its base`.

The hive still never updates, pushes to or re-queues that head. The bot is
not asked when `bot_rebase_request` would refuse, for a branch that carries
someone else's commit other than a merge of the base (the bot's regeneration
would drop it), or for a PR with no rebase/retry box: such a PR goes to a
person at once, with a comment saying the merge queue removed it and why the
bot was not asked, and `needs-human` (hand-off reason
`merge-queue-rejected-behind`). Before, nothing happened and the PR sat at
stage 100, shown as merging on its own, with no one told
(projectbluefin/utah-packages#1417, hivecommons/hive#21665). A Dependabot PR
is left out (the lanes update a Dependabot branch themselves), and so is a
rejection whose head is up to date with its base. A person's PR is
unchanged. A head the bot has not moved one window after the request goes
to a person too: where GitHub reports the PR `behind`, through the sweep's
usual stranded hand-off; on a base that reports it `blocked`, with the
`merge-queue-rejected-behind` hand-off. That hand-off ends only when the
head changes, since a `blocked` base gives no other sign that the branch
caught up.

## API cost

Each `isMergeQueueEnabled` probe is a GraphQL read. The answer is cached per
`owner/repo#base-branch` for `auto_merge.native_merge_queue.probe_ttl`
(default 30 minutes), so a sweep over many PRs on one base costs one probe,
not one per PR; a read failure is not cached. The per-held-PR entry
reconciliation, the extra `GET /pulls/{n}` the queued lane needs to run it
on a prefiltered PR, and the 10-minute paused-repo PR listing all run only on
repos that opted in through `auto_merge.native_merge_queue`. While the merge
queue's rejection of a head is remembered, each pass of the self-authored,
trusted-author and contributor lanes compares that head with its base (one
REST compare); the same compare supplies the base tip that bounds the
retry, so in those lanes the bound adds no GitHub call. The label-queued
lane made no compare before: it now makes one REST compare per pass while
it holds a rejection whose tip is still unknown or that is repeated, and
none while a first rejection with a known tip waits out its 30 minutes. A
head parked with `native-merge-queue-rejected-repeatedly` keeps one compare
per pass in every lane, which is how the hive sees the base move.

Queue rules choose the merge method. Where Hive elected a merge commit to
preserve mixed authorship and DCO attribution, the queue must use `MERGE`;
otherwise Hive reports `native-merge-queue-method` rather than enqueueing.
Like a direct merge GitHub refuses because the merge method is disabled, the
PR parks at `stage/085-needs-decision` for a person, with the `merge-method`
explanation: change the queue's merge method to `MERGE`, or merge it by hand.
Hive reads the queue's method only after its own CI gate passed, so a check
still red on the commit does not move the PR off that stage, as for the
review refusal below; the comment's head line names it.
The refusal is remembered for 30 minutes per head, so the queue's method is
not re-read every sweep; a new head or the recheck window reads it again.
The refusal is a definite answer, not an error, on every pass: the first
one, each recheck that finds the same method, and a recheck whose method
read fails while the refusal is fresh (last read under an hour ago). A
recheck that finds `MERGE` lets the PR go on to the queue. Because the
method is re-read only on the 30-minute recheck, a person who changes the
queue's method is seen at the next recheck, not on the next pass. A pass the
stage engine sees as errored is read as a lane that tripped, and with the
commit approved and green that is a weak
`stage/080-awaiting-merge-admission`. Before, the recheck reported the same
refusal with an error every 30 minutes, so the PR read 080 for one pass and
085 on the next, whichever sweep (the tick pass or the queued sweep) ran the
recheck. With `auto_merge.require_current_base` on, a pass that reports the
refusal without an error releases the base-preparation slot the PR held,
so the first refusal of a commit releases it one pass earlier than before;
a pass that returns an error keeps the slot.

A failed queue read (GitHub answering the GraphQL read with a 5xx, a
timeout) can report the answer of the last good read instead of the read
failure. The hive keeps, per PR, what its last good queue read returned.
When that read is under an hour old, was for the commit the lane evaluated,
and parked the PR on the queue's answer (the method refuses the commit:
`native-merge-queue-method`; the merge queue rejected it:
`native-merge-queue-rejected` at 100, `native-merge-queue-rejected-repeatedly`
at 085, see [Current-base gate](#current-base-gate)), the failed pass
reports that reason, without an error. Any other last good read clears it:
the PR in the queue (whoever queued it), no queue on the base, a moved
commit, an enqueue or an error. So a refusal the hive still remembers but
the last good read did not report (a person queued the PR by hand, the
queue was turned off) never comes back on a failed read, and one for an
earlier commit never counts. The next good read decides. Before, the read
ran first and any failure reported `native-merge-queue-read`, which moved a
parked PR to 080 for a pass on every 504. Otherwise read and enqueue
failures (`native-merge-queue-read`, `-enqueue`) are reported with their
error as before, and a read failure never parks a PR at 085: the stage pass
reads the pass as a lane that tripped (080 for a commit that is approved and
green). A failure to read the queue's merge method is a read failure too,
not a refusal, and is reported as `native-merge-queue-read`, except on the
recheck of a fresh refusal the hive holds for the commit.
An enqueue GitHub refuses with "All comments must be resolved" or "A
conversation must be resolved before this pull request can be merged." (the
base requires conversation resolution; GitHub uses both wordings) is not an
enqueue failure: when every open
thread is the hive's own and marked non-blocking the hive resolves them and
enqueues on the next pass (`review-threads-resolved`), including a thread
only the pull request's author replied in, once the commented lines changed
or the hive approved a newer head after the reply; when a thread only a
person can clear is open the PR parks at `stage/085-needs-decision` with
`unresolved-review-threads`, remembered per head for 30 minutes; and when
nothing explains the refusal it retries after 5 minutes (`review-threads-pending`),
parking after three tries. With `review.severity.block_at: P3` no hive
thread is non-blocking, so such a refusal always parks. See
[The hive's own review threads](review-bot-threads.md#the-hives-own-review-threads).
An enqueue GitHub refuses with "All comments must be resolved" (the base
requires conversation resolution) is not an enqueue failure: when every open
enqueues on the next pass (`review-threads-resolved`); when a thread only a

Required workflows must subscribe to `merge_group` in addition to their PR
triggers. `v2-ci.yml`, `v2-tests.yml` and `go-security-analysis.yml` subscribe
to `merge_group: {types: [checks_requested]}`. Their default checkout tests
the synthetic `github.sha`, not a member's head. Group events always select
the full suite/scans, including coverage; the PR-only affected-package and
out-of-scope shortcuts do not apply. Distinct groups use independent run IDs
and cannot cancel each other. Failure issue creation/publishing stays scoped
to its existing push/schedule events; candidate test jobs have read-only
tokens. The coverage reporter's write permissions are job-scoped, not
inherited by group test jobs.

### Enqueues GitHub does not accept

Before this, Hive named one enqueue refusal (unresolved conversations,
above). Any other one came back as `native-merge-queue-enqueue` with an
error, and Hive sent the same enqueue again on every pass: one PR produced
about 950 refused mutations in 16 hours. A base whose rules require approving
reviews would have done that for every PR that passed Hive's own gates
before a person approved it.

Hive now asks GitHub once per commit, and GitHub's answer decides what
happens next.

**Hive always sends the first enqueue for a commit.** The queue read Hive
already makes for each PR also asks for GitHub's `reviewDecision` (one more
field, no extra call), but that value never stops an enqueue on its own. A
GitHub App that the base's rules allow to bypass the review requirement is
enqueued as before, even while `reviewDecision` reads `REVIEW_REQUIRED`. If
GitHub accepts the enqueue, nothing changes and nothing is remembered.

**A refusal while a review is outstanding is the review refusal.** When
GitHub refuses the enqueue on one of its rules for the PR (a GraphQL error
typed `UNPROCESSABLE`) and `reviewDecision` reads `REVIEW_REQUIRED` or
`CHANGES_REQUESTED`, the two together name the reason, whatever words the
refusal uses. The PR parks at `stage/085-needs-decision` with
`merge-refused:review-required`: the same reason, and the same request for a
person's approval, as a direct merge GitHub refuses for a missing review.
On the dashboard both read as waiting on that approval: the Overview card
puts the PR under Approve, not Decide, while GitHub's review decision still
waits on an approval. A refusal under `CHANGES_REQUESTED` stays under Decide
([dashboard.md](dashboard.md)).
Hive does not enqueue that commit again while `reviewDecision` stays the
same. The approval changes it, and Hive enqueues on the next pass. A new
commit, or a change in the PR's `mergeable_state`, also tries again at once.
Without any of those, Hive tries once more after 30 minutes, the same window
as on a direct merge, which picks up a changed rule or a newly granted
bypass.

A check that is red on the commit does not move the PR off that stage. Hive
sends the enqueue only after its own CI gate passed, and that gate reads the
base's required checks, so a check still red is one the queue does not wait
for: Hive enqueues past it as soon as the approval is there. The PR stays at
`stage/085-needs-decision` with the request for the approval, and the
comment's head line still names the red check (`2/3 checks green, red: e2e`).
Before, such a PR was labelled `stage/070-fixing` under
`check-failing:<check>`, as if that check held the merge, and the approval
was never asked for. On another bot's PR nothing was fixing the check
either, since Hive pushes nothing to it. On Hive's own PR the agent that
opened it is still asked to repair a red check: that request reads the
PR's checks, not its stage.

One limit: the gate is only as exact as the required set it read. Where Hive
could not read the base's required checks, or gated on the configured
`auto_merge.required_checks` list in their place, a check the base requires
may still be red when Hive enqueues. GitHub then refuses the enqueue for that
check, and while `reviewDecision` reads `REVIEW_REQUIRED` or
`CHANGES_REQUESTED` the refusal is still named
`merge-refused:review-required`: Hive names any `UNPROCESSABLE` refusal that
way while a review is outstanding. The red check is named in the comment's
head line, and GitHub keeps refusing the enqueue for it after the approval.

This naming depends on GitHub reporting a review decision for the PR. A
refusal in the words GitHub uses on a direct merge ("At least 1 approving
review is required ...") is treated the same way when `reviewDecision` shows
nothing outstanding. GitHub's wording for the enqueue refusal has not been
seen in a log yet. Where GitHub reports no review decision and the wording
is not recognised, the PR is not named as waiting on a review: it waits
under the backoff below, with GitHub's text in its reason.

**A refusal for a failing required check asks a person.** GitHub can
refuse the enqueue because a check the base requires failed on the commit,
although Hive's own CI gate passed it: `Pull request has failing required
statuses and Pull request Required status check "<check>" is failing.`
Only those words identify it; the queue read carries no check state. The
PR parks at `stage/085-needs-decision` with
`merge-refused:required-check-failing:<check>` (the bare
`merge-refused:required-check-failing` when GitHub names no check). Hive's
GitHub App cannot re-run a check, so the comment names the check, links
the PR's checks, and asks a person to re-run it or push a fix. Hive does
not enqueue that commit again until the commit changes, the PR's
`mergeable_state` or `reviewDecision` changes, Hive's own CI read of the
commit shows that check itself red or running (it failed there too, or a
re-run started; another check that is not green does not count, and a
refusal that names no check waits for the other triggers), or 30 minutes
have passed. The summary alone (`has failing required statuses`) beside a
required check GitHub says is still `expected` is a missing check, not
this refusal, and backs off as before. A refusal while a review is
outstanding is still named as the review refusal above. Before this was
named it waited under the backoff below at `stage/100-merge-queue`, and
the Overview card said the PR merges on its own: a fork PR whose required
check failed was retried once an hour for 13 hours.

A refusal of another kind is never read as a missing review, whatever
`reviewDecision` says. `FORBIDDEN` (the App may not enqueue) and `NOT_FOUND`
back off under their own text, so a lost App permission does not read as "a
person owes an approval".

**Any other failed enqueue backs off.** The same commit waits 2 minutes
after the first failure and twice as long after each further one. The wait
stops growing at 1 hour when GitHub refused the enqueue, and at 15 minutes
when the outcome is uncertain (see the table below). A new commit, a change
in the PR's `mergeable_state` or `reviewDecision`, or the PR entering the
queue starts over, and an accepted enqueue clears the wait. A single passing
failure therefore delays a merge by 2 minutes at most. While it waits, the
PR stays at `stage/100-merge-queue`, a merge train does not wait behind it,
and its reason carries GitHub's error text:
`native-merge-queue-enqueue: last try failed (<error>), next try 4m after it`.

What the log and the mutation journal show depends on what GitHub answered.
A refusal is a GraphQL error typed `UNPROCESSABLE`, `FORBIDDEN` or
`NOT_FOUND`: GitHub turned the enqueue down, so nothing was queued. Anything
else (a network error, a 5xx, a rate limit, a GraphQL error with no type)
may or may not have queued the PR, and is reconciled on the next try as
before. Its 15-minute cap keeps a waiting retry under the journal's
30-minute stuck-operation report.

| GitHub's answer             | Mutation journal | The pass that made the call                              | Longest wait | Log line, once per wait                                                    |
|-----------------------------|------------------|----------------------------------------------------------|--------------|----------------------------------------------------------------------------|
| a refusal, review missing   | not applied      | `merge-refused:review-required`, no error                | 30 minutes   | INFO `automerge native queue enqueue refused for a missing review`         |
| a refusal, required check   | not applied      | `merge-refused:required-check-failing:<check>`, no error | 30 minutes   | INFO `automerge native queue enqueue refused for a failing required check` |
| a refusal, any other reason | not applied      | the backoff reason above, no error                       | 1 hour       | WARN `automerge native queue enqueue refused, backing off`                 |
| anything else               | uncertain        | `native-merge-queue-enqueue` and the error               | 15 minutes   | INFO `automerge native queue enqueue failed, backing off`                  |

A PR that is already in the queue is left alone, whatever its
`reviewDecision` says. The waits are kept in memory, like the other
remembered refusals, so a restart tries each waiting commit once more.

## Required checks and provider boundaries

The existing eleven v5 checks cannot simply be required under their old
names on a group SHA. Probot DCO (App **1861**) checks PR commits; GitHub
Actions (App **15368**) cannot legitimately impersonate that provider on a
synthetic commit. PR verifier/changelog/attribution checks also need real PR
metadata, not a fabricated last-member PR event.

`native-queue-policy.yml` owns the **new** `native-queue-policy` check:

- On `pull_request` (earlier runs on `pull_request_target`, which GitHub blocks
  by default on public repositories from 2026-12-02, are still accepted as
  replay evidence), it executes only the trusted base's validator
  and waits up to 20 minutes for the five existing policy checks on that
  exact PR head. No candidate code is executed; tokens are read-only.
  The wait is a wall-clock budget (`EVIDENCE_WAIT_MINUTES` in
  `.github/scripts/native-queue-policy.cjs`) kept inside the job's
  `timeout-minutes`, so a provider that never reports ends the check as a
  named failure, `Evidence wait expired after 20 min: <what was missing>`,
  which says that it is not a verdict on the PR and that no source change is
  requested. It never ends as a job-timeout cancellation with no reason
  ([#26079](https://github.com/hivecommons/hive/issues/26079)).
  `verify PR contents` is accepted from either provider: a commit status of
  that context created by the configured App bot, or a check run of the
  retired `pr-verifier.yml` (events `pull_request`, `pull_request_target` or
  `workflow_dispatch`) on a head that already carries one. Since that
  workflow was retired
  ([#19040](https://github.com/hivecommons/hive/issues/19040)) the hive's
  status is the only evidence a new head gets, so a creator login must be
  configured in one of two places. The gate resolves it in order: the
  repository variable `HIVE_PR_GATE_CREATOR_LOGIN` when non-blank, then the
  `creator_login` field of the checked-in `.github/hive-pr-gate.json` read
  from the trusted base checkout (its path is overridable with
  `HIVE_PR_GATE_CONFIG`). The file exists because fork-originated
  `pull_request` runs never receive repository variables, so the variable is
  empty for them
  ([#21074](https://github.com/hivecommons/hive/issues/21074)) while the base
  checkout is always available. With neither source naming a login the hive
  status provider is not configured and `verify PR contents` stays missing.
  The login is compared exactly (case-insensitive); there is no wildcard, and
  a status from any other creator is always ignored.
  Label, edit, or unlabel events re-trigger this workflow and serialize behind
  any in-flight run (the concurrency group is per-PR and never cancels
  in-progress); the queued run re-reads mutable PR state after the prior run
  finishes, preserving fail-closed semantics. Labels the policy never reads
  (`size/*`, `dco-signoff`, stage labels, ...) skip the wait: the job replays
  the latest completed `native-queue-policy` `success` on the same head,
  still checks the live PR for holds, draft and head moves, and re-validates
  the five policy checks on that head — a provider re-run red since the
  original verdict fails the job instead of being replayed. When there is no
  prior success to replay (never evaluated, or the last wait failed or timed
  out), a policy provider is still pending or missing on the head, the DCO
  provider reports UNKNOWN, or GitHub returns a 5xx, the job falls through to
  the full wait so a stale verdict is never pinned onto later cosmetic flips.
  `hold`, `needs-human`, `release-in-progress` and `do-not-merge*` flips
  always get the full wait.
- On a PR event, a head held **only** by `hold` or `do-not-merge/hold` is
  reported as held, not failed: the evidence is validated in full exactly as
  for an unheld PR, and when it is green the check passes with a `HELD:`
  notice and job summary saying the PR is not admitted while held. A red,
  missing or UNKNOWN provider still fails it. Any other blocking label
  (`needs-human`, `release-in-progress`, other `do-not-merge*`), a draft, or a
  moved head/base still fails closed. Before this, a forgotten hold on an
  all-green PR read as a red CI check for hours. The hold still blocks
  landing: every merge-group run re-reads each member's labels with the
  strict rule below, a Tide deployment's label query excludes held PRs, and the hive's
  merge sweep never takes a held PR.
- On a group it executes the event's trusted `base_sha` validator. It reads
  the live queue prefix ending at the event's exact synthetic head,
  verifies contiguous membership and the base/head commit chain, and checks
  **every** member, not the PR number encoded in the temporary branch name.
  Each current member head must be an ancestor of the synthetic head.
- Every member must have all eleven original check results on its exact
  head from the expected App. Actions results additionally bind to their
  actual workflow file, event, head, matching check-suite ID and exact job's
  `check_run_url` through the Actions API. A copied `details_url` or check
  name is not proof of membership in that workflow. Only technical PR jobs may
  carry their existing path-scoped `skipped` result; the five policy proofs
  require `success`. No missing, neutral, failed or unavailable evidence is
  treated as success. The verifier retains its existing advisory behavior;
  this bridge does not turn its underlying implementation into a strict
  content validator. Dependabot runs that same trusted PR-target verifier
  rather than skipping it; skipped policy evidence is never exempted by actor.
- One narrow exception replaces probot `DCO` (#17030): a PR whose head
  branch is exactly `sync/v5-to-v6` in this repository, whose base is `v6`,
  and which was opened by `github-actions[bot]` (the `v6-topup.yml`
  identity). Every PR commit except the head must be reachable from `v5`
  (compare API `v5...<sha>` is `behind`/`identical`), and the head must be
  the top-up's two-parent merge of `v5` history onto `v6` history. Those
  commits already passed v5's DCO gate and probot cannot be repaired
  PR-side, so the latest prow `dco`
  commit status created by `kubestellar-prow[bot]` must be `success` instead;
  a `dco` status from any other creator is ignored. Any unmet condition falls
  back to requiring probot `DCO`. The check output names the DCO path taken
  and, on fallback, why.
- A second narrow exception covers the v6→v7 sync (#28430): a PR whose head
  branch is exactly `sync/v6-to-v7` in this repository, whose base is `v7`,
  and which was opened by `github-actions[bot]` (the `v7-sync.yml`
  identity). Every PR commit except the head must be reachable from `v6`,
  and the head must be the sync's two-parent merge of `v6` history onto `v7`
  history. Those commits already passed v6's DCO gate, and probot cannot be
  repaired PR-side: the v6 squash merge authors each carried commit with the
  PR author's account email while the branch commits kept their pushers'
  `Signed-off-by` email forms, so probot's exact-email match stays red on
  every regenerated head while the repository's own account-matching rule
  ([dco-multi-author-signoff.md](dco-multi-author-signoff.md)) judges those
  same sign-offs. Prow posts no `dco` status on the v7 line, so this shape
  replaces probot `DCO` with the still-required `Sign-off survives the
  squash` check rather than a prow status. Any unmet condition falls back to
  requiring probot `DCO`; the check output names the DCO path taken and, on
  fallback, why.
- Both exceptions verify the carry commit by commit while the REST commit
  listing is readable, and structurally once it reaches its 250-entry cap:
  the REST endpoint stops at 250 commits, and a sync pull request that stays
  open long enough to carry more than that has a list no branch-side push
  can shorten (#28430). Past the cap the head's own parents are checked
  instead — the first parent reachable from the base line, the second from
  the source line — which implies the same property the per-commit walk
  proves (a two-parent merge contributes no commits of its own besides
  itself, so every other commit in the PR's list is base- or
  source-reachable, and the base-reachable ones are not in the list). Any
  doubt — a different head shape, a parent that has drifted off its line, an
  unreadable list — still falls back to requiring probot `DCO`.
- A forward-merge PR (head `sync/vN-to-vM*` or `topup/*`) must land by merge
  commit. On a group, every member head must already be an ancestor of the
  synthetic head; a squash or rebase queue never contains the PR's own head, so
  for these heads the failure names the merge-method violation (#18931) rather
  than the generic "not contained" error. Neither narrow DCO exception above
  covers a forward merge that carries a history-restoring ours-merge (that
  commit is not on the source line); such a PR needs probot `DCO`, so its
  flagged inherited commits are remediated by their own authors (see
  [v5-sync-policy.md](v5-sync-policy.md#dco-on-top-up-prs)).
- Draft/held PRs, changes requested, dismissed approvals and approvals on an
  old head fail closed on every merge group (a PR-event run reports a plain
  hold as held, above). A `pull_request_target` run on an already closed or
  merged PR (re-fired by a post-merge label or comment edit) passes as a
  no-op before any eligibility or evidence check; on `merge_group` a closed
  PR still fails closed. Membership and mutable PR/review state are re-read
  before success, and the synthetic ref must still name this group.
  Missing/pending evidence has a bounded wait; API errors, inconsistent
  membership and untrusted provenance fail the check (a 5xx and a rate-limit
  refusal are waited on like pending evidence, below). A later owner rerun
  must read current evidence again; it cannot bless a vanished group.
- A late hive status does not strand the check
  ([#26079](https://github.com/hivecommons/hive/issues/26079)). The hive's
  `verify PR contents` is a commit status, and a commit status does not fire
  `pull_request`: when it lands after the wait ended, nothing used to
  evaluate the head again, and an approved PR kept a red required check with
  every provider green. Two rules cover it:
  - When the hive's PR gate cannot record `PR Type` or `PR Issue` it posts
    `verify PR contents` as `failure` with a description starting
    `The hive could not record`, and replaces it on a later pass. The policy
    waits on exactly that status like a missing one and names it in the
    pending message. Any other hive `failure`, and every `error`, is still
    the PR's verdict and fails at once. The wording only classifies a
    non-passing status; it can never supply evidence.
  - `native-queue-policy-reevaluate.yml` runs on the `status` event, which
    GitHub delivers only to the default branch's copy of the workflow, and
    checks out that branch only. When the configured App bot's own newest
    `verify PR contents` status on a commit reads back as `success`, it
    looks at the newest `pull_request` run of `native-queue-policy.yml` on
    that exact commit and re-runs its failed jobs if that run was
    `cancelled`, `timed_out`, or failed on an expired evidence wait (the
    `Evidence wait expired` annotation on the policy job). A run that is
    still going, already green, or red for a reason of its own (a draft, a
    hold, a red provider) is left alone, and a run is never taken past 3
    attempts. The re-run is the policy job itself, reading every provider on
    the exact head again: the re-evaluator supplies no evidence and no
    verdict. Set the repository variable `HIVE_NATIVE_QUEUE_REEVALUATE=off`
    to keep it reporting what it would do without re-running anything.
- A spent API budget is not a verdict
  ([#26198](https://github.com/hivecommons/hive/issues/26198)). The policy
  job reads the REST API with the workflow token, whose budget is per
  repository and per hour and is separate from the hive App's. On 2026-12-22
  82 PRs opened in 30 minutes spent it, GitHub refused the reads with
  `API rate limit exceeded for installation`, and the required check went red
  on approved PRs with nothing to fix. Now:
  - A refused read (403 or 429 with `x-ratelimit-remaining: 0`, a
    `retry-after` header, or GitHub's rate-limit wording) is pending
    evidence. The wait sleeps once, to just past the reset GitHub named, and
    reads again. A 403 without any of those is still a hard failure.
  - When the reset falls after the 20 minute wait, the job ends at once as
    `Rate limited: ...` instead of holding a runner. It is a failure, never a
    pass: no evidence was read. The job uploads a `native-queue-rate-limited`
    artifact (an upload spends no REST budget) to mark the run.
  - `native-queue-policy-rate-limit-sweep.yml` runs every 15 minutes from the
    default branch. It re-runs nothing while fewer than 200 requests are left
    of the budget; otherwise it lists the marker artifacts of the last 3
    hours and re-runs the failed jobs of each marked `pull_request` run of
    `native-queue-policy.yml` that is still failed, was marked by its latest
    attempt, and is under 3 attempts, at most 20 per pass and newest first.
    A pass with nothing marked costs one listing. It honours
    `HIVE_NATIVE_QUEUE_REEVALUATE=off` like the re-evaluator.
  - A cosmetic label flip whose replay is refused falls through to the same
    wait instead of failing.
  - The wait spends less: a finished Actions provider is bound to its
    workflow run once per job, not on every poll, and the poll interval grows
    from 15 s to 30 s after 2 minutes and 60 s after 6 minutes. A wait that
    runs out makes about 30 polls of 3 to 4 calls where it made about 80 polls
    of about 10.
  - The hive reads a job that failed on GitHub's rate-limit refusal, or on
    the `Rate limited:` failure above, as infrastructure, like a git-transport
    fault: its bounded CI re-run paths re-run it instead of returning the PR
    to a fixer (`apiRateLimitSignatures` in
    `src/pkg/github/ci_git_transport.go`).

Hive's per-head author trust, internal reviewer verdicts, admission approvals,
soak and mutation boundary remain authoritative **before enqueue**. The
bridge does not recreate Hive's private approval store or invent another
reviewer. Admission loss is also reconciled by Hive's App-owned withdrawal;
[#15781](https://github.com/hivecommons/hive/pull/15781) is a rollout
dependency for release-freeze and human-merge-path withdrawal. It is not
included in this implementation. A label/approval/config change after the
final reads can race GitHub landing; neither this check nor periodic
withdrawal is an atomic lock spanning two systems. An urgent stop must
remove entries/disable the GitHub queue, not merely wait for a Hive sweep.

### Equivalent check mapping (manual migration)

Do **not** change live protection until the rollout below. The intended v5
required set is seven contexts, all bound to GitHub Actions App **15368**:

| Required on PR **and** group | What it enforces |
| --- | --- |
| `native-queue-policy` | PR-head `gate` (`docker.yml`), external `DCO`, `changelog-fragment-guard`, `verify PR contents`, `Sign-off survives the squash`; on groups, all eleven original member-head proofs plus live membership/holds/reviews |
| `build-and-test` | Real synthetic-group build/validation (`v2-ci.yml`) |
| `test` | Real synthetic-group aggregate; fails on missing/failed shards (`v2-tests.yml`) |
| `coverage` | Real synthetic-group shard profiles and unchanged package floors (`v2-tests.yml`) |
| `golangci-lint` | Real synthetic-group lint (`go-security-analysis.yml`) |
| `gosec (insecure patterns)` | Real synthetic-group security analysis |
| `govulncheck (known vulnerabilities)` | Real synthetic-group vulnerability analysis |

The five replaced names **continue to run on PR heads** and are transitively
required by the new owned check; DCO has not been removed as a logical
requirement or relabeled as an Actions result. Do not retain those five as
direct group requirements without a supported provider implementation: that
would deadlock the queue. Do not add fake success statuses to get past it.
Do not bind `native-queue-policy` to Probot. Any `auto_merge.required_checks`
override must agree with the new required set; original member evidence is
still checked by the bridge. Non-pilot branches retain their current rules.

## Pilot rollout

No deployment, repository-variable update, branch-rule mutation or runtime
enablement is performed by this code. An owner must do the following, in order:

1. Land and deploy #15836 first, and land #15781 plus this integration with
   their latest-head CI green. Keep native queue disabled during preparation.
   Do not cherry-pick or silently bundle those other branches. A Go fixture
   repair on #15836 is independent of this integration.
2. Confirm the trusted base contains the new workflows and validator. Obtain
   a real green `native-queue-policy` PR-target run on a disposable v5 PR,
   including DCO from App 1861 and all original PR checks. This initial
   integration PR cannot demonstrate its new PR-target base workflow until
   that workflow exists on v5. Test a multi-member group in a controlled
   queue pilot before expanding beyond one member; mocked fixtures are not
   proof of GitHub's live membership/commit-chain representation.
3. In repository **Settings → Branches → v5 protection → required status
   checks**, first add `native-queue-policy` (GitHub Actions) **alongside**
   all eleven old checks. Confirm an ordinary PR passes all twelve. Preserve
   every other protection, including `strict=false` and current review
   policy; do not broaden bypass actors. Ensure the owner/reviewer workflow
   fence protects changes to these trusted workflows/scripts.
4. Configure the external writer's repository Actions variable, initially
   inert unless a real queue is detected:

   ```sh
   unset GITHUB_TOKEN && gh variable set HIVE_NATIVE_QUEUE_FRESHNESS \
     --repo hivecommons/hive --body 'hivecommons/hive#v5'
   ```

   This is a space-separated, **case-sensitive** `owner/repo#base` allow-list.
   Set Hive's repository allow-list to `[hivecommons/hive]` and explicitly
   set `skip_current_base_gate: true`, leaving `enabled: false` for now.
   The workflow variable alone cannot enable a queue or Hive admission.
5. In **Settings → Branches → v5 protection**, in a single saved rule edit,
   enable **Require merge queue** and replace the old eleven-check binding
   with the seven-context mapping above, each with expected source
   **GitHub Actions**. The new owned gate is already verified and required
   before this edit; never remove old bindings first in a separate save.
   If the UI/plan cannot express this, stop rather than leave an interval
   with incomplete requirements. Use **MERGE** (merge commits), build
   concurrency **1**, minimum merge group size **1**, maximum **1** for
   the first pilot, and a check timeout exceeding the 25-minute policy job
   budget plus runner wait. Keep “only merge non-failing pull requests”
   enabled. Build concurrency counts groups, not individual runner jobs.
   Do not change rules for v6 or any other repo/base.
6. Only after that GitHub rule is saved, enable Hive:

   ```yaml
   auto_merge:
     native_merge_queue:
       enabled: true
       repos: [hivecommons/hive]
       bases: [hivecommons/hive#v5]
       skip_current_base_gate: true
       probe_ttl: 30m
   ```

   Hive probes actual queues per base; only v5 has a queue in this pilot.
   Other bases keep direct merge and coordinated refresh because they are
   outside the explicit base allow-list. Do **not** enable a v6 queue until
   its separate rollout is ready. Allow for probe-cache expiry
   (or a controlled owner restart) before diagnosing stale queue detection.
7. Enqueue one signed, reviewed PR through the App. Record its expected head,
   enqueuer, synthetic SHA, all seven group checks, merge method, resulting
   commit and issue closure **after actual merge**. Exercise an intentionally
   failing check, hold/review withdrawal, and the external updater on both
   v5 and a non-queue branch. A queued membership observation is not merge
   evidence. Expand concurrency/member count only after the controlled
   multi-member test validates every member head and earlier-member failure.

The safe initial method is **MERGE**, preserving existing commit authors and
their DCO trailers. A repository-wide squash preference does not override
the mixed-authorship guard. Keep existing `merge-method/merge` attribution
decisions; do not rewrite sign-offs or drop authors merely to make admission
green. A queue configured for SQUASH/REBASE can still park mixed-authorship
PRs at `stage/085-needs-decision`.

### One freshness owner

`pr-auto-update.sh` normally retains its push file-intersection and
shared-incident recovery behavior. Only an exact allow-listed repo/base
**and** a successful live `isMergeQueueEnabled` probe suppress author-head
updates, including incident recovery. This covers waiting PRs, not just
members already enqueued. A queue-read error in an opted-in repo stops the
writer rather than guessing “direct mode”. Outside that allow-list, or on
a positively detected non-queue base, behavior is unchanged.

The variable and Hive's explicit `skip_current_base_gate` must be activated
together as above. #15836 owns conventional direct-mode preparation;
GitHub owns opted-in queue freshness. Existing return-to-author repair
handles rejected/broken heads; there is no second fixer or merge engine.

## Merge trains on a queue base

A merge train (PRs on one base whose changed files overlap) keeps its order
on a native-queue base, but it no longer feeds GitHub's queue one PR at a
time ([#26268](https://github.com/hivecommons/hive/issues/26268)). Before,
only the train's front was enqueued and every sibling stayed at
`merge-train:queued-behind` until the front had merged, so GitHub's queue
never held more than one of the train's PRs and the train took one full CI
run per member, end to end.

Now a seated sibling goes to its lane's normal path, which enqueues it,
once every member ahead of it in the train is in the queue on the hive's
own entry at the head the train seated. The train enters GitHub's queue in
the hive's order, one member after another, and GitHub tests each entry
together with the entries ahead of it in a merge group, with no new head on
any PR branch. The hive never asks GitHub to jump the queue: a jump rebuilds
every merge group in flight. A sibling keeps waiting behind the front, as
before, when:

- the base has no merge queue, the repository or base is not in
  `auto_merge.native_merge_queue`, or the hive has no App transport;
- the sibling conflicts with its base;
- a member ahead of it is not in the queue on the hive's entry at its
  current head: still being evaluated, an enqueue GitHub refused or
  rejected, an entry a person or another App made, a moved head, or a
  verdict from a different lane;
- the pass is observe-only.

Every enqueued member still passes its lane's own gates (approvals, trust,
holds, review, CI, soak), and the withdrawal rules above apply to each
entry. GitHub's queue removes a member whose merge group fails and rebuilds
the groups behind it; the hive's train then re-plans without it. With
`skip_current_base_gate` off, a behind sibling is still brought up to date
by the lane before it is enqueued, exactly as any other PR on the base.

There is no separate switch: turning `auto_merge.native_merge_queue` off for
the repository or base restores the front-only train.

## Shared files that conflict across concurrent PRs

A file that every PR edits sends each queued PR into a conflict as soon as the one ahead of it merges (hivecommons/hive#20678). Two kinds of file cause this most often in target repositories.

**Per-PR agent session notes.** Agents used to append one entry per PR to `.claude/session-summary.md` or `.claude/memory/corrections.md`. The hive now gives agents the following rules in the `${GH_AUTH}` block of every kick that can push, in the operations and telemetry policies (which carry no `${GH_AUTH}`), in the rebase-resolve and review-fix rework prompts, and in the contributor-relay task prompt:

- Keep this PR's notes in a file of their own (`.claude/sessions/<branch-name>.md`, keyed by the branch because the PR has no number before it is pushed) or out of the repository. This holds even where the repository's own `AGENTS.md` or `CLAUDE.md` says to append to a shared notes file.
- When a shared notes file conflicts, keep every entry from the base branch, and never delete another session's notes. Notes a person or another agent wrote stay exactly as they are.

These are prompt rules. Nothing mechanically rejects a PR that deletes base-branch notes, so a repository that wants a hard guarantee needs a check of its own. The ACMM `acmm:session-summary` and `acmm:session-continuity` criteria accept `.claude/sessions/` as well as the single files, and the gap issue the hive opens asks for the per-PR layout. `acmm:correction-capture` already accepts any file under `.claude/memory/`. Per-PR files accumulate; pruning them, for example after merge, is the repository's choice. A repository should also update its own instructions if they tell agents to append to a shared notes file.

**Test-coverage floors.** A floor file such as `.github/test-floors.json` that every test-adding PR bumps conflicts in the same way. When several PRs land together, the resolved floor ends up as the higher of two numbers rather than either PR's real count. This belongs to the target repository's CI, so the hive does not pick a fix. The options are:

- Raise floors in a post-merge job on the default branch instead of in each PR.
- Store one floor file per module, or per PR, so concurrent PRs touch different files.
- Have the floor check accept "at least the base branch's floor" in a PR, and bump the floor after merge.

## Diagnostics and rollback

- If the authoritative DCO App cannot enumerate a large PR's complete commit
  history, admission reports **DCO provider unavailable / verdict UNKNOWN**
  and remains blocked. Follow the [provider diagnosis and recovery runbook](operator-reference/dco-provider-unavailable.md);
  a provider enumeration failure does not request a PR source change or permit
  substitution of the lowercase prow `dco` status outside the narrow
  `sync/v5-to-v6` forward-merge path above (the `sync/v6-to-v7` exception
  substitutes no status at all; it only drops probot `DCO` for the
  still-required `Sign-off survives the squash` gate).
- Inspect the PR's exact-head checks and the **group SHA** checks separately.
  A green member head does not establish green integration evidence.
  `native-queue-policy` logs the failing provider, provenance, membership,
  hold or review condition. An unknown/changed GitHub queue schema fails
  closed and needs investigation; it is not permission to bypass the gate.
- A group waiting on `DCO` or another old policy name indicates an incomplete
  binding migration. A missing build/test/security context indicates workflow
  trigger, permission, runner or checkout failure. Read the actual run;
  do not infer success from absence.
- A pending GitHub-hosted policy job can delay the queue independently of
  self-hosted build capacity. The policy's minimal read token must read
  queues, PRs/reviews, check runs and Actions provenance; permission failures
  stop validation. Workflow-file push permissions are also required to land
  this integration.
- To roll back, first disable new Hive admissions and remove/stop GitHub queue
  entries through the owner UI (disabling Hive alone does not stop entries
  already owned by GitHub). In one v5 rule edit restore the original eleven
  required check bindings and remove **Require merge queue**; preserve all
  other protections. Remove `HIVE_NATIVE_QUEUE_FRESHNESS`, restore
  `skip_current_base_gate: false`, and leave native admission off. The
  external updater resumes only after actual queue detection says false;
  clear/expire Hive's probe cache. Conventional coordinated refresh remains
  available. No history rewrite is needed.

Workflow-trigger diagnosis is not automatic in the Hive runtime.
See GitHub's [merge queue guide](https://docs.github.com/en/repositories/configuring-branches-and-merges-in-your-repository/configuring-pull-request-merges/managing-a-merge-queue)
and [GraphQL pull request reference](https://docs.github.com/en/graphql/reference/pulls).
