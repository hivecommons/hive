# ACMM waivers (`.acmm.yml`)

The ACMM evaluation detects capability by looking for files. Each criterion
carries a list of paths and passes if any of them exists in the repository
(`checkCriterion`, `src/pkg/dashboard/api_acmm_eval.go`). That is cheap,
language-agnostic and needs no cooperation from the repo — which is why it
works — but it cannot tell the difference between two very different repos:

- one that **never built** the capability, and
- one that **moved the capability somewhere the file check cannot see**.

Both read as a missing file. The second repo is penalised for an architectural
choice, and the cheapest way for its maintainer to restore the score is to put
the file back — which is the wrong outcome whenever the file was removed for a
reason.

A waiver is how a repository states the second case: *this capability exists,
here is where it lives, here is why it is not in this repo*. It is a
declaration about architecture, not an exemption from the model.

## The worked example

`Danathar/sensi` deleted `.github/workflows/ai-fix.yml`. The job it removed
ran an agent in-repository against a labelled issue or an `@claude` comment,
holding `contents: write`, `issues: write`, `pull-requests: write`,
`id-token: write` and an API key. Its label gate turned out not to be an
authorisation check at all — the `ai-fix-requested` label was applied
automatically by the issue-filing bot, so the gate admitted whatever that bot
filed rather than expressing a human triage decision. The same work was
already being done by hive, at ACMM L4, across one trust boundary instead of
two. Removing the workflow was straightforwardly the right call.

Two L4 criteria name that one filename:

| Criterion | Patterns |
|---|---|
| `acmm:ai-fix-workflow` | `ai-fix.yml`, `ai-fix-requested.yml`, `claude.yml` |
| `acmm:copilot-review-apply` | `copilot-review-apply.yml`, `apply-copilot.yml`, `ai-fix.yml`, `auto-review.yml` |

So one security fix cost the repo two criteria and took L4 from 9/9 to 7/9 —
still passing (0.78 against the 0.70 threshold) but no longer full green. The
capability had not gone anywhere; it had moved to hive.

Without waivers the available responses are all bad: re-add the file that was
removed for cause, broaden the criterion for every repo in the fleet, or leave
a permanent red that trains the operator to ignore reds. The general shape
recurs wherever a capability can live outside a repository — a shared
org-level reusable workflow, a platform team's CI, a service mesh doing what a
per-repo config used to do.

## Declaring a waiver

Commit `.acmm.yml` (or `.acmm.yaml`) to the repository root:

```yaml
waivers:
  - id: acmm:ai-fix-workflow
    satisfied_by: hive
    reason: >
      The in-repo AI-fix path was removed in PR #118 — it duplicated what
      hive already does at ACMM L4, across a second trust boundary. Hive is
      the sole autonomous path. See docs/SECURITY-AI.md.
  - id: acmm:copilot-review-apply
    satisfied_by: hive
    reason: Same removal; hive applies review feedback. See docs/SECURITY-AI.md.
```

