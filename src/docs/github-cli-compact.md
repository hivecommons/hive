# Compact GitHub CLI reads (`hive-gh`) and one-line denials

Issue [#12127](https://github.com/hivecommons/hive/issues/12127) (RFC #12134,
token-usage review item C3).

The GitHub proxy gates **requests**; it forwards **responses** unprojected.
`gh pr view`, `gh issue view` and `gh run view` therefore print bodies, every
comment, every review and every check at full size, all of which lands in the
agent's context window. Agents need a dozen fields to decide what to do next.

Two changes shrink that footprint without touching what the gates can see:

1. **`hive-gh`** — a projection front for the common read verbs that runs the
   gated `gh` with a fixed `--json` field set and a `--jq` filter that flattens
   verbose sub-objects. Installed at `/usr/local/bin/hive-gh` in the agent image
   (`bin/hive-gh.sh`).
2. **One-line denials** — every refusal from the gh wrapper
   (`bin/gh-wrapper.sh`) and the proxy (`pkg/proxy/github_proxy.go`) is one line
   — what was blocked, why, what to do instead — ending in a machine-readable
   `reason=<code>`.

## Invariants

- **Gate fields are never projected away.** Every field an authorization or
  merge gate reads stays in the compact set: `labels`, `author` (login, with a
  `[bot]` suffix for apps), head SHA (`headRefOid` / `headSha`), `baseRefName`,
  `isDraft`, `state`, `mergeable`, `mergeStateStatus`, `reviewDecision`, and
  check **name + conclusion** (both CheckRun and legacy StatusContext kinds are
  normalised to `{name,status,conclusion}`, folded to the newest attempt per
  check name and workflow — see
  [Which check view is authoritative](#which-check-view-is-authoritative).
- **Full fetch stays available on explicit demand.** `hive-gh --full <verb> …`
  (or `HIVE_GH_FULL=1`) hands the command to `gh` untouched. So does any call
  that already carries its own `--json`, `--jq`, `--template`, `--web`,
  `--comments`, `--log`/`--log-failed`: the caller chose a projection and
  `hive-gh` does not override it.
- **No new authority.** `hive-gh` is argv rewriting in front of whatever `gh`
  is on `PATH` — in the agent image that is the hive wrapper, so every mode,
  surface-allowlist, write-surface and merge gate still runs. Writes and verbs
  outside the table pass through unchanged.
- **The `--jq` filters only reshape.** They never `select()` rows away; a list
  is the same set of items `gh` would have printed, each one smaller. One
  exception, by design: `pr view`'s `statusCheckRollup` is folded to the newest
  attempt per check name and workflow, because gh's raw rollup is a
  per-attempt union that double-counts reruns — see [Which check view is
  authoritative](#which-check-view-is-authoritative).

## Field-set table

`hive-gh --fields` prints this table from the script itself; the script is the
source of truth.

| Verb | Compact `--json` fields | Reshaping | Dropped (`--full` restores) |
|---|---|---|---|
| `pr view` | number, title, state, isDraft, url, author, headRefName, **headRefOid**, baseRefName, **labels**, **mergeable**, **mergeStateStatus**, **reviewDecision**, **statusCheckRollup**, additions, deletions, changedFiles, updatedAt, body | labels → names; author → login; checks → `{name,status,conclusion}`, folded to the newest attempt per name and workflow | comments, reviews, latestReviews, reviewRequests, commits, files, assignees, milestone, projectCards, reactionGroups |
| `pr list` | number, title, state, isDraft, url, author, headRefName, **headRefOid**, baseRefName, **labels**, **mergeable**, **mergeStateStatus**, **reviewDecision**, updatedAt | per item: labels → names; author → login | body, statusCheckRollup (use `hive-gh pr checks <n>`), comments, reviews, commits, files |
| `pr checks` | name, **bucket**, **state**, workflow, link | — | description, event, startedAt, completedAt |
| `issue view` | number, title, state, stateReason, url, author, **labels**, assignees, milestone, createdAt, updatedAt, body | labels → names; author → login; assignees → logins; milestone → title | comments (`--full`, or `gh issue view <n> --comments`), projectCards, reactionGroups, closedByPullRequestsReferences |
| `issue list` | number, title, state, url, author, **labels**, assignees, updatedAt | per item, as above | body, milestone, comments |
| `run view` | databaseId, name, workflowName, displayTitle, status, **conclusion**, event, headBranch, **headSha**, attempt, url, jobs | jobs → `{name,status,conclusion,failed_steps[]}` | per-step detail and logs (`--full`, or `gh run view <id> --log-failed`) |
| `pr reviews` | reviews (runs `gh pr view <n>`) | `{reviews: [{id, author, state, body, submittedAt, commit}]}`; author → login; commit → oid | authorAssociation, includesPullRequest, reactionGroups |
| `pr comments`, `issue comments` | comments (runs `gh pr view` / `gh issue view <n>`) | `{comments: [{id, author, body, createdAt, url}]}`; author → login | authorAssociation, includesCreatedEdit, isMinimized, minimizedReason, reactionGroups, viewerDidAuthor |

`pr reviews`, `pr comments` and `issue comments` are `hive-gh`'s own verbs
(#20277): `gh` has no such action, so on GitHub `hive-gh` runs `gh pr view` or
`gh issue view` with the field above. On a Forgejo repo of a forge-only hive
the hive's read relay answers them, and `run view <id> --log` /
`--log-failed` / `run view --job <id> --log`, with the same keys; see
[Forgejo](integrations/forgejo.md). A caller's own `--json`, `--jq` or
`--comments` on such a repo (#20222) is answered by the same relay instead of
`gh`, which cannot reach the repo: `pr view --json reviews` or
`latestReviews` reads the reviews, `--comments` or `--json comments` the
comments, anything else the compact view. The relay's JSON comes back as is,
without the caller's field selection, `--jq` or `--template`, and `hive-gh`
says so on stderr. `--web` and `--watch` still go to `gh`.

Bold marks the gate fields. `body` is kept on the `view` verbs because it is
the work content; it is dropped from the `list` verbs.

Note that `pr list` / `issue list` are still refused for staff agents by the
wrapper's enumeration gate (the governor supplies the work queue in the kick);
`hive-gh` does not change that — the denial is simply shorter now.

## Which check view is authoritative

`gh pr view --json statusCheckRollup` (GitHub's GraphQL
`statusCheckRollup.contexts`) is a **per-attempt union, not a verdict**, and it
made two green PRs read as stuck on 2027-01-02 (#29523: #29454 and #29427,
~120 contexts whose `.state` read null while every workflow run was green).
Three mechanisms diverge it from what a gate needs:

1. **Kind-split verdict fields.** The rollup mixes `CheckRun`
   (`name`/`status`/`conclusion`, `.state` null) with legacy `StatusContext`
   (`context`/`state`, `.status` and `.conclusion` null). A consumer reading
   one kind's verdict field on every entry reads null for the other kind —
   114 of 118 entries on #29427.
2. **Rerun duplicates.** A rerun leaves the older check run in the rollup
   alongside the newer one (#29427's head carried `gate` twice,
   `required context scope` three times, 118 contexts over 108 names), so a
   raw count disagrees with the card and a stale failed attempt reads red
   after its rerun passed.
3. **Forever-pending legacy statuses.** A bot status such as Tide's `tide`
   sits `PENDING` on the head forever (after merge too), so "every context
   must resolve" never comes true.

The authoritative view is the **newest attempt per check name on the head** —
what GitHub's own merge box shows, and what the hive applies everywhere it
decides: `enrichPRCI` folds the REST check-run listing through
`dropSupersededMatrixPlaceholders` and `latestCheckRunsForPR`
(`pkg/github/commit_ci.go`), which is why the dashboard card counted 102/103
while the raw rollup served ~120 contexts. `gh pr checks` normalises the kinds
but still prints one row per attempt; `gh pr view --json statusCheckRollup`
serves the raw union. Consumers folding either view themselves need two rules
beyond newest-timestamp-wins:

- **An unresolved attempt is the newest attempt.** A rerun in flight
  (`QUEUED`/`IN_PROGRESS`, or a legacy `PENDING`/`EXPECTED` status) outranks
  every resolved attempt of the same check, however the timestamps read:
  GraphQL serves a zero-time `completedAt` (`0001-01-01T00:00:00Z`) on an
  in-flight run, so ordering by `completedAt // startedAt` alone lets the
  stale `FAILURE` beat its own rerun.
- **The same check name in two workflows is two checks, not two attempts.**
  Fold per name *and* workflow (on #29613's own head, `required context scope`
  ran in three workflows); folding per name alone lets a later `SUCCESS` hide
  another workflow's `FAILURE`.

Otherwise read the per-name check-run REST listing
(`repos/<o>/<r>/commits/<sha>/check-runs`, newest attempt per name — the shape
`bin/hive-baseline-check.sh` already uses), or use `hive-gh pr view`, whose
projection folds the union by both rules (keyed on check name and
`workflowName`, an unresolved attempt ranked first) and reports a
non-terminal state (`PENDING`/`EXPECTED`) as `conclusion: null` instead of a
conclusion that never resolves. The raw union stays available via
`hive-gh --full`.

## Denial format

Every refusal is one line on stderr (wrapper) or a one-line 403 body (proxy):

```
⛔ BLOCKED: <what was blocked — why — what to do instead> reason=<code>
⛔ ACMM proxy: <agent> (<mode>) blocked <METHOD> <directive> reason=<code>
```

The proxy also sets `X-Hive-Proxy-Reason: <code>` beside the existing
`X-Hive-Proxy-Blocked: true`. JSON denials (auto-merge disabled) are unchanged
apart from the header.

The prose may be reworded; the codes are stable identifiers:

| Code | Emitted by | Meaning |
|---|---|---|
| `gh_unavailable` | wrapper | real `gh` binary missing from the image |
| `token_cache_unavailable` | wrapper | per-agent scoped token not delivered (audit H3) |
| `no_github_repo` | wrapper | every repo of the hive is on another forge (`HIVE_NO_GITHUB_FORGE`), so no GitHub token exists; on Forgejo names the `hive-gh` reads and `hive-clone` (and `hive-push-branch` for a push-capable mode) instead (#20608) |
| `agent_restriction` | wrapper | per-agent pattern rule in `/etc/hive/restrictions/<agent>.json` |
| `contributor_auth` | wrapper | `gh auth` in contributor mode (#6659) |
| `surface_allowlist` | wrapper | subcommand not on the deny-by-default allowlist (#3840) |
| `ci_watch_blocked` | wrapper | blocking CI wait: `gh run watch` or `gh pr checks --watch` (#13587) |
| `write_surface_enforce` | wrapper, proxy | direct write from a lane under `write_surface.enforce` (#9587) |
| `author_identity_unresolved`, `author_mismatch` | wrapper | `--author` gate (#3072/#3982/#4044) |
| `enumeration_disabled` | wrapper | `gh issue list` / `gh pr list` for staff agents. `gh pr list --state merged` (no `--search`) is allowed: merged PRs are history, not a work queue. The denial names the reads that still work |
| `relay_missing` | wrapper | `hive-open-pr` shim absent |
| `issue_covered_by_open_pr` | wrapper | a contributor's `gh pr create` into its task's repository while an open pull request already closes the task's issue; the agent is told to stop and report `no_work_needed` (`HIVE_PR_COVER_CHECK=off` disables it, #26157) |
| `pr_open_claim_refused` | wrapper | a contributor's `gh pr create` into its task's repository — or, on a fix-repo task, into the declared fix repository that task's pull request is opened in (#28829) — that the hive refused permission for: the worker's claim on the issue is not live, the issue's one pull-request open permission was already given to another session, or the hive could not check the claim just then (the record failed, which is not a lapse; the refusal names the failed check and promises no retry, #28202). The ask itself always names the issue, whose claim is what the hive holds. The ask travels through the relay (`pr_open_ask` over its WebSocket); an unreachable hive is not permission once the claim must have lapsed. The agent is told to stop, leave a pushed branch in place for the hive to open the pull request from, and report `no_work_needed` (`HIVE_PR_CLAIM_ASK=off` disables it, #26375) |
| `pr_ready_not_owned`, `pr_ready_held`, `pr_ready_unverified` | wrapper | `gh pr ready` on a draft that the session's own login (the hive App's in a hive image) did not open, even when its body has a hive mark or a relay task names it; on a draft held by a label, by draft-first or by the analysis fact-check; or on a pull request that could not be read or, where the login is not known, whose owner could not be checked. `gh pr ready --undo` is checked for the owner only (#27622) |
| `mode_no_github`, `mode_advisory`, `mode_issues_only`, `mode_issues_and_prs`, `mode_unrecognized` | wrapper | agent-mode gates |
| `supervisor_no_issues`, `acmm_level` | wrapper | level-based fallback gates |
| `merge_no_identifier`, `merge_not_eligible`, `merge_gate_unavailable` | wrapper | merge-eligibility gate |
| `contributor_api_write`, `api_write_issues_pulls` | wrapper | mutating `gh api` |
| `empty_body`, `body_file_reference`, `blanking_edit` | wrapper | a create, comment or edit body that would post nothing usable: empty once trimmed (the footer would land alone; a create or comment with no body flag counts, unless `--fill`/`--template`/`--web` asks gh to build it; reviews may stay empty), only an `@file` token (`gh api -f body=@reply.md`, `--raw-field body=@…`, `--body @reply.md`: gh posts the filename, so use `-F` or `--body-file`; a lone `@login` mention is allowed), or an edit that blanks the existing body. The proxy (`issue_shape`) and the comment relays refuse the same file-reference body (#20789) |
| `repo_paused` | proxy | repo paused by the operator (#6203) |
| `agent_repo_scope` | proxy | agent not scoped to the repo (#6204) |
| `repo_auto_merge_disabled` | proxy | `repo_policies[].auto_merge=false` |
| `review_thread`, `review_thread_retry` | proxy | review-thread reply, PR review comment or comment delete refused outside the [review-thread gate](github-write-surface.md#review-thread-replies-on-the-hives-own-prs) (#19096), or that agent's other write to the same PR inside the post-refusal quarantine (#27102); `review_thread_retry` is a `503` with `Retry-After` when the gate's own GitHub lookup hit a rate limit or an outage: retry then |
| `issue_listing` | proxy | open-issue enumeration from a lane under [`read_surface.block_issue_listing`](policy-enforcement.md#blocking-issue-listing-for-a-lane) (#26696) |
| `pr_listing` | proxy | open-pull-request enumeration from a lane under [`read_surface.block_pr_listing`](policy-enforcement.md#blocking-pull-request-listing-for-a-lane), except the exact `hive-baseline-check.sh` lookup (#27104) |
| `unlisted_repo_read` | proxy | a read of a repository in neither `project.repos` nor `project.reference_repos` from a lane under [`read_surface.block_unlisted_repos`](policy-enforcement.md#blocking-reads-of-unlisted-repositories-for-a-lane) (#27484) |
| `linear_policy` | proxy | Linear GraphQL policy |
| `graphql_mutation`, `graphql_denied` | proxy | GraphQL refused by mode/capability; `graphql_denied` also when the body has a case-variant or duplicate `query`/`variables`/`operationName` key, non-object `variables`, or the URL carries a query string (#19545) |
| `hard_deny` | proxy | hard-deny rule (direct PR create/merge → use the relay named in the line) |
| `mode_denied` | proxy | REST rule refused by mode/capability |
| `repo_not_in_config` | proxy | repo filter |
| `issue_shape` | proxy | issue/comment shape gate (#7014) |
| `canary_egress` | proxy | canary token on egress (ADR 0008) |
| `push_signoff` | proxy | in-pod push refused: lane commit without the lane's `Signed-off-by`, or lane sign-off on a commit the lane did not author and commit; also any receive-pack body over 64 MiB or with a pack the proxy cannot parse, and every lane push while the App bot identity is unresolved on an App-authored hive (fail closed) (#19297, #19545) |
| `push_person_pr` | proxy | in-pod lane write refused: a push (any ref update, including an empty-pack fast-forward or a delete), a REST `DELETE git/refs/heads/<branch>`, or a GraphQL `createCommitOnBranch`/`updateRef`/`updateRefs`/`deleteRef`/`mergeBranch` targets the head branch of a PR (open or closed) a person opened (a squash would land the lane's work under that person), unless the PR has `merge-method/merge`. Keyed on the pushing lane, not on commit author or committer. Also when the PR, ownership or node lookup errors or times out (fail closed) (#19545); and a lane write that would mint or write the reserved merge-train namespace `hive-train-pr/…` — REST `POST /git/refs`, GraphQL `createRef`, GraphQL `createPullRequest`'s head, the branch-creation endpoints of Gitea, Forgejo and GitLab, GitLab's commits endpoint, or a push to such a branch, in every `refs/heads/` spelling — is refused the same way, because only the merge engine writes a train's branch (#28351) |
| `merge_method_label` | proxy | in-pod lane write refused: it adds, removes, replaces or clears a `merge-method/*` label (REST issue labels and edits, GraphQL label mutations), so a lane cannot grant itself the `push_person_pr` exemption; also when the item's current labels cannot be read (fail closed) (#19545) |

`HIVE_GH_DENY_VERBOSE=1` makes the wrapper append a second line pointing at the
docs; it is never set in agent images.

## Tests

- `bin/test_hive_gh.sh` — contract suite (stub `gh` applies the real `jq`
  filters): projection added, every gate field retained per verb, reshaping
  keeps gate values, the statusCheckRollup fold (newest attempt per check
  name, a PENDING legacy status is not a conclusion), every escape hatch
  passes through untouched, unknown verbs and writes untouched, `--fields`
  output.
- `bin/test_gh_wrapper_gates.sh`, `bin/gh-wrapper.test.sh` — the existing gate
  suites, which pin the directive phrases the one-line denials keep.
- `pkg/proxy/denial_message_test.go` — one-line body, trailing `reason=`,
  header, directive retained for pause and hard-deny.
