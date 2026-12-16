package dashboard

import (
	"fmt"
	"math"
	"net/url"
	"sort"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/modelfamily"
)

// PRs by model verdict summary (hivecommons/hive#22628).
//
// The summary answers one operator question: which models are doing good
// work on this hive and which are not. Each (model, run configuration) pair
// is one row with a verdict, a one-line reason and at most five numbers.
// It is computed once on the server and served by
// GET /api/governor/pr-models?view=summary, by
// GET /api/contribute/effective-models?view=summary (Operations → Most
// effective models) and through MCP pr_models_read with view=summary, so the
// three surfaces always show the same verdicts, reasons and numbers.
//
// The summary depends on the window only: it ignores every ranking knob of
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
)

// prModelVerdictOrder sorts the groups best first.
var prModelVerdictOrder = map[string]int{
	prModelVerdictGood: 0, prModelVerdictMixed: 1, prModelVerdictPoor: 2, prModelVerdictInsufficient: 3,
}

// prModelVerdictRule is the rule the summary applies, in plain words, served
// with every summary so an operator or agent can read why a row got its
// verdict.
const prModelVerdictRule = "Each model and setup is compared with this hive's baseline: the pooled first-pass merge rate times the pooled merge rate over decided PRs times the share of runs that did not fail or ship nothing, over every attributed PR and run in the window. The first-pass and merge rates are taken per repo: a row is compared with the PRs of the repos it worked in, weighted by its own share of PRs in each, so a model used mostly in a strict repo is not judged against lenient ones. Both the row and the baseline put every rate at its 95% Wilson bound; the verdict compares the row's low bound with the baseline's low bound, not its point estimate. Good: the row's whole interval is above that baseline low bound. Poor: the row's whole interval is below it. Mixed: otherwise. A row that rests on one contributor (or mostly on one) says so and is never Good: it mostly measures that contributor. Not enough data: fewer merged PRs (or runs) than the hive's minimum sample, or no model recorded; such a row is never Good or Poor. Rows without recorded runs are compared with the first-pass and merge factors of the baseline only."

