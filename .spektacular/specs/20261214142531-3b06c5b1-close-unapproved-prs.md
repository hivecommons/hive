---
created_date: "2026-12-14"
document_status: final
closed_date: "2026-12-14"
---

# Feature: 20261214142531-3b06c5b1-close-unapproved-prs

<!--
  OVERVIEW
  A concise summary: what, what problem, who benefits.
-->
## Overview

Hives that manage public repositories are increasingly flooded by outside authors who point an LLM at a repository and open pull requests directly, outside the contributor relay. In a single night, one author can open dozens of PRs against existing issues, many of them duplicates of work already in progress. Each one still costs a maintainer triage, review time and a manual close. This feature adds an opt-in, per-repository mode to the existing clanker-requested policy that closes PRs from authors who are not approved for that repository, with an editable notice that steers them to file an issue or contribute through the relay. Approval comes from GitHub repository association, a verified contributor trust tier, or an explicit list of accounts kept hive-wide and per repository. Operators can try it first in a report-only mode and manage every setting from the dashboard or the admin MCP. Maintainers get their review time back, and relay contributors and approved people are never affected.

<!--
  REQUIREMENTS
  Specific, testable behaviours. Bold title on the checkbox line, detail indented below.
-->
## Requirements

### Modes and scope

- [ ] **Hive-wide action for the clanker-requested policy**
  Operators can set the clanker-requested policy's action for the whole hive to `park`, `close` or `report`. `park` is the default and behaves as the policy does today, except for the three deliberate changes listed under "Unchanged when not configured".
- [ ] **Per-repository action override**
  Operators can give any managed repository its own action (`off`, `park`, `close` or `report`) or leave it to inherit the hive-wide action. A repository whose effective action is `off` is never parked, closed or reported on by this policy.
- [ ] **Hive-wide switch and per-repository actions**
  While the hive-wide clanker-requested switch is off, a repository that inherits does nothing, and a repository with its own `park`, `close` or `report` action runs that action anyway, so a single repository can opt in alone. There is no hive-wide `off` action: the existing switch already means off.
- [ ] **Effective action and entering a mode**
  A repository's effective action is its own action if set, otherwise the hive-wide action while the hive-wide switch is on, otherwise `off`. A repository enters `close` or `report` whenever its effective action changes to that value, whether through its own setting, the hive-wide action or the hive-wide switch. Each new entry restarts the "already open" boundary.
- [ ] **Unchanged when not configured**
  A hive that never sets the new action, approved tiers, approved accounts or notice wording has its saved configuration unchanged after being loaded and saved by the new release, closes and reports nothing, and parks exactly as before except for three deliberate changes: the relay setup link points to current documentation, relay work stays exempt after its relay task ends, and verified contributors in the default approved tiers (trusted, merger, advisor) are no longer parked.

### Who is approved

- [ ] **One definition of approved, in every mode**
  The same approval rules decide who is left alone in `park`, `close` and `report` alike.
- [ ] **Approval by repository association and trusted reporters**
  The system treats a PR author as approved when their GitHub association with that repository is in the hive's trusted associations (owner, member and collaborator by default), or when the hive already trusts them as a reporter. Everyone the policy never parks today stays approved.
- [ ] **Approval by contributor trust tier**
  Operators can choose an explicit set of contributor trust tiers that count as approved (by default only the operator-granted tiers: trusted, merger and advisor; the automatically granted contributor tier and the self-registered newcomer tier are not included unless an operator adds them). An author matches only when their contributor profile is in a chosen tier and they have proven they own the GitHub login. A revoked contributor never matches.
- [ ] **Per-repository tier set**
  Operators can give a repository its own set of approved tiers, which replaces the hive-wide set for that repository and so may narrow or widen tier approval there. An empty repository set means no tier approves anyone in that repository, which differs from inheriting. Clearing the override returns the repository to the hive-wide set. It never affects association approval or the exemptions.
- [ ] **Approval by explicit account list**
  Operators can approve specific GitHub accounts for the whole hive and add further accounts for individual repositories. An entry stays matched to the same account after the account is renamed, and adding a login that GitHub does not know is refused.
- [ ] **Displayed login follows renames**
  After an approved account is renamed on GitHub, the dashboard and the admin MCP show its new login no later than the next time the policy evaluates a PR from that account or an operator opens the list.
