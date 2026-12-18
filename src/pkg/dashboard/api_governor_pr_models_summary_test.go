package dashboard

import (
	"context"
	"encoding/json"
	"math"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/adminmcp"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/modelfamily"
)

// summaryConfig is one configuration row of a synthetic PRs-by-model bucket.
func summaryConfig(mode string, merged, firstPass, closed int) governorPRModelConfiguration {
	return governorPRModelConfiguration{
		ConfigID: mode, Configuration: mode, Mode: mode, PRs: merged + closed, Merged: merged,
		governorPRModelSliceStats: governorPRModelSliceStats{ClosedUnmerged: closed, FirstPassMerged: firstPass},
	}
}

func summaryRow(t *testing.T, s governorPRModelsSummary, model, setup string) governorPRModelSummaryRow {
	t.Helper()
	for _, r := range s.Rows {
		if r.Model == model && r.Setup == setup {
			return r
		}
	}
	t.Fatalf("no summary row %s / %s in %+v", model, setup, s.Rows)
	return governorPRModelSummaryRow{}
}

func TestGovernorPRModelsSummaryVerdicts(t *testing.T) {
	ttm := summaryConfig("solo", 40, 38, 2)
	ttm.Rework = governorPRModelRework{TimeToMergeSamples: 40, MedianTimeToMergeMin: 62}
	resp := governorPRModelsResponse{Window: "7d", Total: 120, Buckets: []governorPRModelBucket{
		{Model: "good-model", Configurations: []governorPRModelConfiguration{ttm}},
		{Model: "poor-model", Configurations: []governorPRModelConfiguration{summaryConfig("solo", 40, 5, 30)}},
		{Model: "mixed-model", Configurations: []governorPRModelConfiguration{summaryConfig("prewalk+advisor", 10, 6, 0)}},
		// 3/3 first pass is below the minimum sample: never Good.
		{Model: "small-model", Configurations: []governorPRModelConfiguration{summaryConfig("advisor", 3, 3, 0)}},
		{Model: modelfamily.Unknown, Configurations: []governorPRModelConfiguration{summaryConfig("solo", 20, 20, 0)}},
	}}
	got := buildGovernorPRModelsSummary(resp, effectiveModelsSample{MinMergedPRs: 5})

	if want := 52.0 / 93.0; got.BaselineFirstPass < want-1e-9 || got.BaselineFirstPass > want+1e-9 || got.Baseline != got.BaselineFirstPass {
		t.Fatalf("baseline = %v / %v, want %v pooled over attributed rows only", got.Baseline, got.BaselineFirstPass, want)
	}
	for _, tc := range []struct{ model, setup, verdict string }{
		{"good-model", "solo", prModelVerdictGood},
		{"poor-model", "solo", prModelVerdictPoor},
		{"mixed-model", "prewalk + advisor", prModelVerdictMixed},
		{"small-model", "advisor", prModelVerdictInsufficient},
		{modelfamily.Unknown, "solo", prModelVerdictInsufficient},
	} {
		if r := summaryRow(t, got, tc.model, tc.setup); r.Verdict != tc.verdict {
			t.Errorf("%s / %s verdict = %s, want %s (interval %v, baseline %v)", tc.model, tc.setup, r.Verdict, tc.verdict, r.ScoreInterval, got.Baseline)
		}
	}
	var order []string
	for _, r := range got.Rows {
		order = append(order, r.Verdict)
	}
	if strings.Join(order, ",") != "good,mixed,poor,not_enough_data,not_enough_data" {
		t.Fatalf("rows not grouped best first: %v", order)
	}
	if got.Counts[prModelVerdictInsufficient] != 2 || got.Counts[prModelVerdictGood] != 1 {
		t.Fatalf("counts = %v", got.Counts)
	}

	good := summaryRow(t, got, "good-model", "solo")
	if good.Reason != "Merged 95% of its decided PRs (40 of 42), 95% on the first try; typically merged in about an hour" {
		t.Fatalf("good reason = %q", good.Reason)
	}
	if small := summaryRow(t, got, "small-model", "advisor"); small.Reason != "Only 3 merged PRs so far; needs 5 to be judged" {
		t.Fatalf("small reason = %q", small.Reason)
	}
	if unk := summaryRow(t, got, modelfamily.Unknown, "solo"); !strings.Contains(unk.Reason, "No model recorded") {
		t.Fatalf("unknown reason = %q", unk.Reason)
	}
	// Cost is unknown on every row, so the column is hidden; time to merge
	// is known on one row, so it is shown.
	if strings.Join(got.Columns, ",") != "merged_prs,merge_rate,first_pass_rate,time_to_merge" {
		t.Fatalf("columns = %v", got.Columns)
	}
}

