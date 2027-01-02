# `hive-merge` — merge a PR as the App bot

`bin/hive-merge.sh` is how an agent merges a pull request. Agents call it
**instead of the GitHub MCP `merge_pull_request` tool** (or a GraphQL
`mergePullRequest` mutation). GitHub rejects that mutation for App
installation tokens with "Resource not accessible by integration" even when
the token holds `contents:write` + `pull_requests:write`. The hive merges the
PR over REST with the App token instead, which succeeds — so the merge is
authored by the App bot (`<slug>[bot]`) and uses the transport that actually
works for an App token.

It does not merge the PR itself. It writes a request file that the hive's
merge-request watcher picks up and acts on.

## Why it exists

Two reasons.

**Transport.** The MCP/GraphQL merge path is rejected outright for App
installation tokens. Routing through the hive's REST-based merge path is not
optional convenience — it's the only path that works.

**Authorization + forge resistance.** The script runs **as the agent**, in
that agent's tmux session under that agent's UID, so the request file it
writes is owned by that UID. The watcher re-derives the requesting agent from
the **file's owner**, not from anything written inside the file. `hive-merge`
**adds no privilege**: the watcher enforces the same per-agent forge-resistance
check and a `CanMerge` ACMM gate (`AuthorizeMerge`) that a direct merge would
need — an agent whose mode allows opening PRs but not merging them still
cannot merge through this path.