- [ ] **Per-repository account lists only add**
  A repository's own account entries add to the hive-wide account list. They can never remove an account on the hive-wide list.
- [ ] **Any source approves**
  The system treats an author as approved when any one source matches: association or trusted reporter, tier, or account list. There is no setting that requires several sources, and no deny list.
- [ ] **Recorded reasons for non-approval**
  Whenever the policy closes, parks or reports a PR, it records why each source failed to approve the author, using these values: no qualifying association, no contributor profile, login not verified, tier not in the approved set, contributor revoked, not on the account list.
- [ ] **Approval is evaluated live, and losing it never closes**
  The system decides approval at the moment it acts on a PR, using the current settings, tiers and lists. Gaining approval applies from the author's next PR and does not remove an existing park, which stays a person's decision. Losing approval (by revocation, a tier dropped from the set, a narrowed repository tier set, an account removed from a list, or a lost association) never closes a PR that is already open: on its next evaluation, each such open PR, except relay PRs and released PRs, is parked in a `park` or `close` repository and is left alone in a `report` or `off` repository, since `close` would not have closed it. New PRs from that author are treated by the repository's current action. Nothing already closed is reopened.

### Always exempt

- [ ] **Automation is never closed**
  PRs authored by the hive's own App or identities, or by any GitHub bot account (for example dependency updaters), are never parked, closed or reported. A human-type account that happens to be driven by an LLM is not exempt.
- [ ] **Relay work is never closed**
  A PR that came through the contributor relay is never parked, closed or reported, including after the relay task that produced it has ended.
- [ ] **Exemptions and association approval cannot be switched off per repository**
  No repository setting removes association approval or the automation and relay exemptions.

### Closing

- [ ] **Close an unapproved author's new PR**
  In a repository whose effective action is `close`, when a PR from an author who is neither approved nor exempt is opened, or is reopened without being released, the system posts one close notice, marks the PR with the policy's label and closes it.
- [ ] **A reopen counts as a new PR**
  A PR that the policy did not close (for example one its author or a maintainer closed) and that is reopened is handled as if it were opened at the moment of the reopen, by the repository's current action.
- [ ] **Act promptly, with a backstop**
  The system closes a new or reopened PR within five minutes while GitHub event delivery to the hive is working, and within 15 minutes even when event delivery is interrupted, up to the hourly safety limit.
- [ ] **Hourly safety limit**
  A repository's policy automatically closes no more than 60 new or reopened PRs in any hour. Beyond that, further PRs that would be closed are parked instead, and the dashboard shows a warning on that repository. Operator-confirmed backlog closes and silent re-closes of an author's reopen do not count toward this limit and are not parked because of it.
- [ ] **Review waits for the decision**
  In a repository whose effective action is `close`, the hive starts no review, approval or merge-queue activity on a PR from an author who is not approved until the policy has decided on it, including PRs deferred by a limit or a failed check.
- [ ] **PRs opened before the switch are parked, not closed**
  An unapproved author's PR that was already open when the repository last entered `close` gets today's park treatment instead of being closed.
- [ ] **Same rule for drafts, forks and issue-linked PRs**
  Draft PRs, PRs from forks and PRs from branches are treated the same way. When the PR is linked to an issue, the notice names that issue.
- [ ] **A person's release is permanent**
  A PR is released when a person other than the hive and the PR's author reopens it after the policy closed it, or removes the policy's label after the policy parked or closed it. A maintainer reopening a PR the policy did not close is not a release. The system never parks or closes a released PR again.
- [ ] **A released or approved PR proceeds normally**
  When a PR is released, or when an author who is now approved reopens a PR the policy closed, the hive removes its own label if still present, and the PR goes through the hive's review automation like any other.
- [ ] **An author's reopen follows the current action**
  When the author reopens a PR the policy closed and is still unapproved: in `close` the system closes it again without a second close notice; in `park` it is parked with the park notice; in `report` it gets a "would close" record; in `off` nothing happens. The system never reopens a PR itself.
- [ ] **No action without certainty**
  When the system cannot complete the approval or relay check (for example a GitHub or registry error), it takes no action on that PR and tries again later.

### Report-only mode

