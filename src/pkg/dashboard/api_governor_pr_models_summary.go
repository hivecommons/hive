package dashboard

import (
	"fmt"
	"math"
	"net/url"
	"slices"
	"sort"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/modelfamily"
)

// PRs by model verdict summary (hivecommons/hive#22628).
//
// The summary answers one operator question: which models are doing good
// work on this hive and which are not. Each canonical model is one row with
// a verdict, a one-line reason and at most five numbers; its harnesses,
// efforts and setups are an unranked breakdown inside the row (#24297).
// It is computed once on the server and served by
// GET /api/governor/pr-models?view=summary, by
// GET /api/contribute/effective-models?view=summary (Operations → Most
// effective models) and through MCP pr_models_read with view=summary, so the
// three surfaces always show the same verdicts, reasons and numbers.
//
// The summary depends on the window and on whose work is counted (?filter=
// and ?agent=, model_stats_source.go) only: it ignores every ranking knob of
// the detailed view (sort, failures, rank_by, half_life, min_sample, ...)
// and uses the hive's saved minimum sample and model-attributable failures.
//
// The verdict rule (documented in docs/model-rankings.md):
//
//   - Baseline: the hive's pooled effectiveness over every attributed row in
//     the window: first-pass merges / merged PRs x merged / decided PRs x
//     (1 - task failures / model-attributable runs) x (1 - nothing-to-ship
//     runs / those runs). A row with no recorded runs is compared with the
//     first-pass and merge factors of the baseline only, as its own score has
//     no run factors. When the PRs are known (every served summary), the
//     first-pass and merge factors are taken per repo instead: each row is
//     compared with the pool of the repos it worked in, weighted by its own
//     share of PRs in each (#24043, see prModelSummaryFacts.rowBaseline).
//     A row's own PRs and runs are left out of the baseline it is compared
//     with (see prModelSummaryCounts.withoutRow); the served hive-wide
//     baseline counts every model.
//   - Concentration: a row whose PRs come from one contributor, or more than
//     the concentration threshold from one, says so in its reason and is
//     never Good (an interval above the baseline reads Mixed) (#24043).
//   - Interval: the row's effectiveness interval, every rate at its 95%
//     Wilson bound: the low end is the existing pessimistic score (lower
//     bounds of first pass and merge rate, upper bounds of the failure and
//     nothing-to-ship rates), the high end swaps every bound. The baseline's
//     own interval is built the same way from the pooled counts.
//   - Good: the row's whole interval is above the baseline interval's low
//     bound. Poor: the row's whole interval is below that low bound. Mixed:
//     otherwise. Comparing low bound with low bound, not with the baseline's
//     point estimate, keeps a row that is better on every component from
//     reading Mixed only because its own sample is smaller.
//   - Not enough data: below the hive's minimum sample, or no model recorded.
//     Such a row is never Good or Poor.
//   - Small denominators (#24701): a run factor is left out until its
//     denominator reaches prModelSummaryMinRateDenominator, in the row and
//     in the baseline alike (a row is compared with a baseline built from
//     the same factors). A baseline whose low bound is still 0 is
//     unavailable: no row is Good against it.

const (
	prModelsViewSummary = "summary"

	prModelVerdictGood         = "good"
	prModelVerdictMixed        = "mixed"
	prModelVerdictPoor         = "poor"
	prModelVerdictInsufficient = "not_enough_data"

	prModelSummaryColMergedPRs   = "merged_prs"
	prModelSummaryColMergeRate   = "merge_rate"
	prModelSummaryColFirstPass   = "first_pass_rate"
	prModelSummaryColTimeToMerge = "time_to_merge"
	prModelSummaryColCost        = "cost_per_merged_pr"

	// prModelSummaryRunConcern is the run-rate share above which a reason
	// names failed or empty runs: a quarter of runs is worth saying.
	prModelSummaryRunConcern = 0.25

	// prModelSummaryMinRateDenominator is the fewest runs (for the failure
	// and nothing-to-ship factors) or rework runs that pushed or missed a fix
	// (for the rework factor) a rate factor needs before it enters a score or the
	// baseline. Below it the factor is left out: one rework run that pushed
	// nothing made the pooled rework factor 0 and zeroed the baseline, so
	// every row read Good and none could read Poor (#24701).
	prModelSummaryMinRateDenominator = 10
)

// prModelVerdictOrder sorts the groups best first.
var prModelVerdictOrder = map[string]int{
	prModelVerdictGood: 0, prModelVerdictMixed: 1, prModelVerdictPoor: 2, prModelVerdictInsufficient: 3,
}

