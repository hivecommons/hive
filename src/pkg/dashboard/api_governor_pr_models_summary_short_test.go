package dashboard

import (
	"os/exec"
	"strings"
	"testing"
	"time"
)

// Each row carries its reason as one short line, and its numbers without the
// clauses that line already says.
func TestPRModelSummaryRowsCarryAShortReason(t *testing.T) {
	now := time.Now().UTC()
	prs := breadthPRs("solo-model", "org/a", 1, 30, 29, []string{"alice"}, now)
	prs = append(prs, breadthPRs("broad-model", "org/a", 100, 30, 10, []string{"bob", "carol", "dave", "erin", "alice"}, now)...)
	prs = append(prs, breadthPRs("small-model", "org/a", 200, 3, 3, []string{"bob"}, now)...)
	got, _ := breadthSummary(t, prs, now)

	solo := breadthRow(t, got, "solo-model")
	if want := "its numbers alone would be Good, but all its PRs come from one person."; solo.VerdictWhy.Short != want {
		t.Fatalf("short reason = %q, want %q", solo.VerdictWhy.Short, want)
	}
	if solo.Numbers == "" || strings.Contains(solo.Numbers, "contributor") || !strings.HasSuffix(solo.Reason, "; "+solo.Numbers) {
		t.Fatalf("numbers = %q, want the reason %q without its contributor clause", solo.Numbers, solo.Reason)
	}
	small := breadthRow(t, got, "small-model")
	if want := "3 merged PRs of the 5 needed."; small.VerdictWhy.Short != want || small.Numbers != "" {
		t.Fatalf("small row = %q with numbers %q, want %q and no numbers", small.VerdictWhy.Short, small.Numbers, want)
	}
}

// The short line of a Poor row does not name the contributor, so its numbers
// keep that clause.
func TestPRModelSummaryPoorRowNumbersNameTheContributor(t *testing.T) {
	now := time.Now().UTC()
	prs := breadthPRs("solo-model", "org/a", 1, 30, 3, []string{"alice"}, now)
	prs = append(prs, breadthPRs("broad-model", "org/a", 100, 60, 55, []string{"bob", "carol", "dave", "erin", "alice"}, now)...)
	got, _ := breadthSummary(t, prs, now)

	solo := breadthRow(t, got, "solo-model")
	if solo.Verdict != prModelVerdictPoor || strings.Contains(solo.VerdictWhy.Short, "person") {
		t.Fatalf("solo row = %s, short %q, want poor without a contributor clause", solo.Verdict, solo.VerdictWhy.Short)
	}
	if !strings.HasPrefix(solo.Numbers, "1 contributor: this mostly measures that contributor; ") || solo.Numbers != solo.Reason {
		t.Fatalf("numbers = %q, want the reason %q with its contributor clause", solo.Numbers, solo.Reason)
	}
}