All three fields are required. `id` must name a criterion that exists in
`universalCriteria`; `satisfied_by` must name what provides the capability
instead; `reason` must say why. A declaration missing any of them is dropped
and the criterion stays red — see [What a waiver cannot do](#what-a-waiver-cannot-do).

## What a waiver cannot do

The mechanism is deliberately unable to function as a way around ACMM
compliance. Five properties, each with a test in
`src/pkg/dashboard/acmm_waivers_test.go`:

1. **A waiver can never advance a level.** Level pass/fail is computed on
   *detected* criteria alone (`ACMMLevelScore.DetectedScore`, used for
   `Passed`); the displayed ratio includes waivers. A repo that waives an
   entire level shows a full ratio and still does not pass it, and its
   codebase level does not move. Waivers close the gap between *passing* and
   *full green* — nothing more.
2. **A waiver never overrides a detection.** It is consulted only when the
   file check has already failed, so a repo that later adds the real file
   stops depending on the declaration silently, and the stale entry becomes a
   no-op rather than a lie.
3. **A waiver must name a real criterion.** IDs are validated against
   `universalCriteria`, so a typo cannot sit in the file looking effective and
   a renamed criterion re-opens as a visible gap.
4. **A waiver must justify itself.** Missing `satisfied_by` or `reason` voids
   it. Without them the declaration says only "do not check this", which is
   the thing this must not become.
5. **A waiver is permanently visible.** It is marked on the criterion row, and
   with a red asterisk on the level line — the altitude operators actually
   read. It is also in git history, under review, attributable.

## Criteria that are listed but not scored

Some criteria can only be met by one tool's files. `acmm:layered-safety`,
`acmm:mechanical-enforcement`, `acmm:structural-gates` and
`acmm:session-summary` match only `.claude/*` paths, so a project that does
not use Claude Code could never pass them, while an empty
`.claude/settings.json` passed three. A waiver could not help, because a
waiver never advances a level.

These four carry `Unscored` in `universalCriteria` (#20125), as the upstream
console scanner has done since kubestellar/console#8700. They stay on the
panel with a `practice, not scored` label and still offer **Open Issue**, but
`scoreResults` leaves them out of every level's `total`, `matched` and
`detected` and out of `criteria_total`. L3 is therefore scored on its other
four criteria and passes at 3 of 4. Their IDs are unchanged, so an existing
waiver for one of them still parses; it just has nothing left to restore.

## Which criteria the hive reads

Every criterion also carries a `hive_use` marker (#21514), so an operator
choosing which gap issues to file can tell the files that change how the
hive works from the ones that only add a document:

- `used`: hive code or its agent prompts read one of the criterion's files,
  for example `AGENTS.md` (prepended to agent prompts by `crux/agentsmd`),
  `docs/knowledge/` (seeded as a knowledge source at boot) or the issue and
  pull request templates (read by the workflow-model intake).
- `other_tool`: a tool other than the hive reads them: CI, an editor,
  Claude Code, Copilot, Cursor or a policy engine.
- `informational`: documentation or reports for people; nothing in the hive
  reads them.

Cross-session knowledge is the one per-repository marker (#22276). The hive
reads `docs/knowledge/` (or `src/docs/knowledge/`) only in a repository it
indexes as a knowledge git source: the primary repository, seeded at boot
while `knowledge.git_sources` is empty, or a repository a configured
`knowledge.git_sources` entry points at. Every other repository shows the
criterion as `informational`, and its gap issue says the folder is not read
until an operator adds the repository to `knowledge.git_sources`. The
fleet-wide row is `used` when any evaluated repository is indexed.

`hive_use_note` names the reader. The table is `acmmHiveUseByID` in
`src/pkg/dashboard/acmm_hive_use.go`. The dashboard shows the marker on each
criterion row, in the all-criteria dialog and in the per-level "Open Issues"
list, and each filed gap issue carries a matching line. The marker is
information only: it changes no score, no level and no default. In the "Open
Issues" list every criterion starts ticked; untick any, or use "Only used by
the hive" or "Exclude informational", to file a subset.

## What the hive recommends filing

Each failing criterion also carries an advisory verdict (#21515):
`recommend` is `recommend` or `skip`, `recommend_kind` names the check that
decided it and `recommend_reason` is one line for the operator. The checks
run in this order and the first that fires wins:

- `already_there`: a file matching the criterion's patterns exists, either
  at the root (a false gap the recursive tree shows) or per project in
  subfolders of a monorepo, where a root copy would override them (test
  data, fixtures and examples folders do not count);
- `equivalent_exists`: the hive hands this repo's PRs to GitHub's native
  merge queue (`auto_merge.native_merge_queue`), or a ruleset on the default
  branch requires the merge queue, or status checks on an up-to-date branch
  (the strict policy), before a merge, so a merge-queue file would interfere
  or adds nothing. Required checks without the strict policy do not count,
  because they may have passed against an older base;
- `would_conflict`: the file would compete with something in place, such as
  Tide in a Prow repo (`OWNERS` at the root) or a second handler for the
  hive-owned `ai-fix-requested` label;
- `hive_provides`: the capability is a hive feature that is on: the merge
  train, review-fix loop, stage labels, the scanner agent, orchestration of
  several agents, or the hive's own agent loop (paused, on-demand and
  replica agents do not count);
- `duplicate`: an earlier failing criterion that is itself recommended is
  met by the same file, so
  filing both creates two issues for one change;
- `other_tool_unused`: an `other_tool` criterion for Claude Code, Copilot or
  Cursor in a repo that shows no sign of using that tool;
- otherwise `no_blocker`, and the picker lists criteria the hive uses first.

The checks read only what the evaluation already fetched (directory
listings, the recursive tree when the nested test-suite check fetched it)
and the live config, so they add no GitHub calls, with one exception: when
the merge-queue criterion fails and `auto_merge.native_merge_queue` does not
cover the repo, the evaluation reads the default branch's rules once
(`GET /repos/{owner}/{repo}/rules/branches/{branch}`, which needs only
metadata read) and caches the answer with the evaluation. If that read
fails, the verdict is the one the repo would get without it. The per-project check
therefore runs only when that tree was fetched: when it was not (for example,
a root `tests/` directory already satisfies the test-suite check) or it came
back truncated, per-project copies are not seen and the criterion may still be
recommended. They do not check whether
the repo has the Actions secret a workflow needs: listing secret names takes
another API call and the `secrets:read` permission the evaluation lacks.
Classic branch protection is not read either: its endpoint needs
`administration:read`, so a merge queue or required checks set only there
are not detected and the criterion may still be recommended.

The verdict is advice. It changes no score, no level and no default: every
box in "Open Issues" still starts ticked, and only the "Apply
recommendations" button ticks what the hive recommends and unticks the
skips. The admin MCP does not expose the ACMM evaluation, so there is
nothing to mirror there.

## How it reads on the dashboard

A waived criterion counts as passed, so tiles, bars and counts read green.
The row carries a `⌾ waived` chip and, when expanded, the `satisfied_by` and
`reason` verbatim above the pattern list — so a reader who opens a green row
whose patterns match nothing finds the explanation in the same place they
found the contradiction.

The level line carries a red asterisk whenever any criterion at that level is
waived, with a tooltip naming them. Red on purpose: it should interrupt
someone skimming for green. When a level's displayed ratio is full but the
level still does not pass, the tooltip gives the detected count and says that
waivers cannot advance a level.

In the multi-repo aggregate a criterion is marked waived only when *no* repo
detected the real thing — one repo holding the file makes the fleet-wide claim
true on its own.

## Hive-verified credit is not a waiver

Some criteria Hive can verify itself, from evidence a repository cannot
author. That credit lands in the result's `satisfied_by` field (not
`waiver_satisfied_by`), the row reads "satisfied by …", and unlike a waiver it
**does** count toward the level:

- `acmm:github-actions-ai` — a managed repo with Hive agent activity in the
  last 30 days ("satisfied by Hive agent loop").
- `acmm:merge-queue` — tested as a capability on the default branch, not a
  file name: GitHub's merge queue is on ("satisfied by GitHub merge queue"),
  or the repo's `merge_strategy` is `hive-serialized` and the branch has a
  known, non-empty set of required checks ("satisfied by Hive serialized
  merge lane"). A repo that passes only because one of the marker files
  exists keeps passing and keeps scoring, but the row is labelled
  "file only, not verified". On a failing row the dashboard offers an owner
  the action to use the serialized merge lane (it sets the repo's
  `merge_strategy` to `hive-serialized`). For a repository owned by a personal account,
  where GitHub's merge queue is unavailable, the gap ticket explains the
  serialized merge lane and required checks instead of asking for a file, and
  carries only the `acmm` label (no `ai-fix-requested`: the fix is an owner
  setting). Organization repositories get the same ticket as before. The
  check costs three read-only calls per repo per evaluation (the repository,
  classic branch protection and the branch's rules).

## Cost

Effectively zero for repos that do not use it. `prefetchDirectories` already
lists the repository root, so a repo with no `.acmm.yml` is settled from that
cache with no additional GitHub call. Only a repo that actually declares
waivers pays for the content fetch. This matters because a full refresh is
already up to ~29 `GetContents` calls per repo inside a 20s per-repo timeout.

## Implementation

- `src/pkg/dashboard/acmm_waivers.go` — parsing, validation, fetch.
- `src/pkg/dashboard/api_acmm_eval.go` — `CriterionResult.Waived` and the
  waiver-blind `ACMMLevelScore.Passed`; `CriterionResult.Unscored`, which
  `scoreResults` leaves out of the totals.
- `src/pkg/dashboard/static/index.html` — `acmmWaiverDetail`,
  `acmmLevelWaiverMark`.