// prModelVerdictRule is the rule the summary applies, in plain words, served
// with every summary so an operator or agent can read why a row got its
// verdict.
const prModelVerdictRule = "Each model (every harness, effort and setup that ran it, counted together) is compared with this hive's baseline: the pooled first-pass merge rate times the pooled merge rate over decided PRs times the share of runs that did not fail or ship nothing, over every attributed PR and run in the window. A row is compared with the other models only: its own PRs and runs are left out of its baseline, unless the others have fewer than 10 of them or their low bound is 0. The baseline shown in the header counts every model. The first-pass and merge rates are taken per repo: a row is compared with the PRs of the repos it worked in, weighted by its own share of PRs in each, so a model used mostly in a strict repo is not judged against lenient ones. Both the row and the baseline put every rate at its 95% Wilson bound; the verdict compares the row's low bound with the baseline's low bound, not its point estimate. Good: the row's whole interval is above that baseline low bound, also when the other models' rates are counted over as many PRs and runs as all models have together, so a larger sample alone is not Good. Poor: the row's whole interval is below it. Mixed: otherwise. A row that rests on one contributor (or mostly on one) says so and is never Good: it mostly measures that contributor. Not enough data: fewer merged PRs (or runs) than the hive's minimum sample, or no model recorded (every unknown or placeholder model is one \"model not recorded\" line); such a row is never Good or Poor. Rows without recorded runs are compared with the first-pass and merge factors of the baseline only. A run factor (failures and nothing to ship, or rework runs that missed a fix) is left out of a row and of its baseline until it rests on at least 10 runs (for the rework factor, rework runs that pushed or missed a fix), so one run cannot zero the baseline. A rework run missed a fix when it pushed nothing and the next rework run of the same PR, by anyone, pushed one within 24 hours; any other rework run that pushed nothing is not charged and not counted toward the 10. While the baseline's low bound is 0 it is unavailable and no row is Good."

type governorPRModelsSummary struct {
	Window string `json:"window"`
	View   string `json:"view"`
	modelStatsSource
	// Rule is the verdict rule in plain words.
	Rule string `json:"rule"`
	// Baseline is the hive's pooled effectiveness; BaselineFirstPass is its
	// first-pass factor alone, the baseline for rows with no recorded runs.
	// Both are point estimates kept for display. The verdict compares a row's
	// low bound with the low bound of the matching baseline interval, so a
	// small row sample cannot read Mixed only because its low bound sits below
	// the baseline's point estimate.
	Baseline          float64 `json:"baseline"`
	BaselineFirstPass float64 `json:"baseline_first_pass"`
	// BaselineInterval is the pooled interval over every rate, including the
	// merge rate over decided PRs; BaselineFirstPassInterval leaves the run
	// factors out, matching rows with no recorded runs.
	BaselineInterval          []float64 `json:"baseline_interval,omitempty"`
	BaselineFirstPassInterval []float64 `json:"baseline_first_pass_interval,omitempty"`
	// BaselineScope is "repo" when each row was compared with the pool of
	// the repos it worked in (its own baseline_interval), "pooled" when
	// every row was compared with the hive-wide baseline above (#24043).
	BaselineScope string `json:"baseline_scope"`
	// BaselineCounts are the pooled counts the baseline rests on, so a low
	// or zero baseline can be explained from the payload (#24701).
	BaselineCounts governorPRModelSummaryBaselineCounts `json:"baseline_counts"`
	// BaselineUnavailable is set when the hive-wide baseline interval's low
	// bound is 0: nothing can be judged better than it, so no row is Good.
	BaselineUnavailable bool `json:"baseline_unavailable,omitempty"`
	// ConcentrationThreshold is the top-contributor share above which a row
	// is concentrated; ContributorComparison puts each contributor's models
	// side by side for every contributor who used more than one (#24043).
	ConcentrationThreshold float64                                `json:"concentration_threshold"`
	ContributorComparison  []governorPRModelContributorComparison `json:"contributor_comparison"`
	MinMergedPRs           int                                    `json:"min_merged_prs"`
	MinRuns                int                                    `json:"min_runs,omitempty"`
	Total                  int                                    `json:"total"`
	// Columns lists the summary numbers that have data in the window, in
	// display order; a column no row has data for is left out.
	Columns []string `json:"columns"`
	// Counts is the number of rows per verdict.
	Counts map[string]int              `json:"counts"`
	Rows   []governorPRModelSummaryRow `json:"rows"`
}

// governorPRModelSummaryBaselineCounts are the pooled counts behind the
// baseline. A run factor whose denominator (runs, or rework_known) is below
// min_rate_denominator is left out of the baseline and of every row.
type governorPRModelSummaryBaselineCounts struct {
	Merged             int `json:"merged"`
	FirstPass          int `json:"first_pass"`
	Closed             int `json:"closed"`
	Runs               int `json:"runs"`
	Failed             int `json:"failed"`
	Empty              int `json:"empty"`
	ReworkKnown        int `json:"rework_known"`
	ReworkNoPush       int `json:"rework_no_push"`
	MinRateDenominator int `json:"min_rate_denominator"`
}