- [ ] **Report without changing GitHub**
  In a repository whose effective action is `report`, the system makes no label, comment or state change on GitHub. It records each PR opened or reopened since the repository last entered `report` that `close` would have closed, with the recorded reasons. PRs already open when the repository entered `report` are not counted, matching what `close` would do to them.
- [ ] **See what would have been closed**
  Operators can see how many PRs, and which ones, would have been closed in each reporting repository over the last 14 days.

### Notices

- [ ] **Editable close notice**
  Operators can edit the close notice for the whole hive and override it for a repository, preview it, and reset it to the default wording. The notice can include the linked issue and the relay setup link, and is limited to 4,000 characters. An existing clanker-requested addendum is appended after the notice, custom or default, as it is today.
- [ ] **Linked issues in notices**
  When a PR links no issue, the notice leaves out the text that refers to the linked issue. When it links several, the notice lists all of them.
- [ ] **Editable park notice**
  Operators can edit the park notice the same way, for the whole hive and per repository.
- [ ] **Never the same notice twice**
  Whatever the wording, and however often it is edited or the PR is re-evaluated, no PR ever receives the same kind of notice (park or close) from this policy more than once, and no PR enters a repeated close-and-notice cycle.
- [ ] **Current relay docs**
  The relay setup link in both notices points to the documentation for the hive's current release line.

### Clearing the backlog

- [ ] **Close the parked backlog on demand**
  For a repository whose effective action is `park` or `close`, operators can close the PRs this policy has parked, excluding released PRs, relay and automation PRs, and PRs whose author is now approved. They see the list and confirm it first; the confirmation is refused if the list has changed since it was shown. Each PR is checked again at the moment it is closed and skipped if its author became approved, it was released, or it was closed in the meantime. Each closed PR receives the close notice, so its author learns why. Backlog closes run in batches of no more than 10 at a time, after any new PRs waiting to be handled, and the run is recorded as the operator's action.

### Dashboard, admin MCP and audit

- [ ] **See the policy working**
  For each repository where the policy is active, operators can see how many PRs it closed, re-closed, parked and reported as "would close" over the last 24 hours, 7 days and 30 days, how many closed PRs maintainers reopened (as a count and a share of closes), when it last closed a PR, and how many PRs it skipped because a check failed or a limit deferred them, each PR counted once per window. The same figures are readable through the admin MCP.
- [ ] **Warn when the policy cannot act**
  The dashboard shows a warning on a repository whose effective action is `close`, naming the cause: after three consecutive closes or notices that GitHub refused (cleared by the next successful close); after three consecutive approval or relay checks that could not be completed (cleared by the next completed check); when the hourly safety limit is reached (cleared at the end of that hour); or, on a hive that receives GitHub event delivery, when PRs whose opening was never delivered as an event are found twice in a row (cleared once a PR arrives through event delivery and is handled). On a hive that receives no event delivery, the dashboard instead shows an informational note that PRs are handled by the backstop alone.
- [ ] **Every setting in the dashboard**
  Operators can view and change every setting of this feature, at hive and repository level, in the dashboard. Account entries show both the login and the account identity.
- [ ] **Every setting through the admin MCP**
  Every setting of this feature, at hive and repository level, can be read and changed through the admin MCP. This includes the existing clanker-requested switch, label and addendum, which the admin MCP cannot change today.
- [ ] **The MCP preview flags widening**
  The admin MCP preview says plainly when a change would treat any author more leniently in any repository: moving an effective action down the order `close`, `park`, then `report` or `off`; turning the hive-wide switch off; widening a tier set; adding an approved account, trusted association or trusted login; or removing a repository override so that a looser hive-wide value applies. It says nothing of the kind for a change that only tightens.
- [ ] **The backlog action through the admin MCP**
  Operators can run the backlog close through the admin MCP. The preview lists the PRs that would be closed, and the confirmation is refused if that list has changed.
- [ ] **Settings survive a hub sync**
  On a hive managed by a hub, every setting of this feature keeps the value the operator set after the hub's configuration sync runs.
- [ ] **Everything is audited**
  The audit log records every close, re-close, park, release, "would close", safety-limit deferral and backlog run, each with the repository, the PR, the author's login and account identity, the recorded reasons, and the actor. It also records every change to the action, tiers, account lists and notice wording, with who made it, the values before and after, and the scope.

### Documentation

- [ ] **Documented for operators and contributors**
  The contributor relay, trust tier, dashboard and admin MCP documentation describe the new modes, settings, exemptions and rollout path.

