# Branch protection runbook (GHSA-cjrc-j8qw-hv72)

Last reviewed: 2026-12-18

This page is the operator runbook for protecting the `v6` (default) and `v7`
branches against direct pushes, and for the CI guard that keeps that
protection in place. It exists because of
[GHSA-cjrc-j8qw-hv72](https://github.com/hivecommons/hive/security/advisories/GHSA-cjrc-j8qw-hv72):
contributor task keys can push directly to the unprotected release branch.

## The problem, in one paragraph

The hub mints per-task GitHub App installation tokens at the relay's trust
tier. From the contributor tier up, `permissionsForTier`
([`src/pkg/github/app.go`](../pkg/github/app.go)) grants `Contents: write`.
An installation token is scoped to one repository, never to one branch, so
for as long as it lives (about an hour) it can push to any unprotected
branch of that repository. The relay writes it into the 0600 token cache
the agent's `gh` and `git` use (`injectGhToken` / `dropTaskCredential` in
[`bin/contributor-relay.js`](../../bin/contributor-relay.js)), and the agent
reads untrusted issue and PR text. On 2026-12-18 `v6` and `v7` had no branch
protection and no rulesets, so a prompt-injected agent push would have
landed on the release branch with no review, no CI gate and no merge queue.
`v4` and `v5` were protected and were never exposed.

Verified state on 2026-12-18:

| Branch | `GET /repos/hivecommons/hive/branches/{b}` | Classic protection |
| --- | --- | --- |
| `v4` | `protected: true` | yes |
| `v5` | `protected: true` | yes |
| `v6` | `protected: false` | none, and no rulesets |
| `v7` | `protected: false` | none, and no rulesets |

## The guard

`.github/workflows/branch-protection-guard.yml` runs
[`src/scripts/check-branch-protection.sh`](../scripts/check-branch-protection.sh)
on PRs into and pushes to the release lines, daily on a schedule, and on
demand. The script reads the live `protected` field of `v6` and `v7` from
`GET /repos/{repo}/branches/{branch}` and fails the run when either branch
answers unprotected or has vanished. That one field is true under classic
branch protection OR under a ruleset (the List branches `protected` filter
is documented as "branches protected by branch protections or rulesets"),
so the guard does not care which mechanism an admin applies, only that one
of them is present.

Behavior details:

- **Fail closed.** A readable `protected: false` fails, a missing branch
  fails, and a persistent API error fails. A 200 whose body is not
  `true`/`false` fails too: that is a GitHub API contract change and must
  not be read as a verdict.
- **Skip, honestly.** A token that cannot read the repository (401/403
  without a rate-limit message) skips with a `::notice::` instead of
  failing. Fork PR runs hold a read-only token that can read the base
  repository, so they do enforce; a fork's own push runs are gated to the
  canonical repository instead (the `v7-sync.yml` fork guard), because a
  fork's `v6` is legitimately unprotected.
- **Red on arrival, on purpose.** The guard landed while `v6` and `v7` were
  unprotected, so its first runs are red. The red is the finding. Do not
  quiet the check; apply one of the rulesets below and the guard goes green.
- **Initial rollout.** PR runs use the release-line base checkout once the
  guard is installed. If the base has neither the workflow nor either
  script, the workflow uses the PR merge commit to test the initial
  implementation. PR runs use GitHub-hosted runners and a read-only token.
  A partially installed guard fails if a required script is missing.
- **Self-test.** The workflow first runs
  [`src/scripts/test-check-branch-protection.sh`](../scripts/test-check-branch-protection.sh)
  against a stubbed `gh`, proving the guard still catches an unprotected
  branch, a missing branch, a rate limit and a malformed body, and that it
  skips rather than fails on an unreadable repository. A checker that has
  quietly stopped detecting anything would otherwise pass for the wrong
  reason (the release-line-guard self-test makes the same argument).

## Applying protection: the ready-to-apply definitions