type governorPRModelSummaryRow struct {
	Model string `json:"model"`
	// Heading is the bold one-line name of the row: the canonical model
	// (one row per model, #24297), or "model not recorded" for the line
	// every placeholder model folds into. Setup stays the pill: the one
	// setup the model ran under, or how many.
	Heading string `json:"heading"`
	// CLI lists the CLIs behind the row, comma-joined; Effort and
	// EffortLabel are the configurations' effort when they share one, else
	// "mixed" and how many; ConfigID is empty, and Configuration names the
	// one configuration or how many (see Breakdown).
	CLI            string   `json:"cli,omitempty"`
	ModelSpellings []string `json:"model_spellings,omitempty"`
	Effort         string   `json:"effort"`
	EffortLabel    string   `json:"effort_label"`
	InferredRuns   int      `json:"inferred_runs,omitempty"`
	UnknownRuns    int      `json:"unknown_runs,omitempty"`
	// ProbableDuplicateOf names the stronger model this row's model reads
	// as a dropped-segment spelling of (#24041); such rows are judged
	// "Not enough data", never Good/Mixed/Poor on their own.
	ProbableDuplicateOf string `json:"probable_duplicate_of,omitempty"`
	Setup               string `json:"setup"`
	ConfigID            string `json:"config_id"`
	Configuration       string `json:"configuration"`
	Legacy              bool   `json:"legacy,omitempty"`
	Verdict             string `json:"verdict"`
	// VerdictWhy is the rule that decided Verdict, in plain words and
	// with the numbers it compared (#24950); Reason summarises the row's
	// numbers.
	VerdictWhy governorPRModelVerdictWhy `json:"verdict_why"`
	Reason     string                    `json:"reason"`
	// Numbers is Reason without the leading clauses VerdictWhy.Short
	// already says; empty on a row that is not judged.
	Numbers   string `json:"numbers,omitempty"`
	PRs       int    `json:"prs"`
	MergedPRs int    `json:"merged_prs"`
	// DecidedPRs is merged + closed unmerged, the denominator of MergeRate
	// and MergeRate's reason. It is rendered beside the rate because the
	// detail bar divides by PRs (which also counts open PRs), so an operator
	// needs both counts to reconcile the two views.
	DecidedPRs int `json:"decided_prs,omitempty"`
	// MergeRate is merged over decided (merged + closed unmerged) PRs;
	// omitted when none was decided.
	MergeRate     *float64 `json:"merge_rate,omitempty"`
	FirstPassRate *float64 `json:"first_pass_rate,omitempty"`
	// MedianTimeToMergeMinutes is omitted when no merged PR had a time.
	MedianTimeToMergeMinutes *int `json:"median_time_to_merge_minutes,omitempty"`
	// CostPerMergedPRUSD is omitted unless known.
	CostPerMergedPRUSD *float64 `json:"cost_per_merged_pr_usd,omitempty"`
	Runs               int      `json:"runs"`
	// ScoreInterval is [low, high], the interval the verdict compares with
	// the baseline; omitted for a row with no merged PR.
	ScoreInterval []float64 `json:"score_interval,omitempty"`
	// BaselineInterval is the baseline interval this row was compared with:
	// the per-repo one under baseline_scope "repo" (#24043), without the
	// row's own PRs and runs.
	BaselineInterval []float64 `json:"baseline_interval,omitempty"`
	// BaselineFirstPassInterval is the Wilson interval for first-pass merges
	// over merged PRs in this row's repo mix. It is omitted without repo
	// evidence and is independent of the effectiveness verdict.
	BaselineFirstPassInterval []float64 `json:"baseline_first_pass_interval,omitempty"`
	// Contributors is the number of distinct contributors behind the row's
	// PRs and TopContributorShare the largest one's share; Concentrated is
	// set when one contributor, or a share above the threshold, produced it
	// (#24043). Usernames are never returned.
	Contributors        int     `json:"contributors,omitempty"`
	TopContributorShare float64 `json:"top_contributor_share,omitempty"`
	Concentrated        bool    `json:"concentrated,omitempty"`
	// Breakdown lists the harness / effort / setup configurations whose PRs
	// the row counts, PRs descending, each with its PRs and merge rate and
	// no verdict of its own (#24297). Their PRs sum to the row's.
	Breakdown []governorPRModelSummarySetup `json:"breakdown"`
}

// prModelSummarySetup is the operator-facing setup name of a run
// configuration mode.
func prModelSummarySetup(mode string, legacy bool) string {
	switch strings.ToLower(strings.TrimSpace(mode)) {
	case "solo":
		return "solo"
	case "prewalk":
		return "prewalk"
	case "advisor":
		return "advisor"
	case "prewalk+advisor":
		return "prewalk + advisor"
	case runModeUnreported:
		// The relay did not report prewalk/advisor (#22873): not solo, and
		// not a setting Hive checked and could not determine.
		return "roles not reported"
	}
	if legacy {
		return "legacy / unknown"
	}
	return "unknown"
}

