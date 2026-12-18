package dashboard

import (
	"fmt"
	"sort"
	"strings"

	"github.com/hivecommons/hive/pkg/modelfamily"
)

// Rank models, not setups (hivecommons/hive#24297).
//
// The verdict summary used to key a row on the canonical model plus the run
// configuration ID. The configuration ID hashes the raw executor spelling,
// the raw effort, the prewalk and advisor role states and the legacy/current
// record format, so one model split into many near-identical rows, most of
// them under the minimum sample, and two rows could share a heading. A
// configuration whose PRs recorded two models made one row per model and
// joined the configuration's runs to both.
//
// A row is now one canonical model (the bucket the PRs-by-model aggregation
// already folds spellings into). Its PR counts are the sum of its
// configurations, which partition the bucket's PRs, so each PR is counted
// once under its own recorded model. Its run counts are the model-only
// rollup's (each run once, under its own executor model), never a
// configuration's runs joined to every model that shares the configuration.
// The configurations stay visible, unranked and without a verdict, in the
// row's breakdown, so a broken setup can still be seen. Placeholder models
// (unknown, model-source-unknown, router-alias-unresolved, none) fold into a
// single "model not recorded" line that is never judged.

// prModelSummaryNotRecordedHeading heads the one line every placeholder
// model folds into.
const prModelSummaryNotRecordedHeading = "model not recorded"

// prModelSummaryNoneModel is the canonical id a "none" model trailer keeps.
const prModelSummaryNoneModel = "none"

// prModelSummaryPlaceholder reports whether a canonical model id names no
// concrete model, so the summary never ranks it.
func prModelSummaryPlaceholder(model string) bool {
	m := strings.TrimSpace(model)
	return m == "" || m == prModelSummaryNoneModel || unattributedStatsModel(m)
}

// governorPRModelSummarySetup is one harness / effort / setup within a model
// row: its PRs and merge rate, listed unranked with no verdict of its own.
type governorPRModelSummarySetup struct {
	// Heading is the configuration's heading (canonical model, effort label
	// and CLI, with the differing field appended when two read alike).
	Heading       string `json:"heading"`
	CLI           string `json:"cli,omitempty"`
	Effort        string `json:"effort"`
	EffortLabel   string `json:"effort_label"`
	Setup         string `json:"setup"`
	ConfigID      string `json:"config_id"`
	Configuration string `json:"configuration"`
	Legacy        bool   `json:"legacy,omitempty"`
	PRs           int    `json:"prs"`
	MergedPRs     int    `json:"merged_prs"`
	DecidedPRs    int    `json:"decided_prs,omitempty"`
	// MergeRate is merged over decided PRs; omitted when none was decided.
	MergeRate *float64 `json:"merge_rate,omitempty"`
}

// prModelSummaryModelResult is one model row before its verdict.
type prModelSummaryModelResult struct {
	row      governorPRModelSummaryRow
	counts   prModelSummaryCounts
	runCount int
}

// prModelSummaryModelRow folds buckets (one, or every placeholder bucket)
// into one summary row named model.
func prModelSummaryModelRow(model string, buckets []governorPRModelBucket) prModelSummaryModelResult {
	var res prModelSummaryModelResult
	r := governorPRModelSummaryRow{Model: model, Heading: model, Breakdown: []governorPRModelSummarySetup{}}
	spellings := map[string]bool{}
	clis := map[string]bool{}
	efforts := map[string]string{}
	setups := map[string]bool{}
	ttmSamples := 0
	for _, b := range buckets {
		eff := b.Effectiveness
		bc := prModelSummaryCountsFor(&eff, 0, 0, 0)
		res.counts.runs += bc.runs
		res.counts.failed += bc.failed
		res.counts.empty += bc.empty
		res.counts.verified += bc.verified
		res.counts.noWork += bc.noWork
		res.counts.decision += bc.decision
		res.counts.blocked += bc.blocked
		res.counts.wrongBase += bc.wrongBase
		res.counts.reworkKnown += bc.reworkKnown
		res.counts.reworkNoPush += bc.reworkNoPush
		res.runCount += eff.RunCount
		for _, c := range prModelSummaryBucketConfigs(b) {
			res.counts.merged += c.Merged
			res.counts.firstPass += c.FirstPassMerged
			res.counts.closed += c.ClosedUnmerged
			r.PRs += c.PRs
			r.MergedPRs += c.Merged
			r.InferredRuns += c.InferredRuns
			r.UnknownRuns += c.UnknownRuns
			for _, sp := range c.ModelSpellings {
				spellings[sp] = true
			}
			if cli := strings.TrimSpace(c.CLI); cli != "" {
				clis[cli] = true
			}
			efforts[governorPRModelEffortKey(c.Effort)] = c.EffortLabel
			setup := prModelSummarySetup(c.Mode, c.Legacy)
			setups[setup] = true
			if c.Rework.TimeToMergeSamples > ttmSamples {
				// The largest configuration's median stands for the
				// model when the bucket has none of its own.
				ttmSamples = c.Rework.TimeToMergeSamples
				v := c.Rework.MedianTimeToMergeMin
				r.MedianTimeToMergeMinutes = &v
			}
			r.Breakdown = append(r.Breakdown, prModelSummarySetupRow(c, setup))
		}
	}
	// The bucket's own median covers every merged PR of the model.
	if len(buckets) == 1 && buckets[0].Rework.TimeToMergeSamples > 0 {
		v := buckets[0].Rework.MedianTimeToMergeMin
		r.MedianTimeToMergeMinutes = &v
	}
	// Cost per merged PR is the model's own; the "model not recorded" line
	// folds several buckets and shows none.
	if len(buckets) == 1 {
		if c := buckets[0].Effectiveness.CostPerMergedPRUSD; c != nil && c.Total > 0 {
			v := c.Total
			r.CostPerMergedPRUSD = &v
		}
	}
	r.Runs = res.counts.runs
	if decided := res.counts.merged + res.counts.closed; decided > 0 {
		v := float64(res.counts.merged) / float64(decided)
		r.MergeRate, r.DecidedPRs = &v, decided
	}
	if res.counts.merged > 0 {
		v := float64(res.counts.firstPass) / float64(res.counts.merged)
		r.FirstPassRate = &v
	}
	r.ModelSpellings = sortedModelSpellings(spellings)
	r.CLI = strings.Join(prModelSummarySortedKeys(clis), ", ")
	prModelSummaryApplyLabels(&r, efforts, setups)
	prModelSummarySortBreakdown(r.Breakdown)
	res.row = r
	return res
}