Auto-merge is effective only at the L6 level in force for the repository: the
hive's level, which a `project.repo_policies[].acmm_level` override can only
lower (#28676). Below that level, stored per-repo values resolve
to off; at L6, `project.repo_policies[].auto_merge: false` is also enforced
here. A repo with that switch off may still receive Hive-opened PRs, but the
relay refuses to merge them and reports that auto-merge is disabled for the
repository. The same repo policy is enforced by the App self-merge sweep and by
the proxy's direct REST/GraphQL merge denial path, so agents cannot bypass it
by calling GitHub directly. The relay and the proxy read the switch from the
hive's running configuration on every merge request, and each merge lane reads
it when it reaches the repository. Switching off from the dashboard or the
admin MCP stops each lane at the next repository it reaches; a lane already
working through that repository's pull requests can finish them. Switching on
takes effect in the governor's sweep once the save is published to it: when
the save returns, or by the end of the governor cycle running at the time. The
merge lanes still evaluate such a repo's PRs in an observe-only mode that records a
stage (090 *auto-merge off*) and writes nothing else.

On top of `AuthorizeMerge`, the watcher's authorizer is wrapped with a second,
target-specific check (the F4 target-binding, CWE-863) before any merge is
attempted:

- the request must carry a non-empty `expect_sha` — an empty expected SHA
  would mean "merge whatever HEAD is now," which is a TOCTOU hole: a commit
  pushed after the PR was judged eligible could get merged unseen;
- the `(repo, number)` pair must currently appear in the governor's
  merge-eligible list **at that exact head SHA** — so an agent cannot request
  landing an arbitrary reachable PR (including its own) merely because its
  checks happen to be green; it must be a PR the hive's governor already
  deemed eligible, at the commit it reviewed.

Both the agent/UID/`CanMerge` check and this target-binding check must pass
before the merge is attempted.

**A pull request on hold is refused, on every merge path.** Right before the
merge call the hive reads the labels from GitHub once more and refuses `hold`,
`do-not-merge`, any `do-not-merge/*`, this hive's own `hive-pause/<id>` and its
gate labels, whoever asked and whatever was decided before the label came: the
sweeps, the merge trains, the serialized lane, this relay, a forge adapter and
the dashboard's merge buttons (a person who merges there may do so past
`ready-for-review` and `decision-needed`, which wait for exactly that look).
A refused request ends; ask again once the label is off
([#28402](https://github.com/hivecommons/hive/issues/28402)).

**A pull request parked on a person is refused.** The watcher reads the PR's
live labels and refuses the request while it wears `needs-human`,
`stage/085-needs-decision` or `stage/045-needs-decision`, whoever authored it
and however green it is. The refusal is terminal: nothing is retried and no
branch update is pushed. A person releases the park by lifting the label,
directly or through the [maintainer commands](maintainer-commands.md), and a
new request is then judged as usual. A `needs-human` PR is also left out of
the merge-eligible list; a red or conflicting one is still reported as such,
so that its author can repair it
([#27116](https://github.com/hivecommons/hive/issues/27116)).

**The hive does not force-merge.** GitHub still enforces whatever write
permissions, branch protection, rulesets, required reviews, allowed merge
methods, and required checks apply to the App token. A PR GitHub refuses fails
here, and the result file records why.

**The hive verifies CI itself, and absent is not passing.** Before any merge is
attempted the watcher requires *positive* CI confirmation on the pinned head SHA
(#6173). This gate applies equally to protected and unprotected base branches:
a red PR, or one whose workflows all died at startup with zero jobs (and
therefore zero check runs and an empty status rollup), does not merge merely
because GitHub branch protection is absent. The watcher computes its own
verdict:

- **green** - at least one commit status or check run exists on the SHA, every
  gating one has succeeded (`neutral`/`skipped` count as success, the
  non-required ignore list still applies), every config-declared required
  check has reported, and no workflow run on the SHA failed without producing
  a job. The merge proceeds.
- **pending** - a gating check is still queued/in progress, a required check
  has not been created yet, or a workflow run is in flight without a job. The
  request is parked (`ci_waits` in the result file, no attempt consumed) and
  re-evaluated with a per-PR+SHA backoff: every tick (10 s) for the first
  minute, then once a minute, then every five minutes. After
  `mergeRequestMaxCIWaits` polls or one hour pending, whichever comes first,
  the wait becomes a failed attempt.
- **never-created** - a required check has no status or check run on the
  head, nothing else on the head (statuses, check runs of any kind, workflow
  runs) is queued or in progress, and the head is older than 30 minutes
  (`mergeCIMissingRequiredGrace`). The check will never appear, typically
  because the PR was opened with a token that cannot trigger workflows. The
  request is quarantined (`.exhausted`) on the first such verdict, an operator
  alert is raised, and the fix loop is **not** re-engaged: no code push can
  create the check.
- **red** - a gating check failed, or a workflow run concluded failure with
  zero jobs. Refused; counts as a failed attempt and, at the retry limit, is
  classified and re-engaged into the fix loop like a branch-protection
  refusal.
- **unverified** - zero statuses, zero check runs, zero workflow runs. GitHub
  has no verdict, so neither does the hive. Refused; quarantined at the retry
  limit with the reason in the result file. Repos with genuinely no CI (docs-
  only, config-only) can be opted out per-repo with `auto_merge.no_ci_ok`
  (#6281): listing the repo (`owner/repo` or bare name) downgrades this — and
  ONLY this — verdict to green. Red and pending are never downgraded, and the
  default stays refuse.

An API error while gathering that evidence is a failed attempt, never a pass.

**A merge-queue-required refusal is terminal on the first attempt.** When the
merge call itself (`PUT /pulls/{n}/merge`) answers `405 Changes must be made
through the merge queue`, the base branch's ruleset forbids direct merges and no
retry, code push or re-engaged fix loop can change that. The request is
quarantined (`.exhausted`) for that head immediately, without consuming the
retry budget or re-engaging the fix loop; the result file records `repo requires
merge queue; direct merge not possible — enqueue via merge queue or merge by
hand` followed by GitHub's message, and the watcher logs it once per head at
INFO with `base` and `native_queue_opted_in`. On a repo opted into
`auto_merge.native_merge_queue` (see the
[operator reference](operator-reference/README.md)), for a base its `bases`
allow-list admits, the auto-merge lanes enqueue the PR themselves, so nothing
else happens. On any other repo it also raises the
"Merge blocked" operator alert, which suggests opting the repo in, enqueuing the
PR on GitHub or merging it by hand. A new head SHA starts fresh like any other
exhausted request.

**A PR already in GitHub's merge queue is a satisfied request, not a failure.**
When the merge call answers `405 Pull Request is in the merge queue.`, the PR
already has a merge queue entry and GitHub merges it when the queue's checks
pass. The watcher writes `"ok": true, "queued": true` with a `note` saying so
(no `sha`, because nothing has merged yet), removes the request file and its
per-PR wait state as after a merge, and logs it once at INFO. No attempt is
counted, nothing is set aside as `.exhausted`, the fix loop is not re-engaged
and no operator alert is raised. If the PR later leaves the queue unmerged, a
new `hive-merge` request is handled like any other.

**Wait state survives restarts and re-requests.** The attempt count, `ci_waits`,
the pending-poll backoff and an "exhausted" record are kept per PR and head SHA
in `/data/merge-request-state.json` (the PVC), not only in the tmpfs result
files. A new `hive-merge` request for a PR whose previous request was exhausted
on the same head SHA is refused within 24 hours: the request is moved to
`.exhausted` and its result file repeats the recorded reason instead of starting
another poll cycle. Pushing a new commit (a new head SHA) starts fresh.

One carve-out: when the recorded reason is a CI-gate verdict (`ci gate: …`,
including the never-created quarantine above), a re-request re-evaluates the
gate once on the same head before refusing. If the gate is now green — a
cancelled or flaky check re-run green, or a gate false positive fixed since —
the exhausted record is cleared and the request proceeds; otherwise it is
refused with the recorded reason plus `re-evaluated: <fresh verdict>`. Re-running
the failing check green and re-requesting is therefore a valid recovery, and
the only one available for a fork PR whose head the hive cannot move (#17606).
Non-CI reasons (branch protection, merge queue, scope) still refuse outright.

**Fork PR workflow approval remains manual.** When a cross-repo pull request's
workflow runs conclude `action_required`, the watcher refuses the merge with a
reason that says the fork PR workflow runs are awaiting maintainer approval.
The operator alert links to the repository Actions settings and tells the owner
to approve the runs manually or relax "Approval for running fork pull request
workflows". The hive does not call GitHub's workflow-run approval API.
Two refinements (#13818): a held run whose workflow already has a successful
run on the same head under another event (a `GITHUB_TOKEN`-opened PR whose
opener dispatches the same workflows by `workflow_dispatch`) is listed as
ignored and does not block — the verdict is on the head through the twin's
check runs; and when the PR is not from a fork the reason says so, because
GitHub also holds `pull_request` runs for same-repo PRs opened by a bot token
and the approval setting may already be at its minimum.

"Merge blocked" operator alerts retire themselves. Besides clearing on the next
successful App merge in that repo, the watcher re-checks live alerts every
five minutes (`mergeAlertRevalidateInterval` in
`src/pkg/github/merge_failure_alert.go`): an alert is dropped once the blocked
PR is no longer open, and a fork-approval alert is dropped as soon as the PR
head has no workflow runs still `action_required` — i.e. the operator approved
them or relaxed the repo/org setting. A merge-queue-required alert is dropped
once the repo and the PR's base are opted into `auto_merge.native_merge_queue`, or once the base
branch's active rules, read successfully, no longer include a merge queue;
otherwise it stays until the PR is closed or merged. API errors keep the alert
in place.

**Unprotected base branches are allowed.** The watcher no longer makes a
separate branch-protection lookup and no longer refuses solely because the base
branch is unprotected. It merges into any protected or unprotected branch the
GitHub App can write, provided the hive's positive CI-evidence gate passes and
GitHub accepts the merge. The legacy `auto_merge.allow_unprotected_base` key is
accepted as a deprecated no-op so existing configs keep loading; it is no
longer needed.

**No-CI repositories require an explicit repo opt-in.** Repositories with no CI
by design can be listed under `auto_merge.no_ci_ok`. That opt-in only downgrades
the **unverified** verdict (zero statuses, zero check runs, zero workflow runs)
to green for that listed repo, and the watcher logs that
`auto_merge.no_ci_ok` enabled it. Any non-zero failing CI evidence still
refuses, and pending evidence still waits.

**Paths a person must merge.** `auto_merge.human_merge_paths` is a per-repo map
of `owner/repo` to glob patterns (same syntax as `intent.guardrail_path_patterns`),
unset by default. When a merge request touches a listed path, `hive-merge`
refuses it, adds the `needs-owner-merge` label, and posts one
`<!-- hive-human-merge-path -->` comment naming the path(s); a person must
merge it. The same key guards the automerge sweep lanes whatever the intent
tier. If the changed-file list for a configured repo cannot be fetched
completely, the merge is withheld (fail closed). Owners can edit the map from
**Settings → Features → Auto-merge → Per-repository merge policy**, one
comma-separated pattern list per repo in `project.repos`. See
[operator-reference.md](operator-reference.md).

**Agents see the merge policy and who changed it.** When the dashboard is
running, every agent kick that names a repo carries a read-only `MERGE POLICY`
section for the repo it is scoped to and the repos of the items it lists (up
to 10). For each repo it shows the `human_merge_paths` patterns, whether
`human_merge_pin_only` is on (with its paths, kinds and trusted authors), and the `required_checks`
that apply: the repo's own `auto_merge.repos` override or the hive-wide list.
Each line says when that setting was last changed and by whom, read from the
`config_auto_merge` audit entries (see
[audit-log.md](audit-log.md#merge-settings-saves-config_auto_merge)). Hand
edits to `hive.yaml` and saves made before this recording existed show as "no
recorded change". A per-repo `auto_merge.repos` `required_checks` override is
set only in `hive.yaml`, so its line says its history is not recorded. "Whom"
is the saver's `dashboard.authorized_user_names` display name, else their
login. A login that looks like an email (an OAuth proxy's `X-Hive-User`) shows
as `unknown`, because agents quote this line on public GitHub. Agents
cannot change these settings. Every lane's `stage/045-needs-decision` rule
tells the agent to check this section before it recommends a merge-policy
change. If an owner changed the setting recently, the agent treats it as
deliberate and recommends bringing the repo's docs, CI or audit in line
instead. This rule came from Danathar/goodreads-mcp#488, where the scanner
recommended re-adding paths the owner had removed on purpose.

**The label is not a hold.** The rule applied `hold` until it was found to
freeze the PR's fixer: a held PR leaves the actionable list, so it got no CI
repair, no fix kick for a reviewer's or owner's change request, and no base
refresh, while the merge it was meant to stop was already refused by the file
check (Danathar/goodreads-mcp#466, #469). The hive never applies `hold` itself
([#18468](https://github.com/hivecommons/hive/issues/18468)); a `hold` a person
adds still means hands-off. So the rule now applies `needs-owner-merge`, the
default `auto_merge.human_merge_labels` label:

- **Only a person merges.** Every merge lane, the merge train and the relay
  refuse the PR on its changed files at every head, label or not; the label
  also makes every lane skip the PR early, makes the serialized lane's front
  leave (as a hold does, rather than wait for the front timeout), and routes
  it to `090-ready-for-human-merge` under the human-merge-path rule. The merge
  classifier applies the same label and title rule, so the PR's dashboard merge
  verdict is a hand merge (`hand_merge_required`, the Overview card's Merge by
  hand) and it stays out of `merge-eligible.json`, a trusted bot's PR included.
  The label name is fixed: an operator who drops it from `auto_merge.human_merge_labels` only
  loses that early skip (the lanes then reach the file check on every pass).
- **Agents keep working on it.** The PR stays in the actionable list: CI
  repair and `FIX-BEFORE-NEW` pick it up when it is red, the base refreshes
  for a stale red or a missing required check run, the reviewer swarm
  reviews it, and a trusted maintainer's *changes
  requested* review on its head is handed to the fixer even though the lane
  stops on the label.
- **A change request survives the hive's own base merge.** GitHub binds a
  *changes requested* review to the commit it was left on. When the head
  moved only because the hive merged the base branch into it, the review
  still stands for the new head (it follows the head across every such
  merge) and the fixer is kicked for it with the review's text. "The hive
  merged" is either the App's GitHub-verified update-branch merge, or a
  push by one of the hive's own agents of a merge commit GitHub links to
  the App or to `project.ai_author`, signed or not. GitHub links an agent's
  commits to the App when `github.app_authored_prs` is on (the default).
  With it off, an agent may commit under an email GitHub links to no
  account; such a merge is not recognised and the review ends as before
  (the safe direction). Either way the
  merge's parents must be the reviewed head and the base branch's
  merge-base. The PR's diff is not compared: an agent's merge that
  resolved conflicts, and so changed the PR's hunks, still keeps the
  review in force, because resolving a conflict is not an answer to the
  review. A fix already kicked for the same request and not yet recorded
  as an attempt is not kicked again; once its attempt is recorded, the
  carried head is planned under the ordinary rules, and after
  `MaxReEngagements` (6) fix attempts on the PR it parks for a person
  instead. The hive logs
  `human change request carried over the hive's base merge` once. A content
  commit, a rebase, a merge of anything but the base, or a merge by a
  person or another bot does not carry it. Otherwise the carried request
  lasts until the reviewer approves the head or a real fix is pushed, as
  on any head. A fix that rides inside a merge commit does not end it, so
  fixers push the requested changes as their own commits; a merge of the
  base that only resolves conflicts keeps the review open. Carrying it only
  ever keeps a hold: the PR stays at the
  author's fixing stage and nothing merges it. GitHub attributes a commit
  by its email, which anyone can copy, so the agent's merge is enough to
  keep a change request but never to carry a recorded decision (a
  `/hive decision` or a dashboard Approve) or the workflow approval fence:
  those still need the App's GitHub-verified merge with the PR's diff
  unchanged.
- **Upgrading.** A boot migration swaps, once, a `hold` the rule applied
  earlier for `needs-owner-merge`, and comments
  `<!-- hive:hold-relabel-human-merge-path -->`. It acts only when the App's
  notice from the `hold` days is on the PR, every `hold` event on the PR is
  the App's, and nothing else holds it. On a hive without a `hive_id` the
  dashboard Hold button and the admin MCP hold also write `hold` as the App,
  so there the history must be the rule's single, never-removed `hold`; a
  lifted and re-applied `hold` may be a person's and stays. When the PR's
  current head no longer touches a listed path, the migration lifts the
  `hold` instead, with the stale lift's
  `<!-- hive:human-merge-path-lift <sha> -->` notice, and adds no label (a
  head that already has a lift notice keeps its `hold`). A
  `hold` a person set or touched through GitHub is never changed. Until the
  migration reaches it, such a `hold` still reads as the human-merge-path
  rule (a person's merge), as before.
- **A held PR stays held.** When a person's `hold` keeps a red PR out of the
  CI repair queue, the hive logs `fix candidate skipped: the PR is held` once
  per PR and head.

**Pin-only policy (enforced by the automerge sweep, `/approve`, and relay).**

`auto_merge.human_merge_pin_only` provides the schema and conservative diff
classifier for #16242 / #16262. **The automerge sweep lanes and `/approve`
(#16266) and the `hive-merge` relay (#16265) enforce it.** The native merge
queue is entered only after a lane's human-merge-path gate, so queued PRs inherit the exception. A sweep lane
does not refuse or label a PR on its human-merge-path matches when the repo has an enabled
entry, the PR author is in `trusted_authors` (case-insensitive login match),
GitHub's reported changed-file count is present and equals the fetched list,
the classifier accepts the diff, and every commit behind the head is a
trusted author's: the PR's commit list must end at the current head and each
commit must have an author login in `trusted_authors`, a committer login that
is either GitHub's own `web-flow` or in `trusted_authors`, **and** a signature
GitHub reports as verified. The PR author login only records who opened the
PR; any principal with write access can push onto that branch afterwards, and
a locally crafted commit can carry a bot's author email. GitHub verifies a
signature against the committer's email only, so a verified signature proves
the committer, not the author; a write-access principal with their own signing
key could otherwise sign a commit authored as a bot. Requiring the committer to
be `web-flow` (GitHub created and signed the commit, so GitHub set its author)
or a trusted login (a human trusted author signing locally) is what ties the
commit to the listed identity, since a spoofed committer email is not on the
signer's account and fails verification. Dependabot and Renovate commits are
web-flow committed and signed; a human trusted author must commit and sign as
themselves. A commit list that cannot be fetched, is empty, is longer than
GitHub serves, or does not end at the head holds the PR. Finally every new
`action-sha` pin must be anchored in its upstream action repository, because
GitHub resolves a `uses:` SHA across the whole fork network: with a
`# vX[.Y[.Z]]` comment, the upstream `tags/vX…` ref (annotated tags
dereferenced) must point at exactly the new SHA; without one, the new SHA must
be an ancestor of the upstream default branch. A 404, mismatch, rate limit or
any other API error holds the PR. Image digests are content-addressed and need
no such check. The diff check reuses the file list the
path gate already fetches, so a PR the classifier refuses costs no extra API
call; the commit list and upstream refs are read only once the diff qualifies. A repo without an
enabled entry behaves exactly as before. `/hive approve` applies the same check, so its
reply never contradicts the lane. Any other outcome leaves the PR to a person
as before. The exception is also checked again on a labelled PR's later head.
Every lane skips a PR that carries `needs-owner-merge` (an
`auto_merge.human_merge_labels` label) before it reaches the human-merge-path
gate, so without this a pin bump the gate labelled (for example because the
upstream floating tag moved before the bot's head caught up) stayed a
person's merge after the bot pushed a head that qualifies
([projectbluefin/bluefin-bling#197](https://github.com/projectbluefin/bluefin-bling/pull/197)).
The stage-label pass now runs the same check, on the same complete
changed-file list and matches, when the label is the hive's own (the App
applied it last and its human-merge-path notice is on the PR), the current
head still touches a listed path, the repository has an enabled exception,
and the label was put on an earlier head. When the current head qualifies it
removes `needs-owner-merge` and posts one
`<!-- hive:human-merge-path-lift <sha> -->` notice saying the head qualifies
for the pin-only exception; the lane then checks the exception again before
it merges. The lift goes through the shared release API described below
(the App's single, unedited, head-stamped notice for an older head, no lift
notice yet for the current head, and a label history in which only the App
ever added or removed `needs-owner-merge`), re-reads the head before the
write, and is write-back kind `human_merge_path_release`. The head the
gate's first notice names is never lifted this way.

When the lane's gate re-checks a lifted head and fails it (the tag moved
again, or an API error), it puts the label back without a second notice, so
the hive takes the newest lift notice's head to be the one re-labelled. That
head keeps its label: neither the pass nor the release API lifts a head that
already has a lift notice. The bot's next head is judged again and lifted
once more when it qualifies. If the bot pushes between a lift and the
lane's next pass, the gate re-labels a head that has no lift notice yet, and
that head is judged and may be lifted once; the lane checks the exception
again before it merges either way. These cycles are accepted on every hive:
only the gate, and the boot migration that swaps its old `hold`, write
`needs-owner-merge` as the App (the dashboard Hold button and the admin MCP
hold write `hold` or `hive-pause/<hive-id>`, and agents cannot set or lift
the label through the label relay), so the `hive_id` condition the `hold`
days needed is gone for the label. A label a person set,
removed or added at any point, and a PR with another hold source, stay for a
person; a `hold` is never removed. A head that fails the exception is logged
at info once, not on every pass. A repository without an enabled exception
behaves as before.
Do not remove `human_merge_paths` or manually clear the
label to simulate this feature. The YAML example, per-field contract and seed
reload instructions live in the
[operator reference](operator-reference/README.md#human-merge-pin-only-rollout);
this section covers only the grammar and restrictions of the classifier.

Repository keys are case-insensitive; duplicate normalized keys are rejected.
Absent/disabled entries have no effect. Enabled entries require nonempty paths,
kinds and trusted authors; unknown kinds are rejected, including when disabled.
The classifier accepts only existing modified files in both the actual guarded
path matches and exception paths, and checks **all** files in the PR: callers
pass the full changed-file list, so a pin bump that also edits any unguarded
file — including a changelog fragment or documentation — is not pin-only and
stays held for a person (#16326). Bump tooling that adds such files must open
them in a separate PR. Every
changed line must be a paired pin replacement. Supported forms are unquoted
`uses: owner/repo[/path]@<40-hex>` (an existing simple `# vN[.N[.N]]`
comment may change within its major version), `FROM image@sha256:<64-hex>` /
`image: image@sha256:...`, and literal `version: 1.2.3` /
`ARG TOOL_VERSION=1.2.3` updates within the same major version. Other syntax,
missing patches, line-count mismatches, added/renamed files, owner files,
permission/credential/signing text and non-pin edits fail closed.

**A short note after the version comment is allowed when it does not
change.** Renovate keeps any text after a pin's version comment when it
rewrites the pin, so a workflow that annotates a pin, such as
`uses: taiki-e/install-action@<sha> # v2.90.7 (just)` or a linter suppression
like `uses: owner/repo@<sha> # v1 # zizmor: ignore[ref-version-mismatch]`,
would otherwise make every later bump of that line a person's merge
([projectbluefin/dakota-iso#400](https://github.com/projectbluefin/dakota-iso/pull/400)).
On a `uses:` line and on an `action-sha-ref` line (below), the version
comment may be followed by whitespace and a note of at most 80 printable
ASCII characters, with no backtick and no `$` (so no `${{ }}` expression).
The note must be byte-identical on the removed and the added line and must
follow a `# vN[.N[.N]]` comment set off by whitespace. A note that changes,
appears or disappears, a note without a version comment, a longer note and a
note holding one of the refused words keep the pull request a person's
merge. The note is never part of the version: the upstream tag check
resolves `tags/v2.90.7`, not the note, and the major-version rule below
compares the versions alone.

**A major version change is not a pin.** The major version is the first number
of the version, after an optional leading `v`. When the version comment of a
`uses:` line (or of an `action-sha-ref` line, below) moves to another major
version, up or down, the pair is refused: `# v4` → `# v7` is an upgrade even
when only the commit and the comment change. So is `version: 1.2.3` →
`version: 2.0.0`, with or without a leading `v`. The same major version is
still a pin (`# v4` → `# v4.2.0`, `# v4.1.2` → `# v4.2.0`,
`version: 1.2.3` → `version: 1.9.0`), and a `uses:` line without a version
comment on either side is judged as before: it carries no version to compare,
so a commit move across major versions there is not detected (only the
upstream-ancestry check applies). Such a pull request is held like
any other non-pin change, and the reason the hive logs names both versions,
for example `.github/workflows/build.yml: major version change v4 -> v7 is
not a pin`. Before this rule, Renovate's `actions/checkout` and
`actions/upload-artifact` v4 → v7 bumps were merged as pins
([projectbluefin/dakota-iso#337](https://github.com/projectbluefin/dakota-iso/pull/337),
[#342](https://github.com/projectbluefin/dakota-iso/pull/342)).

**Bare SHA lines that follow a `uses:` pin (`action-sha-ref`).** A workflow
that pins a reusable workflow by commit often passes the same commit on as an
input, so the code that workflow checks out is the code it was written for:

```yaml
jobs:
  test:
    uses: some-org/shared/.github/workflows/test.yml@<sha> # v1
    with:
      test_ref: <sha> # v1
```

The same commit may also be an input in another workflow file that has no
`uses:` change of its own, for example a release workflow that holds
`gate_test_ref: <sha> # v1`. A dependency bot bumps all three lines in one
pull request. Only the `uses:` line is an `action-sha` pin, so without this
kind the other two lines make the whole pull request a person's merge.

The kind `action-sha-ref` is off unless an exception lists it in `kinds`.
With it, a changed line is accepted as a companion of a `uses:` pin when all
of these hold:

- Both the removed and the added line are a plain `key: <40-hex>` line: an
  unquoted mapping key (letters, digits, `_`, `-`), one space, the commit and
  nothing else except an optional `# vN[.N[.N]]` comment set off by
  whitespace, which may carry the same short unchanged note as a `uses:`
  line (above). A list item (`- key:`), a quoted value, a short SHA or any
  other text does not qualify.
- The key and its indentation are byte-identical on both lines.
- As for `action-sha`, an existing version comment may change within its
  major version, but a comment may not appear or disappear. A comment that
  moves to another major version refuses the line even when a `uses:` pin
  in the pull request carries the same commit move.
- Neither line holds one of the words the classifier refuses everywhere
  (`with:`, `env`, `secrets.`, `permissions`, signing and credential words).
- The commit really changes, and its old and new value (compared without
  regard to letter case) are exactly the old and new commit of an `action-sha`
  replacement accepted in the same pull request, in any file the exception
  covers. The old commit of one pin with the new commit of another does not
  match.

A bare SHA line that no `uses:` bump in the pull request vouches for keeps
the whole pull request a person's merge, with the reason `<file>: bare SHA
line with no matching uses: pin`. So the kind admits nothing by itself: it needs
`action-sha` in the same `kinds` list and a matching `uses:` bump in the same
pull request. An exception that lists `action-sha-ref` without `action-sha`
accepts no `uses:` pin, so every bare SHA line is refused. The existing kinds
are tried first, and a line they accept is never treated as a companion.

A companion adds nothing to verify. Its commit is the `uses:` pin's commit,
and that pin goes through every check above: the pull request is admitted
only when the upstream tag or default branch anchors that commit. The hive
does not read what the key feeds; the line is tied to the pin because it held
the pin's old commit and now holds its new one.

This classifier proves **syntax only**, not authenticated identity, exact-head
binding, file-list completeness, semantic interpretation or review of upstream
references. The sweep supplies the author (GitHub's PR author login), the
verified-commit provenance of the head, file-list completeness and the
upstream anchoring of each action SHA itself (#16399). The relay applies
the same checks through `Client.SetHumanMergePinOnly` (#16265) and additionally
requires a nonempty requested head SHA matching the PR head before and after
fetching files;
attribution and safe hold release are tracked in #16269. None of the
schema or classifier APIs grants permission to merge or clears a hold. Native
required checks and producer bindings, freshness, current reviews, substantive
objections, unrelated holds and configured soak must remain independent gates.

Owners set the key from **Settings → Features → Auto-merge → Pin bumps that
skip the hand merge**, through `human_merge_pin_only` on `PUT`/`PATCH
/api/config/auto-merge`, or with the admin MCP operation `auto_merge.update`;
it applies without a restart. It can also be staged in the controller's
configured `hive.yaml` seed, not in the image repository (reload behaviour is
documented in the operator reference linked above). On an image that contains #16266 and #16265, reloading the seed
enables the sweep, `/approve`, and `hive-merge` relay exception at once. Non-GitHub
forge relays retain the existing fail-closed human-merge-path policy.

There is **no minimum deployable version enabling this lane yet**. Utah rollout
and current-head positive/negative deployment evidence remain tracked by
projectbluefin/utah#1082 and #16242; projectbluefin/utah#1068 is not pre-authorized.

**Pin-only exception rollout (#16242).** The opt-in key is
`auto_merge.human_merge_pin_only`; see the
[operator reference](operator-reference/README.md#human-merge-pin-only-rollout)
for its configuration and deployment prerequisites. The schema/classifier
(#16262), relay admission (#16265), and sweep admission (#16266) are
separate, landed changes: this attribution change alone does **not** enable the exception.
New human-merge-path comments retain `<!-- hive-human-merge-path -->` and
append `<!-- hive-human-merge-path-head: <40-character SHA> -->` only when
Hive observes that exact head without a pre-existing `needs-owner-merge`
label. Legacy comments and pre-existing labels are not retroactively
attributed.

The shared release API requires a later, qualifying exact head, the configured
App identity, an unedited App marker, and complete label-event history proving
an App-applied `needs-owner-merge` immediately before the notice (or, for a
label the boot migration swapped in for an old `hold`, immediately before the
App's single migration comment), every later removal and application the
App's, and an application as the latest transition. A label a person removed
or added, ambiguous history, and timeline errors keep the label. A head with
a lift notice is refused. Lift and re-label cycles are accepted on every
hive. Callers must supply their live write-back decision (a missing or
refusing one leaves the label intact) and call it only after pin-only
qualification. The
stage-label pass is the caller: it qualifies the current head with the lanes'
own check and decides the write with `human_merge_path_release` (see above).
This is not an authorization to clear labels manually. Required checks and
their producer bindings, strict freshness, current reviews and substantive
objections, holds, and configured soak remain mandatory. Neither a
pin-looking diff nor this API authorizes a merge.

**Contributor PRs are held to the contributor-lane policy.** A merge request
for a PR whose author is not the hive App, a configured trusted bot, or a
trusted-author role is evaluated against the same `auto_merge.contributor_lane`
gates the sweep applies — verified claim tier within `require_tiers`, the
contributor `soak`, `min_head_age`, reviewer verdict, control labels (`hold`,
sentinel alert, parked-on-decision), human-merge paths and head-SHA pinning —
before `hive-merge` merges it. A refusal is terminal for that request (`.denied`),
names the failing gate in the result the agent sees (for example
`contributor-lane:claim-tier-untrusted (author tier "untrusted", require_tiers
merger, trusted)` or `contributor-lane:soaking, 27m0s remaining`), and is audited
as `merge_request_refused`. An agent cannot use the relay to land a contributor
PR the lane would not merge; the lane still merges it on its own tick once the
gates clear. PRs by the hive App, a trusted bot or a trusted author keep the relay's
existing checks, plus the sweep's linked-issue gate,
the workflow-file fence (`contributor-lane:workflow-path` until an owner approves
the current head) and `auto_merge.decision_gate`: while an issue the PR closes is parked or on hold, or
the head owes a decision on a credential path, a sentinel alert or an ADOPTERS
file, the request is refused with that reason, whether or not the PR wears a
stage label yet, and the PR leaves `merge-eligible.json`. An issue or file list that cannot be read is
retried and never merged on. Where `auto_merge.require_current_base` is on, a
head that does not contain the current base is refused as `behind`. The sweep
updates that branch where it can and merges it once CI passes on the new head;
a branch it cannot update (Renovate, or a fork without maintainer edits) waits
for its bot or author, or merges as tested on a repo gated only by the default.
The relay skips this check when the lane that would refresh the PR is not
running or the repo's auto-merge is off, and counts a head as current where the
sweep does (for example a head behind only by changelog-only or disjoint base
moves, or a merge-train member). A PR that passes every other merge gate but
that the relay refuses for a reason no Hive lane will clear leaves
`merge-eligible.json`, and its dashboard merge verdict
is a hand merge (`hand_merge_required`, the Overview card's Merge by hand),
whether or not the repo's auto-merge is on; the merge itself is still a
person's. Those reasons are a trust or admission reason, which is also listed
under `needs_maintainer_merge`, and the lane switched off
(`contributor-lane:disabled`) or scoped to other repos
(`contributor-lane:repo-not-allowed`), or a diff fence the lane never lifts by
itself (`contributor-lane:workflow-path`, which only a person's approval of the
head or merge clears, and `contributor-lane:tests-removed`), which are not. A
soak, a head too new or a missing reviewer verdict clears by itself and is not
a hand merge.

**Actionable merge failures alert the operator.** Failures that require an
operator configuration change raise one dashboard system alert per repo+reason,
not one per PR or retry tick. The alert text names the fix: install/grant the
App Contents and Pull requests write permissions, adjust review/ruleset bypass
or approve the PR, make a missing required check report, or enable/use an
allowed merge method. Conflicts re-engage the fix loop instead of alerting, and
rate limits are treated as transient. Each aggregate banner retains every
originating PR; a successful merge or confirmed PR closure resolves only that
PR's blocker, not another PR's head-specific alert with the same reason.
Successful App merges still retire repository write-permission alerts and
disallowed-method alerts when the successful merge used that same method.
Method alerts also retire when a repository read positively confirms the
originally refused method is now enabled. A different method's success cannot
prove squash/rebase/merge settings, and unknown methods or failed reads retain
the banner. Reviews, absent CI and approval-held runs remain PR/head-specific;
another PR's successful merge does not prove those blockers resolved.

The existing five-minute alert revalidation also retires a missing-required-check
banner when every named check succeeds on the PR's exact current head. Check-run
success, neutral and skipped conclusions follow the existing CI policy; commit
statuses must succeed. Readable protection metadata binds checks to the required
App when specified. The observer completes bounded pagination, rejects older-head
evidence and re-reads the PR head/base before retiring the originating blocker.
API errors, incomplete evidence, unknown protection metadata and pending/failed
checks retain the alert. Concurrent refusals replace the observation token and
cannot be cleared by an older observation. This changes only alert freshness:
all CI, review, protection and merge gates remain authoritative and unchanged.

```yaml
auto_merge:
  no_ci_ok:
    - your-org/docs-only-repo
```

<a id="owner-approval-releases-the-human-merge-path-hold"></a>

### Owner approval releases the human-merge-path label

`auto_merge.human_merge_owner_approval` is an opt-in list of `owner/repo`
names, empty by default. A repository not listed keeps the rule above: a pull
request touching one of its `human_merge_paths` gets `needs-owner-merge` and a
person merges it. In a listed repository a trusted merger's explicit approval
of the pull request's current head releases that label instead, and the merge
lanes merge the pull request once every other gate passes. CI, required
checks, freshness, soak, review verdicts, holds and the sentinel all still
apply: the approval is not a merge override. (The rule applied `hold` before.)

- **What counts as approval.** A trusted merger's GitHub **Approve** review
  on the current head, a `/hive decision approve` reply (typed on the PR or
  sent from the dashboard), or a `/hive approve` reply posted after the hive
  first saw the head. These are the workflow-path fence's approvals plus
  `/hive approve`; an edited comment never counts, and someone who is not a
  trusted merger cannot approve.
- **Not the author.** The pull request author's own approval never counts,
  whatever form it takes, so one account cannot stand in for the second
  person the rule exists to bring in.
- **Bound to the head.** A new push needs a new approval. The one exception
  is the fence's: an Approve review or dashboard approval carries over the
  hive's own update from the base branch when the PR's diff is unchanged.
- **What is released.** The stage-label pass removes only the
  `needs-owner-merge` the human-merge-path gate put on for this refusal,
  through the shared release API with its provenance checks: the App's
  single, unedited, head-stamped notice, and every application of the label
  the App's. A label a person added or re-added is never removed, a `hold` is
  never removed, and the label stays while another hold source keeps the PR
  (a person's `hold`, a pause, the reporter-trust gate). The release goes
  through the write-back gate (`human_merge_path_release`).
- **What is recorded.** One comment per head names who approved which head
  (`<!-- hive:human-merge-approval <sha> -->`), and the hive logs
  `owner approval released human-merge-path label`.
- **What `/hive approve` replies.** In a listed repository the reply says
  the label is released for the head and that the hive merges the PR when the
  other gates clear, or, when no approval of the current head is recorded
  yet, which approvals do it. In other repositories the reply is unchanged.
- **The PR's stage.** An unapproved head parks at `085` asking for the
  approval; an approved head goes on through the lanes like any other PR.

Owners set the list from **Settings → Features → Auto-merge → Per-repository
merge policy → Owner approval merges paths a person must merge**, through
`human_merge_owner_approval` on `PUT /api/config/auto-merge`, or with the
admin MCP operation `auto_merge.update`; it applies on the next sweep. A
repository outside `project.repos` is refused. The `hive-merge` relay path is
unchanged: it still refuses such a pull request.

### One human step at L5: approve and unhold

When the repository's level in force is ACMM L5, an agent PR carries the
level `hold`, and Hive cannot merge its own PRs below L6, so a person normally
removes `hold` and then separately merges or queues the PR.
`auto_merge.queue_on_approve_and_unhold` is a per-repo opt-in
(empty by default, so nothing changes until a repo is listed) that turns those
two steps into one (RFC #13617 Proposal 2, #13629).

For a listed repo whose level in force is exactly L5 — a hive running at L5,
or a repository held at L5 on a higher-level hive through
`project.repo_policies[].acmm_level` (#28676) — the queued sweep queues an
open agent PR when **one trusted merger** (a `merger` or `owner` in
`dashboard.authorized_users`) has both:

- submitted a GitHub **Approve** review whose commit is the PR's **current
  head**, and that is still their latest decisive review; and
- removed the level `hold` the App applied (the newest `hold` label event is
  that person's removal, and the App's level-hold notice is on the PR).

The order does not matter. Hive then calls the same path as the dashboard's
queue-auto-merge button, recording that merger as the queuer, and the queued
lane merges it on green CI with every existing gate.

Nothing else counts as consent: a comment or `/lgtm`, an approval of an older
head, removing the hold without approving, approving without removing the hold,
approval and removal by two different people, a bot, or anyone who is not a
trusted merger. A draft, a PR that is already queued, a PR with
`sentinel-alert`, or one that is held again does not queue. If a person removes
the queue label after Hive queued a head, Hive does not re-queue that head.

Unchanged: self-merge stays off below L6 (`SelfMergeMinACMMLevel`), the queued
lane still re-checks the head SHA before merging, the hold guard's "push after
review means re-review" rule still re-applies `hold` (and a new head needs a
new approval), Sentinel still blocks, and trust levels and the trusted-merger
definition are as before.

```yaml
auto_merge:
  queue_on_approve_and_unhold:
    - your-org/your-repo
```

### Self-merge review gate

Immediately before an automerge lane merges a PR — the self-authored sweep for
the App's own and trusted-bot PRs, and the trusted-author tier for a human's
(after the head SHA is re-verified) — it reads the swarm review verdict for that
head from the same `review-verdicts.json` the merge-eligible lane uses and
classifies it as `no-review-bundle`, `review-dispatch-disabled`,
`awaiting-review-approval`, `changes-requested:<perspectives>`,
`requires-human` or `approved`
([#12592](https://github.com/hivecommons/hive/issues/12592)). The class
follows the normalized **aggregate** verdict — the same one the contributor
lane and `stage/085-needs-decision` route on — so a `requires_human` head
reads as `requires-human` to the merge gate even when one perspective asked
for changes; the perspective list only names who asked. The mode is
`governor.review_gate.mode: off | shadow | enforce` (default `shadow`), raised
to `enforce` by `review.require_approval` and to at least `shadow` by
`review.shadow`; all three are re-read on every evaluation, so a config reload
takes effect without a restart.

**The gate judges the verdict that was recorded, not the one last aggregated.**
A verdict is written in two steps: the relay or the off-pod verdict route
stores one `review-report-*.json` per perspective at once, and the governor's
eval cycle later folds those reports into the aggregate in
`review-verdicts.json`. A gate that read only the aggregate held a fully
reviewed head as `no-review-bundle` (or `awaiting-review-approval`, when an
older incomplete aggregate existed) on every pass until that cycle ran: on
2026-12-22 a head with five approvals on file since 12:35:18 UTC was held at
12:42:00, 12:49:37 and 12:50:43 and merged at 13:01:43
([#26132](https://github.com/hivecommons/hive/issues/26132)). Before the gate
reads a head as one of those two outcomes it now checks the report directory
for a report on that head newer than the head's aggregate, runs the eval
cycle's own verdict refresh for that one PR when there is one, and reads the
artifact again. The refresh runs once per new report, so a head whose reports
do not change is not collected on every sweep. Two PRs are left to the eval
cycle: one the clanker-requested close policy is still deciding on, and one
the hive adopted in place (its fix cycle cap is scoped by the PR's author,
which the cycle knows). Settled outcomes (`approved`,
`changes-requested:<perspectives>`, `requires-human`) are never re-collected
by the gate.

**The last verdict starts a lane pass.** When the last verdict a head owes is
recorded, by a resident reviewer or through the off-pod route, the merge lanes
evaluate that one pull request about two seconds later. The pass runs beside
the regular passes instead of waiting for the one in flight, which takes
minutes when many pull requests are open. It applies every gate a regular pass
applies, and waits up to 30 seconds for a busy merge lock instead of dropping
the pull request. If it is missed, a regular pass picks the pull request up as
before. The log line is `automerge verdict pass complete`
([#28109](https://github.com/hivecommons/hive/issues/28109)).

The gate finds a head's aggregate with the lookup the review queue and the
reviewer lane use (`review.Artifact.AggregateFor`: newest aggregate for the
head, abbreviated and differently cased SHAs compared as the same head, then
the repository's short name). The lane withholds a head as `review_settled`
when that lookup finds a settled aggregate, so the gate can no longer call
the same head `no-review-bundle` while no reviewer is allowed to claim it.
Every engine that runs these lanes carries the gate, so `enforce` holds on all
of them. Before [#19421](https://github.com/hivecommons/hive/pull/19421) the
1-minute automerge job (the queued, trusted-author and contributor-lane sweeps
in `runAutoMergeSweepIfDue`) built its engine without it: that was a bug, and
its trusted-author passes merged heads an enforcing gate should have held.

- **shadow** (default): the merge proceeds as before; the evidence bundle for
  the head (started on the spot when none exists) records
  `shadow.review_gate` with `lane: self-merge` (the App's own PRs),
  `trusted-bot` or `trusted-author`, `would_have_held` and the reason, so the Evidence card's Shadow gates panel can show what the gate
  would have held.
- **enforce**: anything but `approved` holds the merge with reason
  `review-gate:<outcome>`; the PR is retried on a later sweep. A trusted
  merger's GitHub **Approve** review on the exact head outranks every
  non-approved swarm outcome — `requires-human`, `awaiting-review-approval`,
  `no-review-bundle` and `changes-requested:<perspectives>` alike: the person
  has read the reviewer's objection and decided the head lands as-is. The
  outcome becomes `human-approved` and the merge proceeds.
- **off**: no evaluation.

**`no-review-bundle` versus `review-dispatch-disabled`.** The headline rule
for an operator is: **if you enforce review, fan-out must be on — otherwise
nothing is ever reviewed and every green PR is held forever.**
`review.require_approval: true` now implies `review.fan_out`, and a warning
names both keys. `governor.review_gate.mode: enforce` does the same when a
reviewer agent is configured, so enforcement alone starts the producer; the
distinction is still worth knowing when reading the audit.
`no-review-bundle` means the head has no aggregate verdict while the planner
is dispatching reviewers; it is the normal "review still owed" state and it
ends when the verdict lands. `review-dispatch-disabled` means the planner is
not dispatching at all, so no verdict can ever arrive for this head; it holds
just like `no-review-bundle` but tells the operator the truth rather than
implying a review is on its way. Both are suspended by a trusted human
**Approve** on the exact head, and neither weakens
`changes-requested:<perspectives>` or `requires-human`.

A head the planner leaves waiting for a free reviewer is bounded: after
`review.stall_report_cycles` (default 6) consecutive cycles with every
eligible reviewer busy, and whenever dispatch is disabled while green PRs are
open in a repository with effective auto-merge enabled and a merge gate still
requires a verdict (`governor.review_gate.mode:
enforce`, or the contributor lane's `require_reviewer_verdict` with a reviewer
agent configured), the hive files one deduped self-report through the
fleet-report observation channel (one issue per cause and repository) and
closes it when the condition clears. The report names the knob that requires
the verdict; `review.fan_out` alone dispatches nothing, so the fix is
`review.require_approval: true` or turning that knob off. With review off and
no gate requiring a verdict nothing is held, so nothing is reported. The
reviewer lane's queue depth on `/api/status` counts
PRs at `stage/050-review-pending`, so a saturated reviewer reads as a backlog,
not as zero.

**A decision is head-scoped — except across the hive's own base refresh.**
A recorded operator decision (dashboard Approve, `/hive decision …`, a
hand-applied return label) names the exact head the person saw; a new head
is a new tree nobody has decided on, so the record is superseded and the
reviewer's `decision_requested` question stands again. The one head change
that does not supersede it is the hive's own `require_current_base` refresh:
a merge commit authored by the App, committed by GitHub (`web-flow`) or the
App and carrying a signature GitHub verified, whose parents are the decided
head and a commit on the base branch, and whose three-dot diff against the
base is file-for-file (name, status, blob, line counts, patch) identical to
the decided head's. One difference is allowed: when the base branch also
edited a file the PR modifies, away from the PR's hunks, that file's blob
differs but every hunk (context, added and removed lines, lengths, section
heading) is the same and only its line numbers moved; that still counts as
identical
([projectbluefin/utah-packages#924](https://github.com/projectbluefin/utah-packages/pull/924)).
A file under any `.github/` directory gets no such allowance: a workflow or
action file must read exactly as decided. An App login GitHub derived from an unsigned commit's
author email does not count, and a compare that lists GitHub's 300-file cap
cannot be verified, so neither carries
([#16860](https://github.com/hivecommons/hive/issues/16860)). Up to five such refreshes may stack before any gate reads
the PR: the carry walks the first-parent chain back from the new head and
every hop must itself pass the same check, so two App merge-from-base
commits in a row still carry while a content commit anywhere in the chain
does not ([#15766](https://github.com/hivecommons/hive/issues/15766)).
Before any gate reads the new head — the reviewer-verdict
stage route, the automerge review gate, operator admission and the hold
guard — the decision is re-recorded on it with `carried_from_head` naming
the original, and one INFO line `decision carried over base refresh` is
logged; the reviewer route then reads `decision_answered=true` instead of
parking the PR at `stage/085-needs-decision` a second time
([#15751](https://github.com/hivecommons/hive/issues/15751), seen on #15649). A content push,
a merge by anyone but the App, a rebase, a refresh whose diff differs, and
GitHub review approvals (which are never moved between heads) all keep the
record where it was. The answer for a (PR, head) pair is memoised, so the
check costs one commit read and two compares per new head.

Each evaluation writes one audit line, action `review_evaluated`, detail
`lane=<self-merge|trusted-bot|trusted-author> would_hold=<bool> reason=<code> enforce=<bool> head=<sha>`,
plus `human_approver=<login> overrode=<swarm outcome>` when a human's
approval cleared the gate, so the audit trail records who overrode what.
The gate covers every sweep lane because the swarm reviews every PR
regardless of author ([#12974](https://github.com/hivecommons/hive/issues/12974));
until then it covered the `self-authored` lane only, and a trusted human's PR
(hivecommons/hive#12966) could merge through the trusted-author tier with no
swarm verdict at all. The contributor lane has its own
`auto_merge.contributor_lane.require_reviewer_verdict` (default on). The merge
and the CI snapshot are recorded in the evidence bundle in every mode,
including when the bundle is created at merge time.

### Trusted bot authors

The self-authored automerge sweep merges the App's own open, CI-green PRs. It
also merges PRs from `auto_merge.trusted_bot_authors` through the identical
gates (required checks green, mergeable, no hold/exempt label, no review
verdict hold, intent tier, approval desk, head SHA re-verified at merge time).
The review verdict hold applies whatever `review.require_approval` says: while
the latest decisive review verdict on the PR is `requires_human` or `reject`,
the sweep skips it as `review-verdict-requires-human` /
`review-verdict-reject`. The hold belongs to the PR, not the head: a fix push
after the verdict does not clear it. It is released by a merge-eligible
`approve` verdict recorded after it (a fresh review of the new head), or by a
person (not a bot) who submits an approving review or replies `/hive approve`
on the PR after the verdict was first recorded (an artifact refresh does
not move that time); a plain comment does not release it. If the
reviews or comments cannot be listed the sweep fails closed
(`review-verdict-hold-evidence`). The default is
`dependabot[bot]` only; set an explicit empty list to keep the sweep App-only,
or add other dependency bots you trust. Each merge is recorded with
`lane=trusted-bot` so audits can tell it from `lane=self-authored`. Changing
ACMM level at runtime restarts the relay generation when the L6 self-merge gate
changes, so the sweep starts or stops under the new level immediately. A
promotion into L6 never auto-releases existing level-applied `hold` labels; use
`release_level_holds: true` on `PUT /api/packs/level` for a deliberate one-off
release. Hub, config-driven, and ordinary dashboard promotions leave those holds
for human removal. On a dashboard promotion into L6, Hive shows an informational
modal with the held App-authored PRs and per-repo auto-merge switches.
Switching to L6 turns auto-merge on for all active repositories; the owner can
then switch off repositories that should not participate before manually
removing `hold`.

```yaml
auto_merge:
  trusted_bot_authors:
    - dependabot[bot]
    - renovate[bot]
```

The same list is editable from the dashboard: **Settings → Features → Auto
merge → Trusted bot authors** shows a toggle per bot. Known dependency bots
(`dependabot`, `renovate`, `mergeraptor`, `pre-commit-ci`, `github-actions`)
are listed first, bots currently authoring open PRs in your repos are
discovered from the last scan and listed automatically, and any other login
can be typed in. Saving writes `auto_merge.trusted_bot_authors` in full;
turning every bot off writes an explicit empty list (App-only sweep). The
underlying endpoint is `GET/PUT /api/config/auto-merge` (owner-only), whose
response carries `bot_authors: [{login, source: known|discovered|custom,
trusted}]`.

The same section's **Per-repository merge policy** block edits
`auto_merge.require_current_base`, `auto_merge.squash_only` and
`auto_merge.human_merge_paths` with a multi-select (or a pattern list) over the
hive's `project.repos`. Saving writes each key in full as `owner/repo` (the form
the sweep matches); an empty selection clears it, and a repo outside
`project.repos` or a malformed glob is refused with a 400. The sweep reads all
three live, so a change applies on the next pass without a restart.

The block also edits **Merge with no CI** (`auto_merge.no_ci_ok`): a listed
repository's pull requests can merge with no CI checks at all, because the
merge-request relay counts "no statuses, no check runs and no workflow runs"
as green there. Red or pending CI still blocks. While the deprecated
`auto_merge.allow_unprotected_base` list is set, it is shown too, marked as
having no effect, so an owner can clear it. Saving sends a list only when its
selection changed, and then in full; a bare repository name from `hive.yaml`
shows as that repository selected. The admin MCP changes the same keys with
`auto_merge.update`. An
update-branch of an approved PR keeps its swarm approve when the base's changes
miss every PR file: the review planner re-stamps the verdict onto the merge
head instead of holding it at `review-gate:no-review-bundle`, and CI still
re-runs on that head (see [Delta re-review](review-swarm.md#delta-re-review-reviewdelta_rereview-reviewdelta_trivial_lines-reviewdelta_max_age)).

Every login on that list — a Settings toggle or a typed-in custom bot — is
owned by the trusted-bot lane: the contributor lane hands it off as
`trusted-bot-lane` (never `contributor-lane:app-authored`), and every
`automerge skip` / `automerge hold` line the self-authored sweep logs carries
`tier=trusted-bot` so a stuck bot PR can be grepped by lane. The lane's
contract is "safety is established by CI", so the review swarm's verdict on
a trusted bot's PR is **advisory** by default: a `requires_human`,
decision-requested or `changes_requested` verdict is recorded on the
evidence bundle and logged (`trusted-bot lane: review verdict advisory`)
but neither holds the merge nor parks the PR at "needs a person". Set
`auto_merge.trusted_bot_skip_review: false` to make bot PRs obey the swarm
exactly like the App's own; a trusted human's `changes_requested` review
always holds regardless. When `auto_merge.required_checks` names a check
the repo never produces (for example `build-gate` declared hive-wide but
absent on a docs repo), the lane does not wait forever: if at least one
other check reports on the head and none is red or still running, it merges
on "every reported check green" and warns once per repo per hour
(`trusted-bot lane: required check "build-gate" never reported on
<owner>/<repo>`); if nothing else reports, the PR is held with
`required-check-never-reported:<check>`, which the Activity Monitor shows as
the human-gate reason. Declare the repo's real set under
`auto_merge.repos.<repo>.required_checks` to clear either condition.

A required check whose producing job was **skipped** on the head never
reports either. A job that calls a reusable workflow reports its inner jobs
as `<job> / <inner job>`; when the job's `if:` is false (for example a job
that refuses a fork pull request because the fork cannot write a registry),
GitHub creates one check run named `<job>` with conclusion `skipped` and
never the required context, and a re-run repeats the skip. The contributor,
trusted-author and self-authored lanes read that skipped check run and
report `required-check-skipped:<check>` instead of
`required-check-missing:<check>`, which parks the PR at
`stage/085-needs-decision` for a person: push the branch to the base
repository so the job runs, change the workflow, or merge by hand
(hivecommons/hive#22898).

A required check the drift guard has **proved unsatisfiable** is not CI at
all. `SweepRequiredCheckDrift` compares the
contexts branch protection requires with the ones the repository's workflows
actually published (workflow-run job names, the default-branch tip's check
runs and statuses, and the check runs and statuses on recent pull request
heads); when it has recorded that nothing publishes a missing context, the
lanes report `required-check-missing-unpublished:<check>` instead of
`required-check-missing:<check>` — still pending-classified, so the PR
waits, but naming the cause so the board stops reading it as slow CI. The
fix is in branch protection, not in CI: require the published name (for the
matrix shape, `test (ubuntu-latest, 22)` rather than `test (22)`) or remove
the requirement — no push can ever make an unpublished context appear. The
evidence and the exact recommendation are on the health summary the
authenticated status payload carries, one
`required_check_drift:<owner/repo>` row per affected repository (the public
`/api/health/deep` serves only the aggregate count), and the lookback
window is `HIVE_REQUIRED_CHECK_DRIFT_LOOKBACK`.

The hive re-runs a head's failed jobs once when its agents triaged every
failing check as infrastructure (`hive-ci-transient`). This also covers a head
where only optional checks failed, as long as the merge gate holds on failed
runs (`auto_merge.ci_awareness.block_on_failed_runs`, on by default). An
optional failure without the marker is not re-run by this path and keeps holding
the merge; it never sends a fixer
([#29147](https://github.com/hivecommons/hive/issues/29147)).

A trusted bot's PR that is red only because of an infrastructure problem gets
the same one re-run a hive PR gets. When every failing check run on its head
carries an agent's `hive-ci-transient` triage marker, the eval cycle re-runs
that head's failed jobs once (`rerun-failed-jobs`, write-back kind
`ci_rerun`), and the dependency-bot red-CI hand-off waits for it: no
`needs-human` while the re-run is owed or running. The hand-off goes out only
when the head is still red after the re-run (the comment says the re-run
failed again), or when the re-run re-ran nothing (refused by the write-back
gate, no Actions write permission, or no failed run to re-run; the comment
says the re-run was not allowed, with the reason). On a bot PR `ci_rerun`
needs the opt-in label, like every write-back kind on an item the hive did not
open, unless `writeback.kinds.ci_rerun.unlabeled_min_level` lets it reach
unlabeled PRs at your level. Bot PRs never get fix kicks; this re-run and the
opt-in `auto_merge.ci_rerun` re-runs described below are the only CI repairs the
hive tries on them.

A stranded Dependabot PR (behind its base, with a head commit Dependabot did
not write) is handed to a person instead of being asked to rebase: Dependabot
refuses every comment command a GitHub App posts ("only users with push access
can use that command",
[dependabot/dependabot-core#9147](https://github.com/dependabot/dependabot-core/issues/9147)),
so the hand-off comment asks someone with push access to comment
`@dependabot recreate`. Renovate PRs still get the rebase/retry checkbox
ticked first (write-back kind `bot_rebase_request`). The stale-red base
refresh ticks the same box, instead of updating the branch, for a red Renovate
PR behind a base that already passes its failing checks; see
[the stale-red base refresh](operator-reference/sweeps-and-operations.md#stale-red-base-refresh-stale_red_base_refresh).

The same holds for a Dependabot PR whose last commit was pushed by
`github-actions[bot]` (a `GITHUB_TOKEN` autofix, for example a NOTICE update).
GitHub does not start workflows for that push, so a required check that only
such a workflow reports never appears. The self-authored sweep never posts a
command to Dependabot about it: once the head is older than 30 minutes it
reports `required-check-never-ran-autofix:<check>`, and the dependency-bot
hand-off tells a person that an automation pushed the last commit, that
Dependabot does not accept commands from apps, and that someone with push
access should comment `@dependabot recreate`, push to the branch, or close and
reopen the PR. The bot takeover (re-authoring the PR as the App) is only for
PRs `github-actions[bot]` opened itself; when that one attempt does not
replace the PR, the hold is `required-check-never-ran:<check>`.

### Branch-promotion pull requests

Many repositories promote one protected branch to another with a pull
request a workflow opens: `main` into `stable`, opened by
`github-actions[bot]` from `auto/promote-main-to-stable`, for example. Every
change in it already merged to `main`, so the check a person makes before
merging it is mechanical: the head's tree is `main`'s tree, and the checks
are green. `auto_merge.promotions` lets the hive make that check itself. It
is off unless a repository is listed, and it only applies where the
self-authored sweep runs (`auto_merge.self_authored` on, at the ACMM level
that sweep needs); elsewhere every lane, and the sentinel, treat the pull
request exactly as before.

```yaml
auto_merge:
  promotions:
    example-org/app:
      - source: main
        target: stable
        authors: [github-actions[bot]]
        head_ref_prefix: auto/promote-
```

**Trust carries over.** A rule says: whatever reaches `source` may reach
`target` with no person. So `source` must take changes only through a pull
request, and `target` then inherits exactly that guarantee: a pull request
required, with the approvals (zero included) and the bypass actors the
owner configured on `source`. A bypass actor who can push to `source` can
reach `target` too.

Two things the hive does not check, so decide them yourself:

- **Who can push without a pull request.** On classic protection the hive
  does not read `enforce_admins` or `bypass_pull_request_allowances`, and on
  rulesets it cannot see the bypass actors. An admin or bypass actor who can
  push to `source` without a pull request reaches `target` with no person
  too.
- **The promotion commit's own metadata.** For the commit-tree shape below,
  the hive checks the commit's tree and parent, not its author, message or
  trailers (`Signed-off-by`, `[skip ci]` and the like). With the merge
  method, that commit lands in `target`'s history as it is.

A pull request matches only when all of these hold, and anything else takes
the path it takes today:

- its base is `target`, its author is one of `authors` (an exact login, never
  a pattern), its head ref starts with `head_ref_prefix`, and its head branch
  lives in the same repository (never a fork);
- `source` takes changes only through a pull request. Either its classic
  branch protection (`GET /repos/{owner}/{repo}/branches/{source}/protection`,
  which needs the App's administration read) requires pull request reviews,
  any number of approvals, and does not allow force pushes; or
  `GET /repos/{owner}/{repo}/rules/branches/{source}` returns an active
  ruleset `pull_request` rule, any number of approvals. A protection read
  that fails (403 without administration read, 404 for a ruleset-only
  branch) falls through to the rules read. A ruleset `update` rule alone,
  required status checks, signatures or linear history do not count, because
  they do not route changes through a pull request. Ruleset force pushes are
  not checked: a `pull_request` rule refuses every direct ref update by a
  non-bypass actor. Anything else, or a failed rules read, is
  `promotion-source-unprotected`;
- its head commit's tree equals the tip tree of `source` as GitHub reports it
  now;
- the head has one of two shapes:
  - it is the `source` tip or an ancestor of it (a workflow that pushes
    `source` to the promotion branch): `GET .../compare/{tip}...{head}`
    reports it `behind` with `ahead_by` 0; or
  - it is a single commit whose only parent is the live `target` tip (a
    workflow that runs `git commit-tree <source tree> -p <target>`): its
    one commit carries the `source` tree onto the current `target`.

  A head with the `source` tree in neither shape (built on an older `target`
  tip, a chain of commits, a merge) is `promotion-head-shape`; one that brings
  other commits is `promotion-head-not-on-source`.

That is one REST call when the head is the `source` tip, plus the protection
reads (one, or two for a ruleset-only `source`), and two or three more
otherwise (the head commit, then the `target` branch or one compare). A read
error is never a match. The transport's conditional requests only ever
revalidate with GitHub, so the branch read is never a stale copy.

For a matching pull request:

- **The sentinel** does not raise `sensitive_path` on it: a promotion
  carries every sensitive file the source changed. Every other behavior
  still applies (`permission_escalation`, `remote_code_execution`,
  `ci_gate_weakening`, `secret_exposure`, `security_policy_edit`,
  `test_removal` and `owner_self_nomination`), because the source may carry
  such content without the sentinel ever having judged it (a direct or
  bypass push, or a change older than the sentinel) and the target is often
  the more privileged branch. It logs `sentinel: promotion of
  already-reviewed content, tree == main at <sha>`, and the head is checked
  again on every pass. A `source` that only moved on keeps the exemption: the
  tip the head matched is remembered, and while it is still on `source` (one
  compare) the head is an earlier reviewed state of `source`. A removed rule,
  a retarget, a `source` that no longer requires pull requests, or a
  remembered tip that is gone from `source` (a rewrite) is flagged. An alert
  label already on the pull request is never removed by the hive: a person
  clears it. See
  [Suspicious-activity alerts](operator-reference/sweeps-and-operations.md#suspicious-activity-alerts-sentinel).
- **The merge** is the self-authored sweep's `promotion` lane. The
  trusted-author and contributor lanes hand the pull request to it
  (`promotion-lane`), in a pass where that sweep runs, instead of refusing it
  for a missing linked issue or author tier; integration execution routes it
  there too, and the merge relay refuses it as `promotion-lane` rather than
  calling it a hand merge. None of them claims it unless a self-authored
  sweep with an App login is running. It passes every gate the App's own pull requests
  pass: required checks green on `target`, the hold, `blocked`, exempt and
  sentinel labels, the `needs-owner-merge` title/label rule,
  `human_merge_paths`, the approval desk, the merge train, the repository's
  merge method (`squash_only`), and the head SHA re-read before the merge.
  **The review verdict hold and the intent tier gate apply in full**, so a
  reviewer's `requires_human` or `changes_requested` on the promotion head,
  or an intent refusal, holds it; the swarm's verdict is not advisory here,
  unlike on the trusted-bot lane.
- **The workflow-file fence** (`auto_merge.contributor_lane.workflow_fence_scope`)
  holds on this lane too, on every merge path. A promotion that edits a
  fenced file — a CI workflow or action file, the workflow boundary guard's
  rule files, or a pinned workflow golden file, the same
  `contributorLaneWorkflowPaths` list as on every other merge path
  ([#28724](https://github.com/hivecommons/hive/issues/28724)) — waits
  for an owner's approval of the head, unless the
  author is a GitHub App and the hive proves the promotion brings nothing the
  protected `source` does not already have, **and** `source`'s pull-request
  protection requires at least one approving review — the classic setting's
  `required_approving_review_count`, or the highest count the active ruleset
  `pull_request` rules name, read live each time. That approval requirement is
  what makes "the edit already passed this fence on its way into `source`"
  true: a `source` configured for zero approvals lets a fenced-file edit land
  with nobody approving it, and a promotion from it would carry that edit into
  `target` past the fence, so such a source — like one whose protection cannot
  be read — keeps the fence, and the promotion waits for an owner's approval
  like any other fenced-file change. Two head shapes are exempt: every
  commit is on `source` (the `source` tip or an ancestor of it), or the only
  commit not on `source` is a two-parent merge of a `source` commit into a
  `target` commit that leaves each fenced file exactly as it is on the `source`
  side. The single-commit `git commit-tree <source tree> -p <target>` shape
  above has one parent, so it still matches the promotion rule but is **not**
  exempt from the fence: a workflow that opens promotions that way and touches
  a fenced file needs an owner's approval of each head. A failed read keeps
  the fence. Whichever way the fence answered it says why: the hold log names
  a source that requires no approving review, the exemption names the approval
  requirement it rested on, and a protection read that fails is logged as its
  own warning.
- **The hive never writes to a promotion branch**, matched or not, and
  whether or not the promotion lane runs: every automerge lane's
  update-branch, current-base, merge-forward and merge-train steps, the hold
  guard's keep-mergeable update and the stale-red base refresh skip any
  branch a configured rule names. The workflow that opened it owns it, and
  merging `target` into it would take the head off `source` for good. A
  target whose protection requires up-to-date branches reports a promotion
  behind it (`promotion-behind-target`), unless GitHub's native merge queue
  handles that base; a repository on the serialized lane, which updates its
  front branch itself, gives `promotion-serialized-repo`.
  `require_current_base` does not apply to this lane: the merge-result check
  below replaces it and proves more.
- **A refusal no later pass cures hands the promotion back to a person.**
  `promotion-behind-target`, `promotion-serialized-repo` and
  `promotion-merge-tree-mismatch` are remembered for that head: the lane
  stops claiming it, the other lanes route it as any pull request, and it
  shows as a hand merge (`decision=handed-back:<reason>`). A new head is
  judged again.
- **Right before the merge or enqueue call**, the lane asks GitHub again,
  past any earlier answer, and also checks the merge result: GitHub's test
  merge of the head (`merge_commit_sha`, once mergeability is known) must
  have exactly the `source` tip's tree, with the live `target` tip and the
  checked head as its parents. On a target that diverged from the source
  (every squash promote) the merge is a three-way merge, and a change the
  source reverted can survive on the target; then nothing merges
  (`promotion-merge-tree-mismatch`). Mergeability not yet known, or a test
  merge built on an older `target` tip, waits for the next pass
  (`promotion-merge-unknown`). A `source` that moved merges nothing this pass
  (`promotion-source-moved`). After a direct merge the landed commit's tree
  is read and compared with the verified test merge tree; a difference is
  logged and audited as `decision=merged-tree-mismatch` (nothing is rolled
  back).
- **A queued promotion** (native merge queue) is checked again on every
  pass, and withdrawn from the queue once it no longer matches, its source
  moved, or its test merge differs. A test merge GitHub is still
  recomputing does not withdraw it: the queue moves the target all the time.

The lane does not trust the author. `github-actions[bot]` in `authors` earns
nothing in any other lane, a `release/ready` label or any other label is
never read as trust, and an App or trusted-bot author keeps its own lane. Each
decision is written to the audit log as `promotion_decision` with the
repository, pull request, head SHA, source tip SHA and tree SHA, plus the
test merge commit, its tree and the target tip when they were read:
`decision=sentinel-exempt`, `decision=sentinel-exempt-earlier-source`,
`decision=merged`, `decision=merged-tree-mismatch`, `decision=enqueued`,
`decision=merge-refused:<reason>`, `decision=handed-back:<reason>` or
`decision=queue-withdraw:promotion-no-longer-matches`. A merge is also the
usual `pr_merged` entry with `lane=promotion` on its merge claim.

Settings → Features → Auto-merge → **Branch promotions that merge without a
person** edits the rules per repository (one row per rule, and an empty row
to add one). The admin MCP sets them with `auto_merge.update` `promotions`,
whose preview names each added rule as widening. The endpoint and the admin
MCP refuse a repository outside `project.repos`; the endpoint, the admin MCP
and hive.yaml refuse a rule with an empty field, a `source` equal to its
`target`, a rule with no author, and a `target` named twice. A rule left in
hive.yaml for a repository that has since left `project.repos` does not stop
the config from loading; it is ignored.

### Event-driven sweeps on the ForgeState cache

With `forgestate.enabled: true` the three sweep lanes (self-authored,
trusted-author, contributor lane) stop listing `/pulls` per repo on the 10 s
ticker. They read one shared open-PR set from the ForgeState cache
(`pkg/forgestate`, [#13373](https://github.com/hivecommons/hive/issues/13373))
and run when a `check_suite`, `check_run`, `status`, `pull_request_review` or
`pull_request` webhook arrives for a PR: that delivery patches the cache and
triggers a pass that evaluates only the affected PR(s). A periodic floor pass
over the whole cached set runs every 5 minutes as the fallback when no events
arrive (`automergeSweepFloorInterval`). Before any merge the lane re-reads the
PR through the cache with a 60 s freshness bound
(`automergeMergeFreshnessBound`): an item older than that is refreshed once
from GitHub; a repo whose snapshot is marked stale is skipped at enumeration
and its PRs are never merged (`forgestate-stale`); a head SHA that moved since
evaluation defers the PR to the next pass. The review gate, required checks,
hold/exempt labels, intent tier and the existing head-SHA re-verify at merge
time are unchanged ([#13377](https://github.com/hivecommons/hive/issues/13377)).
With `forgestate.enabled` off (the default) the lanes list `/pulls` on the
ticker as before.

### github-actions[bot] PR takeover

A PR that `github-actions[bot]` opens with a workflow `GITHUB_TOKEN` never
triggers `pull_request` workflows (GitHub's anti-recursion rule), so a required
check those workflows produce stays `required-check-missing` forever. When
`github-actions[bot]` is in `auto_merge.trusted_bot_authors`, the sweep takes
such a PR over instead of polling it: once the head is older than both
`auto_merge.min_head_age` and 30 minutes with no `pull_request` run at all, the
App pushes the same change (the bot head's tree on the merge base) as one
DCO-signed-off commit to `hive/takeover-<n>`, opens a PR with the original
title and body plus `Supersedes #<n>`, comments `Superseded by #N` on the bot
PR and closes it. The App PR triggers workflows normally and merges through the
self-authored lane. Fork heads are never taken over, and each bot head SHA gets
one attempt whatever the outcome. No GitHub App secrets are needed in the
workflow that opened the bot PR.

```yaml
auto_merge:
  trusted_bot_authors:
    - dependabot[bot]
    - github-actions[bot]
  bot_takeover:
    enabled: true   # default; set false to leave such PRs held
```

### Dependency-bot PRs that need a code change

Some dependency bumps cannot go green without a code change, for example a Go
module major-version bump whose imports still name the old path. The fix loop
never pushes to another bot's branch (the bot regenerates it), so by default
the dependency-bot sweep hands such a PR to a person once a required check has
stayed red on the same head for 4 hours (see the operator reference).

`auto_merge.dependency_bot_adopt.enabled` (default **off**) lets the hive take
that step itself. It applies to a Renovate, Dependabot or mergeraptor PR whose
bot is also in `auto_merge.trusted_bot_authors`. At the moment the red-CI
hand-off would fire (red past the 4 hours and after the hive's one transient
re-run, if one is owed), the sweep reads the review swarm's own aggregate
verdict for exactly that head from `review-verdicts.json`. This is the raw
swarm verdict, not the trusted-bot lane's advisory downgrade
(`auto_merge.trusted_bot_skip_review`). When it is `changes_requested`, the sweep
adds the `adoption/supersede` label, which is the same label the dashboard's
Adopt decision adds, and posts no hand-off for that head. The existing adoption
path then copies the PR to `hive/adopt-<n>`, the fix loop repairs the copy, and
the copy merges through the self-authored lane.

The request is made once per bot head and persisted beside the hand-off ledger
(`dependency-bot-conflicts-adopt.json`), so a restart does not repeat it; a new
head is eligible again. The label write is gated as write-back kind
`contributor_adopt`. The sweep keeps the usual person hand-off when:

- the swarm's verdict on the head is missing, `advisory`, `approve` or
  `requires_human`;
- the PR carries `hold`, `do-not-merge` or a human-merge label or title prefix
  (`auto_merge.human_merge_labels`, `auto_merge.human_merge_title_prefixes`);
- the head touches the repo's `auto_merge.human_merge_paths` (the pin-only
  exception still applies), or the changed files cannot be read;
- `governor.labels.stage.adoption` is off, so nothing would consume the label;
- the write-back gate refuses `contributor_adopt` on the PR.

If the label write fails, the head is not asked again and the person gets the
hand-off on the next pass. Each request logs one INFO line,
`dependency-bot red CI: hive adoption requested`, with the repo, PR, head and
reason; a skip logs `hive adoption not requested; handing to a person` with
why.

```yaml
auto_merge:
  trusted_bot_authors:
    - renovate[bot]
  dependency_bot_adopt:
    enabled: true   # default false
```

### Repository issues for red dependency-bot PRs

When neither the stale-red bot rebase nor adoption applies, a red bump usually
needs a companion change in the repository itself (an upstream Makefile or
config changed), and a person has to diagnose that and file an issue for it.
`auto_merge.dependency_bot_red_issue.enabled` (default **off**) lets the
dependency-bot sweep file that issue. It works for any dependency-bot PR
(Renovate, Dependabot, mergeraptor) in a repository on GitHub; the bot does not
need to be a trusted bot author.

At the moment the red-CI hand-off is posted (red on the same head past the 4
hours, after the hive's one transient re-run if one is owed, and the adoption
request above did not take the head), the sweep files one issue in the PR's
repository only when all of this holds. A PR still carrying the `needs-human`
of its own red-CI hand-off for an earlier head gets no second hand-off, so the
sweep also runs the same check once for its newer red head, after the same 4
hours on that head (see "Reproduced across heads" below). The cheap conditions
come first, so a refused or impossible case costs no API call:

- the hive can name its own accounts, so it can tell an issue it wrote from a
  copy later (with PAT auth and no resolvable login, nothing is filed), and
  the write-back gate would admit `issue_file` in the repository;
- the failure was not triaged as transient or external, is not deferred to a
  `[shared-ci]` incident, no failing check is also red on the base, and the
  hive's transient re-run is not still owed and did not re-run nothing;
- the failing required check set (the branch-protection list when it is
  known, otherwise every failing check) has at most 5 checks;
- no other open PR in the same snapshot, by a bot or a person, fails one of
  those checks for what reads as the same cause, judged first from the
  failure-level annotations the snapshot already holds (no API call;
  warnings never count, so a deprecation warning every run prints is no
  shared cause, nor is a generic line such as "exit status 1" or "The
  operation was canceled."). Another PR counts at once when both PRs run
  without the repository's Actions secrets (a PR from a fork, a Dependabot
  PR), whatever their messages say, since a missing secret's message often
  names a PR-specific token. Otherwise it counts when both carry such a
  message for the check and they share one (spacing, case, digits, UUIDs
  and hex runs of 7 or more characters aside): the same failure, such as a
  runner problem. Different messages are different failures. With no
  message on one side, the two failed jobs' logs are compared later
  (below). A check
  name alone is not a shared cause: a catch-all check that runs a whole
  test suite is red on unrelated PRs for unrelated reasons;
- no bot rebase request is pending for the head.

Then, for at most 3 PRs per pass (the evaluation budget), it reads GitHub:

- for a parked head only (below), first the PR's `needs-human` label
  events: the newest must be the App's own `labeled`, as the stale-red pass
  checks. One a person took off and put back files nothing for that head.
  This read is never made for a refused case above, and it counts toward
  the budget;
- the base tip and its check runs, once per repository and base branch per
  pass. The newest run of every failing check there must have concluded
  `success`. A check that is red there, has not run there, or was skipped or
  neutral, files nothing;
- whether the head contains that base tip (one compare). The in-suite path
  below needs it, so a rebase alone would not change the result. This holds
  for a head the bot regenerated after the stale-red pass asked it to rebase
  too; the text then says the hive will not ask again. A head that is behind
  a passing base gets no in-suite issue: a rebase is the answer there. For
  Renovate the stale-red pass may ask it; for Dependabot, which takes no
  command from the hive, a person asks it to rebase. The cross-head path does
  not need it;
- every run of each failing check on the head (two calls per check: the runs,
  with every attempt, and the newest failing run's annotations). Any run of
  the check that passed on the head (fail, pass, fail) is a flaky check:
  nothing is filed. Otherwise the failure must have reproduced, one of two
  ways:
  - **in-suite** (the head contains the base tip): for every failing check,
    within one check suite, a failing run started after an earlier failing
    run of it had finished (re-run attempts of one workflow run share a suite
    and run one after another; failures in different suites, or overlapping
    same-named runs such as a matrix, do not count), or the hive's transient
    re-run of the head ran and failed again. A person re-running the failed
    check before the hand-off is enough to qualify;
  - **across heads** (the head may be behind the base tip): every failing
    check also failed on the PR's previous head, whoever pushed the newer head
    (the bot regenerating it, or a hive base refresh); the newer head contains
    a base commit the previous head lacks; and every failing check passed on
    that base commit itself, not only on the tip (see "Reproduced across
    heads" below). This is the usual case where the hive cannot re-run a job
    (its App has no Actions write) and a busy repository's bot PRs are nearly
    always behind after 4 hours;

  A single failed attempt on a single head files nothing;
- each base tip's successful run must be newer than the head's newest
  failing run: when the head is behind the tip, it must have started after
  that failing run started (a base run that started before the breakage
  proves nothing about it, however late it finished); when the head already
  contains the tip, whose push-triggered run always starts first, finishing
  after the failing run started is enough. An older base proof, or a
  missing time on either side, is unknown: nothing is filed. This holds on both paths; on the cross-head
  path it is not enough by itself when the head is behind the tip (below);
- what the issue quotes: only the newest failing runs' failure-level
  annotations beyond the bare exit code (warnings do not count), with
  credential-shaped text masked before each is cut to one line and 300
  bytes. It never quotes a job's log: the issue is public, the log is not,
  and no scrubber knows every secret format. A failed shell step leaves only
  the exit code unless the workflow prints `::error::`; for such a check (a
  GitHub Actions job, at most 3 per evaluation) the filer reads the job's
  failed step names (one call each), and the issue names the job and those
  steps, links the runs, and says the job's own log has the details (the
  check's details page when there is no run link, as with other CI). For a
  Dependabot PR or a PR from a fork it adds that a repository secret those
  runs cannot see is a possible cause. With nothing to quote at all, the
  issue is still filed once every proof holds;
- one open-issue listing: no open `[shared-ci] <check> failing across <repo>`
  incident for any of the checks, and an open issue whose body opens with the
  same marker is linked only if the hive wrote it. One the hive did not write
  (a copy, or a forged marker) is neither linked nor filed beside. The same
  holds when the issue create reuses an open issue with the same title: it
  is read and linked only if the hive wrote it. No issue
  with the marker closed in the last 24 hours (7 days when closed as not
  planned);
- for another PR whose failure of a check could not be compared from the
  snapshot (no failure-level message on one side), the two failed jobs'
  logs: one call per job for this PR and for at most 2 other PRs (more than
  2 to compare files nothing). The filer asks the storage for the last
  4 MiB (a suffix Range; storage that ignores it is read from its start, up
  to 4 MiB), keeps the last 10 distinct error lines (`Error`, `ERROR`,
  `error:`, `FAILED`, `failed`, `::error`, `panic:`, `fatal:`, `##[error]`),
  strips GitHub's timestamps, color codes and the step's echoed script, and
  compares them with spacing, case, digits and hex ids aside and generic
  lines left out. The same error line on both, no error line on one side
  or both, or a log that cannot be read is a shared cause: nothing is
  filed. Different error lines on both sides are not. The lines are
  compared in memory only: never logged (the log line says only which
  basis refused), stored or posted. The download uses the hive's
  proxy-aware transport without a GitHub token, each download has 30
  seconds and all of one evaluation's 60, and no error names the signed
  link. A failed or broken-off read files nothing now;
- the PR's newest timeline events (at most two calls of 100: the first page
  and, when there are more, the last), for an issue a person already filed:
  open, in the same repository, cross-referencing the PR, opened by an
  owner, member or collaborator who is not the PR's author, not the hive and
  not a bot, created at or after the PR was opened, and naming the PR in its
  title or body (`#N`, `owner/repo#N`, or a link to the PR or to the same
  number as an issue). Anyone can
  open an issue on a public repository, and a tracker that only mentions
  the PR does not count. The newest such issue is not filed beside: the
  hand-off names it ("A person already filed #N, which names this pull
  request") and
  it is recorded. That is not final: about once an hour (at most 5 reads per
  pass) the parked path checks that the issue is still open, and once it
  closed with the PR still red the head is judged again and may get the
  hive's own issue. The hive never posts a note on a person's issue.

Any PR past the evaluation budget, and any PR that fails a condition, is
handed off at once exactly as with the switch off. No hand-off waits for the
filer. A parked head past the budget is judged on a later pass; any other
case is judged once.

A parked PR's newer head first waits the same 4 hours of red CI as the
hand-off (longer while the hive's one transient re-run is owed). The 4 hours
count from the sweep's own first sighting of the head red, or from an
earlier time when its failing checks show one: the latest time any of them
last failed on that head, read from the check runs the sweep already has.
That earlier time is used only once the first sighting is 30 minutes old,
so a head first seen already red for days (after a hive outage, or with
the switch just turned on) still waits 30 minutes for the transient triage
or the hive's re-run to land before it is judged, for good. A head red for
days is therefore judged about 30 minutes after a hive upgrade reopens it,
or after a pass that skipped it, instead of another 4 hours. A check that
fails again after the first sighting never makes the wait longer. When the
check times are missing, or were read for another head, the first sighting
is the start, as before. The wait is logged once, and again whenever its
head, reason or start changes, with `why` (`grace` or `transient-rerun`)
and `remaining`:
`dependency-bot red CI: parked head waiting before the repository issue check`.

A temporary refusal (the budget, own accounts not yet known, or a GitHub
call that failed with a 5xx, a 429, a rate-limited 403 or a network error)
leaves the head pending: the parked path tries it again on a later pass,
the hand-off's own head included, with no new grace. Each head gets at most
3 such attempts (the hand-off's and the parked path's together; a spent
budget is no attempt), then it is judged and logged once, so a lasting
error cannot take an evaluation slot every pass and keep other PRs waiting.
Any other 4xx (for example 410 when issues are disabled, or 422) is final
for the head at once.

A head refused under the filer's first rules (a red-head record with no
rules version), the hand-off's own head included, is judged once more under
the current rules on the parked path, unless an issue is already recorded
for it. The current rules stopped counting a check name alone as a shared
cause and stopped refusing for a missing annotation excerpt; this lets a
head refused for either reason before the upgrade get the new rules once,
inside the same per-pass budget and attempt cap.

#### Reproduced across heads

The previous head comes from a red-head history the sweep keeps itself, in
the same sidecar file as the filed issues, only while the switch is on. On
every pass, before any hand-off, each dependency-bot PR in the snapshot is
noted: a settled red head (a failing required check, CI no longer running)
with its failing checks, a head still in CI as the next head, and a green
head clears the history. A red head that was triaged transient, deferred to
external CI or to a `[shared-ci]` incident, or had a check red on the base
too, on any sighting, is kept in the chain but is never a previous head. A
newer
red head keeps the red head before it as its previous head only when it
directly followed it: no third head was seen between them, and it was first
seen red within 24 hours of the earlier head's last red sighting. The rule
then needs, for the current head:

- the previous head is a different SHA, and every check failing now failed
  on it (a different check, or one more check, files nothing);
- "brought up to date with the base": the merge base of the current head
  with the base tip (from the compare already made; the newest base commit
  the head contains, the one a hive base refresh merged or a bot rebased
  onto) is a commit the previous head lacks (one compare of that commit with
  the previous head). A new commit stacked on the previous head, with no
  base update, is not evidence, and neither is a regeneration onto the same
  base commit;
- every failing check's newest run on that merge base itself concluded
  `success`. When the head is up to date, the merge base is the tip and its
  run had to finish after the head's failure started (above). When the head
  is behind the tip, that commit's own check runs are read (one listing): a
  success there at any time counts, since it is the very commit the head
  contains, and a pass on the tip alone counts for nothing, because the fix
  may have reached the base after the head was made;
- no run of these checks passed on the previous head (one listing per
  check), so its failure was not a flake;
- all the other conditions above, including the tip's run that passed after
  the newer head's failure started and no passing run on the newer head.

These reads stay inside the PR's evaluation budget.

Fail closed: a PR missing from one snapshot loses its history, a restart
keeps it (persisted), and anything unknown is no evidence. The issue's
"Reproduced:" line reads "the same checks failed on the previous head
`<sha>` and again on this head after it was brought up to date with the base,
and no run of these checks passed on this head.", and the hand-off line, when
there is one, says the same. A parked newer head gets the issue only; nothing
new is posted on the PR, and GitHub shows the issue's mention of the PR in
the PR's timeline.

The issue links the PR and each failing check's run (only links on the
forge's own host, read from the PR's URL; otherwise the PR's checks page),
names the failing checks, the base tip and how the failure reproduced, and
quotes up to 10 failure-level error lines. Its next step reads "Fix the
repository so this bump passes; do not edit the bot's branch." followed by
what then has to happen on the PR, said the same way in the hand-off:

- Renovate: Renovate has to rebase the PR so its checks run again; the hive
  may tick its rebase/retry box once (stale-red bot rebase, when
  `bot_rebase_request` is allowed), otherwise a person ticks it. After a
  regenerated head the hive does not ask again, so a person ticks it;
- Dependabot: a person with push access asks Dependabot to rebase; the hive
  cannot ask Dependabot;
- any other bot: a person has the bot rebase or regenerate the PR.

It does not try to read old and new versions; the PR title is quoted instead.
The PR title, check names, base branch name and links are neutralized first
(one line, no backticks or angle brackets, only plain http(s) links on the
forge's host), so they can neither forge the marker nor trip the issue
template guard. The issue is filed through the write-back gate as `issue_file`
and the usual issue create with governor origin, so it carries the
`origin/governor` label like every hive-filed issue and no other label; the
repository's own intake triages it.

One issue is filed per PR and failing check set. The body's first line is a
marker (`<!-- hive-dependency-bot-red pr=<n> checks=<key> -->`), and only that
line counts when the issue is looked up again after a restart; the filed
number is also kept beside the hand-off ledger
(`dependency-bot-conflicts-red-issue.json`). A later bot head is checked again
from the start, and the marker lookup finds the open issue, so its hand-off
names the same issue.

The hand-off comment and its `needs-human` label are posted as before; the
comment gains one line naming the issue and saying why the fix belongs in the
repository rather than on the bot's branch (a commit there stops the bot
updating the branch, or is dropped when the bot regenerates it). Nothing else
is added to the PR, so the stale-red pass can still ask the bot to rebase once
a fix lands on the base. When the PR later merges, closes or goes green, the
sweep posts one note on the issue, only while it is open and was written by
the hive, and stops tracking it. A record whose PR, repository or issue
GitHub reports gone (404 or 410) is dropped. It reuses the state the hand-off undo pass
already read for a closed PR and makes at most 5 other state reads and 5
notes per pass. It never closes the issue. With the switch off, the sweep
behaves exactly as before.

Limitations:

- The open-issue listing reads at most 300 open issues (3 pages, newest
  first). In a repository with more open issues, an older open issue with the
  marker, or an older open `[shared-ci]` incident, is not seen.
- The key is the exact failing check set. If the set changes between heads
  (a check starts or stops failing), that is a new set and may get its own
  issue; the ledger then tracks only the newest one per PR.
- The marker names the PR number. When Dependabot closes a PR and opens a new
  one for the same dependency (a newer version supersedes it), the new PR is a
  new number, so one breakage can end up with two open issues, one per PR.
  The first issue gets its "closed without merging" note.
- Once the hand-off adds `needs-human`, a case refused for good at hand-off
  time (for example a failure seen only once) is not filed later for that
  head. Only a temporary refusal is retried for the same head (at most 3
  attempts), and a newer red head is judged again (across heads, or
  in-suite).
- Turning the switch off and on again within 24 hours keeps the red-head
  history from before; heads that came and went while it was off are not
  seen, so a head red before the toggle may count as the previous head of
  the next red head. Off for longer, the chain breaks.
- After 3 temporary refusals a head is given up even if the cause was
  short-lived; its next head is judged afresh.
- The parked-head path reads the PR's needs-human label events on every
  attempt and keeps only a "not own" answer (as the stale-red pass does),
  so a label a person put back between attempts is seen. That memo is in
  memory; after a restart a judged head is not read again anyway.

```yaml
auto_merge:
  dependency_bot_red_issue:
    enabled: true   # default false
```

### Breaking-titled or `needs-owner-merge` PRs wait for a human

A PR whose trimmed title starts with `⚠️` (U+26A0, with or without the VS16
selector — the PR-title convention for a breaking change) or that carries a
`needs-owner-merge` label is never merged by hive. One shared predicate,
`automerge.RequiresHumanMerge(pr)`, is evaluated once per PR where each lane
already computes eligibility (the App self-merge, label-queued, trusted-author
and contributor prefilters, and the refetch just before a merge), so the merge
train — which draws its candidates from the same prefilters — never fronts or
carries such a PR either. The prefixes and labels are configurable via
`auto_merge.human_merge_title_prefixes` and `auto_merge.human_merge_labels`
(see the operator reference); an empty list turns that half of the rule off.

When the PR is otherwise merge-ready (green checks, approvals satisfied) the
stage tracker parks it at **090 Ready for human merge** with the chip
*human merge* and the reason *breaking change — owner merges*; the owner
merges it with **Merge PR…** (the existing gated operator
path; **Approve and let hive merge** is greyed, since the lanes never
merge a breaking change) or on GitHub. Hive posts one comment, through the writeback
gate, saying it will wait for a human. The rule exists because a ⚠️-titled
PR was auto-merged by the trusted-author lane while its owner was still
deciding whether to ship it.

### Base refresh on the merge train: one refresh owner, no ready-work blockade

For repositories governed by `auto_merge.require_current_base` (including
the inherited default), automatic base refreshes share **one refresh slot
per canonical repository and destination branch** (more only when
`auto_merge.merge_train.max_concurrent_refreshes` is raised, see below),
across App, trusted-author and contributor lanes. Repository names are case-insensitive;
branch names remain case-sensitive. Unrelated destinations progress independently.

The same holds for a repository whose base branch **GitHub** requires
up-to-date branches for, without listing it
(`auto_merge.branch_updates.merge_ready_only_on_strict_base`, default on,
[#26219](https://github.com/hivecommons/hive/issues/26219)). GitHub reports a
pull request `behind` only for such a base, so the first `behind` answer a
lane reads puts the repository under this section's rules for an hour. While
it is under the rule the lanes no longer ask, so later `behind` answers do
not renew the note: it runs out after an hour and the next `behind` answer a
lane reads puts the repository back under the rule within the same
evaluation, so only a base that stopped requiring up-to-date branches (or
one with nothing open against it) drops out. The rule outranks
`auto_merge.skip_current_base`: GitHub itself refuses the stale head, so a
repository opted out of the current-base gate by list is still gated once
one of its pull requests is reported `behind`; setting
`auto_merge.branch_updates.merge_ready_only_on_strict_base: false` is what
restores the opt-out. Only one pull request can merge per tip of such a
base: each merge leaves every other open pull request behind again, so an
update for anything but the next pull request to merge buys a CI run that is
thrown away. Why this limit stands until a base runs the native queue is
decided in [ADR-0103](adr/0103-merge-throughput-native-queue.md). Before, the lanes updated every behind pull request they listed,
newest first and reviewed or not, and approved pull requests at the back of
the list waited behind a spent budget. Now a behind pull request there is
updated only once it is approved and green, one per base at a time, and the
others wait in the [merge order](#merge-order), which is also the order the
sweep evaluates them in. Three
details differ from a listed repository, all because GitHub itself refuses
the stale head: a head the App cannot update parks instead of merging as
tested, a changelog-only base move still refreshes, and a ready successor
never passes the head being refreshed.

Each lane's updates are also bounded per repository and sweep by
`auto_merge.branch_updates.max_per_repo_per_sweep` (default 5); a pull
request past it waits as `behind-update-budget-exhausted`. The merge train's
update of a front-merged sibling is not counted: it is the train's own
overlap repair, not a lane's behind update.

A behind head enters the train's refresh only after its existing CI, review
and lane admission gates pass, **without first requiring an up-to-date base**.
The owner refreshes with an expected-head SHA and then waits for CI and review
on the new head. Pending runner jobs (including queued sign-off checks) are
pending, not failures. The refresh is the front's step on the merge train, not
readiness: `base-refresh:preparing` and `base-refresh:queued-behind#N` remain at
CI / Review, never ready-to-merge. On the board the queue reads as one merge
train — the front as *merge train · 1st of 4 · refreshing on the new base*, a
waiting pull request as *merge train · k of n* — never as a second queue with
its own name. Waiting heads may continue development and review.
The adopted stale-red recovery path can also admit its existing, proven
base-fixes-failure repair; that admission never authorizes a merge.
Explicit trusted-human merge-forward repair shares the same owner and
write-ahead identity. Its conflict-repair allowance lasts only through the
existing mutation-reconciliation TTL; a failed/conflicting result returns to
the normal repair path, never a ready seat.

**The front yields, so merge trains drain**
([#26258](https://github.com/hivecommons/hive/issues/26258)). The pull
request that holds a base's refresh slot is the front of its merge train,
and the refresh is that front's step, not a second queue. The slot is held
only by a pull request that can use it now: merge-ready apart from being
behind. Every evaluation of any pull request on the base first checks the
front, and the front gives the slot up at once when

- it is parked at a repair or decision stage (`070 fixing`, `071
  needs-author`, `072 returned-to-contributor`, `085 needs-decision`), by its
  stage label or the stage store, read from two minutes after it took the
  slot so a record from the pass before is not mistaken for the present one;
- a lane found its current head red, or a person's to merge;
- its head changed by anything other than the hive's own base refresh. The
  hive's refresh is a merge commit with the refreshed head as a parent; a
  commit on top of it, or a head no claimed refresh explains, is a push;
- it has not merged within `auto_merge.merge_train.front_green_within`
  (default `45m`) of taking the slot or of its latest refresh, whichever is
  later. A front that is green and current merges on its own evaluation
  whether or not it holds the slot, so giving it up costs it nothing;
- it is closed, merged, retargeted, a draft, conflicting, held by a hold
  label or on a person's merge path, as before; or its own lane answers with
  a reason that is not a wait on its own refresh (changes requested, a
  decision owed, a refused update).

Work in flight is not yanked. A front whose refresh the hive has claimed
and GitHub does not show yet keeps the slot, and so does one whose refresh
landed and that waits for CI or for the review of the refreshed head, or
still reads `070 fixing` from before the refresh; the window above bounds
all of them. When the cap is lowered, or GitHub starts requiring up-to-date
branches, the latest fronts beyond the cap go back in line in their place.

The hive logs one INFO line per yield, `merge train front yielded`, with
`pr`, `reason`, `took_over` (the pull request that has the slot after the
evaluation, `0` when the next ready member takes it on its own evaluation)
and `waiting`. The yielding pull request's row carries the reason the way an
ejected train member's does ("left the merge train"). The next ready member
takes the slot in the same evaluation when the evaluation is its own.

A waiting member in one of those states is passed over: it keeps its ticket
and blocks nobody. A pull request is chosen for the slot only on its own
lane's evaluation, after its CI, review and change-request gates passed on
its current head, so a pull request that is not ready is never the front. A
head GitHub already refused to refresh for the same base (the base changed
workflow files the App may not push) does not take the slot at all.

A front that yielded rejoins **behind the other ready members** while its
yield is younger than `front_green_within` and its head is the one it
yielded at; a pull request parked for a person therefore does not take the
slot back from one that can use it, and takes it only when nobody else is
waiting. After that time it stands in line as if it had been opened when it yielded:
every ready member opened before that has its turn first, and none opened
later passes it. Its rank in the merge order does not count while that lasts, so two
priority items cannot keep the slot between them; a priority item that has not
yielded still leads. A new head clears that. The order among
ready members is the [merge order](#merge-order).

**Not every pull request is in a merge train.** A merge train is a set of
pull requests whose changed files overlap. A pull request that overlaps no
other is a train of one and is never queued behind another train's front:

- when it is current with its base it merges on its own evaluation, whatever
  any train is doing;
- when it is behind it needs a refresh like any other pull request, and
  takes a free refresh slot without waiting for a train it is not in;
- when no slot is free its row does not name a pull request it has nothing
  to do with. It carries `base-refresh:refresh-slots-in-use` ("merge train
  of one: waiting for a refresh slot, every slot on this base is in use by
  other merge trains") and, where GitHub itself
  requires up-to-date branches, `base-refresh:github-requires-current-branch`
  ("GitHub requires an up-to-date branch on this base, so one pull request
  refreshes per base tip"). `base-refresh:queued-behind#N` is kept for a
  pull request that shares a file with #N, or whose files cannot be read;
- on a base that `auto_merge.train_pull_request` serves, ready pull requests
  form one train whatever files they change (see "The train pull request"
  below), and one that skipped its refresh for a train pull request that was
  then not built carries `base-refresh:train-pr-not-built` for a pass.

A front that is already green and reviewed on its refresh holds only the
members of its own train (the pull requests that share a build-affecting
file with it) for up to 30 minutes after that refresh, as
`base-refresh:queued-behind#N`; that is what keeps a train's order. A ready,
current pull request outside the train merges past it on its own evaluation.
Each such merge moves the base and sends the front back for another refresh
and CI run, so three things keep a train from starving:

- the front keeps its slot and its place, and is refreshed again as the
  front;
- the time the pass cost does not count against `front_green_within` (the
  window restarts at the merge that passed it);
- after `auto_merge.merge_train.front_max_passes` such merges in a row
  (default `3`; `0` is no limit) the front merges first, and the next
  unrelated pull request waits for it like a train member.

The count is on the front's row while it refreshes again
(`base-refresh:preparing:passed#<times>/<limit>`: "merge train front:
refreshing on the new base again, passed 1 of at most 3 time(s) by pull
requests outside its train") and in the INFO line `merge train front passed
by a pull request outside its train`.

**What to expect on a base under the hive's own rule.** With
`skip_disjoint_refresh` off (the default), every merge makes every other open
pull request behind, whatever files it touched, and a behind pull request is
not merged without a CI run on the new base. So the base merges **one pull
request per CI cycle**, in train order, plus the pull requests that happen to
be current already. Raising `max_concurrent_refreshes` does not change that:
two fronts refreshed side by side finish CI together, the first merges, and
the second is behind again and pays a second refresh and a second CI run. It
buys no merges and costs heads, so leave it at `1` while
`skip_disjoint_refresh` is off. More than one merge per CI cycle without
merging anything untested on its final base needs the merged results to be
tested as a stack, which is what GitHub's merge queue does
([native-merge-queue.md](native-merge-queue.md)).

**Several merge trains per base.** Where only the hive's own current-base
rule applies, the fronts of trains whose files are disjoint may refresh side
by side, at most `auto_merge.merge_train.max_concurrent_refreshes` per base
(default `1`, which is one refresh at a time as before). Disjoint is the
existing independence test: no shared path that can affect a build or test,
no shared or blocked claimed issue, diverged heads. A pull request that
overlaps nothing is a train of one: with a slot free it is not queued behind
another train's front or that train's waiting members, and the oldest such
train takes a freed slot first. Where GitHub itself requires up-to-date
branches the cap is 1 whatever the setting says, because only one head can
merge per tip of such a base. Raising the cap alone does not save CI runs on
a base that is not strict: a front refreshed beside another is behind again
once the other merges, unless `skip_disjoint_refresh` below lets it merge as
tested.

**A disjoint base move can be skipped: an opt-in, off by default.** It is
the owner's switch and nothing else in the hive turns it on or behaves as if
it were on. With
`auto_merge.merge_train.skip_disjoint_refresh: true` a behind head counts as
current when every commit the base gained since the pull request's merge
base touches no file the pull request changes, and the INFO line `automerge
head treated as current` carries `reason="behind only by commits touching no
file the pull request changes"`. It never applies where GitHub requires
up-to-date branches or the repository is listed in
`auto_merge.require_current_base`, never past
`auto_merge.merge_train.skip_disjoint_max_base_commits` base commits behind
(default `10`; merge and release commits count too), and never when the base
delta touches a build or dependency file (`go.mod`, `package.json`, a
workflow, a Dockerfile, a Makefile and the like). It fails closed exactly like the changelog-only rule below. What turning it on
risks: two pull requests that touch different files can still break each
other (a renamed function, a changed interface, a package or dependency one
of them relies on), and comparing file names does not see that coupling. The
pull request then merges on a base it was never tested against, and the
break shows only in CI on the base after the merge, for every open pull
request. Raising `skip_disjoint_max_base_commits` lets the skip keep up with
a base that gains more than 10 commits in one CI run, and widens that risk:
the further the base has moved, the more untested combinations a merge can
carry. It is the risk GitHub accepts on any base that does not require
up-to-date branches.

What is not merged yet: the ready members of overlapping pull requests (the
train seats of "Merge train: ready PRs lead" below) and the refresh slot are
still two stores. They follow the same rules (a member that is not ready
holds no place, a parked or pushed front gives way, the hive's own refresh
does not eject, one bound per wait), and a pull request holding the refresh
slot is not seated in a ready train at the same time.

**A changelog-only base move does not make a head stale.** When the head is
behind, the current-base gate (`currentBaseGate` in
`src/pkg/github/automerge/automerge_current_base.go`) also compares the PR's
merge base with the base tip. If every file changed there is the root
`CHANGELOG.md` or lies under the root `changelog.d/` (the
`changelogOnlyFile` and `changelogOnlyFragmentDir` allowlist), and the PR
changes none of those same files, the head counts as current: it is not
refreshed and does not join the train, and the INFO line `automerge head
treated as current` carries `reason="behind only by changelog-only commits"`.
The release gate's CHANGELOG-only merges therefore no longer re-run every
workflow on every green head. The rule fails closed: a missing merge base, an
API error, a compare that is not `ahead`, an empty or possibly truncated file
list (`compareFilesResponseCap`, GitHub's 300-file limit), or any other path
leaves the head stale and refreshed exactly as before.

**Ownership serializes refreshes, not ready merges.** A successor that is
already current-base, CI-green and reviewed passes every normal merge gate
without waiting for a refreshing owner. A behind successor cannot skip testing.
Train sibling refreshes and client-side follow-up/relay/supersession updates
defer to the refresh owner on these repositories; opted-out repositories retain
their previous behavior.

A refresh the App makes this way is cheap for CI on this repository: the
heavy Docker multi-arch, FOSSA and Mutation jobs skip a head whose only
change is that verified base merge, while every required context still
reports. See [Refresh-only heads](ci-refresh-only-heads.md).

When a front merges, closes or gives its slot up, a pull request recorded as
queued behind it is pointed at the front that holds the slot now, or reads
`base-refresh:front-left` when none does, in the next stage pass, also when its
own lane had no opinion on it in that pass. The hive's own pull requests in that
state are also evaluated from the other lanes' full passes, in the
[merge order](#merge-order), at most
`auto_merge.merge_train.requeue_turns_per_pass` per pass, because their own
lane's full pass comes round far less often
([#26371](https://github.com/hivecommons/hive/issues/26371)). One that waits for
the slot itself (`base-refresh:refresh-slots-in-use` or
`base-refresh:github-requires-current-branch`) gets the same turn once no pull
request holds the slot.

Ownership and first-admission FIFO tickets live in `/data/base-preparation/`,
with per-destination file locking and atomic durable snapshots. An update
identity (PR/head/base SHA) is recorded before the request, across lanes,
concurrent sweeps and restarts. An unchanged unresolved pair waits; after the
existing mutation-reconciliation TTL it can retry only with an authoritative,
still-identical head and the API's expected-head guard. Accepted updates must
complete their normal current-head gates; no approval is transferred.
Release occurs on merge, closed/missing/retargeted/draft/conflicting/held heads,
failed checks, rejected review, or lost admission. An unresolved refresh or active
repair keeps exclusive ownership. A completed refresh whose new head has known
pending CI/review can yield to an independently ready successor under the
[readiness-first preparation gates](../../docs/readiness-preparation.md); the
former owner retains its ticket, original priority and attempt deduplication.
The same holds for an owner whose CI and review are green and that only waits for
a workflow run the merge gate still holds (`ci-in-flight:<workflows>`, see
[CI-aware merge gate](#ci-aware-merge-gate) — an advisory run, or one the gate
cannot prove advisory where `required_checks` is not declared), on a base where
`auto_merge.merge_train.skip_disjoint_refresh` is on and when the successor's
merge leaves the owner as tested. An owner in a lane without a readiness
reading, such as the contributor lane, keeps the slot. With that setting off
(the default) the owner keeps the slot, because each merge past it would cost it
another refresh and start the run again. What the merge itself waits for is the
same either way.
Pending ownership remains bounded by the existing review-pending dwell (its
default when stall detection is disabled), so a genuinely hung owner yields to
successors.
Every full pass of the trusted-author and contributor lanes also settles the line:
a waiting ticket leaves when it expires or its pull request is no longer open on
that base (merged by Tide or a person included), and a front past its window gives
the slot up when others wait. This does not depend on any orchestration mode.
Ordinary waiting tickets are removed when their head changes or stops qualifying;
yielded owners retain their tickets through pending CI/review observations.
Admission provenance prevents a different lane's non-admission from revoking
the owning lane's reservation or FIFO ticket. An old waiting ticket reserves
order only: its head must qualify afresh in its lane before becoming owner.

**Refreshes coalesce, and a ready owner is not overtaken.** Two bounded waits
keep the front from being refreshed over and over
(`src/pkg/github/automerge/automerge_base_preparation.go`):

- *No re-refresh while the last refresh's CI runs.* When the owner is behind
  again and its live head is the result of its recorded bot refresh, the next
  refresh waits with reason `base-refresh:coalescing` (INFO `automerge base
  preparation refresh coalesced`) while required CI on that head is still
  pending or not yet reported. A new refresh would cancel that CI and pay for
  it again. The refresh goes ahead as before once that CI finishes (green or
  red), when the base commits since the refresh touch any file the PR changes,
  when that delta cannot be read or may be truncated, for a repair owner, and
  once `preparationRefreshCoalesceMaxWait` (30 minutes) has passed since the
  refresh.
- *A green, reviewed owner merges first.* The exception to "ownership
  serializes refreshes, not ready merges" above: when the owner is CI-green
  and approved on its completed refresh, any other PR reaching the
  current-base gate for that destination, even one already current and ready,
  holds with `base-refresh:queued-behind#<owner>` (INFO `automerge base
  preparation successor held`). Letting it merge first would move the base
  under the owner and send it back for another refresh, CI run and review,
  which kept the front perpetually behind. An owner whose CI or review is
  still pending holds nothing, so the readiness-first yield is unchanged. The
  hold also ends `preparationRefreshCoalesceMaxWait` after the owner's
  refresh, and any failed read, a repair owner or an invalid owner holds
  nothing.
- *An App-authored owner is evaluated at the cadence of the lanes that wait
  on it* ([#26044](https://github.com/hivecommons/hive/issues/26044)). Only
  the self-authored lane evaluates an App-authored PR, and on a busy hive its
  full pass comes round less often than the 30-minute hold above lasts, so a
  ready owner sat unevaluated until a successor merged and made it stale
  again. Each trusted-author and contributor lane pass over a repository now
  ends by running the self-authored lane on the App-authored owner of every
  destination its listed PRs target (INFO `automerge base preparation owner
  given its turn`, with `from_lane`). The owner passes every gate of its own
  lane; only when it is looked at changes. A turn is given at most once per
  `preparationOwnerTurnMinInterval` (2 minutes) per destination, its merges
  count against the calling lane's merge budget and reach that lane's audit
  hook, and nothing runs when the self-authored lane is off for the hive
  (`auto_merge.self_authored` off or ACMM below L6), when the pass's merge
  budget is spent, or when the owner belongs to another lane (that lane
  already evaluates it).
- *The owner waits for a busy destination guard.* The guard that serializes
  final admission per destination is a try-lock: a PR evaluated while another
  lane holds it is skipped with `base-refresh:merge-guard`. For the
  refresh owner that skip cost a whole pass, so the owner retries
  every 250 ms for up to 20 seconds; it reads nothing about the PR until it
  holds the guard. Every other PR of a lane pass waits too, for up to 5
  seconds each and 30 seconds over the whole pass; past either bound it is
  skipped as before. The PR is read again under the guard, so nothing read
  before the wait admits it. If the guard stays
  busy the owner is skipped as before and INFO `automerge base preparation
  owner lost its turn to the destination guard` is written every time (the
  lane's own skip line is logged once per PR and then drops to DEBUG).

The persisted owner head is the **admitted source head**, so a different live
head is not by itself a stale reservation: an App-authored refresh preserves
that source and its write-ahead attempt while the new head earns CI and a fresh
review. Required-green alone does not release ownership or confer approval.
State-changing lane observations re-read the head/base, author, policy labels
and review inputs outside the preparation lock, then compare the persisted
owner/attempt or exact waiting ticket before settling it. Superseded callbacks
cannot release a newer reservation or rewind a yielded head. An accepted refresh
whose expected head is still live remains exclusive through the existing
mutation-reconciliation window, even if an older evaluation reports failure.
Unavailable or changed evidence retains ownership for normal reevaluation;
neither this validation nor a dashboard snapshot forcibly clears the queue.

Audit logs use `automerge base preparation selected`, `refresh claimed`,
`waiting`, `released` and `completed owner yielded`, with repository, base, PR,
head/base SHA where relevant, and release/skip reason. `automerge update-branch` and the sweep's
`updated_branches` count actual successful refresh effects; queued/preparing
reasons do not consume the branch-update budget. Ready-only train seating and
reviewer dispatch scheduling are separate policies.

The review planner observes the durable refresh owner once per destination
per pass. Only its exact live, CI-green, mergeable head with a verdict still
owed receives `base-preparation` review priority; it does not need a ready train
seat. A refreshed head must pass the existing App-authored base-refresh proof:
the attempted head is preserved, the merged base lies on the destination branch,
and the PR's content is unchanged. The actual merged base can be newer than the
attempt's recorded base SHA; this remains valid after a restart without rewriting
ownership. An author's content push or amended merge cannot inherit priority.
Closed, held, retargeted, released and expired owners receive no promotion.
Observation is read-only and performs GitHub reads outside preparation locks.
Busy valid reviews are never interrupted. After a confirmed refresh review
handoff, other non-pending heads promoted by the existing three-cycle starvation
rule go first as `base-preparation-fairness`; their confirmed service restores
refresh preference. Unrelated deliveries cannot clear the owed yield. This
uses the existing dispatch history, survives restarts, and prevents successive
owners from indefinitely starving aged work. Without an active eligible owner,
the existing review order is unchanged. Priority is not review approval or merge
eligibility: normal label, model, current-head verdict and merge gates still run.
`review swarm kick planned` exposes `priority=base-preparation`; the normal
waiting reasons continue to expose reviewer/parallel-slot exhaustion.
`automerge base preparation observation skipped` with
`reason=unverified-app-base-refresh` records a failed refreshed-head proof.

Human pushes, direct merges and external automation can still move a base.
Such a move is coalesced until the refresh owner qualifies again; it must
then refresh and re-pass current-head gates if still behind. This scheduler
cannot stop external writers and does not relax strict current-base checks.
Deploying the changed hive binary activates the policy; no agent, memory,
review, CI, hold or authorization setting needs changing.

### Agents leave merely-behind PRs to the owner; ci-maintainer measures churn

The refresh owner above is the only thing that refreshes a PR that is
merely behind. Agent prompts say so: the ci-maintainer and quality lanes
(item 4 of "CI Throughput and Merge Order" in every
`src/pkg/policies/defaults/ci-maintainer*.md` and `quality*.md` variant) and
the scanner's conflict section in `scanner-full.md` no longer call
`update-branch` / `update_pull_request_branch` on a PR that is only behind,
even when it touches the files of a change that just merged. A refresh by
anyone else reruns every pull_request workflow and cancels the run in
flight, which sends the owner back to the start. Agents touch a behind
branch only to repair a real conflict (`CONFLICTING` / `DIRTY`, or
`git merge-tree` exit 1), and the shared-baseline helper's `MERGE_BASE`
repair of a red check still applies. When an agent cannot tell whether the
gate applies to a repository it assumes it does; where the gate is off, the
merge train already updates overlapping siblings. `TestPoliciesDoNotRefreshMerelyBehindPRs`
in `src/pkg/policies/ci_throughput_test.go` keeps the old instructions out.

`ci-maintainer-full.md` also carries a standing **Merge Churn** goal: once a
week it measures the primary repository's last 7 days (at most the 100 most
recently merged PRs), writes one `merge churn: week of <date>` bead, and
keeps one open `[ci-maintainer] Merge churn over threshold in <owner/repo>`
issue while any threshold is crossed (a comment per new week, closed after a
full week back under every threshold).

| Measure | Name | Over threshold when |
| --- | --- | --- |
| App base refreshes per merged PR | `refreshes_per_merged_pr` | mean above 1.5 |
| pull_request runs cancelled on a head a refresh replaced | `refresh_cancelled_run_share` | above 20% of the week's pull_request runs |
| Releases published per day | `release_merges_per_day` | above 6; informational only (never over threshold) on a line that releases automatically per merge, where the two refresh measures carry the cost |
| Latest approving review to merge | `approval_to_merge_median` / `approval_to_merge_p90` | median above 4h or p90 above 24h |

### CI reporting reconciliation

An unfinished check that blocks CI is not green merely because its Actions
workflow ended. PR CI evaluation reports `ci-reporting-stalled` for blocking
check runs, including when there is no known required-check list, only after two
fresh, consistent observations separated by a propagation grace. It verifies the exact
current PR head, Actions App/check/suite provenance, owning workflow execution,
latest attempt's job-to-check URL, and a final head/base/attempt consistency read.
A newer execution, changed head, unsupported provider or unavailable API cannot
be used to declare a stall. Ordinary queued/running workflows remain ordinary
pending CI, regardless of elapsed time. Workflow success does not fabricate a
successful check; workflow failure and pending job/check reporting remain
separately visible.

The structured `CIReportingObservation` and existing reason tooltip identify
the check, run, latest attempt, job, conclusion and observation time. API refusal
is `ci-reporting-unverified`, not green. The stage remains CI-pending-compatible,
and all current-head review, authorization, hold and merge gates remain intact.
Commit-only/base observations retain their existing behavior. No rendering API
polling is added: evaluation uses an identity/PR/head/check-set-scoped, bounded
single-flight cache. `HIVE_CI_REPORTING_RECHECK` and `HIVE_CI_REPORTING_GRACE`
default to five minutes; verified check/workflow events request a refresh bounded
to once per minute. Duplicate deliveries cannot shorten grace; cold restart
requires fresh consistency observations again.

**The hive re-runs the stalled job once** on its own (App-authored) pull
requests ([#29015](https://github.com/hivecommons/hive/issues/29015)). On a
confirmed stall on the current head it asks GitHub to re-run that one job,
under the `ci_rerun` write-back gate, holds, CI pressure and runner-queue
limits, and only while the run has had at most `auto_merge.ci_rerun.max_per_head`
attempts (default two). This is one of the `ci_rerun` re-runs:
`auto_merge.ci_rerun.enabled: false` switches it off with the others, and the
verdict keeps the ask a person recorded. The direct re-run is no looser than
the workflow it falls back to: only a finished `pull_request` run that concluded
`success` or `failure`, and only the job of that run and attempt GitHub still
shows unfinished with a conclusion, is re-run, so a run a person cancelled and a
push run are never re-run. Where GitHub
refuses the App, the request goes to the repository's `ci-rerun-request.yml`
with a `job_id`; an older copy of that workflow answers "nothing to do" for a
green run, and a person is then asked. While the re-run is pending the row says
which check is stuck and that the hive re-runs its job, and nobody is asked. The
check is never counted as passed: it stays pending until the new attempt
reports. The row never claims a re-run that was not asked for: while CI
pressure parks the repo, while the runner queue is saturated, or when the run
has moved under the recorded observation, the hive asks nothing that pass and
the person's ask stands until a later pass.

**A person is asked only when that fails**: the re-run is refused or cannot be
made, the request is not answered within ten minutes, or the job stalls again.
Other authors' pull requests are asked about as before. When the contributor
lane refuses the merge relay on a confirmed stall, the merge classifier
attaches the stalled observation the CI evaluation recorded for that exact head
to the verdict (`ci_reporting_stall`); so does any pull request whose CI reads
pending, unless it conflicts with its base. The dashboard puts the ask in the
your-turn inbox (`ci_reporting_stalled`), on the Overview card's Other reason
row and in the Activity monitor's Waiting on you list, naming the check, run and
attempt and the `gh run rerun` command for the job. It reads only that
observation, never reason text. Do not rerun all CI or rebase to hide reporting
failure.

The hive remembers its one re-run per head and check in memory. GitHub's rerun
calls take no fencing or idempotency token, so this is not exactly-once across
restarts or failover: the run's attempt count is the bound that survives them.
Only the hive whose App opened the pull request asks. App permission changes are
not prerequisites for detection.

### Merge train: ready PRs lead

Every lane groups its candidates on one base whose changed files overlap
into a **merge train** (`auto_merge.merge_train.*`, [#15117](https://github.com/hivecommons/hive/issues/15117))
— the exception is a base that `auto_merge.train_pull_request` serves, where
the ready pull requests of a lane ride one train whatever files they touch
("The train pull request" below) — and merges one front at a time; the
siblings park at stage/080 with lane
reason `merge-train:queued-behind#<front>:<pos>/<size>:…` and, the moment
the front merges, the incoming front is update-branched (`behind`) and a
conflicting sibling is handed to the rebase resolver (`dirty`), so the next
front is evaluated on a current base and no member further back gets a new
head before its turn. Hive's
own repo also runs the current-base gate (`require_current_base`), which
holds a behind head until the update lands. On current-base-gated repositories
the separate refresh owner above refreshes the next admitted head, rather
than refreshing every waiting sibling when a front merges.

**Dependency-bot branches are the bot's to rebase.** A PR whose head ref is
`renovate/*` or whose author is `renovate[bot]`, `dependabot[bot]` or
`mergeraptor[bot]` never gets a hive commit merging its base: no lane
update-branch, no current-base refresh, no merge-forward, no merge-train
update or rebase request, no trusted-author fixer rebase, no adopted-PR
recovery update and no `hive-merge --update-branch`. Renovate stops rebasing
a branch for good once another identity has committed to it
([projectbluefin/utah#1097](https://github.com/projectbluefin/utah/pull/1097)).
A behind bot branch holds as `behind` (logged once per head as `leaving the
base sync to the bot`) until the bot rebases it — Renovate does so on its own
when the repository requires up-to-date branches, and resolves conflicts on
its own. On a repository gated only by `require_current_base_default` (no
GitHub up-to-date rule, so no bot rebase is coming) such a head merges as
tested, like a head the App may not write.

The train's order is **readiness first**. Each pass the lane sorts the
members by what it last saw of their heads: a head at the merge gate —
green, approved, soaking or waiting on a sweep — leads; a head the lane has
not evaluated since it was pushed comes next (so it is evaluated and
sorted); a head still at CI / Review trails; a blocked head (red required
check, terminal hold) trails everything and never fronts. Within a tier
clean-mergeable leads a behind head, and the rest is the [merge
order](#merge-order): a starred or end-user item, then age from the issue the
pull request closes, then number. The exception is a base that
`auto_merge.train_pull_request` serves, where the members its
batch carries lead whatever files they touch: they come before that order,
so the pull requests the train pull request lands front the train and a
ready same-file sibling outside the batch waits behind them. The
order is recomputed every pass, so a member that turns green moves up and
one that turns red moves back. The front of a train is therefore always a
ready member when the train has one; a train whose every member is still
short of the gate has a *provisional* front, and the Activity Monitor says
so rather than reading "1st in the merge queue".

This replaced the age-first order after hive's own #15741, still at CI /
Review, led #15748 and #15755 — both green and queued at 080 — and nothing
merged until its checks finished. In the Activity Monitor only members at
080 and beyond ride a train chip in the *Merge queue* column; a member still
at CI / Review keeps its chevron in its own column with a muted
"train · joins behind #N when green" note.

**Membership is ready-only** ([#15825](https://github.com/hivecommons/hive/issues/15825)).
The rule: *items that have not passed the review or CI is not green should
not be (a) ready for merge, (b) in a merge train.* A PR takes a seat only
while its **current head** is green, has every required perspective
verdict recorded, is mergeable, not conflicting and not held. A PR that
shares files with a train but is short of that is a *candidate*: the
tracker keeps the overlap note, but it holds no position and is never the
front. A member that regresses — new push (head moved), CI pending or red,
a verdict owed again, a conflict with the base — is **ejected** on the
next evaluation (one INFO line `merge train: member ejected pr=N
why=head-moved|ci-pending|ci-red|verdict-owed|conflicting`), the next
ready member fronts and merges, and the ejected PR re-enters in its place in the [merge order](#merge-order)
once it is ready again. Its tracker row drops back to the CI / Review
column (never the *Merge queue* column) with a caption that says what is
owed ("left the merge train — new push, CI re-running after push") and a
gray lineage pill ("left merge train · pushed 3m ago"). Among ready
members the order is the readiness tiers above, then the [merge
order](#merge-order). The one
exception is a member the train itself made dirty by merging the front
ahead of it: it keeps its seat (trailing every clean member) while the
resolver rebases it, so the rebase keeps its place in line. Its row still
shows in the CI / Review column while the rebase runs ("Rebase queued ·
attempt 1/2" until a worker is handed it, then "Rebasing · attempt 1/2"): the rebased head has no CI or verdicts yet. The tracker's train
header counts seated members only — a candidate or an ejected row never
adds to "merge train · N PRs" — and a seated row always reads its seat
("Merge train · 2nd of 2 · behind #15771"); "checking now" is said only
of the PR the sweep is evaluating at that moment.

**A seat survives the hive's own base update**
([#26252](https://github.com/hivecommons/hive/issues/26252)). The head move
that ejects a member is a push by someone else. When the lane itself brings
a seated head up to date with its base (the front it found `behind`, or the
incoming front the train updates after the front merges: only that one,
since [#26258](https://github.com/hivecommons/hive/issues/26258) a member
further back is updated when it fronts, not once per merge ahead of it;
a conflicting member still gets its bounded rebase request), the seat follows the
refreshed head and keeps its place while CI runs on it, for at most
`auto_merge.merge_train.refreshed_seat_window` (default `30m`) after the
update. The members behind it keep waiting and are not
updated in turn. A red check, a review owed on the refreshed head, another
push, or CI still running past that window ejects it with that reason, as
above. Before this, on a base branch that requires up-to-date branches,
where every front is behind after any merge, each sweep updated the front,
ejected it as `head-moved` on the next one and handed the front to the next
member, which was behind too: the train rotated one update and one CI run
per sweep and nothing merged, and the refreshed head, green and current,
was held as `merge-train:admitted#N` behind a front that could not merge.

### Merge train tested as a stack

On a base under the hive's own current-base rule every merge leaves the
other ready pull requests behind, and a behind head merges only after a
refresh and a CI run. The base therefore merges about one pull request per
CI run. With `auto_merge.merge_train.stack` on for a repository
([#26315](https://github.com/hivecommons/hive/issues/26315)) the next few
ready members are tested together instead, on throwaway branches the hive
creates and deletes. It is **off** until a repository is listed, and while it
is off nothing on this page changes.

For a base tip B and ready members m1, m2, m3 in train order the hive builds
three refs, `hive-train/<base>/<id>/<n>`: B + m1, B + m1 + m2 and
B + m1 + m2 + m3. Each member is applied the way its merge will land it (a
squash as one commit, a merge commit as one), so ref n has the tree the base
will have once m1 to mn have merged. CI runs on every ref at the same time.
When ref 1 passes, m1 is merged the ordinary way; the base now has ref 1's
tree, which is what ref 2 was built on, so m2 may merge on ref 2's result,
and so on.

**What is guaranteed.** A pull request merges only when the exact tree the
base will have afterwards has passed the checks the repository listed.
Immediately before the merge call the hive reads, fresh: the ref's checks,
the base tip's tree (it must be the tree the ref was built on), the pull
request's head and merge method (they must be the ones the ref was built
from), and GitHub's own test merge of that head onto that tip (its tree must
be the ref's tree). Any difference and nothing merges; the refs it affects
are deleted and built again. Alternatively, a head that already contains the
base tip merges on its own checks, as it does without stacking. Every hive
path that lands a pull request makes this last check, not only the lanes: a
`hive-merge` relay merge and the dashboard's merge-now ask it right before
their own merge call
([#26341](https://github.com/hivecommons/hive/issues/26341)), so a merge
whose result is not the tested tree is refused with the stack's reason, and
one that passes it is recorded as the stack's own.

**What is not.** GitHub's merge call can be made conditional on the pull
request's head but not on the base. If somebody outside the hive merges in
the moment between that read and the merge call, the pull request lands on a
base it was not tested on. The hive's own merges are serialized per base and
cannot do this to each other. The next pass sees the difference, logs it at
WARN (`merge train stack` `event=mismatch`) and voids the stack. The
current-base rule without stacking has the same window.

**No pull request gets a new head.** Reviews, sign-offs and approvals stand,
because the branch never moves. Every other gate of the lane (review verdict,
holds, change requests, DCO, soak, human-merge paths, release holds) is asked
on the pull request's own head exactly as before; only "does the branch
contain the base tip" is answered by the ref instead.

**The front that prepared the base still merges first.** The [base refresh's
front order](#base-refresh-on-the-merge-train-one-refresh-owner-no-ready-work-blockade)
is unchanged: a green, reviewed front holding the base's refresh slot — a
pull request the stack cannot serve, such as a fork's — merges before the
stack's members, and `auto_merge.merge_train.front_max_passes` still bounds
how many may pass it. A member proven in the stack waits for that front with
the ordinary `base-refresh:queued-behind#<front>` reason, so merging it does
not send the front back for another refresh and CI run. As without the
setting, a member that shares no build-affecting file with the front may still
merge past it until that limit is reached, and the wait ends 30 minutes after
the front's refresh. The queued lane follows the same order for the members it
has in the stack, and its merges count toward the limit.

**One stack per base.** Pull requests that share no files stand in the same
stack. Two stacks side by side on one base would void each other: the first
merge of either changes the tree the other was built on. Order is the
[merge order](#merge-order) among members that are ready; all of them ride the
stack, so its first rule does not apply.

#### Where it works

| Base | Stacked? |
| --- | --- |
| The hive's own current-base rule only (`auto_merge.require_current_base`, or its default), squash or merge-commit merges | Yes |
| The same, and GitHub also requires status checks on the pull request, without requiring up-to-date branches | Yes. GitHub judges those on the pull request's own head, where they are already green |
| GitHub requires branches to be up to date | No. GitHub judges the pull request's head, and a result on another ref does not change that. One refresh at a time, as before |
| GitHub's native merge queue handles the base | No. Use the [native queue](native-merge-queue.md); it does this itself |
| The hive's serialized lane, or rebase merges | No |
| A pull request a trusted merger queued for auto-merge (the queued lane) | Yes, when the lane is not the serialized one. It takes its place in the stack like any other member, because each of its merges would otherwise void the stack; the queue's own gates (the merger's approval of the exact head, the self-merge ban, holds) are still asked on the pull request's own head |
| A pull request from a fork | No, that pull request is refreshed on its own turn. A push to a branch of the repository runs its workflows with the repository's secrets, which a fork's code must not get |
| A pull request that changes workflow files the App may not push | No, that pull request is refreshed on its own turn |
| No current-base rule at all | No. There is nothing to replace |

A pull request on the one-at-a-time path, a person's merge and a merge by
Prow Tide all move the base, and each voids the stack that is being tested.
The hive's own merges outside the lanes merge nothing untested either:
`hive-merge` and the dashboard's merge-now make the last check above. A
refused one waits for the stack — a relayed request parks on the reason,
like pending CI, and asks again — and one that passes lands either the
tested tree, recorded as the stack's own so the members behind keep their
proofs, or a head that is already current, which merges on its own checks as
without stacking and voids the stack like any other base move. On a base
where most merges are made by people or other bots, stacking spends CI
without gaining much.

#### Opting a repository in

1. **Make the required checks run on the refs.** Add the namespace to
   `on.push.branches` of every workflow that produces a check you will list:

   ```yaml
   on:
     push:
       branches: [main, 'hive-train/**']
   ```

   A `paths:` filter on that `push` trigger can keep a workflow from running
   for some changes; the check is then missing and the ref proves nothing. A
   job that only runs for `pull_request` events (`if: github.event_name ==
   'pull_request'`) is skipped on a ref, and a skipped check is not a pass.
   Jobs that publish or deploy on `push` must stay limited to their own
   branches.
2. **List the repository and its checks** in `hive.yaml`, with the names as
   they appear on a commit. List everything a pull request must pass there: a
   check left out is not verified on the merge result.

   ```yaml
   auto_merge:
     require_current_base: [acme/widget]
     merge_train:
       stack:
         repos:
           - repo: acme/widget
             required_checks: [build, test, lint]
   ```
3. The App needs `contents: write` (it has it where it merges) and
   `actions: write` to stop the runs of refs it discards. Without the second,
   those runs finish unread.
4. Leave `hive-train/**` and `hive-train-scratch/**` out of branch rules that
   would stop the App from creating or deleting them. The scratch branch is
   where a ref is put together; its commits carry `[skip ci]`.

#### When something does not pass

- **A required check fails on ref n.** Member n leaves the stack and goes
  back to its lane as `required-check-failing:<check>`; its row names the
  check and the members it was tested on top of. Members ahead of it go on.
  Members behind it were tested on a tree that will never exist, so their
  refs are built again without it. It is tested again when its head changes.
  With `rerun_failed` on, one more run is made first.
- **A required check does not report, or is skipped or cancelled.** The ref
  is not a proof and nothing merges; the row names the check. After
  `proof_timeout` the hive logs `event=pause` at WARN and the base goes back
  to one refresh at a time for six hours, because a check that never reports
  is a matter of setup, not of one pull request.
- **A member does not merge on top of the ones ahead.** It is left out until
  the base moves, then tried again.
- **A member is first and proven, and its lane does not merge it** within
  `proof_timeout`: it stands aside for as long, and the others go on.
- **The hive restarts.** The stack and its proofs are on the hive's volume and
  go on from there. A ledger that is lost or unreadable costs a rebuild, never
  a merge without proof.
- **The setting is turned off,** or GitHub turns out to require up-to-date
  branches: the refs are deleted on the next pass.

While the hive's merges are paused or held for a release nothing is built and
nothing merges.

#### What it costs

With depth k and no failures: one CI run of the listed workflows per member,
the same as the one refresh each member costs today, but k of them at the
same time. A failure at position j wastes the k - j runs behind it.

API calls per merged pull request: seven writes (two commits, two branches,
one merge, two deletions) and five reads at the merge. While CI runs, one read
of the base and one or two per unfinished ref every `check_every`: for three
members and a 40-minute CI run about 50 to 90 reads a round, 17 to 30 per
merged pull request. A discarded ref adds one read and one call per run it
stops.

Between those reads a member whose ref is still running, or which waits for a
place, is not evaluated by its lane, so a sweep spends no calls on it.

#### Following it

The row reads, for example, `merge train · position 2 of 3 · tested on top of
#101 · required checks running`. The lane reason behind it is
`base-refresh:stack:<state>:<position>/<of>:<on top of>:<check>`. Every build,
proof, merge, discard and ejection is one `merge train stack` log line with the
base's running totals: `rounds` (CI cycles), `merged`, `refs_built`,
`refs_wasted`, `ejected` and `heads_pushed`, which counts branch updates the
hive made to a stacked pull request and must stay 0.

The same numbers are on the dashboard, so following a stack needs no log
([#26342](https://github.com/hivecommons/hive/issues/26342)). The Activity
Monitor's **Merge queue** popover carries one block per base with a stack:
each ref being tested with its member and what its checks say, the
repository's required checks, and the base's totals — members merged per CI
cycle, refs built, refs wasted, members ejected, and heads pushed to stacked
pull requests. The totals name the two numbers to compare with the
one-at-a-time refresh: merges per CI cycle (1 there) and heads per merged
pull request (at least one refresh head there; 0 here, and it must stay 0).
A base whose repository turned the setting off keeps its block with its
totals until the ledger is empty, marked `stacking off`.

The eight settings are on **Settings → Auto-merge → Merge train**: the
per-repository opt-in with its required checks and depth, the hive-wide
depth, the stacks per repository, the one re-run of a failed ref, the proof
timeout and the read interval. A repository left on with no check named is
refused on save, exactly as hive.yaml is refused at load.

### Merge trains seen early: every open head compared

The merge train above starts at the merge queue: a pull request has a place
in it only once it is green and approved. `auto_merge.pr_overlap.*`
([#26250](https://github.com/hivecommons/hive/issues/26250)) compares the
heads of **all** open pull requests of a repository as soon as each head is
listed, so the same trains are visible while their members are still at CI or
review. The comparison itself reads and reports: it changes no merge gate
and no review gate, and the lanes merge exactly as before. The hand-out
order that is built on it is described under
[Outside merge trains first](#outside-merge-trains-first).

**Cost: one read per head, none per pair.** Each automerge lane pass reports
every pull request it lists to the comparison (`observePROverlap` in
`src/pkg/github/automerge/automerge_pr_overlap.go`). For a head it has not
compared it reads `GET /pulls/{n}/files` once, at most
`max_file_reads_per_pass` (default 10) per pass and repository. That is the
read the merge-train planner makes, and the two share it through the
planner's per-head cache. The answer carries each changed path and its
patch; the hunk headers of the patch are the base-side line ranges. Heads
are then related in memory through an index from path to the heads that
change it (`pkg/proverlap`). A repository with 100 open pull requests costs
100 reads once, spread over ten passes, and one read per push afterwards.

**Four levels.** Two heads on the same base relate at the strongest of:

| Level | Meaning | Predicts a rebase |
| --- | --- | --- |
| `conflict` | A trial merge says the two heads do not merge (below). | Yes, and git said so: whichever merges second must rebase. |
| `same-lines` | They change the same lines of a file, or lines within `adjacent_lines` (default 3) of each other. | Yes: git cannot merge both, so the one that merges second must rebase. Line numbers are counted against each pull request's own merge base, so the answer is off when the base gained lines in that file between the two. |
| `same-file-unknown-lines` | Same file, and the hunks of one side are not known: a binary file, a patch too large for the API to return, the old path of a rename. | Possibly. |
| `same-file` | Same file, hunks apart — or a trial merge that says the two merge. | No. Git merges both; on a base that requires up-to-date branches the second needs a branch update, not a rebase. |

`conflict` is the only measured level; the other three are predictions from
the file lists. Every related pair in `head_overlap.with[]` carries
`measured`, which says whether its level is a trial merge's answer or an
estimate, so a row never presents a prediction as git's verdict or the other
way round.

**Trial merges on a local mirror**
([#26264](https://github.com/hivecommons/hive/issues/26264)). The hive keeps
a read-only mirror of each repository it compares — one bare git repository
under `auto_merge.pr_overlap.trial_merge.mirror_dir` (default
`/data/pr-overlap-mirror`), fetched over the git protocol, never pushed
from — and a pass every 15 minutes (`pr_overlap_trials`, a sweep) makes the
exact measurements the predictions above cannot:

1. one `git fetch` of the compared heads' `refs/pull/<n>/head` and the base
   branches (no REST call);
2. one `git merge-tree --write-tree` of each compared head onto the base tip;
   a head that conflicts with the base itself is left a prediction until it
   is rebased;
3. one `merge-tree` per pair the file index already relates, **between the
   two heads' merged results, never between the raw heads**: two raw heads
   cut from different points of the base merge against their oldest common
   ancestor, so every commit the base gained in between is replayed as if
   the newer pull request had authored it, and a pull request that merely
   needs a rebase "conflicts" with every pull request opened after it (on
   the v6 queue that turned 6 real conflicts into 108,
   [#9319](https://github.com/hivecommons/hive/issues/9319));
4. for each train, a fold of all members' merged results in member order,
   for the train's `consolidation.trial_merge` (`clean` or `conflict`).

Every measurement is keyed by the base tip it was made against, so a push to
the base re-measures instead of answering for a tip it never saw, and a
measurement ages out with the rest of the store (14 days). The pass spends
at most `max_per_pass` (default 250) `merge-tree` runs per repository — a
repository with 100 open pull requests and 150 related pairs is measured
whole in one pass — and stops before fetching a mirror larger than
`max_mirror_size_mb` (default 2048): nothing is deleted, and an operator
raises the bound or clears the directory. A pair git merged cleanly is
reported at `same-file` with `measured` set — the exact answer says only a
branch update is needed — and such a pair no longer forms a train under
`group_by: lines`. `auto_merge.pr_overlap.trial_merge.enabled: false` turns
the measurements off and leaves the predictions standing.

The measurements replaced the `Open PR Overlap` workflow
(`.github/workflows/pr-overlap.yml`), which did the same trial merges on the
Actions token — per pull request event against every open pull request, and
on a base push for each of up to 60 pull requests, with a comment and a
label write each — and the `conflicts-with-open-pr` label and its sweep went
with it: the exact answer is on the stage tracker, and the self-satisfaction
pass no longer holds a pull request for the label.

**Merge trains.** A merge train is a set of pull requests on one base
connected by these relations: the connected components of the relation
`group_by` selects (`lines`, the default: the two levels that can force a
rebase; `files`: all three). Pull requests with disjoint file sets are in
separate trains, and a repository has as many trains as it has such sets; the
exception is a base that `auto_merge.train_pull_request` serves, where the
ready pull requests of a lane ride one train. A
new pull request that relates to members of two trains joins them into one,
which keeps the lower id; when a merge or a push removes the only relation
between two parts of a train they are two trains again on the next
evaluation. A pull request that relates to no other is in no train and
waits behind nothing. A train's id is `<base>#<lowest member number>`.

**Order.** The members of a train, and the trains among themselves by their
fronts, are ordered by one rule:

1. a member at the merge gate on its current head (stage 080 or beyond, not
   under repair, checks not red) before one that is not: it needs no rework,
   and merging it first costs no extra head;
2. a priority item before an ordinary one;
3. the older pull request before the newer;
4. the lower number.

"Priority item" is the hive's one definition
(`github.PriorityItemClassifier`,
[#26224](https://github.com/hivecommons/hive/issues/26224): starred by a user
whose stars count, opened by a listed end user, carrying a high-priority
label, or one a blocked item waits for ([#29179](https://github.com/hivecommons/hive/issues/29179))) read from the row's `priority_reasons`, the same reasons the
role-work lanes order by
([#26260](https://github.com/hivecommons/hive/issues/26260)). All priority
items are one class: a starred member and an end-user member rank the same,
and the older one goes first. Step 2 has the starvation guard the hand-out
lanes use, `hub.priority_items.ordinary_after` (default 3): among the
not-ready members of a train one ordinary member follows every that many
priority ones (`github.ArrangePriorityItems`), so an ordinary member still
reaches the front instead of waiting behind every priority item; the ready
members keep their lead regardless. The order is recomputed on every
stage-tracker build, so a new star, a label change, a merge or a close is
reflected on the next one.

**What a row says.** `head_overlap` on the PR row of `GET /api/stage-tracker`
names the pull requests it overlaps with and at which level — each with
`measured`, saying whether the level is a trial merge's answer or an
estimate — its position in its train, the members ahead whose merge will
(`rebase_after`) or may (`may_rebase_after`) force it to rebase, and the
members behind that its own merge will force to rebase (`forces_rebase_of`). `note` says the same in one
line: "overlaps #12, #15; in an overlap group of 3 PRs; merging #12
will require this PR to rebase". The Activity Monitor draws it: a muted chip
on the PR row (**overlap group · 3 PRs**) whose hover is the note
([#26260](https://github.com/hivecommons/hive/issues/26260)). Which pull
requests travel together, in what order and on which shared files, is on the
merge train header only
([#27841](https://github.com/hivecommons/hive/issues/27841)).

**Measuring a train.** The comparison counts, per pull request, the heads the
hive has listed for it (`heads`), how many of those followed the merge of a
pull request changing the same lines (`sibling_rebases`), and when the first
head was listed (`first_head_at`). When a pull request merges, these become
one outcome, kept for 14 days. The payload's
`head_overlap.repos[].merged_in_train` and `merged_solo` give, for the pull
requests merged out of a train and for the rest: how many merged, their mean
heads per pull request, the rebases sibling merges caused, and the mean
minutes from first head to merge. These are the hive's own counts: a head
pushed and replaced between two lane passes is not counted, and the minutes
are wall-clock time, not runner minutes.

**Consolidation signal.** Each train carries `consolidation`: the number of
members, the files they change between them and how many of those two or
more members change (`shared_file_share_pct`), how many member pairs change
the same lines, the issues every member closes, the author kind every
member has, and `trial_merge` — `clean` or `conflict` when the members were
merged together on the local mirror, `not-run` until a trial of that train
was made. `candidate` is true when every member closes the same
issue, or every member has the same kind of author and at least
`consolidation_min_file_share_pct` (default 50) of the train's files are
shared. It is a signal for a person. The hive does not consolidate, close
or retarget pull requests because of it.

**Limits.** A repository with auto-merge off has no merge lane, so its
heads are reported by the observe-only pass that already stages its pull
requests (`observeAutoMergeOffRepo`): the same budgeted file-list reads, no
write ([#26260](https://github.com/hivecommons/hive/issues/26260)). A file list longer than 300 files is cut there and the row
says `truncated`. The hand-out of rework and review follows the trains
([Outside merge trains first](#outside-merge-trains-first)); which member
gets the branch update is unchanged
([#26258](https://github.com/hivecommons/hive/issues/26258)); the merge
slot now follows the priority mark
([#26438](https://github.com/hivecommons/hive/issues/26438)). The board's
drawing of these fields is
[#26260](https://github.com/hivecommons/hive/issues/26260); the exact overlap
from trial merges is described below
([#26264](https://github.com/hivecommons/hive/issues/26264)).

### The train pull request: one pull request lands a train

`auto_merge.train_pull_request`
([#26268](https://github.com/hivecommons/hive/issues/26268)) is the other
landing path of the hybrid merge queue, for a base that has no usable native
merge queue: where the native queue tests stacked entries in merge groups,
the train pull request tests them as what they are — one pull request. Off
by default and opt-in per repository and base.

**What it does.** When the front of a train on a served base reaches the
merge point (every lane gate passed), the hive builds one throwaway branch,
`hive-train-pr/<base>/<front>`, by merging the members' **exact heads**
onto the current base tip in train order — through GitHub's own
"Merge a branch" endpoint, so the hive needs no local mirror of the
repository — and opens **one** pull request from that branch. The batch is
the train's first `batch_size` ready members (default 5, capped at 8); a
train of one gains nothing and merges the ordinary way. The pull request
passes through the base's own required checks and review rules like any
other, and the hive merges it with a merge commit, pinned to its head.
Every member's head commit is then an ancestor of the base, so GitHub
marks every member's pull request merged. No member branch gets a new
head: the current-base refresh a behind member would otherwise pay is the
merge the train branch already made, and it is tested on exactly the tree
the base will have. One CI cycle lands `k` members instead of one.

**Which pull requests are ready.** On a served base a pull request is ready
once every gate of its merge lane passed on its current head, including one
that only waits for a base-refresh slot
(`base-refresh:refresh-slots-in-use`, `base-refresh:queued-behind#<n>`). Two
or more ready pull requests in the same lane form one train there, whether
or not they change the same files. A pull request still in its soak is not
ready. A behind head whose train pull request could not be built is not
merged as it is: it waits at `base-refresh:train-pr-not-built` and takes the
ordinary refresh on a later pass
([#26719](https://github.com/hivecommons/hive/issues/26719)).

**No repository CI change is needed.** The train branch is an ordinary
branch and the train pull request an ordinary pull request: the base's own
`pull_request`-triggered workflows report their checks on it. A repository
whose workflows also need to run on the branch itself can add
`hive-train-pr/**` to their `push` triggers, but nothing requires it.

**What the hive checks itself.** GitHub evaluates only the train pull
request, so the hive verifies every member's per-head policy before the
build and again before the merge: open, not a draft, no hold label, no
open change request, its head unchanged, its own required checks green,
the CI-awareness merge gate, and in the self-authored lane the approval
desk — the last two because those lanes ask them only after the point a
waiting member is evaluated to, so the batch asks them for every member
([#26719](https://github.com/hivecommons/hive/issues/26719)). A member
that fails any of these, or comes from a fork (the train branch runs its
workflows with the repository's secrets), leaves the batch, the members behind it still ride
([#28243](https://github.com/hivecommons/hive/issues/28243)), and an open train pull request is
rebuilt without it.

**While it is open.** One train pull request per base, whatever train
built it. A merge that touches a file of the train would void the proof, so
a pull request that reaches the merge point on the base parks instead, with the
lane reason `train-pr:open#<n>` (stage 100, the same merge-queue wait a
native-queue entry gets) naming the pull request that lands it. With
`auto_merge.merge_train.skip_disjoint_refresh` on, a pull request that shares
no file with any member and changes no build or dependency file merges beside
the open train instead of waiting
([#28243](https://github.com/hivecommons/hive/issues/28243)); INFO line `a pull
request that shares no file with the open train merges beside it`. A behind
member of the batch skips its current-base refresh: the train branch
merges it onto the tip itself. The session survives a restart — the
marker comment in the pull request's body is the ledger, and a restarted
hive adopts the open pull request back from GitHub on its first lane pass.
Every lane pass checks on the open train pull request, at most once per
`check_every`: it lands a green one and closes one whose members or base
moved.

**What the hive leaves alone meanwhile**
([#26761](https://github.com/hivecommons/hive/issues/26761)). The hive does
not merge a member on its own (the lanes, the merge relay and the forge
adapter all refuse; a relay request stays queued without spending an
attempt), does not update a member's branch, and does not offer a member or
the train pull request itself as rework or fix work. On a repository Prow
Tide merges, the [Prow self-satisfaction pass](#prow-merge-gate-self-satisfaction-lgtm--approved)
applies no `lgtm` or `approved` label to a pull request that would void the
train, the train pull request included, and logs the skip as
`train-pr:open#<n>`: Tide would merge on those labels within the minute and
void the train ([#27654](https://github.com/hivecommons/hive/issues/27654)).
One that shares nothing with the train lands beside it (see *What may merge
beside an open train*, below) and is labelled as usual. A push or a merge by a
person or another bot is outside its control and voids the train, and so
does a person's own merge from the dashboard; a person's `/lgtm` and
`/approve` still let Tide merge until its query excludes
`lands-with-merge-train` (below). The merge relay holds back
a member and any other pull request that would void the train: one that
shares a file with it or changes a build, dependency or workflow file waits,
queued without spending an attempt, until the train has landed or closed; any
other pull request on the base merges beside it (see *What may merge beside an
open train*, below, [#28780](https://github.com/hivecommons/hive/issues/28780)).

**Keeping Tide off the train's pull requests**
([#27720](https://github.com/hivecommons/hive/issues/27720)). On a
repository Prow Tide merges, an approval used to write `lgtm` and `approved`,
Tide merged the pull request by itself within the minute, the base moved and
the open train was thrown away. The hive now marks the pull requests it will
land with one label, `lands-with-merge-train`, and that label is the only
thing the rest of the hive reads:

- **Who wears it.** A pull request on a base the hive lands with trains,
  that the hive may label, and that is ready to merge (stage 080, 095 or 100,
  with no hold, needs-human or human-merge label), a member of the open
  train, or the train pull request itself. "May label" is the write-back
  gate's answer for a stage label on that pull request: the hive's own pull
  requests, and others only where the gate allows (for example with the
  opt-in label).
- **A pull request the hive may not label rides all the same**
  ([#28243](https://github.com/hivecommons/hive/issues/28243)). It wears no
  label. While it is a member of the open train an approval of it is recorded
  without `approved`, like one that wears the label; at any other time an
  approval writes `lgtm` and `approved` as before.
- **An approval of a pull request in line.** When the pull request wears the
  label and the base is still landed by trains, the approval is recorded and
  writes the hive's queue label but not `approved`, the second label Tide
  needs. The answer reads "Approved, lands with the next merge train." Any
  other pull request is approved exactly as before, so a pull request whose
  merge is a person's (a breaking title, `needs-owner-merge`, a human-merge
  path) is never left with an approval nothing acts on.
- **Taking it off is never refused.** The hive only puts the label where the
  gate allows, and may always remove it: when the pull request leaves the
  merge stages, when the base is no longer landed by trains (the setting is
  off, or the base cools down), and when the repository's lanes stop because
  its auto-merge is off. An approval removes a label it finds on a base no
  train lands, then labels for Tide.
- **The engine's word expires.** The engine reports on every lane pass
  whether it lands a base with trains. A report older than 15 minutes is not
  believed: after a restart before the first lane pass, with the lanes
  stopped or the hive paused, approvals take the old path.
- **Tide's query has to list the label** under `missingLabels` in the Prow
  configuration. Until it does, the label keeps Tide off nothing; the
  approval rule above works without it.
- The Prow self-satisfaction pass skips a pull request that wears the label.
- One lane pass makes at most 20 additions and 20 removals.

The label is not one of the `do-not-merge/*` family on purpose: the hive
reads every label of that family as a person's hold and would park the pull
request it is trying to land.

**What still voids a train.** A merge into the base by something other than
the train, when it touches a file the train changes or a build or dependency
file, or when `auto_merge.merge_train.skip_disjoint_refresh` is off. Such
merges are: a pull request the hive may not label that Tide merges on
its labels (on a repository where the hive writes no labels on pull requests
it did not author, that is every such pull request); a person's `/lgtm` and
`/approve` on a pull request not in line; a person's own merge on GitHub or
from the dashboard; and, until Tide's query lists the label, a person's
`/lgtm` and `/approve` on a pull request in line. With the switch off, on a
base where most merges are of pull requests the hive may not label, a train
may never finish.

**Not yet seen working.** On the hive's own repository no train pull request
has been landed yet: the last step, the hive merging the train pull request
through the REST API with a merge commit pinned to its head, has run only in
tests.

**A member whose checks are only running again.** A label written to a
member re-runs its label-triggered checks for about a minute. On the commit
the train carries that is a wait, not a loss: the train stays open and
merges nothing until the member is green again. The wait is
`member_wait` (default 10 minutes), short because every other merge on the
base waits behind an open train; past it the member leaves, the train is
closed with a comment and built again without it, and the base is not put
in a cooldown.

**Every close says why.** A train pull request the hive closes without
merging gets one comment first: a check that failed, by name; a member that
was merged or closed elsewhere, got a new commit, was put on hold, was asked
for changes or stayed busy; the base moved; the checks did not finish in
time; or merge trains were switched off for the base, in which case the open
train is closed and its members go back to merging one at a time.

**Title and body.** The title starts with the weightiest type among the
members' own titles (breaking, feature, fix, docs, other) and gives their
number, for example `✨ hive train onto v6: 2 pull requests`, so the `PR Type`
and `PR Issue` checks accept it. The body names every member, its head and
the issues in the member's own description. It uses no closing keyword: the
members close their issues.

**Failures.**

- A required check red on the combined tree: the batch is **bisected** —
  halved, rebuilt and retested, about log2(k) builds per broken batch —
  until one member fails alone. That member leaves the train with
  `required-check-failing:<check>` and is not tested again at the same
  head; the rest re-form. When the front half passes and merges and the
  other half is one pull request, that one is the culprit without another
  build: the tree that failed is the new base plus it. A culprit gets a
  comment that names the check and the train, and no lane seats that commit
  in a train again; a new commit puts it back in line
  ([#27720](https://github.com/hivecommons/hive/issues/27720)). Until then the
  culprit is back in "PR in progress" with the failing check named, although its
  own checks are green, so a worker fixes it
  ([#28351](https://github.com/hivecommons/hive/issues/28351)). Where the
  write-back gate keeps the hive off the culprit's pull request, the train
  pull request carries the comment and names it; when neither can be
  written, the commit is not kept out. The hive
  starts splitting once every check of the train has finished, not at the
  first red one. Prow's `tide` status is not waited for: it stays pending on a
  train, which never gets the labels Tide wants
  ([#28351](https://github.com/hivecommons/hive/issues/28351)). A blocking
  state that names no completed failing check — its red entries hold only
  merge gates such as `tide`, or a required check that never reported — is a
  wait, not a verdict: it is bounded by the proof timeout below rather than
  bisected under an invented name. After `max_builds` (default 8) builds the train
  gives the base back to the one-front-at-a-time drain for an hour.
- An outside merge that moves the base voids the proof; the train pull
  request is closed and rebuilt from the new tip. The branch's own tip is
  read for this. Two moves do not count, as in the current-base gate: one that
  changed only release notes, and, with
  `auto_merge.merge_train.skip_disjoint_refresh` on, one that touched no file
  of the train and no build or dependency file, up to
  `skip_disjoint_max_base_commits` commits (INFO `the base moved and the train
  stays open`). That switch carries the same risk here as for one pull
  request: the batch lands on a base it was not tested against
  ([#28243](https://github.com/hivecommons/hive/issues/28243)).
- A member that conflicts with the combined tree (two members changing
  the same lines, both clean against the base alone) leaves the batch;
  the others land and the train re-plans it. So does a member whose workflow
  change GitHub does not let the App push.
- Checks that never finish within `proof_ttl` (default 90m) close the
  train pull request and give the base to the ordinary drain for six
  hours.
- A merge GitHub refuses for a missing approving review parks the members
  at `merge-refused:review-required` (085): a person approves the train
  pull request itself, and the landing proceeds.

**Where it does not run.** The native merge queue wins wherever
`auto_merge.native_merge_queue` serves the base; a base GitHub refuses
direct merges on as merge-queue-only is not served; a repository whose
merges go through the hive's serialized lane is not served; a repository that
does not allow merge commits cannot land one (GitHub would not mark the
members merged) and is not served. Per-member DCO and changelog policy is
the hive's to check (above), but the base's own checks must also be able
to pass a combined pull request: a repository whose required checks are
bound to a pull request's own number or author (a number-bound changelog
guard, a DCO gate that does not exclude the App's merge commits) cannot
use the train pull request. Setting `auto_merge.train_pull_request` off
restores the one-front-at-a-time drain; an open train pull request is
closed with a comment that says so.

**Standing in line.** On a base the hive lands with trains, a ready pull request
is not handed to another merger. The hive's labelling pass (the one that writes
`lgtm` and `approved` for a pull request it finds ready) puts it in line
instead, with the `lands-with-merge-train` label. An approval through the
dashboard puts it in line first and is written after that, so its labels merge
nothing on their own ([#28920](https://github.com/hivecommons/hive/issues/28920)).

- With a second ready pull request that shares files with it the lanes build a
  train. A lone one waits
  `partner_wait` (default 10 minutes, counted from when the hive reads its checks
  green, and standing still while a train is open), then leaves the line and
  merges alone — and so does one that shares files with no other ready pull
  request, which no train can carry. The clock is kept in memory, like the
  forecast numbers: after a restart it starts again.
- Not put in line: a fork, a pull request a person must merge (a hold,
  `needs-human`, a human-merge path, an oversize label), one the hive may not
  label, and one that may merge beside the open train. They keep the path they
  have without trains.
- When a person writes `lgtm` and `approved` on the forge, the hive puts the pull
  request in line as soon as the event arrives. Tide may be faster; then it
  merges alone. The board's hover says when a row stands in line.

The line is the hive's own and needs no queue on the forge. The label matters
only where another merger acts on labels.

**What may merge beside an open train.** A pull request that shares no file
with the train and changes no build, dependency or workflow file. The merge
lanes and the merge relay apply the same rule; any other pull request waits
until the train has landed or closed, and a relayed request keeps its place
([#28780](https://github.com/hivecommons/hive/issues/28780)). A lane asks the
question of a pull request wherever it sits in its lane, not only of a front
that reached the merge point: on a served base the ready members form one
group whatever they touch and the open train's own members ride it, so the
front is often one the train holds, and a ready pull request behind it that
shared nothing with the train used to wait for the whole train for nothing
([#28944](https://github.com/hivecommons/hive/issues/28944)). Two waits are
by design and not faults: a head that skipped its refresh for a train pull
request was not tested on this base and waits for the train to land or close,
and a lane pass that meets the merge guard busy evaluates nothing on the pull
request and asks again on its next pass. The rule is
the hive's own and works on any forge. A merger outside the hive cannot be asked
to wait: where Prow Tide merges on labels, its query must list
`lands-with-merge-train` under `missingLabels`, or it merges members alone and
closes the train. A person's own merge always goes through.

**Nobody works on the train itself.** A failed check on a train kicks no agent,
the stuck-red sweep and the fix work list leave the train out, and a push by an
agent to a `hive-train-pr/` branch is refused, because any commit there closes
the train. A merge onto a train branch is refused the same way — the merge
relay, the automerge engine and the egress proxy in a pod all refuse it beside
the stacked person's-PR rule — and so is minting the name: neither REST
`POST /git/refs` nor GraphQL `createRef` creates a `hive-train-pr/` ref, in
any spelling — the exemptions strip one `refs/heads/`, so a branch literally
named `refs/heads/hive-train-pr/…` is refused like the bare name — and
the branch-creation endpoints of Gitea, Forgejo and GitLab refuse it too, as
does GitLab's commits endpoint, which mints the named branch — on a
non-GitHub host the mode table allows those routes but the GitHub-only write
guard never runs, so a host-agnostic name check takes them — and both a
GraphQL `createPullRequest` and the PR relay refuse a head that names one, so
a lane cannot open a pull request that
borrows the train's exemptions. A train is told by its head branch in the
repository itself, and by the hive's authorship of the pull request, so a
fork that borrows the name is an ordinary pull request and so is a person's
pull request on a borrowed branch name. The fix belongs on the member's own
branch ([#28351](https://github.com/hivecommons/hive/issues/28351)).

**What is counted.** Each member is one merge by the hive in the audit log, the
merged ledger and the merge counts; the train pull request itself is not one.
GitHub marks the members merged a moment after the train lands, so the hive asks
again for up to 20 seconds. One it could not record by then is recorded by the
closed pull request scan, which reads who merged it off the train
([#28301](https://github.com/hivecommons/hive/issues/28301)).

**Why was none built?** Each lane pass logs one INFO line per base the
setting covers, `train pull request: pass`, with `served` and
`not_served_why`, the `front`, the `ready` members and the `decision`, for
example `not built: fewer than two pull requests passed every gate of this
lane`. A front that meets the merge guard another lane
holds waits for it up to 20 seconds, since only the front builds the train, and
so does the check on an open train; when the guard stays busy the line says so
([#28301](https://github.com/hivecommons/hive/issues/28301)).

**Cost.** One CI run per batch when green (`ceil(N/k)` for a train of N),
plus about log2(k) per broken batch; one pull request and one merge
commit per batch on the base; no new head on any member branch. While a
train pull request is open the base's other pull requests wait (any
landing would void the proof), exactly as they wait behind a front today.

| Setting | Default | Meaning |
| --- | --- | --- |
| `auto_merge.train_pull_request.enabled` | `false` | Turns the train pull request on. |
| `auto_merge.train_pull_request.repos` | unset (every watched repo once enabled) | `owner/repo` allow-list, matched case-insensitively. |
| `auto_merge.train_pull_request.bases` | unset (all served bases of allowed repos) | Exact `owner/repo#base` allow-list; branch names are case-sensitive. |
| `auto_merge.train_pull_request.batch_size` | `5` | Members one train pull request carries (2–8). |
| `auto_merge.train_pull_request.max_builds` | `8` | Builds (bisection included) one train may spend before the base drains one front at a time. |
| `auto_merge.train_pull_request.proof_ttl` | `90m` | How long a train pull request may wait for its checks. |
| `auto_merge.train_pull_request.check_every` | `3m` | How often an open train pull request is re-read. |
| `auto_merge.train_pull_request.member_wait` | `10m` | How long an open train waits for a member whose own checks are running again, before it is rebuilt without that member. |
| `auto_merge.train_pull_request.partner_wait` | `10m` | How long a ready pull request waits in line for a second one, before it merges alone. The wait stands still while a train is open. |
| `auto_merge.train_pull_request.only_when_faster` | `true` | Open a train only while it is forecast to be faster than merging one at a time. |
| `auto_merge.train_pull_request.single_merge_time` | `1m` | How long one merge takes when nothing has to be tested again. |
| `auto_merge.train_pull_request.min_saving` | `2m` | How much sooner a train must be. |

**When a train is faster.** One train is open per base at a time, so trains land
at most one batch per combined CI run:

`batch_size` x 60 / minutes of the combined CI run = pull requests per hour

Turn trains on only when that is more than the base merges per hour without them,
and at least `batch_size` pull requests are ready most of the time. Otherwise
trains make merging slower, because the pull requests behind an open train wait.

- A merger that lands ready pull requests on labels, such as Prow Tide, lands
  about one a minute. With the largest batch, 8, the combined CI run would have to
  finish in under 8 minutes to beat it; with 5, in under 5 minutes. A longer queue
  does not change that.
- With a combined run of 22 minutes, batches of 8 land at most 22 an hour, and
  batches of 5 at most 14.
- Where every merge needs a CI run of its own first, one after another, a train
  is faster from two ready pull requests on.

**The hive checks this itself** (`only_when_faster`, on by default). For each base
it compares two forecasts and opens a train only when the train is at least
`min_saving` sooner:

- by train: the ready pull requests divided by `batch_size`, rounded up, times
  how long checks take;
- one at a time: the ready pull requests times `single_merge_time`. Where no
  merger acts on labels, each one that shares files with another ready one adds
  one more CI run, because it is tested again after that merge.

How long checks take is the median of the last 10 green pull requests on the
base; with fewer than 3 the answer is "one at a time". So it is where no two
ready pull requests share files: a train is one group of pull requests that
share files and a group of one is dropped, so no train can form however long
the queue is. While that is the answer,
everything works as with trains off: the labelling pass and approvals label as
usual. A train that is already open is finished. The merge queue header's hover says
which it is and why, for example "Merging one at a time: checks take about 22
minutes, so a train would be slower (measured on the last 10 green pull
requests)", and each change is logged as `merge train: trains or one at a time`
with the numbers. The numbers are kept in memory and measured again after a
restart.

A train has a second use: it tests the pull requests together before they land.
Where that matters more than speed, turn `only_when_faster` off and accept the
slower queue
([#28920](https://github.com/hivecommons/hive/issues/28920)).

**Turning it on.** The twelve settings can be changed without editing
`hive.yaml` ([#26688](https://github.com/hivecommons/hive/issues/26688)): on
the dashboard under **Settings → Features → Auto-merge → Merge train → Train
pull request**, or through the owner-only settings API. The toggle reads
"Merge trains: test a temporary combined branch before merging". A save applies on the
merge lanes' next pass, with no restart, and is kept across restarts. For one
repository and one base with two pull requests per train pull request:

```
PUT /api/config/auto-merge
{"train_pull_request": {"enabled": true, "repos": ["owner/repo"], "bases": ["owner/repo#main"], "batch_size": 2}}
```

A key left out keeps its value; `repos` and `bases` are each replaced whole,
and `[]` clears one. An empty `repos` list means every watched repository,
and an empty `bases` list every base of those repositories without a native
merge queue. The save is refused with nothing changed when a value is out of
range, a repository is not in `project.repos`, a base belongs to a repository
that a non-empty `repos` leaves out, or a listed base is one
`auto_merge.native_merge_queue` serves, because the train pull request would
never run there. `GET /api/config/governor` returns the values in effect
under `auto_merge.train_pull_request`.

Know two things first. While a train pull request is open, the base's other
pull requests wait behind it. And a merge on the base by anything else, for
example a merge bot that acts on labels, voids it unless
`skip_disjoint_refresh` is on and the merge shares no file with it: the hive
closes it and builds and tests it again from the new tip. On a base where such
a bot merges often, turn that switch on or a train pull request may never
finish.

**Is it on?** Three places answer from what the merge engine does, not from
the saved switch ([#27656](https://github.com/hivecommons/hive/issues/27656)).
The engine reports, on every lane pass, whether it serves a base with train
pull requests, why not, and its batch size.

- **Settings**, beside the toggle: `Now: off`, `Now: on, active for
  owner/repo base` (with `testing #<n> now` while a batch is under test),
  `Now: on, not yet picked up by the merge engine` until the engine has
  passed over a covered base, `Now: on, not active for owner/repo base:
  <reason>`, or, just after turning it off, `Now: off, the merge engine still
  serves ...`. `GET /api/config/governor` carries the same as
  `auto_merge.train_pull_request_live` (`state`, `text`).
- **The Activity Monitor's merge train header** always names the mode:
  `Merge queue · 7 PRs waiting to merge · 3 of 6 refreshing · 2 groups share
  files (2, 2)` above the base's line with trains off — the groups are pull
  requests that share files and merge one after another, and no combined
  branch exists — or `2 trains (2, 2)` with them on
  (hivecommons/hive#28786); `Merge queue · one at a time · 3 PRs · front #7`
  above one group of pull requests that share files with trains off, or
  `Merge train · one at a time · 3 PRs · front #7` with them on;
  `Merge train · tested together on a temporary branch · batch of 2 · testing
  #7 + #8` with a **combined CI run** link to the train pull request, which
  is also drawn as a row of its own under the header, `Combined change
  request #90 · testing #7 + #8`, so it can be found
  (hivecommons/hive#28786); or, on a served base
  with no batch open, `Merge train · tested together on a temporary branch ·
  no batch under test now · 3 PRs · front #7`.
  The header ends in a small sparkline of the train's length over the last
  24 hours, in a box of fixed size that is there before any data is, with the
  trend as a word beside it (`↑ rising`, `↓ falling`, `→ flat`: now against
  an hour ago). Its hover and text alternative read "Merge queue length over 24h:
  now 7, min 2, max 11, rising", and the hover adds the pull requests merged
  in the repository in that time. The merge engine takes one sample per base
  at most every 5 minutes on its lane pass (the front plus the pull requests
  waiting behind it) and keeps 24 hours of them in
  `merge-train-length.json` on the hive's volume, beside its other small
  time series, so the chart survives restarts and upgrades.
- **`GET /api/stage-tracker`** carries `merge_train_modes[]`, one entry per
  repository and base with a pull request (`repo`, `base_ref`, `mode`:
  `one-at-a-time`, `batch` or `batch-waiting`, `text`, and for a batch
  `train_pr`, `members`, `batch_size`, `url`), and `train_batch` on each
  pull request row that is a member of the batch under test. An entry whose
  base the engine has sampled also carries `history`: `window_s`, `step_s`,
  `n` (72 lengths, oldest first, `-1` where no sample fell), `now`, `min`,
  `max`, `trend`, `merged`, `alt` and `title`, about half a kilobyte a base.
  An entry whose base has a line of waiting pull requests and a file
  comparison (`auto_merge.pr_overlap`) carries `overlap`: `members` (the
  pull requests compared), `pending` (those whose file list is not read
  yet), `total` (every file more than one of them changes) and `files`, the
  first 30 as `{path, prs}`, the file most pull requests change first, then
  by path. It is made from the file lists the merge lanes already read, with
  no GitHub call, and costs about 80 bytes a file, at most about 3 KB a base.
- **What the line's header counts**
  ([#28277](https://github.com/hivecommons/hive/issues/28277)). Every pull
  request that waits to merge on the base, how many hold a refresh slot now out
  of `auto_merge.merge_train.max_concurrent_refreshes`, and the trains with
  their sizes. A train is a group of pull requests that share files, directly
  or through another member, and so merge one after another. A pull request that
  shares no file is in no train. The hover lists the shared files under each
  group — a train, with merge trains on — and then the pull requests in
  none (hivecommons/hive#28786); `merge_train_modes[].waiting` in
  `GET /api/stage-tracker` carries the same (`prs`, `refreshing`, `slots`,
  `trains`, `alone`, `unread`).
- **The header's pill is a button.** Hover, keyboard focus or a tap opens one
  popover: the length summary on top, then "Files changed by more than one
  PR in this group (N)" with trains off or "… in this train (N)" with them
  on, with one file per line, its full path and the pull requests that
  change it, "and N more" past 30, or "These pull requests share no files."
  (hivecommons/hive#28786). The popover is fixed to the viewport, so
  it moves nothing on the page; its list scrolls inside it; Escape, a scroll
  of the page, a resize or a press away closes it. Before this, the page
  showed how many files a train's pull requests share and never which: the
  paths were in the payload (`head_overlap.with[].files`, the first five per
  related pull request) and nothing drew them.

### Merge order

Ready pull requests merge in this order
([#28277](https://github.com/hivecommons/hive/issues/28277)):

1. pull requests in no merge train;
2. then end users' items;
3. then age, oldest first.

One comparator (`mergeOrder` in `automerge/merge_order.go`) decides it wherever
the hive picks the next ready pull request: the base-refresh slots, the order
within a train, the members of a train pull request, the stack, and the order
each merge lane goes through a repository.

- **In no train** means it shares no changed file with another pull request in
  line, and changes no build or dependency file, which would make every other
  one stale. It follows `auto_merge.pr_overlap.outside_trains_first` (default
  on). A train member that has been ready for
  `auto_merge.merge_train.front_green_within` (default 45m) without getting a
  slot counts as in no train from then on, so newcomers cannot keep it waiting.
- **An end user** is a person the Customers feature tags `end-user`: its sweep
  sets the tag for somebody whose only work is reporting issues, and a person
  can set or clear it on the profile. An item is theirs when they opened an
  open issue the pull request closes, or the pull request itself. All end users
  rank the same. It follows `hub.priority_items.end_user_issues`.
- **Age** counts from the oldest open issue the pull request closes, or from
  the pull request when it closes none in the same repository. Being ready
  longest breaks a tie.

Ahead of the three stands a star, a high-priority label (`hub.priority_items`),
or an open item that a blocked item waits for (`unblocks`), on the pull request
or on an issue it closes. With `hub.priority_items` off, the star, the label,
the unblocks mark, the end-user rank and the issue's age all fall away, and what
is left is trains and the pull request's own age.

These are not priorities; they say whether a pull request can merge now, and
are checked first: a head in conflict goes last in its train; a head that must
be brought up to date goes after one that merges as it is; the members a train
pull request may carry lead their train; a pull request that is red, blocked,
held or a person's to merge is never the front; one whose refresh already ran
keeps its place; one that just gave a slot up goes behind the others. On a
serialized repository the lane's own front leads. A free slot is not kept idle
for an older pull request that nobody is evaluating at that moment: up to three
ready ones may be passed on age alone, never on the first two rules.

With `auto_merge.merge_train.skip_disjoint_refresh` on, merging a pull request
in no train leaves the others as tested. It is then not held behind a train's
front that is green on its refresh, and does not count toward
`auto_merge.merge_train.front_max_passes`. Such merges still use up
`skip_disjoint_max_base_commits`: a head further behind than that is refreshed
whatever the base gained.

### Outside merge trains first

Every merge into a base can make the members of a merge train stale again,
so work spent on a waiting member is the work most likely to be redone. A
pull request in no train has no such risk. With
`auto_merge.pr_overlap.outside_trains_first` (default on,
[#26263](https://github.com/hivecommons/hive/issues/26263)) the hive hands
out in this order:

1. priority items, in a train or not, in the order the priority rule gives
   them ([#26224](https://github.com/hivecommons/hive/issues/26224));
2. pull requests outside every merge train, in the lane's own order (oldest
   first);
3. members of merge trains, in the lane's own order.

On the issue lanes an item the operator pinned in the queue is still listed
ahead of all three. The pin is order only: a member withheld by the rule
below stays withheld.

Step 3 comes after step 2 only while more than `outside_trains_threshold`
(default 0) pull requests outside trains are ready to merge or up for rework
in the same repository. With the default the trains are worked as soon as
nothing else is waiting.

**Only the front is rebased.** A train member that is not the front and
whose only problem is its base (it is behind or conflicting, has no failing
check of its own and no changes requested) is not offered at all. It is on
the lane's `withheld` list with reason `merge_train_waits_for_front` and
reads "merge train · 3rd of 5 · rebased when it reaches the front". A
waiting member with a defect of its own is still offered and carries
`merge_train_no_rebase`: fix the defect, do not rebase or update the branch.
That mark is information for the worker; the hive does not refuse a push
that rebases. A priority item is exempt from the withhold: a waiting member
that is one is offered even when its base is its only problem, and then
without the mark, because the rebase is the work.

**No member waits for ever.** A member that has been in its current stage
for `train_member_max_wait_minutes` (default 240) is handed out like a pull
request outside trains, and its row says "waited past the limit, handed out
now". A member with no stage record is counted from when the hive first saw
it in a train; that time is kept in memory, so a restart starts it again.

**Where it applies.** The role-work lanes of
`GET /api/contribute/role-work` (rework for the issue lanes, review order
for the reviewer lane, where nothing is withheld) and the fix selection of
connected relays. The rework an idle relay is handed from its lane
([#26249](https://github.com/hivecommons/hive/issues/26249)) and the
hive-authored rework offered to scanner workers
([#26253](https://github.com/hivecommons/hive/issues/26253)) are read from
that same lane, so they follow it too. The rule is one function, `github.DecideMergeTrainHandout` with
`github.ArrangeMergeTrainHandout`, fed by the facts the stage-tracker build leaves
in memory; a hand-out point that has no facts younger than ten minutes (or than
two tracker cache lifetimes, `dashboard.stage_tracker.cache_ttl_s`, when that
is longer) hands out as before. It does not order the fix queue's stored
order. The hive's own
fixer and the contributor nudge (the fix queue's entry point) follow the rule
too ([#26289](https://github.com/hivecommons/hive/pull/26289)): they read the
member's seat from the stage record instead of the tracker's facts, so a
waiting member whose only problem is its base gets no fixer rebase and no fix
task, a rebase the train itself requested still dispatches, and the same
`train_member_max_wait_minutes` bound releases a seat that waited too long.
The priority exemption is the lane's: the engine's paths cannot see stars or
end-user issues, so a priority member's rebase waits for its front, a worker
the lane hands it to, or the max-wait release.

Which ready pull request gets a refresh slot and merges next is the
[merge order](#merge-order), which has the same first rule. The hand-out keeps
the lane's own order inside each step.

**Seeing it.** A train member's row carries `head_overlap.handout` with the
reason and the line "merge train · worked after 3 pull requests outside
trains". `GET /api/status` carries `merge_trains`: per repository the pull
requests in trains, outside trains, not yet compared, waiting outside
trains, withheld and put after.

### Trusted-author auto-merge

`auto_merge.trusted_authors` is a third, default-off sweep tier for
human-authored PRs. It exists for hives whose maintainers want Hive to land a
maintainer's own green PR without waiting for Prow/tide's distinct
`lgtm`+`approved` path. It is not a privilege escalation: the PR author must be
in the hive's `dashboard.authorized_users` allowlist at the configured role
(`merger` by default, or `owner`), and by default GitHub must also report that
the author has write/maintain/admin permission on that repository. If that
GitHub permission lookup errors, the PR does not merge.

The tier uses the same merge mechanics as the self-authored sweep: required CI
must be green, the PR must be open, non-draft, mergeable, SHA-pinned at the
evaluated head, and the merge method follows `hive-merge` semantics (forward
merges use merge commits; other PRs squash). It refuses excluded labels
(`hold`, `do-not-merge`, and `needs-human` by default), existing hold/exempt
labels, fork PRs whose author is not a repo member, and any PR with an
outstanding `CHANGES_REQUESTED` review. A reviewer's `requires_human` verdict
holds this tier only through the [self-merge review gate](#self-merge-review-gate),
so in `shadow` (the default) or `off` mode the tier merges the head once CI is
green even while the question is open; the PR's `stage/085-needs-decision`
comment (or, on a person's own PR that routes the question to them at
`stage/071-needs-author`, the author's note) then says so and names the first
`exclude_labels` entry (`hold` by default) as the label that stops the merge ([#19421](https://github.com/hivecommons/hive/pull/19421)).
Each merge records the tier as
`trusted-author` and records an audit note naming the author role, GitHub
permission, and green head SHA: an `auto-merge` section of the PR's `hive:status`
card in `quiet` notification mode (the default), a standalone comment in `normal`.

```yaml
auto_merge:
  trusted_authors:
    enabled: false
    repos: []                    # optional allow-list; empty = all managed repos
    require_role: merger          # merger or owner
    require_github_permission: true
    exclude_labels:
      - hold
      - do-not-merge
      - needs-human
```

Operators can set `require_github_permission: false` only when the
`authorized_users` role list is the desired authority, but fork PRs still need a
successful GitHub permission check so non-member forks do not merge through
this tier.

The permission is this tier's own requirement
([#28162](https://github.com/hivecommons/hive/issues/28162)). When it is
missing, an operator's approval of the current head stands in for it, as it
does for the role, and the merge is attributed to that operator; a new push
needs a new approval. Otherwise, if the contributor lane serves the repository
and admits the author by registry tier, this tier steps aside
(`trusted-author:left-to-contributor-lane`) and the pull request merges only
through the contributor lane's own gates. With neither, it waits for a person
as `author-permission-missing` or `fork-non-member`.

The same block is editable from the dashboard: **Settings → Features → Auto
Merge → Trusted-author auto-merge** writes `auto_merge.trusted_authors` through
owner-only `GET/PUT /api/config/auto-merge`. The form exposes the enabled
switch, repository allow-list (select none for all watched repos), required
role (`merger` or `owner`), GitHub permission requirement, and excluded labels
so hosted spokes can opt in without editing `hive.yaml`.

### Prow merge-gate self-satisfaction (`lgtm` + `approved`)

On a Prow-managed repository Tide merges only after the PR carries both
`lgtm` and `approved` from an account other than its author. A hive PR can be
green and still sit waiting for a person to add two labels, and Prow refuses
`/lgtm` on a PR the same account pushed, so the labels cannot be relayed as
comments. The self-satisfaction pass
(`src/pkg/github/automerge/automerge_self_satisfy.go`, run after the merge
lanes and before the stage pass) applies the two labels through the normal
label-write path. It **never merges**: Tide still runs its presubmits and
performs the merge.

A PR is labelled only when all of these hold:

- it is open, not draft, and its base is the repository's default branch (v5
  on hivecommons/hive);
- GitHub reports it conflict-free: `mergeable: true` and not
  `mergeable_state: dirty`, `behind` or `unknown`. A green protected-branch PR
  waiting on `lgtm`/`approved` reads `blocked`, and one waiting only on Tide
  reads `unstable`; both are eligible once the required checks are green.
- every required check on the current head is success/skipped/neutral, using
  the same required-check source as the merge lanes (`tide` itself is ignored);
- it does not carry both `lgtm` and `approved` yet — a head wearing only one
  of the two gets the other on the pass's next sweep — and this head has not
  already been labelled by the pass;
- on a base the hive lands with trains it is put in line for a train rather
  than labelled, and while an open train it cannot merge beside is tested it
  waits; one that may merge beside the open train, or whose `partner_wait` has
  run out, is labelled as usual (see **Standing in line**,
  [#28920](https://github.com/hivecommons/hive/issues/28920));
- it wears no `do-not-merge/*`, `hold`, `needs-human`, `needs-owner-merge`,
  `stage/045-needs-decision`, `stage/085-needs-decision` or WIP label;
- it wears no `size/xl` or `size/xxl` label: an oversize change stays a
  person's call even from a trusted lane
  ([#24266](https://github.com/hivecommons/hive/issues/24266));
- its author is the hive's own (`author/hive`), a trusted author
  (`role/trusted`), or one a merge lane has admitted — the lane's own
  recorded answer for exactly this head (`LaneAcceptsAuthor`, written when
  its per-PR admission — a claim, a registry tier — accepted the author of
  that head) or the lane author rule that trusts the author without reading
  the pull request (`MergeLaneTrustsAuthor`) — which is the author trust the
  one-decision rule derives, so a contributor-lane PR whose swarm review
  approves the head is labelled like any other ready PR
  ([#28600](https://github.com/hivecommons/hive/issues/28600)). The
  repo-scoped `MergeLaneTakesAuthor` (any author on a repository the
  contributor lane serves) is deliberately not read: it is wider than the
  rule, so an author the lane's admission refuses — an unregistered
  first-time contributor — keeps waiting for a human;
- the hive approved its current head and only the merge is left: its stage is
  `stage/080-awaiting-merge-admission`, `stage/095-pre-merge-soak` or
  `stage/100-merge-queue`. A PR with no stage, still in review (050, 060),
  sent back (070, 071, 072, 074), parked (085) or waiting on a person's merge
  (090) is never labelled ([#22476](https://github.com/hivecommons/hive/issues/22476)).
  With `merge_gate_self_satisfy_stage_050: true` (default off) a PR at
  `stage/050-review-pending` is labelled too, under every other condition in
  this list, so a green trusted PR no longer waits for a person's label round
  while it sits in review
  ([#24363](https://github.com/hivecommons/hive/issues/24363));
- the hive's own state for the head is ready through the one rule the
  Activity Monitor row reads (`askpolicy.MergeReady`, the rule behind the
  row's "In the merge queue: it is ready"), asked under the same configured
  settings the row's rule runs (`decisions.one_rule`): the pass states the
  facts it has verified — author trust, review verdict, CI, mergeability, a
  `Depends-on` hold read from the same blocked-sweep memory the row reads —
  and asks the same question, so the row's text and the labelling follow one
  decision ([#28600](https://github.com/hivecommons/hive/issues/28600)). A
  head whose rule answer asks a person — an author it cannot place, a pull
  request it waits on — is never labelled, however green it is; a fact the
  pass cannot read is left unset, which never makes a head ready;
- the repository's auto-merge is on — where a person merges every PR, the
  labels stay that person's to give;
- Tide reports a `tide` commit status on the head. A repository that merges
  through GitHub's merge queue (or any way but Tide) has nothing waiting on
  the labels, so the pass leaves it alone;
- no account but the App removed `lgtm` or `approved` after the App applied
  them on this head (read from the PR's label events, so a restart does not
  re-arm it); a new push does;
- it is older than the soak, and its current head is too, so a new push
  re-arms the pass only after another soak;
- no [train pull request](#the-train-pull-request-one-pull-request-lands-a-train)
  is open on its base unless it may merge beside it, and it is not in line for
  one (it does not wear `lands-with-merge-train` on a base the hive lands with
  trains): a merge by Tide would void the train
  ([#27654](https://github.com/hivecommons/hive/issues/27654),
  [#27720](https://github.com/hivecommons/hive/issues/27720));
- its head edits no fenced file — a CI workflow or action file, the workflow
  boundary guard's rule files, or a pinned workflow golden file, the same
  list as the workflow fence
  ([#28724](https://github.com/hivecommons/hive/issues/28724)) — that an
  owner has not approved: the workflow-file fence holds on this pass too,
  because the labels would hand Tide the merge of a head that changes what
  "CI is green" means or moves the rules that judge it
  ([#28409](https://github.com/hivecommons/hive/issues/28409)).
  The same approvals release it and the same two settings scope it as on
  the contributor lane, and the one exempt promotion — a protected release
  branch forward-merged carrying only what its source already took, from a
  source whose pull-request protection requires at least one approving
  review — is exempt here too;
- it does not change `ADOPTERS.md`, and it is not in an `llm-d` repository.

The write is recorded under the `self_satisfy_approval` write-back kind and
one audit record names the repo, PR, head and labels applied. At most
`merge_gate_self_satisfy_max_per_pass` PRs are labelled per pass.

```yaml
governor:
  merge_gate_self_satisfy_enabled: true   # default on; false is the kill switch
  merge_gate_self_satisfy_soak: 15m       # PR and head age before labelling; 0 disables
  merge_gate_self_satisfy_max_per_pass: 3
  merge_gate_self_satisfy_stage_050: false # default off; true also labels stage/050-review-pending
```

All four knobs are also editable from the dashboard (Settings → Features →
Auto-merge → "Self-satisfied merge gate", owner only, `PATCH
/api/config/governor` with `merge_gate_self_satisfy_*` fields): the change is
saved to hive.yaml, audited and applied on the next sweep pass without a
restart — no yaml edit and spoke restart needed.

The audit record carries the PR's stage (`stage=...`), so a write the
`stage_050` opt-in made is distinguishable from an 080/095/100 one.

### Contributor-lane auto-merge

`auto_merge.contributor_lane` is a fourth sweep tier, **default on**, for PRs
that this hive's own contributor lane produced. When Hive claims an issue for
a contributor it posts an App-authored `<!-- hive:claim who=<login>
kind=contributor hive=<hive-id> tier=<trust-tier> verified=<true|false> ... -->`
marker on the issue; the contributor's
PR then closes that issue with `Fixes #N`. Before this tier existed such a PR
was skipped by every lane (`untrusted-author-role` from the trusted-author tier,
`not-app-authored` from the App tier) and waited indefinitely for a human
`/lgtm` + `/approve`, even though the hive had already vetted and reviewed the
work. The maintainer position is that work the hive trusted enough to hand out
should land unattended once it is green, so the tier ships enabled; set
`enabled: false` to restore the wait-for-human behaviour.

The claim marker on its own proves only that the relay leased the issue to a
connection: relay registration (`POST /api/contribute/register`) is
self-asserted and every new profile starts as `newcomer`. So the tier merges
only for contributors the operator vetted: the marker's `tier=` must be in
`require_tiers` (default `trusted`, `merger`; only operator-granted tiers are
accepted, never the auto-promoted `newcomer`/`contributor`), and `verified=true`
(the contributor proved the GitHub login with `POST
/api/contribute/reissue-token`). Markers written before these fields existed
read as `newcomer`/unverified and are refused.

The marker is not the only statement of trust the hive holds. The operator
sets each contributor's trust tier on their profile in the hive's contributor
registry (**Contribute → Admin**, `POST /api/contribute/admin/contributors/
{id}/trust`), and that tier is what the claim marker copies when the relay
leases an issue. So the tier also admits a PR directly from the registry
(`registry_tiers_sufficient`, default `true`): if the PR author's profile
carries a tier in `require_tiers`, no linked issue or marker is needed. Live
on hive's own hive a contributor the operator had marked `trusted` was still
skipped with `contributor-lane:no-linked-issue` because the PR body said
`Part of #N` rather than `Fixes #N`, and with `contributor-lane:no-claim` when
the issue had been claimed outside the relay; the registry path admits both.
Every other gate below still applies to a registry-admitted PR. Set
`registry_tiers_sufficient: false` to require the marker for everyone.

A registry-admitted author also gets their CI started. GitHub's fork-approval
policy holds a first-time contributor's `pull_request` runs in
`action_required`, and the hive otherwise approves a human-authored lane's
held runs in only one other case: the gated-run approval sweep
(`governor.ci.auto_approve_workflows`, default `true`, hivecommons/hive#16603)
approves held runs for allowlisted actors (`auto_approve_workflow_actors`) and
for a head a verified owner or merger admitted from the dashboard (the
`hive-ok-to-test` workflow approves same-repo heads only). hivecommons/docs#481 by a `trusted` registry contributor sat 17 hours
at `required-check-missing:Audit production dependencies` until an operator
clicked "Approve and run". When the registry path admitted the author and the
lane stops at `required-check-missing:<ctx>`, or at `ci-unverified` while
every `pull_request` run on the head is held (the branch's required checks
are unreadable or empty), it now approves the head's held runs once (`POST /repos/{owner}/{repo}/actions/runs/{id}/approve`). Only runs
GitHub's endpoint accepts are sent: a fork `pull_request` run, or a run the
Actions bot queued; any other held run (a same-repository run, a
`pull_request_review` or `pull_request_target` run) would get 403 on every
try and stays a person's click. It posts one `<!-- hive:contributor-held-runs-approved … -->` audit
comment naming the author and tier, and logs `contributor-lane approved held
runs` with the run ids (`approve_held_runs_for_registry_trusted`, default
`true`). Claim-marker, auto-promotion and association admissions are never
approved for, nor is a PR carrying the sentinel or an `exclude_labels` label,
nor one touching a fenced file — `.github/workflows/**` /
`.github/actions/**`, the workflow boundary guard's rule files, or the
pinned workflow golden files, the same list as the workflow fence
(#28724). The App needs **Actions: Read and
write** for the call; without it the approve fails, the PR is marked
`hive:unauthorized` once per head, and it waits for a person as before. The
pass and the refusal are kept for the life of the hive process (not per
sweep; an entry no sweep has touched for 24 hours is dropped), so a refused head is not POSTed again until it changes or the App
gains **Actions: Read and write** (read from the installation at most every
five minutes); a restart tries each head once more.

The required checks come from classic branch protection first. When classic
protection says nothing is required (the branch is unprotected, or protected
with no required checks), the sweep also reads the branch's rulesets
(`GET /repos/{owner}/{repo}/rules/branches/{branch}`) and uses their
`required_status_checks` if any. On a rulesets-only repository the classic
answer is always empty, so before this the sweep logged `automerge required
checks source … source=branch known=false count=0`, a held head stayed at
`ci-unverified`, and its runs were never approved (projectbluefin/testsuite,
bluefin-bling).

The lane also asks Prow to start presubmits for any admitted author
(hivecommons/hive#17474). On a Prow-managed repository (Prow's labels such as
`size/*` or `needs-ok-to-test`, or its `[APPROVALNOTIFIER]` comment) the
trigger plugin runs presubmits for a non-member's fork PR only after a trusted
user comments `/ok-to-test`, so #17359 sat green on GitHub Actions while Tide
reported `Jobs … have not succeeded`. While such a fork head is not green, the
author's `author_association` is not `OWNER`, `MEMBER` or `COLLABORATOR`, the
PR has no `ok-to-test` label and Prow has reported no presubmit status on the
head (a status other than `tide` from the account that reports `tide`), the
lane posts `/ok-to-test` once per head with the same per-head marker and
mutation-boundary dedupe as the trusted-lane command. The lane treats the
command as refused when the merge bot says so, in upstream Prow's words
(`@<app>: Cannot trigger testing until a trusted user …`) or
cncf/prow-github-actions' (`Cannot /ok-to-test because Error: <app> is not a
reviewer or approver …`), each naming the App. It also treats it as refused,
whatever the reply, when its command for an earlier head is more than 10
minutes old and the PR still has no `ok-to-test` label and Prow reported no
presubmit status on that head. A refused command is logged once with
`skipped=prow-rejects-bot-commands`, leaves one
`<!-- hive-ok-to-test-rejected -->` needs-human note and never posts the
command on that PR again; making the App a Prow trusted user is the
repository's Prow configuration. Prow's answer is the repository's, so it is
also remembered per repository (hivecommons/hive#18608): once Prow has refused
the App anywhere in the repository, the lane skips the first command on every
later fork PR there and leaves the `<!-- hive-ok-to-test-rejected -->` note
directly. The memory is not stored: after a restart it is re-derived from one
bounded read of the repository's comments of the last 30 days (Prow's refusal
addressed to the App, or the hive's own note quoting it), kept for an hour, and
cleared while the repository carries `.github/workflows/hive-ok-to-test.yml`.
A repository with no refusal on record behaves as before. The note in that case
does not quote Prow's wording, so only a real refusal renews the memory and it
ages out if Prow later trusts the App. The same refusal reader serves the same-repo held-runs command. The merge-request relay's read-only
evaluation posts nothing.

A PR merges through this tier only when all of the following hold:

- The PR author is admitted by one of three paths:
  - **Adopted by the hive**: the stage store records an in-place adoption of
    the PR (`stage/074-adopted-by-hive`) and the head being evaluated is
    exactly the head the hive adopted or pushed (`AdoptedHead`). The hive
    owns that head, so the original author's tier, marker and GitHub
    association are not consulted — hive owner decision (hivecommons/hive,
    2026-10-27): "If items are adopted, then the hive agents own it and they
    should be eligible for auto merge." The sweep logs `contributor-lane
    admitted reason=contributor-lane:adopted-by-hive adopted_head=<sha>` and
    the merge log carries `admitted_by=contributor-lane:adopted-by-hive`. A
    contributor push over the adopted head yields the adoption (074 → 072,
    `AdoptedHead` cleared), so the next pass falls through to the two paths
    below; a superseding adoption (`hive/adopt-<n>`) is never admitted on the
    original PR — its App PR merges through the self-authored lane and closes
    the original. Off with `governor.labels.stage.adoption.auto_merge: false`
    (default on). Every other gate below still applies.
  - **Registry**: the author's contributor-registry profile has a trust tier in
    `require_tiers`. The sweep logs `contributor-lane admitted
    reason=contributor-lane:registry-trusted registry_tier=<tier>` and the
    merge log carries `admitted_by=contributor-lane:registry-trusted`. A
    profile at `newcomer`/`contributor`/`revoked`, no profile at all, or
    `registry_tiers_sufficient: false` falls through to the marker path with
    that path's skip reasons unchanged.
  - **Claim marker**: the PR body closes a same-repo issue
    (`Fixes`/`Closes`/`Resolves #N`) whose App-authored `hive:claim` marker has
    `kind=contributor`, `who=` equal to the PR author, and `hive=` equal to this
    hive's `hive_id`. Markers from other commenters, other kinds, other authors
    or other hives are rejected with distinct skip reasons
    (`contributor-lane:no-claim`, `contributor-lane:claim-author-mismatch`,
    `contributor-lane:claim-other-hive`); a body with no closing keyword skips
    with `contributor-lane:no-linked-issue`. The marker's `tier=` must be in
    `require_tiers` (`contributor-lane:claim-tier-untrusted`) and it must say
    `verified=true` (`contributor-lane:claim-unverified`).
    A released claim only supplies context for a refusal. If the author's
    registry tier is below `require_tiers`, the skip reason is
    `contributor-lane:claim-tier-untrusted`.
  - **Auto-promotion**: when the marker path fails on tier, the conservative
    clean-history ratchet (`auto_merge.contributor_tier.auto_promote_after_merged`,
    default 5; negative disables) admits the author if their last N merged
    PRs have no revert or sentinel-alert evidence — none is itself a revert,
    none carries the sentinel label, none was undone by a later merged
    `Revert "<title>"` / "This reverts commit <sha>" PR — and the author is
    not `revoked` in the registry. By default the merges are counted across
    **every repository the hive manages**
    (`auto_merge.contributor_lane.auto_promotion_scope: hive`): trust is a
    property of the person, and the small satellite repos of a multi-repo
    hive never reach the threshold on their own (hivecommons/docs#481 sat 17h
    at `contributor-lane:claim-tier-untrusted` while the same author had nine
    clean merges in hivecommons/hive; #14517). The PR's own repository is
    walked first; only when it is short does one `search/issues` query
    (`is:pr is:merged author:<login> repo:… repo:…`) find which other hive
    repos hold the author's merges, and only those are walked for revert
    evidence — a revert or sentinel hit in any repository blocks. When
    GitHub refuses that query with `422 Validation Failed` (a listed
    repository was renamed, deleted or is invisible to the App, or the
    author cannot be searched), its repositories are re-asked one at a time
    so the searchable ones still count; each refused (author, repository)
    pair warns once (`contributor-lane auto-promotion search cannot see
    repository for this author`) and is left out of the search for an hour
    (#17148). Any other search failure counts the PR's own repository only.
    Promotion is a property of the author in the hive, not of a PR, so the
    sweep announces it **once per (hive, author)**: the first PR that earns it
    gets a `<!-- hive:trust-promoted login=… merged=N scope=hive
    repos=hive:4,docs:1 -->` comment ("@login is now trusted for
    contributor-lane merging in this hive … Applies to their open and
    future PRs here"), and the author's other open PRs, later PRs and PRs
    after a restart post nothing — the "announced" fact lives in the stage
    store (`trust-promoted:<login>`), with the PR's own marker as a
    fallback when the store was rebuilt. Revert or sentinel evidence that
    withdraws the promotion forgets the announcement, so regaining it is
    announced once more (#15443). Every admission still logs
    `contributor-lane admitted reason=contributor-lane:auto-promoted
    merged_prs=5 scope=hive repos=hive:4,docs:1`. `auto_promotion_scope:
    repo` restores the per-repository count.
- When neither admission path above vouches for the author, GitHub's
  `author_association` for the PR author must be `OWNER`, `MEMBER`,
  `COLLABORATOR` or `CONTRIBUTOR`; `NONE`, `FIRST_TIMER`,
  `FIRST_TIME_CONTRIBUTOR` or a missing value then skip with
  `contributor-lane:author-association`, outranking the marker path's own
  reason. A verified claim marker or a registry tier is this hive's own
  statement of trust and admits the PR regardless of the association —
  GitHub reports `FIRST_TIME_CONTRIBUTOR` for every relay contributor's
  first PR to a repo, which left admitted, green, reviewer-approved PRs
  skipping every cycle (#12344; #12195, #12290). An unmarked, unregistered
  first-timer is still never admitted.
- The diff does not touch `.github/workflows/**` or `.github/actions/**`, the
  boundary guard's rule files (`.github/workflow-boundary.json`,
  `.github/scripts/workflow-boundary.py`, its two tests), or the pinned
  golden files under `src/pkg/workflowmodel/{conformance,hivedefault}/testdata/**`
  (`contributor-lane:workflow-path`) — **or** a hive owner / trusted merger
  has explicitly approved the current head
  (`owner_approval_releases_workflow_fence`, default `true`,
  [#14664](https://github.com/hivecommons/hive/issues/14664)). Explicit
  approval is a GitHub pull-request review in state `APPROVED` that approved
  the current head's content, by a login the hive's merger authorizer trusts
  (the same bar that releases a `requires_human` verdict). GitHub moves an
  existing review's commit onto a later merge of the base, so the review
  counts when GitHub reports it on a head that is not a merge, when it was
  submitted after both the head commit's date and the hive's first listing
  of that commit as the PR head, or when the head adds nothing but base
  merges (by anyone) that leave the PR's diff unchanged since the commit it
  approved (or since a commit both dated and first listed before the
  review). The first listing of each head is kept in
  `pr-head-sightings.json` in the stage state directory; a commit with no
  listing on record (for example from before the upgrade) carries nothing by
  date, so a backdated content push cannot inherit an approval. The audit
  comment then says
  "carried over a base merge … (PR diff unchanged)"
  (projectbluefin/utah#1078). The same rule lets an approval on the previous
  head answer the swarm's `requires_human` after such a merge instead of
  asking the owner again. The other forms are a dashboard
  approval (`/hive decision approve`, which posts `/lgtm` + `/approve`
  attributed to the maintainer and bound to the head) or a trusted merger's
  own `/hive decision approve` comment (a reason may follow on the same
  line) posted after the hive first observed the head. An unmarked
  approval is bound to the PR `updated_at` pinned on the hive's first
  sweep of the head, not to the push: an approval typed
  between the push and that sweep is judged stale and must be typed again
  (fail-closed by design,
  [#14754](https://github.com/hivecommons/hive/issues/14754)). Approval on an
  earlier head never counts: a new push re-arms the fence and the 085 note
  reads "awaiting owner approval … re-approve after a push"; its **What to
  do** asks for that review (a `/hive approve` reply does not release the
  fence) and still lists a sentinel alert or hold label a person must clear
  (projectbluefin/testsuite#1037). The one exception is the hive's own base
  refresh — the update-branch the lane runs on a BEHIND PR under a strict
  up-to-date rule, or another merge of the base branch GitHub verified as the
  App's (signed, committed by `web-flow` or the App). When every commit
  between an approved head and the current head is such a merge (at most
  five in a row) and the PR's three-dot diff against the base is
  file-for-file what was approved, the approval carries over and the lane
  logs `workflow-path fence approval carried over hive base refresh login=…
  approved_head=… head=…`. The earlier approval is read from a trusted
  merger's standing `APPROVED` review, a dashboard approval marked for that
  head, or the hive's own audit marker for it; the approver must still be
  trusted. A contributor commit re-arms the fence even when it leaves the
  workflow files alone (the existing head-bound rule), as do a rebase, a
  base merge pushed by anyone but the App, a base merge that changed the
  PR's own hunks, and a base merge that changed anything in a `.github/`
  file the PR also changes. A base merge that edited some other file the PR
  changes only away from the PR's hunks (the hunks identical, their line
  numbers moved) still carries
  ([projectbluefin/utah-packages#924](https://github.com/projectbluefin/utah-packages/pull/924)). A typed `/hive decision approve` that
  releases the fence while the swarm's `requires_human` verdict asks for a
  person is also recorded as the answer to that question on the head, as
  the dashboard's approval is, so the owner of their own PR (whom GitHub
  refuses as a reviewer) clears both gates with one command; a decision
  recorded on the head after the comment stands instead. The audit comment
  says whether the approval answered the verdict or which command still
  does. When the approval is already recorded and the PR is parked for
  another reason, **What to do** says there is nothing more to approve
  instead of asking for it again
  ([Danathar/zfs-aurora-complex#254](https://github.com/Danathar/zfs-aurora-complex/pull/254)). That
  holds when the lane stopped at an earlier gate (a fork-guard check, a
  hold) before it reached the review gate or the fence: the stage pass then
  reads the head's trusted approval itself (cached per head for ten
  minutes), and the 085 note lists neither the reviewer's `requires_human`
  question nor the fence "awaiting owner approval" that the approval
  already answered, and the same-head 085 re-park does not ask it again
  ([projectbluefin/utah-packages#1181](https://github.com/projectbluefin/utah-packages/pull/1181)). While the
  approval is still owed and a sentinel alert is open on the same PR, **What
  to do** says that **Approve** on the PR's Activity monitor row (or
  `approve` through the admin MCP's `repository.item_decision`) records the
  approval and clears the alert's label in one action, and that an Approve
  review or a typed `/hive decision approve` approves but leaves the label
  for a maintainer to remove. When released
  the lane logs `workflow-path fence released by owner approval login=…
  head=…`, leaves one `<!-- hive:workflow-approval head=… by=… -->` audit
  comment per head (with `from=<approved head>` when the approval carried
  over), and the PR goes through every other gate below like any
  other. The release covers the workflow fence only: a head that also deletes
  tests stops at `contributor-lane:tests-removed` (the next bullet) before any
  approval is read. Merging such a PR needs the App's **Workflows: Read and write**;
  when GitHub refuses the merge for want of it the lane marks the PR
  `hive:unauthorized` (step `merge-workflow-path`), stops retrying that
  head, and the approved head parks at `090-ready-for-human-merge` for a
  person's **Merge** click as before. With the toggle off, or with no
  approval, a workflow-path PR is never merged by the hive.

  This fence holds on every merge path, whoever wrote the pull request:
  the hive's own lane (with the trusted bots), the trusted-author lane, the merge-request relay, the
  labels handed to Tide and the members of a merge train
  ([#28409](https://github.com/hivecommons/hive/issues/28409)). The same
  approvals release it and the same two settings scope it, whether or not
  `contributor_lane.enabled` is on. An owner on their own pull request
  approves it with `/hive decision approve`. A pull request a trusted merger
  queued at its current head, or merges from the dashboard, already carries
  that approval. The tests-removed rule below stays the contributor lane's.

  One pull request is exempt: a promotion of one protected release branch
  into the next. An `auto_merge.promotions` rule must name its source, target,
  head branch and author, an App must have opened it, and the source branch
  must take changes only through pull requests **and** require at least one
  approving review of them — the classic setting's
  `required_approving_review_count`, or the highest count the active ruleset
  `pull_request` rules name, read live each time. The premise of the exemption
  is that the workflow edit already passed this fence on its way into the
  source; a source configured for zero approvals breaks it, so such a source —
  like one whose protection cannot be read — keeps the fence and its
  promotions wait for an owner like any other workflow change (the promotion
  lane itself still matches any pull-request-only protection whatever its
  count). Every commit it brings must
  already be on the source branch, except for one merge of the source into the
  target that leaves each fenced file as it is on the source.
  One more commit, or a merge that edits such a file, and it waits for an
  owner like any other. A forward-merge no rule names is not a promotion here.

  Which edits trip this fence is `workflow_fence_scope` (default `all`).
  With `all`, every file under `.github/workflows/**` or
  `.github/actions/**` does, and so does every boundary-guard rule file and
  every golden file under the two `testdata/**` trees named above. With
  `human_merge_paths`, only a fenced file (a workflow or action file, a
  boundary-guard rule file or a golden file) that also matches the repository's
  `auto_merge.human_merge_paths` does, read with the same matcher as the
  human-merge-path rule. Any other workflow edit, such as a pin bump or a
  tightened `permissions:` block, needs no owner approval: it goes through
  review, CI, soak and every other gate here like any other change. The
  scoped fence fails closed:
  - a repository with no `human_merge_paths` entry keeps the full fence;
  - a renamed fenced file (any of the classes above) always trips it,
    because GitHub's file list names only the new path;
  - when GitHub refuses the merge for want of the App's **Workflows: Read
    and write**, the head is marked `hive:unauthorized`
    (`merge-workflow-path`) and stays fenced for a person's merge, as an
    owner-released head does.

  A listed file still gets the human-merge-path label as well, and a head that
  touches any `human_merge_paths` file is a person's merge whatever is
  approved: the stage never asks for the owner approval on it, names the
  human-merge path instead, and parks it at `090-ready-for-human-merge`
  under that reason once it is reviewed, green and soaked (an unanswered
  `requires_human` verdict still asks for its decision at 085). A PR the
  pin-only exception might admit keeps the approval ask. List every
  reusable workflow and local action your release workflows call, not only
  the top-level files: an edit to an unlisted one merges after review.
  Three things ignore the scope:
  - the tests-removed fence below;
  - held fork CI runs, which the lane never approves for any fenced-file
    edit — a workflow or action file, a boundary-guard rule file or a
    golden file, the same widened list the fence holds
    ([#28724](https://github.com/hivecommons/hive/issues/28724)) —
    (`approve_held_runs_for_registry_trusted`);
  - adoption, which never publishes any fenced-file edit (the same list)
    as an upstream branch.

  Sentinel is separate. Its `sensitive_path` behaviour flags
  `.github/workflows/**` and `.github/actions/**` by default and labels a
  contributor's PR `sentinel-alert`, which blocks this lane until a person
  clears it (`contributor-lane:sentinel-blocked`). For routine workflow
  edits to merge without a person, `sentinel.sensitive_paths` must also
  leave those globs out. That key replaces the whole default list, so copy
  the defaults and drop only the workflow and action globs; Sentinel's
  content rules (permission widening, secret exposure, CI-gate weakening,
  remote code execution) still read every workflow patch (see
  [Suspicious-activity alerts](operator-reference/sweeps-and-operations.md#suspicious-activity-alerts-sentinel)).

  Both keys can be set for one repository instead of the whole hive, for
  example when some repositories belong to maintainers who have not agreed
  to the looser setting. Under `project.repo_policies`,
  `workflow_fence_scope` replaces the hive-wide scope and
  `sentinel_sensitive_paths` replaces the hive-wide Sentinel list, for that
  repository only. Either can be stricter or looser than the hive-wide
  value, and a later change to the hive-wide value does not reach a
  repository that has its own. A repository with `human_merge_paths` scope
  but no `human_merge_paths` entry still keeps the full fence. An invalid
  value stops the config from loading, and the running hive ignores one
  that gets through and uses the hive-wide value.

  An owner can set, change and clear either override without editing
  hive.yaml. In Settings, use **Workflow fence scope per repository**
  (Features → Auto Merge) and **Sensitive files per repository**
  (Security → Suspicious Activity); choosing the hive-wide value clears the
  override. The same writes go through `PUT /api/config/auto-merge`
  (`contributor_lane.workflow_fence_scope_repos`) and
  `PUT /api/config/governor/security` (`sentinel.repoSensitivePaths`), or
  the admin MCP `auto_merge.update` and `sentinel.settings` operations,
  whose previews name what each change loosens in each repository. Each
  write changes only the repositories it names, never the hive-wide value,
  and is recorded in the audit log. `settings_read` lists the overrides.

  ```yaml
  project:
    repo_policies:
      - repo: website
        workflow_fence_scope: human_merge_paths
        sentinel_sensitive_paths:   # replaces sentinel.sensitive_paths for this repository
          - OWNERS
          - CODEOWNERS
          - .github/workflows/release*.yml
  ```
- The diff does not delete a test file or remove 25+ test lines while
  deleting at least 3× what it adds (`contributor-lane:tests-removed`).
- Required CI is green on the current head, using the same merge-CI gate as
  the App self-merge tier.
- A reviewer agent is configured (otherwise `contributor-lane:no-reviewer`:
  the tier never merges unreviewed), and `review-verdicts.json` records an
  approving aggregate verdict for the current head
  (`require_reviewer_verdict`, default `true`). Missing or failing verdicts
  skip with `contributor-lane:no-verdict`. On a hive whose review swarm is
  off (`review.require_approval` or `review.fan_out` unset), no reviewer is
  ever asked, so a head with no verdict skips with
  `contributor-lane:review-off` instead and parks at
  `085-needs-decision`: a person merges it, or the owner turns the swarm on
  or `require_reviewer_verdict` off. The pair is a configuration
  contradiction, so the hive reports it on its own dashboard as a config
  error (alert `config-review-verdict-without-dispatch`) at boot, after
  every `hive.yaml` reload and after every config save, naming both
  settings and the fix, but only while the lane evaluates some repository
  (auto-merge on for it, or switched off at L6 and staged observe-only):
  below ACMM level 6 the lane skips every repository and holds nothing, so
  the alert stays down there (hivecommons/hive#27108). Held rows read
  "waiting for a review that is switched off" with the same fix. The
  dispatch-disabled review-stall fleet report covers only repositories with
  auto-merge enabled and stays quiet below ACMM level 6. Neither setting is
  changed for the owner (hivecommons/hive#25484). A `requires_human` verdict a
  trusted merger answered on the head clears this gate; on a PR no diff
  fence trips, the lane itself records a trusted merger's typed
  `/hive decision approve` posted after the head as that answer (the same
  rule the workflow-path fence uses), so it does not wait for the un-park
  sweep, which reads only stage-labelled PRs (hivecommons/hive#16121).
- Sentinel has no blocking finding (`contributor-lane:sentinel-blocked`), the
  reporter-trust gate has not held the PR (`contributor-lane:reporter-trust-hold`),
  and no reviewer has an outstanding `CHANGES_REQUESTED`.
- No excluded label (`hold`, `do-not-merge*`, `needs-human`, `blocked`,
  `needs-rebase` by default), not draft, mergeable, no human-merge path.
- The head SHA has stayed green for `soak_minutes` (`0`/unset = default 30;
  the shortest real soak is `1`). The soak is measured from when the head
  went green — the latest `completed_at` over its check runs, read once per
  (repo, PR, head) and then pinned in process — so a pod restart or upgrade
  does not restart it; a new push restarts
  the soak. The skip reason is the stable `contributor-lane:soaking`; the
  soak head, start and window are recorded once on the stage record, so the
  stage tracker computes "N left" from that deadline at request time instead
  of the hive re-stamping its note every pass. The window is also editable
  from the Activity Monitor's ⚙ → Toasts & timing ("Pre-merge soak"), which
  writes `soak_minutes` through `PUT /api/config/auto-merge`; the lane reads
  the knob on every pass, so a running soak follows the new window.

Merges squash through the same effect-claimed `MergePR` path as the other tiers,
log `automerge merged tier=contributor-lane admitted_by=<path>`, record the
sweep audit, and leave one comment naming the admission path: `Merged by hive
contributor-lane auto-merge: CI green for ≥120m, reviewer verdict approve,
claim by @author on #N verified.` for the marker path, or `… @author holds the
trusted tier in this hive's contributor registry.` for the registry path.

```yaml
auto_merge:
  contributor_lane:
    enabled: true                 # default on; false restores the human /lgtm wait
    soak_minutes: 30
    require_reviewer_verdict: true
    repos: []                     # optional allow-list; empty = all watched repos
    exclude_labels:
      - hold
      - do-not-merge
      - needs-human
      - blocked
      - needs-rebase
    require_tiers:                # operator-granted tiers only (trusted, merger, advisor)
      - trusted
      - merger
    registry_tiers_sufficient: true   # a require_tiers tier on the author's registry profile admits without a claim marker
    auto_promotion_scope: hive        # count clean merged PRs across every hive repo (repo = this repository only)
    approve_held_runs_for_registry_trusted: true   # approve action_required runs once per head for registry-admitted authors
    owner_approval_releases_workflow_fence: true   # a trusted merger's approval on the current head lets the lane merge .github/workflows/** PRs
    workflow_fence_scope: all         # human_merge_paths = fence only workflow / action files listed in auto_merge.human_merge_paths
  contributor_tier:
    auto_promote_after_merged: 5      # clean merged PRs before the lane trusts an author on its own; negative disables
```

The block is editable from **Settings → Features → Auto Merge →
Contributor-lane auto-merge** (enable switch, soak minutes, reviewer-verdict
switch, required tiers, auto-promotion scope, workflow fence scope,
excluded labels, repository allow-list) through the
same owner-only `GET/PUT /api/config/auto-merge` overlay.

**Operator workflow.** To let a known contributor's relay PRs merge
unattended (for example `mrbobbytables`):

1. The contributor proves their GitHub login once:
   `curl -X POST -H "Authorization: Bearer <their GitHub token>"
   <hub>/api/contribute/reissue-token`.
2. Grant them `trusted` (or `merger`) in **Contributors**.
3. Issues the relay leases to them from then on carry `tier=trusted
   verified=true`, and their green, reviewed, soaked PRs merge through this
   tier. A contributor the lane has not admitted — no tier in
   `require_tiers`, no claim on the head — keeps waiting for a human
   `/lgtm`; the [merge-gate self-satisfaction
   pass](#prow-merge-gate-self-satisfaction-lgtm--approved) never labels an
   author the lane's own admission refuses
   ([#28600](https://github.com/hivecommons/hive/issues/28600)).

A claim keeps the tier the contributor held when it was taken, so grant the
tier before the issue is leased.

**No decision during CI/Review; the operator has the last word on
untrusted merges.** A contributor PR is not parked at
`stage/085-needs-decision` on a reviewer decision marker alone. While it is
in CI/Review the hive runs CI and the review swarm to completion and the
row always names its mover; the only early exit is a concrete security /
trust finding (`review.IsSecuritySensitiveFinding`: high-risk marker,
security perspective hold, security-class question, finding on a sensitive
path — `sentinel.sensitive_paths` plus `security.sensitive_paths` — or
insecure behaviour flagged), recorded as `decision_finding` and printed as
`the review found: …`. Anything else goes back to the clanker or is
advisory and the PR keeps moving. At the merge gate a contributor the lane
cannot vouch for parks at `stage/090-ready-for-human-merge`
(`contributor-lane:claim-tier-untrusted`, `untrusted-author-role`, the
human-merge rule) and waits for the operator's merge — the hive never
auto-merges an untrusted author's PR, however green, approved and soaked.
See [review-swarm.md](review-swarm.md) ("Contributor and human-authored
PRs: no decision in CI/Review").

### CI-aware merge gate

Every lane's CI gate reads the **required** checks: it answers "is branch
protection satisfied", not "is the proof in". On tuna-os/escape-hatch#261 the
real proof was four `workflow_dispatch` runs of a 60–100 minute Windows
end-to-end workflow on the PR's head branch — not PR checks and not required
checks. The contributor lane saw green required checks for its 30-minute soak
and merged; all four runs failed after the merge (also tuna-os/escape-hatch#234 and tuna-os/escape-hatch#248).

`auto_merge.ci_awareness` (default **on**) closes that gap at the merge step of
every lane: the contributor lane (sweep and the merge-request relay's lane
evaluation), the self-authored sweep (App, trusted bots, branch promotion),
the queued (merger-approved) sweep, the trusted-author tier, the serialized
lane's final authorize for the exact head, the GitHub native merge queue
enqueue (it follows the same gates), the merge-request relay for every author,
and the Prow self-satisfy pass before it applies `lgtm` + `approved`. The gate
(`pkg/github/automerge/automerge_ci_awareness.go`) holds the merge when:

| Reason | When |
| --- | --- |
| `merge-hold:label:<label>` | The PR carries a hold label (`hold_labels`, default `needs-e2e`). Stage 085. |
| `merge-hold:title:<marker>` | The title contains a hold marker (`hold_title_markers`, default "do not merge" / "do-not-merge", case-insensitive, so `[DO NOT MERGE]` holds). Stage 085. |
| `ci-in-flight:<workflows>` | Any workflow run on the head SHA — or on the head branch, created after the head was pushed, from the PR's own head repository — is `queued`, `waiting`, `requested`, `pending` or `in_progress`, whatever its event (`pull_request`, `push`, `workflow_dispatch`, `schedule`, …). An **advisory** run (below) holds at most `max_advisory_hold_minutes` and its reason says so: `ci-in-flight:mutation (advisory, held 12m/30m)`. Stage 060 ("CI running"). |
| `ci-failed-run:<workflow>=<conclusion>` | The **latest** run of any workflow on the head concluded `failure`, `cancelled`, `timed_out` or `startup_failure` (`block_on_failed_runs`, default on). A later green run of the same workflow on the same head clears it; a `pull_request_target` run GitHub's default block refused before any job is GitHub's refusal and does not count. |
| `ci-runs-unreadable` / `ci-awareness-deferred` | GitHub refused the listing (fail closed, retried next pass), or GitHub is pacing the hive and the head's runs are not cached (no cold read under rate-limit caution). |

`ignore_workflows` names workflows the gate neither waits for nor blocks on
(a labeler, a stale-bot). `needs-e2e` is also in the default
`contributor_lane.exclude_labels` and `trusted_authors.exclude_labels`, so
those lanes stop it at admission as `label:needs-e2e` too.

**Required and advisory runs.** Waiting for every run, required or not, cost
hivecommons/pluk#584 thirteen minutes: the PR was approved 5/5 while an
advisory "Mutation" workflow ran for 50-plus minutes, and it held at merge
admission until the reviewer's approval was invalidated by a base merge. On a
repository whose branch protection hive cannot read, every check looks
required, so an advisory job was indistinguishable from one the merge must
wait for. The gate now classifies an in-flight run **without reading branch
protection**:

- The required set is the operator-declared `auto_merge.required_checks`
  (per-repository `auto_merge.repos[].required_checks` included).
- A run's checks are the head's check runs in the run's own check suite.
- A run with a check in the required set is **required**: it holds without
  bound, exactly as before.
- A run with checks on the head but none required is **advisory**: it holds
  while it is younger than `max_advisory_hold_minutes` (default 30) and is
  released after, with one log line, and the merge proceeds on the required
  checks.
- A run whose workflow produced no check on the head at all is **unrelated**:
  it holds nothing.
- When the required set is **unknown** (no `required_checks` declared) every
  run keeps the unbounded hold, which is the pre-existing behaviour;
  `ignore_workflows` is the configured advisory list there, and those
  workflows are not waited for at all.

The escape hatch is kept at the bound: a `workflow_dispatch` end-to-end run of
a workflow that is not in the required set still holds a green, approved head,
just no longer past `max_advisory_hold_minutes`. A failed advisory run still
blocks through `block_on_failed_runs`, and a run that has not published any
check yet is left to the required-checks gate, which holds on a required check
that has not reported.

**Adaptive soak.** The contributor lane's soak stretches to how long the
repository's CI usually takes. Per workflow the gate takes the `percentile`
(default p90) of recent completed run durations (`lookback_runs`, default the
last 50 completed runs in the repository; a workflow that ran on the head but
not in that window, such as a nightly suite dispatched on the PR branch, is
read by workflow ID). The relevant workflows are those that ran on the head
(any event) and those that normally run for pull requests, so a nightly-only
workflow that never runs for PRs does not stretch every soak. Once one pull
request run of a workflow has been measured, its `push` and `schedule` runs are
left out of its typical time: a workflow can do far more work after a merge
than on a pull request. The effective
soak is `max(contributor_lane.soak_minutes, slowest typical + margin_minutes)`,
capped at `max_soak_minutes` (6h); it never shortens the configured soak. The
soak clock still starts when the required checks go green, so a run in flight
holds the merge and the soak counts down at the same time. The merge comment
and the relay refusal say why the lane waited:

```text
Merged by hive contributor-lane auto-merge: CI green for ≥104m (adaptive soak:
windows-e2e-nightly typically takes 94m (p90 of 12 runs) + 10m margin; no
workflow run on the head in flight or failed), reviewer verdict approve, …
```

The Activity Monitor's pre-merge soak countdown (stage 095) uses the same
effective window.

**API budget.** A head's run listing (one `?head_sha=` call, plus one
`?branch=` call when the PR's head branch is known) is cached for one minute,
so the several merge-step checks of one sweep share it. Run-time statistics are
cached for six hours per repository (a failed read for 15 minutes). The gate
only runs for PRs that passed every other gate of their lane.

**An unfinished optional run blocks the merge, and the hive can re-run it.** A
run that ended `cancelled` or `timed_out` never said the head is good, so with
`block_on_failed_runs` on it holds the merge even when every required check is
green. By default the stage pass re-runs a `timed_out` run, and any `stale` run
on the same head, through the Actions API, at most
`auto_merge.ci_rerun.max_per_head` times per run (counted by GitHub's run
attempt, so a restart does not reset it). Nobody asked for that re-run, so on a
pull request the hive did not open the write-back gate wants the review opt-in
label. A person re-runs it instead where
`auto_merge.ci_rerun.enabled` is `false`, or where it is not set and
`auto_merge.ci_rerun.before_asking` is `false`.

`auto_merge.ci_rerun.enabled: true` turns on the other re-runs described below
(a run that never got a runner, another bot's red pull request) and parks a pull
request whose re-run was refused or did not help. Turn it on under
**Settings → Features → Auto-merge → Re-run red optional CI runs**, or with
`ci_rerun_enabled` in the admin MCP's `auto_merge.update`. It applies on the
next pass, without a restart.

**A head a worker called "nothing to change" is re-run without that switch.**
A worker that finds a red head needs no commit, because a check is a flake or
needs a re-run, may not press "Re-run jobs" itself. The stage pass re-runs the
red runs on that head, at most `max_per_head` times per run, unless
`auto_merge.ci_rerun.enabled` is `false`
([#27632](https://github.com/hivecommons/hive/issues/27632)). The worker asked
for it, so the write-back gate does not ask for a review opt-in label on a pull
request the hive did not open (`worker-requested-rerun`); the `ci_rerun` level,
a paused repository, the repository mode and `own_only` still decide. Only runs
that already ran on the head and ended `failure`, `timed_out` or `stale` are
restarted: a run that waits for a maintainer's approval is never started this
way, so a fork's first run stays a maintainer's to approve. A cancelled run is
re-run only when it was cut off: a job of it ran and GitHub's own annotation
on it says it was stopped under it (`The operation was canceled.`, or the job
time limit's sentence), every cancelled job's annotations were read, and none
says that a person, an app or a newer run of its concurrency group cancelled it
(`The run was canceled by @<login>.`, `Canceling since a higher priority
waiting request for <group> exists`). A cancel somebody chose stands, and so
does a cancel nothing explains: no job started, or no annotation says why. Once the re-runs are spent
the pull request is parked with the run named, as below.

**The hive does not ask for a step it may take itself.** Before a pull request
is parked for its owner, the hive works out what **Let hive decide** would
answer. Where that answer is one of four steps that approve nothing and can be
undone, it takes the step and does not ask:

1. Re-run CI that ended without a verdict. When every red run on a head ended
   `timed_out` or `stale`, or `cancelled` without anybody having chosen to
   cancel it, and none ended `failure`, nothing on the head is a worker's or the
   author's to fix. The stage pass re-runs those runs, at most `max_per_head`
   times per run, with nobody asking. Nobody asked, so the write-back gate
   applies as for any CI re-run: on a pull request the hive did not open it
   wants the review opt-in label. The same goes for an optional run that timed
   out. A head that is still red afterwards is left the red head it was; it is
   not parked by this re-run.
2. Send the pull request back to be rebased onto its base.
3. Send it back to get CI green.
4. Hand the hive's own pull request, or one it adopted in place, back to its
   fix lane with the rest of its fix list.

Steps 2 to 4 are taken where the simple workflow would otherwise put
`needs-human` on the pull request (see
[When a worker cannot act](simple-workflow.md#when-a-worker-cannot-act)), at
most `max_per_head` times on one head. After that the owner is asked, as
before. Never taken this way: an approval, a merge, a close, an adoption,
clearing a security flag, lifting a hold or a park label, a plan that keeps the
park for a person (owner-only, person-only, a recommendation), and anything on
a pull request that carries `hold`, `needs-human`, `needs-owner`,
`decision-needed`, `human-only`, a needs-decision stage label or a
`do-not-merge` label. A send-back moves the pull request's stage label to the
fixing stage, as a person's send-back does; no other label changes. The step is
a write nobody asked for, so the write-back gate decides: the hive's own pull
request, or one it adopted in place, is its own item, and any other needs what
the gate asks of a needs-decision note (`needs_decision_comment`: the level and
the review opt-in label, unless the repository's mode is `full`); a repository
whose mode allows no comment gets none. The step is counted in the operator
action ledger before it is taken, and is not taken when that write fails. What
it posts says the hive decided with nobody asked and mentions nobody for it.
Where a worker reported that the head only needs a re-run and GitHub refuses
the hive that re-run (the App has no Actions write, and the repository has no
`ci-rerun-request.yml` workflow to ask), nothing is sent back: the
owner is asked, because only a person can re-run it. Each step is in the audit log as
`hive_auto_action`, a send-back is also in the pull request's operator action
history as the hive's own *Let hive decide*, and the row carries the newest one
as `auto_action`. `auto_merge.ci_rerun.before_asking: false` switches steps 2
to 4 off, and step 1 where `auto_merge.ci_rerun.enabled` is not `true`
(`ci_rerun_before_asking` in `PUT /api/config/auto-merge` and in the admin
MCP's `auto_merge.update`). With `enabled: true` one part of step 1 stays on
whatever `before_asking` says: the re-run of an optional run that timed out,
with any `stale` run beside it, which `enabled: true` turns on by itself and
which parks the pull request with the run named once its re-runs are spent. To
have no re-run that nobody asked for, set `enabled` to `false` or leave it
unset with `before_asking: false`. `auto_merge.ci_rerun.enabled: false` stops
every part of step 1.

A job's own `timeout-minutes` also ends the run `cancelled`. For an optional run
that timed out or never got a runner (not on the `no_work_needed` path or a head
whose every red run was cut off, which go by the cut-off rule above), the hive
re-runs it like a `timed_out` one, but only when GitHub's annotation on every cancelled job says the job exceeded
its maximum execution time *and* the job ran at least the `timeout-minutes` its
workflow gives it. A job whose `timeout-minutes` is an expression rather than a
plain number (`timeout-minutes: ${{ matrix.timeout }}`) cannot be read, so a
run of that job stays with a person as well; only that job is given up on, and
the workflow's other jobs keep their limits, so runs without it are still
re-run. A person's cancel or a concurrency group leaves no such
annotation, and a job's own code can print one with the same words, but it
cannot stretch the span GitHub records for the job without limit: the runner
enforces `timeout-minutes`, and a person's cancel stops a job before its limit
fires — except that the job's `always()` and `cancelled()` steps keep running
through GitHub's cancellation grace period (about five minutes), which the
recorded span includes. A forged annotation therefore passes only when a
person's cancel lands inside that window of the limit, and the re-run budget
caps what even that can cost. So that a person's cancel stands, every other
cancelled run is left alone, and with `auto_merge.ci_rerun.enabled: true`, once
only those hold the head back, the pull request is parked at 085 as
`ci-rerun-cancelled:<workflow>`. The separate one-time re-run of a cancelled
*required* check on an approved head (`check-cancelled:rerun`) is not governed
by this switch.

While a re-run is going the row reads *CI · re-running a check* in the Activity
Monitor (`ci-rerun:running`). What follows applies with
`auto_merge.ci_rerun.enabled: true` and to a head a worker called "nothing to
change"; after a re-run only `before_asking` allows, the row stays the red head
or unfinished run it was. If the
run is still not green once its re-runs are spent, the pull request is
parked at 085 as `ci-rerun-exhausted:<workflow>`. Where the App lacks Actions
write, the hive asks the repository's `ci-rerun-request.yml` workflow for the
re-run (`auto_merge.ci_rerun.request_workflow`, on by default). That workflow
allows two re-runs of one run, whatever `max_per_head` says. A request that
failed, or that has not started the re-run within 10 minutes, is made again, at
most three in all. Without the workflow, or after the third, the pull request is parked as `unauthorized:rerun-ci`, and GitHub is asked again at most
once an hour per repository. A run that ended `failure` on a head nobody called
"nothing to change" is re-run this way only in the two cases below, and the hive never pushes a commit
or updates a branch to restart CI: a new head voids the approvals on the old
one. To let an optional workflow's result not matter, list it in
`ignore_workflows`.

**An optional run that never got a runner is re-run too.** When GitHub cannot
find a runner for a job, it cancels the job, writes the annotation "The job was
not acquired by Runner of type hosted even after multiple attempts" on it, and
ends the run `failure`. Nobody cancelled that run and none of its code ran. With
`auto_merge.ci_rerun.enabled: true` the stage pass re-runs the failed jobs of
such a run, up to 8 times (or `max_per_head`, if that is higher), when every job of the run that
neither passed, was skipped nor ended `neutral` is `cancelled`, has no runner
and no steps, and carries that annotation. The first re-run starts at once; each
later one waits until 3 hours after the last attempt ended, because a shortage
of a runner type can last for hours. While it waits the row reads *CI ·
re-running a check* in the Activity Monitor (`ci-rerun:running`). A run on the
same head that timed out or ended `stale` is re-run with it,
within the `max_per_head` bound. Any other
`failure` run on the head stops it, because that one needs a fix. Where GitHub
refuses this re-run, or the write-back gate is closed, the row stays a failed
optional run (`ci-failed-run:`) for a person and is not parked as
`unauthorized:rerun-ci`: a refusal can be answered before the hive has read the jobs, so
it cannot tell a never-got-a-runner run from a real failure.

**Another bot's red pull request is re-run too.** The hive pushes nothing to a
pull request a dependency bot or a workflow opened, and the bot does not read
its CI, so a network error left it red until the bot's next run. With
`auto_merge.ci_rerun.enabled: true` the stage pass re-runs the failed jobs of its
red runs, required or optional, at most `max_per_head` times each
([#27329](https://github.com/hivecommons/hive/issues/27329)). It covers dependency
bots, `auto_merge.trusted_bot_authors` and the logins `review.bot_authors` names
exactly, not a bot's pull request the hive adopted. Cancelled runs are left
alone. If the head is still red after that, the row stays red and waits for the
bot's next run; it is not parked at 085 for it. On a bot's pull request the
write-back kind `ci_rerun` needs the opt-in label unless
`writeback.kinds.ci_rerun.unlabeled_min_level` is set.

**A required check no job produces is named.** An approved head that has waited
`auto_merge.ci_rerun.required_check_report_grace` for a required check, with
every run on it finished, is parked at 085 as
`required-check-never-reported:<check>`: usually a job or matrix entry was
renamed, and a maintainer fixes the required name or the workflow.

Set `auto_merge.ci_awareness.enabled: false` to restore required-checks-only
gating. See the
[operator reference](operator-reference/README.md#app-self-merge-sweep-auto_merge)
for every key.

### Issue-author credit at merge time

Every merge the hive performs — the self-authored, trusted-author,
contributor-lane and queue sweeps as well as `hive-merge` relay requests —
credits the humans who opened the issues the PR closes. The merge reads the
closing references the PR already carries (`Fixes|Closes|Resolves #N` in the
body) and resolves each referenced issue's author with at most one
`GET /issues/{n}` per newly seen issue, cached for the life of the process
(attributed as `hive:merge_credit` in the API-quota ledger). Bots and Apps
(`type=Bot`, `[bot]`/`-bot` suffixes, `github-actions*`), the PR author
themself, and issues that are really PRs are skipped; the remaining logins are
de-duplicated and appended as `Co-authored-by: <login>
<id+login@users.noreply.github.com>` trailers to the squash commit message. A
`merge-method/merge` PR gets the trailer on the merge commit instead; a rebase
merge has no commit to carry it and is left alone.

`Co-authored-by` is the trailer GitHub counts toward the contributor graph, so
a reporter whose issue was fixed by someone else's clanker shows up on the
repository's contributors page rather than only in the issue timeline. It is
purely additive: the branch's own commit subjects, bodies and `Signed-off-by`
lines are reproduced unchanged ahead of the new trailers, so the squash
sign-off gate and `check-squash-signoff-attribution.sh` see exactly what they
saw before plus the credit. This is the single mechanism: a hive-opened PR
already carries the trailer on its commits (`issue-coauthor.sh`,
`hive-open-pr`), and the merge recognises an existing trailer for the same
login (by noreply address or login) and does not add a duplicate. The credited
logins are recorded on the merge audit entry (`issue_authors=`) and in the PR's
review-evidence `merge.issue_authors`, so dashboards and DIBS statistics can
report them. If the branch's commits cannot be read at merge time, the hive
falls back to GitHub's default message rather than risk dropping a sign-off.
Switch it off with `auto_merge.credit_issue_authors: false` (#14581).

Every hive squash also credits the people who wrote the branch commits, as
GitHub does when it writes the squash message: each human commit author other
than the PR author gets a `Co-authored-by` trailer, so a contributor whose
commits were adopted into someone else's PR stays credited. This does not
depend on `auto_merge.credit_issue_authors`. Bots, AI tools and commits GitHub
cannot link to an account are skipped, and a person the message already
credits is recognised under any address shape — noreply or personal — and not
named twice.

GitHub acts on a closing keyword anywhere in a commit message, even inside
backticks. When the hive builds the squash message it rewrites a reference
quoted in code, so `Fixes #12` given as an example lands as `Fixes issue 12`
and closes nothing. A closing trailer outside code is kept.

A closing trailer in a commit message is not kept when the PR body says that
issue stays open (`#N stays open`, or a `Refs #N` / `Part of #N` line that says
the work is partial): the merge would close an issue the PR left open. The
hive refuses the merge with `closing-contradiction-commit:#N` until the commit
message is reworded or the body no longer says the issue stays open
([#26452](https://github.com/hivecommons/hive/issues/26452)).

A PR body that names a close only conditionally ("to choose option A, close
#N", "Option A: close #N", "if …, this would close #N") is refused the same way, with
`closing-contradiction:#N`: GitHub closes on those words even though the PR
does not mean to, and hive itself does not read them as a claim
([#29126](https://github.com/hivecommons/hive/issues/29126)).

### Issues close only after the merge

The hive never closes an issue for a pull request that has not merged. The
only PR-driven close path is close-on-merge (`CloseOnMergeLedgerSweep`,
`close_on_merge.go`), which reads the PR back from the forge and returns
`pr_not_merged` without touching the issue unless `merged_at` is set (or
`merged` is true); opening a PR, admitting it to the merge train or the
pre-merge soak, and a `Fixes #N` in its body change nothing on the issue. On
GitHub's default branch GitHub itself closes the issue in the same instant
the PR merges, attributed to whoever pressed merge; on a release line the
hive's sweep does it on the next pass, with a "Fixed by #N (merged …)"
comment. Every such close goes through the central `CloseIssue` (which
refuses tracking issues and honours the reporter-confirmation gate) and is
counted by the direct-write ratchet, so no other code path can grow a close
of its own.

A merged PR closes an issue only when it does not leave the issue open. The
close path reads the same decision the issue's coverage comment states ("the
PR body says this is partial/non-closing work … Hive will not add a closing
keyword"): no closing keyword for the issue, and a `Refs #N` / `Part of #N`
reference or wording such as "#N stays open". Such a PR labels the issue
`hive/partially-addressed` and leaves it open. An issue that carries
`hive/verified-open` or `hive/partially-addressed` is closed only by a PR
whose own text closes it, never by a branch name, claim or comment link
alone.

An issue whose own body still has unticked task-list boxes is never closed on
merge either (neither by close-on-merge nor by the issue-stage lane's
merged-PR close), whatever the merged PR's text claimed: the boxes are the
same work-remains signal the task-list sweep trusts, so the strong-claim
close is withheld (verdict `unticked_task_boxes`) and the issue gets one
`<!-- hive:close-on-merge-unticked -->` note naming the merged PR
([#29126](https://github.com/hivecommons/hive/issues/29126)). The note asks
the write-back gate first, with the close's own kind (`issue_close`): a
repository whose policy refuses it gets neither the note nor the close
(verdict `writeback_gated`, re-checked after the same window). The claim is
re-checked after the recheck window, so ticking the last box lets a later
sweep close the issue; a person can always close it by hand.

A dependency bot's branch (a `renovate/` head ref, or a Renovate, Dependabot
or mergeraptor author) is never a branch-name claim: its trailing number is
the version it bumps (`renovate/…-fedora-43`), so the branch name alone never
makes merging the bump close an issue. The other evidence still counts: a
closing keyword in the bot PR's own text, an issue comment that links the PR
(the close-on-merge backfill), and, on the default branch, any closing link
GitHub already has for the PR, which GitHub acts on itself.

Every sweep compares references as `owner/repo`, whatever name the
repository is configured under: the backfill sweep passed the short name and
closed projectbluefin/utah-packages#490 on a `Refs #490` PR.
`GET /api/close-on-merge/wrong-closes?days=N` (owner only; at most 500 closed
issues per scan, cached for 10 minutes) lists the issues closed that way for
maintainers to reopen; the hive reopens nothing itself.

Only a closing keyword closes. A merged PR whose only reference to an issue
is non-closing (`Refs #N`, `Part of #N`, `Addresses #N`, ...) never closes it
through close-on-merge, even when the claim ledger, a covered-by-PR comment
or a branch named after the issue links the two: the author's own `Refs` is
the stronger signal, and the sweep records the verdict `refs_only` (logged
at info) and settles the claim. An issue labelled `hive/partially-addressed`
is likewise left open (`partially_addressed_no_closing_keyword`) unless the
merged PR names it with `Fixes`/`Closes`/`Resolves`. The same weaker-signal
rule applies when the merged PR closes a different issue: a PR whose text
claims to close another issue with a closing keyword (`Closes #N`, prose
such as `Fixes the crash in #N`, or a cross-repo `Closes owner/repo#N`) and
names no closing keyword for this one does not close an issue it is linked to
only by its branch name, a claim-ledger row or a covered-by-PR comment; the
sweep records `closes_other_issue` (logged at info) and settles the claim
(#25114 was closed this way by a PR that only closed #25115,
[#25335](https://github.com/hivecommons/hive/issues/25335)). The Forgejo sweep only
ever acts on closing keywords, and the task-list sweep, which otherwise
accepts a merged `Refs` PR once every box is ticked (#7071), does not close
a `hive/partially-addressed` issue without a merged closing PR either
([#19956](https://github.com/hivecommons/hive/issues/19956)). None of this
touches decomposed-parent auto-close or the per-repo `parent_autoclose`
setting.
The tracker shows the consequence honestly. A follow-up or duplicate PR whose
body names an issue an *earlier* PR already delivered — `Refs #15422` on
#15425 after #15426 merged, `extending #15058` on #15431 after #15068 merged —
sits under the struck-through issue with the chip **closed by #N**, linking
to the merged PR GitHub records as the closer
(`closedByPullRequestsReferences`, with the hive's merged ledger as the
fallback). Only a merged PR is ever named: an open PR with `Fixes #N` is
listed under the same relation and has closed nothing. When no merged closer
can be found the chip reads **closed · this PR unmerged**, never a bare
`closed` that could be read as the issue having been closed before its fix
merged.

### Stage labels

Every sweep cycle also writes the hive-owned `stage/NNN-*` label for each PR
it evaluated, derived from the same per-lane reason it logs
(`contributor-lane:no-verdict` → `stage/050-review-pending`, unless the
swarm's known verdict is `requires_human`, which the lane also reports as
no-verdict → `stage/085-needs-decision` with reason
`reviewer-verdict:requires_human`,
`contributor-lane:soaking(...)` → `stage/095-pre-merge-soak` (admitted, soak window
running; promoted to `stage/100-merge-queue` once the soak is complete), approve verdict +
green CI but no lane decision yet → `stage/080-awaiting-merge-admission`
(a stall there is logged on the PR with the lane's last skip reason), red CI on a
human-authored PR → `stage/071-needs-author`, on a clanker PR →
`stage/072-returned-to-contributor`, a trusted human's changes-requested
review or `/hive decision <text>` on a hive-authored PR's current head →
`stage/070-fixing` with reason `human-changes-requested` and one fix kick
carrying the text ([#13041](https://github.com/hivecommons/hive/issues/13041);
a direction the *Let hive decide* delegate recorded is marked as the
delegate's. On contributor and adopted PRs, where the stage pass reads the
recorded decision, a trusted maintainer's APPROVED review of the same head
submitted after the direction supersedes it: the head reads as approved and
no fixer is kicked for the direction again, unless a person's
changes-requested review stands on the head or was carried onto it over the
hive's base merge. The pass re-checks that approval against GitHub and drops
it only when a read shows the review no longer stands, so a dismissal
brings the direction back while a failed read keeps the approval (but an
approval no read confirmed does not lift a requires_human merge block on
its own). Both hold
on that head only: once an approval has superseded the direction, the
hive's base merge carries neither record to the new head. The self-authored
sweep (the hive's own PRs and trusted bots' PRs, and the contributor lane's
sentinel-blocked and human-merge-required paths) keeps its existing rule
for every recorded decision, typed or delegated: a trusted approval of the
head submitted after the decision supersedes it unless a changes-requested
review stands on that head itself; there too a failed review read no longer
revokes a recorded approval),
hold / sentinel alert → a **gate on the PR's real stage**, not a stage of its own (the column follows CI / review / merge-queue progress, the Merge queue cell reads *Held · sentinel · confirm intent* / *Held · hold*, and the lanes refuse the merge on the label itself — a parked PR never merges unattended, [#17327](https://github.com/hivecommons/hive/issues/17327); a gated head GitHub reports `dirty` still goes back to its author for the conflict, 072 / 071 / 070, with the gate kept), hive-authored PR, or a contributor PR the hive adopted in place (from 074, never re-authored; Approve leads its answers), whose fix
dispatch is refused with `fix-attempts-exhausted` → `stage/085-needs-decision`
with reason `fixer-exhausted:<N>` and a once-per-head decision comment (re-author /
hand to a person / close as not planned; a stale `decision-answered` cannot pull it
back to 070 while the head is unchanged, [#15744](https://github.com/hivecommons/hive/issues/15744)), untrusted author with an approve verdict at the
current head, green checks, DCO and soak done →
`stage/090-ready-for-human-merge` (only a maintainer's `/lgtm` `/approve` is
missing; the dashboard derives a compact **human-merge reason code** from the
090 record's lane reason — `prstage.HumanMergeReason` — so the gate cell says
why a person merges: `workflow-files` (`contributor-lane:workflow-path`),
`tests-removed`, `manual-merge-policy` (`human-merge-path`), `branch-protection`,
`merge-method`, `auto-merge-off` (`repo-auto-merge-disabled`), `untrusted-author`
(every trust reason: `untrusted-author-role`, `claim-tier-untrusted`, `no-claim`,
`no-linked-issue`, `claim-unverified`, `claim-author-mismatch`, `claim-other-hive`,
`author-association`), `unauthorized` (the App's 403, #14595), `reviewer-deferred`
(`reviewer-verdict:requires_human` a trusted merger approved), and `policy` for
any other lane reason, quoted in the tooltip; #14658), merged → no stage), plus one `role/*` label saying
which admission tier the lane actually used, one `author/*` label saying who
wrote the PR (`human`, `clanker` = a contributor's own agent, `hive` = this repo's
own; #12581) and `stage/stalled` when nobody
but the hive has touched the PR for the stage's dwell (never while checks run
or the reviewer verdict is pending). Backward moves are a one-line stage
comment and dashboard history, not a label. Writes happen only when
the planned set differs from the labels already on the PR, under the
`hive:stage_labels` REST caller, and the whole family is switched by
`governor.labels.stage.enabled`. The mapping table, numbering rules, dwell
thresholds, the mermaid state machine and the off-happy-path flow
(072 → nudge → 074 → takeover) are in
[labels-and-control-signals.md](labels-and-control-signals/stage-labels.md#stage-labels-stagennn--the-pipeline-state-machine);
the code is `src/pkg/stagelabels` and
`src/pkg/github/automerge/automerge_stage_labels.go`. Adoption
(`stage/074-adopted-by-hive`, `automerge_contributor_adopt.go`) reuses this
sweep's own red-PR route: the superseding App PR it opens from `hive/adopt-<n>`
is red with the contributor's failures, lands in `ci-failing.json` like any
hive-authored red PR, and the scanner's FIX-BEFORE-NEW kick rebases and fixes
it on that branch (never a replacement PR), after which it follows the normal
`050 → 100` path. A **fork** PR (or one whose head repository is unknown)
that CANNOT be finished on the fork's own branch is left with its author at
`072` (nudge and queued `fix-pr` task). After the `072` dwell (24h) since
the nudge on that head, or at once while the author's relay is away past
the adoption clock, the hive takes it over onto `hive/adopt-<n>` through
`supersedeAdoptedPR`, but only while every guard holds: the fork allows
maintainer edits, the PR's own diff publishes no fenced-file change — a
workflow or action file, the boundary guard's rule files
(`.github/workflow-boundary.json`, `.github/scripts/workflow-boundary.py`
and its two tests), or a pinned workflow golden file under
`src/pkg/workflowmodel/{conformance,hivedefault}/testdata/**`
([#28724](https://github.com/hivecommons/hive/issues/28724)); a branch in
the base repository runs with the repository's secrets
and write tokens and skips its fork-only guards, so a fork diff that edits
any of them is still never published from the hive, a diff
fence it trips (a test deletion) is carried in the copy's body so its merge
stays a person's, and no sentinel alert, hold (a `hold`-class label, a
configured hold or a `hive-pause/<id>` pause; a gate label
`ready-for-review`/`decision-needed` counts only when a person applied
it — the hive's own gate does not hold its takeover, which only opens a
copy PR that still goes through review, and one whose events cannot be
read keeps counting (the takeover is re-read every pass, so a failed
read fails closed),
[#29441](https://github.com/hivecommons/hive/issues/29441)) or reviewer
hand-off to a person (or a red check only the fork guard explains)
stands. **Trade-off (owner decision, 2026-12-19,
hivecommons/hive#25415):** the copy is a same-repository branch, so the
fork's code runs with the repository's secrets and write tokens. What makes
that acceptable is the recorded diff fence plus the carried-fence gate (a
fenced diff keeps its merge a person's) together with the guards above.
A head that cannot be taken over parks at `085` as
`adoption-stalled:fork-rehome-refused` with a maintainer ask naming the
guard. The ask also names why the fork's own branch could not be updated
when the hive can read it: a base-side change
under `.github/workflows/` (GitHub refuses any App push to a fork that
carries one, whatever the App is granted, so a person runs **Update branch**
or `gh pr update-branch`, or merges the base in locally on a conflict), or a
fork that allows no maintainer edits (the author turns them on or pushes).
With a base-side workflow change and maintainer edits allowed, the ask also
offers the smaller step: push the requested change to the fork's branch on
top of its current head, without updating it, since **Update branch** alone
leaves a review finding open (hivecommons/hive#22751).
In-place adoption on the fork's own branch (when the contributor allows
maintainer edits) is unchanged, and a base-side workflow change does not stop
it when the fix needs no base sync: the repository does not require a current
base (`auto_merge.require_current_base`), GitHub reads the PR as mergeable
(not `dirty` or `behind`, mergeability known), no conflict is reported, no
check is red on the head (a red check may be one the base has since fixed),
and the PR's own diff leaves `.github/workflows/` alone. The fixer then pushes
its fix on top of the existing head and the base is left alone, so no
workflow change reaches the fork (projectbluefin/media-writer#83); if such an adoption later needs a re-home,
the hive records the refusal and the next pass parks it at `085` with the
same ask. When adoption is in-place on the contributor PR's own
branch, the hive owns the head it pushed: once that head is green, approved
by the reviewer, DCO-clean and soaked, the contributor lane admits it under
the hive's own authority (`contributor-lane:adopted-by-hive`, see the
admission paths above) rather than waiting for the original author's trust
tier or a maintainer `/lgtm`; a changed head stays adopted only with hive-controlled evidence
(GitHub-linked App commit metadata; the stage store only remembers SHAs that
already passed that check);
forgeable git author/committer names and emails are treated as contributor
pushes and release adoption once repo evidence exists
(`governor.labels.stage.adoption.strict_attribution`, default on). Push-capable
App-authored agents commit with the App bot noreply email (keyed by the bot's
GitHub user id, not the App id) so their fixer pushes
normally provide the GitHub linkage, while their commit name/sign-off still
shows the lane. An in-place adoption does not sit at 074 forever: the sweep
re-evaluates every adopted record each pass, and when the hive cannot finish
on the contributor branch because a blocking review-swarm finding was left
on a head that sat idle for the 074 dwell, it converts to a supersession
(`reason=in-place-stalled`) and the superseding PR takes the same red-PR /
review-fix route. A hive commit the squash sign-off gate strips
(`hive-signoff-attribution`) now re-homes immediately if the lane cannot
elect a merge commit: an App-authored superseder changes the squash
attribution while preserving the contributor's commits and sign-offs.
All DCO and merge gates still run on that PR. Loss of push access also
re-homes immediately (`reason=push-rehome`). A pushable `needs-rebase` or
conflicting branch first gets the normal fixer window; if its head remains
unchanged past the 074 dwell, the same sweep supersedes it
(`reason=rebase-rehome`) rather than parking at 085. Previously escalated
adoptions are re-evaluated for these recoveries too (#13975). A red adopted
head whose failing check is green on the base branch tip — the shared-CI
flake or red base it fell to was fixed since, but the head never ran CI
again — is recovered before anyone is asked: the sweep merges the base into
the head when it is behind (GitHub update-branch, which works on a fork the
maintainers may edit) or re-runs the failed workflow jobs when it is current,
at most once per (head, base tip) and three times per adoption, logged as
`adopted PR recovery` with `reason=update-branch`, `rerun-failed-jobs` or
`skipped:<why>` (`skipped:dependency-bot-branch` for a behind `renovate/*` or
dependency-bot branch, which is never updated; `skipped:fork-workflow-update`
when the base changed `.github/workflows/` and the head is in a fork, which
GitHub refuses to update for any App whatever the base installation grants;
`skipped:workflow-permission` when a branch of the base repository was refused
because the token lacks `workflows: write`); an escalation already in place for that head is released
(hivecommons/hive#14500). An adoption with nothing the hive can
push past the dwell — after that recovery was tried and the head is still
red — goes to `stage/085-needs-decision` as
`adoption-stalled:<lane reason>` with one comment naming the blocker (once
per head and reason, retried until GitHub accepts it), so the
dashboard shows a person's item, not a silent 074; "waiting on maintainer
lgtm" is only ever the state at 080+ (hivecommons/hive#12858). The dwell runs
from the head's last hive push, a red optional check alone is not a blocker
unless the repo's auto-merge is off (a person merges there,
projectbluefin/actions#752), and the escalation releases back to 074 when its reason clears
(hivecommons/hive#13040). The issues a PR covers
follow it: once the sweep stages a PR at 050 or later, the enumeration cycle
writes the same stage on each linked issue (`stage/040-covered-by-pr` until
then), so the issue list and the PR list read the same
([#12436](https://github.com/hivecommons/hive/issues/12436)).

An adoption pair is one logical PR everywhere a person might otherwise be
asked to pick between PRs (hivecommons/hive#15495). A clanker- or
hive-authored original closes in the adopting pass by policy
(`governor.labels.stage.adoption.close_superseded: on_adopt`, the default;
`on_merge` keeps it open until the copy merges): the write-back gate admits
the close as `superseded-agent-pr` without the repo opt-in label the
`contributor_adopt` kind otherwise wants, because the copy carries the same
commits and sign-off, without message lines that credit an AI tool. An original
whose fix no worker may push stays open until the copy merges, whatever this
setting says
([simple-workflow.md](simple-workflow.md#when-no-worker-may-push-the-fix-the-hive-carries-it-on)) (hivecommons/hive#15526 sat open beside hive's #15574
as "Adopted → #15574 · superseded" with the gate saying
`needs-opt-in-label`). A human-authored original still needs that opt-in
label to close in the adopting pass; without it the gate keeps it open after
supersession (`needs-opt-in-label`, or a fork the hive cannot edit) and it
sits at 072 "superseded by #N" until the copy merges. Either way the
superseded original draws in the Activity Monitor as one muted,
chevron-less line under the issue (greyed title, no stage strip) whose
trailing note reads "superseded · hive adopted → #M" — or "superseded ·
closed · hive adopted → #M" once it is closed — on a single line (the title
ellipsizes first); the hover carries the long form ("Hive re-authored this
PR as #M with the same commits and sign-off. This PR closes as superseded
when #M merges." / "…is closed as superseded."). The tracker marks it
`superseded_by: M`; the line stays only while #M is open and listed and
drops once #M merges or closes. The issue's caption, open-PR count, parked-PR check and "Let hive decide — all N
PRs" fan-out all see only the hive's copy: the original's review verdict never
gates the issue, and the copy's body carries every `Fixes #N` / `Refs #N` line
of the original (an annotated `Refs #N — partial` travels as the bare
reference, so the copy keeps the issue link). The original counts again only
when the copy is closed without merging (`adopted_by_state` closed /
closed-twice / copy-failed).

A clanker PR entering `stage/072-returned-to-contributor` also triggers the
contributor nudge: the sweep keeps one `<!-- hive:contributor-nudge
reason=<slug> head=… -->` comment per PR and reason class naming the failing
checks / review asks — a changed reason or new head edits that comment in
place; one re-nudge after `auto_merge.nudge_repeat_after` (default 72h) if
the condition persists, then no more — and hands the diagnosis to the
contribute hub, which — when the author's relay heartbeat is fresh — pushes a `fix-pr`
interrupt task into their relay session (parallel sub-session or preempt,
per the relay's declared capability) under a per-relay-connection fix budget;
queued fixes are served before new work ("contributors should clean up their
mess before taking on new stuff"). Code:
`src/pkg/github/automerge/automerge_contributor_nudge.go`, `src/pkg/fixqueue`
and `src/pkg/dashboard/contribute_fixqueue.go`.

When the review swarm asked for changes, the nudge's **Review asks** say what
it asked for, not only that it asked. After the line "the review swarm
requested changes" comes one `review finding: path:line title` line per
in-scope finding of the head's verdict (at most five, then one line counting
the rest). A reviewer can also block without a structured finding and explain
itself only in its summary ("still present at this head"); the nudge then
lists one `review summary: <perspective>: <summary>` line per blocking
reviewer instead, so a blocking verdict never reads as the lead line alone.
The relay's `fix-pr` task carries the same lines. A PR that a gate holds (an
open sentinel alert, a hold-class label) gets the same list: the contributor
lane stops at the gate before it reads the verdict, so the stage pass, which
reads the verdict itself to send the PR back, hands what the review asked for
to the nudge. A verdict that does not block adds no such lines.

One exception: a PR the merge train holds because **another open PR already
fixes the same issue** (lane reason `merge-train:duplicate-of#<winner>:…`)
is parked with its author — 072 for a relay contributor, 071 for a person,
070 for the App's own — as *superseded*, not at the merge gate as "Approved;
waiting its turn", and the 07x pass neither nudges nor adopts it: there is
nothing to fix, and adopting it would land the issue twice. The hold is
kept on the PR's stage record, so it outlives the head: every repair
offer — the fix queue, the claim holder's rework call, the reviewer's fix
dispatch and the shared rework lane — reads the record, and a push no
longer drops the hold and returns the PR to the workers
([#29023](https://github.com/hivecommons/hive/issues/29023)). The record
lasts while the winner is open, or merged and the issue it closed is still
claimed; a winner closed unmerged, or a merge that left the issue open,
puts the PR back on its normal path. When the winner merges, a registered
relay's held duplicate with nothing left in it is closed after the usual
grace notice on repositories at ACMM L6 when
`supersession_sweep.close_held_duplicate_prs` is set (see
[the supersession sweep](operator-reference/sweeps-and-operations.md#supersession-sweep-supersession_sweep)). Its one notice
is the duplicate-fix sweep's gated `<!-- hive:duplicate-fix -->` comment;
the tracker pill reads *Duplicate of #winner · needs a pick*, the row's
caption names the winner (*held · waits for #winner, which fixes the same
issue*), and *Let hive
decide* on either row closes it as superseded
([#15469](https://github.com/hivecommons/hive/issues/15469)). The guard
also reads the sweep's superseded notice directly — once per head — when
the lane reason still names an older state: a loser parked for its red CI
before the sweep resolved its pair keeps reason `check-failing:…` until the
next lane pass records the duplicate-of hold, and without the notice read
the 07x pass would nudge its relay into a fix session that keeps pushing
heads to a superseded PR (hivecommons/pluk#714,
[#26367](https://github.com/hivecommons/hive/issues/26367)). A remembered
notice only stands while the keeper it named is still open and the loser
was not kept open after it. The keeper's live state is re-read each
pass, so a settlement voided by its keeper closing lifts the suppression
on an unchanged head exactly as the gate's fresh read un-settles the
pair; a loser a person reopened, or labelled `hive/keep-open`, is no
longer held by the notice either — the duplicate hold recorded behind
the keeper clears on the next stage pass and drops the remembered
settlement with it, so the same head is not held again, unless the
lane's own reason still names the PR that keeper's duplicate
(`merge-train:duplicate-of`): the train itself then re-asserts the
hold as its own pick, and only the lane naming another state lets the
kept-open read lift it. Upstream of
the train, an open PR's webhook that covers an issue also releases any
contributor task already dispatched on it (see
[operator-reference.md § Open-PR dispatch guard](operator-reference.md#open-pr-dispatch-guard-and-duplicate-fix-sweep-scanner)),
so the hive does not open the second PR in the first place.

The duplicate pick above sees one lane at a time. When the two PRs sit in
**different lanes** — the hive's own PR in the self lane and a trusted
human's PR in the trusted lane both closing one issue, as #15783 and
#15793 did for #15773 — neither lane's winner rule saw the other and both
marched toward merge. Every lane therefore also runs a **same-issue claim
gate** before its trains are grouped: a candidate whose closing issue any
other open PR of the repository also claims (`Fixes`/`Closes`/`Resolves`;
a `Refs` line is not a claim; an adoption copy and the original it
`Supersedes` are one change, not a pair; a draft cannot merge, so it is not
counted until it is marked ready — the answer is read fresh from the other
PR and fails safe, so a rival that cannot be re-read still holds) is held
with lane reason
`merge-train:claim-conflict#<other>:<issue>/0:0/0:` and the log line
`same-issue claim conflict undecided: #A vs #B` — in every lane, so
**neither PR is admitted** while the conflict stands. The hive does not
pick: the stage engine parks the held PR at 085, the tracker chevron reads
*held · duplicate of #B · needs decision*, the row's options name the
concrete PRs (*Keep #A — admit it to the merge queue*, *Close #A as
superseded by #B*), and *Let hive decide* only recommends ("Hold both: #A
and #B claim issue #N. Keep #B, close #A — or keep #A, close #B"). A
recorded trusted decision on a PR's head (the tracker's Approve, or any
`/hive decision` on it — the downstream gates still judge the merge) is
what lifts the gate for that PR; closing the other ends it
([#15810](https://github.com/hivecommons/hive/issues/15810)). One decision
the gate no longer waits for: a pair the **duplicate-fix sweep already
settled**. The sweep's superseded notice on the losing PR names the keeper,
and the gate reads it through the same authorship-verified marker read the
sweep's own announced-close retry uses — a marker anyone else typed is not
the hive's word, a notice the hive cannot attribute settles nothing, and
the named keeper is re-read and must still be open before its name parks
anything. A losing PR reopened after the notice, or labelled
`hive/keep-open`, is no longer settled by it, and a hold already recorded
behind that keeper clears. The settled keeper is admitted (the survivor no longer
sits behind its own loser, as #26145 sat behind #26161), and the settled
loser is held out as the sweep's duplicate behind the keeper the notice
names — parked with its author exactly like a loser the winner rule
picked — instead of waiting on a person at 085. This binds the claim gate
above, the pair the lanes split; a settled pair within one lane still
yields to the winner rule's own pick, which sees both PRs where the gate
sees one. An escalation notice (a
red or stale keeper against a green loser) settles nothing: the owner is
already picking
([#26367](https://github.com/hivecommons/hive/issues/26367)).

Both rules judge **heads at the merge gate only**: a head the lane last saw
green with every required verdict recorded, the readiness a train seat needs
([#17439](https://github.com/hivecommons/hive/issues/17439)). A same-issue
PR whose CI is still running, or whose review is outstanding, is not held:
the lane evaluates it on its normal path, so its row reads CI running /
review pending, never *needs a pick* or *needs decision*. Should that head
reach the merge point it is held there instead of merging — on an undecided
claim conflict, or behind the PR that already holds its issue — and from the
next pass it is held at the gate like any other. Two exceptions hold
whatever the head's readiness. The duplicate-fix sweep's
settled loser is one: the settlement does not depend on the head — a red-CI
loser kept riding its normal path to a "fix your CI" nudge and another
pushed head otherwise (hivecommons/pluk#714,
[#26367](https://github.com/hivecommons/hive/issues/26367)). A PR whose
hold the stage record already carries is the other: the record outlives
the head, so a push does not put the PR back on its normal path while the
winner stands — no repair offer reads anything but the record
([#29023](https://github.com/hivecommons/hive/issues/29023)). Within one lane the first
PR at the merge point takes the issue; when several are already at the gate
the pick is the usual green-first, then earlier-opened. The pick then
**stands** until the kept PR closes or is blocked for good (a person merges
it, not mergeable, a terminal required-check hold, a permanent merge
refusal): a check that goes red mid-run no longer hands the issue to the
other PR, so two PRs never point at each other. The kept PR is remembered in
memory per lane and issue; a restart re-plans.

### Hive-authored superseding PRs auto-merge

Owner rule (@clubanderson): *"if a pr is superseded by a pr that a hive
agent creates, it should auto merge"* — *"the only exception would be if
this is sentinel or some other emergent problem with the pr."*

A **hive superseding PR** is a PR the hive App itself authored
(`@hivecommons-hive[bot]`) whose body declares `Supersedes #N` — the PR a
takeover, close-first adoption or re-author lead opens to carry a
contributor's or bot's change. `github.IsHiveSupersedingPR` /
`github.HiveSupersedingPR` detect it; `PullRequest.Supersedes` carries the
number. Twice in one morning such PRs (#15649, #15646) parked at
`stage/085-needs-decision` on a reviewer's security-sensitive
`requires_human` and the owner had to click approve for work the hive had
already decided to carry. Under this rule they do not:

- **Reviewer findings go to the fixer.** On a hive superseding PR the
  aggregate (`review.hiveSupersedingFixRoute`) turns a `requires_human` —
  a risk-class decision question, a security-sensitive finding, an
  unresolved escalation — into `changes_requested` with the reason
  `hive-authored superseding PR: reviewer requires_human routed to the fixer; auto-merges once CI and review are clean`; the fixer
  addresses it and the swarm re-reviews, exactly like any other finding.
  A `reject` is not converted: it is an emergent problem with the PR. The
  stage engine captions the head *"hive-authored superseding PR —
  auto-merging once CI/review are clean"* (lane reason
  `hive-superseder:fixer`) rather than "needs your decision", and the
  reviewer prompts say so (`hiveSupersedingGuidance`).
- **Green and clean merges with no decision.** Once CI is green and the
  review has no open findings the PR follows the hive-authored admission
  path (`stage/080` → merge). The superseded PR is closed as superseded by
  the existing writeback (`Superseded by #N`) once it merges, as before.
- **The only exceptions are the hard stops**, computed in one place
  (`automerge.hiveSupersederHardStop`) and named in the 085 caption
  (`hive-superseder-hard-stop:<token>`):
  - `sentinel-unacknowledged` — the sentinel label is on and nobody has
    acknowledged its finding (`sentinel_acknowledged` in the review
    evidence bundle; an acknowledged sentinel, as on #15650, is not a
    stop);
  - `hold` — a `hold` / decision-class label or a repo/global hold;
  - `fix-attempts-exhausted` — the fixer spent its cycle cap on the
    reviewer's findings; reported as `ci-red-after-fixes` when CI is
    still red, `base-conflict-unresolved` when the head still conflicts;
  - `base-conflict-unresolved` — the hive's rebase-resolve episode
    already failed twice.

  A pending check, a first conflict or an ordinary reviewer finding is
  never a stop. The tracker row reads *"The hive's superseding PR would
  auto-merge (owner rule), but <stop>"*, and *Let hive decide* answers
  recommend-only, naming the stop (`delegatedecision.RuleHiveSuperseder`);
  without a stop it releases the PR under the same rule.

`auto_merge.hive_superseding.auto_merge: false` turns the rule off and
restores the previous behaviour (a `requires_human` parks the superseding
PR at 085 like any hive-authored PR).

### Empty-diff PRs of the hive's own

A PR of the hive's own (the App's, or an adoption it opened) whose diff
against its base is **empty** — GitHub reports zero changed files, and the
`base...head` compare agrees — carries nothing the base does not already
have. This is what an adoption looks like once the original's fix landed
through another PR. The hive closes it itself, through the writeback gate,
with the sweep's edited-in-place comment naming the PR that carries the
change (`<!-- hive-redundant-of: #N -->`, the marker the reviewer's verdict
set) and the `hive/superseded` label, and raises **no** human decision. The
same guards as the superseded rule hold: `governor.auto_close_superseded` on,
ACMM L6, not held / keep-open / draft / parked by a person, and a head at
least 15 minutes old so a branch mid-push is not read as empty. A *person's*
empty PR is never closed by the hive; it gets the decision prompt as before.
Code: `src/pkg/github/pr_empty_diff_hive_autoclose.go`, hooked from the
self-authored sweep and from the 085 route
([#15499](https://github.com/hivecommons/hive/pull/15499)).

Three things made #15499 sit a day at 085 instead:

- The adoption's dispatch records carried no `author_agent`, so the relay
  judged the App's own PR non-hive and its decision question went down the
  **contributor** lane (`contributor-lane:decision-requested`) to a person.
  Dispatch records now carry `hive_authored`, and the relay falls back to
  the PR author's login against the hive identity; an adoption routes
  through the self lane.
- Every merge-from-base pushed by the hive's own `update-branch` was a new
  head with no verdict, so the swarm re-reviewed and re-asked the same
  question (six heads, ~16 "Decision needed" reviews and 085 comments). A
  PR with no diff against its base now re-stamps its prior verdict on each
  head (`review.delta_rereview`); a decision question is identified by its
  `hive-redundant-of` PR (else its normalised words), and a second ask with
  the same identity refreshes the standing review in place and posts no
  second 085 entry comment.
- The tracker's *Decision needed* popover read the verdict at the current
  head only, so during a re-review it fell back to "a reviewer handed this
  PR to a person without a specific question". A row parked on a reviewer
  decision now quotes the newest decision-requested verdict on any head,
  shows a *redundant of #N* chip, and leads with **Close as superseded**.

**Already landed, by the reviewer's word.** #15647 and #15648 (adoptions of
#15324 / #15343) still parked at 085 with the question "should decide
whether to close this adoption … as already landed, since v5 already
contains the identical change via #15506": the empty-diff closer ran, but
its 15-minute freshness guard read the PR's `updated_at`, which the hive's
own labels and comments bump every pass, so the head was "too fresh"
forever. "Already landed / redundant / no-op" is the hive's own decision
about its own PR, not a person's. The 085 route now takes the
**already-landed** entry when the verdict for the head says so — the
`hive-redundant-of` marker, or wording that names the landing PR
explicitly ("already landed … via #N", "identical change merged in #N";
a question that merely mentions a PR is not a claim, and two candidate
numbers are ambiguous and name none). On that entry there is no
freshness guard (a reviewer confirmed this head), a head whose files
are each byte-identical on the base tip counts as empty when GitHub
still reports a diff, and the landing PR is taken from the marker or
the words; with no number the compare alone must prove redundancy. The
close is logged once with reason `self-authored:already-landed`
(tracker caption "already landed via #N — closing as superseded"),
and settles the adoption's lineage: each original the copy declared
`Supersedes #M` whose record names this copy is told, marked superseded
on the stage store (so the orphan recovery does not re-adopt a head the
base already has) and closed, and issues the copy would have closed are
closed with the redundant-of note. An issue that still has an open GitHub
sub-issue is left open with no note: its remaining work is in the
sub-issues. With stage labels on (`governor.labels.stage.enabled`, the
default) the issue stage sweep closes it once they are all closed; with
them off it stays open until a person closes it.
Only when the verdict names no PR
*and* the compare is not empty does the PR fall through to 085 as before
([#15647](https://github.com/hivecommons/hive/pull/15647)).

**Already landed, any author.** That entry was the hive's own: #15544, a
trusted contributor's PR for #15543, was +0/−0 against `v5` because
#15545 (merged) carried the identical change, and the reviewer's "should
decide whether #15544 can be closed as a no-op now that #15545 (merged)
carries this change" still parked it at 085 for nine hours. Whether a
change is already on the base is a measurement, not a trust call, so the
already-landed entry now takes any author's PR when the evidence is
unambiguous: the diff against the current base is empty (no files, or
every file byte-identical on the base tip) **and** the landing is proven
— the PR the reviewer named is merged, the issue this PR closes was
closed by a merged PR, or the compare lists no commits (the head is
contained in the base). "#N (merged)" in the reviewer's words names the
landing PR like "via #N" does. The hive comments "already landed via #N
— closing as superseded; thank you @author", closes the PR through the
supersession-close write-back gate, and logs
`already-landed:<author_kind>` (the caption is the same "already landed
via #N — closing as superseded"). A trusted author is treated exactly
like anyone else. A PR with a real diff, an empty PR whose landing is not
proven, a held or `keep-open` PR, or one a person parked keeps the
reviewer's question as before. The "Let hive decide" preview for such a
PR gives the evidence as its reason — "diff is empty — the change already
landed via #N (merged)" — never the author's standing
([#15732](https://github.com/hivecommons/hive/issues/15732)).

## Usage

```sh
hive-merge --repo <owner/repo> --number <N> [--method squash|merge|rebase] \
           [--expect-sha <sha>] [--update-branch]
# <N> may also be given bare: hive-merge <N> --repo <owner/repo> ...
```

| Flag | Required | Default |
| --- | :---: | --- |
| `--repo` | yes | — |
| `--number` (alias `--pr`, or a bare `<N>`) | yes | — |
| `--method` | no | `squash` |
| `--expect-sha` | no | auto-resolved (see below) |
| `--update-branch` | no | off |

Both `--flag value` and `--flag=value` forms work. `--squash`, `--merge`, and
`--rebase` are accepted as method shorthands. `--admin` is accepted and
**ignored** — the hive never admin-bypasses branch protection.

`--repo` and the PR number (`--number`, or a bare numeric argument) must
resolve, or the script exits `2`. The number must be an integer, or the script
exits `2`.

### `--expect-sha` is auto-resolved, not optional in effect

The merge-request watcher **requires** a non-empty `expect_sha` (the F4 TOCTOU
guard above) — a request with none is denied outright. Rather than push that
burden onto every call site, the script resolves the PR's *current* head SHA
itself when `--expect-sha` is not given, using the cached App token at
`/var/run/hive-metrics/gh-app-token.cache`, and pins it into the request. The
head is captured at request time, closing the TOCTOU window exactly as
intended, so existing call sites that never passed `--expect-sha` keep
working unchanged.

If the SHA cannot be resolved (no token cache, `gh` unavailable, or the
lookup fails), the script prints an error naming the token-cache path and
**exits `3`** rather than writing a request with no pinned head.

### `--update-branch`

When set, the watcher syncs the PR branch with its base before attempting the
merge (resolves the common "behind main" case). A failure to update the
branch is not fatal — the merge attempt still proceeds and surfaces the real
blocker. A dependency bot's branch (`renovate/*` head ref, or a Renovate,
Dependabot or Mergeraptor author) is never updated: the watcher logs the skip
and goes straight to the merge attempt, leaving the rebase to the bot.

## It is asynchronous, by design

On success the script prints the request path and returns `0`. **The PR has
not been merged yet at that point.** It merges on the next watcher tick
(polling every 10 seconds).

To confirm, poll the `.result.json` written next to the request file, or
simply check whether the PR is merged.

## Retries and what happens when a merge can't land

The watcher retries a failed merge attempt up to **3 attempts total**,
tracked across ticks via the prior `.result.json`. What happens after the
final attempt depends on why it failed:

- **A required check is failing or pending** (classified from GitHub's own
  branch-protection error text, e.g. "required status check ... has not
  succeeded") — the request is quarantined (renamed `.exhausted`), but the
  hive re-engages its fix loop for that PR instead of abandoning it, subject
  to a per-red-SHA re-dispatch cap.
- **The blocker is unfixable by pushing code** — a true merge conflict or a
  permission error (matched against GitHub's own wording, e.g. "merge
  conflict", "not accessible by integration", "403", "must be a member") —
  the request is quarantined (`.exhausted`) and not retried further; the
  result file records the last error.

An authorization denial (forge-resistance failure, `CanMerge` gate failure,
or F4 target-binding failure) is not retried at all — the request file is
renamed `.denied` immediately and the result file records the reason.

A malformed request file (invalid JSON) is renamed `.bad`.

## Where things live

| Path | What |
| --- | --- |
| `/var/run/hive-metrics/merge-requests` | request files the watcher consumes |
| `/var/run/hive-metrics/gh-app-token.cache` | cached App token, used to auto-resolve `--expect-sha` |
| `/var/run/hive/uid-map.json` | UID → agent-name map, used for a nicer log line |
| `/data/stage-labels.json` | persisted stage timing, last-activity clock and transition history for `stage/stalled` and the review-queue stage history; also the workflow-state visit records and the follow-up journal (run, held and failed entries) that `workflow-models.md` points operators at |
| `/data/stage-moves/` | every stage change of every issue and pull request, one file per month, kept for `dashboard.work_flow.stage_history_days` (default 90). Read by the Throughput charts only; nothing decides from it |

The UID map is **informational only** here. The watcher re-derives ownership
from the file's UID regardless.

## Repositories on the serialized lane

For a repository whose `merge_strategy` is `hive-serialized`, the watcher does
not merge on its own: the request goes through the serialized lane, which lets
only the pull request at the front of its target branch be brought up to date,
re-checked live and merged with its head pinned. A request for any other pull
request is deferred with `deferred: not at the front of the lane` and retried
on later ticks; a target branch with GitHub's merge queue is left alone and the
request is refused. Repositories on `direct` (the default) are unaffected. See
[Per-repo merge strategy](operator-reference.md#per-repo-merge-strategy-merge_strategy)
for the lane's guarantees, the remaining one-API-call window without GitHub's
up-to-date rule, fork handling and downgrade behaviour.

## Related

- [`hive-open-pr`](hive-open-pr.md) — the equivalent relay for opening a PR;
  same request-file mechanism and authorship model
- [Security threat model](security-threat-model.md) — forge resistance and the
  UID-ownership anchor
- [Agent configuration](agent-configuration.md) — ACMM levels and the
  merge gate (`CanMerge`, `ModeIssuesPRsMerge`) that governs whether an agent
  may merge a PR at all
- [Audit log](audit-log.md) — merges are recorded there with the requesting
  agent
