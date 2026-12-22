# Upstream watch

A repo that began as a fork drifts from its upstream until git-level sync stops
being viable. The `upstream_watch` block declares, per repo, which upstream to
follow and how much of it to surface. It is **off by default**.

When it is on, the hive polls each configured upstream and opens a labelled
issue in the fork for every merged PR or release that still applies, so the
existing fixer agents pick the port up like any other issue. For an upstream
that pushes most of its work straight to a branch, the opt-in `commits` source
instead keeps **one rolling sync issue per watched branch** listing every new
direct commit, which a fixer answers with a single `upstream-sync` merge PR.
It opens issues only, never PRs. The opt-in `candidates` setting adds the
other direction: it labels the fork's merged fix PRs the upstream still lacks
`upstream-candidate`, without writing anything to the upstream (see
[Upstream candidates](#upstream-candidates)). Tracking issues:
[#9963](https://github.com/hivecommons/hive/issues/9963),
[#9967](https://github.com/hivecommons/hive/issues/9967),
[#23141](https://github.com/hivecommons/hive/issues/23141),
[#23142](https://github.com/hivecommons/hive/issues/23142).

## Configuration

```yaml
upstream_watch:
  enabled: true
  interval: 6h                      # default 6h
  repos:
    myorg/forked-thing:             # must be in project.repos (bare or org-qualified)
      upstream: origin-owner/thing  # optional
      sources: [releases, prs]      # default: both; add commits for direct pushes
      branch: main                  # commits source only; default = upstream default branch
      pr_labels: [bug, security]    # empty = all merged PRs
      exclude_paths: ["macos/**", ".github/workflows/macos-*"]  # optional
      max_issues_per_run: 5         # omit = no cap
      label: upstream/port          # default upstream/port
      start_from: 2026-06-01        # optional; first pass only
      candidates: true              # optional; label fork fixes upstream still needs
      candidates_since: 2026-01-01  # optional; where the candidates backfill starts
```

| Key | Default | Notes |
|---|---|---|
| `enabled` | `false` | Master switch. |
| `interval` | `6h` | Poll cadence; must not be negative. |
| `repos.<repo>.upstream` | fork parent | `owner/repo`. If omitted it is resolved from the GitHub fork parent (`parent.full_name`) at runtime; an explicit value always wins. |
| `repos.<repo>.sources` | `[releases, prs]` | Known values: `releases`, `prs`, `commits`. Use `commits` when the upstream pushes most work straight to a branch instead of merging it through PRs; it is opt-in because it can surface every direct push. |
| `repos.<repo>.branch` | upstream default branch | Branch the `commits` source watches. Ignored unless `commits` is enabled. |
| `repos.<repo>.pr_labels` | all merged PRs | Only PRs carrying one of these labels. |
| `repos.<repo>.exclude_paths` | none | Path globs for upstream files the fork keeps but does not support, such as a platform it dropped. Same syntax as `auto_merge.human_merge_paths`: `*` stays within one path segment, `dir/**` matches everything under a `dir` directory at any depth (so `macos/**` also matches `tools/macos/x`), and `**/*.ext` matches a suffix anywhere. A touched file that matches does not count toward [applicability](#the-loop): a PR whose every file matches is skipped with the reason `every upstream file matches exclude_paths`, and a filed issue lists only the files that do not match. Releases and the rolling commits issue are not filtered. |
| `repos.<repo>.max_issues_per_run` | no cap | Must be positive when set. |
| `repos.<repo>.label` | `upstream/port` | Label on filed issues. |
| `repos.<repo>.start_from` | the fork point | `YYYY-MM-DD`. Where the repo's **first pass** starts (00:00 UTC on that date), instead of the fork's last commit in common with its upstream; it may be earlier or later than the fork point. Ignored once the repo has upstream-watch history (any saved ref or a non-zero watermark). |
| `repos.<repo>.candidates` | `false` | Label the fork's merged hive fix PRs whose code-only diff still applies cleanly to the upstream default branch `upstream-candidate`. See [Upstream candidates](#upstream-candidates). Runs only while `enabled` is on. |
| `repos.<repo>.candidates_since` | `start_from`, else the fork point | `YYYY-MM-DD`. Merge date the candidates scan starts from. Changing it restarts the scan from the new date; PRs already checked are not checked again. |

Loading fails if a `repos` key is not in `project.repos`, `upstream` is not
`owner/repo`, a source is unknown, `branch` is not a valid git branch name,
`max_issues_per_run` is negative, an `exclude_paths` entry is blank or not a
valid glob, or `start_from` or `candidates_since` is not a valid `YYYY-MM-DD`
date.

## Reporter-trust acceptance

With the watch enabled for a repo, a cited **merged PR in that repo's resolved
upstream** counts as accepted for the reporter-trust hold. Hive verifies the
merge through GitHub; a port marker or an upstream URL alone is not proof. This
uses the explicit `upstream`, or the fork parent when omitted, and does not add
the upstream author to global reporter trust. Upstream issues, unmerged PRs,
and references to unrelated repos do not receive this acceptance.

For cross-repo citations, `author_association` and acceptance labels belong to
the other repo and do not confer local trust. Explicit `trusted_logins` still
apply. Existing reporter-trust holds remain human-only to release; this rule
does not remove previously applied `hold` labels or bypass other merge gates.

## The loop

The governor's eval tick runs the watch at most once per `interval`. For each
repo under `upstream_watch.repos`, in key order, one pass:

1. On a **first pass** — the repo has no saved refs and a zero watermark —
   picks the start point: `start_from` when set, else the fork point, the
   commit date of the fork's last commit in common with its upstream (the
   merge base GitHub's compare API reports between the upstream's default
   branch and the fork's). Only upstream items after the start point are
   considered, and the watermark is set to it once the listing succeeds. If
   the comparison fails, the pass logs a warning naming the error, files
   nothing, keeps the watermark at zero and is retried next pass; it never
   falls back to scanning the upstream from the beginning. A repo that
   already has history keeps it and continues from its watermark.
2. Lists upstream PRs merged (`merged_at`) and non-draft releases published
   (`published_at`) strictly after the repo's watermark, filtered by
   `sources` and `pr_labels`, oldest first. PRs whose head repository is the
   watching fork itself are skipped, since the fork already has the change.
   For each release the watch also reads the commits since the previous
   release (up to 250) and leaves out every commit that reached the upstream
   through a merged pull request opened from the watching fork. When every
   commit is fork-origin the release is recorded as `skipped` and no issue is
   filed. If the commit list cannot be read the release is filed without one,
   as before.
3. Classifies each item as `security`, `bugfix`, `feature` or `chore` from
   its labels and conventional-commit title prefix, and estimates the port
   difficulty (`easy`, `moderate`, `hard`) from files and lines changed.
4. Checks applicability without a checkout: through the GitHub contents API,
   at least one touched file must exist on the fork's default branch. An item
   with none is recorded as `skipped`. Files matching the repo's
   `exclude_paths` are left out first: a PR whose every file matches is
   recorded as `skipped` with the reason `every upstream file matches
   exclude_paths`, without probing the fork. Releases carry no file list and
   are always applicable.
5. Checks whether the fork already carries the change (see
   [Already in the fork](#already-in-the-fork)). An item it carries is
   recorded as `skipped` with the reason `already in the fork as <sha>
   (<how>)`, and no issue is filed for it.
6. Files an issue for the rest, titled `upstream: <upstream title>`, with the
   upstream link, a summary of the upstream body, the class, the affected
   files, the difficulty estimate and a hidden marker such as
   `<!-- upstream-ref: owner/repo#123 -->` (`owner/repo@<tag>` for a
   release). A release issue also lists the commits still to port under
   **Commits to port** and says how many were left out as fork-origin; the
   breakdown into child issues works from that list. The configured `label`
   (default `upstream/port`) is applied.
   Mentions copied from upstream are neutralised so nobody upstream is pinged.
7. Advances the watermark past every item that was filed, skipped or
   deduplicated.
8. Reconciles every previously filed ref against its fork issue: still open
   leaves it `filed` (surfaced), closed as completed becomes `ported`, closed
   as *not planned* or labelled `upstream/dismissed` becomes `dismissed`. A
   ref filed earlier in the very same pass is left alone — it was just
   opened, so it is certainly still open. The watermark is not touched by
   this step; it already moved past a ref when the ref was first filed.

The listing is bounded: at most 10 pages of 100 closed PRs (newest updated
first), 5 pages of 100 releases (newest first), and 10 pages of 100 commits on
the watched branch (newest first); each stops early once a whole page is at or
before the watermark. **A truncated listing is never handled**, on any pass:
if a cap is reached before that early stop, the pass files nothing, leaves the
watermark unchanged, logs a warning naming the repo, the window that was
exceeded (more than 1000 PRs updated, more than 500 releases, or more than
1000 commits on the branch, since the watermark) and the advice to set a later
`start_from`, and moves on to the next repo. Handling it would move the
watermark past older items the listing never returned. On a first pass, setting
a later `start_from` is enough: the next pass starts there. A repo with history
ignores `start_from`, so remove its entry from the state file first; issues
already filed are found again by their marker and not refiled.

`max_issues_per_run` is opt-in pacing and does not choose where a pass starts.
Unset, a first pass files every eligible item after its start point. Set, it
stops a repo's pass after that many issues; the remaining items stay behind
the watermark and are picked up next pass. The rolling commits issue counts
like any other new issue, but appending to an issue already open does not.
Set it when a fork's backlog after the start point is still large. A GitHub
error stops the repo's pass the same way, after saving what was already
handled. Cancelling the hive's context stops the loop between items with the
state saved.

### The commits source

With `sources: [commits]` (add it to `prs`/`releases` rather than replacing
them when the upstream also ships PRs), each pass resolves `branch` (blank =
the upstream's default branch) and lists that branch's commits after its own
watermark, oldest first. It leaves out:

- commits whose merged upstream pull request the `prs` source handles — that
  is, when `prs` is enabled and the PR passes `pr_labels`;
- commits that reached the upstream through a pull request opened from the
  watching fork, which the fork already has;
- commits the fork's default branch already carries, using the same presence
  check described below (shared commit, or a rewrite/cherry-pick with a
  matching patch-id).

`exclude_paths` does not filter this source: a direct commit touching only
excluded files still lands in the rolling issue.

The rest become one rolling issue per branch, titled
`upstream: sync <owner/repo>@<branch>`, carrying the configured label (default
`upstream/port`) and the hidden marker
`<!-- upstream-ref: owner/repo@<branch> -->`. The body lists the range (short
SHAs and dates) and every new commit with its subject and touched files. A
later pass **appends** its new commits to the same open issue instead of
filing a second one: the open issue number and the list of commits already on
it are recorded in the state file. When the fork's default branch contains the
newest listed commit — as a merged `upstream-sync` PR does, because the merge
keeps upstream's ancestry — the watch closes the rolling issue as completed
and records it ported, and the next new commit opens a fresh issue.

## Already in the fork

A fork that keeps up with its upstream, by merging it, cherry-picking from it
or carrying a copy of its history with rewritten hashes, already has most
upstream changes by the time the watch lists them. Before filing, the watch
checks the fork's default branch through the GitHub commits API, without a
checkout:

- The upstream change is one commit: a PR's merge commit (the whole PR for a
  squash merge, its last commit for a rebase merge) or the commit a release's
  tag points to.
- If the fork's branch holds that very commit (shared history), it is present.
- Otherwise the fork's commits from one day before the upstream commit's
  dates to seven days after them (at most 300 commits) are candidates when
  they share its subject or its author date, both of which a history rewrite
  or a cherry-pick keeps. At most five candidates are fetched.
- A candidate carries the change when its patch-id matches: the added and
  removed lines per file, with line numbers and whitespace ignored. A subject
  match whose diff differs does not count, since subjects collide (every
  `chore: bumping version` looks alike).
- When a diff cannot be compared (a binary without a blob SHA, a patch too
  large for GitHub to return, 300 files or more), nothing proves the content
  is the same, so the candidate does not count. The subject and author date
  only select candidates; they never decide.

A change the fork took outside that window, or ported by hand with a
different diff, is not recognised and is filed as before. A GitHub error
during the check stops the repo's pass like any other error: the item is
neither filed nor skipped, and the watermark stays before it so the next pass
retries it.

The same check serves whoever closes the issue. The watch records the
verdict (and the upstream commit it checked) on every ref it files, and on
each pass rechecks up to five open filed refs, oldest verdict first, with the
fork window extended to the present so a port that lands after filing is
found. A recheck error clears that ref's verdict and is reported like any
other error. The kick for an issue with the upstream-port label and a
well-formed marker then carries one line with that verdict: the fork commit
that already carries the change and how it matched, that no commit carries
it (a hand port with a different diff is not detected), or `unknown` when
the watch has no verdict for the issue (for example an issue filed before
the verdict was recorded). The line never closes, edits or suppresses an
issue; a matching commit subject alone is not evidence that the change is in
the fork.

## Dedupe and dismissal

Each upstream item has a ref: `upstream#<pr>`, `release:<tag>`, or
`commits:<branch>` for a rolling sync issue.

- **State index first.** A ref with any recorded outcome is never filed again.
- **Marker search second.** Before filing, the fork is searched for the hidden
  marker. A match is recorded as filed against that issue instead of opening a
  duplicate, which covers a lost or restored state file.
- **Dismissal.** If the matching fork issue was closed as *not planned* or
  carries the `upstream/dismissed` label, the ref is recorded as `dismissed`
  and never resurfaced. A dismissed rolling commits issue dismisses the
  commits it listed; the branch keeps watching and the next new commit opens a
  fresh issue.

## Reconciliation

Filing an issue is not the end of a ref's story: the fork issue it opened can
later be closed. Every pass, after filing new items, the watch looks up each
previously filed ref's fork issue (skipping any ref it just filed in this same
pass) and updates the recorded status from what it finds:

| Fork issue | Recorded status |
|---|---|
| still open | `filed` (surfaced) |
| closed, `state_reason: completed` | `ported` |
| closed, `state_reason: not_planned`, or labelled `upstream/dismissed` | `dismissed` |
| closed for any other reason | left unchanged |

This is the only place `ported` is ever recorded: nothing marks a ref ported
at filing time, since the fork issue has only just been opened. A lookup
failure (for instance a rate limit) stops the reconciliation pass the same way
a filing error stops the filing pass — the rest is retried next run — and
never moves the watermark, which already advanced past the ref when it was
first filed.

## Covered by a port PR

One fork PR often ports several upstream PRs at once, for example a change and
the prerequisite it builds on, but closes only one of their fork issues. The
duplicate-PR guard therefore treats an open fork issue as covered when an open
PR in the same repository names the upstream PR its `upstream-ref` marker
tracks, as `owner/repo#N` or `https://github.com/owner/repo/pull/N` in the PR
title or body:

- the issue moves to `stage/040-covered-by-pr` and is not offered to a
  contributor or dispatched to an agent, unless the PR is a draft or carries a
  `do-not-merge` label: such a PR can never deliver the work, so the claim
  stays visible but does not cover and the issue remains offered;
- the stage comment names the PR and the upstream ref;
- no closing keyword or closing link is added, so merging the PR does not
  close the issue: close it by hand or add `Closes #N` to the PR;
- when the PR closes without merging, the issue returns to
  `stage/010-actionable`.

Only the upstream ref counts. A PR that mentions the fork issue's own number
without a closing keyword is a weak reference, as before. Issues without a
marker, and release markers (`owner/repo@<tag>`), are not matched.

## Upstream candidates

A fork also collects fixes the upstream may still need. With
`candidates: true` on a repo, every watch pass ends with a candidates pass for
that repo: it checks the fork's merged hive-authored fix PRs against the
upstream default branch and labels the ones the upstream still lacks
`upstream-candidate`. It is opt-in per repo and runs only while
`upstream_watch.enabled` is on. Nothing is written to the upstream — no PR,
issue or comment there; a person decides whether and how to offer a candidate.

A merged fork PR is considered when both hold:

- its title has the fix type: a leading 🐛 (or `:bug:`), or a Conventional
  Commits `fix:`, `bugfix:` or `hotfix:` header, with an optional scope and
  `!`, after an optional lane tag and emoji;
- it is hive-authored: opened by this hive's App or another hive login,
  labelled `author/hive` or `author/clanker`, or carrying the hive author
  markers the author-kind rules recognise.

Each such PR is checked once, against the head of the upstream default branch:

1. The **code-only diff** is the PR's files without documentation (`*.md`,
   `docs/`, `README`, `CHANGELOG`, `changelog.d/`, …), tests (`*_test.go`,
   `*.test.*`, `*.spec.*`, `test/`, `tests/`, `testdata/`, `test_*.py`) and
   the fork's own CI and agent tooling (`.github/`, `.claude/`,
   `.gitlab-ci.yml`, …).
2. Each code file's patch is applied to the upstream copy of the file with
   `git apply` semantics and no fuzz: context and removed lines must match
   exactly, whitespace included, though a hunk may sit at other line numbers.
   An added file must be absent upstream; a removed one present and
   identical. A file GitHub shows no patch for (binary, or a diff too large)
   cannot be checked and does not apply.
3. The patch is also applied in reverse, which tells an upstream that already
   carries the change from one that diverged.

| Status | Meaning | Label |
|---|---|---|
| `candidate` | The code-only diff applies cleanly and no upstream PR from the fork carries it. | Added, with a comment. |
| `upstream` | The reverse applies: the upstream already carries the change, through a merged PR from the fork or fixed another way. | No. |
| `sent` | It applies, but an open or merged upstream PR from the fork carries it: the same code-only patch id, or a title or body naming the fork PR as `owner/repo#N` or by URL. | No. |
| `does_not_apply` | Neither direction applies; the reason names the first file and hunk that failed. | No. |
| `no_code` | Only docs, tests or the fork's own CI changed. | No. |

The label comes with a comment on the fork PR (hidden marker
`<!-- hive:upstream-candidate -->`) naming the upstream commit checked and the
files. Upstream references in it sit in code spans, so the fork comment does
not cross-reference the upstream.

**Backfill.** Turning the setting on backfills the fork's history: the first
pass scans from `candidates_since`, else `start_from`, else the fork point,
oldest merge first. A pass checks at most `max_issues_per_run` new PRs (20
when it is unset) and saves a cursor — the merge time up to which every hive fix PR
has been checked — so a long history is worked through over several passes,
and a PR merged before the setting went on is marked *backfill*. Merged PRs
come from GitHub search (`is:pr is:merged merged:A..B`), which trails a merge a
little, so a pass stops 15 minutes short of now. A window with more than 1000
merged PRs is halved until it fits; if it cannot be, the pass logs an error and
a later `candidates_since` gets it moving.

**Removal.** A labelled candidate is checked again once a day, at most the same
cap per pass. Once it is no longer a candidate the label comes off with a
comment (hidden marker `<!-- hive:upstream-candidate-removed -->`) saying why:
it reached the upstream through the named PR from the fork, the upstream fixed
it another way, it was sent upstream, or it stopped applying. Only a label the
pass added is removed; one added by hand is left alone.

A failed label or comment write records nothing, so the next pass checks the
PR again. The writes go to the fork's own PRs only.

## Dashboard and API

The Features tab of the dashboard carries an **Upstream Watch** panel: one
table per watched fork with the upstream it follows, the watermark and the
time of the last run, the surfaced / ported / dismissed / skipped counts, and
the recent upstream refs with their fork issue and state. Each recent pull
request offers *port this* — a link to the upstream patch.

The panel is also the editor for the block, so `hive.yaml` is optional:

- **Watch enabled** switches `upstream_watch.enabled`; **Poll interval** sets
  `interval` (blank = 6h).
- Each watched fork's sources are checkboxes: **Releases**, **Merged PRs** and
  **Direct commits**, with a **Branch** field for the commits source (blank =
  the upstream's default branch).
- **Add fork** lists only repos already in `project.repos` that are not yet
  watched, and adds the bare repo name — the same spelling the Repos tab
  stores.
- Each watched fork has its own row: `upstream` (blank = the GitHub fork
  parent), the sources (releases, merged PRs), the PR label filter, the
  exclude paths (comma-separated globs), the per-run cap and the issue label,
  the **Upstream candidates** checkbox and **Candidates since** date, with
  **Save** and **Remove**.
- A fork with candidates on (or with candidates history) lists its **upstream
  candidates**: whether the scan is still backfilling, how far it has got,
  the count per status, the open candidates newest merge first — fork PR, the
  issue it closes, merge time, the reason and the upstream branch and commit
  checked — and, folded, the latest checks of every other outcome with their
  reason.

Edits are persisted to the config and take effect on the next poll — no
restart. Removing a repo in the Repos tab also drops its `upstream_watch`
entry (and an org change clears them all), so the saved config always passes
the loader's validation.

It reads `GET /api/upstream-watch` (owner only), which is the same view as
JSON:

```json
{
  "enabled": true,
  "configured": true,
  "state_path": "/data/upstream-watch.json",
  "repos": [
    {
      "repo": "myorg/forked-thing",
      "upstream": "origin-owner/thing",
      "watermark": "2026-01-02T03:04:05Z",
      "last_run_at": "2026-01-02T04:00:00Z",
      "surfaced": 3, "ported": 1, "dismissed": 1, "skipped": 1,
      "recent": [
        {
          "ref": "upstream#12",
          "upstream_ref": "origin-owner/thing#12",
          "upstream_url": "https://github.com/origin-owner/thing/pull/12",
          "diff_url": "https://github.com/origin-owner/thing/pull/12.diff",
          "status": "filed", "state": "surfaced",
          "issue_number": 77,
          "issue_url": "https://github.com/myorg/forked-thing/issues/77",
          "recorded_at": "2026-01-02T00:00:00Z"
        }
      ],
      "candidates": {
        "enabled": true,
        "label": "upstream-candidate",
        "since": "2025-11-01T00:00:00Z",
        "cursor": "2025-12-30T10:00:00Z",
        "enabled_at": "2026-01-02T04:00:00Z",
        "last_run_at": "2026-01-02T04:00:00Z",
        "backfilling": true,
        "counts": {"candidate": 1, "upstream": 2, "does_not_apply": 1},
        "open": [
          {
            "pr": 41,
            "pr_url": "https://github.com/myorg/forked-thing/pull/41",
            "title": "🐛 fix: nil deref on empty config",
            "issue": 40,
            "issue_url": "https://github.com/myorg/forked-thing/issues/40",
            "merged_at": "2025-12-30T10:00:00Z", "backfill": true,
            "status": "candidate", "reason": "applies cleanly upstream", "labeled": true,
            "upstream_branch": "main", "upstream_sha": "4f2c9e1d0b7a",
            "files": ["pkg/config/load.go"],
            "checked_at": "2026-01-02T04:00:00Z"
          }
        ]
      }
    }
  ]
}
```

The response also carries `interval`, `project_repos` (the repos the editor
may add) and, per repo, `config` — the entry as configured, which the editor
prefills. `candidates` is absent for a repo with the setting off and no
candidates history; its `recent` (same item shape as `open`) lists the latest
checks of every outcome, newest first, and `upstream_pr` / `upstream_pr_url`
name the upstream PR from the fork that carries a `sent` or `upstream` change.

The GET endpoint is strictly read-only: it reads the config and the state file
and never polls GitHub, so refreshing the panel costs no API quota. `state` is the
recorded outcome as the watch knows it — `surfaced` while the fork issue is
open, `ported` once the issue is completed, `dismissed` when it was closed as
*not planned* or labelled `upstream/dismissed`, `skipped` when no touched file
exists in the fork, every touched file matches `exclude_paths`, or the fork
already carries the change. A repo that is configured but has never run appears with
empty times and zero counts; an unreadable state file is reported as
`state_error` rather than silently looking idle.

Edits go to `PUT /api/config/upstream-watch` (owner only). Every key is
optional and an absent key is left unchanged; a repo mapped to `null` is
removed, and a repo key may be bare or qualified with `project.org` (it is
stored bare):

```json
{
  "enabled": true,
  "interval": "6h",
  "repos": {
    "forked-thing": {"upstream": "origin-owner/thing", "sources": ["prs", "commits"], "branch": "main", "pr_labels": ["bug"], "exclude_paths": ["macos/**"], "max_issues_per_run": 5, "label": "upstream/port", "start_from": "2026-06-01", "candidates": true, "candidates_since": "2026-01-01"},
    "old-fork": null
  }
}
```

`start_from` has no field in the panel; it is kept from `hive.yaml` and can be
set through this endpoint. The edit is validated with the same rules as `hive.yaml` before anything
changes; a rejected edit returns `400` with the reason and leaves the config
untouched.

## Port this

A fork issue the watch filed carries the hidden `upstream-ref` marker, so the
kick that offers it to a fixer can hand over the upstream patch with it. When
an issue carrying the configured label (default `upstream/port`) appears in a
kick list, the list entry gains a patch line and a sync hint:

```
  12m myorg/forked-thing#77 [upstream/port] upstream: fix the thing
    ↳ upstream patch: https://github.com/origin-owner/thing/pull/12.diff — read it first, …
    ↳ if you merge the upstream branch into this fork instead, title the PR `chore: sync upstream <range>` and label it `upstream-sync` …
```

The URL is rebuilt from the validated `owner/repo#number` marker, never echoed
from the issue body, so an issue cannot inject a link of its own. A release or
rolling-branch marker has no diff and gets no patch line; every labelled issue
gets the sync hint.

A PR that merges the upstream into the fork must keep upstream's ancestry, so
both merge paths (the automerge sweep and the serialized lane) land it as a
merge commit instead of a squash. A PR counts as an upstream sync when it
carries the `upstream-sync` label, its head branch starts with
`upstream-sync/`, or its title contains `sync upstream`.

## State file

The watermark, last-run time and per-ref outcomes (`filed`, `skipped`,
`ported`, `dismissed`, with the fork issue number) are kept in
`/data/upstream-watch.json` on the PVC, written atomically, so a restart never
re-scans an upstream from zero. A `branches` map adds the commits source's own
per-branch watermark, the open rolling issue number, the commit SHAs already
listed on it and the newest listed SHA. A repo with candidates on adds a
`candidates` object: the scan start, the cursor, when the setting was first
seen on, the last run, and one record per checked fork PR (status, reason,
the upstream commit and files checked, and whether the pass labelled it). A
corrupt file stops the watch rather than refiling everything.

Sources: `src/pkg/config/upstream_watch.go`, `src/pkg/upstreamwatch/`,
`src/cmd/hive/upstream_watch.go`, `src/pkg/dashboard/api_upstream_watch.go`,
`src/pkg/scheduler/kickmessage.go`, `src/pkg/github/upstream_port_claims.go`,
`src/pkg/adminmcp/tools_repo_watch_ops.go`.
