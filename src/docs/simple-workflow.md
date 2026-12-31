# Simple workflow

`hub.workflow_mode: simple` makes the hive follow five rules from issue to merge. The default is `detailed`, which keeps every hold its own setting describes.

Stages: Open, Actionable, Claimed, PR in progress, CI, Review, Merge. Two side states: Needs decision and On hold.

## The five rules

1. Every item that is not on hold and does not need a decision is being worked on or is on offer to all workers. Only a live claim keeps an item from workers, and claims expire.
2. CI red: the pull request goes back to PR in progress, on offer. CI green: it goes to Review.
3. Review approves: merge. Review asks for changes: PR in progress, on offer. Review has a question for the owner, or a sentinel flag: Needs decision.
4. Needs decision: the owner approves, sends the item back, or keeps it. Let hive decide does the same on the owner's behalf.
5. On hold: only a person puts an item there, with the `hold` label.

## Turn it on

Send this as an owner. It applies at once, without a restart:

```http
PUT /api/config/governor/hub
{"workflow_mode": "simple"}
```

Send `"detailed"` to go back. Simple mode does not change any other setting, so the old values apply again.

## What simple mode switches off

| Hold | In simple mode |
|---|---|
| The author's clanker is online, the author is not an owner, or the pull request waits at `stage/071-needs-author` | Any worker may take the fix |
| The author's first refusal, `contribute.rework_takeover: false`, another contributor's turn | Off |
| `contribute.rework_requeue_interval` and `contribute.relay_rework_max_handouts` on lane rework | Off; the loop guard below replaces them |
| A pushed head that is red or has changes requested | On offer. When the change request is its only problem and other reviewers have not answered yet, it waits for them, at most 10 minutes after the last answer |
| A conflicting pull request, at any stage | On offer |
| A head deferred to an incident | On offer; the turn is counted |
| A waiting member of a merge train | On offer |
| Completion, no-pull-request, failure and reclaim cooldowns | Off; the turn is counted |
| An open dependency | On offer |
| An umbrella issue with no open sub-issue | On offer |
| The stall budget (needs-human after repeated cycles) | Off; the cycle count stays on the row |
| The backoff after a worker vanished | Off |

## When a worker cannot act

One report is enough. The item goes to Needs decision with the worker's sentence, and no worker is offered it again until something changes. The exception is a `not_writable` report on a pull request whose author has a relay connected: it binds only the worker that made it, and you are not asked (see below the table).

