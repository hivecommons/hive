# Maintainer commands

Maintainers steer Hive by commenting commands on issues and pull requests. Hive
does not depend on a webhook for the state-changing `/hive` issue commands: the
spoke scans comments during its issue un-park sweep, which runs about every five
minutes. The `/hive help`, `/fixed`, `/reopen`, label-helper, and assignment
helper commands are GitHub Actions conveniences that answer new comments as
soon as Actions schedules the workflow.

Each un-park pass reads every open issue again, so an approval label the hive
could not act on (while the GitHub API budget sheds the sweep, for example) is
picked up by the next pass, and so is a `/hive` command within its 7-day scan
window. When one repository's issue list fails, the pass carries on with the
other repositories and reports the failure; a rate limit, a pacing shed, a
timeout or a cancelled pass ends it early.

Canonical v5 URL:
https://github.com/hivecommons/hive/blob/v5/src/docs/maintainer-commands.md

## Command table

| Command | What it does | Who may use it | Where it works | Pickup speed | Labels changed |
| --- | --- | --- | --- | --- | --- |
| `/hive approve` | Accepts the recommendation already written on a parked issue. On a pull request it is a trusted merger's release of the swarm's `requires_human` hold (see [PR approvals](#pr-approvals)). | Human commenter with `write`, `maintain`, or `admin` repository permission; on a pull request, a trusted merger. | Open issues carrying `needs-human` or `stage/045-needs-decision` (or the retired `needs-decision` / `needs-direction` / a pre-045 `stage/085-needs-decision`, until migrated). Open pull requests parked at `stage/085-needs-decision`: the merge lanes read the reply as a hold release and the un-park sweep answers it once, explaining what it does and does not clear and whether a `needs-human` label still blocks the PR ([#13087](https://github.com/hivecommons/hive/issues/13087)). On a hive-authored PR it also lifts a `needs-human` **Hive** added, adds `reviewer-passed` and removes `reviewer-handoff` ([#13309](https://github.com/hivecommons/hive/issues/13309)); it changes no other PR labels. | Next un-park sweep, normally within 5 minutes. | Removes `stage/045-needs-decision` (and the retired spellings) when present; adds `approved-direction`; removes `hive/already-done` (or the configured `hub.contribute_already_done_label`) and `hive/likely-done` when present, adding `hive/verified-open` after removing `hive/likely-done` so it is not re-added (on a label-driven repo, only done labels Hive added are removed); removes `decision-needed` (or the configured `governor.labels.decision_needed`), the gate label that says a decision is owed ([#21771](https://github.com/hivecommons/hive/issues/21771)); removes `needs-human` **whoever added it** — your approval is the human input the label asked for ([#13075](https://github.com/hivecommons/hive/issues/13075), [docs#419](https://github.com/hivecommons/docs/issues/419)); the reply names who had added it. Never removes `hold`: add `hold` to keep agents off an issue through a decision. |
| `/hive decision <text>` | Gives explicit direction for a parked issue. On a hive-authored pull request it is a *changes requested* review in comment form (see [PR approvals](#pr-approvals)). | Human commenter with `write`, `maintain`, or `admin` repository permission; on a pull request, a trusted merger. | Open issues carrying `needs-human` or `stage/045-needs-decision` (or the retired `needs-decision` / `needs-direction` / a pre-045 `stage/085-needs-decision`, until migrated). An open issue that is no longer parked but still carries the hive's unpark notice (a `blocked` park the hive lifted when its PR merged, say) takes it too: Hive replies once with "Direction recorded from @you", adds `approved-direction` and changes no other label or stage ([#23115](https://github.com/hivecommons/hive/issues/23115)). A direction sent to the dashboard's decision endpoint is recorded on any open issue, parked or not; see [Directions on an issue that is not parked](#directions-on-an-issue-that-is-not-parked). Open pull requests parked at `stage/085-needs-decision`: on a hive-authored PR it moves the PR to `stage/070-fixing` and kicks the author agent with your text ([#13041](https://github.com/hivecommons/hive/issues/13041)); on a clanker's PR — stamped `author/clanker`, or unstamped and opened by a login that runs a registered relay whose contributor profile has proved it owns that login — the direction is recorded and goes back to its author's own hive, as **Send back with a note** does ([#28341](https://github.com/hivecommons/hive/issues/28341)); on any other PR it gets one reply naming the review-side equivalents. Since [#29138](https://github.com/hivecommons/hive/issues/29138) a direction is read on any open pull request, whatever its stage labels: the same recording and routing applies, and only an approval needs a question to answer (a PR at `stage/085-needs-decision` or `stage/070-fixing`, or a review verdict asking a person). | Next un-park sweep, normally within 5 minutes. | Removes `stage/045-needs-decision` (and the retired spellings) when present; adds `approved-direction`; removes `needs-human` **whoever added it** — your decision is the human input the label asked for, and left in place it would re-derive 045 two minutes later ([#13075](https://github.com/hivecommons/hive/issues/13075), [docs#419](https://github.com/hivecommons/docs/issues/419)); the reply names who had added it. Never removes `hold`: add `hold` to keep agents off an issue through a decision. An agent's later re-park on 045 is refused while `approved-direction` is present and the recorded decision text is unchanged; an agent's later `needs-human` (the remaining work is human-only) keeps `approved-direction` and holds the issue out of the pipeline instead of re-deriving `stage/045-needs-decision` ([#16579](https://github.com/hivecommons/hive/issues/16579)). A newer `/hive decision` with different text means direction is changing: an agent's park goes through, the stale `approved-direction` is cleared, and the issue waits at `stage/045-needs-decision` until the sweep applies the new decision. |
| `/hive note <text>` | Sends the item back with a note: the row action **Send back with a note**. On a parked issue it records `<text>` as the standing direction, exactly as `/hive decision <text>` does (it is parsed as that command); on a hive-authored pull request parked for a decision the hive's fixer gets `<text>` as a change request ([#27697](https://github.com/hivecommons/hive/issues/27697)); on a clanker's pull request it goes back to its author's own hive, as the row action does ([#28341](https://github.com/hivecommons/hive/issues/28341)). | Human commenter with `write`, `maintain`, or `admin` repository permission; on a pull request, a trusted merger. | Everywhere `/hive decision <text>` works: parked issues, issues that still carry the hive's unpark notice, and pull requests parked at `stage/085-needs-decision` (or `stage/070-fixing`). On any other open pull request a direction is work to hand out too, whatever the stage labels say: it is recorded against the live head and routed by the normal rework and takeover rules — the hive's own fixer on its PR, the author's hive on a clanker's, and one reply naming the review-side equivalents on anyone else's — so a maintainer's instruction is never dropped ([#29138](https://github.com/hivecommons/hive/issues/29138)). | Next un-park sweep, normally within 5 minutes. | The same as `/hive decision <text>`. |
| `/hive close [note]` | Closes the item: the row action **Close**. On a parked issue it closes the issue as completed and clears Hive's park labels, exactly as `/fixed` does; on a pull request parked for a decision it closes the pull request ([#27697](https://github.com/hivecommons/hive/issues/27697)). `/hive decision <text>` still does not execute close instructions — reply `/hive close` instead. | Human commenter with `write`, `maintain`, or `admin` repository permission; on a pull request, a trusted merger. | Parked issues, and pull requests the un-park sweep reads for decisions (`stage/085-needs-decision`, `stage/070-fixing`, or a review verdict asking a person). An issue that is not parked is left to the repository's own `/fixed` workflow. | Next un-park sweep, normally within 5 minutes. | Issue: closes it as completed (`state_reason: completed`), removes Hive's park labels, and the stage engine strips `stage/*`; `hold` is never touched. Pull request: closes it. |
| `/hive hold [note]` | Puts the item on hold: the row action **Hold**. Hive's own hold label (`hive-pause/<hive-id>`, or `hold` without a hive id — the same label the dashboard's Hold button writes) goes on and agents stay off the item until a person removes that label. Parking labels and everything else are left exactly as they were. A hold is applied whatever other commands surround it: a newer command does not cancel it, and a command posted before it is still answered, on a later sweep. This is the override Hive names when it takes an engineering decision itself ([#27697](https://github.com/hivecommons/hive/issues/27697)). | Human commenter with `write`, `maintain`, or `admin` repository permission. | Any open issue, parked or not; on pull requests, wherever the un-park sweep reads `/hive` commands. | Next un-park sweep, normally within 5 minutes. | Adds Hive's hold label; nothing else changes. |
| `/hive hold until #N [note]` | Puts the item on hold until something else is done, and Hive lifts the hold by itself: see [A hold that ends by itself](#a-hold-that-ends-by-itself). | Same as `/hive hold`. | Same as `/hive hold`. | Next un-park sweep; lifted by the blocked sweep, normally within 5 minutes of the merge or close. | Adds `blocked`, removes Hive's own hold label. On a parked issue it also clears the park labels, as `/hive note` does, but records no direction. |
| `/hive decision reroute [@login]` | Hands a contributor pull request's follow-up work to another online contributor's hive, as **Reroute** on the dashboard row does: their hive pushes the fix to the PR's branch if it allows that, or opens a replacement PR carrying the author's commits and sign-off; if nobody picks it up within `governor.reroute.pickup_timeout` the hive falls back to Adopt now. `@login` names the contributor; without it (or with `any`) any online one is chosen. It answers the question Hive asks on a fork PR it cannot adopt while its author is away ([#23077](https://github.com/hivecommons/hive/issues/23077)); to leave such a PR with its author instead, move it back to `stage/072-returned-to-contributor` by hand, or add `hold`. | A trusted merger with `write`, `maintain`, or `admin` repository permission. | Open pull requests parked at `stage/085-needs-decision`, on a hive with stage adoption enabled and a contributor hub. When no contributor is online the reply says so and nothing changes. | Next un-park sweep, normally within 5 minutes. | None directly; one reroute note and one reply on the PR. |
| `/hive done` *(deprecated)* | Says you did a step only the owner can do (a repository setting, secret, app install, …). Hive un-parks the issue exactly as `/hive approve` does and records the decision "the owner-only step is done; Hive re-checks it and closes the issue once the fix is verified" in its reply; that reply is the hand-off — the lane that next picks the issue up reads it, re-checks the step and closes the issue once verified. No label or queue state carries the decision. The "What to reply" notice offers it on issues an agent parked with `hive-open-issue comment --needs-decision` or filed with `hive-open-issue issue --needs-decision`, while that text lists no lettered options. `/hive help` does not answer the step; only `/hive approve`, `/hive decision` or `/hive done` does. | Human commenter with `write`, `maintain`, or `admin` repository permission. | Open issues carrying `needs-human` or `stage/045-needs-decision` (or the retired `needs-decision` / `needs-direction` / a pre-045 `stage/085-needs-decision`, until migrated); pull requests are ignored. | Next un-park sweep, normally within 5 minutes. | Removes `stage/045-needs-decision` (and the retired spellings) when present; adds `approved-direction`; removes `needs-human` **whoever added it**, exactly as for `/hive approve` ([#13075](https://github.com/hivecommons/hive/issues/13075), [docs#419](https://github.com/hivecommons/docs/issues/419)); never removes `hold`. |
| `/hive wait-for-run [why]` *(deprecated)* | Leaves an issue for the workflow that opened it: the workflow closes it after its next passing run, with no fix to make (the failing finding only ages out of the workflow's window, say). Hive records the decision in a reply carrying `<!-- hive:waits-for-next-run -->`; while it stands the issue is not offered to agents or contributors and sits under **Waiting on another item** ("Its workflow closes it after the next run passes."). A new comment from a maintainer (`OWNER`, `MEMBER` or `COLLABORATOR`) ends it and the issue is work again; the workflow's own comments do not. Same as `/hive decision wait-for-run [why]` ([#22381](https://github.com/hivecommons/hive/issues/22381)). | Human commenter with `write`, `maintain`, or `admin` repository permission. | Open issues a bot or App opened with the [`<!-- hive:closes-on-next-run -->`](labels-and-control-signals/reference.md) marker, parked or not; on any other issue Hive replies that nothing changed. The "What to reply" notice offers it on such an issue. | Next un-park sweep, normally within 5 minutes. | On a parked issue, the same as `/hive decision`: park labels removed, `approved-direction` added. On an issue that is not parked, none. |
| `/hive decision proceed — <gap>` | Confirms a feature request parked by the prior-art gate is a real gap. | The issue author, or a human commenter with `write`, `maintain`, or `admin`. | Open issues carrying `stage/017-possible-existing` below a `<!-- hive:prior-art-gate -->` comment. | Next un-park sweep. | Removes `stage/017-possible-existing`, appends a **Scope vs existing** section with `<gap>` to the issue body, records the un-park so the issue re-derives `stage/010-actionable` ([#13575](https://github.com/hivecommons/hive/issues/13575)). |
| `/hive decision exists` | Agrees the request already exists. | Same as above. | Same as above. | Next un-park sweep. | Adds `already-exists`, closes the issue `not_planned`, replies with a pointer at the quoted findings. Reopen the issue to continue; the gate does not ask again. |
| `/hive help` | Posts this command list. On parked issues it also repeats the issue-specific approve/decision options. | Any human commenter with at least `triage` repository permission for the on-demand workflow; the sweep path on parked issues requires `write`, `maintain`, or `admin`. | Any open issue or pull request. | GitHub Actions on the new comment; if Actions is unavailable on a parked issue, the next un-park sweep can also answer. | None. |
| `/hive ack [episode]` | Acknowledges an attention episode on the item: you have seen it, so reminders for it stop. **Acknowledgement is not approval.** See [Attention ack and snooze](#attention-ack-and-snooze). | The episode's named responsible person, or a human with `write`, `maintain`, or `admin` repository permission. Anyone else is ignored in silence. | Open issues and pull requests with an unresolved attention episode, on a repository whose `github.attention.admitter` is this hive. | Next un-park sweep, normally within 5 minutes. | None. Never releases a security, merge or review hold and never opens a merge gate. |
| `/hive snooze <duration> [episode]` | Pauses reminders for an attention episode until the duration elapses (`90m`, `4h`, `2d`, `1w`; 1m to 30d). | Same as `/hive ack`. | Same as `/hive ack`. | Next un-park sweep, normally within 5 minutes. | None. A snooze releases no hold. |
| `/fixed` *(deprecated: use `/hive close`)* | Confirms that an open issue's fix is verified — or that what a parked issue waited on was done, in or outside the repository — and closes it as completed. Alias: `/close`. Plain-language confirmations such as "yes, this has been fixed" are accepted only when Hive is already waiting for reporter confirmation. | The issue reporter, or a human with `write`, `maintain`, or `admin` repository permission. On a parked issue (`stage/045-needs-decision`, `needs-human`, or a retired park spelling) the un-park sweep honours it from a human with `write`, `maintain`, or `admin` permission. | Open issues only, not pull requests. | GitHub Actions on the new comment where the repository runs the `/fixed` workflow; on parked issues, the next un-park sweep, normally within 5 minutes ([dibs#459](https://github.com/hivecommons/dibs/issues/459)). | Closes the issue as completed. The workflow adds `hive: reporter-confirmed` and removes `hive/likely-done` and `needs-reporter-confirmation` when present. On a parked issue the sweep removes `needs-human` and the retired park spellings, the stage engine strips `stage/*`, and Hive posts one acknowledgement; `hold` is never touched. |
| `/reopen` | Reopens a closed issue that was closed too early. | The issue reporter, or a human with `write`, `maintain`, or `admin` repository permission. | Closed issues only, not pull requests. | GitHub Actions on the new comment. | Removes `needs-reporter-confirmation` when present. The reopen sticks: close-on-merge does not close the issue again for a PR that merged before the reopen, whether Hive (`<!-- hive-close-on-merge -->` comment) or GitHub's closing keyword closed it; Hive records the latter with a `<!-- hive-reopened-after-merge pr=<pr> -->` comment. A later PR can still close it. |
| `/help-wanted` | Adds the `help wanted` label. | Any non-bot commenter accepted by the label-helper workflow. | Issues and pull requests. | GitHub Actions on the new comment. | Adds `help wanted`. |
| `/good-first-issue` | Adds the `good first issue` label. | Any non-bot commenter accepted by the label-helper workflow. | Issues and pull requests. | GitHub Actions on the new comment. | Adds `good first issue`. |
| `/hacktober-fest` | Adds the `hacktober-fest` label. | Any non-bot commenter accepted by the label-helper workflow. | Issues and pull requests. | GitHub Actions on the new comment. | Adds `hacktober-fest`. |
| `/kind <kind>` | Validates or requests a kind label. The Hive label helper reports invalid values and lists the accepted kind names; repositories may also have Prow or other automation that applies valid labels. | Any non-bot commenter accepted by the label-helper workflow, subject to any repository label automation that applies the label. | Issues and pull requests. | GitHub Actions on the new comment. | The helper itself changes no labels for valid `/kind` comments; companion repository automation may add `kind/<kind>` or equivalent labels. |
| `/area <area>` | Validates or requests an area label. The Hive label helper reports invalid values and lists the accepted area names; repositories may also have Prow or other automation that applies valid labels. | Any non-bot commenter accepted by the label-helper workflow, subject to any repository label automation that applies the label. | Issues and pull requests. | GitHub Actions on the new comment. | The helper itself changes no labels for valid `/area` comments; companion repository automation may add `area/<area>` or equivalent labels. |
| `/assign` | Assigns the commenter where the repository's assignment automation supports slash-command assignment (Prow on hivecommons/hive). An assignment made this way is not a claim: the hive counts an assignment only when someone with write access made it. On hivecommons/hive the assignment helper replies once per person per issue to a `/assign` or a plain-words assignment request from anyone who is not an `OWNER`, `MEMBER` or `COLLABORATOR`, saying the issue is not reserved and linking the contributor relay setup. | Repository assignment automation decides; the helper reply goes to non-bot issue commenters without `OWNER`, `MEMBER` or `COLLABORATOR` association. | Issues. | Repository assignment automation, and the GitHub Actions assignment helper on the new comment. | Assignment state changes, not labels. |
| `/unassign` | Removes the commenter's assignment where the repository's assignment automation supports it. | Repository assignment automation decides; the helper response is available to non-bot issue commenters. | Issues. | Repository assignment automation or GitHub Actions helper on the new comment. | Assignment state changes, not labels. |
| `/claim` | Says "I am working this issue": a contributor-lane lease on the issue is released and its relay task yanked, no new contributor claim is accepted on it and the hive will not adopt a contributor PR for it unless you release it ([#18899](https://github.com/hivecommons/hive/issues/18899)). It is read from the forge by the claim gate, not parsed by a sweep; when the gate detects it, it records you in the ledger as the claim holder, as the dashboard or `hivectl claim owner/repo#N` would ([#22377](https://github.com/hivecommons/hive/issues/22377)). | A commenter with author association `OWNER`, `MEMBER` or `COLLABORATOR`; bots and the contributor holding the lease are ignored. | Open issues. | The next agent or contributor claim on the issue, the contributor claim's next lease renewal, or the five-minute claim release tick. | Applies `hive/claimed-by-human` and `stage/020-claimed` when the claim is recorded in the ledger. |
| `/unclaim` | Withdraws your own `/claim` comment. From a hive owner, releases the issue's claim whoever holds it, as an owner override. | The same commenter, or a hive owner (an owner entry in `dashboard.authorized_users`). | Open issues. | Same as `/claim`. | None. |

## Claiming an issue

A person's claim outranks the contributor lane. Any of these on an open issue, made by an owner or maintainer (a person with `write`, `maintain` or `admin` repository permission, never a bot or the hive's own App), counts as a human claim ([#18899](https://github.com/hivecommons/hive/issues/18899), child of [#18890](https://github.com/hivecommons/hive/issues/18890)):

- **Assigning the issue.** This is what an operator's dispatcher does: `gh issue edit --add-assignee` plus a plain "Claimed; fix in progress." comment. The assignment is the claim; the comment is courtesy. The assignee holds the claim. An assignee who is the contributor holding the lease is not a claim against that contributor when someone else assigned them (a maintainer handing the issue to them); an assignee who assigned themself is that person claiming, and because the owner's sessions and the owner's relays share one login, it holds a relay working under that login too — for 24 hours, after which the issue is work for a relay under that login again; every other worker is still held by the assignment until the person unassigns ([#26367](https://github.com/hivecommons/hive/issues/26367)). The one exception: an author's self-assignment made within a minute of filing the issue is not a claim — filing is not claiming ([#26654](https://github.com/hivecommons/hive/issues/26654)) — and because the assignment stays on the issue it never counts later either; a self-assignment made after that first minute does count. See also [When your agents run under your own login](#when-your-agents-run-under-your-own-login).
- **A `/claim` comment** (or a plain comment opening with "Claimed") from an `OWNER`, `MEMBER` or `COLLABORATOR`, until the same person comments `/unclaim`. The commenter holds the claim.
- **Applying `hive/claimed-by-human` by hand.** The person who applied the label holds the claim. Only a person with `write`, `maintain` or `admin` permission counts: the hive reads who applied the label from the issue timeline, so a label from someone with triage rights only, from a bot, or from the hive's own App (the ledger speaking) is not a claim. On a hive with `governor.claims.enabled` on, the stage sweep records the label as the labeler's claim in the ledger, dated by the label, instead of removing it; the claim gate does the same when an agent or contributor asks first ([#25982](https://github.com/hivecommons/hive/issues/25982)). One application is one claim of `governor.claims.human_ttl_s` (default 4h) counted from when the label was applied: after that the claim has lapsed, the hive takes the label off and the issue is offerable again. Like any person's claim it is usually released sooner, without anybody being asked: once `governor.claims.no_evidence_release_s` (default 30m) passes with no sign of the labeler's own work on the issue, the hive takes the label off, removes the labeler's own assignment and posts one plain comment ([Claimed is a short state](simple-workflow.md#claimed-is-a-short-state)). Remove the label and apply it again to claim for another period. A label that is on the issue because the hive wrote it for an earlier claim cannot be "applied" again by hand (GitHub records no event); use the dashboard or `hivectl claim` there. Telling a hand-applied label from the hive's own needs the hive to run as a GitHub App; on a hive that authenticates with a personal token the label behaves as before this change.

### When your agents run under your own login

On a hive whose Clanker agents (a contributor relay, a reviewer or scanner farm) authenticate as the owner's own GitHub login, the owner and those agent sessions are one login on the forge. Assigning the issue to yourself keeps your own agents off it for 24 hours ([#26367](https://github.com/hivecommons/hive/issues/26367)). A claim comment made by that login cannot be told from the session's own, so it is not a claim against that login's sessions. Two explicit claims hold an agent whichever login it runs as, and are yours to renew and release ([#25982](https://github.com/hivecommons/hive/issues/25982)):

- **`hive/claimed-by-human` applied by hand**, as above. An agent session's claim is labelled by the hive's App, never by hand, so a hand-applied label is always a person's.
- **A claim made in the ledger as a person**: the dashboard, or `hivectl claim owner/repo#N`. An agent session's own claim is a contributor or agent claim recorded against its instance (`login` plus the relay's profile id and session), never a human claim.

While either stands, no agent lane is offered the issue (its withheld row carries the reason `human_claim` and names the holder), an agent's claim of it is refused (`human claim: hive/claimed-by-human label by <login>` or `human claim: claimed in the ledger by <login>`), and a claim on the role-work lane answers `not_in_lane` with `withheld_reason: human_claim`. For every other login nothing changes: your assignment still refuses another contributor, and another maintainer's assignment still refuses your sessions.

To release a person's claim, do one of these, and unassign yourself if you had also assigned the issue; the issue is offerable again at once, or on the next stage sweep for the label:

- remove `hive/claimed-by-human` by hand. The holder's removal releases the claim (release reason `hive/claimed-by-human label removed by <login>`); a hive owner's removal releases anyone's claim as an owner override. Anyone else's removal is ignored, like their `/unclaim`. This needs `governor.claims.label` on and the hive running as a GitHub App.
- release it from the dashboard (the Activity monitor row's **Release claim…**) or with `hivectl unclaim`.
- comment `/unclaim` (the holder, or a hive owner).
- let it expire after `governor.claims.human_ttl_s`. The comment, assignment or label it was read from does not start another claim; make a new one to keep the issue. An abandoned claim rarely gets there: once `governor.claims.no_evidence_release_s` (default 30m) passes with no sign of the claimant's own work on the issue, the hive releases the claim itself — label off, the claimant's own assignment removed, one plain comment — without asking anybody; a draft pull request keeps the claim only until it has been idle for `governor.claims.idle_draft_release_s` (default 60m) ([Claimed is a short state](simple-workflow.md#claimed-is-a-short-state)). While a claim stands the tracker row and the activity monitor name who holds it.

Unassigning alone does not release a claim the ledger already recorded: it stops the gate from recording the assignment again, and the recorded claim ends by one of the routes above.

When the claim gate detects one of these signals, it records the holder in the claim ledger ([#22377](https://github.com/hivecommons/hive/issues/22377)). The gate runs on every agent or contributor claim on the issue, every contributor lease renewal and the five-minute claim release tick. The ledger claim is the same one the dashboard or `hivectl claim owner/repo#N` writes: the tracker row and the activity monitor name the holder, and it expires like any person's claim (`governor.claims.human_ttl_s`, default 4h — or sooner at the no-evidence limit, `governor.claims.no_evidence_release_s`, once the holder shows no work of their own on the issue). A claim recorded on a refused fresh claim is dated by the signal; one recorded when a live contributor lease is released is dated by that release.

What a human claim does: a live contributor lease on the issue is released (release reason `human claim: assigned by <login>`, `human claim: assigned to <assignee> by <login>` when a maintainer assigned someone else, `human claim: /claim comment by <login>` or `human claim: hive/claimed-by-human label by <login>`), and its relay task is yanked so the lane moves on. While the claim stands, a contributor's or hive agent's fresh claim and a contributor's renewal are refused. The hive also does not adopt a contributor PR whose `Fixes #N` names the issue (the tracker row reads "an owner or maintainer has claimed the issue"). The holder's `/unclaim` comment releases the ledger claim on the next agent claim attempt, and the dashboard or `hivectl` can release it at any time. A hive owner's `/unclaim` comment releases the claim whoever holds it (a relay contributor, a hive agent or another person) on the holder's next renewal, the five-minute release tick or the next agent claim attempt, as an owner override (release reason `/unclaim comment by <owner> (owner override)`, audited as `claim_release` with the owner as the actor). A `/unclaim` from anyone who is neither the holder nor a hive owner is ignored. An owner can also release a claim from the dashboard (the Activity monitor row's **Release claim…**, which asks for a reason), through the admin MCP operation `repository.item_claim_release`, or with `hivectl unclaim --force` ([#24823](https://github.com/hivecommons/hive/issues/24823)). Unassigning stops the gate from recording the claim again; the ledger claim already recorded stays until it expires or is released. Removing a hand-applied `hive/claimed-by-human` releases the claim ([#25982](https://github.com/hivecommons/hive/issues/25982)).

## Eligibility rules

Hive-authored issues normally arrive actionable rather than parked when the question is only an engineering choice (sequencing, naming, numbering, config shape, scope, or approach A vs B). With `project.agent_issue_decision_policy: resolve` (the default), the relay downgrades those attempted parks and records `Decision taken by hive: …`; maintainers can still override with `/hive hold` or `needs-human`. Parked Hive-authored issues should include `Risk: <category>` for the reason a person is required.

The un-park sweep only honors `/hive approve`, `/hive decision <text>`,
`/hive note <text>` (parsed as `/hive decision <text>`), `/hive close [note]`,
`/hive hold [note]`, `/hive done`, `/hive wait-for-run`, `/fixed` (alias
`/close`), and the sweep fallback for `/hive help` when the command is the first non-empty line of
the comment, outside quoted text and fenced code. The comment must be newer than
seven days, unedited, authored by a human rather than the hive or another bot
(the account named in `project.ai_author` counts as the hive, so a maintainer
who is also `ai_author` cannot use these commands; Hive replies saying so),
and posted by someone who currently has `write`, `maintain`, or `admin`
permission on the repository. A `/hive decision` must include non-empty
instructions.

"Parked" means the issue carries `needs-human`, `needs-decision`, or
`needs-direction`, or a label the operator configured for one of those buckets
in `project.issue_filter.hard_suppress_labels`; the sweep reads the same
configured names as the dashboard's "Your turn" inbox, so a renamed label still
gets the notice and is cleared by the commands. `blocked` parks an issue too
([#12376](https://github.com/hivecommons/hive/issues/12376)), but only while
an item it names is still open: whether it is blocked is read from GitHub at
every listing and before every claim, not remembered
([#29179](https://github.com/hivecommons/hive/issues/29179)), so the label
alone — with nothing behind it — parks nothing, and the issue is workable the
moment the item it names closes, with no person needed to lift the gate.
While it is parked the issue gets the notice, and `/hive approve` (lift it
and re-offer the issue) or `/hive decision <text>` (lift it with instructions)
removes it with the other parking labels. To keep workers off an issue
whatever it waits on, use `hold`. `needs-spec` (and its renamed
labels) is never handled by these commands.

The "What to reply" notice lists the lettered options (`Option A:`,
`**A.** …`, a list item such as `- A: …`, or a parenthesized `(a)`) the issue
body offers, or the newest Hive comment that lists them. A comment Hive
posted to park the issue that lists options is a choice, not an owner step,
so it never offers `/hive done`. Lane policies ask every 045 park to name one
option on a `Recommended: <letter>, because <reason>` line
(`Recommended (owner confirms):` where governance rules forbid Hive
choosing), which `/hive approve` accepts; a `Recommended: (c)` that names a
parenthesized option reads too. When neither the body nor Hive's own
comments offer options, "Let hive decide" also reads the options a
contributor worker's own comment offers (a login the hive knows as a
contributor, marked by the `-- hive:` trailer or identity footer at the end
of the comment — never by body text alone, so a pasted or quoted marker
cannot speak for a worker), including a list written as `(a)`, `(b)`, `(c)`
or named inline as "the options are (a), (b) and (c)" — its options carry
no trust, so the decision names them by letter alone
([#27810](https://github.com/hivecommons/hive/issues/27810)). Each such option
needs words the safety rails can read: its list line, the text after its
letter inline, or its line in a comment of the same thread that the
enumeration links (`(a), (b) and (c) in [this comment](…)`). When any option
has none, "Let hive decide" leaves the choice to a person.
Each option bullet ends with `: <summary>`, the rest of the option's first
line with whitespace collapsed, HTML comments and `@mentions` removed, and cut
to 160 characters with a trailing `…`. When the options came from a comment
rather than the body, the notice opens with
`The options are in this comment.`, where "this comment" is a Markdown link
to that comment's URL, so a reader can find them. When a comment by a person
with write access (`OWNER`, `MEMBER` or `COLLABORATOR`), posted after the
park text the options and the recommendation were read from — a contributor
worker's own ask is untrusted and never moves that point, so a write-access
disagreement counts wherever it was posted — itself lists options
(lettered or numbered) or states a recommendation that differs, the notice
says so above the commands — it names the comment, its author and what each
text recommends, calling the other side "the park text", or "a worker's
comment" when the options came from a worker's ask. There, a write-access
comment that carries a worker's marks counts too when it differs, because a
person's disagreement can be sent through worker tooling; one that agrees does
not hide an earlier disagreement. An option a recommendation line advises
against ("I don't recommend (c)", "(b), not (c)") is never read as its
recommendation, and advising against the recommended option without naming
another counts as differing. A comment that names no option (prose that merely mentions
the word "recommend") changes nothing and does not hide an earlier
disagreement. Text from accounts without write access never changes the
notice, and "Let hive decide" refuses to pick between the two, leaving the
choice to a person. Separately, and whether or not such a comment exists,
the notice and `/hive help` carry a caution whenever the recommended option's
summary names a same-repository PR that is closed without merging (at most
three references read; a number that names an issue rather than a PR, one
that cannot be read, or a PR that merged says nothing — a merged PR is a
direction that was followed) — approving that option would follow a
direction that is already gone, the pluk#656 case: the recommended option
said to merge alongside a PR that was closed, and so was its replacement
([#26502](https://github.com/hivecommons/hive/issues/26502)).
`/hive approve` picks the recommended option when the text names one, else the
first option, and records that choice as the decision ("go with the
recommendation (option B: …)", "go with option A: …"). A "Let hive decide"
comment (`hive recommends: …`, carrying the `hive:delegated-decision` marker) is
the delegate's verdict, not the park's text, so it never replaces the options or
the recommended option the notice offers. When there are no
options and no recommendation, the notice offers only `/hive decision <your
instructions>`, and a bare `/hive approve` gets a reply saying the park names no
recommendation; the issue stays parked. When `/hive approve <instructions>`
includes trailing instructions on its command line on such a park, Hive handles
it as `/hive decision <instructions>`, un-parks the issue with those
instructions recorded, and notes that in its reply
([#23246](https://github.com/hivecommons/hive/issues/23246)). On a `blocked` park and on an owner
step `/hive approve` keeps its meaning (the blocker is cleared; accept the
proposed step) and needs no recommendation.

On an owner step, `/hive done` is the recommended reply when the owner-step
text asks for it, or when an accepted `/hive approve` already answered the
same step and an agent parked the issue again (approving cannot do a step only
the owner can take). A step parked again after an accepted reply is read from
its own text: the options and recommendation that reply answered do not carry
over. On a step `/hive approve` already answered, the notice drops
`/hive approve`, and a second `/hive approve` gets a reply pointing at
`/hive done`; the issue stays parked (Danathar/goodreads-mcp#443).

The notice is always the newest comment on a parked issue. While nothing newer
is posted it is edited in place when the options change; once a later comment
pushes it up the thread (an agent's new owner step, a question, a re-check
note), the next sweep posts a fresh notice at the bottom and deletes the old
one, so the issue keeps exactly one. A maintainer's `/hive` or `/fixed`
command and Hive's reply to it do not move it. The move goes through the
write-back gate; when the gate refuses (a paused repo, for example), the
notice is edited where it is. The commands sit in a GitHub
`[!TIP]` alert, which GitHub shows as a green box in light and dark themes,
one `` `command` → what it does `` bullet each; the reply `/hive approve`
accepts is bold and ends `(recommended)` when the park names a recommendation.
The `/hive help` reply uses the same box.

### Directions on an issue that is not parked

A direction is an instruction, whether or not the hive asked a question first.
The dashboard's decision endpoint
(`POST /api/repos/{owner}/{repo}/items/{number}/decision` with
`{"decision": "direction", "comment": "<your instructions>"}`) therefore
records one on any open issue
([#25980](https://github.com/hivecommons/hive/issues/25980)). Who may give
one is unchanged: the owner or a signed-in user with `write`, `maintain` or
`admin` permission on the repository.

The activity monitor offers **Give direction** in a row's **Decide** menu
only on a row that waits on a decision: an issue parked at
`stage/045-needs-decision`, a row carrying the needs-decision marker, or an
issue with exactly one parked pull request under it. A direction that
reaches the endpoint for an issue that is not parked (any more) is recorded
all the same. An issue that was never parked has no row action for it yet,
so the direction goes to the endpoint directly, from a signed-in dashboard
session.

| The issue is | What happens |
|---|---|
| parked (`needs-human`, `stage/045-needs-decision`, `blocked`, a retired park spelling) | Exactly what `/hive decision <text>` does: the park labels come off, `approved-direction` is added, Hive replies once. |
| open and not parked | The direction is recorded: `approved-direction` is added, Hive replies once with "Direction recorded from @you" and the text, no parking label comes off, and a claim already on the issue is left alone. The row answers "Direction recorded". |
| open, not parked, and carrying a hold label (`hold`, `do-not-merge*`, the hive's pause label) | Refused, and the row says why: "Direction not recorded: the issue is on hold". A hold keeps the issue out of every lane, so recording a direction would promise work that will not start. Release the hold and give the direction again. |
| closed | Refused: "Direction not recorded: the issue is closed". Reopen it first. |

A refused direction is shown on the row and booked in the item's action log
as failed with the reason, never as "no change". **Approve** on an issue that
is not parked is answered by what the board says about the issue. When the
row carries the needs-decision marker (the Simple row's *You: …* pill, the
same marker that offers the Approve button), the approval is recorded as the
direction "go with the recommendation": `approved-direction` is added and Hive
replies once, exactly as the table's "open and not parked" row describes for a
typed direction, and the row answers "Direction recorded". On an issue no row
asks about, Approve still answers "issue is not waiting on a decision": there
is no recommendation to accept.

In a comment, `/hive decision <text>` is read on a parked issue and on an
issue that still carries the hive's "What to reply" notice (above). On an
issue that was never parked a comment is not read; send the direction to the
decision endpoint as described above.

### A hold that ends by itself

A plain `/hive hold` stays until a person removes the label, whatever its note
says: "the hold comes off when the other one merges" is text for people, and
Hive does not guess at it. To have Hive end the hold, start the note with the
condition:

- `/hive hold until #12`
- `/hive hold until #12 merges. It has the code this needs.`
- `/hive hold waits for #12 and owner/repo#3 to merge, then rebase`

The condition is one or more items — `#N` or `owner/repo#N`, each optionally
prefixed with `issue`, `pr`, `pull request` or `change request` — joined with
commas or "and", after `until`, or after `wait`, `waits` or `waiting` with
`for`, `on` or `until`. It may end with a word for "is done": `merges`,
`merged`, `lands`, `landed`, `closes`, `closed` or `done`, optionally led by
`is`, `are`, `has` or `have`, or written `to merge`, `to land`, `to close`,
`to be merged`, `to be closed` or `to be done`. The condition ends at a full
stop, a semicolon, a colon, " - ", "then" (a comma may come before it) or the
end of the note; everything after that is a note. A condition that says more
than "is done" (`until #12 merges and legal agrees`, `until #12 is reviewed`,
`until #12 or #13`) is not one Hive can check, so the hold stays a plain one.

Such a hold is Hive's ordinary [`blocked`](labels-and-control-signals/reference.md#blocked)
label with a marker that names each item. Hive's reply opens with the
`<!-- hive:hold-until -->` marker beside one blocked-on marker per named item
(`<!-- hive:blocked-on pr=owner/repo#N -->`, or the `issue=` form), and the
blocked sweep reads the wait back from that reply. The row says what it waits
for, and the blocked sweep, which already does this for blocks that workers
report, lifts it once every item is merged or closed. An item closed in favour
of another one ("Superseded by #N", "Replaced by #N", "Closing in favour of
#N") is followed to that one. A newer `/hive hold until` replaces the older
condition, and removing `blocked` by hand releases the item at once. What the
hold waits for is read from Hive's own reply and nothing else: a marker any
other account writes cannot lift or re-target it. A hold label that was
already on the item for another reason — one a person applied, not a write of
Hive's own — stays beside `blocked`, and the reply says so.

Hive keeps a plain hold, and its reply says why, when the condition names the
held item itself, when it cannot read an item, when a pull request is told to
wait for an issue, and when an issue is told to wait for the pull request that
closes it: a held issue keeps that pull request from merging, so neither would
ever move. The named item already waiting for this one is refused for the same
reason — two holds waiting for each other could never lift — as is a chain of
such waits that leads back to this item.

### A direction makes the issue work

A recorded direction (the `approved-direction` label together with Hive's
reply carrying the "Decision:" line) stands until a maintainer changes it
([#26503](https://github.com/hivecommons/hive/issues/26503)). A newer
decision command — `/hive decision`, `/hive note`, `/hive approve`, `/hive
done`, `/hive wait-for-run`, `/fixed` (alias `/close`), `/hive close`, or a
first line of `Decision: <text>` — ends it: the old text stops applying the
moment the command is posted. On a parked issue, or one that still carries the hive's notice, an
accepted `/hive decision`, `/hive approve` or `/hive done` is answered with a
reply that carries the new text, which becomes the standing direction;
`/fixed` and `/hive close` (closing the issue) and `/hive wait-for-run` leave
no new direction behind. `/hive hold` deliberately changes nothing here: it
holds the item without touching the recorded direction. A decision command the sweep refuses (for example `/hive decision
close this`, an edited comment, or a commenter without write access) is still
read as a change of direction. A comment
whose first line states the withdrawal in one of these forms ends the
direction without a replacement: "withdraw the direction", "withdraw the
decision", "cancel the direction", "revoke the decision", "direction
withdrawn", "direction is withdrawn", "the direction no longer stands" (and
the same with "decision"; "that" for "the" also works). Hive reads the first line only, skips a first line that starts with a quote or
fence marker, and ignores a line that is a question or carries a negation or
hedge before the phrase ("do not withdraw the direction", "should we cancel
the decision?"). Only a maintainer's comment counts. Any other maintainer
comment — asking about the direction, or confirming it — leaves it standing.
While it stands, the agent that takes the issue is given the text,
and the hive treats the issue as work to hand out even where it would
otherwise rest ([#25980](https://github.com/hivecommons/hive/issues/25980)):

- a tracker whose listed items are all covered by open or merged pull
  requests leaves `stage/040-covered-by-pr` for `stage/010-actionable`
  (`stage/015-triage-needed` while untriaged), and the board row reads
  "Owner gave a direction; offered to the scanner with it until a PR opened
  after the direction covers the issue";
- an issue wearing `hive/likely-done` for a pull request that merged before
  the direction is staged the same way instead of leaving the pipeline;
- on the issue lane and in the contributor queue, the tracker rule, a
  `no_work_needed` verdict recorded before the direction, a merged pull
  request (or a verified verdict citing one) older than the direction no
  longer withhold it, and the "too many pull requests on one issue" hold
  counts only the pull requests opened after the direction;
- `hive/partially-addressed` no longer keeps it off the issue lane: the
  direction says what to do with the remainder.

**Approve** and **Let hive decide** (when the hive approves) on a row that
asks for a decision without a parking label are recorded as a direction in the
same way, so both release the issue. The row stops asking as soon as the
decision is recorded, and asks again only when something newer raises the
question: a pull request opened after it, a later park, or a later verdict.
When the pending question is whether to close an issue the hive verified as
done, both close it as completed. The lit step reads its stage (with "· hold"
where the issue is still held), and its hover says what came of the click —
one of "Released to agents.", "Decided, still held: \<the hold\>.", "Hive is
deciding.", "Decision not applied.", "Owner must decide.", or "Owner must
choose an option.".

The direction is spent once something newer than it covers the issue: a pull
request opened after the direction (open or merged), or a `no_work_needed`
verdict recorded after it. From then on the issue follows the ordinary rules
again, and it does not come back when that pull request ages out of the
hive's ledgers; a newer direction makes it work again. An open pull request
on the issue, a live claim, a hold, a `blocked` label, a park, an open
sub-issue, and an umbrella or owner-only issue all outrank a direction. A
tracker nobody gave a direction on behaves exactly as before, and the
`approved-direction` label alone, with no recorded decision behind it, changes
nothing here.

### When a park's premise moves

A park is written once, often by a contributor relay, and names the work it
waits on ("#722 is in progress", "the precedent has not been set"). The text
Hive reads as the park is the issue body (when the issue was filed inside the
park window) plus the comments posted in that window, but only when the author
is one of the hive's own accounts, a registered contributor at a tier above the
self-registered `newcomer` default and not revoked (so a relay-authored park
still counts after its claim expires), or a trusted maintainer; an excluded
body or comment is logged with its author; the refs and quoted lines it names
are not read, though a merged PR that refers to the issue still produces a note. At the
hard-suppress reconcile cadence (`issues.hard_suppress_reconcile_interval`,
default 30m) Hive re-reads every open issue at `stage/045-needs-decision`.
When, after the park began, a PR or issue the park text names merged or
closed, or a PR that refers to the issue ("Refs #N", a closing keyword, "part
of", …, a list of at most 10 references) merged, Hive posts one note
(`<!-- hive:park-recheck -->`) listing what changed, and edits it in place as
more moves. When the park offers lettered options that name references, only
those references count as what the park waits on; the rest of its text is
evidence. projectbluefin/server#614 parked on #583, which both options merge,
and the PRs listed only as also red (#584, #588) no longer trigger the note. When such a PR closed unmerged because the hive adopted it, Hive
follows it to the hive's copy (the App PR whose body says `Supersedes #N`)
and lists the copy too if it merged or closed unmerged; when a person closed
the copy, the note quotes the first paragraph of their closing comment (at
most 300 characters, mentions defanged) and adds the replies that act on it,
`/hive close` or `/hive note <your instructions>`
([projectbluefin/utah#13](https://github.com/projectbluefin/utah/issues/13)).
When the park quotes the change it asks for in a fenced code block, Hive also
reads the patch of each named PR that merged, and of the merged PR that closed
each named issue (at most three named items per issue, a closer read and a
patch read each). If that patch removes a line
of 16 or more characters the park quotes, in a file the park names, the change
landed: the note says which PR and file ("#633 was closed by merged #635, which
changed the lines this issue asks to change in `.github/workflows/build.yml`"),
and the "What to reply" notice puts **`/hive close`** first as the one recommended
reply ([Danathar/arch-bootc#634](https://github.com/Danathar/arch-bootc/issues/634)).
The note never un-parks the issue: leaving 045 stays a maintainer's reply.

The note goes through the write-back gate as `needs_decision_comment`. On a
park the hive applied itself, it needs no review opt-in label and is not held
back because the issue is older than the hive's write access. The note still
needs ACMM L5 (`writeback.kinds.needs_decision_comment.min_level`), and a
paused repository, `writeback.per_repo` mode `off`, `issues-only` or
`labels-only`, and `own_only` still refuse it.

A park counts as the hive's only when every label that parks the issue on a
person was put there by the hive. Hive checks two things in the issue's
timeline:

- the label event the park is dated from was made by one of the hive's own
  accounts (the App bot, an additional hive bot login, or `ai_author`), which
  is how a contributor relay parks an issue;
- for every hard-suppress label the issue carries now (`needs-human`,
  `stage/045-needs-decision`, `stage/085-needs-decision`, `needs-spec`,
  `needs-decision`, `needs-direction`, `stage/017-possible-existing`, and
  the labels configured under `project.issue_filter.hard_suppress_labels`),
  the newest `labeled` event was made by one of those accounts. A label with
  no `labeled` event in the timeline does not count as the hive's.

So a park that rests on a label a person applied is asked as before, and the
note is posted only when the issue carries the opt-in label. That covers a
maintainer's `needs-spec`, which Hive mirrors as `stage/045-needs-decision`,
and a park label a person removed and added again. On a hive that runs on a
personal access token, `ai_author` is one of the hive's accounts: when that
is the operator's own account, a park the operator applies by hand under it
counts as the hive's.

A note that is allowed only because the hive applied the park lists less
than a note on an issue with the opt-in label. It lists the items the park
text names, and the pull requests that refer to the issue and merged in the
issue's own repository or another repository of the project
(`project.repos`). A pull request in any other repository that refers to the
issue is left out, and when nothing else changed no note is posted. Such a
note also says less about what it lists. It says "the change this issue asks
for has landed", with the `/fixed` reply, only for an item in one of those
repositories; a named item elsewhere is listed as merged or closed and
nothing more. And it quotes the closing comment of the hive's copy of a pull
request only when GitHub says who closed the copy; otherwise the copy is
listed as closed without a quote. On an issue with the opt-in label, and on
an issue Hive filed, the note lists and says everything it did before.

When the gate refuses the note, Hive logs `park re-check note held by
writeback gate` with the repository, issue, reason and detail, who applied
the park label, and whether that counted as the hive's. The line is logged
at info level once per issue and reason, and at debug level on the passes
that repeat it.

On an issue, a first line of `Decision: <text>` (or `Decision (owner): <text>`)
is read as `/hive decision <text>`, under the same permission, freshness and
unedited rules; the lines after it are kept as part of the decision. A first
line that names a decision without recording one (`Decision:` with no text,
`decide ...`, `option 1`, or a bare option letter such as `B`) un-parks nothing
and gets a reply telling the commenter to use `/hive decision <text>`. PRs keep
the strict `/hive decision` shape, and on a PR a newer comment that only reads
as assent in prose (`approved`, `lgtm`, `go ahead`) or names an option is not
read as the answer, so it never hides an older `/hive decision`. On a PR
carrying the `stage/085-needs-decision` label — whatever parked it — or on a
head (at 085 or re-staged to `stage/070-fixing`, e.g. for a conflict) whose
review verdict still asks one, such a plain comment from someone who may
answer (a person other than the hive, with write access or above, whom the
lane trusts to merge) gets one reply naming the exact forms the hive reads
(`/hive decision …`, or a GitHub **Approve** / **changes requested** review on
that head), so the person learns the prose was not recorded; the reply is
posted at most once per comment and only on the newest such comment — once
that comment has its reply the sweep stops there instead of walking back
through older plain comments, though a plain comment posted after it still
gets its own ([#26899](https://github.com/hivecommons/hive/issues/26899));
nothing is recorded from the prose, and a
`/hive decision` (or a review) posted later still wins
([#26482](https://github.com/hivecommons/hive/issues/26482)). The gate at 085 is
the label alone, not the park's cause (at 070 an open question is required, so
an ordinary fixing PR stays silent), so the reply also fires on an 085 park
that owes something other than a review question (a fork guard, a workflow
approval, a merge refusal, …): there the named decision forms answer no
question and clear nothing — the park's own entry comment names its remedy —
but the reply still tells the commenter the prose was not recorded.
The on-demand `/hive help` workflow uses the same first-line command shape, is
ignored for bot comments, and allows `triage`, `write`, `maintain`, or `admin`
because it only posts reference text and changes no labels.

### PR approvals

On a PR the approval is a trusted merger's: a normal GitHub **Approve**
review on the current head SHA, or a `/hive approve` reply posted after the
swarm's `requires_human` verdict (the reply is how an owner releases a PR
they opened themselves, since GitHub refuses the self-review). Either clears
`stage/085-needs-decision` for any author kind/lane on the next pass.
Approving the head from the Hive dashboard does the same: the App's
`/approve` comment carries a `hive:pr-approval head=<sha> by=<login>` marker,
which the gate consumes only when the comment is App-authored and unedited,
the marker names the current head, and the named login is a trusted merger
([#19536](https://github.com/hivecommons/hive/issues/19536)). No
special review body is required; the queued human-merge lane's
`Approved by @... for Hive auto-merge on green CI.` body remains specific to
that queue flow. A swarm `changes_requested` or `reject` verdict is not
overridden by a human approval; the head must be fixed or merged manually.
Neither form bypasses CI, `hold`-class labels, a sentinel alert or a lane
that only merges by hand (tests removed,
an `auto_merge.human_merge_paths` match, except in a repository listed in
`auto_merge.human_merge_owner_approval`, where a trusted merger's Approve
review, `/hive decision approve` or `/hive approve` on the current head
releases the hive's human-merge-path `needs-owner-merge` label and the lanes merge the PR once
every other gate passes; see
[hive-merge.md](hive-merge.md#owner-approval-releases-the-human-merge-path-hold)):
the `stage/085-needs-decision`
entry comment names, per lane, what actually clears the park — the trusted
merger's approval, the label a person must remove, or a manual merge
([#13087](https://github.com/hivecommons/hive/issues/13087)). A `/hive
approve` reply on a parked PR gets one reply (deduplicated per comment)
saying exactly that; a reply from someone who is not a trusted merger is
ignored in silence, like every other ineligible command.

A pull request that edits CI workflow or action files, the boundary guard's rule files, or the pinned workflow golden files is not one of those
hand-merge lanes ([#28409](https://github.com/hivecommons/hive/issues/28409)):
the workflow-path fence holds on every merge path, whoever wrote the pull
request, and where
`auto_merge.contributor_lane.owner_approval_releases_workflow_fence` is on
(the default) a trusted merger's approval of the current head releases it —
a GitHub **Approve** review on that commit, or a `/hive decision approve`
reply typed on the PR or sent from the dashboard. `/hive approve` does not
release this fence (on the owner's own pull request, where GitHub refuses
the self-review, `/hive decision approve` is the one command for both a
parked decision and the fence). On the contributor lane a head that also
removes tests stays a person's merge; the other paths have no such rule, so
there the approval lets the hive merge the removed tests as well. With the
setting off, every such pull request is a person's merge. Once the approval is on the current head the lanes merge the
pull request when every other gate passes. The one pull request exempt is a
branch promotion whose head the hive proves, read live from GitHub, brings
nothing its protected `source` branch does not already have; see
[hive-merge.md](hive-merge.md#contributor-lane-auto-merge).

**Your move.** A PR that waits on a person also says how to answer it. While a
PR at `stage/085-needs-decision` or `stage/070-fixing` waits on you (parked
for a decision, or held by the swarm's verdict with no trusted merger's
release yet), the hive status comment at the top of the PR carries a *Your
move* section listing the replies that answer it:

- `/hive approve` when the swarm's verdict holds it;
- `/hive decision approve <why>` when it is parked for a decision;
- `/hive decision <what to change>` on a hive-authored PR, or a GitHub
  **Request changes** review on any other.

It also names the GitHub **Approve** review that does the same. The section is
edited in place, so it notifies nobody. It goes away once the wait ends: on the
next pass after the release, when the PR moves to another stage, or when it
closes.

On a trusted author's PR that the trusted-author lane merges anyway (its
review gate is not `enforce`), the section says the PR will still merge once
its checks are green and names the label that stops it (the first
`auto_merge.trusted_authors.exclude_labels` entry, `hold` by default).

The verdict release does not touch labels, so a `needs-human` label still
blocks the PR on every lane. On a **hive-authored** PR parked at
`stage/085-needs-decision`, a trusted merger's `/hive approve` also lifts a
`needs-human` that **Hive** added — the supersession sweep's or the
escalation's ask for a person, which your approval answers — and applies the
transition the adjudicator's hand-off prescribes: `reviewer-passed` is added
and `reviewer-handoff` removed, so no label has to be edited by hand
([#13309](https://github.com/hivecommons/hive/issues/13309)). The GitHub
**Approve** review lifts the park's labels on any PR, hive-authored or not:
once a trusted merger approves the current head after **Hive** applied the
`needs-human`, the next pass over the repository's pull requests takes that
label off together with the `stage/085-needs-decision` park it answers
([#27759](https://github.com/hivecommons/hive/issues/27759)). The hand-off
transition stays with the reply: the review lift changes no other label. It
fails closed: a `hold`, a standing **Request changes** review, an approval
that is untrusted, older than the park or on another head, and a label
removal the write-back gate or GitHub refuses all leave the labels on. Both
paths mirror the issue rule of
[#13075](https://github.com/hivecommons/hive/issues/13075): a
`needs-human` a person added, or one whose applier the timeline cannot name,
stays, no label is touched, and the reply says it still blocks the PR. CI,
soak, `hold` / `do-not-merge` and the verdict gates are unchanged. The reply
to every `/hive approve` on a PR says whether a `needs-human` label still
blocks it.

A recorded `/hive decision` also takes `needs-human` and
`stage/085-needs-decision` off, whoever added them, as the dashboard's Approve
does: an approval sends the PR to its merge path and an instruction sends it to
the fix queue. The hive does not add `needs-human` again on that head for a
stall reason that was already on record when the head was approved. If GitHub
refuses the label removal, the reply says the decision was **not applied** and
why, and nothing is recorded
([#26560](https://github.com/hivecommons/hive/issues/26560)). `hold`-class
labels and a sentinel alert stay on.

The dashboard's **Approve, let hive merge** (queue-merge) does not queue a PR
that changes a path listed in `auto_merge.human_merge_paths` for its repo: the
merge sweeps never merge such a PR, so the click answers 409 and points at
**Merge as maintainer** instead ([#21803](https://github.com/hivecommons/hive/issues/21803)).

For a PR whose closing claims were superseded by another merged PR, a trusted
maintainer with repository write access can reply `/hive decision reject` or
`/hive decision close superseded by #N`. Hive rechecks that the claimed issues
are closed and a different merged PR closed them; an explicit `#N` must match
that closer. It comments and closes the PR with `hive/superseded`, including
PRs opened by contributors, without pushing to their branches. Hold and
`do-not-merge` gates still prevent the close. When nothing supersedes the PR,
a bare `reject` keeps its ordinary meaning (changes requested, nudging the
author), while an explicit `close superseded by #N` is answered with why the
PR stays open. The sweep's
`hive/supersession-pending` cause label keeps the unresolved decision at 085
through CI or rebase failures; reopening the issue, rewriting the claim,
choosing `hive/keep-open`, or a trusted maintainer's `/hive decision approve`
on the PR's current head clears the sweep's park on its next pass — the same
`approve` reply used to answer the review swarm
([#22165](https://github.com/hivecommons/hive/issues/22165)).

On a **hive-authored** PR (`author/hive`) parked at `stage/085-needs-decision`
the same trusted human has a second lever
([#13041](https://github.com/hivecommons/hive/issues/13041)): a GitHub
**changes requested** review on the current head, or a `/hive decision <what
to change>` comment, moves the PR to `stage/070-fixing` and kicks the author
agent once per head with the review/decision text quoted verbatim plus the
swarm's outstanding findings; the swarm verdict for that head is superseded,
and the new head the agent pushes gets the normal swarm re-review. One kick per
(head, review/comment): a second sweep over the same head does not re-kick, a
dismissed review or a later approval by the same reviewer clears it — for a
`/hive decision <text>`, a GitHub **Approve** of that head or a
`/hive decision approve` from the person who typed it, after it
([#22855](https://github.com/hivecommons/hive/issues/22855)) — and a
changes-requested review left on an older head is outdated. The fix kick is
delivered ahead of the governor's own kick to the same agent in that eval
cycle, so it does not time out behind routine queue work; a kick that still
cannot be sent is logged as `review swarm kick not delivered` with the PR and
audited as `review_kick_undelivered`, and the planner re-plans it next cycle.
The whole comment after `/hive decision` is the instruction — numbered points
on the lines below the command are kept and quoted verbatim — and the
decision on the current head outranks the swarm's decision-requested verdict
on that head, so the stage moves in the same pass as the acknowledgement
rather than waiting on a re-review. A `/hive decision` whose first word is
`approve`, `approved`, or `lgtm` (a trailing comma or period is fine) is
recorded as approval; the rest of the comment is retained as its rationale. A
bare `yes` approves too, but `yes, but …` is a conditional answer and is routed
as an instruction. To request changes, start with the instruction
(e.g. `/hive decision change the PR body to Refs #123`). No fix is kicked
for an approval, requires_human is released for that head and the
PR follows the normal merge path. An acknowledged decision whose record did
not survive a pod restart is rebuilt from the comment thread; a decision
answered for an older head is left alone
([#14679](https://github.com/hivecommons/hive/issues/14679)).
On a PR read for its 085 or 070 label, a decision applies only to a head the
hive had already seen when the comment was posted: the time the hive first
listed that commit as the PR's head, on its own clock and kept across restarts
(never the commit's date, which whoever pushes writes). A `/hive decision`
posted before the hive first saw the current head does not apply to it, and
gets one reply asking you to post it again for that head. That includes a
decision typed in the minutes between a push and the hive's next look at the
PR: it is judged stale and must be posted again, the price of not trusting a
pusher-written date. When the hive has no sighting of the head yet, the sweep
records its own clock as the sighting, so a command already posted gets the
same reply. Before recording, on this PR and on one the review asks about,
the sweep also reads the PR's timeline, where GitHub dates force-pushes and
base changes itself. A head that left and came back always involves a
force-push after the hive first saw it (it left by one, or came back by one,
possibly followed by an ordinary fast-forward push no event records). So when
the latest force-push is not clearly older than the head's first sighting (or
than the question, when the review asked): if that force-push produced the
current head, your decision must be newer than it; if it produced another
commit, the current head came back afterwards at a time nothing records, so
the hive treats it as newly seen and your decision must be newer than that
new sighting. A decision posted at or before a change of the PR's base branch
does not bind either, since the same head can then merge a different change.
Each case gets one reply asking you to post the decision again for the
current head; a repost binds. While the timeline cannot be read, nothing is
recorded and nothing is posted; a later pass tries again.
The sweep also reads `/hive decision` at `stage/070-fixing`: approve the
current head after a body or metadata fix to release a standing request without
pushing a cosmetic commit. A later trusted GitHub APPROVED review on the same
head also supersedes the recorded request; an older approval does not. If
that review is later dismissed, or the reviewer asks for changes again on the
same head, the review-backed approval is dropped and the earlier instruction
stands again — a `/hive decision approve` comment is durable and is not.
The sweep also reads `/hive decision` on a PR at any other stage, or with no
stage label, while the hive's review verdict for the current head asks a
person to decide and nobody has answered it yet: the stage label can lag or
name another wait (`stage/072-returned-to-contributor` on a conflict) while
the hive still asks the question. Such a PR also takes `/hive help`,
`/hive decision reject` and `/hive decision close superseded by #N`. Only a
comment posted after the question was asked answers it, so an answer to an
earlier head's question never answers a later one. A decision given after the
head moved past the question gets one reply saying nothing was recorded and
that the hive asks again if the new head still needs a person.
The sweep also reads `/hive decision` while a question of the
[simple workflow](simple-workflow.md#when-a-worker-cannot-act) is open: the
hive added `needs-human` and commented "Needs decision: workers could not move
this". It is answered as at 085, by a comment posted after the question. A
`needs-human` that a person added is not such a question. A trusted
merger's `/hive decision` on a PR the hive is not asking about (not at 085 or
070, no verdict on the head asking a person, and no open question of the
simple workflow) is not recorded either: it
gets one reply saying so (none when the hive already recorded a decision
from that comment), naming the PR's stage and what works on it now (an
**Approve** review or `/hive approve` after a `requires_human` verdict, a
*changes requested* review), instead of silence. A *direction* — `/hive note
<what to change>`, or `/hive decision` whose text is not an approval — is
different: it is work to hand out, so it is recorded on any open pull request
whatever the stage labels say, against the live head, and routed by the
normal rework and takeover rules ([#29138](https://github.com/hivecommons/hive/issues/29138)).
Anyone else's gets no reply.
An adopted contributor PR whose fixer ran out of attempts is asked about: its
verdict becomes `requires_human` at the fix cycle cap, so the decision is
recorded there. On any PR, at
085 and 070 too, when a recorded approval cannot act yet because the PR
conflicts with its base branch, the reply says so. A recorded `/hive decision
approve` does not lift the review hold on the dashboard, which follows the
release rules above (an **Approve** review or `/hive approve`); the Decide row
names the recorded approval instead of saying nobody answered. When an owner
answers on their own PR, the row instead reads **Waiting on a second trusted account** for up
to three days, because GitHub refuses the author's own approval; then it
returns to **Decide** and asks you to bring a second trusted account.
Issue-link repair preserves edited `Refs` bodies and PRs with a recorded
decision, so it cannot restore auto-close over the owner's direction.
The 085 entry comment names both actions. The commenter must hold `write` or better on the
repo *and* be in the hive's trusted-merger set (the bar a human approval
already meets). `/hive decision <text>` on a PR the hive did **not** open, or
`/hive approve` / `/hive help` on any PR, gets one reply naming the review-side
equivalents instead of silence; the hive never pushes to a PR it did not open.
A `/hive decision <text>` on a PR stamped `author/clanker`, or unstamped and
opened by a login that runs a registered relay whose contributor profile has
proved it owns that login, is different: the direction is recorded and goes
back to its author's own hive, as with **Send back with a note** on the
dashboard.
A `/hive decision approve`, alone or with a reason after it, on any PR the
hive did not open is
recorded as the approval for the current head, as the dashboard's approval
is, and answers its `requires_human` question: on the owner's own PR GitHub
refuses the Approve review, so this is the owner's command. On a PR that
edits a fenced file — CI workflow or action files, the boundary guard's
rule files, or the pinned workflow golden files — it also releases the
workflow-path fence, which `/hive approve` never does, unless the reason on
the command line carries a
condition word anywhere (`but`, `after`, `once`, `if`, `when`, `until`,
`unless`, `pending`, `provided`, `only`, `however`, `though`, `although`,
`except`, `contingent`, `conditional`, `assuming`, `caveat`): the fence then
waits for an unconditional approval, such as the bare command on its own
line. The
contributor lane records it as the answer on every PR it evaluates — when it
reads the comment for the fence, and on a PR no fence trips while the verdict
still asks for a person — so it counts even where the PR carries no stage label
([Danathar/zfs-aurora-complex#254](https://github.com/Danathar/zfs-aurora-complex/pull/254),
hivecommons/hive#16121).

The self-merge sweep's review verdict hold (App-authored and trusted-author
PRs, [review-swarm.md](review-swarm.md)) is released by a person's GitHub
**Approve** review or a `/hive approve` reply posted after the swarm's
`requires_human` or `reject` verdict. Once the sweep has seen that release, the
PR also leaves `human_hold` on `/api/review/pipeline` and the owner's "your
turn" inbox; a newer blocking verdict puts it back. A fresh verdict drawn only
by a clean base-branch merge (a `Merge branch 'main'` update that leaves the
PR's own non-merge commits and its patch against the merge-base, compared like
a patch-id, unchanged) is not newer in that sense: the release counts from the
first blocking verdict on that content, on every lane below too. A merge that
carries conflict resolution, or whose cleanliness cannot be read, starts a new
hold like a new commit or a rebase (hivecommons/hive#13086).

On the contributor lane (PRs opened under a person's login, including the
owner's own) a trusted merger releases a `requires_human` verdict the same
way: an **Approve** review or a `/hive approve` reply posted after the verdict.
GitHub does not let the author approve their own PR, so the reply is how an
owner who opened the PR records the decision. Only a trusted merger's release
counts there, so a contributor cannot release their own PR. The lane records
the release in the same ledger, so the PR leaves "your turn" and
`stage/085-needs-decision` (hivecommons/hive#13085).

The merge-request relay an agent uses to land a PR refuses one the swarm holds
with `requires_human` or `reject` until a trusted merger has released it that
way, whatever `review.require_approval` says (hivecommons/hive#13085).

`/fixed` and `/reopen` are intentionally narrower: they work for the issue's own
reporter or for `write`/`maintain`/`admin` collaborators. `/fixed` plain prose is
only meaningful when Hive has already asked whether a merged referenced fix can
close the issue; an explicit `/fixed` works on any open issue. Ambiguous prose
with negation or remaining-work language asks the commenter to use `/fixed`
instead of closing. On a parked issue — many park for an action a person must
take outside the repository — the un-park sweep itself honours a maintainer's
`/fixed`, so a repository without the `/fixed` workflow still gets the close,
the label clean-up and one acknowledgement.

## Release-only owner steps

A parked issue can carry a typed `kind=release` owner-step marker naming a tag
and immutable commit SHA (see [hive-open-issue.md](hive-open-issue.md#recording-a-release-only-owner-step)).
By default it remains manual: cut the release and reply `/hive done`, or use
`/hive decision <text>` to change direction.

On a repo with `project.repo_policies[].release_on_approve: true`, the issue's
"What to reply" notice says that `/hive approve` creates the named tag at the
full immutable SHA; `/hive done` and `/hive decision <text>` remain available.
An eligible `/hive approve`, or the dashboard Your-turn menu's
"Release `<tag>`" action, makes the hub App create exactly that tag and GitHub
Release. The dashboard action has the same repository-write/owner gate as
"Release hold" and calls the same executor as the command. On a repo with
`label_driven: true` the sweep answers `/hive approve` with the triage-label
pointer before reaching the release step, so `release_on_approve` has no effect
there and the dashboard offers no "Release" action either.
Immediately before the write, Hive confirms that the target is still the
default-branch head or its named ancestor, the tag is absent, and every required
check is green. When `release_version_source` names a repository-relative text
file such as `VERSION`, its value (with an optional leading `v`) must also match
the tag. A refusal names the failed condition and leaves the issue parked; a
success posts the release URL, records an audit event, and clears only Hive's
parking labels. Replaying an answered command cannot create another release.
The App performs this operation; the agent `gh release create` prohibition is
unchanged.

## Attention ack and snooze

Attention episodes ([#16270](https://github.com/hivecommons/hive/issues/16270))
ask one named person to act on one condition. `/hive ack` and
`/hive snooze <duration>` let that person, or a maintainer, answer the ask
without resolving it ([#16359](https://github.com/hivecommons/hive/issues/16359)):

- The command must be the first non-empty line of a recent, unedited comment
  by a human, outside quotes and fences — the same rules as the un-park
  commands. Only the hive named by `github.attention.admitter` for the
  repository answers, so a fleet replies once.
- Without an `[episode]` argument the command applies to every unresolved
  episode on the item that you may act on. To target one, pass the key prefix
  shown in the item's attention status section, e.g. `/hive ack 3f9a0c12b7de`.
- `/hive ack` records who acknowledged and when; `/hive snooze` records who
  snoozed and until when. Both are stored on the episode in the attention
  ledger, refresh the status section, and get one reply.
- **Acknowledgement is not approval.** Neither command adds or removes a
  label, releases a security, merge or review hold, or opens a merge gate. To
  release a hold use the lever the hold names (for example a trusted merger's
  GitHub **Approve** review); to resolve the episode, fix the condition — it
  resolves when Hive no longer observes it.
- A caller who is neither the episode's responsible person nor a maintainer
  is ignored in silence and nothing is recorded. A malformed duration from an
  eligible caller gets a reply explaining the accepted forms.

## Prose replies on parked issues

Plain approvals such as "approved", "go ahead", "sounds good", or "ship it" do
not un-park an issue. When an eligible maintainer writes prose that looks like
assent, Hive posts a hint asking for `/hive approve` or `/hive decision <text>`
and leaves all labels unchanged. This avoids turning casual agreement into a
state-changing instruction.

## Model-defined replies

A repository bound to a [workflow model](design/workflow-models.md) may
declare its own human-gate verbs per state (`replies`). On a parked issue in
such a repository, `/hive <verb>` with one of those verbs — multi-word verbs
are fine, case does not matter — is accepted like `/hive decision`: the
parking labels are cleared, `approved-direction` is added, the label the model
maps to the verb's target state is applied when it declares one, and the reply
comment says what the model did with the verb. Any text after the verb is kept
as the decision. The Activity Monitor's human-gate pill offers the same verbs
after the built-in ones. Repositories without a binding, and pull requests,
behave exactly as described above; the model's verbs are not recognised there.

## Idempotency markers

Hive marks its standing parked-issue notice with
`<!-- hive:unpark-notice:9879 -->` and edits that comment in place when the
issue options change. Each answer to a specific maintainer comment is marked
with `<!-- hive:unpark-reply:9879 id=<comment-id> -->`. The sweep and the
on-demand `/hive help` workflow both check that per-comment marker before
posting, so reruns and sweep/action overlap do not duplicate replies or repeat
label changes.

The `/fixed` workflow uses the reporter-confirmation labels and comments
described above. While Hive waits, issues carry `needs-reporter-confirmation`
(and may also carry `needs-human` when the reporter is a maintainer). `/reopen`,
label-helper, and assignment-helper commands are single-comment workflows;
repeat comments can repeat their documented action.

However an issue closes — `/fixed`, a merged PR's `Fixes #N`, or by hand — Hive
clears the stage labels it left on it: the closed-issue sweep (every 10
minutes) strips `stage/*` and a Hive-added `needs-human` from recently closed
issues, so a closed issue never sits in the dashboard tracker as needing a
decision ([homebrew-hive#127](https://github.com/hivecommons/homebrew-hive/issues/127)).
A person's `needs-human` and any `hold` stay.

## The `hive/selfreport` label

Issues labelled `hive/selfreport` were filed by a hive about itself
(`[selfreport] <class>: …`, see [fleet-report.md](fleet-report.md)). Each
affected hive is listed in the `Affected hives (N)` block of the body; hives
that hit the same condition add themselves rather than filing duplicates, so
the body block is the fleet-wide tally. Hives post a "cleared on <hive>" comment when the
condition stops — at most once per hive per 24h for a flapping condition, and
never under a closed issue (the hive reads the state first and records the
close) — but never close these issues; close them when the fix has rolled
out. Closing a self-report silences its reporter for that fingerprint for as
long as the reporter keeps observing the condition (the 7-day cooldown runs
from the last observation, not the close), so an old build that still carries
the bug does not re-file daily after an "already fixed on v5" close. A hive
that was quiet about it for 7 days and then sees it again files a new issue,
so `/reopen` the original instead if the fix did not hold.

## Label-driven repositories

Some repositories accept and park issues entirely with labels and their own
lifecycle bot (for example `needs-triage` → `triage/accepted`, with the bot
removing `needs-human`). Clearing those labels from Hive would fight that
workflow, so an operator can opt a repository in per repo — in the config file
or from the dashboard (Settings → Repos → "Label-driven approvals
(Prow-style)", write or owner role):

```yaml
project:
  label_driven_approval_labels: [triage/accepted]   # default
  label_driven_trust_org_members: true              # default (Prow's rule)
  label_driven_trusted_bots: [kubestellar-prow[bot]]   # default
  # label_driven_supersede_park_actors: ["github-actions[bot]"]   # default empty
  repo_policies:
    - repo: projectbluefin/common
      label_driven: true
      # label_driven_approval_labels: [accepted]    # optional per-repo list
      # label_driven_supersede_park_actors: ["github-actions[bot]"]   # optional per-repo list
```

This is strictly opt-in (hivecommons/hive#11313). Repositories without
`label_driven: true` behave exactly as described in the sections above; the only
global changes are that an `issues` label webhook lets the un-park sweep run
early, and once-only reply markers are trusted only when the hive itself wrote
them.

On an opted-in repository the un-park sweep:

- posts no "What to reply" notice (`<!-- hive:unpark-notice:9879 -->`) and no
  hint for prose assent;
- treats a **trusted** addition of an approval label as approval: it removes
  the park labels Hive itself added, adds `approved-direction`, and replies once
  per acceptance (`<!-- hive:label-approval:11313 event=N -->`). No `/hive`
  comment is needed;
- answers `/hive approve` and `/hive decision <text>` the same way (Hive-added
  park labels only; the same applies to `hive/already-done`, the configured
  `hub.contribute_already_done_label` and `hive/likely-done`), and also accepts them from collaborators with the GitHub
  **triage** role; `/hive help` gets a one-line reply pointing at the labels;
- never removes a park label a person added, nor `hold` / `do-not-merge`. When
  one of those is present the issue stays parked and Hive posts one
  "accepted, but still held by …" note naming the labels. When a person's park
  label is what withholds the approval, that note has its own marker
  (`<!-- hive:label-approval-pending:11313 event=N -->`): once the label is
  removed, the next pass completes the acceptance with no further reply.

#### Lifecycle bots that park every new issue

Some repositories run a lifecycle bot that adds `needs-human` to every new
issue and never removes it; Hive's rule of removing only its own park labels
would then keep an accepted issue parked forever
([#13605](https://github.com/hivecommons/hive/issues/13605)). List that bot in
`label_driven_supersede_park_actors` (project-wide, or per repo under
`repo_policies[]`) and a trusted acceptance added **after** the bot's park
label supersedes it: Hive removes the label, says so in the release comment
("`needs-human` (added by @github-actions[bot]), superseded by the acceptance
as this repository's configuration allows"), and releases the issue. A park
label added by a person, by an unlisted bot, or by a listed bot *after* the
acceptance still blocks exactly as before, and `hold` / `do-not-merge` are
never superseded. The list is empty by default.

Parked issues are still filtered from enumeration, and Hive may still add
`stage/045-needs-decision` with a comment asking the question. (Owner
decision, 2026-10-17: issues park at `stage/045-needs-decision`;
`stage/085-needs-decision` is PR-only. The un-park sweep still clears a
pre-045 085 from an issue.)

### Who may apply the approval label

Only the actor of the most recent `labeled` event for the label is checked
(removing and re-adding re-evaluates the newest event). Trusted, in order:

1. a bot in `label_driven_trusted_bots` (Prow command bots relaying
   `/triage accepted`). The default list is only `kubestellar-prow[bot]`.
   `github-actions[bot]` is not trusted by default because it is the shared
   identity of every workflow in the repo; if your Prow emulation runs as
   `github-actions[bot]`, add it explicitly per deployment;
2. a collaborator whose GitHub `role_name` is `triage`, `write`, `maintain` or
   `admin` (custom roles that build on triage count as triage);
3. a public member of the repository's owning org, when
   `label_driven_trust_org_members` is on (default).

Anything else — an untrusted person, an unlisted bot, a label Hive applied
itself, or a timeline that could not be read — is **not** approval; the sweep
fails closed and logs once.

### What each label does on a label-driven repository

Label approval layers on top of the existing label paths rather than replacing
them; the table states every effect in one place.

| Label | Un-park sweep (label-driven repo) | PR self-authorization sign-off | Reporter-trust admission (`issue_filter.reporter_trust`) |
|---|---|---|---|
| `triage/accepted` (or configured approval label) applied by a trusted actor | Releases the issue: Hive-added `stage/045-needs-decision` (and retired spellings) removed, `approved-direction` added, one reply; `needs-human` is kept even when Hive added it (only the `/hive` commands lift a Hive-added one) | Counts as human sign-off, like `approved-direction` | Unchanged: still one of the labels that admits an untrusted reporter's issue if listed in `untrusted_require_labels` |
| same label applied by an untrusted actor / unreadable timeline | No effect (fail closed) | Not sign-off | Unchanged |
| `approved-direction` | Issue is not parked | Human sign-off (unchanged) | n/a |
| `stage/045-needs-decision` added by Hive | Removed on label approval or `/hive approve` | Parked → no sign-off | n/a |
| `stage/045-needs-decision` added by a person | Kept; issue stays parked, Hive posts one "still held" note | Parked → no sign-off | n/a |
| `needs-human` added by Hive | Removed on `/hive approve` / `/hive decision` / `/fixed` / `/hive close` — the maintainer's answer to the hive's own ask ([#13075](https://github.com/hivecommons/hive/issues/13075)); kept on label approval; removed when the issue closes | Parked → no sign-off | n/a |
| `needs-human` added by a bot listed in `label_driven_supersede_park_actors` before the acceptance ([#13605](https://github.com/hivecommons/hive/issues/13605)) | Removed on label approval, named in the release comment; added after the acceptance it is kept like a person's | Parked → no sign-off | n/a |
| `needs-human` added by a person (or unreadable timeline) | Kept on a label-driven repo: the lifecycle bot owns it, and only a person removes it; the issue stays derived at 045 and out of the agent queue. (Elsewhere `/hive approve` / `/hive decision` / `/fixed` / `/hive close` lift it whoever added it — [docs#419](https://github.com/hivecommons/docs/issues/419).) | Parked → no sign-off | n/a |
| retired `needs-decision` / `needs-direction` ([#12683](https://github.com/hivecommons/hive/issues/12683)) | Migrated by the issue stage reconciler: `stage/045-needs-decision` added, retired label removed; a person's retired label therefore becomes a Hive-added 045 and `/hive approve` can clear it | Parked → no sign-off | n/a |
| `hold`, `do-not-merge` | Kept; issue stays parked (unchanged) | Hold (unchanged) | n/a |

## How the hive sees comments

The un-park path is polling, not a webhook: every sweep lists open issues, keeps
the "What to reply" notice on issues parked by `needs-human` or
`stage/045-needs-decision`, and then considers the newest eligible
comments within a bounded seven-day window and a per-sweep action cap. Agents may
still read issue threads directly in their prompts, but the deterministic label
transition to `approved-direction` happens only when the sweep accepts
`/hive approve` or `/hive decision <text>`.
