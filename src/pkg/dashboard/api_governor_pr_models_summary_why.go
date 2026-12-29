package dashboard

import (
	"fmt"
	"strings"
)

// Why a PRs-by-model row got its verdict (#24950). The row's reason
// summarises its numbers (merge rate, first pass, runs, time to merge); it
// never said which rule decided the verdict, so a Mixed row read the same
// whether its range overlapped the baseline or one contributor made most of
// its PRs. verdict_why names the deciding rule: a plain sentence first for a
// reader who does not know what an interval or a baseline is, then the
// numbers that decided it. The dashboard row, its screen-reader text and the
// MCP summary all render the same text.

const (
	prModelWhyGood                = "good"
	prModelWhyMixedOverlap        = "mixed_overlap"
	prModelWhyMixedConcentrated   = "mixed_concentrated"
	prModelWhyPoor                = "poor"
	prModelWhyNotEnoughData       = "not_enough_data"
	prModelWhyBaselineUnavailable = "baseline_unavailable"
)

// governorPRModelVerdictWhy is the rule that decided a row's verdict and the
// numbers it compared.
type governorPRModelVerdictWhy struct {
	// Code is the deciding rule; Codes lists every rule that applies, in the
	// order good, mixed_overlap, mixed_concentrated, poor, not_enough_data,
	// baseline_unavailable (Code is the first).
	Code  string   `json:"code"`
	Codes []string `json:"codes"`
	// Text is one plain-language sentence; Data the numbers behind it.
	Text string `json:"text"`
	Data string `json:"data"`
	// Short is the same reason as one short line for the page, without the
	// verdict's name: the page puts "Good:" in front of it.
	Short string `json:"short,omitempty"`
	// ScoreInterval and BaselineInterval are the ranges compared, when
	// the row was compared with a baseline.
	ScoreInterval    []float64 `json:"score_interval,omitempty"`
	BaselineInterval []float64 `json:"baseline_interval,omitempty"`
	// GoodAbove is the figure the whole ScoreInterval must be above for the
	// row to be Good: the baseline's low bound at the sample size of all
	// models together. ScoreText and GoodNeeds are the line the page shows.
	GoodAbove float64 `json:"good_above,omitempty"`
	ScoreText string  `json:"score_text,omitempty"`
	GoodNeeds string  `json:"good_needs,omitempty"`
	// Contributors and TopContributorShare are set when they took part.
	Contributors        int     `json:"contributors,omitempty"`
	TopContributorShare float64 `json:"top_contributor_share,omitempty"`
	// WouldBeGood is set on a concentrated row whose range cleared the
	// baseline: its numbers alone would be Good.
	WouldBeGood bool `json:"would_be_good,omitempty"`
	// MergedPRs, Runs and their minimums are the sample behind the row.
	MergedPRs    int `json:"merged_prs"`
	MinMergedPRs int `json:"min_merged_prs,omitempty"`
	Runs         int `json:"runs,omitempty"`
	MinRuns      int `json:"min_runs,omitempty"`
}

// prModelVerdictWhyInput is what the verdict loop knows about one row.
type prModelVerdictWhyInput struct {
	row          governorPRModelSummaryRow
	sample       effectiveModelsSample
	unattributed bool
	// judged is false for a row below the sample, without an interval or a
	// probable duplicate; raw is the interval verdict before the baseline
	// and concentration rules, against baselineLow.
	judged       bool
	raw          string
	low, high    float64
	baseLow      float64
	baseHigh     float64
	repoBaseline bool
	// sampleLow is set on a row above baseLow that is Mixed because its lead
	// could come from its larger sample alone: the low bound it did not beat.
	sampleLow float64
	// goodAbove is the low bound the row must beat to be Good, 0 without a
	// usable baseline.
	goodAbove float64
}

func prModelSummaryRange(low, high float64) string {
	return fmt.Sprintf("%.2f–%.2f", low, high)
}

// prModelVerdictScoreLine is the row's score and what it must beat to be Good.
// Figures that round to the same two digits get a third, so the line never
// says that 0.64 is not above 0.64.
func prModelVerdictScoreLine(low, high, goodAbove float64, where string) (score, needs string) {
	digits := 2
	limit := fmt.Sprintf("%.2f", goodAbove)
	if fmt.Sprintf("%.2f", low) == limit || fmt.Sprintf("%.2f", high) == limit {
		digits = 3
	}
	if goodAbove <= 0 {
		return "Score " + prModelSummaryRange(low, high), ""
	}
	return fmt.Sprintf("Score %.*f–%.*f", digits, low, digits, high),
		fmt.Sprintf("all of it must be above %.*f to be Good (the cautious score of the other models in %s)", digits, goodAbove, where)
}