<!--
  CONSTRAINTS
  Hard boundaries the solution must operate within. One bullet per constraint.
-->
## Constraints

- Must target the v6 release line and be built against it.
- Must act on PRs only through the hive's own comments, labels and closes.
- Must extend the existing clanker-requested policy (its detection, one-time notice, per-pass limit, label and human-release behaviour) rather than add a separate feature that also acts on outside PRs.
- Must be opt-in: nothing is closed or reported on any hive until an operator selects the close or report action.
- Must not widen who counts as a trusted reporter for issue admission or the reporter-trust merge hold: approval for PRs is separate from reporter trust.
- Must use the hive's existing contributor trust tiers and contributor registry as the tier source, and GitHub's own author association as the association source.
- Must expose its settings through the existing dashboard settings (the reporter-trust controls and the per-repository rows) and through the existing admin MCP settings read and two-step preview-and-confirm write contract, with that contract's owner-only and audit rules.
- Must work on hives that receive no GitHub webhook delivery, meeting the 15-minute close bound through the backstop alone.
- On a hive managed by a hub, the hub's configuration sync must not silently drop or reset any of this feature's settings.
- Must not name the project, hive or person whose activity motivated this work, in the spec, the plan, the RFC, the published issues, the code, the tests or the documentation.
- The testing plan must start with failing tests that capture the required behaviour before the implementation that makes them pass.
- CI is the test verdict: the plan must not rely on running the repository's test suite locally (repository policy).

<!--
  ACCEPTANCE CRITERIA
  Binary conditions that define done. Bold title on the checkbox line, detail indented below.
-->
## Acceptance Criteria

### Modes and scope

- [ ] **Default is today's park**
  With clanker-requested on and no action set, an unapproved author's new PR is labelled, held and given the park notice, and stays open, as before this change apart from the three deliberate changes.
- [ ] **Per-repository override wins**
  With the hive-wide action `park`, repository A set to `close` and repository B left to inherit: an unapproved author's new PR in A is closed, and the same author's new PR in B is parked and stays open.
- [ ] **Inheriting a hive-wide `close`**
  With the hive-wide action `close` and repository A left to inherit: an unapproved author's PR opened in A after the hive-wide action was set to `close` is closed, and one opened before is parked.
- [ ] **Hive-wide switch off**
  With the hive-wide clanker-requested switch off, repository A left to inherit and repository B set to `close`: an unapproved author's new PR in A gets no label, notice, close or "would close" record, and the same author's new PR in B is closed.
- [ ] **Turning the switch on counts as entering**
  With the hive-wide action `close` and repository A left to inherit, an unapproved author's PR opened in A while the switch was off is parked, not closed, once the switch is turned on. One opened after the switch is turned on is closed.
- [ ] **`off` does nothing**
  In a repository whose effective action is `off`, an unapproved author's new PR gets no label, no comment and no state change, and no "would close" record.
- [ ] **Existing configuration round-trips**
  A configuration saved before this change is unchanged after being loaded and saved by the new release. On it, the hive closes and reports nothing, and parks exactly as the previous release did except that the park notice's relay link points to current documentation, relay PRs stay exempt after their relay task ends, and a verified contributor in `trusted`, `merger` or `advisor` is not parked.

### Who is approved

- [ ] **Approved authors are not parked either**
  In a `park` repository, a new PR from a verified `trusted` contributor who has no association with the repository gets no label or notice. A new PR from an account on the approved list gets no label or notice.
- [ ] **Associated authors are not closed**
  In a `close` repository, a new PR from a collaborator, member or owner of that repository stays open with no label or notice. A new PR from an author listed as a trusted reporter stays open too.
- [ ] **Default tiers**
  With no tier set configured, a verified contributor in `trusted`, `merger` or `advisor` is approved, and a verified contributor in `contributor` or `newcomer` is not.
- [ ] **Tier approval needs a verified login**
  A contributor profile in an approved tier that has not proven ownership of its GitHub login does not approve that login: the PR is closed. Once the same profile is verified, that author's next PR stays open.
- [ ] **Revoked never approves**
  A revoked contributor's new PR is closed, whatever tier set is configured.