A report of "nothing to change" on a pull request, or the loop guard's spent turns, asks only while something still blocks it: a conflict, a red or cut-off check, a change request, or a person's own `/hive decision` on that head. On a clean head it is the answer. The pull request goes on to review or the merge queue with no label and no question, and a direction the hive gave itself is closed and spent turns start over ([#28236](https://github.com/hivecommons/hive/issues/28236)).

| The worker reports | On a pull request | On an issue |
|---|---|---|
| `not_writable` | It may not push to the branch | |
| `superseded` | A merged pull request already carries the change. The row says whether the hive could confirm that all of it is on the base branch | |
| `no_work_needed` | Nothing to change at this head. A report on a conflict that has since cleared is not kept (see below) | Nothing left to do. The hive closes it when it can verify the merged pull request and the report does not say that work is left, otherwise the row offers Close. A report of the worker's own failure does neither (see below) |
| `blocked` | A person, or something outside the pull request, has to act first. Taken from a relay's fix task and from the CI lane | The next step is a person's, or is outside the repository. A report that starts with an open issue or pull request waits for that item instead of asking at once; the owner is asked after 14 days of waiting, or at once when that wait would not end (see below) |

A `not_writable` report is about the worker that made it: another login may be able to push the same branch.
While the author of the pull request has a relay connected, you are not asked: the pull request stays on offer to every other login that can push it, the author's included, and the reporter is neither offered nor granted that head again ([#27988](https://github.com/hivecommons/hive/issues/27988), [#28233](https://github.com/hivecommons/hive/issues/28233)).
The limit on turns that move nothing still holds: once a head has used them, no worker is offered it and you are asked, as for any other pull request.
With no relay of the author connected, the pull request waits on you as above.

A `no_work_needed` report on an issue whose reason is the worker's own failure (its claim is not live, its push was rejected, its pull request could not be opened) is not a finding about the issue ([#27695](https://github.com/hivecommons/hive/issues/27695)). It counts as a turn that left no pull request: that report does not ask you and does not offer Close, and the issue goes back on offer. When the worker had pushed a branch named for the issue, the hive tries to open the pull request from it.

A `no_work_needed` report on a pull request that was handed out for its conflict alone is not a finding once GitHub shows the conflict gone ([#28105](https://github.com/hivecommons/hive/issues/28105)). Nothing is recorded, you are not asked, and the pull request goes on to its checks and review. The report is kept when another defect is known, when checks on that head were cut off, or when GitHub cannot say that the conflict is gone.

A `no_work_needed` report on a red head is answered by the hive first ([#27632](https://github.com/hivecommons/hive/issues/27632)). The worker may not re-run a job, so the hive re-runs the red runs itself, at most `auto_merge.ci_rerun.max_per_head` times per run (default 2), and meanwhile the row's wait (`simple.wait`) reads *hive re-runs its CI* (or the chevron reads *CI · re-running a check*) with no `needs-human` on the pull request, because that label would stop the re-run. The re-run has an hour to start, and once CI ran again each re-run the head may get has an hour more. You are asked when the head is still red afterwards, and at once when no re-run will come (the re-runs are spent, only cancelled runs are left, or GitHub refused the re-run); the question names the checks. `auto_merge.ci_rerun.enabled: false` switches this off, and a repository below the level the write-back gate asks for a CI re-run asks you at once, as before.

The hive does not ask you for a step it may take itself. Before it asks about a pull request it works out what **Let hive decide** would answer. Where that answer is only to send the pull request back to be rebased, to send it back to get CI green, or to hand the hive's own pull request back to its fix lane, the hive does that now: it posts the decision, the report is answered, and the pull request goes back on offer with its turns counted anew. No `needs-human` is put on. This happens at most `auto_merge.ci_rerun.max_per_head` times on one head (default 2); the next time you are asked, as below. A check that was cut off (cancelled, timed out or stale, with nobody having chosen to cancel it) is re-run by the hive before any of this, whether or not a worker asked. With the [retries](#a-pull-request-workers-cannot-move-is-retried-not-asked-about) on, which is the default, a pull request workers cannot move does not reach that ask: it is offered again or taken over, an adoption by the hive included. Otherwise you are still asked at once when the answer would be anything else (an approval, a close, with the retries off an adoption, an owner-only or person-only question), when the report is `superseded` or `blocked`, or is a `not_writable` while no relay of the author is connected ([above](#when-a-worker-cannot-act)), when the pull request carries a hold, `needs-human`, `needs-owner`, `decision-needed`, `human-only`, a `do-not-merge` label or a sentinel flag, when the write-back gate does not allow the hive an unasked note on that pull request, and when a worker said the head only needs a re-run that GitHub refuses the hive (the App has no Actions write on the repository): only a person can re-run it then. What the hive posts for such a step says that the hive decided with nobody asked. Each step is in the audit log (`hive_auto_action`) and in the pull request's action history, and the row carries it as `auto_action`. `auto_merge.ci_rerun.before_asking: false` restores asking every time. The details are in [hive-merge.md](hive-merge.md).

### A pull request workers cannot move is retried, not asked about

A pull request that workers could not move goes back on offer by itself ([#28269](https://github.com/hivecommons/hive/issues/28269)): when their turns are spent, one found nothing it could change, one may not push, or CI stays red over five commits. The first `hub.pr_takeover_limit` rounds (default 1) follow at once. After that each waits longer than the last, from `hub.pr_wait_recheck` (1 hour), doubling up to `hub.pr_retry_pause_max` (6 hours). Logins that have not had this commit go first, and each worker is told what the earlier ones reported. A fork nobody here may push to is superseded by the hive's own pull request on the author's commits. Where GitHub refuses the hive that (the pull request changes workflow files) or the fork allows no maintainer edits, another connected worker carries it on under its own login, a different one each round: it pushes the fix, or opens a pull request that supersedes this one and keeps the author's commits. That is only done for an author the merge lanes trust, and either way CI runs afresh. A branch that is red only for want of a re-run GitHub refuses the hive goes to a worker too, whose push starts CI again.

#### When no worker may push the fix, the hive carries it on

Some pull requests need a push that no worker may make ([#28951](https://github.com/hivecommons/hive/issues/28951)):

- a check reads the commit messages ("Sign-off survives the squash", "ai-credit / No AI credit lines in commits"), and only the owner of a branch may rewrite them
- every login that tried may not push to the branch

Offering such a branch to the next worker cannot help. So the hive does this instead, by default:

1. **The author goes first.** From the first report they have `hub.pr_copy_after` (30 minutes). Their own relay may push the fix meanwhile. The branch is not offered to anybody else, and the row reads *hive takes it over from* the author *at* the time. Its hover says what the author would have to do.
2. **Then whoever can push it carries it on.** The hive opens its own pull request on the same commits. Authors, dates and sign-offs stay, and only message lines that credit an AI tool are taken out. That copy is the hive's own pull request, so what it still needs is offered as usual: to the hive's own agents, and to workers that can push there with their own login or a lent key. Where the hive may not push the copy (it changes a workflow file, or an earlier try failed), a connected worker that can carries the change on in a pull request of its own.
3. **The original stays open** until the copy merges, with a comment that links the copy. Then the hive closes it.

Nobody's branch is rewritten, and nothing is pushed to the author's branch.

**A row does not wait for ever.** When another login may still push to the branch, the others are offered it first. If the row is unchanged for `hub.pr_stuck_after` (1 hour) and nobody who can push it took it, step 2 follows. The same goes for a head that needs its messages rewritten and that no worker reported on.

**Who is not carried on this way.** The guards are read when the hive decides and again right before it opens the copy, so a flag or a new commit in between stops it. An author the merge lanes do not trust, a pull request a person wrote by hand, a hold, a security flag, and a repository where adoption is off or asks first. A fork keeps the rule above, with its own checks. The copy passes the same review, checks and merge gates as any other pull request, and an open change request is carried over to it. When a person, the hive or a worker the hive handed it to already opened a pull request that supersedes the original, or one that closes the same issue, no copy is made. The row then says which pull request has the change, and the hive asks for nothing more while that one is open. When it closes unmerged, the hive goes on as above. When it is merged, or when the commits can never be copied, you are asked, with the reason.

`hub.pr_copy_after: off` goes back to offering the branch to workers in rounds. `hub.pr_stuck_after: off` removes the time limit on an offer.

The newest 20 attempts are kept: who took it, with which model, when, and how it ended. The row's history and *Who has been on this* list them. Between rounds the row reads *stuck* and its hover says how often it failed, over how long, and when it is offered again. A pull request failing for longer than the longest pause is counted in the health line (*3 PRs failing for over 6 h*).

Nobody is asked about any of this. Where *Let hive decide* would be the only button on a row, the hive takes that step itself, unless it would approve, merge, close or lift a label. You are still asked about a security flag, an outside contributor's pull request, a hold or an instruction of your own, a worker's note that asks something, a `superseded` or `blocked` report, a workflow file no connected worker can push, and a fork no connected worker can carry on. `hub.pr_takeover_limit: -1` switches the retries off and asks at once.

### What the question does to the item

The hive adds `needs-human` and one comment with the same sentence. A pull request goes back on offer when it gets a new commit. Under `no_work_needed` it also goes back when a reviewer asks for changes, it starts to conflict, or a check ends differently; its author's own relay is offered a base merge when the base moves ([below](#a-red-head-nobody-could-change-is-offered-again-when-its-base-moves)); under `superseded`, `not_writable` or `blocked` those signals change nothing, and the report stands until the head moves — a new review, conflict or check result does not alter what the worker found. Either goes back on offer when you decide, or take `needs-human` off.

The hive's own park also ends without you ([#26768](https://github.com/hivecommons/hive/issues/26768)). When its adjudicator clears the head — a repair or de-escalate verdict, which adds `reviewer-passed` — and every required check is green on that head, the hive takes the `needs-human` it put on back off. That covers a park from a worker's report and from the loop guard below alike. A `needs-human` a person added is not the hive's to take off, and an issue the loop guard parks waits for you as before: only a pull request comes off this way.

The adjudicator is not needed when the question answers itself. The hive takes its own `needs-human` off a pull request when the head moved, or the check the worker reported about ended differently, or the worker's report says nothing is left to change and nothing blocks the head, and every check seen on the current head passed. That covers the reports a green head answers — `no_work_needed`, the loop guard's "could not move it", and `not_writable`; a report that asks whether to close the pull request (`superseded`) or waits on another item (`blocked`) keeps its `needs-human` until you decide, however green the head is. One `blocked` report is different: on a head with nothing wrong but red checks the worker waited for a CI fix elsewhere, so that park ends once a new commit is on the branch and its head is green ([#27998](https://github.com/hivecommons/hive/issues/27998)). A `blocked` park recorded before that rule keeps waiting for you. A sentinel flag that is only a notice does not keep it on; a sentinel alert does. When the head it was about is gone, those three end at once, whatever the new head still needs: a conflict, a red check or a change request there is a worker's ([#28265](https://github.com/hivecommons/hive/issues/28265)). On the same head it stays on while a check is red, cancelled or still running, the branch conflicts, a review asks for changes or a worker holds the pull request. On any head it stays on while a review asks for a person, a worker reported on the new head, a supersession question is open, or somebody labeled it `needs-human` again or sent it to a human from the dashboard. It also stays on when the hive cannot read its escalation ledger (`/data/metrics/fix-streaks.json`): the ledger may hold a later request for a person. The pull request then goes on through Review and Merge as usual.

Your review is an answer too. When you leave a *changes requested* review on the current head after the hive parked the pull request for `no_work_needed` or the loop guard, the hive takes its own `needs-human` off and the pull request goes back on offer, for up to 5 more turns. The review must come from an owner, member or collaborator of the repository. A `needs-human` somebody added again, a hold, a security alert or another open question still keeps it on, and a review does not answer `superseded` or `not_writable`.

With `auto_merge.ci_rerun` on, a `no_work_needed` report on a red head does not ask you at once. The hive re-runs the red runs first and asks an hour after the report if the head is still red or the re-run has not finished.

### A red head nobody could change is offered again when its base moves

A `no_work_needed` report on a red head used to stand until somebody re-ran CI by hand, because the hive's App may not start a re-run. Merging the base in starts CI again and brings in what was fixed there. So once the base branch has a new commit after the report, the head is offered again for one job: *Base merge only* ([#27998](https://github.com/hivecommons/hive/issues/27998)).

- **Only the author's own relay is offered it.** Every other worker still finds the head withheld. With no relay of the author online nothing is offered here: the takeover clock runs as before, and the hive's copy is on a branch of its own.
- It is not offered while a check that is red on the pull request is red on the base too. The one exception is a `native-queue-policy` red only because the pull request wears `needs-human`: that label alone keeps the check red, also on the base, and the offer is made anyway when the check's own message says the pull request is held by that label and no other ([#28170](https://github.com/hivecommons/hive/issues/28170)). Red for any other reason it still counts.
- One report earns one offer, open for `governor.labels.stage.contributor_grace_online` (default 2h) and handed out at most twice. A pull request gets at most 3 offers in 24 hours, so a check that keeps failing asks you.
- The hive learns of the new base commit from its base refresh pass, which runs at most every 5 minutes.

Until then, and after an unused offer, the row reads *PR in progress · stuck* with the worker's report on the hover: nobody is being offered the fix.

On a pull request you can answer that comment with `/hive decision approve`, whatever its stage label says. The hive records your approval for the current head and takes `needs-human` off. You must be a trusted merger, and only a comment posted after the question counts. A `needs-human` that a person added is not this question.

A `blocked` report on an issue also ends when the issue or pull request it waited for closes after the report: the hive lifts the `blocked` label and offers the issue to workers again, without asking you. A `blocked` report made after that closing is about something else and is asked as usual. A lane worker names the blocker by starting the report with it, `blocked <owner/repo>#<n> <why>`; the repository must be one this hive manages, and the item must be one the hive can read as open, otherwise the owner is asked as usual. The hive then writes the marker and the label itself. A relay's `blocked` report waits under the same rules when its reason starts with the item, such as `waiting on <owner/repo>#<n> to merge`; an item named only later in the sentence is recorded on the issue, but the owner is still asked. Two limits keep that wait from lasting forever: a report whose named item already waits on this issue, directly or through other issues waiting on named blockers, is asked as usual instead of parked, and an issue still waiting after 14 days is asked about too, with the item it waited for named. A `blocked` report on an issue the board shows waiting on an outside event (the `outside-event` blocked marker) does not ask you either, until that wait is 60 days old. When the marker's recheck date passes and the hive lifts `blocked`, a report written before that date counts as answered and the issue is offered to workers again; a report written after it is asked as usual. The same holds when the hive takes the step a report asked for itself (re-running CI or rebasing the covering pull request, opening a pull request from a pushed branch, or offering the issue to workers again): it lifts `blocked`, a report written before the step counts as answered, and one written after it is asked as usual.

A worker that reports nothing is counted: five turns in a row with no new commit send a pull request there too where the [retries](#a-pull-request-workers-cannot-move-is-retried-not-asked-about) are off, and two workers in a row that could not finish send an issue there. An issue with an open draft from a hive task is not sent there while that draft is open. Whether a worker is offered the draft depends on who opened it: see the hive's own stale draft and a contributor's stale draft below. A worker that vanishes with the claim does not count ([#28632](https://github.com/hivecommons/hive/issues/28632)): a claim released on disconnect, or left behind by a shut down, upgraded or evicted worker whose lease expired, is not a worker that ran and reported it could not finish, so the issue goes straight back on offer and a restart of the workers parks nothing. That covers the relay disconnect and lease paths only: a claim a REST lane hands out on an issue counts its turn at the hand-out and keeps it when the quiet holder's claim is released, so two claim-and-vanish cycles on a lane still park an issue. An agent that held its claim past the no-evidence window with no sign of work still counts as one. A new commit, or any decision you record, starts the count over; only turns after your last decision count. A hand-out that is dropped before a worker gets it, because the conflict is already gone, is not a turn. The question waits until nobody works on the pull request: a worker or relay on its fifth turn finishes it first. A pull request that still waits in the fix queue for a relay counts as being worked on for up to 10 minutes. The pull request's park is the hive's own, so the adjudicator's clearance above ends it without you; an issue's park is not.

An issue is not sent there while a pull request that is not a draft is open for it. If that pull request closes without merging, the count still stands and the hive asks then.

## Claimed is a short state

A claim means a worker is on the issue now. A worker's claim ends, and the issue goes back on offer, when:

- the worker is gone for 5 minutes, or connected and busy elsewhere for 2 minutes;
- the worker has sent no progress for the task for 15 minutes;
- 30 minutes passed with no pull request, commit or comment by the holder on the issue, and no push by the holder to a branch named for it (a commit pushed with the token the hive gave the relay counts) (`governor.claims.no_evidence_release_s`). A relay that can answer is [asked first](contributor-relay.md#the-hive-asks-a-quiet-worker-before-it-takes-the-task-away-work_question_v1).

A pull request that waits on your decision is offered to nobody, except for the one mechanical job its head needs before any answer could let it merge, when the hive or an owner opened it: a conflict with its base, or a red check. A worker then merges the base in, or makes the failing checks green, and changes nothing else. See [A parked pull request with a red check or a conflict](#a-parked-pull-request-with-a-red-check-or-a-conflict).

A person's claim follows the same 30 minutes, the owner's included: one setting for every kind of claimant. It does not matter how the claim was made (a `/claim` comment, assigning the issue to yourself, the `hive/claimed-by-human` label put on by hand, the dashboard or `hivectl`). What keeps it is the claimant's own activity on the issue: a comment, a commit of theirs that names the issue, a push of theirs to a branch of the repository named for the issue (`fix/5-thing`), a pull request of theirs that links it, or another issue of theirs that names it (splitting the work into sub-issues is work). Each of those starts the 30 minutes again. An open pull request by the claimant keeps the claim for as long as it is open, unless it is an idle draft (below): one that closes the issue, one that only refers to it (`Refs #5`), and one that links an issue this one is blocked on (the issue named in a `hive:blocked-on issue=` marker in a comment), because the work for a blocked issue shows on its blocker. A comment the hive itself posts does not count, also where the hive posts under the owner's login.

When the 30 minutes run out the hive releases the claim without asking anybody: the claim label comes off, the claimant's own assignment is removed (an assignment somebody else made stays, and no longer counts as a claim), the issue goes back to Actionable, the release is written to the item's history, and the issue gets one comment: *Released: the claim alice made at 2026-12-28 14:05 UTC showed no recent activity. Comment /claim to take it again.* The row never asks "Release it?".

The rule is not retroactive. On the first pass after a hive gets it, by an upgrade or by `no_evidence_release_s` being switched on, the 30 minutes of every person's claim it already holds start then, not when the claim was taken. Nothing is released and nothing is posted on that pass; a claim whose holder shows activity in those 30 minutes is kept without a comment, and one still quiet at their end is released like any other. The hive remembers that start across restarts.

A released claim stays released, and so does one whose time ran out (`governor.claims.human_ttl_s`, 4 hours; [#27998](https://github.com/hivecommons/hive/issues/27998)). The `/claim` comment, the assignment or the label it was read from no longer counts for any reader, exactly as if the claimant had written `/unclaim`; a new `/claim`, a new assignment or the label put on again is a new claim. A claim the hive cannot check is kept: one on a Forgejo repository, and any claim while the hive cannot read the issue. With `governor.claims.comment: false` no comment is posted, and with `github.notifications.claim_ledger: false` the release comment every claim transition already gets is the only one. With the rule off (`no_evidence_release_s: -1`) a person's claim lasts its own time (`governor.claims.human_ttl_s`, 4 hours) unless renewed. An author who assigns an issue to themself within a minute of filing it has not claimed it.

The hive's own agents follow the same 30 minutes. For them a claim, a start comment, a pull request or a commit that names the issue counts; other comments do not, because the hive posts under the same login. An issue a kick only lists stays on offer to every worker until the agent claims it.

**An idle draft does not keep a person's claim** ([#28005](https://github.com/hivecommons/hive/issues/28005)). A person's own draft keeps their claim until 60 minutes have passed with no sign of work by them (`governor.claims.idle_draft_release_s`): a push to the draft, a comment on it or on the issue, or anything else that keeps a claim on the issue, such as a commit or another issue of theirs that names it. This holds for a draft in another repository too, and for one that only links an issue this one is blocked on ([#28256](https://github.com/hivecommons/hive/issues/28256)); the comment names it, but the next worker is not told to start from it. Then the claim ends like any quiet claim, with one comment: *Released: alice held this issue since 2026-12-29 04:32 UTC, and draft #81 had no push or comment from alice for 1 hour. Another worker may take the issue and start from it, on a branch and pull request of their own. Comment /claim to take it again.*

- Nobody pushes to the draft and nobody closes it. The next worker is told to read it, start a branch of their own from its commits and open a pull request of their own; `gh pr create` is not refused for that draft.
- The issue's row and the draft's row say who held the issue and for which draft it was released.
- With more than one draft for the issue, one that still moves keeps the claim. A pull request that is ready for review keeps it as long as it is open. A draft the hive cannot read keeps it too.
- The hive's own comments and labels on the draft do not count as work on it, also where the hive posts under the claimant's login. A push counts by the date of the draft's newest commit, so pushing only older commits does not start the time again; a comment does.
- This applies to claims the hive already holds: a draft that is idle when a hive gets the rule is released on one of its first passes.
- `idle_draft_release_s: -1` in the configuration file (or `off` for `claimsIdleDraftRelease` in the features API or the admin MCP server) restores the earlier rule, where a draft keeps the claim as long as it is open. The rule needs `no_evidence_release_s` to be on.
- The hive tells the worker which drafts it starts from with the task itself, so a comment on the issue cannot switch the check off that refuses a second pull request. A draft that was marked ready again since refuses it like any other. A worker on a relay image from before this rule is still refused until it updates.

For a worker's claim, a draft pull request does not stop the 30 minutes, because a draft can be left behind. Each commit the holder pushes to the draft starts them again.

A claim that was kept because its issue is `hive/partially-addressed` ends once every covering pull request has merged and its holder is not working on it.

A required check that is red only because the pull request wears `needs-human` (`native-queue-policy`) is not a failure: the pull request stays on offer to reviewers and is not offered to fixers. The label still blocks the merge. **Let hive decide** reads it the same way: with that check as the only red one it does not answer "make CI green", and gives its answer for a green head instead.

## The rest of a partly done issue

A merged pull request that says `Refs` or `Part of` does part of an issue, and the hive labels the issue `hive/partially-addressed`. What is left is ordinary work. The issue goes back on offer once for every such merge, and the worker is told:

> Part of this issue is done (merged: #40, #41). Work out what is left from the issue's text and the owner's latest direction, then do it. If nothing is left, say so in one sentence and stop.

The offer ends in one of three ways:

- A new pull request opens.
- A worker says nothing is left. The row asks "A worker says nothing is left. Close it?" with **Close** and **Say what is left**.
  When the report names the pull requests that did the work and comes from a worker the hive already trusts, the hive checks it first and closes the issue itself ([#27312](https://github.com/hivecommons/hive/issues/27312)). Trusted means one of the hive's own identities, a worker running under an owner's account, or a contributor at the `trusted` tier or above — and the login the report comes as must be a proven identity: either the hive's own lanes resolved it (a session the dashboard validated, or a GitHub token checked against the API), or the contributor proved they own it with `/api/contribute/reissue-token` (recorded as `GitHubVerifiedAt`). A login that is only self-asserted at the contribute register endpoint — anybody could have registered it, including an owner's or the hive's own name — asks as before. A report from anyone else asks as before. The checks: at least one pull request the report names mentions this issue in its title or body, every pull request the report names is merged and in the issue's own organization, the report does not say that work is left, the issue has no unticked task-list box and no open sub-issue, and it wears no label that asks for a person (`needs-human`, a hold, a hive gate label such as `decision-needed` or `ready-for-review`, `stage/045-needs-decision`, `human-only`). The check-run hold the settlement path uses holds here too ([#23245](https://github.com/hivecommons/hive/issues/23245)): when a later run of a check the issue references still fails after the cited merges, or the report says the issue closes on a next green run that has not been seen yet, the row asks as before. It closes the issue as completed with one comment that lists what it checked (*#968 is merged*) and says how to reopen it, recording what the report cited in the claim ledger first so a reopened issue keeps its coverage history. If any of this does not hold, or a cited number cannot be read, the row asks as before. The same check runs for a "nothing is left" report on any issue, in either workflow. `hub.close_on_verified_report` (default `true`) switches it: set it to `false` with `PUT /api/config/governor/hub` and `{"close_on_verified_report": false}` to be asked every time. A mention is the only relevance check: the hive cannot read whether a merged pull request finished the issue, so a wrong close is still possible and is undone with `/reopen`.
- A worker names a blocker. The row says what it waits for.

Workers that report nothing are counted as above, so the issue is not offered in a loop. Merged partial pull requests are progress and do not count as churn. In the detailed workflow the issue waits until a person gives a direction or takes the label off, with one exception: the trusted close above runs in either workflow, so a report that holds up closes the issue there too.

## What a tracker is

A tracker lists work and is not handed out. An issue is one only when:

- it has child issues: GitHub sub-issues, or children the hive recorded;
- its body has a task list with three or more issue links;
- it has a tracker label: `meta-tracker`, `tracker`, `tracking` or `epic`;
- its title opens with `[tracker]` or `[epic]`, or ends by calling the issue "the tracker" ("... - the single tracker"); or
- it carries the marker of a published Spek RFC.

The umbrella rules of `hub.contribute_umbrella` also keep an issue back; see the contributor relay page. A merged pull request that did part of an issue does not make it a tracker.

A tracker whose child issues are still open does not ask: its row reads *Actionable · blocked* and says how many are left (*Waiting for its 12 open child issues (0 of 12 done).*), because it closes when the last one does. Once every child issue is closed the sweep closes the tracker, or — where the hive will not close it by itself — the row asks *All 12 child issues are closed. Close this tracker?* A decomposed parent reads and asks the same.

## A parked pull request with a red check or a conflict

A pull request can wait on your decision and be red, or in conflict, at the same time. No answer of yours could let it merge until that is fixed, so the hive does not wait for you to say so:

- **Workers are offered that one job.** The title they see starts with `CI only: make the failing checks green, change nothing else` or `Rebase only: merge the base in and resolve conflicts, change nothing else`. A conflict comes first; the checks are looked at once the branch merges cleanly.
- **The row reads *PR in progress*** (or *PR waiting* while no worker has it), its hover says *A check is red. The decision is deferred.* (or *The branch has conflicts. The decision is deferred.*), and it asks you nothing while a worker can move it. Its details say which question is kept.
- **Your question is kept.** Nothing is approved and no comment is posted. For a red check, `needs-human` and `stage/085-needs-decision` stay on. For a conflict behind a reviewer's question, the label moves to the fixing stage (`stage/070-fixing`) while the rebase is done, because the rebase is owed whatever you decide; `/hive decision` is still read there. When the head is green and up to date the row is back in Review with its orange *You: …* pill (*You: decide*) and the same question. A reviewer's question comes back this way. A park that is the hive's own does not: when a green head answers the worker report underneath (see [When a worker cannot act](#when-a-worker-cannot-act)), the hive takes its `needs-human` off and the pull request goes on without you. A security hand-off and an owner-only question are never deferred (next bullets), and an untrusted author's pull request is never offered in the first place.
- **The loop guard still ends it.** After 5 worker turns on one head with no new commit the offer stops and the row asks its question again, red or not. A new commit, or your decision, starts the count over. So does a conflict that appears after the turns were spent: those turns were not about it, so the pull request goes back on offer for up to 5 more, and `needs-human` stays on meanwhile. When the park underneath is the hive's own, the adjudicator's clearance also ends it, as in [When a worker cannot act](#when-a-worker-cannot-act).
- **A park that is a person's alone gets no red-check job.** That is a security hand-off (the security review returned `requires_human`, a sentinel flag even when it is only a notice, a park reason that names security or the sentinel) and anything **Let hive decide** keeps for the owner (an owner-only subject such as a token, secret or permission, a change to the hive's own policy, `needs-owner`, `human-only`). No worker pushes a fix for a red check onto such a branch before the person answers, and the row keeps asking, red or not. Its conflict is still offered as `Rebase only:`, as it was before this setting existed, and the row asks all the while. Whether to offer the red-check job here too is an open question for the owner in [#26750](https://github.com/hivecommons/hive/issues/26750).
- **What is never offered:** a pull request with a sentinel alert, on hold, in draft, adopted by the hive, in a merge train, opened by somebody other than the hive or an owner, or parked for a reason that says the job already defeated the fixer or is nobody's to fix (`rebase-failed-twice`, `fixer-exhausted:`, `hive-superseder-hard-stop:`, `fork-guard:`); any one of the four keeps back both jobs. A fork nobody here can push is held as before and keeps asking. The check that `needs-human` itself keeps red (`native-queue-policy`) is not a red check here.

`hub.simple_parked_fix` (default `true`, simple workflow only) switches the red-check offer and the deferred row. Set it to `false` with `PUT /api/config/governor/hub` and `{"simple_parked_fix": false}` to keep a parked pull request with a red check off every lane until you answer; a conflict is still offered as a rebase, and the row keeps asking.

**The hive's own stale draft is offered too.** A draft is its author's work in progress and is offered to nobody, with one exception: a draft the hive opened, or one opened under an owner's account, that nothing has moved for `hub.pr_wait_own_draft_idle` (default `30m`, `off` to never offer it). It is unfinished work of the hive's own, so workers are offered it with the job in the title (*Finish this draft: ...*): bring it up to date, finish it and mark it ready for review, or close it with a comment naming the merged pull request that already did its work. A worker's turn restarts the idle clock, and after 5 turns on one head it waits for the next [round](#a-pull-request-workers-cannot-move-is-retried-not-asked-about); once a worker reports that it cannot move it, the draft is offered to no worker again and the row reads stuck with that reason (*stuck: needs you* where the head is red or conflicting, so the row asks you) until someone pushes to it or closes it ([hivecommons/hive#27710](https://github.com/hivecommons/hive/issues/27710)). An idle relay is handed such a draft too, when its contributor can push the branch with their own login (a lent key can neither mark a draft ready nor close it). The `gh` wrapper lets a worker mark ready only a draft that its own login opened, which is the hive's App for the hive's own agents; a worker or relay under another login is refused, also when the hive's task names the draft, and reports what is owed. A draft with `sentinel-alert`, `needs-human`, `ready-for-review`, `decision-needed`, a hold or a `do-not-merge` label (other than `do-not-merge/work-in-progress`), a draft-first draft and one under the analysis fact-check are refused to every worker.

**A contributor's stale draft is taken over.** It is never offered to workers. When nothing has moved it for the adoption wait (`governor.labels.stage.adoption.after_offline`, `adoption.after_unregistered`, or `contributor_grace_online` while the author's relay is online; where the hive cannot tell whether relays are online, `contributor_grace_offline`, or `contributor_grace_online` if the relay was online when the wait was recorded), counted from the draft's last update, the hive opens its own pull request with the author's commits and sign-off. The author is not nudged first, and nothing is pushed to the author's branch. The copy is a draft too, because the work is unfinished: it is then the hive's own draft, and workers are offered it as above. A draft on hold, waiting for a person, or opened by a person or an owner is left alone. This runs in the simple workflow only, and `hub.pr_wait_own_draft_idle: off` switches it off, because nobody would be offered the copy.

Each time the hive starts offering a parked head this way it logs one line: `parked pull request offered for a mechanical fix without a person`, with `repo`, `number`, `head`, `instruction` and `kept_question`.

## What still keeps an item back

- **The push credential.** A worker needs push access, its own or a key lent by `hub.contribute_fix_lent_push`. Nobody is handed an outside contributor's fork; the hive's adoption carries those. A lent key cannot push a workflow file: when the lent worker says its fix changes one and no connected worker can push it with its own login, the owner is asked with that reason ([#28151](https://github.com/hivecommons/hive/issues/28151)).
- **Work the hive itself has in hand:** its fixer on the head, a rebase it was handed, or a maintainer's rebase-then-merge.
- **A decision for the owner.** An issue with two pull requests closed without merging, or two merged ones that were not marked as covering part of it (`issue_churn`), asks the owner to close it or give it back. `hive: churn-triaged` or a decision gives it back.
- **A finished issue.** On a partly done issue, `hive/likely-done`, `hive/already-done`, `hive/covered-by-pr` or `hive/verify-close` asks the owner to close it, unless a direction was given after the last merge.
- **A pull request parked for your decision** (`stage/085-needs-decision`). It is offered for nothing but a conflict or a red check, and only when the hive or an owner opened it; with `hub.simple_parked_fix: false` a red check is not offered either. The section above, [A parked pull request with a red check or a conflict](#a-parked-pull-request-with-a-red-check-or-a-conflict), says what that does and does not change.
- **A pull request that is red only because its base branch is red** ([#27312](https://github.com/hivecommons/hive/issues/27312)). No push to it can turn it green, so it is offered to nobody and nobody is asked; a pull request already parked on your decision keeps its own question while it waits, and one a live holder is remediating reads as claimed until the holder is done. Its row reads *PR in progress · blocked* with *Waiting for v6 to be green again: runtime-tests fail there too. The hive updates this pull request when they pass there again.* The hive counts a red as the base's when the stage pass recorded `base-branch-red:`, when every check failing on the head is in the red set it remembers for the base branch, or, for 24 hours, when a worker's report on that head says the checks fail on the base too (the row then names the issue or pull request the worker cited). A conflict or a change request on the head is still a worker's job. When the failing checks pass on the base again, the stale-red base refresh merges the base into the pull request and CI runs on the new head; the wait was recorded for the old head, so it ends there.
- **Drafts**, and an issue flagged as a tracker or with open sub-issues, whose sub-issues are the work.
- **A `blocked` label** on an issue, or on an issue an approved pull request links.
- **The first minutes of an owner's new issue** (`governor.claims.contributor_grace_s`, 15 minutes). A negative value in `hive.yaml` turns it off.

## Risks to know

- A pull request nobody can fix costs up to five turns per round, and at least four rounds a day once the pauses are at their longest.
- One contributor's worker may push to another contributor's branch in the same repository.
- Rebasing every train member at once makes some rebases go stale when a sibling merges.
- A relay that loses its connection past its claim may find another worker on the same issue.

The rule for when the hive asks a person at all, and what it does instead, is in [one-decision-rule.md](one-decision-rule.md).