// prModelSummaryCounts are the raw counts one row's verdict rests on, under
// model-attributable failures.
type prModelSummaryCounts struct {
	merged, firstPass   int
	closed              int
	runs, failed, empty int
	// The run split (#24302): verified PR runs and the no-PR runs that
	// concluded something (none is charged), and the rework runs that pushed
	// or missed a fix with those that missed one (charged by their own factor).
	verified, noWork, decision, blocked, wrongBase int
	reworkKnown, reworkNoPush                      int
}

func prModelSummaryCountsFor(eff *governorPRModelEffectiveness, merged, firstPass, closed int) prModelSummaryCounts {
	c := prModelSummaryCounts{merged: merged, firstPass: firstPass, closed: closed}
	if eff == nil {
		return c
	}
	c.runs = max(0, eff.RunCount-eff.UnspecifiedFailedRuns)
	c.failed = eff.TaskFailedRuns
	c.empty = int(math.Round(eff.NothingToShipRate * float64(eff.NothingToShipRateN)))
	c.verified = eff.VerifiedPRRuns
	c.noWork, c.decision = eff.NoWorkNeededRuns, eff.NeedsDecisionRuns
	c.blocked, c.wrongBase = eff.BlockedRuns, eff.WrongBaseRuns
	c.reworkKnown = eff.ReworkPushedRuns + eff.ReworkNoPushRuns
	c.reworkNoPush = eff.ReworkNoPushRuns
	return c
}

// hasRunFactors reports whether the failure and nothing-to-ship factors
// rest on enough runs to enter the score (#24701).
func (c prModelSummaryCounts) hasRunFactors() bool {
	return c.runs >= prModelSummaryMinRateDenominator
}

// hasReworkFactor reports whether the rework no-push factor rests on enough
// rework runs that pushed or missed a fix to enter the score (#24701).
func (c prModelSummaryCounts) hasReworkFactor() bool {
	return c.reworkKnown >= prModelSummaryMinRateDenominator
}

// like returns the baseline counts c with every run factor the row leaves
// out also left out, so the row is compared with a baseline built from the
// same factors as its own score.
func (c prModelSummaryCounts) like(row prModelSummaryCounts) prModelSummaryCounts {
	if !row.hasRunFactors() {
		c.runs, c.failed, c.empty = 0, 0, 0
	}
	if !row.hasReworkFactor() {
		c.reworkKnown, c.reworkNoPush = 0, 0
	}
	return c
}

// point is the point estimate of the effectiveness without the merge rate:
// first pass times the run factors that rest on enough runs.
func (c prModelSummaryCounts) point() float64 {
	if c.merged == 0 {
		return 0
	}
	v := float64(c.firstPass) / float64(c.merged)
	if c.hasRunFactors() {
		v *= math.Max(0, 1-float64(c.failed)/float64(c.runs)) * math.Max(0, 1-float64(c.empty)/float64(c.runs))
	}
	if c.hasReworkFactor() {
		v *= math.Max(0, 1-float64(c.reworkNoPush)/float64(c.reworkKnown))
	}
	return v
}

// interval is the row's effectiveness interval at the 95% Wilson bounds.
// The first-pass term is multiplied by the merge rate over decided PRs:
// without it a model could merge 17% of the PRs it decides, do well on those
// few, and read Good however many PRs it rejected.
func (c prModelSummaryCounts) interval() (low, high float64, ok bool) {
	fpLow, fpHigh, ok := wilsonInterval(c.firstPass, c.merged)
	if !ok {
		return 0, 0, false
	}
	mergeLow, mergeHigh, ok := wilsonInterval(c.merged, c.merged+c.closed)
	if !ok {
		return 0, 0, false
	}
	low, high = fpLow*mergeLow, fpHigh*mergeHigh
	// A run factor is left out until its denominator reaches
	// prModelSummaryMinRateDenominator (#24701): with one run the Wilson
	// upper bound of its rate is near 1, which zeroes the low end.
	if c.hasRunFactors() {
		failLow, failHigh, _ := wilsonInterval(c.failed, c.runs)
		emptyLow, emptyHigh, _ := wilsonInterval(c.empty, c.runs)
		low *= math.Max(0, 1-failHigh) * math.Max(0, 1-emptyHigh)
		high *= math.Max(0, 1-failLow) * math.Max(0, 1-emptyLow)
	}
	// Rework runs that missed a fix (#24302), over those that pushed or
	// missed one.
	if c.hasReworkFactor() {
		rLow, rHigh, _ := wilsonInterval(c.reworkNoPush, c.reworkKnown)
		low *= math.Max(0, 1-rHigh)
		high *= math.Max(0, 1-rLow)
	}
	return low, high, true
}