Two ruleset definitions are checked in, ready to apply as-is:

- [`.github/rulesets/v6-default-branch.json`](../../.github/rulesets/v6-default-branch.json)
  for `v6`
- [`.github/rulesets/v7-maintainer-line.json`](../../.github/rulesets/v7-maintainer-line.json)
  for `v7`

Each requires a pull request before merging (0 approving reviews: routing
through a PR restores the CI gates, the merge queue admission and the DCO
checks; raising the approval count later is a maintainer decision, see the
trade-offs below), blocks non-fast-forward updates, and blocks deletion of
the branch.

An admin applies each with one command:

```bash
unset GITHUB_TOKEN && gh api --method POST repos/hivecommons/hive/rulesets \
  --input .github/rulesets/v6-default-branch.json

unset GITHUB_TOKEN && gh api --method POST repos/hivecommons/hive/rulesets \
  --input .github/rulesets/v7-maintainer-line.json
```

Verify afterwards (the guard's own signal):

```bash
unset GITHUB_TOKEN && gh api repos/hivecommons/hive/branches/v6 --jq .protected   # true
unset GITHUB_TOKEN && gh api repos/hivecommons/hive/branches/v7 --jq .protected   # true
```

Then re-run the Branch Protection Guard workflow (or let the next schedule
run do it) and it goes green. Removing the protection again turns it red
within a day at most, which is the guard's whole job.

### Why the v6 ruleset exempts only the GitHub Actions app

The `bypass_actors` entry in `v6-default-branch.json` is
`actor_id: 15368, actor_type: Integration`: the **GitHub Actions** app
(the same id `GET /apps/github-actions` reports; the `github-actions[bot]`
user is its bot identity). GITHUB_TOKEN in every workflow run is an
installation token of that app, so this one bypass is what lets
`tagged-release.yml` keep pushing its `🔖 release: vX.Y.Z` commit directly
to `v6` (verified: release commits land with the `actions-user` pusher
identity).

The bypass is deliberately NOT granted to the hive's own GitHub App
(`hivecommons-hive`). The advisory names the reason: every contributor task
key is an installation token of that same App, so a ruleset bypass for the
hive App would exempt every contributor key and re-open the exact hole this
fix closes. `v7` gets no bypass at all: nothing writes `v7` directly
(`v7-sync.yml` pushes `sync/v6-to-v7` and opens a PR), so there is nothing
to exempt.

## What the ruleset does and does not break

Three mechanisms write to `v6`. Named one by one:

1. **The release workflow still lands.** `tagged-release.yml` first tries a
   direct `git push origin HEAD:refs/heads/v6` with the job's GITHUB_TOKEN
   (the GitHub Actions app), which the bypass covers. Even without the
   bypass it would not stall: the workflow's documented fallback opens a
   `release-gate/vX.Y.Z` PR and merges it with a SHA-keyed
   `PUT /pulls/{n}/merge`, which is the standing behavior on the protected
   `v5` line (the fallback is how `release-gate` merges appear in `v6`'s
   history whenever the tip has moved past the built commit). The bypass
   keeps the fast path and avoids doubling the release-gate PRs; it is not
   what makes releases possible.

2. **The hive merge queue stops fast-forwarding `v6` until it merges by PR.**
   The buzzsaw queue lands a validated batch with a direct ref update,
   `PATCH /git/refs/heads/v6`
   ([`src/pkg/forge/queue_github.go`](../pkg/forge/queue_github.go),
   `FastForward`), authenticating as the hive App. The GitHub Actions
   bypass does not cover that identity, so under this ruleset the update is
   refused and the queue cannot land on `v6`. The queue's own source
   already documents the constraint: "The queue's identity needs push access
   to the base branch (a ruleset bypass actor or an unprotected base)". The
   two honest ways out are to move the queue's landing step to PR merges
   (the advisory's option 1) or to give the queue a dedicated writer App
   that no contributor key is minted from. Exempting the hive App as it
   stands is NOT one of them: it re-opens the advisory. Until that change
   lands, a queue batch on `v6` fails its fast-forward and the queue
   reports it; the queue has landed exactly once (2026-12-17,
   `68c7a35e7` "Merge #24769 into queue batch"), so the exposure is real
   but rare, and it is the price of closing the advisory's hole.

3. **Tide still merges.** Tide merges pull requests through the merges API;
   it never pushes refs directly. A require-pull-request ruleset restricts
   direct pushes, not PR merges, so no bypass is needed for Tide or for the
   hive's automerge (which also merges PRs, as `hivecommons-hive[bot]` via
   the merges API). One caution for later: if required status checks are
   ever added to this ruleset, the `tide` status context must not become a
   required one, because Tide holds it PENDING forever on PRs it will not
   act on and every merge would then be refused
   (the `#5318`/`#5324` recurrence documented in `tagged-release.yml`'s
   header).

Also unchanged: tags are not branch rules (`tagged-release.yml` keeps
minting `vX.Y.Z` tags), the `release-gate/*` scratch branches are not
covered by the `v6` conditions, and `v6-topup.yml` / `v7-sync.yml` push
their `sync/*` branches and open PRs, which this ruleset permits.

What does change for humans: nobody, maintainers included, can push a
commit straight to `v6` or `v7` any more. Everything lands through a PR
(the release commit excepted, via the Actions bypass). Collaborators who
today push `v6` directly lose that; an admin can still lift the ruleset in
an emergency, and that removal is exactly what the guard will then report.

## The options, and their trade-offs

The advisory weighs these; this section adds the verified operational
detail.

**Option 1 (recommended, applied by the commands above): a ruleset on
`v6`/`v7` that blocks direct pushes, exempting only GitHub Actions.**
One command per branch, checked in here, guarded by CI. Closes the hole for
every token the hub mints today. Costs: the buzzsaw queue's direct
fast-forward to `v6` stops working until the queue lands by PR (point 2
above); maintainers lose direct pushes; the approval count is 0 for now,
so review enforcement stays what it is today (labels, Tide, hive
automerge policy) rather than becoming a hard GitHub gate. Raising
`required_approving_review_count` later also gates the automated
`release-gate` PR path unless the Actions bypass is widened to pull
requests, so treat that as a separate decision.

**Option 2: mint contributor keys from a separate GitHub App that no
ruleset exempts.** A second App installed on the repository, used only for
per-task token minting, would let the ruleset exempt the writer App (and
the queue) while contributor keys stay bound by the require-PR rule. This
is the structurally cleanest end state and composes with option 1 rather
than competing with it. Cost: a new App to own, install and audit; the
mint path (`ScopedTokenForRepos`, `permissionsForTier`) has to learn which
App to mint from; and until it exists it protects nothing on its own.

**Option 3: proxy contributor pushes through the hub**, which only accepts
pushes to the task's own branch. Removes the class of "any branch of the
repo" rather than one branch at a time. Cost: the largest change (a push
proxy in the hub or relay, branch-name policy at mint time, and a migration
for every relay), and it does not protect `v6` against any other
installation token source in the meantime.

Applying option 1 now does not preclude options 2 or 3; it is the only one
that an admin can run today, which is why the definitions are checked in.

## For other hives

This guard and these definitions live in `hivecommons/hive` and assert
`hivecommons/hive`'s branches. A hive running its own copy of this
repository inherits the scripts but not the verdict: change the branch
list in `.github/workflows/branch-protection-guard.yml` and the
`github.repository` fork gate to the hive's own repository, and apply the
rulesets with the hive's own owner/repo path. The token-minting exposure
(`permissionsForTier`) is in the hub code every hive runs, so any hive
that mints contributor-tier keys against a repository with an unprotected
release branch carries the same advisory.
