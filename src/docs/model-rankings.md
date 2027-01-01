# Model rankings

How Most effective models (Operations on `/contribute`) and PRs by model
(Governor) rank models. Both pages read the same aggregation, so a model's
score, sample and columns are identical on each. This file is the reference
behind each page's "How rankings work" link.

## The Baseline line

Governor > PRs by model shows a line like this under its title:

    Baseline: first pass 76% · effectiveness 0.679 (comparisons per repo)

It says how this hive's models do on average in the chosen window, all models
counted together. Use it as the yardstick for the rows below it.

- **First pass** is the share of merged PRs that nobody had to fix after they
  were ready for review. 76% means that about three of every four merged PRs
  went in without a fix.
- **Effectiveness** starts from first pass and takes something off for runs
  that failed, runs that gave up without a PR, and rework runs that missed a
  fix. It goes from 0 to 1, and higher is better. Each kind of run counts only
  once there are at least 10 runs to judge it on.
- **Comparisons per repo** means that each model is judged against the other
  models in the repos it worked in, because some repos are stricter than
  others. The numbers on this line are for the whole hive.
- **Unavailable** means that there is too little data for a baseline yet, or
  that too little of the work succeeded. No model is Good until there is one.

**Example.** 76 of 100 merged PRs needed no fix: 0.76. Of 200 runs, 10 failed,
so 0.95 did not. 12 gave up without a PR, so 0.94 did not. Effectiveness is
0.76 × 0.95 × 0.94 = 0.679.

No single value is good or bad by itself. What matters is whether a model is
clearly above or below it, which the next section explains.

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
on the window and on whose work is counted (`filter=all|hive|contributor`, and
`agent=<name>` with `hive`; see "Whose work" in the repository's
`docs/model-rankings.md`): the summary ignores `sort`, `failures`, `rank_by`,
`half_life` and the sample overrides, and uses the hive's saved minimum
sample and model-attributable failures.

The rule:

- **Baseline.** The hive's pooled effectiveness over every attributed row in
  the window: first-pass merges / merged PRs x (1 - task failures /
  model-attributable runs) x (1 - nothing-to-ship runs / those runs) x
  (1 - rework runs that missed a fix / rework runs that pushed or missed a
  fix, #24302; see [what a miss is](#runs-that-opened-no-pr-and-rework-runs-24302)). It is served as `baseline`. A row with no recorded runs
  (hive-agent PRs) is compared with `baseline_first_pass`, the first-pass
  factor alone, because its own score has no run factors.
- **Per-repo baseline and one contributor (#24043).** Each row is compared
  with the pool of the repos it worked in, weighted by its own share of PRs
  in each (`baseline_scope: "repo"`, the row's `baseline_interval`). A row
  resting on one contributor, or mostly on one, says so in its reason and is
  never Good. `contributor_comparison` puts each contributor's models side
  by side. The full rule is in the repository's `docs/model-rankings.md`.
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
- **Confidence.** The row's interval puts every rate at its 95% Wilson
  bound. The low end is the pessimistic score used for ranking (lower bound
  of first pass, upper bounds of the failure, nothing-to-ship and rework
  no-push rates); the high end swaps every bound. It is served as
  `score_interval`.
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
- **Good:** the whole interval is above the baseline. **Poor:** the whole
  interval is below it. **Mixed:** the interval includes the baseline (an
  end exactly on the baseline is Mixed).
- **Not enough data:** fewer merged PRs than
  `dashboard.effective_models.min_merged_prs` (default 5), fewer runs than
  `min_runs` when one is set, or no model recorded. Such a row is never Good
  or Poor, and its reason says how many more it needs.

Rows are grouped Good, Mixed, Poor, Not enough data, and within a group by
the low end of the interval. Each row carries a one-line `reason` in plain
words (merge rate, first-pass rate, the split of its runs when at least a
quarter of runs failed or gave up or a rework run missed a fix (see
below), and the typical time to merge) and at most five numbers: merged
PRs, merge rate (merged over merged + closed unmerged), first-pass rate,
median time to merge and cost per merged PR. `columns`
lists only the numbers some row has data for in the window; the dashboard
hides the rest instead of showing a dash on every row.

## The score on each model

In Governor > PRs by model and in Operations > Most effective models, every
judged model (Good, Mixed or Poor) shows a line like this under its verdict:

    Score 0.51–0.63 · this model's bar for Good: 0.44 (based on how the
    other models did in the repos it worked in)

- **Score** is the model's first-pass rate times its merge rate, lowered by
  runs that failed, runs that gave up without a PR, and rework runs that missed
  a fix. It goes from 0 to 1, and higher is better.
- **Why it is a range.** The score is an estimate from a limited number of PRs
  and runs. The more there are, the narrower the range.
- **This model's bar for Good** is the low end of the other models' own range,
  so a cautious figure is compared with a cautious figure. It counts their
  rates over as many PRs and runs as all models have together, so that a model
  is not Good only because it has more PRs. When the other models have too
  little data, it includes this model's own.
- **"The repos it worked in"** are the repos this model opened PRs in. Some
  repos are stricter than others, and when the other models have enough data,
  a model's own work is left out of its bar, so each model has its own bar —
  do not use bars to rank models.
- **The baseline in the card's header is a different number.** It is the plain
  average of all models in the whole hive, without the merge rate. Do not
  compare a model's score with it.

A model can be above its bar and still be Mixed when most of its PRs come
from one person. The line above the score says so.

## Runs that opened no PR, and rework runs (#24302)

A completed run with no verified pull request is classified by its verdict.
A run that gave up (`idle`, no verdict, or a PR that did not verify) counts
against the model, in `nothing_to_ship_runs`. A run that found nothing to do,
asked a person, was blocked or flagged a wrong base is reported on its own
count (`no_work_needed_runs`, `needs_decision_runs`, `blocked_runs`,
`wrong_base_runs`) and not charged. Rework (fix-pr) runs are counted
too (`rework_runs`, `rework_pushed_runs`, `rework_no_push_runs`), and one that
missed a fix is charged by its own factor. The full rule, including how a
push is recorded, is in the repository's `docs/model-rankings.md`.

A rework run that pushed nothing counts in `rework_no_push_runs` only when it
missed a fix: the next rework run of the same pull request, by anyone, pushed
one within 24 hours. In every other case nothing shows that a fix was needed
(the checks already passed, the failure was on the base branch, a person had to
act), so the run counts in `rework_runs` only and the rework
factor leaves it out.

## Model spellings: one model, one row

A model's evidence is counted under one canonical id. On top of case and
provider prefixes, the folds also drop a trailing full stop (`gpt-6.2-sol.`
is `gpt-6.2-sol`) and a trailing quantization or file-format suffix, so
`ornith-1.5-35b-a3b-gguf-q6-k`, `ornith-1.5-35b-a3b-gguf` and a hand-truncated
`ornith-1.5-35b-a3b-g6-k` are one model for ranking. A spelling that instead
dropped a parameter-count segment of the id itself (`ornith-1.5-35b`, missing
`a3b`) is not folded — the segment may be architecture — but when a stronger
row already carries the fuller name, the weaker row shows
`probable_duplicate_of` naming it and is not ranked or judged separately; its
counts stay its own, so nothing is merged on a guess. Only parameter counts
(`35b`, `1.5b`, `a3b`) count as a dropped segment: `gpt-6.2-sol` and
`gpt-6.2-sol-pro` are different models and are ranked separately.

## Router aliases an owner has confirmed

A contributor who works through a router or proxy may report only an alias.
Without a recorded real model, those runs stay in **model not recorded**. An
owner who knows which model the alias serves can say so in Settings >
Dashboard, through the admin MCP operation `dashboard.effective_models`, or in
the config file:

    dashboard:
      effective_models:
        router_aliases:
          team/glm: glm-5.3

Every run and PR recorded under that alias, old and new, then counts for that
model in both ranking views. A model the relay did record always wins, and the
stored history is not changed: remove the line and the rows go back. An alias
has one model for all time, so do not list one that has served several models.

## The score

A model row's score is the Wilson 95% lower bound of its first-pass merge
rate (nobody had to fix it after it was ready for review, see below), multiplied by one minus
the upper Wilson bound of its failure rate and one minus the upper bound of
its nothing-to-ship rate (completed runs that gave up or named the wrong
branch: no pull request and no conclusion, see below), and by one minus the
lower bound of its rework no-push rate (fix-pr runs that missed a fix, over
fix-pr runs that pushed or missed one, with the push confirmed by the hub
against GitHub). The rework factor applies only from 10 such runs; below that
it is left out, and from there it charges the lower bound because a later push
does not prove that the earlier run could have made it. Wilson bounds are pessimistic on
purpose: a perfect record over a handful of PRs or runs scores below a
near-perfect record over many, and the bounds use the same 95% confidence
level everywhere.

A pull request passed on the first try when nobody had to fix it after it was
ready for review: no review asked for changes, and no commit was written
between that moment and the merge. Work done while it was a draft, merges from
the base branch and the changelog commits of github-actions do not count.
Pull requests of the last 30 days that were measured before this rule are
checked again in the background, a few per pass.

Failure attribution changes which failures enter the failure factor. In the
default `model` mode only task failures the model earned are charged;
environment failures (quota, login) and unclassified failures move to the
setup reliability column. `?failures=all` restores charging every recorded
failure.

Rows under the minimum sample (`dashboard.effective_models.min_merged_prs`,
default 5 merged PRs, plus the optional `min_runs`) are listed under "Not
enough data yet" instead of ranked, and `?sample_basis=runs` can gate on
recorded runs instead.

## Composite formulas: `?rank_by=`

`rank_by` picks what the score is compared on (#22335). Both
`/api/contribute/effective-models` and `/api/governor/pr-models` accept it,
echo it as `rank_by`, and keep the choice in the page URL on both cards.

- `success` (default) is the score above, unchanged.
- `quality` multiplies the score by (1 - WilsonHigh(maintainer-edit rate))
  and (1 - WilsonHigh(14-day revert rate)), over each rate's known samples.
  A rate with no sample is neutral (its factor is 1), never a perfect 0%.
  Maintainer edits are commits a human other than the PR author pushed to the
  PR before merge; bot and agent commits are ignored. The revert rate is
  defined below.
- `cost` divides the score by tokens per merged PR: the row's total
  relay-reported token usage over its merged PRs. Token usage is only known
  when a relay reported per-role usage for the run, so a row with unknown
  usage stays in the insufficient list for this mode rather than reading as
  free. Rows report `token_usage` with executor, prewalk and advisor tokens
  separated, and `tokens_per_merged_pr` (null when unknown, never 0).

## Recency weighting: `?half_life=`

Optional half-life weighting (#22346) so an improved model or harness version
is not held back by old runs. When set (for example `7d` or `14d`), each
merged PR and each run contributes weight `0.5^(age/half_life)` to the counts
behind the score, and the Wilson bounds read the weighted sums as the
effective sample size, so weighting cannot inflate confidence: an old perfect
record shrinks toward half a sample per half-life instead of out-ranking a
smaller fresh one.

Weighting is off by default; without `half_life` every count and score is
unchanged. The saved default lives at
`dashboard.effective_models.half_life_days` (0 keeps weighting off), and the
`?half_life=0` query value turns it off explicitly for one request. The
half-life composes with the window selector. Rows also carry
`model_versions`, the distinct provider-reported model versions the relay's
transcript detection exposed, as information only; rows are never split by
version.

## The 14-day revert rate

`reverted_14d` and `revert_rate_14d` (#22348) count merged PRs that were
reverted within 14 days of their merge. A revert is another PR in the hive's
attributed list whose body references the original ("Reverts #N" or "Reverts
owner/repo#N") or whose title is GitHub's `Revert "<original title>"` form.
Merged PRs younger than 14 days stay out of the denominator, so a recent PR
cannot look clean by default: its revert window has not closed yet
(`revert_eligible_14d` is the sample behind the rate). Only PR data the hive
already fetches is used: direct-to-main revert commits and follow-up bug
issues are a noted limit, not a zero.

## Split rows: `?group_by=`

`group_by=model` (default) is the model-only rollup: one row per canonical
model, mixing every run configuration. `group_by=model_effort_config` (#22318)
splits Ranked and Insufficient into one row per model, reasoning effort and
run configuration, each row carrying its `effort`, `config_id` and a full
`configuration` label naming the executor, prewalk planner and advisor with
their efforts. Records with no run configuration land in an explicit
"configuration unknown" bucket and are never merged into solo. Totals
reconcile between the split and collapsed views (every PR and run is counted
once under the same rules), and the min-sample threshold applies per split
row. On `/api/governor/pr-models` the split view is served as `split_rows`.

## Prewalk and advisor by executor

`executor_comparison` on `/api/contribute/effective-models` (and the same
rows as `config_comparison` on `/api/governor/pr-models`, plus
`config_comparison` in the split view) compares each executor model's run
configurations side by side (#22356): solo, +prewalk, +advisor and both, each
with its PR count, merge rate with a Wilson interval, average review rounds,
run count and tokens per merged PR. Each assisted row carries the delta
against its executor's solo configuration (merge-rate and review-round
differences, and the token ratio) only when both sides meet the min-sample
threshold; otherwise the cell reads "not enough data". Legacy or unknown
configurations are listed but never used as the solo baseline, so the delta
always measures assistance against an unassisted run of the same executor.

## Evidence, difficulty and tiers

Beyond the raw score, rows carry evidence breadth (distinct contributors,
repos and run configurations behind them, with single-setup flags above a
concentration threshold), a difficulty mix (merged PRs as easy / medium /
hard / unknown) and an adjusted score that scales for how hard the row's mix
was, plus `sort=adjusted` to order by it. Ranked rows are grouped into tiers
whose score intervals overlap the tier leader's; differences within a tier
are not statistically significant.

An issue with at least 20 lines of program code in fenced blocks is graded
`code_given`: the worker mostly copies the code, so the result says little about
the model. `issue_quality_mix` counts these issues apart from `specified`,
`partial` and `bare`, and `first_pass_by_issue_quality` counts the ones that
passed on the first try. The grade is recorded when the work is handed out, so
older pull requests keep the grade they had.