- [ ] **Per-repository tier set replaces the hive set**
  With the hive-wide set `trusted` and repository A's set `contributor`: in A, a verified `contributor` author's PR stays open and a verified `trusted` author's PR is closed.
- [ ] **Empty and cleared repository tier sets**
  With repository A's tier set saved as empty, a verified `trusted` author with no other approval has their new PR closed in A. After A's override is cleared, the same author's next PR in A stays open under the hive-wide default.
- [ ] **Account list survives a rename**
  An account added to the approved list by login stays approved after the account's login changes on GitHub. Its next PR under the new login stays open, and after that PR the dashboard and the admin MCP show the new login.
- [ ] **Unknown login is refused**
  Adding a login that does not exist on GitHub to an approved list is refused with an error, through the dashboard and through the admin MCP, and the list is unchanged.
- [ ] **Per-repository accounts only add**
  An account added only to repository A's account list is approved in A and closed in repository B (both set to `close`). An account on the hive-wide account list stays approved in every repository, whatever that repository's own account entries are.
- [ ] **Any single source approves**
  An author who matches exactly one source (only the account list, only a tier, or only an association) has their PR left open in a `close` repository.
- [ ] **Reasons are recorded**
  For a closed PR whose author has an unverified contributor profile in `trusted` and is on no account list, the audit entry records "no qualifying association", "login not verified" and "not on the account list".
- [ ] **Gaining approval is not retroactive**
  An author whose PR was closed and who is then approved: the closed PR stays closed, and their next PR stays open. A parked PR whose author is then approved stays parked until a person removes the label.
- [ ] **Losing approval never closes an open PR**
  An approved author with open PRs in a `close`, a `park`, a `report` and an `off` repository is removed from the account list. Their next new PR in the `close` repository is closed. On the next evaluation, their existing PR in the `close` repository and in the `park` repository is parked and not closed, and the ones in the `report` and `off` repositories get no change on GitHub and no "would close" entry. The same holds when the approval is lost by narrowing the tier set instead.

### Always exempt

- [ ] **Bots and the hive are untouched**
  In a `close` repository, PRs from the hive's App, from the hive's own identities and from a GitHub bot account (for example a dependency updater) get no label, notice, close or "would close" record.
- [ ] **Repository settings cannot remove exemptions**
  In a `close` repository given its own tier set and account entries that exclude them, a new PR from a collaborator, from a bot account, and through the relay each stays open with no label or notice.
- [ ] **Relay PRs are untouched, even later**
  A PR opened by a contributor through the relay stays open with no label or notice, both when it is opened and every time it is evaluated after the relay task that produced it has finished.

### Closing

- [ ] **Close on open**
  In a `close` repository, within five minutes of an unapproved author opening a PR while GitHub event delivery to the hive is working, the PR is closed, carries the policy's label, and has exactly one notice from the hive.
- [ ] **Closed even without event delivery**
  While GitHub event delivery to the hive is interrupted, an unapproved author's new PR in a `close` repository is closed within 15 minutes of being opened.
- [ ] **Hourly safety limit**
  When 61 unapproved authors' PRs are opened in a `close` repository within one hour, 60 are closed, the 61st is parked with the park notice, and the dashboard shows the safety-limit warning on that repository.
- [ ] **Backlog and re-closes are outside the safety limit**
  A backlog close of 70 parked PRs in a `close` repository closes all 70 without a safety-limit warning, and new unapproved PRs opened during the run are counted against the limit on their own: the first 60 of them in the hour are closed. An author's reopen of a policy-closed PR is closed again even after 60 automatic closes in the hour.
- [ ] **No review work before the decision**
  An unapproved author's PR in a `close` repository receives no review, approval or merge-queue activity from the hive before it is closed, including when its handling was deferred by a limit or a failed check.
- [ ] **Pre-existing PRs are parked**
  An unapproved author's PR that was open before the repository entered `close` is labelled and parked, gets the park notice, and stays open. After the repository moves to `park` and back to `close`, an unapproved author's PR opened while it was in `park` is parked, not closed.
- [ ] **A reopened PR the policy did not close**
  In a `close` repository, an unapproved author's PR that was opened before the switch and that the author closed and then reopens after the switch is closed with the close notice. A maintainer reopening a PR the policy did not close does not stop the policy from acting on it.