type governorPRModelsSummary struct {
	Window string `json:"window"`
	View   string `json:"view"`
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

type governorPRModelSummaryRow struct {
	Model string `json:"model"`
	// Heading is the bold one-line name of the row: the canonical model, its
	// effort label and the CLI, with the field that tells look-alike rows
	// apart appended when needed (hivecommons/hive#23154, #23109). Setup
	// stays the pill.
	Heading        string   `json:"heading"`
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
	Reason              string `json:"reason"`
	PRs                 int    `json:"prs"`
	MergedPRs           int    `json:"merged_prs"`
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
	// the per-repo one under baseline_scope "repo" (#24043).
	BaselineInterval []float64 `json:"baseline_interval,omitempty"`
	// Contributors is the number of distinct contributors behind the row's
	// PRs and TopContributorShare the largest one's share; Concentrated is
	// set when one contributor, or a share above the threshold, produced it
	// (#24043). Usernames are never returned.
	Contributors        int     `json:"contributors,omitempty"`
	TopContributorShare float64 `json:"top_contributor_share,omitempty"`
	Concentrated        bool    `json:"concentrated,omitempty"`
	// headingDetail names the role, prefix, tag or ID that tells this row
	// from another one of the same model, heading and setup.
	headingDetail string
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
	// concluded something (none charged), and the rework runs whose push is
	// known with those that pushed nothing (charged by their own factor).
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
	if c.runs > 0 {
		failLow, failHigh, _ := wilsonInterval(c.failed, c.runs)
		emptyLow, emptyHigh, _ := wilsonInterval(c.empty, c.runs)
		low *= math.Max(0, 1-failHigh) * math.Max(0, 1-emptyHigh)
		high *= math.Max(0, 1-failLow) * math.Max(0, 1-emptyLow)
	}
	// Rework runs that pushed nothing (#24302), over the rework runs whose
	// push is known.
	if c.reworkKnown > 0 {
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
	var rows []pending
	var pool prModelSummaryCounts
	for _, b := range resp.Buckets {
		unattributed := b.Model == modelfamily.Unknown
		for _, c := range b.Configurations {
			counts := prModelSummaryCountsFor(c.Effectiveness, c.Merged, c.FirstPassMerged, c.ClosedUnmerged)
			if !unattributed {
				pool.merged += counts.merged
				pool.firstPass += counts.firstPass
				pool.closed += counts.closed
				pool.runs += counts.runs
				pool.failed += counts.failed
				pool.empty += counts.empty
				pool.reworkKnown += counts.reworkKnown
				pool.reworkNoPush += counts.reworkNoPush
			}
			r := governorPRModelSummaryRow{
				Model: b.Model, Heading: c.Heading, CLI: c.CLI, ModelSpellings: c.ModelSpellings,
				Setup: prModelSummarySetup(c.Mode, c.Legacy), ConfigID: c.ConfigID,
				Effort: governorPRModelEffortKey(c.Effort), EffortLabel: modelStatsEffortLabel(c.Effort, c.InferredRuns),
				InferredRuns: c.InferredRuns, UnknownRuns: c.UnknownRuns,
				Configuration: c.Configuration, Legacy: c.Legacy,
				PRs: c.PRs, MergedPRs: c.Merged, Runs: counts.runs,
				headingDetail: c.headingDetail,
			}
			if decided := c.Merged + c.ClosedUnmerged; decided > 0 {
				v := float64(c.Merged) / float64(decided)
				r.MergeRate = &v
				r.DecidedPRs = decided
			}
			if c.Merged > 0 {
				v := float64(c.FirstPassMerged) / float64(c.Merged)
				r.FirstPassRate = &v
			}
			if c.Rework.TimeToMergeSamples > 0 {
				v := c.Rework.MedianTimeToMergeMin
				r.MedianTimeToMergeMinutes = &v
			}
			if c.Effectiveness != nil && c.Effectiveness.CostPerMergedPRUSD != nil && c.Effectiveness.CostPerMergedPRUSD.Total > 0 {
				v := c.Effectiveness.CostPerMergedPRUSD.Total
				r.CostPerMergedPRUSD = &v
			}
			p := pending{row: r, counts: counts, key: prModelSummaryRowKey(b.Model, c.ConfigID)}
			if facts != nil {
				p.row.Contributors, p.row.TopContributorShare, p.row.Concentrated = facts.rows[p.key].concentration(threshold)
			}
			p.low, p.high, p.hasInt = counts.interval()
			if p.hasInt {
				p.row.ScoreInterval = []float64{p.low, p.high}
			}
			p.ok = !unattributed && prModelSummaryMeetsSample(sample, counts.merged, c.Effectiveness)
			rows = append(rows, p)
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
	var baselineLow, baselineFirstPassLow float64
	if pool.merged > 0 {
		out.BaselineFirstPass = float64(pool.firstPass) / float64(pool.merged)
		out.Baseline = out.BaselineFirstPass
		if pool.runs > 0 {
			out.Baseline *= math.Max(0, 1-float64(pool.failed)/float64(pool.runs)) * math.Max(0, 1-float64(pool.empty)/float64(pool.runs))
		}
		if pool.reworkKnown > 0 {
			out.Baseline *= math.Max(0, 1-float64(pool.reworkNoPush)/float64(pool.reworkKnown))
		}
		if low, high, ok := pool.interval(); ok {
			out.BaselineInterval = []float64{low, high}
			baselineLow = low
		}
		if low, high, ok := pool.firstPassInterval(); ok {
			out.BaselineFirstPassInterval = []float64{low, high}
			baselineFirstPassLow = low
		}
	}
	cols := map[string]bool{prModelSummaryColMergedPRs: true}
	for i := range rows {
		p := &rows[i]
		demoted := false
		switch {
		case !p.ok || !p.hasInt:
			p.row.Verdict = prModelVerdictInsufficient
		default:
			// The row's own baseline: the pool of its repos when the PRs
			// are known (#24043), else the hive-wide pool.
			low, interval := baselineLow, out.BaselineInterval
			if p.counts.runs == 0 {
				low, interval = baselineFirstPassLow, out.BaselineFirstPassInterval
			}
			if base, ok := facts.rowBaseline(p.key, pool); ok {
				var bl, bh float64
				var bok bool
				if p.counts.runs > 0 {
					bl, bh, bok = base.interval()
				} else {
					bl, bh, bok = base.firstPassInterval()
				}
				if bok {
					low, interval = bl, []float64{bl, bh}
				}
			}
			p.row.BaselineInterval = interval
			p.row.Verdict = prModelVerdictFor(p.low, p.high, low)
			// A concentrated row mostly measures one contributor: it is
			// never listed as Good (#24043).
			if p.row.Concentrated && p.row.Verdict == prModelVerdictGood {
				p.row.Verdict, demoted = prModelVerdictMixed, true
			}
		}
		p.row.Reason = prModelSummaryReason(p.row, p.counts, sample, p.row.Model == modelfamily.Unknown)
		if p.row.Concentrated && p.row.Verdict != prModelVerdictInsufficient {
			p.row.Reason = prModelSummaryConcentrationNote(p.row.Contributors, p.row.TopContributorShare, demoted) + "; " + p.row.Reason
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
	// Two rows of one model with the same setup must not render the same
	// heading (hivecommons/hive#23154): show the role, prefix, tag or ID
	// that differs.
	keys := map[string]int{}
	for _, p := range rows {
		keys[p.row.Model+"\x00"+p.row.Setup+"\x00"+p.row.Heading]++
	}
	for i := range rows {
		p := &rows[i]
		if keys[p.row.Model+"\x00"+p.row.Setup+"\x00"+p.row.Heading] < 2 {
			continue
		}
		detail := p.row.headingDetail
		if detail == "" {
			detail = p.row.ConfigID
		}
		if detail != "" {
			p.row.Heading += " · " + detail
		}
	}
	// A role or spelling detail can still repeat (two configurations that
	// differ only in a field the detail does not render); the ID is unique,
	// so it is the last-resort distinguisher.
	keys = map[string]int{}
	for _, p := range rows {
		keys[p.row.Model+"\x00"+p.row.Setup+"\x00"+p.row.Heading]++
	}
	for i := range rows {
		p := &rows[i]
		if keys[p.row.Model+"\x00"+p.row.Setup+"\x00"+p.row.Heading] > 1 && p.row.ConfigID != "" {
			p.row.Heading += " · " + p.row.ConfigID
		}
	}
	for _, p := range rows {
		out.Rows = append(out.Rows, p.row)
	}
	return out
}

// prModelSummaryMeetsSample is the sample rule on a configuration row: the
// hive's minimum merged PRs, and its minimum runs when one is set.
func prModelSummaryMeetsSample(sample effectiveModelsSample, merged int, eff *governorPRModelEffectiveness) bool {
	runs := 0
	if eff != nil {
		runs = eff.RunCount
	}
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

// prModelsVerdictSummary builds the verdict summary for window, independent of
// any other request knob, so every surface that serves it agrees.
func (s *Server) prModelsVerdictSummary(window string) governorPRModelsSummary {
	window = normalizeGovernorPRModelsWindow(window)
	resp, prs, runs := s.buildGovernorPRModels(url.Values{"window": {window}})
	facts := collectPRModelSummaryFacts(prs, runs, window, time.Now())
	return buildGovernorPRModelsSummaryFacts(resp, facts, s.effectiveModelsSample())
}

// prModelsSummaryRequested reports whether the request asks for the summary
// view (?view=summary).
func prModelsSummaryRequested(q url.Values) bool {
	return strings.EqualFold(strings.TrimSpace(q.Get("view")), prModelsViewSummary)
}