// firstPassInterval is the interval of the first-pass and merge factors
// alone, the baseline for rows with no recorded runs.
func (c prModelSummaryCounts) firstPassInterval() (low, high float64, ok bool) {
	c.runs, c.failed, c.empty = 0, 0, 0
	c.reworkKnown, c.reworkNoPush = 0, 0
	return c.interval()
}

// withoutRow is the pool c less one row's own counts: the other models'
// evidence, which a row is compared with so that it is not measured against
// itself. A rate the other models have fewer than
// prModelSummaryMinRateDenominator of keeps the whole pool's counts, because
// too few PRs or runs make no baseline.
func (c prModelSummaryCounts) withoutRow(row prModelSummaryCounts) prModelSummaryCounts {
	out := c
	if c.merged-row.merged >= prModelSummaryMinRateDenominator {
		out.merged, out.firstPass, out.closed = c.merged-row.merged, c.firstPass-row.firstPass, c.closed-row.closed
	}
	if c.runs-row.runs >= prModelSummaryMinRateDenominator {
		out.runs, out.failed, out.empty = c.runs-row.runs, c.failed-row.failed, c.empty-row.empty
	}
	if c.reworkKnown-row.reworkKnown >= prModelSummaryMinRateDenominator {
		out.reworkKnown, out.reworkNoPush = c.reworkKnown-row.reworkKnown, c.reworkNoPush-row.reworkNoPush
	}
	return out
}

// atSizeOf is c with the same rates over whole's larger counts. The low end of
// a 95% range rises with the sample alone, so a row with more PRs than all
// other models together would beat their low end at equal rates. Good is
// therefore judged against the other models' rates at the whole pool's size.
func (c prModelSummaryCounts) atSizeOf(whole prModelSummaryCounts) prModelSummaryCounts {
	scale := func(x, n, to int) int {
		return int(math.Round(float64(x) * float64(to) / float64(n)))
	}
	out := c
	if n, to := c.merged+c.closed, whole.merged+whole.closed; c.merged > 0 && to > n {
		out.merged = scale(c.merged, n, to)
		out.closed = to - out.merged
		out.firstPass = scale(c.firstPass, c.merged, out.merged)
	}
	if c.runs > 0 && whole.runs > c.runs {
		out.runs, out.failed, out.empty = whole.runs, scale(c.failed, c.runs, whole.runs), scale(c.empty, c.runs, whole.runs)
	}
	if c.reworkKnown > 0 && whole.reworkKnown > c.reworkKnown {
		out.reworkKnown, out.reworkNoPush = whole.reworkKnown, scale(c.reworkNoPush, c.reworkKnown, whole.reworkKnown)
	}
	return out
}

// prModelVerdictFor applies the verdict rule to one eligible row against the
// low bound of the baseline's own interval.
func prModelVerdictFor(low, high, baselineLow float64) string {
	switch {
	case low > baselineLow:
		return prModelVerdictGood
	case high < baselineLow:
		return prModelVerdictPoor
	default:
		return prModelVerdictMixed
	}
}

// buildGovernorPRModelsSummary derives the verdict summary from a PRs-by-model
// response whose configurations were scored under sample (the hive's default
// sample rule and model-attributable failures).
func buildGovernorPRModelsSummary(resp governorPRModelsResponse, sample effectiveModelsSample) governorPRModelsSummary {
	return buildGovernorPRModelsSummaryFacts(resp, nil, sample)
}

