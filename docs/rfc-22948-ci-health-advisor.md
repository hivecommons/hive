# RFC #22948: CI health advisor

Status: proposed. The decisions belong on
[#22948](https://github.com/hivecommons/hive/issues/22948); per the
[RFC process](../src/docs/rfc-process.md), the issue is where they are made
and this page is the design record behind them. It answers the issue's three
open questions with a recommendation each, splits the work into phases that
can each ship and be judged on their own, and shows where the advisor plugs
into code that already exists.

Parent: [#22638](https://github.com/hivecommons/hive/issues/22638) (CI cost as
the governor's objective) and its metrics slice
[#22642](https://github.com/hivecommons/hive/issues/22642).
Related: the CI pressure signal [#22649](https://github.com/hivecommons/hive/issues/22649)
and its org-wide job reading [#22939](https://github.com/hivecommons/hive/pull/22939);
relay admission budget [#22936](https://github.com/hivecommons/hive/issues/22936);
draft-first PRs [#22937](https://github.com/hivecommons/hive/issues/22937) /
[#22941](https://github.com/hivecommons/hive/pull/22941); stage-label debounce
[#22942](https://github.com/hivecommons/hive/issues/22942) /
[#22943](https://github.com/hivecommons/hive/pull/22943).

Out of scope: changing how `governor.ci_pressure` decides (it only gains a
better input in phase 5), the merge queue, and billing for self-hosted
runners.

## Summary

A CI health advisor that does by itself what a person did by hand for tuna-os
on 2026-12-10 and 12-11:

1. **Measure** org-wide Actions load against the plan's concurrency cap, at
   job level, with queue wait kept apart from execution time.
2. **Detect** known waste patterns with versioned, pure rules that each return
   findings with evidence.
3. **Recommend** fixes as one issue per repository and rule, and, only for a
   short list of mechanical fixes, a draft PR.
4. **Verify** each fix against its own baseline, and close or reopen the
   finding on the measured result.
5. **Feed** the same ledger into `governor.ci_pressure`.

The advisor never changes hive configuration and never adds a path filter to a
required check.

## What exists today

The advisor is mostly a new consumer and a wider reader of data the hive
already reads. It should reuse these pieces, not run beside them.

| Piece | Where | What the advisor takes from it |
| --- | --- | --- |
| `GET /api/ci-cost` | `src/pkg/dashboard/api_ci_cost.go` | Runs by head kind and origin (`hive_app`, `relay_contributor`, `person`, `bot`), cancelled and superseded shares, a capped job sample with queue wait, merge-queue ejections, PR latency, main-red time. Per repository, at most 7 days, at most 3 pages of runs. |
| CI pressure signal | `src/pkg/config/ci_pressure.go`, `src/pkg/cipressure/` | `normal` / `busy` / `saturated` from queued runs, `scope: repo` or `org`, and saturated-mode admission. #22939 adds org-wide job counts. |
| Queue-aware base sync | `auto_merge.queue_aware_base_sync` in `src/pkg/config/review_config.go` | One of the brakes `brake-off` looks at. |
| Pure advice ranking | `src/pkg/hiveadvisor/` | Pure, clock-free ranked advice for the owner. Advisor findings can surface there as signals. |

Two limits of `/api/ci-cost` are the measurement traps the issue names. It
reads at most `ciCostMaxPages` pages of runs per repository, so the busiest
repositories are cut to the newest runs. Its `wall_minutes` is run wall time,
queue wait included. The ledger below removes both.

## 1. Measure: the org CI ledger

### Sampler (every 5 minutes)

One pass counts, for the org, **running and queued jobs by runner pool**:
standard Linux, standard macOS, standard Windows, each larger-runner label and
each self-hosted runner group. It lists in-progress and queued runs per active
repository, then reads the jobs of those runs only. Job reads are cached by
run id until the run finishes. This is the reading #22939 already does for
`governor.ci_pressure`. The advisor's sampler should be that code, run once
per org, not a second copy.

Each sample stores `(at, pool, running, queued, oldest_queued_age)` plus the
pool's configured limit. That is enough for `cap-saturation` and for the
governor (phase 5).

### Daily job history

A daily pass reads **jobs**, not runs, for runs that finished since the last
pass:

- `exec_seconds = completed_at - started_at` and
  `queue_seconds = started_at - created_at`, stored separately. Neither is
  ever summed into the other.
- Dimensions: repository, workflow path, job name, event, conclusion, runner
  pool, head SHA, PR number when there is one, and actor class (`hive_app`,
  `relay_contributor`, `bot` split into `dependency_bot` and
  `merge_queue`, `person`). The actor classes extend the origin
  classification `/api/ci-cost` already has (`classifyCIOrigin`), so both
  report the same split.
- Runs are listed in `created` date slices (one day, halved until a slice
  returns under 1,000 results), so no repository is cut to its newest runs.
- Finished runs and their jobs never change. They are cached by run id and
  never read twice.

### Storage

The ledger is append-only daily files per org (one JSON line per job), with a
rolling summary per repository, workflow and day. Retention is 35 days: the
7-day baseline plus 7-day verification window of phase 4, with room. The
summary is what `/api/ci-cost` and the dashboard read. The raw lines are what
rules read.

### API budget

Every pass has a call budget, from `ci_advisor.api_budget` with a
conservative default. The pass stops at the budget and resumes from a cursor
next time. A 403 or 429 response, or a remaining rate limit under 20%, stops
the pass and backs off; it is never retried in a loop. Log downloads are never
part of the ledger. The tuna-os investigation exhausted a 5,000-call token
that way. A rule that needs a failure signature (`flaky-proof-lane`) reads the
job's step conclusions and annotations, not its logs.

## 2. Detect: rules

A rule is a pure function:

```go
type Rule interface {
    ID() string      // "unsafe-cancel"
    Version() int    // bumped when the logic or default thresholds change
    Evaluate(in Input) []Finding
}

type Input struct {
    Now       time.Time
    Ledger    LedgerView           // read-only summaries and job lines
    Workflows map[string][]Workflow // repo -> parsed workflow files at default-branch HEAD
    Config    EffectiveConfig      // the hive's effective config, redacted
    Repos     []RepoFacts          // default branch, branches with last push, archived, ...
}

type Finding struct {
    Rule, Repo   string
    Key          string     // stable identity inside (rule, repo), e.g. a workflow path
    Severity     string     // info | waste | blocking
    Cost         Cost       // jobs/week, queue-slot minutes/week, exec minutes/week
    Cause, Fix   string
    Evidence     []Evidence // run ids, file:line, numbers
    Fixable      FixKind    // none | config | draft_pr
}
```

No I/O, no clock beyond `Input.Now`, as in `pkg/hiveadvisor`. Each rule ships
with a table test built from recorded ledger slices and workflow files. The
tuna-os data from 2026-12-10/11 is the first fixture set.

### First rules

| Rule | Input | Fires when | Fix kind |
| --- | --- | --- | --- |
| `cap-saturation` | sampler | a pool sat at its limit with jobs queued for over N minutes a day | none (diagnosis) |
| `actor-share` | ledger | one actor class holds more than X% of exec minutes while `cap-saturation` fires | config (points to relay budget, draft-first) |
| `brake-off` | config + sampler | `governor.ci_pressure.mode` is `observe`, or `auto_merge.queue_aware_base_sync` is `shadow`, while `cap-saturation` fires | config, operator only |
| `pr-fanout` | ledger + workflows | runs per PR event above `runs_per_event`; lists the workflows whose paths the change did not touch | none (points to the repo's scope routing) |
| `label-restart` | ledger + workflows | `pull_request` `labeled`/`unlabeled` runs above a share, from workflows that never read `github.event.label` | draft_pr |
| `cancel-share` | ledger | cancelled runs above a share, split into superseded and other | config (draft-first, push coalescing) |
| `tiny-check-slot` | ledger | a job whose p90 exec time is under `max_exec_seconds` runs on every PR | none (path filter on non-required, or fold into one job) |
| `unsafe-cancel` | workflows | `cancel-in-progress: true` in a workflow that also triggers on `push` to the default branch or on `merge_group` | draft_pr |
| `dead-trigger` | workflows + repo facts | a `push` trigger names only branches that no longer exist | draft_pr |
| `bot-overrides` | bot config | a Renovate config raises `prConcurrentLimit` / `prHourlyLimit` above the org preset | draft_pr |
| `bot-duplicate` | bot config | Dependabot and Renovate both update the same ecosystem in one repository | none (operator picks one) |
| `flaky-proof-lane` | ledger | a required job fails, then passes on rerun at the same head, above a rate | none (root cause first) |
| `dormant-heavy-workflow` | ledger + repo facts | a workflow runs over N jobs a week while its paths have had no human commit for M days | none (ignore in the bot, or retire) |

`unsafe-cancel`, `dead-trigger` and the workflow-file half of `label-restart`
read only files. They need no ledger, so they are the cheapest first rules and
can run before the ledger exists.

### Suppression and versions

`ci_advisor.suppress` entries name `repo`, `rule` and a required `reason`, and
optionally `key` to suppress one workflow instead of the whole rule. A
suppressed finding is still computed and shown on the dashboard as
suppressed, so a suppression that outlived its reason stays visible. Findings
record the rule version. A version bump re-evaluates but does not reopen a
finding that a maintainer closed as won't-fix.

## 3. Recommend

### Modes

`ci_advisor.mode` follows the pattern of the other governor features:

- `off`: nothing runs.
- `observe` (default once shipped): ledger, rules and the dashboard view. No
  GitHub writes.
- `advise`: one issue per (repository, rule), updated in place.
- `propose`: `advise`, plus draft PRs for fixes of kind `draft_pr`.

`brake-off` findings never leave the hive: they go to the hive operator
(dashboard and the owner's advisory surface), never as an issue in a managed
repository and never as a config change.

### Issues

The issue goes in the repository the finding is about, titled
`CI waste: <rule> in <repo>`, labelled `ci-advisor` and `ci-advisor/<rule>`.
Its body is regenerated from the finding on each pass: measured cost per week,
cause, fix, evidence and the baseline. Identity is `(repo, rule)`, kept in a
hidden marker in the body, so a pass edits the issue rather than opening a
new one. An issue a maintainer closed as not planned is a suppression with
the close reason. The advisor does not reopen it.

The issues go through the same write path and gates every other hive issue
uses. They do not get one of their own.

### Draft PRs

Only these forms, each a small, reviewable diff:

1. `unsafe-cancel`: `cancel-in-progress: true` becomes
   `cancel-in-progress: ${{ github.event_name == 'pull_request' }}`.
2. `dead-trigger`: remove the dead branch names from `on.push.branches`, or
   the `push` trigger when no branch is left and other triggers remain.
3. `label-restart`: remove `labeled` / `unlabeled` from `on.pull_request.types`
   when no job or step reads `github.event.label` or `github.event.action`.
4. `bot-overrides`: replace the repository's overrides with the org preset.

Each PR is a draft, carries the finding's evidence in the body, and is never
merged by the advisor. The advisor never adds `paths` / `paths-ignore` to a
workflow that feeds a required check, because a path-filtered required check
stays pending forever. For those it recommends a `changes` job that always
runs and gates the expensive jobs.

Forms 1 to 3 edit `.github/workflows/`. Pushing them needs the GitHub App's
`workflows` permission, which the hive App does not hold today. See open
question 2.

## 4. Verify

When a fix lands (the issue's linked PR merges, or a config change is
recorded), the finding stores the merge time and its baseline: the rule's
metric over the 7 days before. After 7 days the advisor compares the same
metric over the 7 days after, and on the issue:

- **improved** (metric down by at least the rule's threshold): comments the
  before and after numbers and closes it;
- **no change**: comments the numbers and leaves it open;
- **regressed later**: reopens a closed finding when the metric returns above
  baseline within 30 days.

Weeks are compared like for like: the same weekdays, and normalised by
merged PRs where the rule's metric depends on activity (jobs per merged PR,
not raw jobs).

## 5. Feed the governor

The sampler's org-wide pool counts become the input to
`governor.ci_pressure` when `scope: org`, replacing a per-hive probe. Several
hives in one org then throttle on the same number before the cap fills. The
pressure levels and the admission rules in `pkg/cipressure` do not change.

## Open questions, with recommendations

### 1. Where does it run: the hub or each hive?

**Recommendation: the sampler and ledger run once per org on the hub. Rules
that read a hive's effective config (`brake-off`) run in that hive.**

The cap is per org, and several hives can share an org. Per-hive samplers
would multiply the API calls and still each see the same org-wide numbers.
The hub already serves cross-hive state. A hive reads the org ledger from the
hub, adds its own config, and evaluates. A standalone hive with no hub runs
the same sampler itself with `scope: org`. The code is the same; only where it
is scheduled differs.

### 2. Which identity opens `propose` PRs?

**Recommendation: the hive App, through the existing write path, not a new
advisor identity.**

A dedicated identity is one more credential, install and permission set to
keep, and it adds no capability. Attribution comes from the `ci-advisor`
label and the advisor's actor class in the ledger, which also makes the
advisor's own CI cost visible. The real decision for the maintainer is
narrower: three of the four draft forms edit `.github/workflows/`, which
needs the App's `workflows` permission. Granting it widens what every hive
write can touch. Two options:

- grant `workflows` to the App and limit workflow-file writes in the hive's
  write gate to the advisor's draft forms; or
- leave the permission off, keep `propose` to `bot-overrides` only, and put
  the workflow diff in the issue as a suggested patch for a person to apply.

This page recommends the second until the first has its own review. It ships
the value now and keeps the credential change separate.

### 3. Are plan limits readable, and is a config default enough?

**Recommendation: config, with plan defaults and a measured check.**

The defaults come from GitHub's published concurrency limits for the org's
plan (standard Linux jobs: Free 20, Pro 40, Team 60, Enterprise 500; macOS
5, 5, 5, 50), with `ci_advisor.limits` overriding per pool. The sampler also
records the highest running count seen while jobs were queued in that pool.
When that observed ceiling stays below the configured limit for a day, the
advisor reports the mismatch instead of trusting either number. This catches
a wrong plan, larger-runner limits, and self-hosted groups with fewer runners
than the config says.

## Config

```yaml
ci_advisor:
  mode: off            # off | observe | advise | propose
  scope: org
  api_budget: 1500     # calls per pass, sampler and daily pass separately
  limits:              # per runner pool; unset pools use the plan default
    linux: 60
    macos: 5
  rules:
    pr-fanout: { runs_per_event: 6 }
    tiny-check-slot: { max_exec_seconds: 30 }
  suppress:
    - repo: owner/name
      rule: label-restart
      key: .github/workflows/release.yml   # optional
      reason: "label-gated release job"
```

## Phases

Each phase ships alone and is useful without the next.

| Phase | Ships | Writes to GitHub |
| --- | --- | --- |
| 1 | `pkg/ciadvisor` rule framework plus the file-only rules (`unsafe-cancel`, `dead-trigger`, the workflow-file half of `label-restart`), shown on the dashboard | none |
| 2 | Org ledger: sampler (shared with #22939) and daily job history with date slicing, queue and exec split, run-id cache, API budget; `/api/ci-cost` reads its summary | none |
| 3 | Ledger rules (`cap-saturation`, `actor-share`, `brake-off`, `cancel-share`, `pr-fanout`, `tiny-check-slot`, `flaky-proof-lane`, `dormant-heavy-workflow`) and bot-config rules | none |
| 4 | `advise` mode: issues, updated in place; suppression | issues |
| 5 | Verify: baselines, 7-day comparison, close and reopen | issue comments |
| 6 | `propose` mode for the forms open question 2 allows | draft PRs |
| 7 | `governor.ci_pressure` with `scope: org` reads the ledger's sampler | none |

Phases 1 to 3 are read-only and default to `observe`. They can land before
questions 2 and 3 are decided. Question 1 has to be decided before phase 2.