// prModelSummaryBucketConfigs is a bucket's configurations; a bucket with no
// configuration split (an older payload) is its own single setup.
func prModelSummaryBucketConfigs(b governorPRModelBucket) []governorPRModelConfiguration {
	if len(b.Configurations) > 0 || b.PRs == 0 {
		return b.Configurations
	}
	return []governorPRModelConfiguration{{
		Heading: b.Model, PRs: b.PRs, Merged: b.Merged,
		governorPRModelSliceStats: governorPRModelSliceStats{ClosedUnmerged: b.ClosedUnmerged, FirstPassMerged: b.Rework.FirstPassMerged},
		Rework:                    b.Rework,
	}}
}

// prModelSummarySetupRow is one configuration's unranked breakdown entry.
func prModelSummarySetupRow(c governorPRModelConfiguration, setup string) governorPRModelSummarySetup {
	s := governorPRModelSummarySetup{
		Heading: c.Heading, CLI: strings.TrimSpace(c.CLI),
		Effort: governorPRModelEffortKey(c.Effort), EffortLabel: c.EffortLabel,
		Setup: setup, ConfigID: c.ConfigID, Configuration: c.Configuration, Legacy: c.Legacy,
		PRs: c.PRs, MergedPRs: c.Merged,
	}
	if decided := c.Merged + c.ClosedUnmerged; decided > 0 {
		v := float64(c.Merged) / float64(decided)
		s.MergeRate, s.DecidedPRs = &v, decided
	}
	return s
}

// prModelSummaryApplyLabels sets the row's effort, setup and configuration
// labels from the distinct values its configurations carried.
func prModelSummaryApplyLabels(r *governorPRModelSummaryRow, efforts map[string]string, setups map[string]bool) {
	if len(efforts) == 1 {
		for effort, label := range efforts {
			r.Effort, r.EffortLabel = effort, label
		}
	} else if len(efforts) > 1 {
		r.Effort, r.EffortLabel = prModelSummaryMixed, fmt.Sprintf("%d efforts", len(efforts))
	}
	switch len(setups) {
	case 0:
		r.Setup = prModelSummarySetup("", false)
	case 1:
		for setup := range setups {
			r.Setup = setup
		}
	default:
		r.Setup = fmt.Sprintf("%d setups", len(setups))
	}
	if len(r.Breakdown) == 1 {
		r.Configuration = r.Breakdown[0].Configuration
		return
	}
	r.Configuration = fmt.Sprintf("%d configurations", len(r.Breakdown))
	if r.CLI != "" {
		r.Configuration += " across " + r.CLI
	}
}

// prModelSummarySortBreakdown orders setups by PRs, then heading, then ID.
func prModelSummarySortBreakdown(bd []governorPRModelSummarySetup) {
	sort.SliceStable(bd, func(i, j int) bool {
		a, b := bd[i], bd[j]
		if a.PRs != b.PRs {
			return a.PRs > b.PRs
		}
		if a.Heading != b.Heading {
			return a.Heading < b.Heading
		}
		return a.ConfigID < b.ConfigID
	})
}

// prModelSummaryMixed is the effort of a model row whose configurations ran
// at more than one effort.
const prModelSummaryMixed = "mixed"

func prModelSummarySortedKeys(m map[string]bool) []string {
	out := make([]string, 0, len(m))
	for k := range m {
		out = append(out, k)
	}
	sort.Strings(out)
	return out
}

// prModelSummaryRowKeyFor is the facts key of a PR's canonical model: every
// placeholder model shares the "model not recorded" line's key.
func prModelSummaryRowKeyFor(model string) string {
	if prModelSummaryPlaceholder(model) {
		return prModelSummaryRowKey(modelfamily.Unknown)
	}
	return prModelSummaryRowKey(model)
}
