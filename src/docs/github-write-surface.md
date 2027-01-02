# GitHub write surface

Agents ask the hive to write to GitHub by dropping a JSON request file into a
relay queue. The hive checks the request, performs the write with the App
installation token, audits it, and leaves a `.result.json` next to the request.
These relays are the fixed, allowlisted and audited write surface proposed in
[#9587](https://github.com/hivecommons/hive/issues/9587). This page lists them,
along with the other places the hive writes to GitHub by itself.

This page covers:

- the inventory below;
- typed `repo` and `target` fields on the audit entries for these writes,
  passed explicitly by every write site;
- audit entries for the hive's own writes, not only the agent relays;
- a per-lane allowlist enforced by the relays, editable from the dashboard;
- a per-lane opt-in (`write_surface.enforce`) that makes the relays the only
  write path for a lane by refusing its direct writes at the GitHub proxy and,
  for the same lanes, in the agent sandbox's `gh` wrapper;
- redaction of credential material in audited arguments and results;
- per-lane mention sanitizing of relay-posted bodies
  (`write_surface.neutralize_mentions`).

By default agents still have their direct write paths (`gh`, the API through
the proxy, `git push`). An operator removes them lane by lane; see
[Enforcing the write surface](#enforcing-the-write-surface).

Whichever path a write takes, its text gets the same outbound dash rule:
relay bodies are filtered by the relay, and direct agent writes through the
GitHub proxy have their JSON text fields filtered before they are forwarded.
See [Outbound text: no em-dashes](outbound-prose.md).

## Relay operations

Each relay authorizes a request in this order. It stops at the first refusal.

1. File-UID forge check and ACMM mode gate (the authorizer). On the issue
   relay the authorizer then applies [Drain mode](agent-configuration.md#drain-mode-producer-hold):
   while it is engaged, a new issue (`create_issue`) from an agent whose queue
   effect is `produces` and that is not on `governor.drain_exempt_roles` is
   refused `producer_drain`, with a reason naming when Drain mode ends.
2. Per-repository ACMM level (issue relay, `create_issue` and `edit_pr`;
   hivecommons/hive#28677). A repository lowered below the hive's level by
   `project.repo_policies[].acmm_level` is written at its own level: the relay
   refuses a new issue, or a pull-request edit, when the agent's default mode
   at that level could not create it. Repositories without a lower override,
   and the other issue-relay kinds, are not gated here.
3. Lane write allowlist (`write_surface.allowlist`, below).
4. Repo pause, then repo scope.
5. The relay's own content gates.
6. The GitHub call.

| Operation (`op`) | Entry point | Agent script | Audit action on success | Audited? | Typed `repo` / `target`? |
| --- | --- | --- | --- | :---: | :---: |
| `open_pr` | `pr_request_watcher.go` (`/var/run/hive-metrics/pr-requests`) | `hive-open-pr` | `agent_pr_created` | yes | yes / PR number |
| `create_issue` | `issue_request_watcher.go` kind `issue` (`.../issue-requests`) | `hive-open-issue` | `agent_issue_created` (or `agent_issue_rejected_duplicate` / `agent_issue_prior_art_refused`); a finding folded into an open twin as a comment also records `agent_issue_folded` (target the twin, `folded_title`, `reason`); a new work item filed with the `issues.write_for_floor_tier` missing-parts note also records `agent_issue_floor_tier_incomplete`. With `--claim` the create is followed by a `claim` of the new issue, gated separately on `claim` (lane allowlist, `refuseWrite`), audited as `agent_issue_claimed`, and removing `help wanted`; the create stands when the claim is refused and the result reports `claim_error`. While Drain mode is engaged a new issue from a producing, non-exempt agent is refused `producer_drain` before any write; comments, claims, closes and labels are not gated by Drain mode. A repository held below the hive's ACMM level (`project.repo_policies[].acmm_level`) is filed at its own level: the per-repository gate in the order above refuses an issue the agent's default mode at that level could not create (hivecommons/hive#28677) | yes | yes / issue number |
| `comment` | `issue_request_watcher.go` kind `comment` | `hive-open-issue comment` | `agent_comment_created`; a comment that defers an open PR is also audited as `agent_pr_deferred` with the PR head, successors and reason (no extra write) | yes | yes / issue or PR number |
| `claim` | `issue_request_watcher.go` kind `claim` | `hive-open-issue claim` | `agent_issue_claimed` (adds `hive/claimed-by-<agent>` + `hive/in-progress` and one timestamped `hive:claim` marker comment; the pr-request watcher and enumeration sweep remove `hive/in-progress`) | yes | yes / issue number |
| `close_issue` | `issue_request_watcher.go` kind `close` | `hive-open-issue close` | `agent_issue_closed` (`pr_closed` when the number is a PR); an issue close also strips stale `has-open-pr`, `hive/partially-addressed`, `hive/verified-open`, `hive/verify-close`, `stage/stalled` and other `stage/*` labels, keeping provenance labels (`agent/*`, `kind/*`), so a verified-complete close never leaves contradictory state (hivecommons/crux#175) | yes | yes / issue or PR number |
| `label` | `issue_request_watcher.go` kind `label` (`.../issue-requests`) | `hive-open-issue label` (also reached by `gh issue edit --add-label`/`--remove-label` and `gh pr edit --add-label`/`--remove-label`, which the `gh` wrapper translates into this relay) | `agent_label_applied` | yes | yes / issue or PR number |
| `request_review` | `issue_request_watcher.go` kind `request_review` (`.../issue-requests`) | `hive-open-issue request-review` (also reached by `gh pr edit --add-reviewer`, which the `gh` wrapper translates into this relay) | `agent_review_requested` | yes | yes / PR number |
| `edit_pr` | `issue_request_watcher.go` kind `edit_pr` (`.../issue-requests`), gated in `issue_request_edit_pr.go` | `hive-open-issue edit-pr` (also reached by `gh pr edit --title`/`--body`/`--body-file` from a lane under `write_surface.enforce`, which the `gh` wrapper translates into this relay) | `agent_pr_edited` (the detail names the fields edited and the written body's digest); a repository held below the hive's ACMM level is edited at its own level (the per-repository gate in the order above, hivecommons/hive#28677) | yes | yes / PR number |
| `review` | `review_request_watcher.go` events `approve`, `request_changes`, `comment`, `record_verdict`, and thread replies (`.../review-requests`, plus sandbox review spools via `review_request_sandbox_spool.go`, #14986) | `hive-review` | `agent_pr_reviewed`; `pr_review_dismissed` when the relay clears the hive's own change request (`review_event: request_changes`, below) | yes | yes / PR number |
| `resolve_thread` | `review_request_watcher.go` event `resolve_thread` | `hive-review` | `agent_pr_reviewed` (`state=thread_resolved`) | yes | yes / PR number |
| `recommendation` | `review_request_watcher.go` event `recommendation` (`.../review-requests`, the in-pod adjudicator's record, `review_request_recommendation.go`) | `hive-review` | `agent_recommendation_recorded` (detail carries `recommendation=`, the value stored) — a recommendation writes nothing to the forge (no label, no comment, no push), so the lane write allowlist and repo pause do not apply; the record goes to the dashboard's adjudication store and shows on the item's row, and the audit entry is the trail for that record, the same discipline `record_verdict`'s `agent_pr_reviewed` entry follows ([adjudicator-recommendations.md](adjudicator-recommendations.md), hivecommons/hive#28818) | yes | yes / issue or PR number |
| `merge_pr` | `merge_request_watcher.go` (`.../merge-requests`) | `hive-merge` | `pr_merged` (`path=relay`, via `MergePR`) | yes | yes / PR number |
| `push_branch` | `push_branch_request_watcher.go` (`.../push-requests`) | `hive-push-branch` | `agent_branch_pushed` (branch and commit in the detail) | yes | yes / none (a branch push has no number) |

Side effects performed on the same path are covered by the parent operation's
allowlist entry. For example, `open_pr` can also apply the `hold` label, post
the level-hold notice, and re-author the branch as a signed commit. The one
exception is `hive-open-issue --claim`: the claim it performs after the create
is a distinct `claim` write, not a side effect of `create_issue`, so a lane
allowlisted for `create_issue` alone gets the issue created and `claim_error`
set (hivecommons/hive#17299).

### `review` is COMMENT-only on contributor pull requests

The hive reviews every pull request it is pointed at, but it only adjudicates
its own. When the PR's author is not one of this hive's accounts
(`project.ai_author` or the App bot login), the `review` relay rewrites an
`approve` or `request_changes` request into a `COMMENT` before it reaches
GitHub, and says so in the request's `.result.json` `note`
(`review_contributor_guard.go`, hivecommons/hive#9590). An `APPROVE` or
`REQUEST_CHANGES` is a repository verdict — it satisfies branch-protection
approval counts and gates merge queues — and belongs to the humans who own the
repository. A PR whose author cannot be read is treated as a contributor's: the
relay never resolves "we could not tell" into approving someone else's work.
The only setting that relaxes this is the per-repo opt-in below, and it never
lifts the guard for `APPROVE`. Every PR is reviewed regardless of
author ([#12974](https://github.com/hivecommons/hive/issues/12974)); being
reviewed never widens what may be approved.

### `review_event: request_changes` posts blocking verdicts as change requests

By default every review the swarm posts is a `COMMENT`, whatever the verdict,
so the PR header and the merge box show nothing and branch protection cannot
act on it. A repo that sets `project.repo_policies[].review_event:
request_changes` (default `comment`) opts in to blocking reviews
(`review_request_changes.go`, [#20137](https://github.com/hivecommons/hive/issues/20137)):

- The relay picks the event from the validated `--verdict-file` report, not
  from the agent's flag; the reviewer still calls `hive-review --comment`.
  The report must pass the same checks a recorded verdict does: it names the
  reviewed PR, and binds to a dispatch row or comes from a reviewer-role
  agent, never the author judging their own work. A report from any other
  agent stays a `COMMENT`.
  When the report's verdict is `changes_requested` or `reject`, no report
  asks for a maintainer decision, and its `head_sha` is the PR's current
  head, the review is submitted as `REQUEST_CHANGES` with `commit_id` set to
  that head. Every other verdict (`approve`, `requires_human`, a decision
  request, a verdict on a stale head) stays a `COMMENT`.
- On that repo the contributor guard above is lifted for that verdict-backed
  `REQUEST_CHANGES` only. An `approve` is still a `COMMENT` on a PR by a
  person, and the hive never posts `APPROVE` because of this setting.
- With the reviewer App identity installed (`identities.reviewer`,
  [#20562](https://github.com/hivecommons/hive/issues/20562)) the relay
  posts the change request as the reviewer App, which GitHub also accepts on
  the author App's own pull request. Without it, GitHub refuses a change
  request on the App's own pull request (422) and the existing fallback
  posts the same text as a `COMMENT`.
- The relay clears its own block. A push does not dismiss a change request
  (`dismiss_stale_reviews_on_push` covers approvals only), so the relay calls
  `PUT /repos/{o}/{r}/pulls/{n}/reviews/{id}/dismissals` on the hive's own
  standing `CHANGES_REQUESTED` reviews on an older head (the reviewer App's
  and the author App's, each dismissed through the identity that posted it) when a verdict on the
  current head is neither `changes_requested` nor `reject`. A change request
  on the current head is not dismissed by a re-review of that same head.
  Each change request carries a hidden
  `<!-- hive:request-changes perspectives=... -->` line naming the
  perspectives that blocked, and the relay dismisses it only when the
  clearing verdict covers every one of them: one perspective's `approve`
  never clears another perspective's change request. GitHub counts only an
  identity's latest review, so the relay dismisses one identity's change
  requests together, once every one of them is clearable. A change request
  with no such line is left for a trusted person to clear. On an opted-in
  repo this path, not the reviewer App's whole-verdict clear, dismisses the
  reviewer App's change requests. The marker rides
  every change request, including the resubmission without inline threads
  when GitHub refuses an inline anchor.
- At the start of every automerge sweep pass, on every opted-in repo and
  whether or not `auto_merge` is on for it, the hive dismisses its own
  change request (reviewer App or author App) when a trusted merger submits
  `APPROVED` on the current head after it
  (`automerge_request_changes_clear.go`). A trusted merger is a login with
  the `merger` or `owner` role in `dashboard.authorized_users`. When no
  automerge lane runs at all (ACMM self-merge, the trusted-author lane and
  the contributor lane all off) the hive runs this clear on its own loop at
  the sweep's cadence. A PR whose `updated_at` has not moved since its last
  read is skipped for up to 30 minutes, so a pass does not re-read every
  open PR's reviews; a dismissal GitHub refuses is retried on the same
  schedule. Without this, Hive's own lanes and required-review
  branch protection, which both count the hive's standing change request,
  would hold the PR forever.
- Every dismissal is recorded in the audit log as `pr_review_dismissed`
  (detail `review_id`, `head`, and `approver` for a trusted approval).
- The setting has no effect on merging unless a ruleset or classic branch
  protection rule requires pull request reviews. Where a protected branch
  restricts who may dismiss reviews, add the App (and the reviewer App,
  when installed) to that list.

A repo that does not set `review_event` keeps today's behaviour exactly.

### `label` refuses hive-controlled labels

The `label` operation adds and removes plain, descriptive labels
(`bug`, `area/proxy`, …) on an existing issue or PR. It refuses, in both
directions and before any GitHub call, the labels the hive itself reads back
as fact (`issue_request_label.go`):

- the merge-queue label under its configured name (`lgtm` by default) — it
  queues a merge;
- the hold labels (`hold`, `on-hold`, `hold/review`) — they block one;
- everything in the `hive/` namespace, including `hive/claimed-by-<agent>`
  (use `claim`), `hive/in-progress`, `🐝 covered by PR`, `hive/likely-done`
  and `hive/verified-open`;
- the labels that record a person's decision or an escalation:
  `approved-direction`, `design-approved`, `needs-human`, `blocked`, the
  retired `needs-decision` / `needs-direction`, and `stage/*` (an agent may
  only *add* the park-for-a-ruling signals: `stage/045-needs-decision` on an
  issue, `stage/085-needs-decision` on a PR).

An agent parks an issue for the owner with the `--needs-decision` flag
instead: on a create, or on `comment` for an existing issue whose remaining
step only the owner can take, the relay applies the configured needs-decision
label itself ([#12329](https://github.com/hivecommons/hive/issues/12329)).
On `comment` the park is gated by the `label` op as well as `comment` — a
lane allowed to comment but not to label is refused before any write — and
it refuses a pull-request target, so the hard-suppress label only ever lands
on an issue ([#12334](https://github.com/hivecommons/hive/pull/12334)).

One reserved label refuses the whole request — nothing in it is applied — so a
batch can never partially land. When the only refused part is removing
`hive/likely-done` or `hive/covered-by-pr` alongside an add of
`hive/verified-open`, the refusal tells the agent to resend the add on its own,
because the hive removes those labels itself. The same holds for
`hive/already-done`: when the add of `hive/verified-open` lands, the relay
removes `hive/already-done` and `hive/likely-done` from the issue. `hive/verified-open`, the one
`hive/` label an agent may add, is created on the repository first when it does
not exist. The refusal is a policy denial like any other:
`.denied`, a result file naming the labels, and an audit entry. A lane
allowlist can narrow `label` further but can never widen it to these.

### `edit_pr` edits the hive's own pull requests only

The `edit_pr` operation replaces the title and/or body of an existing pull
request (`hive-open-issue edit-pr --repo <owner/repo> <number> [--title <t>]
[--body <b> | --body-file <f>]`, hivecommons/hive#19399). It exists so a PR's
description can stay true after review changes it, whichever lane answers
the review: the lane that pushes the follow-up is often not the lane that
opened the PR, and a lane under `write_surface.enforce` has no direct
`PATCH /pulls/{n}`. A field left out is left as it is on GitHub; the body
replaces the whole description. Its own gates, before any write:

- the PR's author must be **one of this hive's accounts** (the App bot login,
  any additional configured bot login, the hive's own `GET /user` login, or
  `project.ai_author`). A person's PR, another bot's PR, and a PR whose
  author cannot be read are refused: the hive never edits a human-authored PR
  body. A hive with neither identity configured refuses every edit, because
  it cannot tell its own PRs from anyone else's;
- a **merged** PR is refused: its description is the record of what landed;
- the ACMM tier is that of the direct `PATCH /pulls/{n}`, `ISSUES_AND_PRS`.
  An `ISSUES_ONLY` lane is refused by the authorizer, as its direct edit is at
  the proxy. A repository held below the hive's level
  (`project.repo_policies[].acmm_level`) is edited at its own level too: the
  per-repository gate in the order above refuses the edit when the agent's
  default mode at that level could not open a pull request
  (hivecommons/hive#28677).

The body gets the outbound prose filter, the lane's mention sanitizing and,
when the agent dropped it, the attribution trailer, like every relay body.
A body rewrite never drops a `<!-- hive:carried-fence … -->` marker: that
marker is what keeps an adopted contributor PR out of unattended merge, so
the relay re-appends every marker the current body carries and the new body
lacks. Only the hive's adoption path writes these markers, so a new body that
carries one the current body does not (a decoy such as `reason=none`, or any
unterminated `<!-- hive:carried-fence` text) is refused. The merge lanes read
every marker in a body, not only the first, so an unrecognized marker ahead of
the real one never lifts the fence. The `agent_pr_edited` audit entry names the fields edited and, for a
body edit, `body_sha256` (a short digest of the body written, not its text).
A refusal is a policy denial (`.denied`, a result file with the reason).

### `push_branch` publishes topic branches only

The `push_branch` operation pushes a branch from the agent's own checkout to
GitHub with the App token (`hive-push-branch --repo <owner/repo> [--branch
<name>] [--dir <path>] [--force-with-lease]`). It is the audited stand-in for
a direct `git push`, gated by the same CanPush ACMM check, and it is what
keeps pushes working for a lane whose direct sandbox writes are refused. Three
gates are its own:

- the checkout it pushes from must be **owned by the requesting agent's UID**
  (when per-agent UIDs are in play) — an agent can only publish its own
  working tree, never a peer's or the hive's;
- the repository's **default branch is refused**, whatever the allowlist
  says: agents propose changes through `open_pr` and land them through
  `merge_pr`; a push straight to the default branch would bypass review and
  the merge relay's CI gate in one move;
- a **merge train's own branch** (`hive-train-pr/…`) is refused: only the
  merge engine writes it, and any commit pushed there closes the train, so
  the fix belongs on the branch of the pull request that caused the failure
  (hivecommons/hive#28351). The egress proxy refuses the same branch with
  the same words, and so does creating the name: neither REST
  `POST /git/refs` nor GraphQL `createRef` mints a `hive-train-pr/` ref, in
  any spelling — the exemptions strip one `refs/heads/`, so a branch
  literally named `refs/heads/hive-train-pr/…` is refused like the bare
  name — and the
  branch-creation endpoints of Gitea, Forgejo and GitLab refuse it too — as
  does GitLab's commits endpoint, which mints the named branch, and the
  forge spelling of `POST /git/refs`, which the GitHub-only write guard
  never sees on a non-GitHub host — and both a GraphQL `createPullRequest`
  and the PR relay refuse a head that names one, so no lane can borrow the
  train's exemptions.

A rework push uses `--force-with-lease`; there is deliberately no plain
`--force`. Git reports `(stale info)` when the checkout's view of the remote
branch is out of date, because the agent has not fetched since the branch moved, and
the lease refuses before the push reaches GitHub. The relay treats that as
recoverable rather than final ([#21225](https://github.com/hivecommons/hive/issues/21225)): it
fetches the remote branch into a hive-owned scratch repo (the fetch never
writes into the agent's object store), then

- retries with a lease naming the fetched head when that head is the local
  commit, an ancestor of it, or a commit every one of whose authors is this
  same lane, the lane's own newer work, which a rework may replace;
- refuses with a named `lease rejected: remote branch <b> moved to <sha>,
  authored by <author> … fetch and rebase` result when the remote holds a
  commit the lane did not author, or when its commits cannot be read. It never
  retries blind and never falls back to a plain force.

A recovered retry is logged at INFO and is not a fleet report. A refusal, or a
refresh that keeps failing to its retry budget, is logged under the
`push_branch_lease_rejected` fleet-report class instead of
`unclassified_error_repeated`.

## Hive-internal writes (not agent requests)

The hive also writes to GitHub on its own schedule, with no agent request
behind the write. These writes are not subject to the lane allowlist, but
every one that lands on an item hive did not open passes the write-back
containment gate (`pkg/writeback`: repo pause first, then per-kind ACMM
floor + review opt-in label + backfill guard + per-repo mode; see
[operator-reference.md](operator-reference.md#what-hive-writes-to-github-and-when)).
An operator [repo pause](repo-pause.md) refuses every kind on that repo,
own items included, and also stops the advisory digest comment, which is
written outside the gate.
A ratchet test (`pkg/writeback/ratchet_test.go`) fails on any new direct
GitHub write call outside that package. Every
one of them is audited with typed `repo` and `target` fields and redacted
detail, the same as the relay writes. The entries for the rows below the
sweeps are recorded under the `governor` agent, and only when the write
landed: a skipped, unchanged or failed write produced nothing on GitHub and
writes no entry.

| Write | Entry point | Audited? | Typed `repo` / `target`? |
| --- | --- | :---: | :---: |
| Pinned advisory issue, advisory comments | `advisory.go` | yes (`hive_issue_created`, `advisory_commented`) | yes |
| Auto-merge self-approval | `client.go` (`QueuePRAutoMerge`) | yes (`agent_pr_reviewed`, agent `governor`) | yes |
| Auto-merge sweep merges | `pkg/github/automerge/automerge_sweep.go` | yes (`pr_merged`, `automerge-sweep-merged`) | yes |
| Checked maintainer change request ([#27694](https://github.com/hivecommons/hive/issues/27694)) | `PUT /repos/{owner}/{repo}/pulls/{number}/reviews/{review_id}/dismissals` in `requested_changes.go` after a complete review of a trusted author's newer head. Requires `decisions.one_rule.mode: enforce`, `decisions.one_rule.dismiss_stale_change_request: true` and the `dismiss_stale_review` writeback gate. | yes (`pr_review_dismissed`, with `reviewer`, `review_id`, `head`, `reason`) | yes |
| Auto-merge request-changes clear (dismisses the hive's own change request, reviewer App or author App, after a trusted approval of the current head, `review_event: request_changes` repos only; runs on its own loop when no lane is on) | `pkg/github/automerge/automerge_request_changes_clear.go` | yes (`pr_review_dismissed`, with `review_id`, `head`, `approver`) | yes |
| Attribution trailer reconcile, on a verified contributor pull request opened during the run that reported it | `attribution.go` (`ReconcilePRAttribution`) | yes (`pr_attribution_reconciled`; who wrote the pull request is `pr_author_recorded`, written whether or not the description is edited) | yes |
| Task-list sweep closes | `task_list_sweep.go` | yes (`task-list-sweep-closed`) | yes |
| Supersession sweep (notice, `hive/superseded` close, own-PR update-branch + body `Closes`→`Refs` rewrite, `needs-human` + `Parked` fact on escalation) | `pr_supersession_sweep.go`, `pr_supersession_autoclose.go`, `pr_supersession_resolve.go` | yes (`supersession-sweep-*`) | yes |
| Shared-CI rerun (`rerun-failed-jobs`, or `rerun` for a `cancelled` run; `hive-shared-ci-rerun-<n>` + `hive-shared-ci-lifted-<n>` comment; plus `update-branch`, pinned to the evaluated head and gated as `base_refresh`, on a hive-authored PR behind its base when the incident closed through a merged build-file fix, falling back to the re-run when refused) | `shared_ci_rerun.go` | yes (`shared-ci-rerun`) | yes |
| Transient-CI rerun (`rerun-failed-jobs` on a hive or trusted-bot PR whose failing runs carry `hive-ci-transient`, once per head, no comment) | `transient_ci_rerun.go` | yes (`transient-ci-rerun`) | yes |
| CI re-run request (`repository_dispatch` of type `hive.ci-rerun.v1`, sent in place of a re-run above, or of any other re-run the hive makes, that GitHub refused the App; up to three times per run attempt, 10 minutes apart, `auto_merge.ci_rerun.request_workflow`; #27894) | `ci_rerun_request.go` | as the re-run it replaces | as the re-run it replaces |
| Stale-red base refresh (`update-branch` on a red PR behind its base whose failing checks are green on the base tip (a `native-queue-policy` red only because the PR wears `needs-human` is left out, [#28170](https://github.com/hivecommons/hive/issues/28170)), or on a fork PR red only on fork guards that the merge queue last removed over failed checks and whose head has no passed or active `workflow_dispatch` run, once per head and base tip, no comment; never on a dependency bot's branch, whose bot is asked to rebase instead through the request below) | `stale_red_base_refresh.go` | yes (`stale-red-base-refresh`) | yes |
| Missing-check base refresh (`update-branch` on a PR behind its base whose head never ran a required check that runs on the base tip or another open PR, once per head and base tip and once per set of missing checks, never while GitHub holds the head's runs for approval, no comment) | `missing_check_base_refresh.go` | yes (`missing-check-base-refresh`) | yes |
| Dependency-bot rebase request (ticks only Renovate's rebase/retry checkbox line in the PR description, once per head, on a bot PR the bot stopped rebasing, and from the stale-red base refresh once per head and base tip on a red bot PR the base fixed (once per head for a PR-only check, and not again when the bot's next head fails the same checks), and once per head on a bot PR whose head GitHub's merge queue rejected for being behind its base; write-back kind `bot_rebase_request`; Dependabot is never asked, because it refuses commands from apps) | `dependency_bot_rebase.go` | yes (`dependency_bot_rebase_requested`) | yes |
| Open-PR dispatch guard (`has-open-pr` label on a refused issue) and duplicate-fix sweep (one `hive:duplicate-fix` comment, later edited in place — never re-posted — when mutual-hold arbitration releases or re-points the hive's own notice; `hive/superseded` close of the losing hive PR, retried when the announcement's close failed to finish, or `needs-human` + `Parked` fact on escalation) | `open_pr_links.go`, `pr_duplicate_fix_sweep.go`, `pr_duplicate_fix_arbitration.go` | yes (`duplicate-fix-*`; arbitration rows `duplicate-fix-arbitrated`) | yes |
| Fixer-reported supersession (a lane release with outcome `superseded`): the hive verifies the report, then either the `hive/superseded` close of its own PR with the supersession comment (the already-landed closer), or one `hive:fixer-superseded-claim` owner question plus `needs-human` + `Parked` fact | `pr_fixer_superseded_claim.go`, `pr_empty_diff_hive_autoclose.go` | yes (`fixer-superseded-*`) | yes |
| Duplicate-PR sweep suggestions | `duplicate_sweep.go` | yes (`duplicate-sweep-suggested`) | yes (target = surviving PR) |
| Shared-CI tracking issues (one `[shared-ci] <check> failing across <owner/repo>` issue per check failing across a repo, except that a check failing on the same PRs as an open incident of that repo is folded into it and files nothing; body edits of its own issue only; the Flow panel's Start a fix button ([#28743](https://github.com/hivecommons/hive/issues/28743)) files or reuses one cluster's tracker on the owner's click through `EnsureSharedCIIssue`, which keeps every gate the sweep keeps but its settling and minimum of pull requests) | `shared_ci_issues.go` (sweep); `shared_ci_issues_start_fix.go` (the click path) | sweep: yes (`shared-ci-issue-filed`, `shared-ci-issue-updated`); click path: no `shared-ci-issue-*` event — the click itself is audited only as `flow_base_red_start_fix` under the clicking owner, with the repo, checks, agent and whether it was kicked, and no issue number | sweep: yes / issue number; click path: no |
| Hold-label migration (one-time) | `hive_hold_migration.go` | yes (`hold_migration_label_added`, one per item labeled; the migration report file is still written) | yes |
| Origin-label migration (one-time; maps `from-review` / `origin/review` / `origin/reviewer` to `agent/reviewer`, deletes retired reviewer-origin label definitions after open items are swapped, removes redundant `origin/<lane>` and bare `<lane>` labels from agent-filed issues, and backfills `origin/selfreport` on open `hive/selfreport` issues when no provenance label is present) | `origin_labels.go` | yes (`origin_label_migrated`, one per item swapped or backfilled, with `from`, `to`; report file `/data/origin-label-migration-v4.json`) | yes |
| `hive/<hive-id>` label retire sweep (every boot until clean, #12539) | `hive_id_label_retire.go` | yes (`hive_id_label_retired`, one per open item stripped, with `label`, `origin_source`; report file `/data/hive-id-label-retire-<hive-id>.json`) | yes |
| Signed-commit reconcile: branch rewrite | `pr_signed_reconcile.go` | yes (`signed_commit_reauthored`, with `branch`, `base`, `commit`, `replaced_commits`) | yes / PR number |
| Signed-commit reconcile: "cannot sign" comment | `pr_signed_reconcile.go` | yes (`signed_commit_skip_noted`, with `reason`) | yes / PR number |
| Review backlog issues | `review_backlog.go` | yes (`review_backlog_issue_filed`, one per GitHub issue, with `pr`, `perspective`, `reused`, `destination`) | yes / backlog issue number |
| Review backlog summary comment | `review_backlog.go` | yes (`review_backlog_summary_posted`) | yes / PR number |
| Review backlog routing batch | `review_backlog.go` | yes (`review_backlog_batch_routed`, one per filing pass, with `destination`, `filed`, `updated`, `capped`) | yes / PR number |
| Review backlog self-check close | `review_backlog_selfcheck.go` | yes (`review_backlog_issue_closed`, with `pr`, `why`) | yes / backlog issue number |
| Human-decision and review-priority labels | `human_decision_label.go` | yes (`hive_label_applied`, with `label`) | yes / PR number |
| Recommendations issue | `recommendations.go` | yes (`recommendations_posted`, `outcome=created` or `updated`) | yes / issue number |
| Fleet report issue | `fleet_report.go` | yes (`fleet_report_posted`, `outcome=created` or `commented`) | yes / issue number |
| Fleet report recovery | `fleet_report.go` | yes (`fleet_report_recovered`, with `closed`) | yes / issue number |
| Legacy standalone `Fleet report:` close (hourly sweep in the hive watching the report repo, #13470) | `fleet_report_legacy_sweep.go` | yes (`fleet_report_recovered`, `reason=legacy_standalone`) | yes / issue number |
| Reporter-trust wait notice/comment and owned label cleanup | `client.go` / `reporter_trust_wait.go` (`fetchIssues` reporter-trust reject/admit paths) | yes (`reporter_trust_wait_noticed`, `reporter_trust_wait_cleared`; label adds also record `hive_label_applied` with `reason=reporter_trust_wait`) | yes / issue number |
| Derived reference repos read-only notice (one `hive:reference-repos-read-only` comment per request issue and repo set, #18158) | `reference_repo_request.go` (`CommentDerivedReadOnly`) | yes (`reference_repos_read_only_noticed`, with `repos`) | yes / issue number |
| Clanker-requested park, close and re-close (label, one notice per kind, gated close; #23935) | `clanker_executor.go` (`parkClankerPR`, `closeClankerPR`), decided in `clanker_decision.go` | yes (`clanker_requested_parked`, `clanker_requested_closed`, `clanker_requested_reclosed`; park label adds also record `hive_label_applied` with `reason=clanker_requested`; report-only and deferrals record `clanker_requested_would_close`, `clanker_requested_safety_deferred`; an approval check that could not complete records `clanker_requested_skipped` (at most once an hour per PR); label cleanup on release records `clanker_requested_released` with `via=label_removed|reopen|approved_reopen`; an operator-run backlog close records `clanker_requested_backlog_run` naming the operator) | yes / PR number |
| Stale gate-proposal note (one `hive:gate-proposal-stale` comment, edited in place, on a "Gate proposal" issue parked past `decisions.gate_proposal.stale_after` with no `Risk: owner-only` rationale and no implementing pull request; default off; #24267) | `issue_gate_proposal_stale.go` | yes (`gate_proposal_stale_noted`, with `outcome`, `parked_since`) | yes / issue number |
| Filed-for-help close release (marker strip from the body of a closed issue plus one `hive:filed-for-help-released-on-close` comment; default off; #24307) | `issue_filed_for_help_close_release.go` | yes (`filed_for_help_close_released`, with `filer`) | yes / issue number |
| Transient-CI /retest comment (one `/retest` on a transient-triaged head whose every red is external CI, `decisions.infra_retest.enabled`; #24307) | `transient_ci_retest_comment.go` | yes (`transient-ci-rerun`, with `retest=posted`) | yes / PR number |

The open-time signed rewrite in `pr_request_signed.go` is part of `open_pr`
and is covered by that operation's `agent_pr_created` entry. Creating a
missing label on a repository (the hold label, any non-lane `origin/*` label,
or an `agent/<lane>` provenance label) is a side effect of the labeled write
and is not audited on its own.

Every issue the hive creates carries exactly one provenance source. Agent
filings use `agent/<lane>` as the single routing/ownership/provenance lane
label. Non-lane filers use `origin/selfreport`, `origin/governor`,
`origin/dashboard`, `origin/forge`, or `origin/convergence`. `Client.CreateIssue`
requires an `Origin` on its request and normalises labels through
`config.WithIssueOriginLabel`; the GitHub proxy does the same for an agent's own
`POST /repos/{o}/{r}/issues` body, stripping redundant `origin/<lane>` and bare
`<lane>` aliases. Raw filers that bypass both (hub selfreport relay,
upstream-watch, convergence channel) add their non-lane origin label themselves.
Provenance is never a gate: if a non-lane origin label cannot be ensured on the
repo the issue is still filed without it (logged as a warning), whereas a
retryable failure on a routing label keeps the request queued as before. See [labels-and-control-signals.md](labels-and-control-signals/reference.md#origin-sources).

## Lane allowlist

`write_surface.allowlist` maps an agent (lane) name to the operations it may
ask the relays to perform:

```yaml
write_surface:
  allowlist:
    scanner: [create_issue, comment, claim, label]
    reviewer: [review, resolve_thread, comment]
    outreach: [open_pr, comment]
```

- **Unconfigured means unchanged.** With no `write_surface` block, or no entry
  for an agent, every operation that agent can perform today stays allowed.
  Listing one lane does not affect the others.
- **An entry narrows.** A listed agent may perform only the listed operations.
  An empty list (`muted: []`) allows nothing. `"*"` allows everything, so a lane
  can be listed without being narrowed.
- **Replicas** (`scanner-2`) with no entry of their own use their base agent's
  entry.
- Names are matched without regard to case or surrounding spaces. An unknown
  name is logged as a warning at boot (`write surface allowlist`). A misspelt
  name never grants anything.
- The allowlist is keyed on the agent name only after the authorizer has proved
  that name from the request file's owner UID. An agent cannot borrow another
  lane's allowlist by claiming its name.
- The allowlist cannot widen anything. The ACMM mode gate, repo pause and repo
  scope still apply to a listed operation.

### Editing it from the dashboard

The allowlist can be edited at runtime in **Settings > Security > Write
Surface**. The editor is plain text, one lane per line:

```text
scanner: create_issue, comment, claim
reviewer: review, resolve_thread, comment
muted:
```

`muted:` with nothing after it allows that lane nothing. An empty editor clears
the allowlist, which restricts nothing. Saving takes effect on the next relay
request, with no restart, and is persisted like every other dashboard setting.

The editor is backed by an owner-only API:

- `GET /api/config/write-surface` returns `allowlist`, the known `ops`, and
  `warnings` (an unknown operation from a hand-edited `hive.yaml`, or a lane
  that names no configured agent or replica).
- `PUT /api/config/write-surface` takes `{"allowlist": {...}}` and replaces the
  whole allowlist. `{"allowlist": {}}` clears it. A missing `allowlist` key, an
  unknown operation, or a lane name with anything other than letters, digits,
  `.`, `_` and `-` is refused with `400` and nothing changes. Operations are
  stored lower-cased, de-duplicated and in the order listed above; a list
  containing `"*"` is stored as `["*"]`.

Each accepted change is audited as `config_write_surface` with the number of
listed lanes and their names. The editor renders every name as text.

A refused request is handled like every other policy denial:

- the request is renamed `.denied`;
- its `.result.json` carries `"ok": false` and an `error` naming the agent, the
  operation and the config key;
- an `agent_write_refused` audit entry is written with `op=` and
  `outcome=refused`.

Refusals are not counted as output activity.

## Reference repos

`project.reference_repos` ([#18015](https://github.com/hivecommons/hive/issues/18015))
names repos *outside* the project an agent may study. They are not part of
the write surface at all by default: the proxy strips the hive's App token
from every request to them and refuses every non-GET with a message naming
`reference_repos`. A per-entry `write: [issues, prs]` opt-in unlocks exactly
the direct writes an assessor needs on that repo — open an issue, fork it and
push a topic branch to the owner's fork, open a PR from that fork, comment on
the hive's own issue or PR — sent as the hive owner's own GitHub account
(connected once in Settings, [#18197](https://github.com/hivecommons/hive/issues/18197))
or, on a hand-written entry, a `write_token_file`; never as the hive's App.
Replying in a review thread on the hive's own PR and retracting the hive's
own recent comment are allowed under the
[review-thread gate](#review-thread-replies-on-the-hives-own-prs).
Merge, default-branch push, labels, assignees, reviews, closing others'
items and anything on the fork other than a push stay refused. The relays
never act on a reference repo, so a lane under `write_surface.enforce` cannot
write to one. See the
[operator reference](operator-reference/README.md#configuration-blocks) and
[Writing to repos you do not manage](agent-configuration.md#writing-to-repos-you-do-not-manage-the-two-lanes).

## Review re-requests on the hive's own PRs

When the hive has addressed every point of a person's standing
CHANGES_REQUESTED review on a PR its own agent opened, the review-feedback
sweep re-requests that reviewer's review
(`POST /repos/{o}/{r}/pulls/{n}/requested_reviewers`, one reviewer, once per
reviewer and head) and posts one note listing what changed
([#19538](https://github.com/hivecommons/hive/issues/19538),
`src/pkg/github/pr_feedback_rerequest.go`). Both writes are solicited by the
reviewer's own change request. The note names the reviewer in code rather than
@-mentioning them, since the re-request is the notification. The sweep never
dismisses a human review.

## Review-thread replies on the hive's own PRs

When a person reviews a PR the hive's own agent opened, the review-feedback
sweep ([#19027](https://github.com/hivecommons/hive/issues/19027)) kicks that
agent to answer. The proxy lets it answer in place, and nothing wider
([#19096](https://github.com/hivecommons/hive/issues/19096),
`src/crux/proxy/review_thread.go`):

| Route | Allowed when |
| --- | --- |
| `POST /repos/{o}/{r}/pulls/{n}/comments/{id}/replies` (also without `{n}`) | the comment's PR was opened by the hive's own agent (audit trail `agent_pr_created`, reuses and duplicate redirects excluded) and the caller is the agent that opened it, or the agent the sweep last routed the PR's review to while that kick is younger than `RoutedReplyWindow` (24 hours) |
| `POST /repos/{o}/{r}/pulls/{n}/comments` | the same: hive-opened PR, the opening agent or the agent the review was routed to |
| `DELETE /repos/{o}/{r}/issues/comments/{id}`, `DELETE /repos/{o}/{r}/pulls/comments/{id}` | GitHub reports the comment was written by the hive's own identity (the App bot, or a reference repo's write login), it is younger than `OwnCommentDeleteWindow` (15 minutes), and it sits on a PR the calling agent opened (read from the comment's own `pull_request_url` or `issue_url`, never the request path, and checked against the audit trail as for replies) |

Every agent posts as the same App bot, so the author check alone would let one
agent delete another agent's or a reviewer's comment; the PR-owner check is
what limits a delete to the caller's own PR (maintainer decision on
[#19102](https://github.com/hivecommons/hive/pull/19102)).
The sweep kicks the agent this gate credits with opening the PR. A later
relay request that was answered with the existing PR (`reused=true` or a
duplicate redirect) does not make the PR that agent's, so feedback is not
routed to an agent whose every reply the gate would refuse (on
Danathar/zfs-kinoite-complex#678 the agent that reused the PR was kicked and
all four of its replies were handed to a person).
When the opener is not available (paused, or paused in every governor mode,
like `operations` in the level-5 pack), the sweep falls back to the review
fixer (`review.fixer_agent`, else `scanner`). It records which agent it kicked
for the PR, and the gate lets that one agent reply on that one PR as well, so
the fallback's replies are posted rather than all handed to a person
([#22880](https://github.com/hivecommons/hive/issues/22880)). The record is
replaced by the next kick and lapses after `RoutedReplyWindow`; it never
allows a delete.
Any other PR, any other agent, anyone else's comment, an older comment, and
any lookup that fails are refused with the `review_thread` reason, and the
agent is told to stop rather than probe another route — a stop the proxy
enforces after a first refusal, not just states. The exception is a
lookup GitHub refused for quota or failed with an outage: a 429; a 403 with
`Retry-After`, `X-RateLimit-Remaining: 0` or a rate-limit message (primary or
secondary limit); a 5xx; or a timeout or network error (a lookup that panics is
a hive bug and is refused). The gate then decided
nothing about the write, so the agent gets a `503` with `Retry-After` (GitHub's
own `Retry-After` or rate-limit reset, else 60 seconds, at most an hour) and the
`review_thread_retry` reason, and is told to retry the same request then. No
violation is counted, but the draft is still kept, fail-safe (maintainer
decision on [#20855](https://github.com/hivecommons/hive/pull/20855)): since the
lookup could not name the PR, the hive files it under the PR whose kick routed
the replied-to comment, if that PR is the replying agent's, once however often
the agent retries, and the needs-human note marks it as possibly posted by the
agent itself (`src/crux/proxy/review_thread_transient.go`,
`src/cmd/hive/review_feedback_wire.go`). A plain 403, a 404 or an unreadable
answer is still refused.

A first refusal also holds the PR's other write routes
([#27102](https://github.com/hivecommons/hive/issues/27102),
`src/crux/proxy/review_thread_quarantine.go`): once the gate has refused an
agent a reply or PR review comment on a PR, that agent's writes to the same
PR are refused too for one hour (`reviewRefusalQuarantineWindow`, which
outlasts the rest of the kick that was refused — the kick queue's turn
timeout defaults to 60 minutes, so the window is intended to expire before
the next kick). Every REST
write whose path addresses the PR number directly is held — an issue
comment, a review, a label, a reaction, a title or body edit, update-branch,
requested reviewers — under either surface, since PRs and issues share one
number space; reads of the PR keep flowing, and no other agent or PR is
held. The refusal keeps the `review_thread` reason code and the "Do NOT
retry … NEVER post a test or probe comment. Stop here" directives, and the
blocked write counts as a violation like the refusal it follows. The
quarantine is in memory, per (agent, repo, PR), so a proxy restart clears
it, and bounded like the violation log (`maxReviewQuarantineEntries`
entries, mirroring `maxViolationLog`; a repo slug longer than
`maxReviewQuarantineRepoLen` — no real GitHub full name is — is not
recorded): the keys are built from unvalidated request paths and nothing
throttles how many distinct PRs one agent can be refused on, so neither the
entry count nor the key length can grow the shared proxy's memory without
limit. At its bounds the quarantine fails open — the refusal itself still
blocks its guarded route; only the cross-route hold is not recorded. The
gate's latest verdict wins: an allowed reply or PR review comment
by the opener, or by the agent the sweep routed the review to, lifts the
quarantine at once, so a legitimate hand-off reopens the PR. A transient
lookup failure the agent was told to retry never records one, and neither
does a refused comment delete or a reply whose comment could not be
resolved to a PR: nothing the gate cannot attribute to one agent on one PR
is recorded. A refusal the gate reached only because its OwnPR or RoutedPR
seam panicked or timed out records nothing and lifts nothing either: that
refusal is fail-closed (`policyCallbackFailedReason`, "retry shortly") and
asserts no ownership fact — the caller may be the opener, or the routed
agent, and a hive fault must not hold either off the PR for the window.

The mode tier still applies on top (replies and PR review comments at
`ISSUES_AND_PRS` or with `converse`, deletes at `ISSUES_ONLY`). On a
reference repo the same gate runs
after the reference-repo rules. When a reply on a hive-opened PR is refused by
any gate, the proxy keeps the drafted text and the sweep posts it in its
needs-human note, at most once per `HIVE_REVIEW_FEEDBACK_WINDOW`, so a person
can place it. The note and its `cannot route to an agent, asking a person` log
line (field `refusal_reason`) say why the proxy refused it, for example "the
hive's proxy refused the reply (o/r#678 was opened by agent scanner, not by
sec-check), so it was not posted"; distinct reasons are listed once each, as
one line with credentials masked (`src/pkg/reviewfeedback/refusal.go`). A
draft kept without a reason gets the note without the parenthesis. The GraphQL `addPullRequestReviewThreadReply` mutation carries
only node ids and stays on the mode ladder (conversation bucket); this gate is
REST-only, and so is the post-refusal quarantine: `addComment` and
`addPullRequestReview` name their subject by node id with no PR number in the
request, so a path-keyed quarantine cannot see them — the same best-effort
attribution limitation the other GraphQL gates document.

## Enforcing the write surface

`write_surface.enforce` lists the lanes whose **direct** GitHub writes from the
agent sandbox are refused by the GitHub proxy
([#9772](https://github.com/hivecommons/hive/issues/9772)). For those lanes the
relays above are the only way to write:

```yaml
write_surface:
  enforce: [scanner, reviewer]
  allowlist:
    scanner: [create_issue, comment, claim, label]
```

- **Default off.** With no `enforce` list nothing changes: every lane keeps
  its direct access, and an ACMM L6 hive stays autonomous. Enforcement
  starts only when an operator lists a lane, at any ACMM level.
- **Per lane.** Listing one lane does not affect the others. A replica
  (`scanner-2`) follows its base agent; `"*"` enforces every lane. Names are
  matched without regard to case or surrounding spaces. The proxy reads the
  list live from config, so a change takes effect on the next request.
- **What is refused** for an enforced lane, whatever its ACMM mode:
  - every REST write (`POST`, `PUT`, `PATCH`, `DELETE`) to a GitHub host;
  - every GraphQL mutation (a GraphQL body that cannot be parsed is refused
    too);
  - `git push`, at its first round trip
    (`GET .../info/refs?service=git-receive-pack`) and at
    `.../git-receive-pack`. To make this possible the proxy intercepts
    `github.com` (and registered GHE hosts) for an enforced lane, not only
    `api.github.com`.
- **What still works:** every read, `git clone`/`git fetch`
  (`git-upload-pack`), GraphQL queries, the CLI device-flow login, and the
  hive's own control-plane traffic.
- **Order.** Repo pause, agent repo scope and the auto-merge policy are checked
  first, so their more specific reasons win when they also apply. The ACMM mode
  gate is not consulted for a refused request: enforcement refuses a write the
  mode would have allowed.
- **The relays are unaffected.** They run in the hive with the App token, not
  in the sandbox, so an enforced lane still pushes with `hive-push-branch` and
  opens PRs with `hive-open-pr`, subject to its `allowlist` entry. List
  `push_branch` in an enforced lane's allowlist entry (or leave it
  unrestricted) if it needs to publish branches.

A refused request gets a `403` whose body names `write_surface.enforce` and the
relay to use instead, counts as a proxy violation, and is audited as
`agent_write_refused` with the typed `repo` (when the path names one) and
`via=proxy`, `kind=` (`rest`, `graphql` or `git_push`), `method=`, `path=`
and `outcome=refused` in the detail. `via=proxy` tells it apart from a relay's
allowlist refusal, which carries `op=`. The path is redacted like every other
audited value.

`enforce` is set in `hive.yaml`; the dashboard's Write Surface editor changes
only the allowlist and leaves `enforce` as it is.

### The same refusal inside the sandbox

The proxy refusal covers traffic that goes **through** the proxy. A sandbox
whose forced egress is off can reach GitHub without it, so the `gh` wrapper
makes the same decision one layer earlier, before the write is sent:

- the hive publishes the resolved enforced lanes to
  `/var/run/hive-metrics/write-surface-enforce.json` at boot and on every
  config reload (`PublishWriteSurfaceEnforce`). "Resolved" means each
  configured agent and replica the operator's list enforces, so the sandbox
  compares a name instead of re-deriving replica inheritance; a list
  containing `"*"` is published as `"*"`;
- for a listed lane the wrapper refuses `gh api` with any method other than
  `GET`, and the write verbs (`issue`/`pr` `create`, `edit`, `comment`,
  `close`, `reopen`, `develop`, `merge`, `review`, `ready`, and
  `label create`) on the paths where they would reach GitHub directly. The
  refusal names the relay that performs the same write under audit;
- **the relay redirects are unaffected**: `gh issue comment`, `gh issue close`,
  `gh pr review`, `gh pr create`, a pure `gh issue edit --add-label` and,
  for an enforced lane only, a `gh pr edit` of labels, reviewers, `--title`
  and `--body`/`--body-file` are already translated into relay requests
  before this gate, so an enforced lane keeps working through them. Only the
  direct fall-through is refused. An unenforced lane's `gh pr edit --title`
  or `--body` keeps its direct path: the `edit_pr` relay refuses PRs the hive
  did not open, and a description touch-up on a contributor's PR is a direct
  write such a lane may make.
- **every read still works**, including `gh issue view`, `gh pr list` and
  `gh api` GETs — apart from the open listings and the reads of unlisted
  repositories that the lane's own [`read_surface`](policy-enforcement.md)
  opt-ins (`block_issue_listing`, `block_pr_listing`, `block_unlisted_repos`)
  refuse, a combination that section recommends.

The file is written by the hive into a directory no agent UID may write, and
the path is a constant in the wrapper for the same reason the contributor-mode
marker is: an environment-selected path would let an enforced agent point the
check at a file it controls. The list is parsed with bash builtins only —
every external command is reachable through the agent's own `PATH`. An absent,
unreadable or unrecognized file enforces **nothing**, which is the documented
default and leaves the proxy refusal as the enforcement the feature rests on.

## Mention sanitizing

`write_surface.neutralize_mentions` lists the lanes whose relay-posted bodies
have every GitHub `@mention` rewritten so it notifies no one:

```yaml
write_surface:
  neutralize_mentions: [scanner, outreach]
```

- **Default off.** With no list, every body is posted as the agent wrote it.
  Some prompts deliberately `@`-mention a person (the reviewer names the PR
  author so the one person who can act is notified), so sanitizing is opted
  into per lane rather than applied everywhere.
- **Per lane.** A replica follows its base agent; `"*"` covers every lane.
  Names are matched without regard to case or surrounding spaces, and the list
  is read live from config on every relay request.
- **What is rewritten:** the agent-supplied body of `comment`, `create_issue`,
  `open_pr`, `edit_pr`, `review` and review-thread replies. The rewrite is
  `advisory.NeutralizeMentions`, the same sanitizer the advisory digest,
  recommendations and duplicate-sweep posts use: outside code `@user` becomes
  `` `user` ``; inside inline code and fenced blocks only the `@` is dropped.
  Email addresses, URLs and `#123` references are left alone.
- **What is not:** the hive's attribution trailer and confidence line, which
  are appended after the rewrite, and titles, which GitHub does not scan for
  mentions.

`neutralize_mentions` is set in `hive.yaml`; the dashboard's Write Surface
editor leaves it as it is.

## Audit fields

Audit entries for these writes carry typed fields next to the legacy `detail`
string (see [audit log format](audit-log.md)):

| JSON key | Meaning |
| --- | --- |
| `repo` | Repository written to, as the request named it (bare or `owner/repo`). |
| `target` | Issue or PR number written to. Omitted when there is none, for example a refused `open_pr`. |

Every write site passes the repository and number it wrote to directly
(`recordWriteAudit` with a `WriteTarget`), so the typed fields are the values
the write used, not a re-parse of `detail`. The `repo=` and `number=` pairs
are still written first in `detail`, in the same order as before, so existing
parsers keep working. The activity collector, per-repo cost attribution
([#4836](https://github.com/hivecommons/hive/issues/4836)) and the lifecycle
timeline (`recordLifecycleFromAudit`) read the typed fields first. They fall
back to `detail` for entries written before the fields existed.

## Credential redaction

Audit details include values supplied by agents, such as override reasons,
repository names and URLs. Before any audit sink sees an entry, the detail and
the typed `repo` are masked with `[REDACTED]` for:

- GitHub tokens (`ghs_`, `ghp_`, `gho_`, `ghu_`, `ghr_`, `github_pat_`);
- GitLab tokens (`glpat-`);
- Google API keys (`AIza…`);
- JWTs and AWS access keys;
- private-key blocks;
- `Bearer` values;
- the value of any `Authorization` header (`token`, `Basic`, or bare).

The masking reuses `pkg/logscrub`. A test in `pkg/github/write_surface_test.go`
feeds each of these shapes through every audited slot and asserts that none of
them survives.

## Not yet done

These are deliberately out of scope so far. They change what an agent can do,
so they need operator sign-off first. ACMM L6 is autonomous by design: none
of them may reduce what an L6 hive can do by default.

- **Removing direct write access by default.** The per-lane opt-in has landed
  (hivecommons/hive#9772, [above](#enforcing-the-write-surface)): a lane
  listed under `write_surface.enforce` has its direct REST writes, GraphQL
  mutations and `git push` refused at the proxy, so the relays are its only
  write path. What remains is turning enforcement on without an operator
  listing each lane. That would change what every existing hive's agents can
  do, so it needs operator sign-off, and it must never apply to an L6 hive by
  default.
- **Enforcement outside the proxy.** The refusal now lives in two places: the
  GitHub proxy and, for the same lanes, the `gh` wrapper inside the sandbox
  ([above](#the-same-refusal-inside-the-sandbox)), so a sandbox that can reach
  GitHub without the proxy (forced egress disabled) no longer writes through
  `gh` unchecked. What remains uncovered is a tool that is neither `gh` nor
  proxied — a raw `curl` with a token of its own, or an MCP server talking
  straight to `api.github.com`. Closing that needs the sandbox to hold no
  GitHub-capable credential at all, which is the "removing direct write access
  by default" item above.
- **Routing the `gh` wrapper's label and reviewer edits through the relays**
  has landed (hivecommons/hive#9773): the wrapper translates a pure
  `gh issue edit --add-label`/`--remove-label` or `gh pr edit --add-reviewer`
  into a `label` / `request_review` relay request, and, for a lane under
  `write_surface.enforce`, a `gh pr edit --title`/`--body`/`--body-file` into
  an `edit_pr` relay request (hivecommons/hive#19399). On an unenforced lane,
  edits the relays cannot express still fall through to the direct path; on
  an enforced lane that fall-through is refused. See the inventory above.
