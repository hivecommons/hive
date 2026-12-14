# Advisory digest

Advisory agents (scanner, ci-maintainer, reviewer, and friends) file their
findings as **advisory beads**. Once per governor eval cycle the hive rolls the
open advisory beads of every agent into a single **advisory digest** and posts it
as a pinned comment on the advisory issue of the primary repo, rewriting the same
comment each cycle so a repo owner has exactly one place to look.

A hive that manages several repos still keeps exactly **one** advisory report,
in `project.primary_repo` (or the first repo in `project.repos` when no primary
is set). By default no other repo in `project.repos` gets an advisory issue or a
digest comment. The report is found by its title and the `hive/advisory` label
before anything is created, so a restart reuses the open report instead of
filing a new one ([#18568](https://github.com/hivecommons/hive/issues/18568)).
An owner who wants a report in every repo can opt in; see
[One report, or one per repo](#one-report-or-one-per-repo).

Everything on this page lives under `governor.advisory` in `hive.yaml`, and every
setting is also editable from **Governor Config → Advisory** in the dashboard
(owner role required).

```yaml
governor:
  advisory:
    max_findings: 10
    show_all: false       # true = ignore max_findings
    staleness_days: 7
    pr_autoclose: true
    update_interval_s: 0  # 0 = default (~60s cycle); 30–3600 to slow the refresh
    digest_min_interval: 1h  # a CHANGED digest is rewritten at most this often; 0 = every changed cycle
    target: github        # github (default) | linear
    linear_issue: ""      # required when target is linear, e.g. ONB-123
    per_repo: false       # true = every monitored repo also gets its own report
```

## One report, or one per repo

`governor.advisory.per_repo` (Settings, **Governor Config → Advisory**,
"Advisory report in every repo"; default **off**) decides whether a multi-repo
hive files one report or one per repo
([#18448](https://github.com/hivecommons/hive/issues/18448)).

- **Off** (default): one Hive Advisory Report in your primary repo covers all
  repos. Nothing is created in any other repo.
- **On**: each monitored repo also gets its own report, with the same digest
  posted to it. Each repo gets exactly one: before creating anything the hive
  looks for an existing report by its title together with the `hive/advisory`
  label or the `<!-- hive:advisory-report -->` marker in its body, open or
  closed, so a restart never files a second one. A repo added in Settings gets
  its report on the next eval cycle.
- **A closed report stays closed.** If someone closes a repo's report, the hive
  stops posting to it and never reopens it or files a replacement, on this run
  or after a restart. (The primary repo's report is different: it is reopened
  when closed, because it is the hive's one place to look.)
- **Repos the hive cannot write to are skipped.** A repo with Issues disabled,
  or where the hive's GitHub App has no write access, is logged once and shown
  as a dashboard warning; the hive checks it again at most hourly rather than
  every cycle, and the other repos are not affected.
- **Turning it off** stops updating the per-repo reports. They are not closed
  or deleted; close them by hand if you no longer want them.

When `per_repo` is absent from `hive.yaml`, the `HIVE_ADVISORY_PER_REPO`
environment variable (`true` / `false`) sets the default. An explicit value in
`hive.yaml`, or a change in Settings, always wins. Every change made in Settings
is recorded in the audit log.

## Keeping findings current

The dashboard shows each finding's original creation time and **last seen**
time. Last seen means last reported, not last verified; older beads without
that timestamp display `unknown`. The digest/API preserves creation time in
`timestamp` and exposes the separate optional `last_seen_at` field.

Each row also displays Hive's existing provenance-stale, cached-replay, and
stale-file/path warnings. "No known freshness warning" is not a claim that Hive
has re-run the finding's evidence.

Explicit GitHub references in a finding's external reference, title, or detail
appear in `linked_work`, with issue OPEN/CLOSED or PR OPEN/MERGED/CLOSED state.
References may be GitHub URLs, `owner/repo#123`, `repo#123`, `gh-123`, or bare
`#123` in the primary repository's context. The server resolves them once per
distinct reference per digest (up to 250 references and 10 seconds for the
pass); the browser makes no GitHub requests. Each successful lookup includes
`checked_at`. Failed or skipped lookups show UNKNOWN while retaining the link.
"No linked remediation" means the finding names no deterministic reference;
it does not claim that no remediation exists. These annotations do not change
the retirement rules below.

A digest is only useful if it distinguishes current findings from findings no
agent has recently re-verified. Only positive evidence retires a finding.

### Staleness marking

An advisory agent re-files a finding for as long as its condition holds. The
re-file does **not** create a second bead: the hive upserts it, refreshing the
bead's `last_seen_at` stamp instead. A finding no agent has re-reported for
`governor.advisory.staleness_days` days is no longer recently verified, but
silence alone does **not** prove the condition is gone: an agent run can be
partial, truncated, non-deterministic, or absent.

Each eval cycle, before the digest is built, the hive marks every open advisory
bead whose `last_seen_at` is older than that window. Marked findings stay in the
open list with a warning caption: "not re-reported within the staleness window —
still open, but not recently verified". They do **not** appear under
**Recently Resolved** unless another path has positive evidence of resolution.

- `governor.advisory.staleness_days` — default `7`, minimum `1`. Agents re-scan
  far more often than weekly, so a week is a generous margin. Shorten it on a
  hive whose advisory agents run constantly; lengthen it on one whose agents run
  rarely, or a finding may be marked stale between two runs of the agent that reports
  it.
- Beads filed **before** this feature existed carry no `last_seen_at` and are
  never marked for staleness. "Not re-reported" cannot be told apart from
  "never stamped", so those beads are left alone and close through the normal
  paths.

The stale marker is recorded on the bead as
`stale_unverified: not re-reported within staleness window`, so every warning is
inspectable with `bd show`. A fresh re-report clears it.

Agents get the upsert behavior for free: `bd create --type advisory` with a title
matching an open advisory bead refreshes that bead instead of adding a second
one. No other bead type upserts — two tasks with similar titles are two tasks.

### PR-linked auto-close

When a pull request is verified merged, the hive compares its title against the
titles of open advisory findings and closes the ones that are close enough. A fix
therefore retires the finding it addresses immediately, instead of waiting out
the staleness window.

- `governor.advisory.pr_autoclose` — default `true`. Set it to `false` to rely on
  explicit agent closes and other positive-resolution paths alone.
- Matching is title similarity only, so it is deliberately best-effort: a finding
  closed in error comes straight back the next time an agent files it, because a
  re-file after a close opens a fresh bead.
- The close is recorded as
  `close_reason: auto-closed: a merged pull request addresses this finding`.
  Because a title match is inference, the digest lists these closes as
  **fix not verified**, not as resolved (see below).

### Only verified closes are resolutions

Advisory agents re-check their own open findings each cycle and `bd close` the
ones they judge fixed or invalid. That judgement is an LLM's, and it is
routinely wrong: the digest of 2026-09-24 reported a still-undocumented
feature as resolved because the `guide` agent closed its finding with no docs
change behind it ([#6262](https://github.com/hivecommons/hive/issues/6262)).
The hive's own inference-based auto-closes can be wrong the same way: a PR
title can share words with a finding it never touched, and a finding can cite
an issue that closes for reasons unrelated to its remedy.

The digest therefore splits recently closed findings by what backs the close:

- **✅ Recently Resolved** — struck through, "resolved <date>". Only closes
  where the hive re-ran the failing check itself and saw it pass: a healed App
  or repo-access finding.
- **☑️ Recently Closed — Fix Not Verified** — not struck through,
  "<agent> — closed <date> (<basis>), fix not verified", where `<agent>` is the
  agent that reported the finding (a bead does not record who closed it) and
  `<basis>` is one of:
  - `a merged PR's title matched` — PR-linked auto-close.
  - `the issues/PRs it cites closed` — every GitHub issue or PR the finding
    references has closed, including stale findings retired that way.
  - `no evidence recorded` — every other close, including `bd close` and
    `bd update --status done|closed`.

  The condition may still hold.

Both sections share the `max_findings` changelog cap described below. The
zero-findings digest says "all previously reported findings are resolved" only
when every listed close, and every close hidden by the cap, is verified. The
digest JSON carries the basis on each entry as `close_basis`
(`hive-verified`, `pr-title-match`, `cited-refs-closed`, `unverified`).

### Evidence provenance

The digest footer stamps one commit — `Analyzed at owner/repo@<sha>` — across
every finding it renders. That stamp describes when the digest was *built*, not
when each finding's evidence was *computed*, and the two drift apart: findings
persist as open beads and are re-rendered verbatim every cycle, so a finding
whose evidence was gathered several commits ago is republished under today's
commit without anything re-checking it.

That drift is not just noise. A finding that was accurate when computed, then
fixed in the target repo, kept appearing under a commit at which it no longer
reproduced — and a re-verifying agent that checked it against the stamped commit
concluded the evidence had been fabricated when it was merely stale (#5130).

So the digest now tracks the commit a finding's evidence came from, and captions
any finding that was **not** computed at the analyzed commit:

> - **[coverage-gap]** contrib/aib has no test coverage ⚠️ _(evidence computed at
>   `c9546a8`, not re-verified at the analyzed commit)_ _quality_

The digest cannot re-run a finding's own evidence — that evidence is arbitrary
(a `grep`, a workflow-file read, a coverage run), and a coverage-specific refresh
would still republish the rest. What it can do is stop asserting a freshness it
never checked, so the caption says exactly that and the footer no longer implies
otherwise.

A finding's provenance commit is read from, in order:

1. `provenance_sha` in the finding's advisory JSONL, or the same key in the
   bead's metadata. This is the **explicit** form, and the one to prefer.
2. The finding's own prose, when it already names its provenance — wordings like
   `revision <sha>`, `commit <sha>`, `computed at <sha>` or `as of <sha>` are
   recognised. A bare hex run with no such keyword is never read as a commit:
   log ids and digests appear in finding text far too often.

A finding that names no provenance at all is left **unmarked**. Silence about
provenance is not a freshness claim in either direction, so the digest neither
captions it nor implies it was verified.

#### Provenance and the staleness clock

Provenance also fixes a hole in [staleness marking](#staleness-marking).
The re-report of a finding is what refreshes its `last_seen_at`, on the reasoning
that an agent only re-files a finding while its condition holds. But agents
re-report from **cached prior findings**, not from re-verification — so a
finding that had already been fixed kept re-stamping itself and survived every
prune window.

A re-report that carries the **same** `provenance_sha` the bead already records
is therefore a restatement of evidence computed once, not fresh confirmation
that the condition still holds. It no longer refreshes `last_seen_at`, so the
staleness clock keeps running and `staleness_days` marks the finding as
unverified on the normal schedule. A re-report computed at a *different* commit
is a genuine re-check: it refreshes the stamp, records its new provenance, and
clears the stale marker.

Two deliberate limits keep this from retiring findings that still hold:

- Only an **explicit** `provenance_sha` gates the refresh, never the prose-
  inferred one. Misreading "regressed in commit `<sha>`" as provenance would age
  out a live finding, so inference is trusted for captions only.
- A finding that records no provenance behaves exactly as it did before — every
  re-report still counts as a confirmation. Nothing starts ageing out merely
  because its producer does not report a commit.

## How much the digest shows

By default the digest renders the **top 10** findings, ranked by severity
(critical → high → medium → low → minor), then by whether the finding's file
still exists at the analyzed commit, and then by recency, across all agents at
once. Ranking globally rather than per agent is deliberate: an owner cares which
findings matter most, not which agent produced them.

- `governor.advisory.max_findings` — default `10`, minimum `1`.
- `governor.advisory.show_all` — default `false`. `true` bypasses the cap
  entirely, whatever `max_findings` says. This is the only supported way to
  render an uncapped digest: `max_findings: 0` reads as "unset" and resolves
  straight back to the default on the next config load.

Nothing is dropped silently. When the cap holds findings back, the digest carries
a note directly under the finding count:

> 💡 Showing top 10 findings (by severity). 24 more exist. Set
> `governor.advisory.show_all: true` to see all.

The hub's My Hives view shows the same thing on the hive's row: a
`10 findings (top 10)` pill, whose tooltip names the full total.

The top-N cap is applied **after** near-duplicate collapsing, so a single
recurring problem re-filed under a dozen wordings cannot consume the whole
budget. A separate, unconditional cap still limits how many findings one agent
may render under one finding type in a single severity section — that one exists
to keep the comment inside GitHub's 65,536-character limit and is not
configurable.

`max_findings` bounds the **Recently Resolved** changelog too. It is a
changelog, not work: a reader opens the digest to learn what still needs doing,
and there is no length at which a long list of healed findings serves that
better than the open ones do. Left outside the cap it crowds them out — the live
digest of 2026-09-03 rendered 10 open findings in 4,937 characters, under a note
saying 286 more existed, and 100 resolved ones in 22,138, so 82% of the comment
was work already done.

Each entry's `resolved` date comes from the bead's persisted first resolution
time. When the finding names a GitHub issue or PR that has closed, the digest
uses that closure or merge timestamp instead of the time a later render noticed
the bead was resolved.

Withheld resolved entries are announced the same way withheld findings are, as
the last line of the section:

> - *…plus 20 more resolved in the last 48h, collapsed so the open findings
>   above stay readable*

`show_all: true` lifts the cap off the changelog as well. A hard ceiling of 100
resolved entries still applies above it — an owner asking to see every finding
is not asking for an unbounded changelog, and past GitHub's character limit the
digest is truncated from the bottom, which is where this section and the
analyzed-commit footer under it live.

For the same reason, a finding whose file no longer exists at the analyzed
commit — the ones captioned *"file path not found at analyzed commit — finding
may be outdated"* — does not take a slot ahead of a live finding of the **same
severity**. Freshness only breaks ties within a severity band: a path that moved
does not prove the problem is gone, so a stale critical still outranks a live
low. Stale findings are set aside rather than dropped, and backfill any slot no
live finding of that severity claims, so the digest never renders short.

This ordering requires a pinned `AnalyzedSnapshot`, which the governor resolves
once per evaluation cycle (so the dashboard and status digests are snapshot-pinned
too, not only the posted comment). Without one (no GitHub client, or the commit could not be
resolved) the ranking falls back to severity-then-recency and no path is
checked. Path lookups are cached per commit and stop as soon as the cap is
filled, so ranking the full finding set costs roughly what verifying only the
rendered ones used to.

## The digest stopped updating

The digest is posted to one pinned issue per repo, titled **🐝 Hive Advisory
Report**. By default it refreshes every governor eval cycle (~60s); an operator
can slow that deliberately (see below), which is a configured cadence, not a
stall.

Three things can stop it, and all three now surface rather than fail
quietly:

- **The pinned issue could not be resolved.** The hive ensures the issue at boot;
  if that call fails (rate limit, 5xx, search-API blip) it is retried on every
  eval cycle until it succeeds. While it is unresolved and there are findings to
  publish, the spoke records a post error — `no advisory issue resolved for
  <repo>` — so the hub flags the hive's digest stale with that cause instead of
  reading it as a hive that simply does not post advisories.
- **The repo has Issues disabled.** Forks have `has_issues=false` by default —
  there is no Issues tab, so the pinned issue can neither be found nor created.
  The hive checks the flag before attempting the create and records a distinct
  post error naming the remedy: enable Issues in the repo's **Settings >
  General > Features**, or point the hive at the upstream repo. This is not an
  App-permission problem; the App banner stays down.
- **Someone closed the pinned issue.** When a bot (or the hive itself) closed it,
  or GitHub does not say who did, the hive reopens the existing issue rather
  than filing a new one. Filing a new one splits the digest: the hive writes to
  the new issue while everyone subscribed to the old one watches a comment that
  never changes again — which looks exactly like a wedged digest. When a
  **person** closed it, that is a decision: the hive leaves it closed and files
  a new advisory issue that opens with "This replaces #N, which X closed…",
  says the hive does not reopen an issue a person closed, and names
  `advisory.target: linear` (with `advisory.linear_issue`) as the way to keep
  the digest off GitHub. To go back to the old issue, reopen it and close the
  new one. If a repo
  already has several `🐝 Hive Advisory Report` issues from before this behavior,
  close the stale duplicates and keep the one the hive is currently updating (the
  one with the newest digest comment).
- **The App cannot write.** A 403 on the digest post raises the App banner with
  its specific cause; the hub pill carries the same string.

To check freshness: the hive's row on the hub shows the last successful post
time and any error; on the spoke, `posted advisory digest` is logged at INFO on
every successful update, and `advisory digest not posted` at WARN when there is
nothing to post to.

## When the write is refused

GitHub answers `403 Resource not accessible by integration` when an
installation token may not act on the resource. For the digest that happens
in three shapes, none of them transient: the existing digest comment was
authored by another identity, the repository was removed from the App
installation, or — the most confusing — the repository was **transferred to
another owner**. GitHub follows the rename redirect on every read, so the hive
still finds the advisory issue and its digest comment under the old
`owner/repo`, but the installation token is bound to the old owner and every
write is refused.

What the hive does:

- A refused (403) or vanished (404) **edit** of the existing digest comment
  falls back to **creating a fresh comment** under the hive App's own identity;
  later cycles find and edit that one. Transient failures (5xx, rate limit)
  do not fall back and are retried next cycle as before.
- If the **create** is refused too, the hive probes the repository's canonical
  name. When it has moved, the recorded error — shown on the hub health row and
  the dashboard App banner — names the move and the remedy: install the hive
  App on the new owner if it is not already, then update the hive's configured
  repo to the new `owner/repo`. Otherwise the existing write-forbidden
  diagnosis (repo not in the installation's selected repositories) applies.
- Post attempts then **pause** for `governor.advisory.post_retry_backoff_s`
  (default `3600`; `HIVE_ADVISORY_POST_RETRY_BACKOFF_S` overrides the default;
  negative disables the pause) instead of re-sending the same refused write
  every eval cycle. The recorded error stays visible for the whole window; a
  successful post — e.g. after the operator repoints the hive — clears it.

## How often the digest updates

`governor.advisory.update_interval_s` — default `0`, meaning the digest is
checked and refreshed every governor eval cycle (~60s), exactly the behavior
before the knob existed. Set it between `30` and `3600` seconds to slow the
refresh — useful to cut GitHub API writes, notification churn on watched
repos, and audit-log noise. Also editable from **Governor Config → Advisory →
When it updates**; dashboard edits apply live from the next cycle, no restart.

Details worth knowing:

- The throttle paces only the GitHub comment write. The digest itself, the
  dashboard view, and the status broadcast still refresh every cycle.
- The window advances only on a **successful** post, so a failed write is
  retried on the very next cycle rather than waiting out the interval — except
  a `403 Resource not accessible by integration`, which pauses attempts for
  `post_retry_backoff_s` (see below).
- A brand-new finding on a quiet hive posts immediately; only subsequent
  refreshes wait for the interval.
- Byte-identical digests are skipped regardless of this setting, with a
  periodic forced full rewrite to heal hand-edited comments; that forced
  rewrite is counted in post attempts, so its spacing stretches proportionally
  at longer intervals.
- The maximum (1 hour) is deliberately capped under the hub's 90-minute
  wedged-digest alarm, so a healthy slow cadence can never be flagged as a
  stalled digest.
- Values outside the band are rejected by the dashboard API and clamped (with
  a one-time warning in the hive log) when hand-edited into `hive.yaml`.

### One comment, rewritten at most hourly

The digest lives in exactly one comment per advisory issue, anchored by an
`<!-- hive:advisory-digest updates=N -->` marker and closed by an
`Updated N times · last <timestamp>` footer; the counter is read back from the
comment itself, so it continues across restarts. `update_interval_s` paces how
often the hive *checks*; `governor.advisory.digest_min_interval` (default `1h`,
**Settings → Advisory → Rewrite floor for a changed digest**) bounds how often
a *changed* body is actually written. Live counts in the Advice block drift on
every eval cycle, which used to rewrite the comment every ~5 minutes; now the
first change after the window is written and later drift waits for the next
window. An unchanged digest never writes. The baseline is the comment's own
`updated_at` on GitHub, so a restarted governor never reposts inside the
window; `0` disables the floor. The governor log line
`advisory digest comment written` marks the cycles that really reached GitHub
(`posted advisory digest` is logged for every healthy cycle, skipped or not).

### Build and instructions footer

Every digest ends with a compact footer identifying what produced it, so a
reader filing a problem about a report can say which Hive release and which
instructions shaped it (#21202):

```
🐝 Hive `5.2.3` (commit `abc1234`) · role `governor` · instructions `scanner-automerge.md, reviewer-queue.md` (sha256 `1a2b3c4d5e6f`) · ACMM L2
```

- **Hive version and commit** come from the same build stamp that `hive
  --version`, the hub heartbeat and the dashboard report — no separate
  environment variable. An unstamped or dev build renders `unknown` or its
  `0.0.0-dev` fallback explicitly rather than dropping the field.
- **role** names the flow that rendered the comment. The advisory digest is
  produced by `governor`, which aggregates findings from every agent.
- **instructions** names the kick templates of the hive's enabled agents, with
  a stable hash over the agent→template pairs, plus the ACMM level in effect.
  Disabled agents do not contribute. Template names are public file names; the
  footer never carries hostnames, cluster names, agent names or user names,
  because the digest is posted on a public issue.

The footer is part of the digest body, which is replaced wholesale on every
write, so regeneration never accumulates duplicate footers.

## Where the digest is posted

`governor.advisory.target` — default `github`. Chooses which tracker hosts the
digest comment. Also editable from **Governor Config → Advisory**.

- `github` (default, and the only behavior before the key existed): the pinned
  comment on the advisory issue of the primary repo, exactly as described at
  the top of this page. Leaving the key out means this; nothing about the
  GitHub path changes when the key is absent.
  When the primary repo is on a non-GitHub forge (`project.forge` or its
  `repo_policies[].forge` is `forgejo`, `gitea` or `gitlab`), there is no
  GitHub issue to post to: the digest is still built and shown on the
  dashboard, but no comment is written and no post error is recorded, so the
  hub does not flag the hive as a stale advisory (#20226). Set
  `target: linear` to publish it elsewhere.
- `linear`: the digest is maintained as **one comment on a designated Linear
  issue**, named by `governor.advisory.linear_issue` (an identifier such as
  `ONB-123`). The comment body is identical to what the GitHub comment would
  contain, and it is rewritten in place every cycle: the hive finds its own
  comment by the fixed footer it stamps on it (`hive-advisory-digest`) and
  updates that comment rather than adding a new one, skipping the write when
  the body is unchanged. Authentication reuses the work source's key
  (`governor.work_source.linear.api_key`, the same bare-token header the
  issue enumerator sends), so a Linear-sourced hive needs no extra credential.
  The `update_interval_s` throttle and the hub's staleness signal apply to
  this route exactly as to GitHub.

This is meant for hives whose work source is Linear
(`governor.work_source.type: linear`) and whose owners live in Linear rather
than GitHub. It is a choice, not an inference: a Linear work source does
**not** move the digest by itself, because a living GitHub issue that is never
closed is a perfectly good digest home and many operators prefer it.

The Linear route fails closed. If `target` is `linear` and `linear_issue` is
empty, or the API key is missing, or the issue cannot be found, the hive logs
an error naming the missing key (`governor.advisory.linear_issue is required
when governor.advisory.target is linear — digest not posted`), records the
cycle as a failed post so the hub's stale-advisory pill trips, and does
**not** fall back to the GitHub issue. The dashboard API rejects a `linear`
target with no issue up front, and rejects any target other than `github` or
`linear`; a hand-edited unknown value in `hive.yaml` is reported the same way
at post time.

## Owner advice

The digest opens with an **Advice** block — the same weekly owner advice the
dashboard card and `GET /api/hive-advice` show. It is computed by
`pkg/hiveadvisor` (`Recommend`, `src/pkg/hiveadvisor/hiveadvisor.go`), a pure
rule table over the status payload.

### What the advice explains

Two families of rules feed the block:

- **Mode-gated rules** read the governor's counters: enable a disabled agent,
  give idle agents a cadence, widen `HIVE_REPOS`, rebalance toward merge-side
  agents, and so on. They run only in the governor mode they are written for.
- **Queue-health rules** read the **Overview chart's per-item band breakdown**
  — every open and held issue/PR across repo cards, classified by the same
  `bands.go` classifier the Overview donuts and the `/api/overview/*.csv`
  exports use ([#9102](https://github.com/hivecommons/hive/issues/9102)).
  They fire in **every** governor mode, because 70 blocked PRs are a problem
  whether the governor calls the hive `IDLE` or `SURGE`
  ([#9103](https://github.com/hivecommons/hive/issues/9103)).

| Rule | Fires when | Says |
| --- | --- | --- |
| `reduce-blocked-prs` | Blocked PRs ≥ `blocked_pr_pct` of open PRs | the dominant cause and the first action: *"41 of 70 fail check `go-security-analysis` — fix the check before touching cadence"*, *"N have merge conflicts — rebase or close the oldest"*, or the top blocked-verdict reason |
| `fix-failing-check` | one check fails on ≥ `check_share_pct` of CI-blocked PRs (at least 2) | the check name and how many PRs it holds |
| `throttle-lane` | one agent lane produced ≥ `lane_share_pct` of Blocked PRs (at least 2) | the lane to slow down |
| `clear-human-gate-prs` | PRs that are your turn (the inbox's N plus M) ≥ `needs_human_pr_pct` of open PRs | how many wait on a person, **why** they wait (grouped by reason, with where they sit) and **how to help** |
| `unblock-human-issues` | Issues that are your turn (the inbox's N plus M, parked issues included) ≥ `needs_human_issue_pct` of open issues | the same why / how to help breakdown for issues |
| `review-stale-prs` | Blocked PRs past `dashboard.issue_bands.stale_days` ≥ `stale_blocked_prs` | stale = no activity past the threshold, not proven dead |
| `confirm-and-close` | any issue in Confirm & close | how much of the backlog confirming them removes |

The two needs-human rules also carry:

- **Why they wait:** the your-turn items grouped by the reason the dashboard
  recorded for each (its ownership reason code), in plain words, largest
  group first, each with where it sits, for example *"24 parked until a
  maintainer decides (20 in utah-packages, 3 in utah, 1 in testsuite)"*. A
  reviewer's requested changes and a code owner's review are their own
  groups, apart from approvals branch protection requires. The five largest
  groups are named; the rest fold into one "N more for other reasons" line.
- **How to help:** the action for the three largest groups, naming the
  repositories only when two of them hold most of that group, for example
  *"answer the parked decisions in utah-packages and utah; approve PRs in
  common and actions"*.

Every queue-health recommendation carries:

- **First:** the first five issues/PRs it is about (oldest activity first),
  each with why it is listed (the failing check, "merge conflict", "held").
  A needs-human item's note is its verb and reason, cut to the reason's first
  clause when it runs past 100 characters (a parked hive review lists every
  reviewer's summary); a review-decision note drops "Waiting on a person's
  review:", which the REVIEW verb already says. The inbox and the CSV keep the
  whole reason.
- **Full list:** the matching Overview export, e.g.
  `/api/overview/prs.csv?band=blocked` (plus a `repo=` link when one repo
  holds half the blocked PRs). The digest prefixes the link with
  `dashboard.public_url` (or the hub-delivered `hub.dashboard_url`); with
  neither set it prints the path as code.
- **Band rules:** the one-line rule for each band the advice names, the same
  text the Overview tooltips print — so *Blocked* is read as "blocked sweep
  verdict, merge conflicts, or failing CI", not the `blocked` label.
- **Numbers behind this:** the raw signals the rule read (including the
  per-verb split), last in the digest and folded away on the dashboard
  card.

### Which count is quoted

The block states both totals because they are different things:

- **Governor actionable queue** (`governor.issues` / `governor.prs` in the
  status payload): what mode and cadence key on. It excludes held, draft,
  in-review and human-gated items, so a hive can legitimately report a queue
  of 0 PRs while the Overview shows 93 open PRs. The mode-gated rules quote
  it (signal names prefixed `governor_`).
- **Overview chart**: every open or held item across repo cards. The
  queue-health rules count this (signal names prefixed `overview_`).

### Freezing the advice, not the numbers

The **set** of recommendations is frozen for seven days (`EpochLength`) unless
the governor mode changes, so the top-three list does not flicker across eval
cycles. Their **numbers, item lists and links are recomputed on every
digest**: "70 blocked" a week after the CI fix would be worse than no advice.
A frozen recommendation whose trigger no longer holds stays in the list,
struck through and marked *cleared*, with its stale numbers dropped; a rule
that starts firing mid-epoch waits for the next epoch. An epoch that froze
only the "Keep observing" placeholder is not kept once real advice appears.

The dashboard card and the digest say this in plain words rather than in
these terms: "Hive picked this list on 2026-10-26 and keeps it until
2026-11-02, so it does not jump around", then that the numbers under each item
are recomputed, then that a change of mode picks a new list sooner. The card's
header badge reads *picked weekly*.

### Tuning the thresholds

The trigger points are starting values to calibrate against real hives, not
settled policy. Each is a whole number under `governor.advisory.queue_health`;
absent keys use the defaults below and never appear in a re-saved `hive.yaml`.

```yaml
governor:
  advisory:
    queue_health:
      blocked_pr_pct: 50         # Blocked PRs as % of open PRs
      needs_human_pr_pct: 25     # your-turn PRs as % of open PRs
      needs_human_issue_pct: 30  # your-turn issues as % of open issues
      stale_blocked_prs: 10      # count of Blocked PRs past stale_days
      lane_share_pct: 50         # one lane's share of Blocked PRs
      check_share_pct: 50        # one check's share of CI-blocked PRs
```

## Related

- [Advisory digest staleness](advisory-staleness.md) — the other side of the
  section above: which of these failures light the hub's stale-advisory pill,
  which are deliberately suppressed, and how to measure the suppressed ones.
- [`bd` beads CLI](beads-cli.md) — inspecting advisory beads directly, including
  their `close_reason`.
- [Governor mode thresholds](governor-thresholds.md) — the eval cycle the digest
  is built on.
