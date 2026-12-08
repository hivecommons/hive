package dashboard

import (
	"sort"

	"github.com/hivecommons/hive/pkg/tokens"
)

// Token and cost columns for Most effective models, the run-configuration
// rows and the governor's PRs-by-model view (hivecommons/hive#22331 family:
// #22334, #22353). Everything here aggregates the per-role usage the relay
// reported and the run log stores (RunUsage): a row whose runs reported no
// usage keeps every column nil - unknown, never a measured 0 - and stays
// comparable on tokens only when every run is counted the same way.

// effectiveRoleTokens is one role split of a token column: executor, prewalk
// planner and advisor, plus their total.
type effectiveRoleTokens struct {
	Executor int64 `json:"executor"`
	Prewalk  int64 `json:"prewalk"`
	Advisor  int64 `json:"advisor"`
	Total    int64 `json:"total"`
}

// effectiveRoleCost is one role split of a derived-cost column, in USD at the
// hub's own list-price tables (pkg/tokens).
type effectiveRoleCost struct {
	Executor float64 `json:"executor"`
	Prewalk  float64 `json:"prewalk"`
	Advisor  float64 `json:"advisor"`
	Total    float64 `json:"total"`
}

// effectiveModelUsageColumns are the detailed token and cost columns shared
// by an effective-models row, a run-configuration row and the governor's
// effectiveness block, so every surface serializes the same values under the
// same names. They complement the per-role totals and tokens-per-merged-PR
// fields the row already carries (#22335) with the input/output/cache detail
// the cost derivation needs.
//
// UsageKnownRuns counts the row's runs that reported detailed usage;
// UsageCoverage is their share of the row's runs. MedianTokensPerRun is the
// median per-run token total over the runs that reported usage (each role's
// median over the runs that reported that role). CostPerMergedPRUSD prices
// the row's reported tokens with the hub's tables and is omitted unless
// every role that reported tokens ran a priced model; local and unknown
// models stay comparable on tokens.
type effectiveModelUsageColumns struct {
	UsageKnownRuns     int                  `json:"usage_known_runs"`
	UsageCoverage      float64              `json:"usage_coverage"`
	MedianTokensPerRun *effectiveRoleTokens `json:"median_tokens_per_run,omitempty"`
	CostPerMergedPRUSD *effectiveRoleCost   `json:"cost_per_merged_pr_usd,omitempty"`
}

// roleUsageAccum aggregates one role's token totals over a row's runs: the
// summed tokens, the per-run totals behind the median, and the derived cost
// with a count of runs whose role model the price tables do not price.
type roleUsageAccum struct {
	tokens   int64
	runs     int
	perRun   []int64
	costUSD  float64
	unpriced int
}

// add folds one run's reported usage for this role into the accumulator.
// model is the model that role ran (the run configuration's spelling), used
// only to derive cost; an unpriced or unknown model leaves the tokens intact
// and marks the role's cost unknown.
func (r *roleUsageAccum) add(u *RunRoleUsage, model string) {
	if u == nil {
		return
	}
	total := u.Input + u.Output + u.CacheRead + u.CacheWrite
	r.tokens += total
	r.runs++
	r.perRun = append(r.perRun, total)
	if model == "" {
		r.unpriced++
		return
	}
	usd, exact := tokens.EstimateCostUSD(model, u.Input, u.Output, u.CacheRead, u.CacheWrite)
	if !exact {
		r.unpriced++
		return
	}
	r.costUSD += usd
}

// runUsageAccum aggregates the per-role token usage of one row's runs
// (#22331 family), in the shape setUsage turns into row columns.
type runUsageAccum struct {
	knownRuns int
	// perRunTotal is each usage-known run's grand total, for the total median.
	perRunTotal []int64
	executor    roleUsageAccum
	prewalk     roleUsageAccum
	advisor     roleUsageAccum
}

// add folds one run record's reported usage into the accumulator. A record
// without usage (an older relay, or a backend that exposes none) adds
// nothing, so it lowers coverage without contributing zeros.
func (a *runUsageAccum) add(rec TaskRunRecord) {
	if !rec.Usage.known() {
		return
	}
	a.knownRuns++
	a.perRunTotal = append(a.perRunTotal, rec.Usage.totalTokens())
	rc := rec.EffectiveRunConfig()
	executorModel := rc.ExecutorModel
	if executorModel == "" {
		executorModel = rec.Model
	}
	a.executor.add(rec.Usage.Executor, executorModel)
	a.prewalk.add(rec.Usage.Prewalk, rc.Prewalk.Model)
	a.advisor.add(rec.Usage.Advisor, rc.Advisor.Model)
}

// setUsage fills the detailed token and cost columns from the accumulated
// usage. runs is the row's run count (the coverage denominator) and mergedPRs
// its merged PRs (the cost denominator); a row with no merged PRs keeps the
// cost column nil rather than dividing by zero.
func (q *effectiveModelUsageColumns) setUsage(a runUsageAccum, runs, mergedPRs int) {
	q.UsageKnownRuns = a.knownRuns
	if runs > 0 {
		q.UsageCoverage = float64(a.knownRuns) / float64(runs)
	}
	if a.knownRuns == 0 {
		return // no run reported usage: unknown, never zeros
	}
	q.MedianTokensPerRun = &effectiveRoleTokens{
		Executor: medianInt64(a.executor.perRun),
		Prewalk:  medianInt64(a.prewalk.perRun),
		Advisor:  medianInt64(a.advisor.perRun),
		Total:    medianInt64(a.perRunTotal),
	}
	if mergedPRs <= 0 {
		return
	}
	if a.executor.unpriced > 0 || a.prewalk.unpriced > 0 || a.advisor.unpriced > 0 {
		return // a role ran an unpriced model: cost stays unknown
	}
	q.CostPerMergedPRUSD = &effectiveRoleCost{
		Executor: a.executor.costUSD / float64(mergedPRs),
		Prewalk:  a.prewalk.costUSD / float64(mergedPRs),
		Advisor:  a.advisor.costUSD / float64(mergedPRs),
		Total:    (a.executor.costUSD + a.prewalk.costUSD + a.advisor.costUSD) / float64(mergedPRs),
	}
}

// medianInt64 is medianInt for int64 token counts: 0 (unknown) when empty.
func medianInt64(values []int64) int64 {
	if len(values) == 0 {
		return 0
	}
	cp := append([]int64(nil), values...)
	sort.Slice(cp, func(i, j int) bool { return cp[i] < cp[j] })
	mid := len(cp) / 2
	if len(cp)%2 == 1 {
		return cp[mid]
	}
	return (cp[mid-1] + cp[mid]) / 2
}
