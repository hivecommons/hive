package dashboard

import (
	"fmt"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// A model is compared with the other models, not partly with itself: with most
// of the hive's PRs, big-model used to be most of its own baseline and read
// Mixed at half the first-pass rate of everyone else.
func TestPRModelVerdictComparesWithTheOtherModelsOnly(t *testing.T) {
	now := time.Now().UTC()
	four := []string{"a1", "a2", "a3", "a4"}
	summaries := func(bigFirst, restFirst int) map[string]governorPRModelsSummary {
		prs := breadthPRs("big-model", "org/a", 1, 300, bigFirst, four, now)
		prs = append(prs, breadthPRs("rest-model", "org/a", 1000, 60, restFirst, four, now)...)
		perRepo, pooled := breadthSummary(t, prs, now)
		return map[string]governorPRModelsSummary{"per repo": perRepo, "pooled": pooled}
	}

	for scope, s := range summaries(120, 51) {
		big, rest := breadthRow(t, s, "big-model"), breadthRow(t, s, "rest-model")
		if big.Verdict != prModelVerdictPoor || rest.Verdict != prModelVerdictGood {
			t.Errorf("%s: big-model is %s and rest-model %s, want poor and good", scope, big.Verdict, rest.Verdict)
		}
		low, high, _ := prModelSummaryCounts{merged: 60, firstPass: 51}.interval()
		if want := []float64{low, high}; fmt.Sprint(big.BaselineInterval) != fmt.Sprint(want) {
			t.Errorf("%s: big-model baseline = %v, want rest-model's own %v", scope, big.BaselineInterval, want)
		}
		// The baseline in the header still counts every model.
		if s.BaselineCounts.Merged != 360 || s.BaselineCounts.FirstPass != 171 {
			t.Errorf("%s: baseline counts = %+v, want all 360 merged PRs", scope, s.BaselineCounts)
		}
	}

	// Equal rates: five times the PRs alone is not better.
	for scope, s := range summaries(210, 42) {
		for _, model := range []string{"big-model", "rest-model"} {
			if r := breadthRow(t, s, model); r.Verdict != prModelVerdictMixed {
				t.Errorf("%s: %s is %s at the same rate as the other model, want mixed", scope, model, r.Verdict)
			}
		}
	}

	// Nine merged PRs by others in org/b, and none in org/a, are too few: both
	// repos keep their whole pool, 40 of 40 and 49 of 49 merged.
	prs := breadthPRs("big-model", "org/a", 1, 40, 20, four, now)
	prs = append(prs, breadthPRs("big-model", "org/b", 1, 40, 20, four, now)...)
	prs = append(prs, breadthPRs("rest-model", "org/b", 100, 9, 9, four, now)...)
	few, _ := breadthSummary(t, prs, now)
	low, high, _ := prModelSummaryCounts{merged: 89, firstPass: 49}.interval()
	if r := breadthRow(t, few, "big-model"); r.Verdict != prModelVerdictMixed || fmt.Sprint(r.BaselineInterval) != fmt.Sprint([]float64{low, high}) {
		t.Errorf("with 9 other PRs big-model is %s against %v, want mixed against the whole pool [%v %v]", r.Verdict, r.BaselineInterval, low, high)
	}
}

// The runs and rework runs of the row are left out of its baseline too.
func TestPRModelBaselineLeavesOutTheRowsOwnRuns(t *testing.T) {
	resp := governorPRModelsResponse{Window: "7d", Buckets: []governorPRModelBucket{
		{Model: "big-model", Effectiveness: summaryEff(200, 0, 40, 60, 140), Configurations: []governorPRModelConfiguration{summaryConfig("solo", 150, 100, 10)}},
		{Model: "rest-model", Effectiveness: summaryEff(40, 0, 2, 30, 10), Configurations: []governorPRModelConfiguration{summaryConfig("solo", 60, 51, 5)}},
	}}
	got := buildGovernorPRModelsSummary(resp, effectiveModelsSample{MinMergedPRs: 5})
	low, high, _ := prModelSummaryCounts{merged: 60, firstPass: 51, closed: 5, runs: 40, empty: 2, reworkKnown: 40, reworkNoPush: 10}.interval()
	if r := summaryRow(t, got, "big-model", "solo"); fmt.Sprint(r.BaselineInterval) != fmt.Sprint([]float64{low, high}) {
		t.Errorf("big-model baseline = %v, want rest-model's PRs and runs only [%v %v]", r.BaselineInterval, low, high)
	}
}

// The page says in plain words what a model is compared with, and why.
func TestPRModelsPageExplainsTheBaseline(t *testing.T) {
	node := requireNode(t)
	html := indexHTML(t)
	start := strings.Index(html, "    // PRs by model verdict summary (#22628)")
	end := strings.Index(html, "    function governorPRModelsSummaryCounts() {")
	if start < 0 || end < start {
		t.Fatal("PRs by model summary code not found in index.html")
	}
	script := `
const window = { location: { search: '' } };
let govPRModelsWindow = '7d';
const escapeHtml = s => String(s).replace(/[&<>"']/g, c => '&#' + c.charCodeAt(0) + ';');
const formatFixTime = m => m + 'm';
` + html[start:end] + `
govPRModelsSummaryData = { window: '7d', min_merged_prs: 10, columns: ['merged_prs'], rows: [{ model: 'a', verdict: 'good', reason: 'r', merged_prs: 20 }] };
process.stdout.write(governorPRModelsSummaryHtml());
`
	out, err := exec.Command(node, "-e", script).CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	for _, want := range []string{
		"Each model has its own bar, set by the other models&#39; results in the repos it worked in.",
		"To be Good, its whole score range must be above its bar.",
		"Bars differ between models, so don&#39;t use them to rank models.",
	} {
		if !strings.Contains(string(out), want) {
			t.Errorf("the PRs by model page does not say: %s", want)
		}
	}
	if !strings.Contains(prModelVerdictRule, "compared with the other models only") {
		t.Error("the baseline's hover text does not say that a model's own PRs are left out")
	}
}