func TestPRModelVerdictShortPerCode(t *testing.T) {
	rate := 0.61
	for _, tc := range []struct {
		name string
		row  governorPRModelSummaryRow
		why  governorPRModelVerdictWhy
		want string
	}{
		{"good", governorPRModelSummaryRow{}, governorPRModelVerdictWhy{Code: prModelWhyGood},
			"clearly better than the baseline, even on a cautious estimate."},
		{"good, first pass below", governorPRModelSummaryRow{FirstPassRate: &rate, BaselineFirstPassInterval: []float64{0.66, 0.71}}, governorPRModelVerdictWhy{Code: prModelWhyGood},
			"clearly better than the baseline overall, though its first-try rate is below it."},
		{"overlap", governorPRModelSummaryRow{}, governorPRModelVerdictWhy{Code: prModelWhyMixedOverlap, Codes: []string{prModelWhyMixedOverlap}},
			"not clearly better or worse than the baseline yet."},
		{"overlap, concentrated", governorPRModelSummaryRow{}, governorPRModelVerdictWhy{Code: prModelWhyMixedOverlap, Codes: []string{prModelWhyMixedOverlap, prModelWhyMixedConcentrated}, Contributors: 3, TopContributorShare: 0.86},
			"not clearly better than the baseline yet, and 86% of its PRs come from one person."},
		{"would be good", governorPRModelSummaryRow{}, governorPRModelVerdictWhy{Code: prModelWhyMixedConcentrated, Contributors: 2, TopContributorShare: 0.995},
			"its numbers alone would be Good, but nearly all its PRs come from one person."},
		{"poor", governorPRModelSummaryRow{}, governorPRModelVerdictWhy{Code: prModelWhyPoor},
			"clearly worse than the baseline, even on a generous estimate."},
		{"no baseline", governorPRModelSummaryRow{}, governorPRModelVerdictWhy{Code: prModelWhyBaselineUnavailable},
			"the hive's baseline is unavailable this window, so there is nothing to compare it with."},
		{"misspelling", governorPRModelSummaryRow{ProbableDuplicateOf: "glm-5.3"}, governorPRModelVerdictWhy{Code: prModelWhyNotEnoughData},
			"this looks like a misspelling of glm-5.3."},
		{"too few runs", governorPRModelSummaryRow{}, governorPRModelVerdictWhy{Code: prModelWhyNotEnoughData, Runs: 1, MinRuns: 10},
			"1 run of the 10 needed."},
		{"no model", governorPRModelSummaryRow{}, governorPRModelVerdictWhy{Code: prModelWhyNotEnoughData},
			"no model was recorded on these PRs."},
	} {
		if got := prModelVerdictShort(tc.row, tc.why); got != tc.want {
			t.Errorf("%s: short reason = %q, want %q", tc.name, got, tc.want)
		}
	}
}

// The page shows the short reason under the model name, and drops the longer
// line's repeats. A row from an older hive, without one, looks as before.
func TestPRModelsPageShowsTheShortReason(t *testing.T) {
	node := requireNode(t)
	html := indexHTML(t)
	start := strings.Index(html, "    // PRs by model verdict summary (#22628)")
	end := strings.Index(html, "    function governorPRModelsSummaryCounts() {")
	if start < 0 || end < start {
		t.Fatal("PRs by model summary code not found in index.html")
	}
	for _, rule := range []string{
		".verdict-good .gov-pr-verdict-why { color:var(--green); }",
		".verdict-mixed .gov-pr-verdict-why { color:var(--amber); }",
		".verdict-poor .gov-pr-verdict-why { color:var(--red); }",
	} {
		if !strings.Contains(html, rule) {
			t.Errorf("the short reason has no verdict color: missing %s", rule)
		}
	}
	script := `
const window = { location: { search: '' } };
let govPRModelsWindow = '7d';
const escapeHtml = s => String(s).replace(/[&<>"']/g, c => '&#' + c.charCodeAt(0) + ';');
const formatFixTime = m => m + 'm';
` + html[start:end] + `
const row = (model, verdict, short, numbers) => ({ model, heading: model, setup: 'solo', configuration: 'cfg', verdict, reason: 'full reason', numbers, merged_prs: 20, verdict_why: { text: 'long text', data: 'the data', short } });
govPRModelsSummaryData = { window: '7d', min_merged_prs: 10, columns: ['merged_prs'], rows: [
  row('a', 'good', 'clearly better.', 'Merged 97%'),
  row('b', 'not_enough_data', '4 merged PRs of the 10 needed.', undefined),
  row('c', 'mixed', undefined, undefined),
] };
process.stdout.write(governorPRModelsSummaryHtml());
`
	out, err := exec.Command(node, "-e", script).CombinedOutput()
	if err != nil {
		t.Fatalf("node: %v\n%s", err, out)
	}
	page := string(out)
	const why = `<div class="gov-pr-model-sub gov-pr-verdict-why">`
	const config = `<div class="gov-pr-model-sub gov-pr-verdict-config">cfg</div>`
	const reason = `<div class="gov-pr-model-sub gov-pr-verdict-reason">`
	const data = `<span class="gov-pr-verdict-sr-only"> the data</span></div>`
	for _, want := range []string{
		why + `<b>Good:</b> clearly better.` + data + config + reason + `Merged 97%</div></div>`,
		why + `<b>Not enough data:</b> 4 merged PRs of the 10 needed.` + data + config + `</div>`,
		config + reason + `<span class="gov-pr-verdict-sr-only">long text the data </span>full reason</div></div>`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("the PRs by model page does not contain %s", want)
		}
	}
}
