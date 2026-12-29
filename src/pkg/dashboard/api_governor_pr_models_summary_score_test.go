package dashboard

import (
	"fmt"
	"os/exec"
	"strings"
	"testing"
	"time"
)

// Each judged model carries its score and the figure it must be above to be
// Good, as numbers and as the line the page shows.
func TestPRModelVerdictWhyCarriesTheScoreLine(t *testing.T) {
	now := time.Now().UTC()
	four := []string{"a1", "a2", "a3", "a4"}
	prs := breadthPRs("big-model", "org/a", 1, 300, 210, four, now)
	prs = append(prs, breadthPRs("rest-model", "org/a", 1000, 60, 42, four, now)...)
	perRepo, pooled := breadthSummary(t, prs, now)

	// big-model is above the baseline's lowest, but not above the figure at
	// the sample size of all models together, which is the one Good needs.
	low, _, _ := prModelSummaryCounts{merged: 360, firstPass: 252}.interval()
	big := breadthRow(t, perRepo, "big-model").VerdictWhy
	if fmt.Sprintf("%.3f", big.GoodAbove) != fmt.Sprintf("%.3f", low) {
		t.Fatalf("big-model good_above = %.3f, want %.3f", big.GoodAbove, low)
	}
	// Both round to 0.64, so the line shows a third digit.
	if want := fmt.Sprintf("Score %.3f–%.3f", big.ScoreInterval[0], big.ScoreInterval[1]); big.ScoreText != want {
		t.Errorf("big-model score_text = %q, want %q", big.ScoreText, want)
	}
	if want := fmt.Sprintf("all of it must be above %.3f to be Good (the cautious score of the other models in the same repos)", low); big.GoodNeeds != want {
		t.Errorf("big-model good_needs = %q, want %q", big.GoodNeeds, want)
	}
	if w := breadthRow(t, pooled, "big-model").VerdictWhy; !strings.HasSuffix(w.GoodNeeds, "(the cautious score of the other models in this hive)") {
		t.Errorf("pooled good_needs = %q, want it to name this hive", w.GoodNeeds)
	}

	resp := governorPRModelsResponse{Window: "7d", Buckets: []governorPRModelBucket{
		{Model: "good-model", Configurations: []governorPRModelConfiguration{summaryConfig("solo", 40, 38, 2)}},
		{Model: "poor-model", Configurations: []governorPRModelConfiguration{summaryConfig("solo", 40, 5, 30)}},
		{Model: "small-model", Configurations: []governorPRModelConfiguration{summaryConfig("solo", 3, 3, 0)}},
	}}
	got := buildGovernorPRModelsSummary(resp, effectiveModelsSample{MinMergedPRs: 5})
	good, poor := summaryRow(t, got, "good-model", "solo"), summaryRow(t, got, "poor-model", "solo")
	if good.Verdict != prModelVerdictGood || good.ScoreInterval[0] <= good.VerdictWhy.GoodAbove {
		t.Errorf("good-model is %s with %v against %v, want good and above it", good.Verdict, good.ScoreInterval, good.VerdictWhy.GoodAbove)
	}
	if want := "Score " + prModelSummaryRange(good.ScoreInterval[0], good.ScoreInterval[1]); good.VerdictWhy.ScoreText != want {
		t.Errorf("good-model score_text = %q, want %q", good.VerdictWhy.ScoreText, want)
	}
	if poor.Verdict != prModelVerdictPoor || poor.ScoreInterval[1] >= poor.VerdictWhy.GoodAbove {
		t.Errorf("poor-model is %s with %v against %v, want poor and below it", poor.Verdict, poor.ScoreInterval, poor.VerdictWhy.GoodAbove)
	}
	if w := summaryRow(t, got, "small-model", "solo").VerdictWhy; w.ScoreText != "" || w.GoodNeeds != "" || w.GoodAbove != 0 {
		t.Errorf("small-model why = %+v, want no score line below the minimum sample", w)
	}

	// Without a usable baseline there is a score, but nothing to beat.
	none := buildGovernorPRModelsSummary(governorPRModelsResponse{Window: "7d", Buckets: []governorPRModelBucket{
		{Model: "a", Configurations: []governorPRModelConfiguration{summaryConfig("solo", 10, 0, 0)}},
		{Model: "b", Configurations: []governorPRModelConfiguration{summaryConfig("solo", 10, 0, 0)}},
	}}, effectiveModelsSample{MinMergedPRs: 5})
	if w := summaryRow(t, none, "a", "solo").VerdictWhy; !strings.HasPrefix(w.ScoreText, "Score 0.00–") || w.GoodNeeds != "" || w.GoodAbove != 0 {
		t.Errorf("without a baseline why = %+v, want a score and nothing to beat", w)
	}
}

// The page shows the score line under the verdict, in the verdict's color.
func TestPRModelsPageShowsTheScoreLine(t *testing.T) {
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
const row = (model, verdict, why) => ({ model, heading: model, setup: 'solo', configuration: 'cfg', verdict, merged_prs: 20, verdict_why: { text: 't', data: 'd', short: 'short.', ...why } });
govPRModelsSummaryData = { window: '7d', min_merged_prs: 10, columns: ['merged_prs'], rows: [
  row('a', 'good', { score_text: 'Score 0.51–0.63', good_needs: 'must beat <0.44>' }),
  row('b', 'mixed', { score_text: 'Score 0.00–0.31' }),
  row('c', 'not_enough_data', {}),
] };
process.stdout.write(governorPRModelsSummaryHtml());
`
	out, err := exec.Command(node, "-e", script).CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	page := string(out)
	const line = `<span class="gov-pr-verdict-sr-only"> d</span></div><div class="gov-pr-model-sub gov-pr-verdict-score">`
	for _, want := range []string{
		line + `<b>Score 0.51–0.63</b> · must beat &#60;0.44&#62;</div>`,
		line + `<b>Score 0.00–0.31</b></div>`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the PRs by model page does not contain %s", want)
		}
	}
	if n := strings.Count(page, "gov-pr-verdict-score"); n != 2 {
		t.Errorf("%d score lines, want 2: a model that is not judged has none", n)
	}
	for _, rule := range []string{
		".verdict-good .gov-pr-verdict-score b { color:var(--green); }",
		".verdict-mixed .gov-pr-verdict-score b { color:var(--amber); }",
		".verdict-poor .gov-pr-verdict-score b { color:var(--red); }",
	} {
		if !strings.Contains(html, rule) {
			t.Errorf("the score has no verdict color: missing %s", rule)
		}
	}
}