func TestGovernorPRModelsSummaryHidesEmptyColumnsAndNamesRunProblems(t *testing.T) {
	cost := &effectiveRoleCost{Total: 1.25}
	c := summaryConfig("solo", 10, 3, 17)
	// Run stats and cost are the model's own (#24297): the model-only
	// rollup on the bucket, never a configuration's runs.
	eff := governorPRModelEffectiveness{RunCount: 50, TaskFailedRuns: 2, NothingToShipRate: 0.48, NothingToShipRateN: 50}
	eff.CostPerMergedPRUSD = cost
	resp := governorPRModelsResponse{Window: "30d", Buckets: []governorPRModelBucket{{Model: "m", Effectiveness: eff, Configurations: []governorPRModelConfiguration{c}}}}
	got := buildGovernorPRModelsSummary(resp, effectiveModelsSample{MinMergedPRs: 5})
	r := got.Rows[0]
	// #24302: the runs are named by their split, not as one "shipped
	// nothing" share.
	if r.Reason != "Merged 37% of its decided PRs (10 of 27), 30% on the first try; of 50 runs: 24 gave up, 2 failed" {
		t.Fatalf("reason = %q", r.Reason)
	}
	if strings.Join(got.Columns, ",") != "merged_prs,merge_rate,first_pass_rate,cost_per_merged_pr" {
		t.Fatalf("columns = %v, want time to merge hidden and cost shown", got.Columns)
	}
	if r.CostPerMergedPRUSD == nil || *r.CostPerMergedPRUSD != 1.25 {
		t.Fatalf("cost = %v", r.CostPerMergedPRUSD)
	}
	// A single row is the whole baseline, so it cannot clear it either way.
	if r.Verdict != prModelVerdictMixed {
		t.Fatalf("verdict = %s, want mixed against its own baseline", r.Verdict)
	}

	empty := buildGovernorPRModelsSummary(governorPRModelsResponse{Window: "7d"}, effectiveModelsSample{})
	if strings.Join(empty.Columns, ",") != "merged_prs" || len(empty.Rows) != 0 || empty.MinMergedPRs != effectiveModelsDefaultMinMergedPRs {
		t.Fatalf("empty summary = %+v", empty)
	}
}

func TestPRModelVerdictBoundaries(t *testing.T) {
	for _, tc := range []struct {
		low, high, base float64
		want            string
	}{
		{0.51, 0.9, 0.5, prModelVerdictGood},
		{0.5, 0.9, 0.5, prModelVerdictMixed}, // touching the baseline is not clearly better
		{0.1, 0.5, 0.5, prModelVerdictMixed}, // nor clearly worse
		{0.1, 0.49, 0.5, prModelVerdictPoor},
		{0.4, 0.6, 0.5, prModelVerdictMixed},
	} {
		if got := prModelVerdictFor(tc.low, tc.high, tc.base); got != tc.want {
			t.Errorf("verdict(%v..%v vs %v) = %s, want %s", tc.low, tc.high, tc.base, got, tc.want)
		}
	}
	// Exactly the minimum sample is judged; one fewer is not.
	at := buildGovernorPRModelsSummary(governorPRModelsResponse{Buckets: []governorPRModelBucket{{Model: "m", Configurations: []governorPRModelConfiguration{summaryConfig("solo", 5, 5, 0)}}}}, effectiveModelsSample{MinMergedPRs: 5})
	below := buildGovernorPRModelsSummary(governorPRModelsResponse{Buckets: []governorPRModelBucket{{Model: "m", Configurations: []governorPRModelConfiguration{summaryConfig("solo", 4, 4, 0)}}}}, effectiveModelsSample{MinMergedPRs: 5})
	if at.Rows[0].Verdict == prModelVerdictInsufficient || below.Rows[0].Verdict != prModelVerdictInsufficient {
		t.Fatalf("sample boundary: at=%s below=%s", at.Rows[0].Verdict, below.Rows[0].Verdict)
	}
	// A minimum number of runs also gates the verdict.
	runs := buildGovernorPRModelsSummary(governorPRModelsResponse{Buckets: []governorPRModelBucket{{Model: "m", Configurations: []governorPRModelConfiguration{summaryConfig("solo", 9, 9, 0)}}}}, effectiveModelsSample{MinMergedPRs: 5, MinRuns: 3})
	if runs.Rows[0].Verdict != prModelVerdictInsufficient || runs.Rows[0].Reason != "Only 0 runs so far; needs 3 to be judged" {
		t.Fatalf("min runs row = %+v", runs.Rows[0])
	}
}

