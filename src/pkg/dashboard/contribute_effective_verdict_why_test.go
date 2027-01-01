package dashboard

import (
	"encoding/json"
	"os/exec"
	"strings"
	"testing"
)

// TestContributeOperationsEffectiveVerdictsShowWhy runs the SHIPPED
// renderEffectiveVerdicts in node: each Operations row must say why it is
// Good, Mixed or Poor in the verdict color, like Governor > PRs by model, and
// a row from a hive that sends no short reason must keep its old reason line.
func TestContributeOperationsEffectiveVerdictsShowWhy(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not installed")
	}
	page := renderContributePage(t)
	var src strings.Builder
	for _, decl := range []string{
		"function effectiveVerdictValue(r,c){",
		"function effectiveVerdictBreakdown(r){",
		"function renderEffectiveVerdicts(d){",
	} {
		src.WriteString(extractJSFunc(t, page, decl))
		src.WriteString("\n")
	}
	script := `
function esc(s){return String(s==null?"":s).replace(/[&<>"']/g,function(c){return {"&":"&amp;","<":"&lt;",">":"&gt;","\"":"&quot;","'":"&#39;"}[c];});}
var effectiveVerdictLabels=[["good","Good"],["mixed","Mixed"],["poor","Poor"],["not_enough_data","Not enough data"]];
var effectiveVerdictColumns={merged_prs:"merged PRs"};
var mount={innerHTML:""};
var document={getElementById:function(){return mount;}};
` + src.String() + `
renderEffectiveVerdicts({min_merged_prs:5,columns:["merged_prs"],rows:[
  {model:"good-model",setup:"solo",configuration:"c1",verdict:"good",merged_prs:9,reason:"old good line",numbers:"good numbers",verdict_why:{text:"Good sentence.",data:"good data",short:"clearly better.",score_text:"Score 0.53–0.72",good_needs:"this model's bar for Good: 0.46 (based on how the other models did in the repos it worked in)"}},
  {model:"mixed-model",setup:"solo",configuration:"c2",verdict:"mixed",merged_prs:9,reason:"old mixed line",numbers:"mixed numbers",verdict_why:{text:"Mixed sentence.",data:"mixed data",short:"not clear <b>yet</b>.",score_text:"Score <i>0.4</i>"}},
  {model:"poor-model",setup:"solo",configuration:"c3",verdict:"poor",merged_prs:9,reason:"old poor line",numbers:"poor numbers",verdict_why:{text:"Poor sentence.",data:"poor data",short:"clearly worse."}},
  {model:"nodata-model",setup:"solo",configuration:"c5",verdict:"not_enough_data",merged_prs:1,reason:"few",verdict_why:{short:"too few."}},
  {model:"older-hive",setup:"solo",configuration:"c4",verdict:"mixed",merged_prs:9,reason:"old hive line"}
]});
console.log(JSON.stringify(mount.innerHTML));
`
	raw, err := exec.Command(node, "-e", script).CombinedOutput()
	if err != nil {
		t.Fatalf("node failed: %v\n%s", err, raw)
	}
	var html string
	if err := json.Unmarshal([]byte(strings.TrimSpace(string(raw))), &html); err != nil {
		t.Fatalf("decode node output %q: %v", raw, err)
	}
	for _, want := range []struct{ name, text string }{
		{"the Good reason", `<div class="effective-sub effective-verdict-why"><b>Good:</b> clearly better.</div>`},
		{"the Mixed reason, escaped", `<div class="effective-sub effective-verdict-why"><b>Mixed:</b> not clear &lt;b&gt;yet&lt;/b&gt;.</div>`},
		{"the Poor reason", `<div class="effective-sub effective-verdict-why"><b>Poor:</b> clearly worse.</div>`},
		{"the Not-enough-data reason", `<div class="effective-sub effective-verdict-why"><b>Not enough data:</b> too few.</div>`},
		{"the Good score line", `<div class="effective-sub effective-verdict-score"><b>Score 0.53–0.72</b> &middot; this model&#39;s bar for Good: 0.46 (based on how the other models did in the repos it worked in)</div>`},
		{"the score alone, escaped, when nothing is to beat", `<div class="effective-sub effective-verdict-score"><b>Score &lt;i&gt;0.4&lt;/i&gt;</b></div>`},
		{"the numbers line", `<div class="effective-sub">good numbers</div>`},
		{"the full sentence in the hover text", "title=\"c1\nGood sentence.\ngood data\""},
		{"the old reason of a row without a short reason", `<div class="effective-sub">old hive line</div>`},
		{"the per-model bar note", "Each model has its own bar, set by the other models' results in the repos it worked in. To be Good, its whole score range must be above its bar. Bars differ between models, so don't use them to rank models."},
	} {
		if !strings.Contains(html, want.text) {
			t.Errorf("Operations verdict rows do not show %s", want.name)
		}
	}
	if strings.Contains(html, "old good line") {
		t.Errorf("a row with a short reason still shows the old reason line")
	}
	if got := strings.Count(html, "effective-verdict-why"); got != 4 {
		t.Errorf("rows with a short reason line = %d, want 4", got)
	}
	if got := strings.Count(html, "effective-verdict-score"); got != 2 {
		t.Errorf("rows with a score line = %d, want 2", got)
	}
	for _, rule := range []string{
		".verdict-good .effective-verdict-score b{color:var(--cc-green)}",
		".verdict-good .effective-verdict-why{color:var(--cc-green)}",
		".verdict-mixed .effective-verdict-why{color:var(--cc-amber,var(--text-muted))}",
		".verdict-poor .effective-verdict-why{color:var(--cc-red,var(--text-muted))}",
	} {
		if !strings.Contains(page, rule) {
			t.Errorf("the contribute page has no rule %q", rule)
		}
	}
}