// buildGovernorPRModelsSummaryFacts is buildGovernorPRModelsSummary with the
// repo and contributor facts of the PRs behind resp (#24043). With nil facts
// every row is compared with the pooled baseline and no row is flagged as
// concentrated.
func buildGovernorPRModelsSummaryFacts(resp governorPRModelsResponse, facts *prModelSummaryFacts, sample effectiveModelsSample) governorPRModelsSummary {
	sample = sample.normalized()
	threshold := effectiveModelsConcentration()
	out := governorPRModelsSummary{
		Window: resp.Window, View: prModelsViewSummary, Rule: prModelVerdictRule,
		MinMergedPRs: sample.MinMergedPRs, MinRuns: sample.MinRuns, Total: resp.Total,
		BaselineScope: prModelSummaryBaselinePooled, ConcentrationThreshold: threshold,
		ContributorComparison: []governorPRModelContributorComparison{},
		Counts:                map[string]int{prModelVerdictGood: 0, prModelVerdictMixed: 0, prModelVerdictPoor: 0, prModelVerdictInsufficient: 0},
		Rows:                  []governorPRModelSummaryRow{},
	}
	if facts != nil {
		out.BaselineScope = prModelSummaryBaselineRepo
		out.ContributorComparison = facts.contributorComparison()
	}
	type pending struct {
		row    governorPRModelSummaryRow
		counts prModelSummaryCounts
		ok     bool // eligible for Good / Mixed / Poor
		low    float64
		high   float64
		hasInt bool
		key    string
	}
	// One row per canonical model (#24297): every configuration of a bucket
	// (harness, effort, setup, legacy or current record) folds into it and
	// is listed, unranked, in its breakdown. Placeholder models fold into
	// one "model not recorded" line that is never judged.
	var rows []pending
	var pool prModelSummaryCounts
	var notRecorded []governorPRModelBucket
	for _, b := range resp.Buckets {
		if prModelSummaryPlaceholder(b.Model) {
			notRecorded = append(notRecorded, b)
			continue
		}
		p := prModelSummaryModelRow(b.Model, []governorPRModelBucket{b})
		pool.merged += p.counts.merged
		pool.firstPass += p.counts.firstPass
		pool.closed += p.counts.closed
		pool.runs += p.counts.runs
		pool.failed += p.counts.failed
		pool.empty += p.counts.empty
		pool.reworkKnown += p.counts.reworkKnown
		pool.reworkNoPush += p.counts.reworkNoPush
		ok := prModelSummaryMeetsSample(sample, p.counts.merged, p.runCount)
		rows = append(rows, pending{row: p.row, counts: p.counts, ok: ok, key: prModelSummaryRowKey(b.Model)})
	}
	if len(notRecorded) > 0 {
		p := prModelSummaryModelRow(modelfamily.Unknown, notRecorded)
		p.row.Heading = prModelSummaryNotRecordedHeading
		rows = append(rows, pending{row: p.row, counts: p.counts, key: prModelSummaryRowKey(modelfamily.Unknown)})
	}
	for i := range rows {
		p := &rows[i]
		if facts != nil {
			p.row.Contributors, p.row.TopContributorShare, p.row.Concentrated = facts.rows[p.key].concentration(threshold)
		}
		p.low, p.high, p.hasInt = p.counts.interval()
		if p.hasInt {
			p.row.ScoreInterval = []float64{p.low, p.high}
		}
	}
	// A model that reads as a dropped-segment spelling of a stronger one
	// (#24041) is shown as its probable duplicate, not judged separately:
	// its counts stay its own, so nothing is merged on a guess.
	evidence := probableDuplicateEvidenceOf(rows, func(p pending) probableDuplicateWeight {
		return probableDuplicateWeight{p.row.Model, p.counts.merged, p.counts.runs}
	})
	for i := range rows {
		if parent := probableDuplicateParentOf(rows[i].row.Model, evidence); parent != "" {
			rows[i].row.ProbableDuplicateOf = parent
			rows[i].ok = false
		}
	}
	// The verdict compares like with like: a row's 95% low bound against the
	// baseline's own 95% low bound, not its point estimate. A row can be
	// better on every component and still have a low bound below the pooled
	// point estimate; judging against the point made Mixed dominate.
	out.BaselineCounts = governorPRModelSummaryBaselineCounts{
		Merged: pool.merged, FirstPass: pool.firstPass, Closed: pool.closed,
		Runs: pool.runs, Failed: pool.failed, Empty: pool.empty,
		ReworkKnown: pool.reworkKnown, ReworkNoPush: pool.reworkNoPush,
		MinRateDenominator: prModelSummaryMinRateDenominator,
	}
	if pool.merged > 0 {
		out.BaselineFirstPass = float64(pool.firstPass) / float64(pool.merged)
		out.Baseline = pool.point()
		if low, high, ok := pool.interval(); ok {
			out.BaselineInterval = []float64{low, high}
			out.BaselineUnavailable = low <= 0 && len(rows) > 0
		}
		if low, high, ok := pool.firstPassInterval(); ok {
			out.BaselineFirstPassInterval = []float64{low, high}
		}
	}
	cols := map[string]bool{prModelSummaryColMergedPRs: true}
	for i := range rows {
		p := &rows[i]
		// The row's own PRs and runs are left out of its baseline. The "model
		// not recorded" line is not in the pool, so nothing is taken out.
		var own prModelSummaryCounts
		if !prModelSummaryPlaceholder(p.row.Model) {
			own = p.counts
		}
		base, whole, hasRepoBaseline := facts.rowBaseline(p.key, own, pool)
		if hasRepoBaseline && p.row.FirstPassRate != nil {
			p.row.BaselineFirstPassInterval = wilsonCI(base.firstPass, base.merged)
		}
		demoted, unavailable := false, false
		why := prModelVerdictWhyInput{sample: sample, unattributed: prModelSummaryPlaceholder(p.row.Model)}
		switch {
		case !p.ok || !p.hasInt:
			p.row.Verdict = prModelVerdictInsufficient
		default:
			// The row's own baseline: the pool of its repos when the PRs
			// are known (#24043), else the hive-wide pool, built from the
			// same factors as the row's score: a row without enough runs
			// for a run factor is compared without that factor (#24701).
			bl, bh, bok := base.like(p.counts).interval()
			if !bok || bl <= 0 {
				// The other models alone give no usable low bound.
				base = whole
				bl, bh, bok = base.like(p.counts).interval()
			}
			p.row.BaselineInterval = []float64{bl, bh}
			p.row.Verdict = prModelVerdictFor(p.low, p.high, bl)
			// Good must not come from the row's larger sample alone.
			goodLow, _, _ := base.atSizeOf(whole).like(p.counts).interval()
			if p.row.Verdict == prModelVerdictGood && p.low <= goodLow {
				p.row.Verdict, why.sampleLow = prModelVerdictMixed, goodLow
			}
			if bl > 0 {
				why.goodAbove = math.Max(bl, goodLow)
			}
			why.judged, why.raw = true, p.row.Verdict
			why.low, why.high, why.baseLow, why.baseHigh = p.low, p.high, bl, bh
			why.repoBaseline = hasRepoBaseline && bok
			// A baseline whose low bound is 0 compares nothing: a row is
			// not Good only for being above 0 (#24701).
			if bl <= 0 && p.row.Verdict == prModelVerdictGood {
				p.row.Verdict, unavailable = prModelVerdictMixed, true
			}
			// A concentrated row mostly measures one contributor: it is
			// never listed as Good (#24043).
			if p.row.Concentrated && p.row.Verdict == prModelVerdictGood {
				p.row.Verdict, demoted = prModelVerdictMixed, true
			}
		}
		why.row = p.row
		p.row.VerdictWhy = prModelVerdictWhyFor(why)
		p.row.VerdictWhy.Short = prModelVerdictShort(p.row, p.row.VerdictWhy)
		p.row.Reason = prModelSummaryReason(p.row, p.counts, sample, prModelSummaryPlaceholder(p.row.Model))
		if p.row.Verdict != prModelVerdictInsufficient {
			p.row.Numbers = p.row.Reason
		}
		if unavailable {
			p.row.Reason = "Baseline unavailable (its low bound is 0), so this model cannot be judged better than it; " + p.row.Reason
		}
		if p.row.Concentrated && p.row.Verdict != prModelVerdictInsufficient {
			note := prModelSummaryConcentrationNote(p.row.Contributors, p.row.TopContributorShare, demoted) + "; "
			p.row.Reason = note + p.row.Reason
			// Only a Mixed row's short line names the contributor.
			if !slices.Contains(p.row.VerdictWhy.Codes, prModelWhyMixedConcentrated) {
				p.row.Numbers = note + p.row.Numbers
			}
		}
		out.Counts[p.row.Verdict]++
		if p.row.MergeRate != nil {
			cols[prModelSummaryColMergeRate] = true
		}
		if p.row.FirstPassRate != nil {
			cols[prModelSummaryColFirstPass] = true
		}
		if p.row.MedianTimeToMergeMinutes != nil {
			cols[prModelSummaryColTimeToMerge] = true
		}
		if p.row.CostPerMergedPRUSD != nil {
			cols[prModelSummaryColCost] = true
		}
	}
	for _, col := range []string{prModelSummaryColMergedPRs, prModelSummaryColMergeRate, prModelSummaryColFirstPass, prModelSummaryColTimeToMerge, prModelSummaryColCost} {
		if cols[col] {
			out.Columns = append(out.Columns, col)
		}
	}
	sort.SliceStable(rows, func(i, j int) bool {
		a, b := rows[i], rows[j]
		if oa, ob := prModelVerdictOrder[a.row.Verdict], prModelVerdictOrder[b.row.Verdict]; oa != ob {
			return oa < ob
		}
		if a.low != b.low {
			return a.low > b.low
		}
		if a.row.MergedPRs != b.row.MergedPRs {
			return a.row.MergedPRs > b.row.MergedPRs
		}
		if a.row.Model != b.row.Model {
			return a.row.Model < b.row.Model
		}
		return a.row.Setup < b.row.Setup
	})
	for _, p := range rows {
		out.Rows = append(out.Rows, p.row)
	}
	return out
}

