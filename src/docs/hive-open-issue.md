# `hive-open-issue` — create an issue, comment, claim, or label as the App bot

`bin/hive-open-issue.sh` is how an agent creates an issue, posts a comment, or
claims an issue. Agents call it **instead of `gh issue create` /
`gh issue comment`**.

It does not perform the GitHub write itself. It writes a request file that the
hive's issue-request watcher executes with the App installation token —
server-side, retried with backoff, and deduplicated against open issues by
title — exact match first, canonical subject as the fallback (see
[Idempotency](#idempotency)).

The watcher only runs when the hive has a usable GitHub App. On a PAT-only hive, requests stay queued on disk, unprocessed. See [GitHub App setup](github-app-setup.md).

## Why it exists

The direct path rode the agent's own shell tool, and that path lost work
silently. Root-caused live on 2026-08-21 on a hosted hive: the sec-check
agent's `gh issue create` timed out mid-flight — repeatedly — and the finding
it was recording survived only as a bead, not as the intended GitHub issue.
One GHE secondary-rate-limit stall, a network blip, or a mangled multiline
command was enough to lose a finding with no visible failure.

Routing through this script makes the agent's job "record the request" — a
local file write that takes milliseconds and cannot fail on network — and the
hive owns delivery: retried, backed off, and immune to the agent's own shell
timing out.

**Authorization + forge resistance.** The script runs **as the agent**, in
that agent's tmux session under that agent's UID, so the request file it
writes is owned by that UID. The watcher re-derives the requesting agent from
the **file's owner**, not from anything written inside the file. The watcher
enforces the same per-agent mode gate (`CanCreateIssues`, mode ≥
`ISSUES_ONLY`) and UID forge-resistance as the direct `gh` path would need —
this shim **adds no privilege**. The same `CanCreateIssues` gate covers all
kinds (issue, comment, claim, close, label, request-review): commenting,
claiming, labeling and requesting review are all issue-writes under the same
tier. `edit-pr` is a PR write and needs `CanCreatePRs` (`ISSUES_AND_PRS`),
the tier of the direct `PATCH /pulls/{n}`.

## Usage

Shapes are selected by an optional leading positional keyword (`comment`,
`claim`, `close`, `label`, `request-review` or `edit-pr`; the default with no
keyword is `issue`):

```sh
hive-open-issue --repo <owner/repo> --title "<t>" [--body "<b>"|--body-file f] [--label a,b] [--parent <n|owner/repo#n>] [--blocked-by <n[,n]>] [--needs-decision] [--no-consolidate <reason>] [--bundle-directive <consolidate|separate|parallel>] [--step-kind release --release-tag <tag> --release-target <sha>] [--claim]
hive-open-issue comment --repo <owner/repo> <number|url> --body "<b>" [--needs-decision|--withdraw-decision] [--blocked-by <n[,n]>] [--blocked-on-pr <n|owner/repo#n>] [--not-agent-work <verdict>]
hive-open-issue claim   --repo <owner/repo> <number|url>
hive-open-issue label   --repo <owner/repo> <number|url> [--label a,b] [--remove-label c]
hive-open-issue request-review --repo <owner/repo> <number|url> [--reviewer a,b] [--team-reviewer t]
hive-open-issue edit-pr --repo <owner/repo> <number|url> [--title "<t>"] [--body "<b>"|--body-file f]
```

| Flag | Aliases | Applies to | Notes |
| --- | --- | --- | --- |
| `--repo` | `-R` | all | required |
| `--title` | `-t` | issue, edit-pr | for `edit-pr`, the PR's new title (omit to keep it); required for `issue`; must start with `[<your agent name>]` (`[scanner] …`) — the watcher and the proxy's `gh issue create` path both add the tag when it is missing and never double it |
| `--body` | `-b` | issue, comment, edit-pr | required for `issue` and `comment`; for `edit-pr`, the PR's whole new description (omit to keep it); not used by `claim` |
| `--body-file` | `-F` | issue, comment, edit-pr | reads body from a file; `-` reads stdin |
| `--label` | `-l`, `--add-label` | issue, label | repeatable; comma-separated values are split |
| `--remove-label` | — | label | repeatable; labels to take off the item |
| `--reviewer` | `--add-reviewer` | request-review | repeatable; comma-separated GitHub logins to ask for a review |
| `--team-reviewer` | — | request-review | repeatable; team slugs (an `org/` prefix is accepted) to ask for a review |
| `--parent` | — | issue | issue number in the same repo (or `owner/repo#n` for a parent in another managed repo) to link the new issue to as a GitHub sub-issue. Declaring it also exempts the request from the file-set, component and canonical-subject folds (see [DAG children never take a fold](#dag-children-never-take-a-fold)), so `--no-consolidate` is not needed for a decomposition child |
| `--blocked-by` | — | issue, comment | repeatable; issue numbers in the same repo the new issue is blocked by, recorded as GitHub "blocked by" dependencies (`#` prefix tolerated). Like `--parent`, declaring it exempts the request from the shared-path folds (see [DAG children never take a fold](#dag-children-never-take-a-fold)) |
| `--step-kind` | — | issue, comment | `release`; requires `--needs-decision`, `--release-tag` and `--release-target`; records metadata only, never publishes a release |
| `--release-tag` | — | issue, comment | release tag from the repository's version source |
| `--release-target` | — | issue, comment | full lowercase 40-character commit SHA for the proposed release |
| `--needs-decision` | — | issue, comment | park the new issue, or the existing issue being commented on, on a maintainer decision: the watcher applies the hive's configured needs-decision label itself (see [Parking an issue that needs a decision](#parking-an-issue-that-needs-a-decision)). On both subcommands a Hive-authored non-risk question is downgraded instead of parked under `project.agent_issue_decision_policy: resolve` (the default); a typed `--step-kind` owner step always parks |
| `--withdraw-decision` | — | comment | take back a decision park you placed yourself; see [Withdrawing your own park](#withdrawing-your-own-park). Cannot be combined with `--needs-decision` |
| `--claim` | — | issue | file the new issue **and** claim it for this agent in the same request (see [Filing your own next step](#filing-your-own-next-step)). The request carries `"claim": true`; the result reports `claimed`, or `claim_error` when the claim did not land |
| `--no-consolidate` | — | issue | requires a non-empty reason; the watcher skips open-issue consolidation (same-subject, file-set and component folds) and files a new issue, echoing the reason as `consolidation_skipped_reason` in the result and logging it. Use it for unrelated work that only shares a file or component with an open issue ([#14360](https://github.com/hivecommons/hive/issues/14360)). The request carries `"no_consolidate_reason"`. A request that declares `--parent` or `--blocked-by` needs no reason: it is a distinct DAG node and never takes the file-set, component or canonical-subject folds, and a genuine create reports `consolidation_skipped_reason` as `parent` or `blocked_by` ([#16065](https://github.com/hivecommons/hive/issues/16065)) |
| `--bundle-directive` | — | issue | requires `--parent`; rules how the family being decomposed groups at dispatch time ([#22364](https://github.com/hivecommons/hive/issues/22364)). The watcher stamps the directive on the ROOT when it files this child, so the family is one work package (one claim on the root, one PR carrying a Fixes keyword per child) from the moment the children exist - that is also the default with no flag. Pass `separate` (or `parallel`, its synonym for deliberately parallel concerns) to stamp the separate marker instead, so every child stays its own PR. A root that already carries a directive is left alone unless the instruction is explicit; the last marker wins, so a maintainer can always re-rule (see [A decomposition stamps the root's bundle directive](#a-decomposition-stamps-the-roots-bundle-directive)) |
| `--blocked-on-pr` | — | comment | park the issue on open PR `<n>` in the same repo, or on `owner/repo#n` in another repository (the request then also carries `"blocked_on_pr_repo"`): the watcher prefixes the note with `<!-- hive:blocked-on pr=owner/repo#n -->`, strips `@`-mentions from it, adds the `blocked` label and removes `help wanted` (see [Blocked on an unmerged PR](#blocked-on-an-unmerged-pr)) |
| `--not-agent-work` | — | comment | record a triage verdict that the issue is not agent work (`not-a-defect`, `needs-human` or `needs-environment`, hivecommons/hive#18675): the watcher posts the note once with `<!-- hive:not-agent-work verdict=<v> -->` and adds `needs-human`, so the issue leaves the Actionable lane and the scanner's work list; the same verdict with no human comment since is dropped (`already_existed`), and a person's later comment re-queues the issue |
| `--number` | — | comment, claim, close, label, request-review, edit-pr | the issue/PR number; a bare positional number or a `.../issues/N` or `.../pull/N` URL is also accepted |
| `--dry-run` | `-n` | all | validate the arguments and print the exact request that would be written, then exit `0` **without writing it** — nothing is created, commented, claimed, or closed. **This is how you test the tool.** A live call creates a real GitHub issue/comment/label change under the hive's App identity |

Issue creation requires a meaningful title and body, checked by both relays
before authorization or quota is consumed. The default minimums are 8 title
characters (excluding the `[agent]` tag) and 20 body characters, after
trimming whitespace. Titles `x`, `test`, and `foo` are refused as placeholders.
Operators can set `HIVE_ISSUE_MIN_TITLE_LENGTH` and
`HIVE_ISSUE_MIN_BODY_LENGTH` on the hive process to positive character counts;
unset or invalid values use the defaults. Refusals include retry guidance and
are logged with the requesting agent. Use `--dry-run` to probe the tool instead
of filing a real issue. Its report check uses the local environment's minimums;
the relay's settings are authoritative and may differ.

### `--repo` is validated before anything is written

Every shape checks `--repo` first, and a refusal exits `2` with the reason and
writes **nothing** — including under `--dry-run`:

- it must be `owner/name` (letters, digits, `-`, `_`, `.`), so `<owner>/<repo>`,
  `just-a-name` and `a/b/c` are refused;
- it must not be a documentation placeholder — `owner/repo`, `org/repo`,
  `OWNER/REPO`, `example/…`, `your-org/…`, `my-org/…`, `acme/…`, `…/my-repo`,
  `…/placeholder` and the like (case-insensitive); the one exception is a name
  the hive has literally configured as a repo, which is then real whatever it
  is called;
- when `$HIVE_REPOS` is set (every agent sandbox exports it, comma-separated),
  it must be one of the repos listed there — the hive's configured repo set.

The watcher re-applies the same three checks server-side (an unqualified
`owner/name`, a placeholder, or a repo outside the hive's primary + fleet set
is quarantined `.failed` on the first tick, never retried), so a request that
bypasses the script cannot loop either. Why this exists: on 2026-10-22 three
agents "smoke-tested" the relay with `--repo owner/repo --title t --body b`.
Eleven identical requests landed in the queue, the first create 404ed, the
effect ledger recorded the operation as *Unknown*, and because all eleven
shared one content-derived idempotency key every retry for three hours failed
with "operation must be reconciled against authoritative external state"
until an operator quarantined them by hand. Use `--dry-run` to test; name your
real repo.

Both `--flag value` and `--flag=value` forms work. Flags `gh` accepts but this
path does not need — `--assignee`/`-a`, `--milestone`/`-m`, `--project`/`-p`,
`--template`/`-T`, `--web`/`-w`, `--editor`/`-e` — are **accepted and
ignored** (the value-taking ones correctly consume their following argument so
it isn't misread as the issue number). **Every other flag is refused** with
exit `2` and an `unsupported flag` error naming it; nothing is written. The
shim used to drop unknown flags silently, and an agent probing its access with
`gh issue create --dry-run` filed a real issue whose body was `placeholder` —
which its create-only token could not then edit, comment on, or close
([#7400](https://github.com/hivecommons/hive/issues/7400)). A flag whose whole
purpose may be to *prevent* a write must never be ignored on the way to a
write the agent cannot undo, so the parser now fails closed on anything it
does not understand.

To retract an issue you filed by mistake, use `hive-open-issue close --repo
<owner/repo> <number>` — it goes through the watcher with the App token, so it
works even when the agent's own scoped token cannot edit or comment.

Use `hive-open-issue close --repo <owner/repo> <number> --state-reason
not_planned` when declining work rather than completing it. The `close`-only
flag accepts `completed` or `not_planned` (also as `--state-reason=value`).
Omitting it leaves GitHub's default (`completed`). The flag is ignored when
closing a pull request and does not bypass any close gate for issues.

Pass `--override-reason "<text>"` (or `--body`) to say why you are closing. The hive posts that text on the item just before it closes it, so the reader sees the reason. On a person's bug report under the reporter-confirmation gate, the same text is posted inside the override note instead.

A `close` request for an issue that still has an open GitHub sub-issue is
refused: the request is parked as `.denied`, never retried, and the result
carries the reason (`issue close refused: <owner/repo>#<n> has 2 open
sub-issues, so it is not finished; …`). `--override-reason` does not change
that. The issue can be closed once its sub-issues are closed, or by a
maintainer before then; the sub-issues are open work, so do not close them to
get past the refusal. If you believe the parent itself is a mistake or a
duplicate, you still cannot close it: say so, with the evidence, in one
comment on the issue parked for a maintainer (`hive-open-issue comment
--needs-decision`, see
[Parking an issue that needs a decision](#parking-an-issue-that-needs-a-decision)),
and leave its sub-issues alone. A `close` request for a pull request is not
affected.
The same call closes an issue you verified complete, including one filed in a
different repository from where the fix landed. Close only when the verifying
PR is merged, the change is confirmed on the target repository's default
branch (for a **synced copy**, the `.hive-sync` file at that branch names the
source-of-truth repository and the synced `hive_sha`; `hivecommons/crux` was
such a copy until its mirror retired on 2026-12-14 and no longer carries one),
no open PR still references the issue, and no draft/RFC dependency is pending.
Post one summary naming the PR and the evidence; never repeat "closing left to
a maintainer". The close strips stale `has-open-pr`,
`hive/partially-addressed`, `hive/verified-open`, `hive/verify-close`,
`stage/stalled` and other `stage/*` labels and keeps provenance labels
(`agent/*`, `kind/*`). See
[labels-and-control-signals.md](labels-and-control-signals/reference.md)
for the sweep's side.

### `issue` (default)

`--repo`, `--title`, and `--body` are all required — an empty body is treated
as an agent bug, not a valid issue, and the script exits `2` rather than
letting the watcher quarantine it later. This is a deliberate, pinned contract
(`bin/test_hive_open_issue.sh`), not an oversight. `--label` may be repeated;
labels are always sent as a JSON array (empty if none given).

`--parent <n>` links the new issue as a GitHub sub-issue of issue `n` in the
same repo, via the sub-issues REST API
(`POST /repos/{owner}/{repo}/issues/{n}/sub_issues`), after the watcher
creates it. This is how a split-out child issue gets a real sub-issue link and
shows up in the parent's sub-issue list and completion progress bar, instead
of only the plain-text "Part of #`n`" line agents are asked to keep in the
body regardless
([#9435](https://github.com/hivecommons/hive/issues/9435)). A failed link
(parent missing, GitHub's sub-issue cap reached, a transient API error, …)
never stops the child issue from being created; the failure is logged and
recorded on the request's result file (`parent_link_error`) instead. The
watcher also appends a `<!-- hive:parent n -->` marker to the child body, so
the relation survives a failed link. Once every child of `n` is closed the
issue stage sweep closes `n` as completed, and while any child is open `n`
is never marked `stage/stalled`
([#12857](https://github.com/hivecommons/hive/issues/12857); see
[labels-and-control-signals.md](labels-and-control-signals/stage-labels.md#decomposed-parents--closed-by-their-children-never-stalled)).

`--parent <owner/repo#n>` (or the parent's issue URL) names a parent in
another managed repo, for a tracker whose child work lives elsewhere
([#18680](https://github.com/hivecommons/hive/issues/18680)). File the child in
the repo where its work lives (`--repo`); the request carries `"parent"` and
`"parent_repo"`. The watcher links the child as a cross-repo sub-issue of
`owner/repo#n`, rewrites bare `#n` mentions of the parent (including the
"Part of" line, which it adds when missing) to `owner/repo#n`, and writes the
marker as `<!-- hive:parent owner/repo#n -->`, because a bare `#n` resolves
only inside the child's own repo. The parent's tracker progress counts such
children too. A parent repo this hive does not manage is refused; a child
repo it does not manage falls back to the parent's repo, and the result's
`repo_fallback_from` names the repo that was asked for.

A parent is broken down once. The watcher refuses a `--parent` child, before
creating anything, when the parent already has open children the relay filed
(the `<!-- hive:parent … -->` marker or the split-parent ledger names them) and
the newest of them was filed more than 30 minutes before the request was
written: that is a second breakdown, not the next child of the current one.
The result's `error` names the open children; work or comment on those, or
comment on the parent if the breakdown missed something. Sub-issues a person
linked by hand never block, and a sub-issue list the watcher cannot read lets
the child through. The refusal is audited as
`agent_issue_repeat_breakdown_refused`
([#21062](https://github.com/hivecommons/hive/issues/21062)). In the kick's
issue list such a parent carries an `already broken down` line.

A parent is broken down by exactly one owner, and the decomposition request
establishes that owner itself: the first `--parent` child of an unheld parent
claims the parent for the requesting agent in the same step, recording the
claim in the ledger the claim gate writes. Automatic decomposition therefore
needs no human and no separate claim call. Only a real conflict is refused: a
parent another principal already holds (`reason=parent_claimed`) is not broken
down by this agent, the holder's own children are allowed, and a breakdown
already in progress continues without a fresh claim check. A concurrent
decomposition that loses the claim race is refused the same way. If the claim
gate refuses to admit the parent (for example, because of a hold or never-claim
label), the breakdown is refused with `reason=parent_claim_refused`. Without this,
a spec can be split while nobody holds it and two agents build the same
feature ([#23961](https://github.com/hivecommons/hive/issues/23961)).

A parent is not broken down twice into the same work. A `--parent` child that
duplicates an open sibling of the same root is refused (`reason=sibling_overlap`)
and the result names the existing item: the earliest-created open sibling whose
normalized title (the same canonical subject issue dedupe uses) or whose cited
file-reference set (the same computation the PR-overlap guard and dispatch-time
bundling run) matches the request. The file-set evidence needs two or more
shared cited paths: a single shared file is the same-file signal the
dispatch-time bundler groups on, so two steps of one feature that edit one file
still bundle rather than being refused as duplicates. This applies even inside one agent's own
breakdown, which is where a second write of the same feature arrives looking
like a legitimate next child. Work or comment on the existing item instead; if
the work is genuinely different, say how in the title and body and re-submit.
An unrelated child of the same root is unaffected.
Siblings are compared only within one repository: a child for another
repository is separate work, even with the same title and file paths.

## A decomposition stamps the root's bundle directive

Filing a `--parent` child is a decomposition, and a decomposed family is
dispatch work that belongs together: the moment the watcher files a child it
also stamps the consolidator's grouping instruction on the ROOT issue's body
as the typed marker `<!-- hive:bundle consolidate -->`
([#22364](https://github.com/hivecommons/hive/issues/22364)). The
dispatch-time bundler reads exactly that marker, so the whole family bundles
into ONE work package - one claim on the root, one PR carrying a Fixes
keyword per child, sequenced by dependency - from the moment the children
exist, with no waiting on a maintainer ruling and regardless of whether the
children's files overlap. Roots decomposed before this stamp carry no marker
and keep the default overlap rule; non-decomposed issues are untouched.

The stamp is best-effort exactly like the sub-issue link (it never fails the
child's create; the result reports `root_bundle_directive` on success and
`root_bundle_directive_error` on failure) and idempotent: the first child of
a breakdown stamps the root, the rest find it present. A root that already
carries a directive - the stamp from an earlier child, a maintainer's typed
marker, or the plain-language "Dispatch directive" form - is left alone.

When the children are deliberately parallel concerns (the author asked for
independent pieces), pass `--bundle-directive separate` (or its synonym
`parallel`) on the child filings: the watcher stamps
`<!-- hive:bundle separate -->` instead, and every child stays its own PR
even where files overlap. That is the only decision the decomposing agent
makes; with no flag the default is consolidate. An explicit instruction also
flips the root's earlier stamp, because the typed markers' precedence is
last-wins - the same way a maintainer re-rules a family by appending a new
marker.

## Role credit on decomposed and planned items

Every role that worked a hive-made item is credited, in order, in one hidden
body marker that only grows
([#23629](https://github.com/hivecommons/hive/issues/23629)):
`<!-- hive:credit=spektacular,decomposer:scanner,consolidator:bundle -->`.
An entry is a role, optionally qualified by what played it. The watcher
credits a `--parent` child to its filing agent as `decomposer:<agent>`, and a
task spektacular releases as an issue is credited `spektacular`. A credit
marker in the agent's own text is dropped first: the relay, not the filer,
says who worked the item. The GitHub author is unchanged; the Activity
Monitor draws the list as one badge per role next to the title (for example
`spektacular · decomposer: scanner · consolidator: bundle`), and on a PR row
next to the PR number when the PR body carries the marker, as a bundled PR's
does ([#23707](https://github.com/hivecommons/hive/issues/23707)).

`--blocked-by <n[,n]>` records that the new issue must wait for issue(s) `n`
in the same repo, as GitHub "blocked by" dependencies
(`POST /repos/{owner}/{repo}/issues/{new}/dependencies/blocked_by`), after the
watcher creates it. When an agent splits an issue into steps that have an
order — a schema change, then the code that reads it, then the docs — each
later child names the one(s) before it so the order is recorded where GitHub
and the hive both read it, not only in prose
([#9839](https://github.com/hivecommons/hive/issues/9839)). The hive reads the
same links back on every scan: an issue with an open blocker is kept out of
the actionable list an agent picks from and named in a short footer with its
blockers instead; the moment the blocker closes it is offered again with no
further action. Linking is best-effort like `--parent`: a blocker that cannot
be resolved is reported on the result file (`blocked_by_errors`, alongside
`blocked_by_linked`) and never stops the issue from being created. A mutual
block (A blocked by B, B blocked by A) would hide both forever, so the hive
drops that pair with a warning and offers both.

On `comment`, `--blocked-by` links the existing issue the same way, after the
comment is posted. Use it when a park only defers to another parked issue's
decision (a release tag that rides on #N's change: "answer on #N; the same
choice applies here"). The dashboard then counts the pair as one owner ask:
a decision park blocked by an open issue that is itself parked on a decision
reads as "Waits on the decision on #N", not as your turn
([Danathar/tududi#512](https://github.com/Danathar/tududi/issues/512)). A
blocker that is ordinary open work, a `needs-human` park, or an issue the
snapshot does not carry leaves the park your turn: that decision is still the
owner's to make, and a link alone never hides it. Asks blocked by each other
(directly or round a loop) all stay your turn, so a loop never hides every
one of them.

When a `--needs-decision` park (issue or comment) gives no `--blocked-by`, the
watcher links it itself if the text asks a decision another open issue already
asks: it reads up to four same-repo `#N` the text names, each lower-numbered
than the issue being parked (filed earlier, so two asks never wait on each
other), and links the first that is an open issue still parked on a decision
and that the text either defers to in so many words ("answer on #N", "pick on
#N", "the same choice ... #N", "parking this with #N", "#N settles it") or
shares a cited Actions run with (`/actions/runs/<id>` in its body or a Hive
comment on it). The park gets one added line, "Hive linked this issue as
blocked by #N: it asks the same decision, so answer on #N and this issue
follows it", the result lists the link in `blocked_by_linked`, and the write
audit records `folded_into`. A pull request is never a target: GitHub's
"blocked by" links issues.

#### Parking an issue that needs a decision

`--needs-decision` is the way an agent parks an issue it files or, on `comment`, an existing issue. Hive-authored issues must not use it for sequencing, naming, numbering, config-shape, scope, or "approach A vs B" engineering questions: with `project.agent_issue_decision_policy: resolve` (default), the relay records `Decision taken by hive: …`, keeps the issue actionable, and audits the downgrade. Use it only when the body asks the maintainer to decide a risk category, and include `Risk: <category>` for security posture, data loss, irreversible or public-facing behaviour, governance/policy/licensing, spend, owner-only credentials/secrets/infra, or uninferable human intent. The script sends `"needs_decision": true` on the request, and
the watcher adds the hive's configured needs-decision label
(`project.issue_filter.hard_suppress_labels.needs_decision`, first entry;
`stage/045-needs-decision` by default — the retired `needs-decision` spelling
and the PR-only `stage/085-needs-decision` are upgraded, [#12683](https://github.com/hivecommons/hive/issues/12683)) to the
create itself, whatever labels the agent named
([#11215](https://github.com/hivecommons/hive/issues/11215)). The issue is then
parked like any other `stage/045-needs-decision` issue: it stays out of the
actionable queue, the un-park sweep posts the "What to reply" notice, and the
maintainer answers with `/hive approve` or `/hive decision` (see
[maintainer-commands.md](maintainer-commands.md)). Every lane policy that files
issues tells the agent to pass the flag rather than name the label, so parking
no longer depends on which lane filed the issue or on the label's name in this
hive.

On `comment` the same flag parks an **existing** issue
([#12329](https://github.com/hivecommons/hive/issues/12329)). Use it when a
diagnosis ends in a step only the owner can take (repository settings,
rulesets, secrets, app installs, billing, anything agents are barred from):
the comment names the exact command or step, and the watcher adds the
configured needs-decision label before posting it, so the issue leaves the
agent queue and reaches the owner's "Your turn" inbox instead of falling back
to `Unclaimed` when the claim expires. Because the park applies a
hive-controlled label, the lane needs `label` in its write allowlist as well
as `comment`, and the target must be an issue: a pull request is refused
before any write (a PR that needs a person is a `requires_human` review
verdict, not a needs-decision label). The watcher tags such a comment, and the
body of a new issue filed with the flag, with a hidden `<!-- hive:owner-step -->`
marker; while it is the newest owner step not yet answered by an accepted
`/hive` command and lists no lettered options, the "What to reply" notice
offers `/hive done` so the owner can say the step is done. `/hive done` clears
the park labels and adds `approved-direction` like `/hive approve`; the reply
Hive posts records the done decision, and that reply is what tells the lane
that next picks the issue up to re-check the step and close the issue once the
fix is verified — nothing else routes it. The flag applies only to `issue` and
`comment`; on any other kind the script exits `2` and writes nothing.

One park is handed to a lane instead of the owner: a workflow-only change from
a lane that cannot push `.github/workflows/**`. When the text says so (the
workflows blocker, or `.github/workflows` named with "workflows permission")
and lists no lettered options, and an enabled ISSUES_PRS_MERGE lane serves the
repository (a lane scoped to other repositories with `repos:` is never chosen),
the watcher adds `hive/workflows-lane` instead of the park label, appends a
"Handed to `<lane>`" note and no owner-step marker, and the scheduler routes the
issue to that lane. On `issue` the new issue is created at
`stage/010-actionable` with the label. The hand-off is skipped (the park
stands) when the App installation is known to lack `workflows: write`.

A lane that can push workflow files itself is refused the park instead. When
the parking lane runs at the trusted or merger tier (ISSUES_PRS_MERGE), whose
token asks for the Workflows permission, and the App installation grants
`workflows: write` (read at most every five minutes), the watcher parks
nothing, adds no label, and appends a "Not parked: `<lane>`'s token can push
`.github/workflows/`" note: the issue stays with that lane to push the change.
If the installation lacks the permission, or cannot be read, the park stands. It
also stands when the park quotes GitHub's own rejection of the push ("refusing to
allow a GitHub App to create or update workflow … without `workflows`
permission"): that is evidence, and the blocker it records is never released by
the scheduled re-check. The quote counts as evidence only from a lane whose own
token asks for the permission (or from a report with no `— hive:` trailer, such
as a person pasting the error); a contributor-tier lane's quote shows only that
its own token lacks it, so that blocker stays releasable.

#### Withdrawing your own park

When the question goes away while the issue is parked (you found a cause that
needs no choice, or an open PR already carries the answer and closes the
issue), take the park back instead of leaving the owner to answer it:

```
hive-open-issue comment --repo <owner/repo> <number> --withdraw-decision \
  --body "No decision is needed any more: PR #176 fixes the cause and closes this issue."
```

The watcher refuses the request, writing nothing, unless the issue is parked
on a decision (`stage/045-needs-decision` or the configured needs-decision
label), carries no `needs-human` (a person lifts that), and the newest Hive
park text on it — the issue body of a Hive-filed issue or a later Hive comment
carrying the `<!-- hive:owner-step -->` marker, since the last accepted `/hive`
command — ends in your own `— hive: agent=<you>` line. Like a park it needs
`label` in the lane's write allowlist. It then posts the comment with a hidden
`<!-- hive:park-withdrawn by=<agent> -->` marker, lifts the park through the
stage engine (the issue re-derives: `040-covered-by-pr` when an open PR covers
it, else `010-actionable`), removes an operator-renamed decision label, and
deletes the "What to reply" notice so it stops offering the options you took
back. `approved-direction` is not added: no one decided anything. A retry after
the comment went up only finishes the lift. Never withdraw a park another lane
or a person placed; the watcher refuses it
([Danathar/openaudible-autoupdate#177](https://github.com/Danathar/openaudible-autoupdate/issues/177)).

#### Recording a release-only owner step

When the only remaining step is a release, add `--step-kind release`
(a typed owner step is never downgraded by `agent_issue_decision_policy`,
whatever the wording),
`--release-tag <tag>` and `--release-target <full-commit-sha>` to an `issue`
or `comment` request with `--needs-decision`:

```bash
hive-open-issue comment --repo owner/repo 736 --body "Remaining step: release v0.12.0." \
  --needs-decision --step-kind release --release-tag v0.12.0 \
  --release-target aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa
```

Replace the example SHA with the repository's actual commit ID. Read the tag
from the repository's version source (for example `VERSION`) and resolve the
target commit on its default branch, rather than inferring either from issue
prose. Targets must be full, lowercase 40-character SHAs; moving branch names,
abbreviations, invalid tags, unknown kinds and incomplete metadata are refused.
All three flags also accept `--flag=value`. The watcher validates direct JSON
requests too, before making any GitHub API call.

The request carries an `owner_step` object with `kind`, `tag` and `target`.
The watcher appends the canonical marker:

```html
<!-- hive:owner-step kind=release tag=v0.12.0 target=aaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaaa -->
```

Supply metadata via the flags, not an additional marker in the body. Legacy
untyped markers remain supported. Only the newest unanswered Hive-authored
owner-step comment (or the initial issue body) supplies the proposal; a marker
in another commenter's text is ignored. Lettered choices remain choices, not
release actions.

While that typed release step is unanswered, a verified-open issue behind a
merged PR remains parked in "Your turn" instead of returning to agent lanes as
generic remainder work. An accepted `/hive done`, `/hive decision` or
`/hive approve` answer restores the normal merged-claim behavior.

**This metadata is a proposal, not authorization by itself.** Hive parks the
issue and offers `/hive done` and `/hive decision` as before. With the default
`project.repo_policies[].release_on_approve: false`, `/hive approve` retains its
existing direction-only behavior and publishes nothing.

When that per-repo opt-in is `true`, an eligible maintainer's `/hive approve`
authorizes the hub App—not an agent—to create the exact proposed tag and GitHub
Release. The hub re-reads the default branch, tag, and required checks first. It
accepts only a target that is still the branch head or an ancestor of it. If
`release_version_source` names a repository-relative text file, the proposed tag
must match that file's value at the target commit (an optional leading `v` is
ignored). Success posts the release URL, records an audit event, and clears the
park. A failed precondition posts a specific refusal and leaves the issue
parked. Answer markers and the absent-tag precondition prevent duplicate
release creation. The agent `gh release create` gate remains unchanged.

Every lane that can comment or file issues carries this rule in its policy (ci-maintainer, sec-check, quality, architect, outreach, strategist, guide and scanner), including the ADR-0019 `needs-direction` escalation and workflow-file hand-offs. Lanes that only record beads (advisory) note the owner-only step in the bead instead.

##### A Summary line that asks a maintainer parks without the flag

A create the hive files itself (the request names an agent or carries an
`agent/*` label) also parks when its Summary asks a person to rule
([#21747](https://github.com/hivecommons/hive/issues/21747)). The watcher reads
the first `What I need from you` line above the first `---` rule (the whole body
if there is no rule), or the next non-empty line when the label stands alone. It
parks when that answer has `maintainer(s)` or `owner(s)` followed by
`decide(s)`, `confirm(s)` or `accept(s)`, optionally joined by `to`, `must`,
`should`, `needs to`, `has to` or `have to` — for example "A maintainer accepts
the shared recipe set design." Answers such as "Nothing" or "Review the PR" do
not match.

Such an issue gets the configured needs-decision label and needs no `Risk:`
line. Whether the policy can lift that park depends on how it was asked for
([#22304](https://github.com/hivecommons/hive/issues/22304)):

- With `--needs-decision` the park is explicit and is never downgraded, under
  every policy.
- Without the flag the park comes only from the Summary wording. When
  `project.agent_issue_decision_policy` is set to `resolve` explicitly in
  `hive.yaml`, the watcher treats that wording as a hint and files the issue
  in its ordinary queue, unless the title or body names a risk category (a
  `Risk:` line or a risk term), which still parks. A lifted park is
  recorded like any downgrade: the body gets a `Decision taken by hive: …`
  line and the decision-resolved audit is written. With `escalate`, or with
  the key unset, the park stays as before.

To keep an engineering question actionable under any policy, take the
decision yourself and do not ask a maintainer or owner for it on that line.

### `comment`

`--repo`, a number or URL, and `--body` are all required, or the script exits
`2`.

#### Blocked on an unmerged PR

When the code an issue names exists only in an open PR — a review-backlog
finding whose evidence file is absent on the base branch, or a triage that
concludes "blocked on #N (not starting)" — there is nothing to ship until that
PR lands ([#13093](https://github.com/hivecommons/hive/issues/13093)). Post
one neutral note with `--blocked-on-pr <n>`:

```sh
hive-open-issue comment --repo o/r 13093 --blocked-on-pr 13092 \
  --body "Blocked on #13092: the flagged file exists only on that PR; nothing to ship until it lands."
```

A PR in another repository is named `owner/repo#n`
(`--blocked-on-pr acme/gadget#42`); the marker then reads
`<!-- hive:blocked-on pr=acme/gadget#42 -->` and the sweep lifts the block
when that PR merges or closes.

The watcher prefixes the body with the marker `<!-- hive:blocked-on
pr=o/r#13092 -->`, strips any `@login` mention from it (the PR's author is not
asked to do the hive's work; address them only in a review comment on their
own PR), adds the `blocked` label and removes `help wanted`. A `blocked` issue
is filed under the enumeration's filtered bucket, derives `stage/005-excluded`
(the reason names the blocker, `blocked …`), and every automated claim producer — governor kicks, the contributor relay,
`hive-open-issue claim` — is refused on it (`blocked: o/r#13092`). The
blocked sweep that follows each stage-label sync lifts the label and posts
one `<!-- hive:unblocked -->` note once the tracked PR is merged or closed,
and strips `help wanted` again should the org workflow re-add it while the
PR is open. The review backlog applies the same parking itself when it files
a finding whose file is absent on the reviewed PR's base branch **and the PR's
changed files include that path**; an absent path the PR does not touch (a
reusable workflow in another repository, a mistyped path) is filed as normal
work with a note, never parked. The
review-backlog reconciler and the blocked sweep can both lift the same block;
whichever runs second sees the first one's note for that PR (newer than the
last blocked-on marker) and posts nothing. On an issue `project.issue_filter`
does not admit (for example no `triage/accepted`), the note says
"Unblocked — waiting for a maintainer to admit it" and names the label that
admits it, instead of "actionable now" or "re-triaging".

A blocker that is an issue rather than a PR (another repository's build or
release tracked as an issue) is named by the issue form of the marker,
`<!-- hive:blocked-on issue=owner/repo#N -->`, in the issue body or a
comment; a contributor's `blocked` verdict comment carries it. The sweep keeps
`blocked` while that issue is open, never lifts it as marker-less, and lifts
it with one `<!-- hive:unblocked -->` note once the issue closes — unless
that issue is this one's own parent, which closes only after this issue
does: that block ends once a pull request that belongs to the parent
("Refs #N", "Part of #N", a closing keyword) has merged after the block
began, and stays while none has
([#29166](https://github.com/hivecommons/hive/issues/29166)). A malformed
marker counts as none.

A posted comment is the agent's **start signal** on that issue only when it
says work is starting. The hub records a 2h agent claim the first time the
agent's own `claim` request, a `hive-open-pr --issues` request, or a comment
with an *explicit start statement* names an issue a live kick listed to it,
so a second agent is not kicked onto the same work
([#10527](https://github.com/hivecommons/hive/issues/10527)). A comment states a
start when it carries the structured marker `<!-- hive:start -->` (anywhere in
the body, attributes allowed), says "starting now" / "started now" /
"resuming now" / "implementing now" / "working on it now" / "picking this up
now" / "no longer blocked", or opens (after markdown and an optional
`Status:`/`Update:` label) with "Starting", "Started", "Resuming",
"Implementing", "Working on", "Picking this up" or "Taking this". A negation
("not starting now") does not count. Every other comment is posted and
records **no claim**: a triage verdict, a verification result, a gate check,
a status report, a progress note that does not say work begins, an explicit
*deferral* ("Deferred …", "Blocked by #N", "Waiting on #N", "picks up once
…", [#12387](https://github.com/hivecommons/hive/issues/12387)) or an
*escalation* (`needs-decision (scanner): …`, "Parking this …"). A start phrase
or the marker overrides a deferral or escalation in the same comment
("Picking this up after #N merged, starting now."). `label` requests are
never start signals — the labels an agent may add through the relay are
triage and verification verdicts — and `claim` requests always are. The
scanner's "Gate check … no implementation started" on
[#13011](https://github.com/hivecommons/hive/issues/13011) and its
`hive/verified-open` on the epic
[#12999](https://github.com/hivecommons/hive/issues/12999) were taken as
starts when any comment or label counted; neither is now.
The claim applies the `hive/claimed-by-<agent>` label and posts a bot
comment with a timestamped marker so maintainers can see when work began.

On a **pull request**, a comment that defers it is also a recorded decision
([#17347](https://github.com/hivecommons/hive/issues/17347)): a sentence or
line that opens with "Deferring" / "Deferred" (anywhere in the comment — a
PR deferral usually concludes a diagnosis), or one of the opening deferral
forms above, with no start phrase. After posting it the relay looks up the
PR's head and audits `agent_pr_deferred` with that head, the issue / PR
references the comment names (the successors, in order, never the PR
itself), whether it says a maintainer may close the PR ("a maintainer may
close it now", "safe to close") and the deferral's own words. The activity
monitor then reads *Deferred · waiting on #N* for that head instead of
*Unassigned*; a new head clears it. Name the successor issues in the
deferral itself so the row can point at them.

### `claim`

`--repo` and a number or URL are required; no body or title needed. A claim
records that this agent is starting work on an issue. Because App bots cannot
be GitHub assignees, the watcher applies a `hive/claimed-by-<agent>` label
instead — the visible, auditable ownership signal — and audits it as
`agent_issue_claimed`. The same label call adds `stage/030-pr-in-progress` (formerly `hive/in-progress`), and the
watcher posts one bot comment carrying a timestamped start marker
(`<!-- hive:claim who=<agent> kind=agent hive=<spoke> at=<RFC3339>
until=<at+agent TTL> -->`) so maintainers can see exactly when an agent
began a PR for the issue ([#11841](https://github.com/hivecommons/hive/issues/11841)). Every kick
instructs the agent to claim before touching an issue; while the marker is
live every hive that scans the repo withholds the issue from kicks. The hold
ends early when the hive relaunches the agent's CLI (hive boot, a restart):
the context that claimed is gone, so the ledger releases the agent's claims
and posts a `<!-- hive:release who=<agent> kind=agent reason=… at=<RFC3339> -->`
comment that readers of the 🔒 marker honour, instead of parking the issue at
`stage/020-claimed` until `until=`. The claim
is refused (exit non-zero, reason in the result) on a pull request, on an
issue labelled `needs-human` or held, on an issue parked on a person's
decision (`stage/045-needs-decision`, `needs-spec`, the retired decision
labels), and on an umbrella issue wearing a never-claim label
(`governor.claims.never_claim_labels`, default `epic`, case-insensitive):
an epic is the list of work, not the work. The claim is also refused when
another principal already holds the issue — a live claim by a contributor or
another hive's agent — or when another author's open PR covers it (a draft or `do-not-merge` PR is not a cover and blocks nothing, [#25907](https://github.com/hivecommons/hive/issues/25907)): the same
claim-target gate that refuses a `hive-open-pr` closing reference
([hive-open-pr.md](hive-open-pr.md#closes-n-on-an-issue-someone-else-is-working-is-rejected)),
also applied to a relay comment that announces a start. The hive posts one
notice on the issue (marker `<!-- hive:pr-request-claim-target -->`) saying
what was asked, who holds it, and that the owner decides. The claim is also
refused when the claiming agent itself filed the issue without `--claim`
(`filed for outside help by <agent>`; see below). The dispatch-block gate
(`needs-human`, decision labels, never-claim labels) admits every automated
claim producer — the hub's own dispatch of an issue to an agent included — so
a start signal on such an issue records nothing. The
`stage/030-pr-in-progress` label is swapped for `stage/040-covered-by-pr` when
the agent's `hive-open-pr --issues` request opens the PR, and cleared when the
claim is released or at enumeration once PR evidence exists or the marker
lapsed (default 2h).

A claim on a correlated child is claimed as its work bundle
([#22416](https://github.com/hivecommons/hive/issues/22416)). When the child
has a same-file sibling under the same root and the root and those siblings
are free (not claimed by or listed to anyone else, not parked), the claim
lands on the family ROOT instead: the result carries `number` (the root),
`redirected_from` (the child asked for), `bundle_children` and `bundle_note`
(the one-PR rule with a `Fixes` keyword per child, and the order), and the
root's claim covers the whole family — do not claim the children
separately. A claim on a root that anchors a bundle reports the same
`bundle_children` and `bundle_note` without a redirect. When no bundle is
formable — the root or the siblings are claimed or parked — the claim
proceeds on the issue asked for: the gate holds work for the bundle, it never
deadlocks it. A claim on a correlated child whose root another holder has
claimed, or whose family has an open bundle PR, is refused with the bundle
named: that child is held for the bundle and joins it through the holder,
never as individual work. Kicks apply the same rule: such children are
withheld from every other lane's list (named in its in-flight note) and from
the contributor relay's offers, and a work package is listed ahead of single
issues — only a human-filed, priority-labelled issue precedes it.

An agent gives its own claim back with a `comment` request that has `/unclaim`
on its own line or at the end of a line. The hive posts the comment, releases
the claim at once and makes the issue available again. It releases only the
claim held by the agent that asked, never one held by a person, a contributor
or another agent.

### Filing your own next step

An issue filed without `--claim` is open to anyone: the org's help-wanted
automation advertises it, and a contributor can claim it before the filing
agent's separate `claim` request lands
([#17299](https://github.com/hivecommons/hive/issues/17299)). When you file
an issue you are about to work on yourself, pass `--claim`: right after the
create the watcher runs the same gate and claim a `claim` request does
(`hive/claimed-by-<agent>` label, in-progress fact, start marker) and
removes `help wanted`, so there is no window. The claim is a separate
`claim` write: the lane's write allowlist must list `claim` as well as
`create_issue`, or the issue is created and `claim_error` says why. The start signal it raises
(`filed_claim`) also counts as the issue's kick listing on the hub, so the
hub's claim ledger records the claim even though no kick ever named the
new issue. A claim that fails or is refused does
not undo the create; the result is still `ok` and says why in `claim_error`.
A request folded into an existing issue is not claimed. When the create
reuses an existing open issue (same-title `already_existed`), `--claim` claims
that reused issue, the same outcome as an explicit `hive-open-issue claim` on it.

An issue filed **without** `--claim` carries a hidden
`<!-- hive:filed-for-help <agent> -->` marker: the hive asked for outside
help, so a later `claim` of it by the same agent — or the hub dispatching it
back to that agent — is refused. The GitHub PR relay also checks the marker
before recording a start or opening a PR. If a PR from the filer already
exists, Hive parks it at `stage/085-needs-decision` and names the marker on
the linked issue — but only while someone else has taken the issue (a claim,
an assignment, or another open pull request for it, drafts included); with
no other taker the park holds the PR for nobody, so the merge gates release
it on their own, and when GitHub cannot be read, nothing merges on that pass.
The claim Hive keeps for that same pull request, after a relay finished the
issue with it, is not another taker. A person's approve on the pull request's
current head also releases it.
A pull request naming several issues its agent filed for help stays parked
while any one of them is taken, and a hold or blocked label on a marked
issue parks it the same way
([#26992](https://github.com/hivecommons/hive/issues/26992)). A marker already in the request body is
replaced by the filer's own, so the body cannot name someone else. Other
agents and contributors may still claim it; a maintainer who wants the filer to take it
after all presses **Let \<agent\> work on this** on the issue's (or the parked PR's)
activity monitor row, which posts a note and removes the marker
([#24141](https://github.com/hivecommons/hive/issues/24141)), or removes it from
the issue body by hand. A hive can also hand such issues
back on its own with `project.filed_for_help_release_after`
([#23105](https://github.com/hivecommons/hive/issues/23105)): a duration
such as `24h` admits the filer's claim, its PR and that PR's merge once the issue is that old, and `off`
writes no marker at all, for a hive with no outside contributors (see
[agent configuration](agent-configuration.md#releasing-a-filed-for-help-issue-to-its-filer-projectfiled_for_help_release_after)). Children filed with
`--parent` are not marked: they are the hive's own decomposition output, and
the next kick dispatches them normally.

### `label`

`--repo`, a number or URL, and at least one `--label` or `--remove-label` are
required. Labels are added first, then removed, and the change is audited as
`agent_label_applied` with the repository and number
([#9587](https://github.com/hivecommons/hive/issues/9587)).

Hive-controlled labels are refused in both directions: the merge-queue label
(`lgtm`, or whatever the hive renamed it to), the hold labels, anything in the
`hive/` namespace, and the labels that record a human decision
(`approved-direction`, `design-approved`, `needs-human`, `blocked`, the
retired `needs-decision` / `needs-direction`, and every `stage/*` label
except the parks — `stage/045-needs-decision` on an issue,
`stage/085-needs-decision` on a PR — which an agent may *add* to park an item on
a maintainer ruling — never remove, [#12683](https://github.com/hivecommons/hive/issues/12683)). With the default issue decision policy, Hive-authored non-risk engineering parks are rewritten to `stage/010-actionable` with a note instead; risk parks should include `Risk: <category>`. They are inputs to hive automation or records of someone's
verdict, so an agent may not set them through this operation; one reserved
label refuses the whole request. Use `hive-open-issue claim` to record
ownership. This refusal applies only to the `label` operation on an existing
item: to park an issue you are filing, pass `--needs-decision` to the create,
and to park an existing issue pass it to `comment`
(see [Parking an issue that needs a decision](#parking-an-issue-that-needs-a-decision)).
See [github-write-surface.md](github-write-surface.md).

### `request-review`

`--repo`, a PR number or URL, and at least one `--reviewer` or
`--team-reviewer` are required. The hive asks those users and teams to review
the PR and audits it as `agent_review_requested` with the repository and number
([#9587](https://github.com/hivecommons/hive/issues/9587)). It is the audited
alternative to `gh pr edit --add-reviewer`. Logins and team slugs are checked
before any GitHub call; an impossible name, or more than 15 reviewers in total,
is quarantined as malformed rather than retried. Users and teams whose review
request on the PR is still pending are skipped rather than re-pinged; they are
listed in the `.result.json` as `reviewers_already_pending` /
`team_reviewers_already_pending`, and when everyone named is already pending
no GitHub call is made (see
[notifications.md › Review requests](notifications.md#review-requests)).

### `edit-pr`

`--repo`, a PR number or URL, and a non-empty `--title` and/or
`--body`/`--body-file` are required. The hive replaces the PR's title and/or
body and audits it as `agent_pr_edited`, naming the fields edited
([#19399](https://github.com/hivecommons/hive/issues/19399)). A field you
leave out stays as it is. Use it whenever a follow-up commit makes the PR's
description stale, for example after answering review, instead of asking a
maintainer to fix the text; it works whichever lane opened the PR. The body
replaces the whole description, so start from the current one
(`gh pr view <n> --json body -q .body`), change only the stale parts, and
keep the closing keyword and the `-- hive:` trailer.

The watcher edits only a PR one of this hive's accounts opened (the App bot or
`project.ai_author`), and never a merged one. A person's PR, another bot's PR,
or one whose author cannot be read is refused as a policy denial: leave a
comment there instead. The result reports `edited` (`["title", "body"]`). See
[github-write-surface.md](github-write-surface.md#edit_pr-edits-the-hives-own-pull-requests-only).

## It is asynchronous, by design

On success the script prints the request path and returns `0`. **The
issue/comment/claim has not happened yet at that point.** It executes on the
next watcher tick (polling every 10 seconds); poll the `.result.json` written
next to the request file for the resulting number/URL.

## Retries and what happens when a request can't be fulfilled

Unlike the merge and PR-open watchers' fixed attempt caps, the issue-request
watcher backs off **exponentially per request**: starting at 30 seconds and
doubling up to a 15-minute ceiling. A request that still hasn't succeeded
after **24 hours** is given up on and quarantined (renamed `.failed`), so a
persistently failing request cannot hammer the forge indefinitely and the
queue directory cannot grow without bound.

Not every failure is worth retrying, so the watcher classifies the error
first (`src/pkg/github/issue_request_errors.go`):

| Class | Errors | What the watcher does |
|---|---|---|
| **Permanent** | `--repo` not `owner/name`; a documentation placeholder (`owner/repo`, `org/repo`, `example/…`, …); a repo outside the hive's configured set; GitHub `404`/`410` (repo or issue does not exist or the App is not installed there); `422` validation; `401`; `403` that is **not** a rate limit | Quarantined **immediately** (renamed `.failed`, `.result.json` written next to it, one `ERROR` log naming the `.failed` path). No retry: the next tick cannot change any of these. |
| **Transient** | `5xx`, network/timeouts, primary or secondary rate limits (`429`, `403` rate-limit), effect-ledger *Unknown* (`must be reconciled against authoritative external state`) | Retried with the exponential backoff above. For *Unknown* the watcher first **reconciles**: it re-lists the repo's open issues for one with the same title/origin marker and settles the ledger entry as applied (returns that issue) or not applied (creates). If the lookup itself keeps failing, an entry older than **1 hour** is expired so the create can proceed; after **3** consecutive reconciliation failures the request is given up. |

Two further give-up rules shorten the 24-hour horizon for `kind: issue`
creates: **3** consecutive `must be reconciled` failures, or **8** consecutive
failures with the *identical* error string (the error text is not changing,
so neither is the outcome) — either quarantines the request `.failed` with an
`ERROR` log naming the file.

**Where to look.** Quarantined requests sit in
`/var/run/hive-metrics/issue-requests/` on the hive host as
`<agent>-<nonce>.json.failed` (gave up / permanent error), `.bad` (malformed)
or `.denied` (authorization), each with a `<agent>-<nonce>.result.json`
carrying `ok: false` and the final `error`. Grep the hive log for
`issue-request watcher: request cannot succeed, quarantined as .failed` to
find them; the `ERROR` line names the path, the agent and the reason. Delete the `.failed` file once understood, or rename
it back to `.json` to retry after fixing the cause (for a placeholder repo
there is nothing to retry — tell the agent to use `--dry-run`).

Quarantined files (`.failed`, `.bad`, `.denied`, `.rejected`) and their
`.result.json` are removed automatically **24 hours** after they were
settled (measured from the quarantine, not from the agent's original write).
Inspect or rename a file back to `.json` within that window; copy it
elsewhere if you need it for longer.

A request that is structurally invalid — missing required fields for its
kind, or an unrecognized kind — is rejected before authorization or any API
call and quarantined immediately (renamed `.bad`); it is never retried, since
no amount of retrying changes a shape that can never succeed. Likewise,
invalid JSON in the request file is quarantined `.bad`. An authorization
denial (forge-resistance failure or `CanCreateIssues` gate failure) is
quarantined `.denied` immediately, also without retry — policy won't change
on the next tick.

### Content shape validation

Structural completeness is not the only terminal check. The same pre-flight
validates the **content** of issue and comment requests, using the shared
validators in `pkg/issueshape` (see
`src/pkg/github/issue_request_watcher.go`):

- **Unsubstituted template placeholders.** A title or body still carrying an
  unfilled policy-template token — `<analysis>`, `<fix>`, or a multi-word
  lowercase phrase like `<specific description of the documentation gap>` —
  is rejected: an agent that copied a template line without substituting it
  has nothing worth filing. The matcher is deliberately narrow so legitimate
  angle-bracket constructs still pass: URLs, generic type parameters
  (`Result<T, E>`), tokens containing `/`, `=`, or `,`, recognized
  GitHub-flavored-Markdown HTML tags including attribute forms
  (`<details open>`, `<img src=…>`), and ordinary prose containing comparison
  operators — *"holds when a < b and c > d"* spans `< b and c >`, which is not
  a placeholder because a real one is written tight, with no space inside the
  brackets.
- **Mis-escaped newlines.** A body that is a single physical line whose
  markdown structure was encoded as literal `\n` escape sequences (the
  classic `## X\n\n…\n\n## Y` specimen, typically from shell-quoting a
  multiline `--body`) is rejected with the hint *use real newlines or
  `--body-file`*. A body with real line breaks may freely discuss `\n` in
  prose or code blocks; the check requires the combination — no real
  newline, several literal `\n` tokens, `\n\n` or `\n## ` structure —
  before flagging.

Both rejections are terminal like any other shape failure: the request is
quarantined `.bad`, never retried, and the `.result.json` carries the exact
reason including the offending placeholder token.

**The direct path is covered too.** An agent's raw `gh issue create` /
`gh issue comment` never touches this watcher — it becomes a REST
`POST`/`PATCH` through the hive's egress proxy. Since
[#7020](https://github.com/hivecommons/hive/pull/7020) (fixing
[#7014](https://github.com/hivecommons/hive/issues/7014)) the proxy enforces
the same two validators on issue and comment create/edit routes, denying the
request with the same actionable reason before it leaves the sandbox.
`pkg/issueshape` is the single source of truth for those two enforcement
points, so their rules cannot drift apart. One asymmetry to know about: a body
larger than the proxy's buffering limit is forwarded unchecked rather than
truncated — the watcher path has no such bypass.

### A third enforcement point, with a stricter title rule

`CreateIssue` — the hive's own programmatic creation path in
`src/pkg/github/issue_request_watcher.go` — applies a **separate** guard,
`validateIssueTemplateFilled` in `src/pkg/github/issue_template_guard.go`,
added for [#7153](https://github.com/hivecommons/hive/issues/7153) and
tightened for [#7141](https://github.com/hivecommons/hive/issues/7141). It runs
alongside `validateRepoRef`, before the dedupe and rejected-twin gates, and
like them it **fails closed**.

It enforces the same two ideas as `pkg/issueshape` but is implemented
independently, with its own regexes and its own HTML-element skip list. The
behavioural difference worth knowing is that it **holds a title to a stricter
standard than a body**:

| span | in a **title** | in a **body** |
| --- | --- | --- |
| `<specific description of the gap>` | refused | refused |
| `<analysis>`, `<fix>` | refused | refused (via the shared `pkg/issueshape` rule) |
| `<foobar>` (any single lowercase word, 3+ chars) | **refused** | **allowed** |
| `<br>`, `<td>`, `<details>` (known HTML elements) | allowed | allowed |
| `<t>` (under 3 chars) | allowed | allowed |

The asymmetry is deliberate. A GitHub issue **title is plain text** — it
renders no markup, carries no autolinks and holds no code — so a bare
`<foobar>` there is almost certainly an unsubstituted placeholder. A **body**
is Markdown, where a lone angle-bracket token is routinely legitimate, so the
body rule stays conservative and requires two or more lowercase words. The
residual risk on the title side is a title that genuinely names a tag
(*"support `<html>` tags"*); the refusal names the exact span it objected to
and rewording is cheap.

> [!IMPORTANT]
> Because this third point is implemented separately rather than wholly on
> `pkg/issueshape`, the claim above that "the rules cannot drift apart" covers
> the watcher and proxy in full, and `CreateIssue` only in part.
>
> The body rule here now **delegates to `pkg/issueshape` first** and falls back
> to its own multi-word rule, so it can never be laxer than the other two
> points. That closed a real gap: `pkg/issueshape` refuses the bare tokens
> `<analysis>` and `<fix>` anywhere, the local multi-word rule cannot match a
> single word, and so before the delegation a body of exactly the
> [#7141](https://github.com/hivecommons/hive/issues/7141) shape went unchecked
> on this path — only its title stopped it.
>
> Two differences remain, both narrow:
>
> 1. The title rule has no counterpart in `pkg/issueshape`; it lives only
>    here.
> 2. The mis-escaped-newline check here requires only *no real newline plus
>    two or more literal `\n`*, without `pkg/issueshape`'s additional
>    `\n\n` / `\n## ` structure requirement — so this path is the stricter of
>    the two.
>
> Moving the title rule onto `pkg/issueshape` as a second exported validator
> would finish the job. Until then, **a change to the title rule or to the
> escape check must be considered against both implementations.**

### Idempotency

Issue creation is deduplicated by title against open issues in the target
repo (scanning up to the 3 most recent pages), in two tiers
([#6927](https://github.com/hivecommons/hive/issues/6927)):

1. **Exact match** — an open issue whose whitespace-trimmed title is
   identical is always preferred and reused.
2. **Canonical-subject match** — otherwise, titles are compared after
   stripping any trailing free-text qualifier (everything from a ` — `,
   ` – `, or ` -- ` separator to the end) and normalising case and
   whitespace. Agents append a model-authored qualifier to an otherwise
   stable subject and reword it on every scan (`…(1237 lines) — extract
   cache helpers module`, `…(1237 lines) — extract snapshot/report
   helpers`), so before #6927 the same finding was re-filed every cycle —
   one file accumulated six simultaneously-open issues. When several open
   issues share the canonical subject, the **oldest** is reused, so repeats
   consolidate onto the original rather than the newest copy.

A canonical subject is only trusted as a dedupe key when enough of the title
survives stripping (at least 20 characters and 3 words —
`src/pkg/github/issue_dedupe.go`); short or generic stems such as
`[operations] CI failure` fall back to exact-match-only, so they cannot
collapse unrelated findings.

If a matching open issue already exists, the watcher reuses it instead of
creating a duplicate — this is what makes the retry loop safe: a create that
actually succeeded server-side but crashed before the request file was
consumed (or an agent-side "timed out but maybe it worked" ambiguity) never
produces a second issue. The result file's `already_existed` field reports
which case happened.

### Rejected findings are not re-filed

Open-issue title dedupe cannot stop the second failure mode observed live
([#6463](https://github.com/hivecommons/hive/issues/6463)): a maintainer
closes an agent-filed finding as **not planned**, the closed issue leaves the
agent's field of view (agents may not list issues), and on the next kick the
same finding is rediscovered, *reworded*, and filed again — one false positive
was filed five times in four days, each closure re-litigated by a human.

Before creating, the watcher therefore also scans **recently closed** issues in
the target repo that were filed by this hive's own App bot and closed as
`not_planned` or `duplicate` within the last 30 days. The identity key is the
**file-reference set**: the set of file paths named in title + body, with line
numbers stripped (line numbers drift with unrelated commits; the files are the
finding's actual subject and survive any rewording). When the pending request
names exactly the same file set, the create is refused **terminally** — the
request is consumed, never retried, and the result file carries
`rejected_duplicate: true` with the closed issue's number and URL so the agent
reads the maintainer's rebuttal instead of arguing with it. The refusal is
recorded in the audit log as `agent_issue_rejected_duplicate`.

The gate fails toward filing on every uncertainty: a failed lookup, an empty
file set on either side, any difference between the sets (exact equality, not
overlap — a genuine new defect involving one more file files normally), a
`completed` closure (that means *fixed*, and a re-report may be a real
regression), a rejection older than 30 days, or a hive with no App-bot
identity all fall through to a normal create.

### Feature requests that already exist are not filed

Rejection dedupe only catches a finding a maintainer has already turned down.
The fourth failure mode ([#13879](https://github.com/hivecommons/hive/issues/13879))
is an agent asking for something the hive *already has*: a setting, a merged
PR, a doc page, a knowledge bead. A person who files such an issue is parked
on `stage/017-possible-existing` and asked to confirm; a hive agent gets no
such round trip, so the watcher applies the hive-agent filing rule
(`priorart.FilingVerdictFor`) **before** creating, with the same searcher and
`runs.triage.prior_art` settings the park uses:

- **Feature kinds only.** The rule judges requests whose labels (or a leading
  `[RFC]` / `RFC:` / `Epic:` title tag) name one of `runs.triage.prior_art.kinds`
  (default `feature`, `rfc`, `epic`, `enhancement`). A request carrying a bug
  label is never judged, whatever else it carries.
- **At or above the threshold** (`runs.triage.prior_art.threshold`, default
  `70`) the create is **refused**: the error names the top match and a
  `decision` bead is written to the requesting agent's bead store (the
  scanner's, then the supervisor's, then any store when the agent has none)
  so the next scan finds the refusal instead of rediscovering the request.
  The verdict depends only on the match confidence: re-submitting the same
  request, with or without a gap section, is refused the same way. If the
  existing item genuinely lacks something, that gap is a *different*,
  narrower request.
- **Within 20 points under the threshold** the request is filed **only if its
  body carries a `## Gap vs existing` heading** (markdown heading or bold line,
  any case) stating what the existing items do not cover; the watcher then
  appends a findings note listing the matches to the body. Without the
  heading the create is refused and the error carries a rendered template of
  the section to add before re-submitting.
- **Further under the threshold**, or with no findings at all, the request
  files unchanged.

Both refusals are **terminal** like the rejection gate: the request is
consumed, never retried, and the result file is `ok: false` with the reason in
`error`. There is no structured field for this class — the error text is the
contract. The refusal is recorded in the audit log as
`agent_issue_prior_art_refused` with the verdict (`do_not_file` or
`missing_gap_section`), the match's URL and kind, and the confidence and
threshold. Setting `runs.triage.prior_art.enabled: false` turns the rule off
along with the park; until the hive has built its prior-art searcher at boot,
requests file as before.

### Missing-parts note for the weakest model contributors use

With [`issues.write_for_floor_tier`](agent-configuration.md#writing-issues-for-the-weakest-model-contributors-use-issueswrite_for_floor_tier)
on (default off), the agents that file work items for contributors are shown
the models contributors ran in the last 30 days and asked to write each issue
so the weakest of them can finish it on the first try. The relay **always
files the issue**: it never refuses, holds or drops a request for this. An
agent's `gh issue create` returns before the relay runs and most policies
never read the result file, so a refusal would lose the finding. Instead, on
a genuinely new work item the relay adds:

- **The models marker.** The body includes
  `<!-- hive:written-for-models models=claude/big-model:high,codex/small-model -->`:
  the recent contributor models the issue was written for, as
  backend/model with `:effort` when the run recorded one, cleaned, in the
  order the kicks list them, at most 10 and never longer than 600
  characters. It is `models=none` when no contributor ran in the window and
  `models=unknown` when the list could not be read. It is there for later
  comparison with PR outcomes by model.
- **A short note when parts are missing.** The relay looks for three
  structural parts, by shape rather than meaning: a file reference (a path
  with a directory, `file.ext:line`, or a backticked file name), a tests or
  acceptance section (a heading, a bold label or a `Label:` line, numbered or
  not, such as `## Tests`, `4. Tests:`, `### Unit tests`, `Regression test:`,
  `## Validation`, `Success criteria:`, `Tests to add:`, `Acceptance
  criteria:`, `**How to verify**`, `Done when:`), and an out-of-scope section
  (`Out of scope`, `Non-goals`, `Not in scope`). When one is missing it adds
  one visible line such as `_Missing for a weaker model: tests, out of
  scope._`, and records an `agent_issue_floor_tier_incomplete` audit entry
  (the models and the missing parts) and a log line.

Both are added only when a new issue is actually created: after the
exact-title reuse, the rejected-twin gate and the open-twin and component
folds have decided, so a consolidation comment or a reused issue gets
neither.

What it applies to: an `issue` request from an agent that is a work item for
contributors. Neither the marker nor the note goes on `--needs-decision`
questions or owner steps, an issue the agent files with `--claim` for
itself, trackers (`hive/tracking`, the tracking marker or the keep-open
sentence), self-reports (`hive/selfreport` or a `[selfreport]` title),
advisories (a dedupe checklist, a `Decision required: no` line), or anything
a person files on GitHub directly. A `--parent` child is a work item. Work
labelled `security`, `kind/security`, `roadmap`, `rfc` or `epic` (the whole
label or a `/` segment of it), or with a critical or high severity label
(`severity/critical`, `severity:high` and the like), is not mechanical code
work: it records the models but never gets the note.

None of this changes who may take the issue: no label is added and no
standby setting is read. With the switch off, requests file exactly as
before.

### Findings over the same files are consolidated

Title dedupe also misses the third failure mode
([#9376](https://github.com/hivecommons/hive/issues/9376)): agents file
findings one at a time and cannot see each other's, so two *different*
findings about the same file — two defects in one test file — became two
issues, two agents, two PRs editing the same lines, and a rebase for whichever
merged second.

The same open-issue scan that does title dedupe therefore also looks for an
**open** issue filed by this hive's App bot whose file-reference set (the key
described above) exactly equals the pending request's. When one exists, the
watcher posts the finding on it as a comment — headed with the shared file list
and a note to handle both in one PR — instead of creating a second issue. When
several match, the **oldest** is used. The result file carries
`consolidated: true` and `already_existed: true` with that issue's number and
URL, and the audit entry records `consolidated=true`. A failed comment keeps
the request queued for retry; it never falls back to filing the duplicate.

Consolidation fails toward filing exactly like the rejection gate: no App-bot
identity, an empty file set, a set that differs in any file, or a matching
issue filed by a human all create normally. It applies only to agent requests
through this watcher; hive-internal filings (fleet report, review backlog) keep
plain create semantics. An exact or canonical title match still wins and
reuses the issue without a comment, so a retried create never comments on the
issue it itself created.

### A stream of findings on one component is folded into a tracker

Exact file-set equality misses a *stream* of variants against one file
([#11239](https://github.com/hivecommons/hive/issues/11239)): a security lane
reporting one parser bypass per finding cites the shared file plus that
variant's own fixture or helper, so no two sets are equal and every variant
became its own issue and PR.

The same open-issue scan therefore also counts, per path, how many **open**
App-bot-filed issues cite each path the pending request cites. When at least
3 of them already cite one path, the finding is posted as a comment on the
**oldest** of them — the component's de facto tracker — instead of filed. The
comment starts with a `<!-- hive-finding-folded -->` marker, names the shared
path and how many open issues cite it, and asks for one structural fix over a
PR per variant. The result carries `consolidated: true` exactly like an
exact-set twin, and a failed comment keeps the request queued.

Paths that unrelated findings mention in passing (`README.md`,
`CHANGELOG.md`, `go.mod`, `package.json`, lock files, and similar manifests)
never count as a shared component. Build artefacts and generated output —
`dist/`, `node_modules/`, `vendor/`, any `coverage*/` directory, `lcov.info`
and other coverage reports, `*.min.js`, `*.map`, `*.pb.go`, lock files — are
dropped from the file-reference set altogether
([#12733](https://github.com/hivecommons/hive/issues/12733)): every coverage
finding on a bundled Action cites `dist/index.js`, so sharing it is not
evidence of a shared root cause, and a finding that cites only such paths has
no citation evidence at all. Below the threshold, overlapping findings file
normally; an exact file-set twin still takes precedence.

The tracker's subscribers are notified once, not once per variant: the second
and later folds **edit** the newest existing `<!-- hive-finding-folded -->`
comment on the tracker to append the new finding as another section (GitHub
does not notify on an edit). A new fold comment is posted only when none
exists or the existing one is near GitHub's body size limit.

Open issues alone rarely reach the threshold in steady state: each variant's
PR merges and closes its issue before the next variant is filed. So when at
least one open App-bot issue cites the path but the open count falls short,
App-bot issues on that path closed as **completed** within the last 14 days
count toward the threshold too (one extra, bounded list call: up to 2 pages
of 100 closed issues by the App bot, updated since the window start). The
fold target is still the oldest **open** sibling — a finding is never folded
into a closed issue — so if every sibling is closed the finding files
normally. Issues closed as `not_planned` or `duplicate` never count: they are
the rejected-twin gate's evidence, not a sign of a stream.

### Parked and other-lane issues never take a fold

An open issue parked on a maintainer decision (`stage/045-needs-decision`,
the hive's configured needs-decision label, or any other parking label) or
carrying a different `agent/<lane>` label than the requester's is not a fold
target ([#14360](https://github.com/hivecommons/hive/issues/14360)): an
outreach issue asking an admin to edit repository topics cites the files it
describes, but no PR closes it, so a code-change finding folded there is never
worked. Such an issue is skipped for the exact file-set twin and the
same-component fold, and does not count toward the component threshold; the
finding files normally unless an eligible sibling matches. An exact or
canonical title match is unaffected.

One narrow exception
([#26428](https://github.com/hivecommons/hive/issues/26428)): a request that is
itself a decision park — the ask the agent parked with `--needs-decision`, not
a code-change finding — takes the exact file-set fold into a parked issue when
the hive's own bot filed that issue, it carries the requester's own
`agent/<lane>` label and no other lane's, it is parked on the decision label,
no pull request covers it and nobody has claimed it; the repeated ask is added
to that issue as a comment instead of filing a twin. Such a parked twin never
counts toward the high-confidence pair or the component stream, and every
request that is not itself a decision park still never folds into a parked
issue.

When neither the repeated ask nor that parked issue names a file, the same
exception matches on the issues and pull requests they cite instead: two or
more shared references fold the ask into the parked issue as a comment
([#28007](https://github.com/hivecommons/hive/issues/28007)).

Every consolidated result also carries `consolidated_reason`: `subject` (a
canonical title match on a human-filed issue), `file_set` (an exact file-set
twin), `shared_refs` (a repeated owner ask that cites the same items) or
`component:<path>` (a same-component fold on `<path>`), so the agent can tell a
true twin from a shared-path fold.

Every fold is also auditable
([#24287](https://github.com/hivecommons/hive/issues/24287)): besides the
`agent_issue_created` row with `consolidated=true`, the watcher records one
`agent_issue_folded` row whose target is the twin and whose detail carries
`folded_title` (quoted), `reason` (the same value as `consolidated_reason`)
and the requesting agent, so `/api/audit?action=agent_issue_folded` lists
which findings were folded, into which issue and why. `/api/status` reports
the running total since the process started as
`requestWatcher.consolidated`. A re-file that a human-filed twin absorbs
silently because it already carries the `<!-- hive-finding-folded -->`
marker wrote nothing, so it records no row and does not count. The marker
comment itself is unchanged.

### Dedupe checklists never take a fold

A dedupe-agent checklist (body carrying `<!-- hive:dedupe-checklist repo=… -->`)
cites every path its pairs touch, so a path fold would bury the whole repo
checklist in whichever finding shares one: projectbluefin/actions#543, a
data-loss bug, received the repository's checklist as a "Folded finding". A
checklist skips the same folds as a DAG child (below); an open issue with the
exact same title is still reused.

### DAG children never take a fold

A request that declares `--parent` or `--blocked-by` is an explicit statement
that it is a new node in a decomposition DAG
([#16065](https://github.com/hivecommons/hive/issues/16065)). Its body
legitimately names the file it will touch, and its title shares a stem with
its siblings ("RFC title: child A", "RFC title: child B"), so under the rules
above the third child of an RFC was routinely folded into an older sibling —
the one place it must never land — and the agent only learned of it from the
result's `number`. Such a request therefore skips the exact file-set twin,
the same-component fold and the canonical-subject reuse and files its own
issue. The create's idempotency replay (the 24-hour journal key that makes a
reworded re-filing of one finding a replay of the first) is keyed on the
exact title for such a request too, so two siblings that share a stem and
cite the same file within the window each get their own issue rather than
the second being handed the first's `number` as `already_existed`. The
**exact-title** match (ignoring the `[<agent>]` tag) and the
rejected-twin gate are unchanged, so a retried create still reuses the issue
it filed. When the request did create a new issue, the result carries
`consolidation_skipped_reason: "parent"` (or `"blocked_by"` when only
`--blocked-by` was given), mirroring `--no-consolidate`; the watcher logs the
skip. A result that reused an exact-title twin reports `already_existed:
true` and no skip reason.

### Unattended comments are rate-limited per issue

Every automated comment is a notification to the issue's subscribers, and a
tracker that collects folds, an agent re-posting its verification each kick
and the claim that follows added up to 47 comments on one downstream issue
([#12733](https://github.com/hivecommons/hive/issues/12733)). Three guards
bound that:

- **Verification markers are idempotent.** A `comment` request whose body
  carries a verification marker (`<!-- hive-<n>-verified -->`,
  `<!-- hive-verification: … -->`) is acknowledged with `already_existed:
  true` and not posted when that exact marker is already on the issue. The
  whole marker is the key, so a verification that names a new head SHA still
  posts.
- **A claim right after a verification is refused.** A `claim` request is
  denied (parked as `.denied`, with the reason in the result) when the issue's
  newest comment is a hive-bot verification less than 24h old — nothing has
  changed, so re-verifying is the loop, not new work. Any later comment lets
  the claim through.
- **Per-issue daily budget.** The relay's `comment` kind, finding folds,
  claim marks and release markers (including normal relay task completions)
  share a cap of 5 comments per issue per rolling 24h per
  hub process (`HIVE_ISSUE_COMMENT_BUDGET_PER_DAY`; 0 disables). A suppressed
  comment is logged (`per-issue bot comment budget reached`); a relay comment
  over budget is denied rather than retried, and a fold over budget still
  folds (the result is `consolidated: true`) but leaves no comment that day.
  A suppressed release marker leaves the original claim comment unchanged;
  this hive uses its authoritative ledger to reject its own stale claim marker,
  while other hives may still read the hold until its `until=` expires.
  Reviewer and operator-driven comments are not budgeted.

## Where things live

| Path | What |
| --- | --- |
| `/var/run/hive-metrics/issue-requests` | request files the watcher consumes |
| `/var/run/hive/uid-map.json` | UID → agent-name map, used for a nicer log line |

The UID map is **informational only** here. The watcher re-derives ownership
from the file's UID regardless.

## Related

- [`hive-open-pr`](hive-open-pr.md) — the equivalent relay for opening a PR;
  same request-file mechanism and authorship model
- [`hive-merge`](hive-merge.md) — the equivalent relay for merging a PR
- [Security threat model](security-threat-model.md) — forge resistance and the
  UID-ownership anchor
- [Agent configuration](agent-configuration.md) — ACMM levels and the
  `CanCreateIssues` gate that governs whether an agent may create issues,
  comment, or claim at all
- [Audit log](audit-log.md) — issue creation, comments, and claims are
  recorded there with the requesting agent