// prModelVerdictWhyFor explains one row's verdict.
func prModelVerdictWhyFor(in prModelVerdictWhyInput) governorPRModelVerdictWhy {
	r := in.row
	w := governorPRModelVerdictWhy{MergedPRs: r.MergedPRs}
	merged := prModelSummaryPlural(r.MergedPRs, "merged PR", "merged PRs")
	if !in.judged {
		w.Code = prModelWhyNotEnoughData
		w.Codes = []string{w.Code}
		switch {
		case in.unattributed:
			w.Text = "Not judged: no model was recorded on these PRs."
			w.Data = merged
		case r.ProbableDuplicateOf != "":
			w.Text = fmt.Sprintf("Not judged on its own: this looks like a misspelling of %s.", r.ProbableDuplicateOf)
			w.Data = merged
		case r.MergedPRs < in.sample.MinMergedPRs || r.MergedPRs == 0:
			w.MinMergedPRs = in.sample.MinMergedPRs
			w.Text = fmt.Sprintf("Not judged yet: %s of the %d needed.", merged, in.sample.MinMergedPRs)
			w.Data = fmt.Sprintf("%d of %d merged PRs", r.MergedPRs, in.sample.MinMergedPRs)
		default:
			w.Runs, w.MinRuns = r.Runs, in.sample.MinRuns
			w.Text = fmt.Sprintf("Not judged yet: %s of the %d needed.", prModelSummaryPlural(r.Runs, "run", "runs"), in.sample.MinRuns)
			w.Data = fmt.Sprintf("%d of %d runs · %s", r.Runs, in.sample.MinRuns, merged)
		}
		return w
	}

	w.ScoreInterval = []float64{in.low, in.high}
	w.BaselineInterval = []float64{in.baseLow, in.baseHigh}
	scope, where := "this hive", "this hive"
	if in.repoBaseline {
		scope, where = "its repos", "the same repos"
	}
	w.GoodAbove = in.goodAbove
	w.ScoreText, w.GoodNeeds = prModelVerdictScoreLine(in.low, in.high, in.goodAbove, where)
	var data []string
	concentration := ""
	if r.Concentrated {
		w.Contributors, w.TopContributorShare = r.Contributors, r.TopContributorShare
		concentration = "all of its PRs come from one person"
		share := "all PRs from 1 contributor"
		if r.Contributors > 1 {
			concentration = "most of its PRs come from one person"
			share = fmt.Sprintf("%s of PRs from 1 of %d contributors", prModelSummaryPct(r.TopContributorShare), r.Contributors)
		}
		data = append(data, share)
	}
	switch {
	case in.baseLow <= 0:
		// A baseline whose low bound is 0 compares nothing (#24701).
		w.Codes = []string{prModelWhyBaselineUnavailable}
		w.Text = "Not judged against a baseline: the hive's baseline is unavailable this window."
		data = append(data, fmt.Sprintf("score %s · baseline low bound 0 for %s", prModelSummaryRange(in.low, in.high), scope))
	case in.raw == prModelVerdictGood && r.Concentrated:
		w.Codes = []string{prModelWhyMixedConcentrated}
		w.WouldBeGood = true
		w.Text = fmt.Sprintf("Cannot be Good: %s, so this mostly measures that person. Its numbers alone would be Good.", concentration)
		data = append(data, fmt.Sprintf("lowest likely score %.2f above baseline lowest %.2f for %s", in.low, in.baseLow, scope))
	case in.raw == prModelVerdictGood:
		w.Codes = []string{prModelWhyGood}
		w.Text = fmt.Sprintf("Clearly better than this hive's baseline for %s: even its lowest likely score beats the baseline's lowest.", scope)
		data = append(data, fmt.Sprintf("lowest likely score %.2f above baseline lowest %.2f for %s", in.low, in.baseLow, scope))
		if r.Contributors > 0 {
			data = append(data, prModelSummaryPlural(r.Contributors, "contributor", "contributors"))
		}
	case in.raw == prModelVerdictPoor:
		w.Codes = []string{prModelWhyPoor}
		w.Text = fmt.Sprintf("Clearly worse than this hive's baseline for %s: even its highest likely score is below the baseline's lowest.", scope)
		data = append(data, fmt.Sprintf("highest likely score %.2f below baseline lowest %.2f for %s", in.high, in.baseLow, scope))
	default:
		w.Codes = []string{prModelWhyMixedOverlap}
		w.Text = "Not clearly better or worse than the baseline yet: its likely range overlaps the baseline's. More PRs narrow the range."
		if in.sampleLow > 0 {
			w.Text = "Not clearly better than the baseline yet: its lead could come from its larger sample alone."
		}
		if r.Concentrated {
			w.Codes = append(w.Codes, prModelWhyMixedConcentrated)
			w.Text = fmt.Sprintf("Not clearly better than the baseline yet, and %s, so it cannot be Good. More PRs narrow the range.", concentration)
		}
		data = append(data, fmt.Sprintf("score %s vs baseline %s for %s", prModelSummaryRange(in.low, in.high), prModelSummaryRange(in.baseLow, in.baseHigh), scope))
		if in.sampleLow > 0 {
			data = append(data, fmt.Sprintf("lowest likely score %.3f not above %.3f, the baseline's lowest at the sample size of all models together", in.low, in.sampleLow))
		}
	}
	data = append(data, merged)
	w.Code = w.Codes[0]
	w.Data = strings.Join(data, " · ")
	return w
}