- [ ] **Drafts, forks and linked issues**
  A draft PR and a PR from a fork, both from an unapproved author, are closed the same way. A closed PR that links one issue has that issue's number in its notice; one that links two issues has both numbers; one that links none has no linked-issue text.
- [ ] **Label removal is a release**
  After a maintainer removes the policy's label from a parked PR, the PR is never labelled, closed or given another notice by the hive, including by the backlog action, and receives the hive's normal review activity.
- [ ] **Maintainer reopen is a release**
  After a maintainer reopens a PR the policy closed, the policy's label is gone, the PR stays open through every later evaluation, gets no further notice, is never closed by the hive again, and receives the hive's normal review activity.
- [ ] **Approved author's reopen proceeds normally**
  When an author whose PR the policy closed is approved and then reopens it, the PR stays open, the policy's label is removed, and it receives the hive's normal review activity.
- [ ] **Author reopen follows the current action**
  When an unapproved author reopens their own PR that the policy closed: in a `close` repository it is closed again within five minutes and still carries exactly one close notice; in a `park` repository it stays open with the park notice; in a `report` repository it gets a "would close" entry and no change on GitHub; in an `off` repository nothing happens. The hive never reopens a PR.
- [ ] **Errors take no action**
  When GitHub or the contributor registry returns an error during the approval check, the PR gets no label, notice or close, and is handled normally once the error clears.
- [ ] **Relay check errors take no action**
  When the check for whether a PR came through the relay cannot be completed, the PR gets no label, notice or close, and is handled normally once the check succeeds.

### Report-only mode

- [ ] **Report changes nothing on GitHub**
  In a `report` repository, an unapproved author's new PR gets no label, comment or close. The audit log has one "would close" entry for it, with the recorded reasons. An unapproved author's PR that was already open when the repository entered `report` gets no "would close" entry.
- [ ] **Report list in the dashboard**
  The dashboard shows, per reporting repository, the number of PRs that would have been closed in the last 14 days and links to each one. Entries older than 14 days are not shown.

### Notices

- [ ] **Edited close notice is used**
  After an operator saves a custom close notice for the hive, the next closed PR's notice has that text. After a repository override is saved, PRs closed in that repository use the override, and other repositories keep the hive text.
- [ ] **Placeholders, cap and reset**
  A notice that uses the linked-issue and relay-link placeholders renders the PR's linked issue and the relay setup link. After reset, the default wording is restored. A notice longer than 4,000 characters is refused on save. With an addendum configured, the addendum appears after the custom notice text.
- [ ] **Edited park notice is used**
  After an operator saves a custom park notice for the hive, the next parked PR's notice has that text. After a repository override of the park notice is saved, PRs parked in that repository use the override, and other repositories keep the hive text.
- [ ] **Notice preview**
  Previewing a notice in the dashboard shows the rendered text with an example linked issue and the relay setup link filled in, followed by the addendum if one is set, and posts nothing to GitHub.
- [ ] **Never the same notice twice**
  After the notice wording is changed, a PR that already has a park or close notice receives no second notice of the same kind, however many times it is evaluated afterwards.
- [ ] **Relay link targets the current line**
  The relay setup link in the default close and park notices opens the relay documentation for the hive's current release line, not an older one.

### Clearing the backlog

- [ ] **Backlog close closes only eligible PRs**
  With four PRs the policy parked in a repository (one whose author has since been approved, one from which a maintainer has since removed the label, one opened through the relay, and one still eligible), the backlog action lists and closes only the eligible PR. The other three remain open. The closed PR carries one park notice and one close notice, and the audit entry names the operator who ran it.
- [ ] **Backlog is offered only in `park` and `close`**
  The backlog action is available on a repository whose effective action is `park` or `close`, and is not offered on one whose effective action is `report` or `off`.
- [ ] **Backlog re-checks before each close**
  If a listed PR's author becomes approved, or the PR is released or closed, after the operator confirms but before the PR's batch runs, that PR is not closed by the backlog.
- [ ] **Backlog confirmation is refused on a changed list**
  When the list of eligible PRs changes between the dashboard showing it and the operator confirming, the confirmation is refused, nothing is closed, and the operator is shown the new list.
- [ ] **Backlog batches**
  A backlog of 25 eligible PRs is never closed more than 10 at a time, all 25 are eventually closed, and a new unapproved PR opened during the run is closed within the normal time limit.

### Dashboard, admin MCP and audit

