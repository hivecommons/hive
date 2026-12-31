# Large-spoke scale envelope

How Hive behaves as a **single spoke's backlog** grows — how many open issues and
PRs one spoke can carry before behaviour changes, what changes, and which knobs
control it.

This page is about *one big spoke*. The roadmap already covers *many spokes*
(constellation foundations, [#5691](https://github.com/hivecommons/hive/issues/5691))
and *shared provider capacity*
([#5698](https://github.com/hivecommons/hive/issues/5698)); neither answers "what
happens at 300 open PRs in one hive", which is the question adopters actually hit
first. [#7392](https://github.com/hivecommons/hive/issues/7392) asked for that
dimension to be stated rather than discovered.

## The design rule

> **Overflow must paginate, prioritize, or shed load — never fail closed on the
> work that would shrink the overflow.**

A cap that stops the hive from doing the work that drains the backlog is
self-reinforcing: the backlog causes the block, and the block prevents the
backlog from shrinking. That is not a hypothetical — it is
[#7385](https://github.com/hivecommons/hive/issues/7385), where a render cap
overflowing produced a **STAND DOWN**, which is a *correctness* signal ("someone
else may be working here"), not a *size* signal.

Two corollaries, both already true of the shipped caps and worth holding future
ones to:

1. **A truncated list must say it is truncated.** Every kick list that is cut
   ends with an explicit "… and N more" line
   (`prListOverflowLine`, `src/pkg/scheduler/kickmessage.go:416`). A silent slice
   reads to the agent as "this is the complete list".
2. **Truncation must preserve the prioritization signal, not cut an arbitrary slice.**
   This holds today and is easy to assume backwards:
   - Issues are sorted by actionable rank tier, then (inside tier 0) by `governor.labels.priority_order`, then
     **oldest first**, before any cap is applied
     (`RankActionableIssues`, `src/pkg/github/client.go:7252-7299`, descending `AgeMinutes` as the final key).
   - PRs are sorted by **review class then oldest-first within class**
     (`SortPullRequestsForReview`, `src/pkg/github/review_priority.go:334`;
     fixes → refactors/docs → tests).

   Render caps then fair-share membership across repos while preserving that
   ordering within the selected items (`fairShareByRepo`,
   `src/pkg/scheduler/repofilter.go:126-189`). Lowering a cap does not hide one
   repo's work just because another repo sorted first, and omitted items return
   on later kicks as the list drains.

## What is bounded and what is not

The important structural fact: **caps in Hive are render-side, not
enumeration-side.**

Enumeration is deliberately complete. `fetchIssues` and `fetchPRs` page through
every open item in every watched repo with no page ceiling
(`src/pkg/github/client.go:2675` and `src/pkg/github/client.go:3090`; the page
loops live in `listOpenIssuesWithBlockedCounts` and `listOpenPRs`, both
`PerPage: 100` to the last page). The governor therefore always sees true
queue depth — which is what makes `governor-thresholds.md` scaling meaningful —
and the caps below only decide how much of that is *rendered into a kick
prompt*.

With the ForgeState cache on (`forgestate.enabled: true`, default off) the
cadence tick stops listing GitHub: each repo's open items come from the cache,
whose reconcile loop (default every 15 minutes per repo) is the only full list,
kept current by webhook re-reads and the hive's own writes, and the attributed
closed-PR scan (see [Enumeration cost vs rate
limits](#enumeration-cost-vs-rate-limits-at-the-large-board-shape) below) is
reused while younger than that reconcile interval instead of re-listing. See
[Reading from the ForgeState
cache](operator-reference/runtime-and-quota.md#reading-from-the-forgestate-cache-forgestateenabled-true)
in the operator reference; the classification into actionable and held is
unchanged, only the per-pass list calls are gone.

Consequences worth stating plainly:

- **API and wall-clock cost of a poll grows linearly with backlog** — one list
  call per repo per side, plus one more per 100 open items past the first page.
  On a ~300-PR, 16-repo spoke this is tens of requests per cycle; the measured
  figure for the large-board shape is in [Enumeration cost vs rate
  limits](#enumeration-cost-vs-rate-limits-at-the-large-board-shape) below.
- **Prompt size does not grow with backlog** once the render caps apply — that
  is exactly what [#7368](https://github.com/hivecommons/hive/issues/7368)
  fixed.

## Why prompt size is a hard constraint, not a cosmetic one

A kick is **typed into a terminal**, so prompt size converts directly into
delivery *time*. The measured worst case before the PR cap existed: a spoke with
302 open PRs produced a **69.5 KiB** kick (~36 KiB of it the PR list), against
the budget documented in
`src/pkg/dashboard/prompt_history.go:26-59` (the figure is stated at line 44) — **~25 KiB worst case, ~8 KiB
typical**. Delivery of that prompt took ~3 minutes, and a long delivery window is
what made the restart-during-delivery loop of
[#7363](https://github.com/hivecommons/hive/issues/7363) reachable in practice.

That is the general shape of scale failure here: an unbounded list does not fail
by being big, it fails by widening a timing window somewhere else.

## Kick layout: static prefix first

Provider prompt caching (Anthropic, OpenAI) only reuses a **byte-identical
prefix**, so the typed kick is laid out static-first
([#12125](https://github.com/hivecommons/hive/issues/12125)). The order is fixed
in `src/pkg/scheduler/kick_layout.go` and asserted by
`TestKickLayoutStaticPrefixIsCacheable`:

| # | Block | Varies |
|---|---|---|
| 1 | `=== HIVE HARNESS HEADER` canary preamble | every kick (random, opt-in `ioscan.canaries`; always first — [ADR-0008](adr/0008-ioscan-untrusted-input.md)) |
| 2 | `[agent:<name>]` header | never |
| 3 | governor work-source rule | never |
| 4 | independent review section | per agent config |
| 5 | workflow push ceiling | per agent mode |
| 6 | formal quality capability | per role + config |
| 7 | work tracker section | per work-source config |
| 8 | resolved policy body (`${GH_AUTH}` is a constant; `${ISSUE_LIST}`/`${PR_LIST}`/… stay where the template puts them) | from the first list on |
| 9 | `REPO-SCOPED CADENCE TARGET` | per cadence target |
| 10 | `AUTHORIZED REPOS` | when repos are paused/scoped |
| 10b | producer issue cap (`PRODUCER ISSUE CAP`, #28748) | per role + config (producer agents only) |
| 10c | `REPOS HELD BELOW THE HIVE'S LEVEL` (repositories a repo policy holds below the hive's ACMM level are written at their own level — [#28677](https://github.com/hivecommons/hive/issues/28677)) | when an operator holds a served repo below the hive's ACMM level |
| 11–14 | hold-gated PR coordination, red-PR and review-thread fix-before-new, PR follow-up handoff | every kick (data-bearing) |
| 15–17 | guide flow line, in-flight note, maintainer notes, customer context, `MERGE POLICY` (the kick's repos' effective `auto_merge` policy and who last changed it), question answer contract | every kick (notes, customer context and `MERGE POLICY` only when they have data; `MERGE POLICY` only while the dashboard installs its history lookup) |
| 18 | in-progress claim rule | whenever the kick lists issues |
| 19 | closing instruction (`Begin now:`) | never; always last |

So for a hive without canaries the cacheable prefix runs from byte 0 through
the header, every static seam and the policy core up to the template's first
dynamic list; with canaries it starts after one short random line. What did
**not** change: `/clear` still precedes every kick, the canary is neither
stabilised nor moved, the full contract is typed on every kick (no
`--append-system-prompt-file`, no cached policy state), and every seam is still
an unconditional post-resolution injection a customized template cannot omit —
only the order moved. The data-bearing preflights (11–14) used to sit directly
under the header, ahead of the policy body; they now sit at the tail, directly
ahead of the closing instruction, so the body in front of them stays cacheable.

## Inventory of cap-triggered behaviours

Every entry below was read in the tree at the cited symbol. "Tunable" means an
operator can change it without rebuilding.

| Cap | Where | Default | Tunable | Behaviour when exceeded |
| --- | --- | --- | --- | --- |
| Issue list per kick | `governor.kick_limits.max_issues` → `Scheduler.issueCap()`, `src/pkg/scheduler/kickmessage.go:361` | 100 | **Yes** (`hive.yaml`, or Settings → Repos) | Fair-share across repos while preserving oldest-first order; list is cut silently in `formatIssueListWithPolicy` (`kickmessage.go:40`) and with an explicit note in the scanner/work lists |
| PR list per kick (actionable, stale drafts, merge-eligible, CI-failing, repair queue) | `governor.kick_limits.max_prs` → `Scheduler.prCap()`, `src/pkg/scheduler/kickmessage.go:371` | 50 | **Yes** (same block/UI) | Fair-share across repos while preserving review-priority order + "… and N more open PRs not listed (cap N per kick; they return on later kicks as this list drains)" |
| Ceiling on either cap | `config.MaxKickListCap`, `src/crux/config/kick_limits.go:18` | 500 | No | A configured value above 500 is **pinned to 500**, not rejected — so a bad `hive.yaml` degrades to a safe cap instead of failing startup (`clampKickListCap`, `kick_limits.go:39-53`). An absent key or a negative value means "use the default"; an explicit `0` is the operator's opt-out of capping (`KickListUnlimited`, `kick_limits.go:27`) — the render path then lists every item (`repofilter.go:143-149`) |
| Held-PR snapshot, per repo | `maxHeldPRsPerRepoPerKick`, `src/pkg/scheduler/policy_overlays.go:507` | 100 | **No** (hardcoded) | **Fails closed, by design**: the overflowing repo gets "STAND DOWN for `<repo>` this kick". Scoped per repo since [#7391](https://github.com/hivecommons/hive/pull/7391) so one crowded repo no longer blanks the snapshot for the other 15 |
| Red-PR fix-before-new detail | `redPRFixMaxDetailed`, `src/pkg/scheduler/policy_overlays.go:175` | 5 | **No** (hardcoded) | Degrade to summary: "… and N more (full list: `<path>`)" |
| Review-thread fix-before-new detail | same constant, used at `src/pkg/scheduler/policy_overlays.go:452` | 5 | **No** (hardcoded) | Degrade to summary: "… and N more PRs (full list: `<path>`)" |
| CI-evidence excerpt per PR | `redPRFixExcerptRunes`, `src/pkg/scheduler/policy_overlays.go:176` | 400 runes | **No** | Truncate with "…" |
| Skill text injected per kick | `maxSkillsInjectionBytes`, `src/pkg/scheduler/kick_priming.go:138` | 8192 B | **No** | Shed load: skills are **dropped whole**, never truncated mid-body, and the drop is logged |
| Issues primed into `AGENTS.md` context | `maxIssuesToPrime`, `src/pkg/scheduler/kick_priming.go:13` | 5 | **No** | Truncate |
| Auto-merge sweep merges per pass | `DefaultAutoMergeSweepMaxMerges`, `src/pkg/github/automerge/automerge_sweep.go:505` | 3 | **Yes** (`auto_merge.max_merges`) | Shed load: remaining merges wait for the next pass |
| Task-list sweep closures per tick | `DefaultTaskListSweepMaxCloses`, `src/pkg/github/task_list_sweep.go:20` | 5 | Partly (`MaxCloses` option) | Shed load: remaining closures wait for the next tick |
| Prompt-history on disk | `promptHistoryMaxSizeMB` × backups, `src/pkg/dashboard/prompt_history.go:67` | 96 MiB worst case | **No** | Shed oldest: rotate + gzip, oldest prompts age out first |
| Role-work lane build rate | `clankerLaneSnapshotTTL`, `src/pkg/dashboard/clanker_lane_snapshot.go:47` | 5 s | **No** (hardcoded) | Shed load: at most one lane build per role per TTL however many workers poll it ([#26061](https://github.com/hivecommons/hive/pull/26061)); a listing with no snapshot to serve is a 503 with `Retry-After` |
| Role-work lane staleness bound | `clankerLaneSnapshotMaxStale`, `src/pkg/dashboard/clanker_lane_snapshot.go:52` | 30 s | **No** (hardcoded) | Degrade: callers wait for the running rebuild instead of reading a lane older than this |
| Issue/PR enumeration | `fetchIssues` / `fetchPRs`, `src/pkg/github/client.go:2675`, `src/pkg/github/client.go:3090` | **no cap** | n/a | Pages to completion; cost grows with backlog (measured below) |

### The cap-tunability policy (decided)

Two caps are operator-tunable (`governor.kick_limits.max_issues` / `max_prs`),
and the rest are hardcoded constants — including
`maxHeldPRsPerRepoPerKick`, which is the **only** cap in the table whose overflow
behaviour is *fail closed*. The cap most likely to stop work at scale is the one
an operator cannot adjust.

That is not obviously wrong: a fail-closed disjointness guarantee is a poor thing
to let an operator weaken, and `#7391`'s per-repo scoping removed most of the
practical pressure to raise it. But the split was accidental rather than
decided, so it is now decided
([#26159](https://github.com/hivecommons/hive/issues/26159), which carried the
question after this page's previous tracker,
[#7392](https://github.com/hivecommons/hive/issues/7392), closed):

- **Truncating / load-shedding caps** (prompt size, evidence detail, sweep rate,
  snapshot bounds) are presentation or pacing choices → operator-tunable, with a
  ceiling, on the `MaxKickListCap = 500` pattern — the ceiling exists
  specifically so the control cannot be used to recreate the failure it
  prevents.
- **Fail-closed caps** (safety/correctness gates) stay hardcoded, and instead
  carry the burden of being **scoped as narrowly as the guarantee allows** —
  which is exactly the change `#7391` made.

What the decision commits to:

- Every new cap names its class — truncate, shed load, or fail closed — and,
  when tunable, its ceiling; the checklist at the bottom of this page asks for
  exactly that.
- The hardcoded truncating / load-shedding caps already in the inventory are
  audit items against this policy: each one made tunable lands as its own PR,
  carrying a ceiling and a changelog entry. Until such a PR lands, the
  "Tunable" column records the current state, not the destination.
- No fail-closed cap becomes tunable under this policy. Loosening one is a
  separate decision that has to argue why the guarantee no longer needs it.

## The envelope today

Stated honestly, with the evidence we have:

| Backlog per spoke | Status |
| --- | --- |
| Up to ~100 open PRs / ~100 open issues | Inside every default cap. No list truncates, no degraded mode. |
| ~100–300 open PRs | **Exercised in production** (projectbluefin, ~304 open PRs across 16 repos, 2026-09-17). Kick lists truncate at the caps and say so; the governor still sees full depth. This is where the [#7368](https://github.com/hivecommons/hive/issues/7368) / [#7363](https://github.com/hivecommons/hive/issues/7363) / [#7385](https://github.com/hivecommons/hive/issues/7385) / [#7386](https://github.com/hivecommons/hive/issues/7386) cluster was found and fixed. |
| >300 open PRs, or >100 held PRs **in a single repo** | **Exercised in production** (hosted hive, 2026-12-22: 696 open items across 16 repositories at the day's measurement, 328 of them open PRs — past this region's 300-PR mark; earlier that day the board stood at ~237 open issues / 130 open PRs across 15 repositories, not yet in this region by PR count). Both failures found were shape problems the design rule above anticipates: the role-work lane listing built a whole lane per caller and stopped answering inside a worker's 15 s limit ([#26060](https://github.com/hivecommons/hive/issues/26060), fixed by [#26061](https://github.com/hivecommons/hive/pull/26061) — one shared lane snapshot per role); and farm workers piled onto the first lane item while the rest sat unclaimed ([#26024](https://github.com/hivecommons/hive/issues/26024), fixed by [#26028](https://github.com/hivecommons/hive/pull/26028)). The per-repo held-PR stand-down did not bite at this shape. |
| Any size, per-repo enumeration cost | **Measured** at the large-board shape on 2026-12-22 — see [Enumeration cost vs rate limits](#enumeration-cost-vs-rate-limits-at-the-large-board-shape). |

No number here is a support commitment; it is a record of what has been run and
what has not.

## Enumeration cost vs rate limits at the large-board shape

Measured on 2026-12-22 for decision 2 of
[#26159](https://github.com/hivecommons/hive/issues/26159), on the hosted hive
(16 watched repositories). Each input names how it was read.

- **Board shape**: 368 open issues and 328 open PRs — 696 open items across the
  16 watched repositories. Counted per repository through the GitHub REST API:
  each repo's `open_issues_count` (which includes PRs) minus its open pull
  requests, read from the pulls listing's last-page Link header. Three
  repositories carry most of the board (203, 89 and 83 items); the tail is
  small.
- **Governor enumeration**: one full pass pages every repo's open issues and
  PRs to completion at `PerPage: 100` — 18 issue-list pages (the issue listing
  includes PRs, so the 203-item repo takes three) plus 16 PR-list pages: 34
  open-list requests per full pass. Each repo's PR side also runs the
  attributed closed-PR scan (`fetchAttributedClosedPRsForEnumeration`,
  `src/pkg/github/client.go:3421` → `fetchAttributedClosedPRs`,
  `src/pkg/github/client.go:3492`): a `state=closed` pull listing sorted by
  updated time descending, paged to at most `attributedClosedPRMaxPages = 5`
  pages (`src/pkg/github/client.go:2302`, next to the 14-day
  `attributedClosedPRDefaultLookback` it stops early at,
  `src/pkg/github/client.go:2301`) — so 1 to 5 list calls per repo, 16 to 80
  per pass across the 16 repos. A full live pass is therefore **50–114
  requests**. At the default cadence — `governor.eval_interval_s`
  300 without webhooks, `governor.eval_interval_webhook_s` 900 while webhooks
  are healthy (`src/pkg/config/defaults.go:58` and
  `src/pkg/config/defaults.go:40`) — that is 4–12 passes/hour, **roughly
  200–1,370 requests/hour**. Webhook wakes plan from the stored snapshot (one
  targeted re-read per delivery) and do not list. Under
  `forgestate.enabled: true` the closed scan is cached too: a cache-served
  pass reuses the previous scan while it is younger than the store's
  reconcile interval (`closedScanReuse`,
  `src/pkg/github/forgestate_reader.go:294`; the default interval is 15
  minutes, `src/pkg/config/forgestate.go:8`), so it refreshes on the
  reconcile cadence rather than on every pass.
- **Lane snapshots**: since [#26061](https://github.com/hivecommons/hive/pull/26061)
  a role's lane is built at most once per 5 s however many workers poll it —
  at most 720 builds per hour per role. What a build reads from the forge is
  the admission ladder's guards: the owner-grace read (one issue read, tried
  under both repository spellings, for every issue younger than the 15-minute
  grace) and the open-PR guard (one PR list per repo, cached for a minute).
  [#26060](https://github.com/hivecommons/hive/issues/26060) measured about 30
  forge reads for one cold build on a fixture of this shape. In steady state
  the caches cut that to roughly the open-PR refresh (about one list call per
  repo per minute while the lane is polled continuously) plus the grace reads,
  which scale with the number of issues younger than 15 minutes — on a day of
  heavy issue inflow that term, not enumeration, is the one to watch.
- **Claim traffic**: a claim checks its one item against current state rather
  than walking the lane, so it does not grow with the board.
- **Budget**: the token class the hive authenticates to GitHub with (a GitHub
  App token) allows **15,000 core REST requests per hour** (read from
  `GET /rate_limit` on 2026-12-22, on a token of that class). The hive also
  paces itself against this budget: below `github.api_reserve` (default 800)
  optional enrichment is skipped and the cycle interval stretches, and below
  `github.api_critical` (default 250) unstick work is skipped too
  (`src/pkg/config/defaults.go:19-20`).

Headroom at the measured shape: governor enumeration — the term that grows
with the board — is about **1.5–9% of the hourly budget** (200–1,370 of 15,000
requests). The lane snapshot builds are bounded per role (at most 720/hour)
but their grace reads scale with young-issue inflow rather than board size: at
the outage-day inflow (about 15 issues inside the grace window, per the
[#26060](https://github.com/hivecommons/hive/issues/26060) fixture) a
continuously-polled lane's cold builds would alone have reached the same order
as the whole hourly budget — a counterfactual of the pre-[#26061](https://github.com/hivecommons/hive/pull/26061)
behaviour, not a measurement, and the reason
[#26061](https://github.com/hivecommons/hive/pull/26061)'s
one-shared-build-per-role was the fix that mattered. Every figure measured at
this shape stays well under the budget; the cost that grows with the board is
wall-clock and prompt-side, not rate-limit side. The structural mitigation for
the enumeration term is `forgestate.enabled` (see above), which removes the
per-pass listing entirely and refreshes the closed-PR scan on the reconcile
cadence.

## For contributors adding a cap

If your PR introduces a cap, threshold, or list limit, state in the PR body
(items 3 and 4 are the cap-tunability policy above, decided on
[#26159](https://github.com/hivecommons/hive/issues/26159)):

1. What happens when it is exceeded — truncate, paginate, shed load, or fail
   closed.
2. If it truncates, that the ordering puts the least important items in the
   dropped tail, and that the output says the list is partial.
3. If it fails closed, why the guarantee needs it, and the narrowest scope it can
   hold (per repo, per agent — not per hive, if per repo will do).
4. Whether an operator can change it, and if so what the ceiling is.

## Related

- [Operator reference](operator-reference.md) — the `governor.kick_limits` entry.
- [Governor mode thresholds](governor-thresholds.md) — how *cadence* scales with
  repo count, the other half of behaviour-at-scale.
- Decision record and measurement:
  [#26159](https://github.com/hivecommons/hive/issues/26159) (cap-tunability
  policy; enumeration cost vs rate limits at the large-board shape).
- Large-board production evidence, 2026-12-22:
  [#26060](https://github.com/hivecommons/hive/issues/26060) /
  [#26061](https://github.com/hivecommons/hive/pull/26061) (shared lane
  snapshot),
  [#26024](https://github.com/hivecommons/hive/issues/26024) /
  [#26028](https://github.com/hivecommons/hive/pull/26028) (claim spreading).
- Evidence base: [#7368](https://github.com/hivecommons/hive/issues/7368)
  (uncapped PR list) / [#7379](https://github.com/hivecommons/hive/pull/7379) /
  [#7395](https://github.com/hivecommons/hive/pull/7395),
  [#7363](https://github.com/hivecommons/hive/issues/7363) (restart/kick loop) /
  [#7378](https://github.com/hivecommons/hive/pull/7378),
  [#7385](https://github.com/hivecommons/hive/issues/7385) (stand-down on render
  overflow) / [#7391](https://github.com/hivecommons/hive/pull/7391),
  [#7386](https://github.com/hivecommons/hive/issues/7386) (fork-unaware repair
  queue).