// A model that merges few of the PRs it decides cannot be Good however well
// its merged PRs did on the first try. 40 of 240 decided PRs merged (17%),
// 32 of 40 first pass (80%) used to read "Good" against a pooled baseline
// because the verdict ignored the rejection rate.
func TestPRModelSummaryLowMergeRateIsNotGood(t *testing.T) {
	resp := governorPRModelsResponse{Window: "7d", Buckets: []governorPRModelBucket{
		{Model: "baseline-model", Configurations: []governorPRModelConfiguration{summaryConfig("solo", 100, 40, 10)}},
		{Model: "low-merge-model", Configurations: []governorPRModelConfiguration{summaryConfig("solo", 40, 32, 200)}},
	}}
	got := buildGovernorPRModelsSummary(resp, effectiveModelsSample{MinMergedPRs: 5})
	r := summaryRow(t, got, "low-merge-model", "solo")
	if r.MergeRate == nil || math.Abs(*r.MergeRate-40.0/240.0) > 1e-9 {
		t.Fatalf("merge rate = %v, want 40/240", r.MergeRate)
	}
	if r.FirstPassRate == nil || math.Abs(*r.FirstPassRate-0.8) > 1e-9 {
		t.Fatalf("first pass = %v, want 0.8", r.FirstPassRate)
	}
	if r.Verdict == prModelVerdictGood {
		t.Fatalf("verdict = Good for a 17%% merge rate (interval %v, baseline %v)", r.ScoreInterval, got.Baseline)
	}
}

// A row better than the baseline on both merge rate and first pass must not
// read Mixed only because its 95% low bound sits below the baseline's point
// estimate. The verdict compares like with like: the row's low bound against
// the baseline's own 95% low bound.
func TestPRModelSummaryBetterRowIsNotMixedFromAsymmetry(t *testing.T) {
	resp := governorPRModelsResponse{Window: "7d", Buckets: []governorPRModelBucket{
		// A large baseline pulls the pooled point estimate up while its own
		// interval stays low.
		{Model: "baseline-model", Configurations: []governorPRModelConfiguration{summaryConfig("solo", 200, 144, 133)}},
		// 80% first pass and 77% merge rate: better on both components.
		{Model: "better-model", Configurations: []governorPRModelConfiguration{summaryConfig("solo", 40, 32, 12)}},
	}}
	got := buildGovernorPRModelsSummary(resp, effectiveModelsSample{MinMergedPRs: 5})
	r := summaryRow(t, got, "better-model", "solo")
	if len(r.ScoreInterval) != 2 || len(got.BaselineInterval) != 2 {
		t.Fatalf("missing intervals: row %v baseline %v", r.ScoreInterval, got.BaselineInterval)
	}
	// The row's low bound is below the baseline point estimate (the asymmetry
	// that used to force Mixed) but above the baseline's own low bound.
	if r.ScoreInterval[0] >= got.Baseline {
		t.Fatalf("test no longer exercises the asymmetry: row low %v >= baseline point %v", r.ScoreInterval[0], got.Baseline)
	}
	if r.ScoreInterval[0] <= got.BaselineInterval[0] {
		t.Fatalf("row low %v is not above the baseline low %v", r.ScoreInterval[0], got.BaselineInterval[0])
	}
	if r.Verdict != prModelVerdictGood {
		t.Fatalf("verdict = %s, want Good for row %v against baseline interval %v", r.Verdict, r.ScoreInterval, got.BaselineInterval)
	}
}

// The summary's merge rate divides by decided PRs (merged + closed unmerged)
// while the detail bar divides by every PR including open. The reason names
// the decided denominator and its count so an operator can reconcile the two.
func TestPRModelSummaryMergeRateWordingMatchesDetailDenominator(t *testing.T) {
	c := governorPRModelConfiguration{
		ConfigID: "solo", Configuration: "solo", Mode: "solo", PRs: 37, Merged: 10,
		governorPRModelSliceStats: governorPRModelSliceStats{ClosedUnmerged: 17, FirstPassMerged: 6},
	}
	resp := governorPRModelsResponse{Window: "7d", Buckets: []governorPRModelBucket{{Model: "m", Configurations: []governorPRModelConfiguration{c}}}}
	got := buildGovernorPRModelsSummary(resp, effectiveModelsSample{MinMergedPRs: 5})
	r := got.Rows[0]
	if r.MergeRate == nil || math.Abs(*r.MergeRate-10.0/27.0) > 1e-9 {
		t.Fatalf("merge rate = %v, want 10/27 decided", r.MergeRate)
	}
	if r.DecidedPRs != 27 {
		t.Fatalf("decided PRs = %d, want 27", r.DecidedPRs)
	}
	if detail := float64(r.MergedPRs) / float64(r.PRs); math.Abs(detail-10.0/37.0) > 1e-9 {
		t.Fatalf("detail denominator = %v, want 10/37", detail)
	}
	if !strings.Contains(r.Reason, "Merged 37% of its decided PRs (10 of 27)") {
		t.Fatalf("reason = %q, want the decided denominator and its count", r.Reason)
	}
}

