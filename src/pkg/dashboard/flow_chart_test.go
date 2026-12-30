package dashboard

import (
	"encoding/json"
	"fmt"
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

var flowTestNow = time.Date(2026, 12, 29, 12, 0, 0, 0, time.UTC)

func flowTestInputs(prs ...ghpkg.PullRequest) flowInputs {
	return flowInputs{Now: flowTestNow, From: flowTestNow.Add(-7 * 24 * time.Hour), To: flowTestNow, Qualify: func(r string) string { return r }, PRs: prs}
}

// flowPaths is the chart's paths by their labels.
func flowPaths(c FlowChart) map[string]float64 {
	label := map[string]string{}
	for _, n := range c.Nodes {
		label[n.ID] = n.Label
	}
	out := map[string]float64{}
	for _, p := range c.Paths {
		var names []string
		for _, id := range p.Nodes {
			names = append(names, label[id])
		}
		out[strings.Join(names, " > ")] += p.Value
	}
	return out
}

func flowTotal(c FlowChart) float64 {
	total := 0.0
	for _, p := range c.Paths {
		total += p.Value
	}
	return total
}

// checkFlow holds for every chart: a path names one known band per column, left
// to right, and every band has a name, a meaning and a known tone.
func checkFlow(t *testing.T, c FlowChart) {
	t.Helper()
	column := map[string]int{}
	for _, n := range c.Nodes {
		if _, twice := column[n.ID]; twice || n.Label == "" || n.Definition == "" || n.Column < 0 || n.Column >= len(c.Columns) {
			t.Errorf("%s: band %+v", c.ID, n)
		}
		switch n.Tone {
		case flowToneSource, flowToneGood, flowToneWaiting, flowToneLost, flowToneOther:
		default:
			t.Errorf("%s: tone of %s = %q", c.ID, n.ID, n.Tone)
		}
		column[n.ID] = n.Column
	}
	used := map[string]bool{}
	for _, p := range c.Paths {
		last := -1
		for _, id := range p.Nodes {
			at, ok := column[id]
			if !ok || at <= last || p.Value <= 0 {
				t.Errorf("%s: path %+v", c.ID, p)
			}
			last, used[id] = at, true
		}
	}
	if len(used) != len(c.Nodes) {
		t.Errorf("%s: %d bands, %d on a path", c.ID, len(c.Nodes), len(used))
	}
	if c.ID == "" || c.Title == "" || c.Unit == "" || c.Units == "" || c.Headline == "" || c.Caption == "" || c.Source == "" {
		t.Errorf("%s: words missing: %+v", c.ID, c)
	}
}

func TestBuildModelFlow(t *testing.T) {
	opened := flowTestNow.Add(-48 * time.Hour)
	merged := opened.Add(time.Hour)
	pr := func(n int, set func(*ghpkg.PullRequest)) ghpkg.PullRequest {
		p := ghpkg.PullRequest{Repo: "o/r", Number: n, Title: fmt.Sprint("Change ", n), CreatedAt: opened, HiveAttributed: true, HiveAgent: "scanner", HiveModel: "claude-opus-5-5"}
		if set != nil {
			set(&p)
		}
		return p
	}
	closed := func(p *ghpkg.PullRequest) { p.State, p.ClosedAt = "closed", merged }
	prs := []ghpkg.PullRequest{
		pr(1, func(p *ghpkg.PullRequest) { p.MergedAt = merged; p.Rework.FirstPass = true }),
		pr(2, func(p *ghpkg.PullRequest) { // the same model in another spelling
			p.MergedAt, p.HiveModel, p.Rework.ReviewRounds = merged, "anthropic/claude-opus-5.5", 2
		}),
		pr(3, func(p *ghpkg.PullRequest) { p.HiveModel = "none" }),
		pr(4, func(p *ghpkg.PullRequest) { closed(p); p.HiveAgent = "contributor"; p.Rework.FirstReviewAt = merged }),
		pr(5, func(p *ghpkg.PullRequest) { closed(p); p.Rework.FollowUpCommits = 1 }),
		pr(6, func(p *ghpkg.PullRequest) { p.Supersedes, p.MergedAt = 5, merged; p.Rework.FirstPass = true }),
		pr(7, func(p *ghpkg.PullRequest) { closed(p); p.Labels = []string{ghpkg.DuplicateLabel} }),
		pr(8, func(p *ghpkg.PullRequest) {
			p.Reverts, p.MergedAt = "o/r#2", merged.Add(time.Hour)
			p.Rework.FirstPass = true
		}),
		pr(9, func(p *ghpkg.PullRequest) { // a person's own, whatever model it claims
			p.HiveAttributed, p.OutsideQueue, p.MergedAt = false, true, merged
		}),
		pr(10, func(p *ghpkg.PullRequest) { p.HiveAttributed = false }),                  // nobody the hive knows
		pr(11, func(p *ghpkg.PullRequest) { p.CreatedAt = flowTestNow.Add(-9e6 * 1e9) }), // before the window
		pr(12, func(p *ghpkg.PullRequest) { p.Repo = "o/other" }),
	}
	in := flowTestInputs(prs...)
	in.OpenItems = []ghpkg.PullRequest{{Repo: "o/r", Number: 90, Supersedes: 4}} // nobody the hive knows replaced it
	in.Repos = []string{"O/R"}
	in.PRsFrom = flowTestNow.Add(-24 * time.Hour)
	c := buildModelFlow(in)
	checkFlow(t, c)
	want := map[string]float64{
		"Scanner > claude-opus-5.5 > No rework > Merged":                                 3,
		"Scanner > claude-opus-5.5 > Reworked > Merged, then reverted":                   1,
		"Scanner > Model not known > Rework not measured > Still open":                   1,
		"Workers, role not named > claude-opus-5.5 > No rework > Replaced by another": 1,
		"Scanner > claude-opus-5.5 > Reworked > Replaced by another":                     1,
		"Scanner > claude-opus-5.5 > Rework not measured > Closed as duplicate":          1,
		"People, outside the queue > Model not known > Rework not measured > Merged":     1,
	}
	got := flowPaths(c)
	for k, v := range want {
		if got[k] != v {
			t.Errorf("%s = %v, want %v", k, got[k], v)
		}
		delete(got, k)
	}
	if len(got) != 0 {
		t.Errorf("more than expected: %v", got)
	}
	if c.Headline != "4 of 9 pull requests have merged, 44%. 3 of them needed no rework." {
		t.Errorf("headline = %q", c.Headline)
	}
	if len(c.Coverage) != 2 || c.Coverage[0].Known != 7 || c.Coverage[0].Total != 9 || c.Coverage[1].Known != 7 {
		t.Errorf("coverage = %+v", c.Coverage)
	}
	if len(c.Notes) != 1 || !strings.Contains(c.Notes[0], "28 Dec 2026") {
		t.Errorf("notes = %v", c.Notes)
	}
}

func TestModelFlowOfNothing(t *testing.T) {
	c := buildModelFlow(flowTestInputs())
	if len(c.Nodes) != 0 || len(c.Paths) != 0 || c.Nodes == nil || !strings.HasPrefix(c.Headline, "No pull requests") {
		t.Errorf("chart = %+v", c)
	}
}

// Past the named ones, a column has one band for the rest and loses nothing,
// and what is not known keeps its own band at the end.
func TestFlowNamesTheLargest(t *testing.T) {
	b := newFlowBuilder()
	total := 0.0
	for i := range flowNamedMax + 3 {
		b.add(float64(i+1), FlowNode{ID: fmt.Sprint("m", i), Label: fmt.Sprint("m", i), Tone: flowToneSource, Definition: "d"}, flowReworkNone)
		total += float64(i + 1)
	}
	b.add(100, FlowNode{ID: "unknown", Label: "Not known", Tone: flowToneOther, Definition: "d"}, flowReworkNone)
	c := FlowChart{ID: "t", Title: "t", Unit: "u", Units: "us", Headline: "h", Caption: "c", Source: "s", Columns: []string{"a", "b", "c"}}
	b.into(&c, map[int]string{0: "models"}, []FlowNode{flowReworkNone})
	checkFlow(t, c)
	if flowTotal(c) != total+100 {
		t.Errorf("total = %v, want %v", flowTotal(c), total+100)
	}
	if len(c.Nodes) != flowNamedMax+3 || c.Nodes[0].Label != "m10" || c.Nodes[flowNamedMax].Label != "Other models" || c.Nodes[flowNamedMax+1].Label != "Not known" {
		t.Errorf("bands = %+v", c.Nodes)
	}
	if got := flowPaths(c)["Other models > No rework"]; got != 1+2+3 {
		t.Errorf("the rest = %v", got)
	}
}

func TestHandleFlowCharts(t *testing.T) {
	s := newTestServer()
	s.deps = &Dependencies{Config: &config.Config{}}
	get := func(query string) (int, FlowCharts) {
		w := httptest.NewRecorder()
		s.handleFlowCharts(w, httptest.NewRequest(http.MethodGet, "/api/flow-charts"+query, nil))
		var dto FlowCharts
		_ = json.Unmarshal(w.Body.Bytes(), &dto)
		return w.Code, dto
	}
	code, dto := get("?hours=168&repo=o/r")
	if code != http.StatusOK || len(dto.Charts) != len(flowCharts) {
		t.Fatalf("code %d, %d charts", code, len(dto.Charts))
	}
	for _, c := range dto.Charts {
		if c.Headline == "" || c.From == nil || c.To == nil || c.AsOf == nil || c.To.Sub(*c.From) != 168*time.Hour {
			t.Errorf("%s = %+v", c.ID, c)
		}
	}
	if code, _ = get("?hours=5"); code != http.StatusBadRequest {
		t.Errorf("a window that is not offered = %d", code)
	}
	if _, again := get("?hours=168&repo=O/R"); !again.Charts[0].AsOf.Equal(*dto.Charts[0].AsOf) {
		t.Error("the same selection is answered from the cache")
	}
}
