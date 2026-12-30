# How model rankings work

Two dashboard views rank the models that wrote pull requests for a hive:

- **Operations > Most effective models** on the contributor hub, served by `GET /api/contribute/effective-models`.
- **Governor > PRs by model** on a hive's dashboard, served by `GET /api/governor/pr-models` (each bucket's `effectiveness` block).

For the same pull requests and runs, both views compute every number below the same way. This page explains the raw score, the evidence-breadth columns, the difficulty buckets, the difficulty-adjusted score, tiers, and what none of them can tell you.

## Verdicts: Good, Mixed, Poor, Not enough data

Governor > PRs by model opens on a verdict summary (#22628) that answers one
question: which models do good work on this hive, and which do not. The
detailed table and all of its controls stay one click away under **Detailed
analysis**, unchanged. The same summary is served by
`GET /api/governor/pr-models?view=summary`, by
`GET /api/contribute/effective-models?view=summary` (Operations > Most
effective models) and by MCP `pr_models_read` with `view=summary`, all from
one server-side builder, so the three show the same verdicts, reasons and
numbers for a window.

Each row is one canonical model (#24297), whatever harness, effort or setup
produced its PRs: the same grain as the detailed table's model buckets
(`model_rollup: "model_only"`). Each PR is counted once, under the model it
recorded, and each run once, under the model that ran it. The row's
`breakdown` lists every run configuration behind it (harness, effort label
and setup: solo, prewalk, advisor, prewalk + advisor, roles not reported, or
legacy / unknown) with its PRs and merge rate, unranked and without a
verdict of its own, so a broken setup stays visible without splitting the
ranking. Models that name no concrete model (`unknown`,
`model-source-unknown`, `router-alias-unresolved`, `none`) are one
**model not recorded** line, always Not enough data. The verdict depends
on the window and on [whose work](#whose-work) is counted: the summary ignores `sort`, `failures`, `rank_by`,
`half_life` and the sample overrides, and uses the hive's saved minimum
sample and model-attributable failures.

Rows are grouped read-time, so stored records and their IDs are unchanged
(hivecommons/hive#23154). Executor, prewalk and advisor model ids that differ
only in letter case or in a dash between version segments
(`claude-sonnet-5-5` and `claude-sonnet-5.5`) are one configuration; a
provider-routing prefix and a `:tag` such as `:128k` still name distinct
configurations. A legacy record from a CLI that never reports prewalk or
advisor reads as `roles not reported`, so it joins that CLI's current rows;
legacy omp records keep their `legacy / unknown` gap. The bold heading names
the canonical model, its effort label and the CLI (for example
**claude-sonnet-5.5 (medium) · claude**; see
[Verified default effort](#verified-default-effort)), and the hover text lists
the raw spellings folded into the row
(`seen as: claude-sonnet-5-5, claude-sonnet-5.5`).
If two rows of one model would still read alike, the heading appends the
role, prefix, tag or configuration ID that differs.

The rule:

- **Baseline.** The hive's pooled effectiveness over every attributed row in
  the window: first-pass merges / merged PRs x merged / decided PRs x
  (1 - task failures / model-attributable runs) x (1 - nothing-to-ship runs /
  those runs) x (1 - rework runs that missed a fix / rework runs that pushed
  or missed a fix, #24302; see [what a miss is](#runs-that-opened-no-pr-and-rework-runs-24302)). The merge rate is part of the baseline because a model that
  rejects most of the PRs it decides cannot be doing good work on the few it
  merges. It is served as `baseline`. A row with no recorded runs (hive-agent
  PRs) is compared with `baseline_first_pass`, the first-pass and merge
  factors alone, because its own score has no run factors.
- **Per-repo baseline.** First pass and merge rate depend on the repo as much
  as on the model: one repo is hand-merged by a single maintainer, another
  needs two approvals. So each row is compared with its own baseline
  (`baseline_scope: "repo"`), built from the pool of the repos the row worked
  in: the pool's first-pass and merge rates in each repo, weighted by the
  row's own share of merged and decided PRs there, over the pool's decided PRs
  in those repos (so a baseline resting on one small repo stays as wide as
  that repo's evidence). The run factors stay pooled across the hive. A row
  whose PRs are all in one repo is compared with that repo alone; on a
  single-repo hive the per-repo baseline is the pooled one. The baseline a row
  was compared with is served on the row as `baseline_interval`; the top-level
  `baseline` and `baseline_interval` stay the hive-wide pool, for display.
- **Only the other models.** A row's own PRs and runs are left out of the
  baseline it is compared with. Otherwise a model with half of the hive's PRs
  would mostly be compared with itself. Where the other models have fewer than
  10 merged PRs in a repo, or fewer than 10 runs, there is too little to
  compare with, so that part of the baseline keeps every model. The whole
  baseline does when the other models' low bound is 0. The served
  `baseline`, `baseline_interval` and `baseline_counts` also keep every model.
  A larger sample alone is never Good: the row must also beat the other
  models' rates counted over as many PRs and runs as all models have together.
- **Why a baseline.** A rate means little by itself, because some repos are
  stricter than others. Comparing with the same repos over the same period
  shows whether a model does better or worse than this hive normally gets. It
  says nothing about how good the model is elsewhere.
- **One contributor.** A row whose PRs come from one contributor, or more
  than the concentration threshold (see [Evidence breadth](#evidence-breadth))
  from one, mostly measures that contributor's habits and choice of work, not
  the model. Its reason starts with "1 contributor: this mostly measures that
  contributor" (or "N% of its PRs from 1 of M contributors: ..."), it carries
  `contributors`, `top_contributor_share` and `concentrated`, and it is never
  listed as Good: an interval above the baseline reads Mixed. A PR's
  contributor is the hub user whose verified run produced it, else the PR
  author, so every PR the hive's own agents open counts as one contributor.
- **Confidence.** The row's interval puts every rate at its 95% Wilson
  bound. The low end is the pessimistic score used for ranking (lower bounds
  of first pass and merge rate, upper bounds of the failure, nothing-to-ship
  and rework no-push rates); the high end swaps every bound. It is served as
  `score_interval`. The baseline's own interval is built the same way from
  the pooled counts and served as `baseline_interval` (or
  `baseline_first_pass_interval` for rows without recorded runs).
- **Small run samples (#24701).** A run factor enters a score only once it
  rests on at least 10 runs: the failure and nothing-to-ship factors on 10
  model-attributable runs, the rework factor on 10 rework runs that
  pushed or missed a fix. Below that the factor is left out of the row and of
  the baseline it is compared with, so one rework run that missed a fix cannot zero the
  baseline. The pooled counts behind the baseline are served as
  `baseline_counts` (`merged`, `first_pass`, `closed`, `runs`, `failed`,
  `empty`, `rework_known`, `rework_no_push`, `min_rate_denominator`). When a
  baseline's low bound is still 0 it is unavailable (`baseline_unavailable`
  for the hive-wide one): no row is Good against it, and the row's reason
  says so.
- **Good:** the row's whole interval is above the baseline interval's low
  bound. **Poor:** the row's whole interval is below that low bound.
  **Mixed:** otherwise. The verdict compares the row's low bound with the
  baseline's low bound, not with the baseline's point estimate: a row that is
  better on every component but has a smaller sample than the pool can have a
  low bound below the pooled point estimate, and judging against the point
  estimate made Mixed dominate.
- **Not enough data:** fewer merged PRs than
  `dashboard.effective_models.min_merged_prs` (default 5), fewer runs than
  `min_runs` when one is set, or no model recorded. Such a row is never Good
  or Poor, and its reason says how many more it needs.

Rows are grouped Good, Mixed, Poor, Not enough data, and within a group by
the low end of the interval. Each row carries a one-line `reason` in plain
words (merge rate, first-pass rate, the split of its runs when at least a
quarter of runs failed or gave up or a rework run missed a fix (see below),
and the typical time to merge) and at most
five numbers: merged PRs, merge rate (merged over merged + closed unmerged),
first-pass rate, median time to merge and cost per merged PR. The reason says
"Merged N% of its decided PRs (M of D)" and `decided_prs` carries D, because
the detailed table's outcome bar divides merged PRs by all PRs (open PRs
included), not by decided PRs; showing both counts lets an operator reconcile
the two percentages. `columns` lists only the numbers some row has data for
in the window; the dashboard hides the rest instead of showing a dash on
every row.

Each row also carries `verdict_why` (#24950): the rule that decided its
verdict, as a plain sentence (`text`) and the numbers behind it (`data`).
`code` is the deciding rule and `codes` every rule that applies, in this
order: `good` (even its lowest likely score is above the baseline's lowest),
`mixed_overlap` (its range overlaps the baseline's, or its lead could come
from its larger sample alone), `mixed_concentrated`
(most of its PRs come from one contributor, so it cannot be Good;
`would_be_good` is set when its numbers alone would be), `poor` (even its
highest likely score is below the baseline's lowest), `not_enough_data`
(below the minimum sample, a probable duplicate, or no model recorded) and
`baseline_unavailable` (the baseline's low bound is 0). It also carries the
`score_interval` and `baseline_interval` it compared, and the contributor
share or sample counts when they decided. The dashboard row's tooltip and
screen-reader text show it before the `reason`, and MCP `pr_models_read`
returns it unchanged.
`verdict_why.short` is the same reason as one short line; the dashboard and
Operations > Most effective models show
it on the row in the verdict's color, above `numbers`, which is the `reason`
without the clauses that line already says.

### Whose work

**All work**, **Hive agents** and **Contributor relays** pick the pull
requests that are counted, on both pages, in the table and in the verdicts
(`filter=all|hive|contributor`; MCP `pr_models_read` and
`effective_models_read` take the same `filter`).

- **Hive agents** (`filter=hive`) is the view for choosing a model for the
  hive's own agents. It counts a PR only when the hive's own record says one of
  its agents opened it, so models are compared on the hive's own work. PRs that
  people or relays opened without a recorded run are not counted. `agent=<name>`,
  the agent list on the dashboard card, narrows it to one agent. The agents
  share one GitHub account, so the one-contributor rule does not apply here.
- **Contributor relays** (`filter=contributor`) counts PRs a verified
  contributor run produced, with those runs.

A PR that is neither is counted under All work only.

### Same contributor, different models

The verdicts compare rows made by different people on different work. The
only comparison that holds the person fixed is one contributor's models side
by side, so the summary also serves `contributor_comparison`: one entry for
every contributor who used more than one attributed model in the window,
busiest first. Each lists that contributor's models with merged and decided
PRs, merge rate, first-pass rate and the first-pass x merge-rate
`score_interval` (runs are not split by contributor here), best low bound
first. Contributors are numbered (`contributor 1`, `contributor 2`, ...)
within a response and never named. The dashboard shows them under **Same
contributor, different models** below the verdicts.

## Verified default effort

Verdict, configuration and Governor headings show
**model (effort label) · CLI**, served as `heading` and built from the explicit
`effort` and `effort_label` response fields. Missing effort reads `unknown`;
an unresolved `default` reads `default (unverified)`, never an assumed medium.

Rankings resolve defaults at read time. A relay's concrete, sourced per-run
effort (including a default read from the CLI's own config) can resolve that
run's configured `default`. Copilot SDK catalog observations also retain
per-model default verification periods in `verified_effort_defaults` in the
existing last-good catalog file. A period starts at the first successful
observation and ends at the last matching confirmation. Missing/changed
metadata or a gap longer than the catalog's 24-hour last-good lifetime starts
a new period. Fallback, HTTP and stale catalogs never extend a period.
Only a run whose entire recorded duration fits within a period is inferred;
unknown durations and trailer-only PRs cannot establish that.

Resolved runs share an effective configuration group with explicit runs at
that level. `inferred_runs` marks the default-derived share, rendered as
`medium · default`, for example. The Governor effort-provenance control still
excludes inferred runs from measured run statistics and includes them in the
marked combined view. Verdicts continue to use all runs. Persisted run records,
PR trailers and the configuration identity function are unchanged.

Older runs outside verified periods stay unverified. In particular, today's
Copilot catalog is not backdated over history, and this hive never applies its
current OMP/Codex user config, Agy settings or Claude defaults to another
installation's historical runs.

## Raw score

A row is one canonical model (spellings such as `openai-codex/gpt-6.1-sol` and `gpt-6.1-sol` are folded together). Its raw `score` is:

```
score = WilsonLow(first-pass merges / merged PRs)
        × (1 − WilsonHigh(failed runs / runs))
        × (1 − WilsonHigh(nothing-to-ship runs / runs))
        × (1 − WilsonLow(rework runs that missed a fix / rework runs that pushed or missed a fix))
```

A rework run missed a fix when it pushed nothing and the next rework run of the
same pull request, by anyone, pushed one within 24 hours; any other rework run
that pushed nothing is in neither count. The rework factor applies only from 10
rework runs that pushed or missed a fix; below that it is left out. Wilson bounds are 95% score-interval bounds, so a perfect record over a few PRs counts for less than a near-perfect record over many. A row with no recorded runs (hive-agent PRs never have contributor runs) keeps the first-pass bound alone. Runs that the contributor's own AI account refused (quota, login) are left out.

A pull request passed on the first try when nobody had to fix it after it was
ready for review: no review asked for changes, and no commit was written
between that moment and the merge. Work done while it was a draft, merges from
the base branch and the changelog commits of github-actions do not count.
Pull requests of the last 30 days that were measured before this rule are
checked again in the background, a few per pass.

A row is ranked only when it meets the sample minimums (`dashboard.effective_models.min_merged_prs`, default 5, and `min_runs`, default 0). Rows under them are listed under **Not enough data yet**. Rows with an unknown model are listed but never ranked.

## Runs that opened no PR, and rework runs (#24302)

A completed run with no verified pull request is classified by its verdict,
and only a run that gave up counts against the model:

- `no_work_needed`: **found nothing to do** (`no_work_needed_runs`). Not
  charged.
- `needs_decision`: **asked a person** (`needs_decision_runs`). Not charged.
- `wrong_base`: **named another branch** (`wrong_base_runs`). Not charged: the
  task prompt asks for this verdict when the dispatched base is wrong, so
  following it is not a miss. The summary lists it under "named another
  branch".
- `blocked`, or an `idle` the hub demoted from `blocked` because its reason
  was the contributor's own tooling (push refused, token scope,
  credentials): **were blocked** (`blocked_runs`). Not charged: the block is
  an external dependency or the setup's, not the model's.
- `idle`, no verdict, or a PR that did not verify: **gave up**
  (`nothing_to_ship_runs`). This is the nothing-to-ship count the score and
  the verdict charge.

Rework (fix-pr) runs are counted too. Each fix-pr task the relay finishes or
fails writes a record with `kind: "fix-pr"` to `fix-task-runs.jsonl`, beside
the task-run log; only the model rankings read it, so rework never changes
primary run counts, the scheduler or the Contributor History card. When the
run ends, the hub asks GitHub itself whether the run's contributor pushed a
commit to any of the task's PRs since the task was handed out (whoever opened
the PR, whatever the agent printed); a record whose push state GitHub
confirmed carries `fix_push_checked: true`. A commit already on the PR at the
head the task was handed is not counted, even when its date falls in the five
minutes of clock difference allowed before the hand-out; if the hub could not
read that head, a commit in those minutes leaves the push state unconfirmed.
When GitHub gave no clear answer,
the relay's terminal frame is the fallback: `fix_push: "pushed"` when the
frame named one of the task's PRs, `"not_pushed"` when a relay that said how
it decided the task was over found no push, and nothing when the frame did
not say. Rows carry `rework_runs`, `rework_pushed_runs` and
`rework_no_push_runs`; only checked records enter the pushed and no-push
counts, so a relay's self-report alone is never charged and records written
before the check existed stop moving the rankings. Rework runs the
contributor's own environment refused are left out. The score and the verdict
interval multiply in one more factor, one minus the lower Wilson bound of
rework runs that missed a fix over those that pushed or missed one —
applied only once there are at least 10 such runs, so one rework run cannot
move a model's rank.

A rework run that pushed nothing counts in `rework_no_push_runs` only when it
missed a fix: the next rework run of the same pull request, by anyone, pushed
one within 24 hours. In every other case nothing shows that a fix was needed
(the checks already passed, the failure was on the base branch, a person had to
act), so the run counts in `rework_runs` only and the rework
factor leaves it out.

The summary reason names the split instead of a single "shipped nothing"
share, for example "...; of 40 runs: 25 opened a PR, 5 found nothing to do, 3
asked a person, 7 gave up; 6 rework runs pushed nothing". It is shown when at
least a quarter of runs gave up or failed, or when a rework run missed a fix;
"pushed nothing" there counts only the runs that missed one.

## Evidence breadth

Each row reports how broad its evidence is:

| Field | Meaning |
| --- | --- |
| `distinct_contributors` | Distinct hub usernames whose runs produced the row. A row with no runs counts distinct PR authors instead. |
| `distinct_repos` | Distinct repositories across the row's runs and PRs. |
| `distinct_configurations` | Distinct run configurations (executor, effort, prewalk and advisor), after the read-time spelling and role-reporting grouping above. A row with no runs counts the configurations its PR trailers record. |
| `top_contributor_share`, `top_configuration_share` | The largest single contributor's and configuration's share of the row's runs (or PRs, when it has no runs). |
| `concentrated` | True when either share is above the concentration threshold. The dashboard shows this as a **single setup** badge. |

The threshold defaults to 0.8 (more than 80% of the row from one contributor or one configuration). Set `HIVE_EFFECTIVE_MODELS_CONCENTRATION` to a value above 0.5 and at most 1 to change it. Responses echo the threshold in use as `concentration_threshold`. Usernames are never returned, only counts and shares.

A concentrated row is not wrong, but its rank describes one setup, not the model in general.

## Difficulty

Each merged PR gets a difficulty bucket. The first rule that applies decides it:

1. **An explicit size or complexity label.** `complexity/simple`, `size/xs`, `size/s` and `size/m` are easy (`size/M` ends at 99 changed lines). `complexity/medium` and `size/l` are medium. `complexity/complex`, `size/xl` and `size/xxl` are hard (`size/XL` starts at 500). When a PR has several of these labels, the hardest one wins.
2. **The diff size.** A PR is easy with at most 2 files and at most 50 changed lines (additions plus deletions), hard with 8 or more files or 400 or more lines, and medium otherwise.
3. **An issue-type label that leans one way.** Docs, typo and dependency labels (`kind/docs`, `kind/documentation`, `kind/typo`, `kind/dependencies`, `dependencies` and similar) lean easy. `kind/feature`, `kind/refactor`, `kind/epic` and `kind/design` lean hard.
4. Otherwise the PR is **unknown**.

The diff size comes from the single-PR fetch Hive already makes for open PRs, and the attributed PR history keeps it after the PR closes. A low-priority backfill looks up merged PRs with missing sizes or labels, at most five requests per pass and five incomplete reads per PR. Temporary GitHub errors don't use up a PR's tries. While a PR's size is unavailable, its difficulty falls back to its labels or stays unknown.

`difficulty_mix` gives a row's merged PRs per bucket (`easy`, `medium`, `hard`, `unknown`). The four counts add up to `merged_prs`. Buckets are computed when the rankings are read, so the thresholds can change without a migration. `first_pass_by_difficulty` counts the ones among them that passed on the first try. Compare models within one bucket: on small changes most models do equally well, and the differences show on large ones.

An issue with at least 20 lines of program code in fenced blocks is graded
`code_given`: the worker mostly copies the code, so the result says little about
the model. `issue_quality_mix` counts these issues apart from `specified`,
`partial` and `bare`, and `first_pass_by_issue_quality` counts the ones that
passed on the first try. The grade is recorded when the work is handed out, so
older pull requests keep the grade they had.

## Difficulty-adjusted score

`adjusted_score` corrects the raw score for how hard a row's tasks were, by indirect standardization:

1. Pool every row's merged PRs of known difficulty. From that pool, take the first-pass rate for each bucket (`p_easy`, `p_medium`, `p_hard`) and the overall first-pass rate `p`.
2. For one row, compute the rate the population would have reached on that row's own mix: `expected = Σ merged_b × p_b / Σ merged_b`, over the buckets the row has PRs in. Buckets the row has no PRs in carry no weight.
3. `difficulty_factor = p / expected`, clamped to 0.5 to 2. Above 1 means the row's tasks were harder than average, and below 1 means easier.
4. `adjusted_score = min(1, score × difficulty_factor)`.

A row whose merged PRs are all of unknown difficulty, or whose expected rate is 0, gets `difficulty_factor = 1`, `adjusted_score = score` and `adjusted_fallback: true`.

**Sorting.** `sort=raw` (the default) ranks by `score` exactly as before. `sort=adjusted` ranks by `adjusted_score`, with the raw ordering as the tie-break. Ranks and tiers follow the chosen sort. On the Operations card, the **Raw / Difficulty-adjusted** chips set `sort` and keep it in the page URL (`eff_sort=adjusted`). The governor view's **raw score / difficulty-adjusted** pills do the same with `gov_sort=adjusted`.

This method was chosen over a fitted item-response or Bradley-Terry model because it is deterministic, needs no solver, and can be explained in one paragraph.

## Tiers and ties

Each ranked row has a `score_interval` `[low, high]`:

- `low` is the score itself (the pessimistic bounds above).
- `high` uses the upper Wilson bound of the first-pass rate and the lower bounds of the failure and nothing-to-ship rates.
- Under `sort=adjusted`, both ends are multiplied by the row's difficulty factor.

Tiers are then assigned in rank order. The first row leads Tier 1. Each following row joins the current tier while its `high` reaches the tier leader's `low`. A row that falls short starts the next tier and leads it. Because rows are compared with the leader, not with the row above, a long chain of slightly overlapping rows cannot merge into one tier.

**Differences within a tier are not significant.** Rows inside a tier are still listed by their point estimate, and `effectiveness_rank` stays for compatibility, but the dashboards label each tier to say the order inside it does not mean much. Unranked rows have no tier or interval.

## Recency

The window selector (7d, 30d, All) is how recent results count for more for now. Narrow the window to see how a model or harness version performs lately. Recency weighting with a half-life is not implemented. The raw provider model spellings folded into each row are listed in the row detail (`sources[].model`).

## Token usage and cost

The contributor relay reports per-role token usage for each run, read from the CLI's own session transcript and stored on the run record in two shapes: the detailed `usage` object (`executor`, `prewalk`, `advisor`, each with `input_tokens`, `output_tokens`, `cache_read_tokens`, `cache_write_tokens`) and the per-role totals `token_usage` derived from it, which `tokens_per_merged_pr` and `rank_by=cost` read. The columns:

- **Tokens/run** (`median_tokens_per_run`) is the median per-run token total over the runs that reported usage; each role's median is over the runs that reported that role.
- **Tokens / merged PR** (`tokens_per_merged_pr`, with the role split from `token_usage`) is the row's summed reported tokens divided by its merged PRs. Failed attempts are included in the numerator: a merged PR cost those tokens too.
- **Cost/PR** (`cost_per_merged_pr_usd`) prices the row's reported tokens with the hub's list-price tables, each role at the model that role ran. It is omitted when any role that reported tokens ran an unpriced model, so local models stay comparable on tokens and cost never silently prices one model's tokens at another's rate.
- `usage_known_runs` and `usage_coverage` say how many of the row's runs reported usage at all.

A run whose relay or backend exposed no token counts is not a zero: it lowers `usage_coverage` and adds nothing to the sums, and a row where no run reported usage shows a dash in every token and cost column, never a measured 0. Relay-reported usage is bounded on receipt (non-negative integers, the three role keys only), and records written before the field existed simply lack it.

## Known limits

- **Task assignment is not random.** Models got different issues, repos, contributors and time periods. The difficulty and issue-quality adjustments correct for the PR difficulty and issue-specification buckets (`sort=adjusted` and `sort=issue_quality_adjusted`), not for repo or who triaged it.
- **Issue specification, fixer attribution, and reviewer pauses.** Each PR records its issue-specification grade (`code_given`, `specified`, `partial`, `bare`), who pushed fix commits after the first review (`contributor`, `hive_fixer`, `maintainer`), harness name/version, reviewer model, and hive version. Merges that needed the hive fixer are tracked via `hive_fixer_share` next to `maintainer_edit_rate` and do not earn first-pass credit for the author model. PRs reviewed during a recorded reviewer pause are marked (`reviewer_pause_delayed`) and excluded from `median_pr_to_merge_minutes` / `time_to_merge_samples`. Rankings can be filtered (`harness`, `harness_version`, `reviewer_model`, `hive_version`, `issue_quality`) and include `segments` summaries by harness version, reviewer model, hive version, and issue quality.
- **Repo and contributor spread.** The verdict summary's per-repo baseline and the one-contributor note cover repo and contributor effects where the ranking itself does not; a row flagged as single-contributor is that model's work for one person, not a population.
- **Difficulty is a proxy.** A large diff is not always a hard task (generated files, vendored code), and a small one is not always easy. Labels are only as good as whoever applied them. Many older PRs have no known size.
- **The adjusted scores compare a row partly with itself.** Each bucket's population rate in the difficulty and issue-quality adjustments pools every model, including the one being scored, so a model with most of the PRs pulls that rate toward its own record. The Good, Mixed and Poor verdicts leave the row out of its baseline (see "Only the other models" above).
- **Self-reported fields.** Model, effort and configuration come from attribution trailers and relay reports, and contributors' run logs are only as complete as the relay that wrote them.
- **Small samples.** Wilson bounds and tiers make the uncertainty visible but do not remove it. A row just over the minimum sample usually shares a tier with most others.
- **Coverage.** Closed PRs and runs reach back only as far as the stored history and the rotated run log. The `coverage` block on both responses says when a window asks for more than is kept.
## Evaluation: head-to-head ratings

The eval family (hivecommons/hive#22316) answers "which configuration does
better ON THE SAME TASK". An operator enqueues issues as eval entries
(`POST /api/contribute/eval/tasks`); opted-in relays run them sandboxed (no
push, no PR, no comment - see docs/contribute-eval.md) and return an
`eval_result`. Results live in a separate `eval-runs.jsonl` and are scored:

- Pairwise, per eval entry, for each pair of configurations that ran it:
  the result whose tests pass beats the one whose tests fail; a missing
  test report is a tie on that criterion; then similarity to the merged fix
  (mean of changed-file Jaccard and changed-line overlap), where a
  difference below 0.05 is a tie.
- Bradley-Terry ratings over those pairwise outcomes: MM iteration, ties as
  half a win each, strengths normalized to a mean of 100. Bradley-Terry,
  not Elo, because it is order-independent.
- 95% intervals from 200 bootstrap resamples over EVAL ENTRIES (cluster
  bootstrap - within-entry dependence stays intact), with a fixed seed so
  served numbers are reproducible.
- Configurations with fewer than 5 compared pairs are listed but unrated.

`GET /api/contribute/eval/ratings` and
`GET /api/contribute/eval-head-to-head?window=` serve the same rows from
the same aggregation path: per model x effort x run configuration (the same
`RunConfig` identity production stats use), the rating, interval, wins,
ties, losses, eval count and pair count, plus a `source: "eval"` marker.
The two boxes that show them - the Operations page card and the governor
panel tile - appear only while `hub.contribute_eval_enabled` is on; with
evaluation mode off neither box renders or requests its results.

The optional blinded LLM-judge comparison (#22359) adds a separate "judge
score" column; see docs/contribute-eval.md. It never enters the rating.

## Reading the two together

Production stats measure shipping under real conditions - task mix,
harness, timing and all. Eval ratings measure raw problem-solving on pinned
trees with the sandbox removing everything else. A model can lead one and
trail the other; that difference is the signal the eval mode exists to
surface (#22313/#22314).