- [ ] **Activity counts are shown**
  After the policy closes two PRs, re-closes one, parks one, reports one as "would close" and a maintainer reopens one closed PR in a repository, that repository's dashboard view shows closed 2, re-closed 1, parked 1, would close 1, reopened by a maintainer 1 (50% of closes) and the time of the last close in each of the 24-hour, 7-day and 30-day windows. The admin MCP returns the same numbers.
- [ ] **Skips are counted once per PR**
  A PR whose approval check fails three times in a row before succeeding adds one, not three, to the repository's skipped count for each window.
- [ ] **Cannot-act warning: refused writes**
  When GitHub refuses three consecutive closes or notices in a `close` repository, the dashboard shows a warning on that repository naming refused writes as the cause. The warning clears at the next successful close.
- [ ] **Cannot-act warning: failed checks**
  When three consecutive approval or relay checks in a `close` repository cannot be completed, the dashboard shows a warning naming failed checks as the cause. The warning clears at the next completed check.
- [ ] **Cannot-act warning: missing events**
  On a hive that receives GitHub event delivery, when PRs whose opening was never delivered as an event are closed twice in a row in a `close` repository, the dashboard shows a warning naming missing event delivery as the cause. The warning clears once a PR arrives through event delivery and is handled.
- [ ] **No-webhook hive gets a note, not a warning**
  On a hive that receives no GitHub event delivery, a `close` repository shows an informational note that PRs are handled by the backstop alone, and no missing-events warning.
- [ ] **Dashboard covers every setting**
  Every setting of this feature (action, tier set, account list and both notices, at hive and repository level) can be changed in the dashboard, and the change appears in the saved configuration. Account entries display login and account identity.
- [ ] **Settings survive a hub sync**
  On a hive managed by a hub, after an operator changes every setting of this feature and the hub's configuration sync runs, every setting has the value the operator set.
- [ ] **Admin MCP reads every setting**
  The admin MCP's settings read returns every setting of this feature at hive and repository level, including the existing clanker-requested switch, label and addendum.
- [ ] **Admin MCP writes every setting**
  Each setting can be changed through the admin MCP's preview and confirm. The confirm is refused if the settings changed since the preview.
- [ ] **Widening is flagged**
  Each of these admin MCP previews says that more PRs will be let through: moving a repository from `close` to `park`, from `park` to `report`, or from `park` to `off`; turning the hive-wide switch off; adding a tier; adding an account; adding a trusted association; and removing a repository's `close` override while the hive-wide action is `park`. A preview that only tightens says nothing of the kind.
- [ ] **Backlog through the admin MCP**
  An admin MCP backlog preview lists the PRs it would close. Its confirm closes exactly those, and is refused if a PR was added to or removed from the list since the preview.
- [ ] **Audit entries**
  After a close, a re-close, a park, a maintainer release, a "would close", a safety-limit deferral, a backlog run, and a change to each setting, the audit log has one entry for each. Each entry carries the repository, the PR or the setting changed, the author's login and account identity where there is an author, the recorded reasons or the before and after values, and the actor.

### Documentation

- [ ] **Docs describe the feature**
  The contributor relay, trust tier, dashboard and admin MCP documentation each describe the three actions, the per-repository override, the approval sources and their defaults, the exemptions, the editable notices, the backlog action, the safety limit and the report-first rollout path.

<!--
  TECHNICAL APPROACH
  Non-binding direction for the planner. One bullet per steer.
-->
## Technical Approach