// Folding the rejection rate in and comparing intervals must not hide a
// genuinely poor row.
func TestPRModelSummaryPoorStaysPoor(t *testing.T) {
	resp := governorPRModelsResponse{Window: "7d", Buckets: []governorPRModelBucket{
		{Model: "baseline-model", Configurations: []governorPRModelConfiguration{summaryConfig("solo", 100, 80, 10)}},
		// 1 of 10 merged, 1 of 10 first pass: poor on every component.
		{Model: "poor-model", Configurations: []governorPRModelConfiguration{summaryConfig("solo", 10, 1, 40)}},
	}}
	got := buildGovernorPRModelsSummary(resp, effectiveModelsSample{MinMergedPRs: 5})
	r := summaryRow(t, got, "poor-model", "solo")
	if r.Verdict != prModelVerdictPoor {
		t.Fatalf("verdict = %s, want Poor (interval %v, baseline %v)", r.Verdict, r.ScoreInterval, got.Baseline)
	}
}

func TestPRModelSummaryDuration(t *testing.T) {
	for m, want := range map[int]string{0: "under a minute", 1: "1 minute", 30: "30 minutes", 62: "about an hour", 180: "about 3 hours", 3 * 24 * 60: "about 3 days"} {
		if got := prModelSummaryDuration(m); got != want {
			t.Errorf("duration(%d) = %q, want %q", m, got, want)
		}
	}
}

// The Governor card, Operations → Most effective models and MCP
// pr_models_read serve the same verdicts, reasons and numbers for a window,
// and the summary ignores the detailed view's ranking knobs.
func TestPRModelsSummaryParityAcrossSurfaces(t *testing.T) {
	s := covApiServer(t)
	dir := t.TempDir()
	s.SetContributorsDir(dir)
	if s.contributeHub != nil {
		s.contributeHub.taskRunLogFile = filepath.Join(dir, taskRunLogFileName)
	}
	now := time.Now().UTC()
	var prs []ghpkg.PullRequest
	for i := 1; i <= 12; i++ {
		model := "opus"
		if i > 8 {
			model = "sonnet"
		}
		prs = append(prs, ghpkg.PullRequest{Repo: "org/repo", Number: i, HiveAttributed: true, HiveModel: model, HiveBackend: "claude", CreatedAt: now.Add(-time.Hour), MergedAt: now, Rework: ghpkg.PRReworkStats{FirstPass: i%3 != 0, TimeToMergeMinutes: 30 + i}})
	}
	s.deps.Scheduler = metricsSchedulerStub{actionable: &ghpkg.ActionableResult{PRs: ghpkg.PRResult{Attributed: prs}}}

	read := func(h http.HandlerFunc, target string) []byte {
		rec := httptest.NewRecorder()
		h(rec, httptest.NewRequest(http.MethodGet, target, nil))
		if rec.Code != http.StatusOK {
			t.Fatalf("%s: status %d", target, rec.Code)
		}
		return rec.Body.Bytes()
	}
	governor := read(s.handleGovernorPRModels, "/api/governor/pr-models?window=7d&view=summary")
	knobs := read(s.handleGovernorPRModels, "/api/governor/pr-models?window=7d&view=summary&min_sample=100&sort=adjusted&failures=all")
	operations := read(s.handleContributeEffectiveModels, "/api/contribute/effective-models?window=7d&view=summary&filter=hive")
	var g, k, o governorPRModelsSummary
	for _, pair := range []struct {
		b []byte
		v *governorPRModelsSummary
	}{{governor, &g}, {knobs, &k}, {operations, &o}} {
		if err := json.Unmarshal(pair.b, pair.v); err != nil {
			t.Fatal(err)
		}
	}
	if g.View != prModelsViewSummary || len(g.Rows) != 2 {
		t.Fatalf("governor summary = %+v, want two rows", g)
	}
	if string(governor) != string(operations) || string(governor) != string(knobs) {
		t.Fatalf("summaries differ:\ngovernor   %s\noperations %s\nknobs      %s", governor, operations, knobs)
	}

	p := dashboardAdminMCPProvider{server: s, role: "owner", ownerVerified: true}
	got, err := p.Read(context.Background(), adminmcp.ToolPRModelsRead, map[string]any{"window": "7d", "view": "summary"})
	if err != nil {
		t.Fatal(err)
	}
	gotJSON, _ := json.Marshal(got)
	var want any
	_ = json.Unmarshal(governor, &want)
	wantJSON, _ := json.Marshal(want)
	if string(gotJSON) != string(wantJSON) {
		t.Fatalf("MCP summary differs from the dashboard's:\n got %s\nwant %s", gotJSON, wantJSON)
	}
}