// prModelSummaryMeetsSample is the sample rule on a model row: the
// hive's minimum merged PRs, and its minimum runs when one is set.
func prModelSummaryMeetsSample(sample effectiveModelsSample, merged, runs int) bool {
	row := contributeEffectiveModelRow{MergedPRs: merged, RunCount: runs}
	return sample.ranks(row)
}

// prModelSummaryReason is the row's one-line reason in plain words.
func prModelSummaryReason(r governorPRModelSummaryRow, c prModelSummaryCounts, sample effectiveModelsSample, unattributed bool) string {
	if unattributed {
		return "No model recorded on these PRs, so they cannot be judged"
	}
	if r.Verdict == prModelVerdictInsufficient {
		if r.ProbableDuplicateOf != "" {
			return fmt.Sprintf("Probable duplicate of %s: this spelling dropped a segment of that model, so it is not judged separately", r.ProbableDuplicateOf)
		}
		if r.MergedPRs < sample.MinMergedPRs || r.MergedPRs == 0 {
			return fmt.Sprintf("Only %s so far; needs %d to be judged", prModelSummaryPlural(r.MergedPRs, "merged PR", "merged PRs"), sample.MinMergedPRs)
		}
		return fmt.Sprintf("Only %s so far; needs %d to be judged", prModelSummaryPlural(r.Runs, "run", "runs"), sample.MinRuns)
	}
	var parts []string
	if r.MergeRate != nil {
		// Name the decided denominator and its count: the detail bar divides
		// by every PR including open, so the same row can read a different
		// percentage there. Both counts let the operator reconcile them.
		lead := fmt.Sprintf("Merged %s of its decided PRs (%d of %d)", prModelSummaryPct(*r.MergeRate), r.MergedPRs, r.DecidedPRs)
		if r.FirstPassRate != nil {
			lead += fmt.Sprintf(", %s on the first try", prModelSummaryPct(*r.FirstPassRate))
		}
		parts = append(parts, lead)
	} else if r.FirstPassRate != nil {
		parts = append(parts, fmt.Sprintf("%s of merged PRs passed on the first try", prModelSummaryPct(*r.FirstPassRate)))
	}
	// The runs behind the verdict, as their split rather than one "shipped
	// nothing" share (#24302): said when a charged share is a concern, or
	// when a rework run pushed nothing.
	if split := prModelSummaryRunSplit(c); c.runsConcern() && split != "" {
		if len(parts) == 0 {
			split = strings.ToUpper(split[:1]) + split[1:]
		}
		parts = append(parts, split)
	}
	if r.MedianTimeToMergeMinutes != nil {
		parts = append(parts, "typically merged in "+prModelSummaryDuration(*r.MedianTimeToMergeMinutes))
	}
	return strings.Join(parts, "; ")
}

