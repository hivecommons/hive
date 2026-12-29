package dashboard

import (
	"os"
	"regexp"
	"strings"
	"testing"
)

// The Baseline line of Governor → PRs by model has a short tooltip and its own
// "?" mark. The full verdict rule is several hundred words: as a tooltip the
// browser cuts it off, so it must not come back there.

const baselineHelpMaxWords = 60

func renderBaselineLine(t *testing.T, summary string) string {
	t.Helper()
	html := indexHTML(t)
	return string(runNodeOutput11569(t, `
function escapeHtml(s) { return String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'); }
const DASHBOARD_HELP_CLICK_LINE = 'CLICK-LINE';
function settingHelpMark(page, anchor, label, tipHtml) { return '[mark ' + page + '#' + anchor + ' ' + label + ': ' + tipHtml + ']'; }
`+jsFunc(t, html, "governorPRModelSummaryPercent")+"\n"+jsFunc(t, html, "governorPRModelsSummaryBaselineHtml")+`
process.stdout.write(governorPRModelsSummaryBaselineHtml(`+summary+`));
`))
}

func TestPRModelsBaselineLineHasShortHelp(t *testing.T) {
	for name, tc := range map[string]struct{ summary, text string }{
		"available": {
			`{ rule: 'FULL-VERDICT-RULE', baseline: 0.679, baseline_first_pass: 0.76, baseline_interval: [0.6, 0.7], baseline_scope: 'repo' }`,
			"Baseline: first pass 76% · effectiveness 0.679 (comparisons per repo)",
		},
		"unavailable": {
			`{ rule: 'FULL-VERDICT-RULE', baseline: 0, baseline_first_pass: 0, baseline_interval: [0, 0.2] }`,
			"Baseline: unavailable",
		},
	} {
		t.Run(name, func(t *testing.T) {
			out := renderBaselineLine(t, tc.summary)
			if strings.Contains(out, "FULL-VERDICT-RULE") {
				t.Fatalf("the Baseline tooltip is the full verdict rule, want a short explanation: %s", out)
			}
			if !strings.Contains(out, ">"+tc.text+"</span>") {
				t.Errorf("Baseline text changed, want %q in: %s", tc.text, out)
			}
			m := regexp.MustCompile(`title="([^"]+)"`).FindStringSubmatch(out)
			if m == nil {
				t.Fatalf("the Baseline text has no tooltip: %s", out)
			}
			if n := len(strings.Fields(m[1])); n > baselineHelpMaxWords {
				t.Errorf("the Baseline tooltip has %d words, want at most %d", n, baselineHelpMaxWords)
			}
			for _, want := range []string{"First pass", "Effectiveness"} {
				if !strings.Contains(m[1], want) {
					t.Errorf("the Baseline tooltip does not explain %q: %s", want, m[1])
				}
			}
			if !strings.Contains(out, "</span>[mark model-rankings#the-baseline-line Baseline: "+m[1]) || !strings.Contains(out, "CLICK-LINE") {
				t.Errorf("the Baseline line has no \"?\" mark with the same text and the click line: %s", out)
			}
		})
	}
}

func TestPRModelsBaselineHelpPageExplainsTheNumbers(t *testing.T) {
	raw, err := os.ReadFile("../../docs/model-rankings.md")
	if err != nil {
		t.Fatal(err)
	}
	_, section, ok := strings.Cut(string(raw), "\n## The Baseline line\n")
	if !ok {
		t.Fatal(`model-rankings.md has no "## The Baseline line" section`)
	}
	section, _, _ = strings.Cut(section, "\n## ")
	for _, want := range []string{"**First pass**", "**Effectiveness**", "**Comparisons per repo**", "**Unavailable**", "0.76 × 0.95 × 0.94 = 0.679"} {
		if !strings.Contains(section, want) {
			t.Errorf("the Baseline section does not explain %q", want)
		}
	}
}