- **Proposed hive-wide configuration keys (names may be refined by the plan), under the existing reporter-trust block:** `clanker_requested_action` (`park` default, `close`, `report`; read while the existing `clanker_requested` switch is on); `clanker_requested_approved_tiers` (default `[trusted, merger, advisor]`); `clanker_requested_approved_users` (list of `{id, login}`, default empty, matched on `id`, `login` shown and refreshed); `clanker_requested_close_message` and `clanker_requested_park_message` (default empty, meaning the built-in wording, with placeholders for the linked issue and the relay setup link; the existing `clanker_requested_addendum` is appended after them).
- **Proposed per-repository keys, under `project.repo_policies[]`:** `clanker_requested_action` (`off`, `park`, `close`, `report`; omitted inherits), `clanker_requested_approved_tiers` (replaces), `clanker_requested_approved_users` (adds), `clanker_requested_close_message` and `clanker_requested_park_message` (override).
- **One "approved for this repository" check, kept apart from reporter trust:** build it from the existing trusted-reporter check plus the tier and account sources, used by park, close and report alike, and leave the trusted-reporter check itself unchanged.
- **Reuse the durable contributor check:** for tier approval, follow v6's existing registry-backed contributor check (tier, plus verified login, excluding revoked) rather than the live relay claim.
- **Durable relay provenance:** treat a PR as relay work when a live claim covered it or a contributor task recorded it, instead of relying only on the live claim, which expires with the relay task lease.
- **Event-driven with a backstop, like the v6 PR gate:** act on the pull-request webhook (`opened`, `reopened`, `closed`, `unlabeled`) and keep a periodic backstop pass, run often enough to meet the 15-minute bound when webhooks are missing.
- **Limits:** event-driven closes are not held to the existing per-poll cap of 10; a per-repository rolling count enforces the 60-per-hour safety limit. The backstop and the backlog keep the existing per-poll cap, with new PRs ahead of backlog items.
- **Hold review until decided:** have the review, approval and merge lanes treat an undecided PR from an unapproved author in a `close` repository as held, the same way they already honour the policy's label.
- **Record when each repository last entered `close` and when it last entered `report`** as hive state, not configuration, and reset the time on each re-entry. Compare PRs against those times.
- **The hive-owned marker stays outside the editable text:** the hive always adds it, one marker per notice kind, so editing a notice cannot break the "comment once" guard.
- **Report mode mirrors the PR gate's shadow mode:** "would close" entries go to the audit log, and the dashboard's 14-day view is derived from those entries rather than from a new store.
- **Admin MCP:** extend the existing issue-filter write operation for the hive-wide settings and the existing repositories write operation for the per-repository ones, and add one backlog-close operation whose preview lists the PRs.
- **Hub-managed hives:** the hub's stored copy of the configuration should carry the new fields, so its sync writes them back rather than dropping them.
- **Risk: author reopen.** GitHub may still let an author reopen in some setups. The silent re-close covers that.
- **Risk: ID lookups.** Resolving a login to an account ID costs a GitHub API call when an entry is added, and a lookup when the login is refreshed.
- **Risk: no webhooks.** Hives without webhook delivery rely on the backstop alone, so closes are slower there.
- **Risk: trusted-login renames.** `trusted_logins` stays keyed on login, so the existing rename-squat risk remains.

<!--
  SUCCESS METRICS
  How success is measured after delivery. One bullet per metric.
-->
## Success Metrics

- **No manual closes left for maintainers:** in repositories set to `close`, no PR from an unapproved, non-exempt author needs a person to close it. Measured as zero such PRs closed by a human over the first 30 days after enabling, not counting PRs the policy deliberately leaves open: PRs parked because they were open before the switch, PRs a maintainer released, and PRs skipped because a check could not be completed.
- **No wrongful closes:** zero PRs that came through the relay, or from an approved or exempt author, are closed by the policy, as shown by the audit log.
- **Few maintainer overrides:** maintainers reopen fewer than 5% of the PRs the policy closes in the first 30 days. A higher rate means the approved lists or tier defaults are too narrow.
- **Fast:** with webhooks delivered and below the hourly safety limit, the median time from a PR being opened to the policy closing it is under one minute, and 95% are closed within five minutes.
- **No review cost:** zero review, approval or merge-queue runs are spent on PRs the policy closed.
- **No loops:** no PR ever carries more than one notice of the same kind (park or close) from this policy, as shown by the audit log and the PRs' comments.
- **Report predicts close:** for a repository moved from `report` to `close`, the number of PRs closed in the first 14 days is within the same order of magnitude as the "would close" count in the 14 days before. A large gap means report mode is not a trustworthy preview.

<!--
  NON-GOALS
  What this spec does NOT cover. One bullet per exclusion.
-->
## Non-Goals

- Issues are out of scope: this work does not close, rate-limit or de-duplicate issues from outside authors. A per-author issue rate limit or duplicate check is left to a separate follow-up RFC.
- Moving the existing trusted-login list to account IDs, which would remove its rename risk, is left to a follow-up.
- Redesigning how contributors reach a tier (auto-promotion thresholds, operator grants, verification) is out of scope.