// runsConcern reports whether the run split is worth naming in a reason:
// a rework run pushed nothing, or a charged share (gave up, failed) reaches
// prModelSummaryRunConcern.
func (c prModelSummaryCounts) runsConcern() bool {
	if c.reworkNoPush > 0 {
		return true
	}
	if c.runs == 0 {
		return false
	}
	runs := float64(c.runs)
	return float64(c.empty)/runs >= prModelSummaryRunConcern ||
		float64(c.failed)/runs >= prModelSummaryRunConcern
}

func prModelSummaryPlural(n int, one, many string) string {
	if n == 1 {
		return "1 " + one
	}
	return fmt.Sprintf("%d %s", n, many)
}

func prModelSummaryPct(rate float64) string {
	return fmt.Sprintf("%d%%", int(math.Round(rate*100)))
}

// durationWords renders a median time to merge in plain words.
func prModelSummaryDuration(minutes int) string {
	switch {
	case minutes < 1:
		return "under a minute"
	case minutes < 45:
		return prModelSummaryPlural(minutes, "minute", "minutes")
	case minutes < 90:
		return "about an hour"
	case minutes < 36*60:
		return fmt.Sprintf("about %d hours", int(math.Round(float64(minutes)/60)))
	default:
		return fmt.Sprintf("about %d days", int(math.Round(float64(minutes)/(24*60))))
	}
}

// prModelsVerdictSummary builds the verdict summary for q's window, filter and
// agent, independent of any other request knob, so every surface that serves
// it agrees.
func (s *Server) prModelsVerdictSummary(q url.Values) governorPRModelsSummary {
	window := normalizeGovernorPRModelsWindow(q.Get("window"))
	resp, prs, runs := s.buildGovernorPRModels(url.Values{"window": {window}, "filter": {q.Get("filter")}, "agent": {q.Get("agent")}})
	facts := collectPRModelSummaryFacts(prs, runs, window, time.Now())
	sample := s.effectiveModelsSample()
	hive := resp.Filter == effectiveModelsFilterHive
	if hive {
		// The hive's agents share one account and have no contributor runs.
		facts.byContributor = nil
		for _, row := range facts.rows {
			row.contributors = nil
		}
		sample.MinRuns = 0
	}
	out := buildGovernorPRModelsSummaryFacts(resp, facts, sample)
	out.modelStatsSource = resp.modelStatsSource
	if hive {
		out.Rule += modelStatsHiveRule
	}
	return out
}

// prModelsSummaryRequested reports whether the request asks for the summary
// view (?view=summary).
func prModelsSummaryRequested(q url.Values) bool {
	return strings.EqualFold(strings.TrimSpace(q.Get("view")), prModelsViewSummary)
}
