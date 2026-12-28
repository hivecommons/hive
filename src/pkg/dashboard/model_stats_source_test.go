package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"path/filepath"
	"reflect"
	"strconv"
	"strings"
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

type modelStatsSourceView struct {
	Filter string `json:"filter"`
	Agent  string `json:"agent"`
	Agents []struct {
		Agent string `json:"agent"`
		PRs   int    `json:"prs"`
	} `json:"agents"`
	Rows []struct {
		Model   string `json:"model"`
		PRs     int    `json:"prs"`
		Verdict string `json:"verdict"`
		Reason  string `json:"reason"`
	} `json:"rows"`
	Buckets []struct {
		Model string `json:"model"`
		PRs   int    `json:"prs"`
	} `json:"buckets"`
	Ranked []struct {
		Model string `json:"model"`
		PRs   int    `json:"prs"`
	} `json:"ranked"`
	Rule                  string `json:"rule"`
	ContributorComparison []any  `json:"contributor_comparison"`
}

func (v modelStatsSourceView) prs() map[string]int {
	out := map[string]int{}
	for _, r := range v.Rows {
		out[r.Model] = r.PRs
	}
	for _, r := range v.Buckets {
		out[r.Model] = r.PRs
	}
	for _, r := range v.Ranked {
		out[r.Model] = r.PRs
	}
	return out
}

// modelStatsSourceServer has 110 merged PRs in one repo: 40 sonnet by the
// scanner (all merged on the first try), 30 sonnet and 20 haiku by telemetry
// and scanner (half on the first try), 10 gpt from a contributor run, and 10
// opus a person opened without one. The relay's record holds the first 90.
func modelStatsSourceServer(t *testing.T) *Server {
	t.Helper()
	s := covApiServer(t)
	dir := t.TempDir()
	s.SetContributorsDir(dir)
	if s.contributeHub != nil {
		s.contributeHub.taskRunLogFile = filepath.Join(dir, taskRunLogFileName)
	}
	now := time.Now().UTC()
	var prs []ghpkg.PullRequest
	add := func(n int, model, agent, author string, firstPass func(int) bool) {
		for range n {
			i := len(prs) + 1
			prs = append(prs, ghpkg.PullRequest{Repo: "org/repo", Number: i, Author: author, HiveAttributed: true, HiveModel: model, HiveAgent: agent, HiveBackend: "claude",
				CreatedAt: now.Add(-2 * time.Hour), MergedAt: now.Add(-time.Hour), Rework: ghpkg.PRReworkStats{FirstPass: firstPass(i), TimeToMergeMinutes: 60}})
		}
	}
	always := func(int) bool { return true }
	half := func(i int) bool { return i%2 == 0 }
	add(40, "claude-sonnet-5.6", "scanner", "hive[bot]", always)
	add(30, "claude-sonnet-5.6", "telemetry", "hive[bot]", half)
	add(20, "claude-haiku-5.5", "scanner", "hive[bot]", half)
	add(10, "gpt-6-sol", "scanner", "hive[bot]", half)
	add(10, "claude-opus-5.5", "scanner", "person", half)
	var lines []byte
	for i := 91; i <= 100; i++ {
		b, err := json.Marshal(TaskRunRecord{TS: now.Add(-time.Hour).Format(time.RFC3339), Username: "carol", Backend: "claude", Model: "gpt-6-sol", Outcome: outcomeCompleted,
			PRVerified: true, PRURL: "https://github.com/org/repo/pull/" + strconv.Itoa(i)})
		if err != nil {
			t.Fatal(err)
		}
		lines = append(append(lines, b...), '\n')
	}
	if err := os.WriteFile(filepath.Join(dir, taskRunLogFileName), lines, 0o600); err != nil {
		t.Fatal(err)
	}
	s.deps.Scheduler = metricsSchedulerStub{actionable: &ghpkg.ActionableResult{PRs: ghpkg.PRResult{Attributed: prs}}}
	gh := httptest.NewServer(http.NotFoundHandler())
	t.Cleanup(gh.Close)
	s.deps.GHClient = ghpkg.NewClientForTest(gh.URL, "org", []string{"repo"}, covBLogger())
	s.deps.GHClient.SetRelayOpenedPRLookup(func(repo string, number int) bool { return repo == "org/repo" && number <= 90 })
	return s
}

func readModelStatsSource(t *testing.T, h http.HandlerFunc, target string) modelStatsSourceView {
	t.Helper()
	rec := httptest.NewRecorder()
	h(rec, httptest.NewRequest(http.MethodGet, target, nil))
	var v modelStatsSourceView
	if err := json.Unmarshal(rec.Body.Bytes(), &v); err != nil {
		t.Fatalf("%s: %v: %s", target, err, rec.Body.String())
	}
	return v
}

// The Hive agents view counts only PRs the hive's own record says its agents
// opened, on both pages, in the table and in the verdict summary.
func TestModelStatsHiveViewCountsOnlyTheHivesOwnPRs(t *testing.T) {
	s := modelStatsSourceServer(t)
	want := map[string]int{"claude-sonnet-5.6": 70, "claude-haiku-5.5": 20}
	for _, tc := range []struct {
		name string
		h    http.HandlerFunc
		path string
	}{
		{"dashboard table", s.handleGovernorPRModels, "/api/governor/pr-models?window=7d&filter=hive"},
		{"dashboard ratings", s.handleGovernorPRModels, "/api/governor/pr-models?window=7d&filter=hive&view=summary"},
		{"Operations table", s.handleContributeEffectiveModels, "/api/contribute/effective-models?window=7d&filter=hive"},
		{"Operations ratings", s.handleContributeEffectiveModels, "/api/contribute/effective-models?window=7d&filter=hive&view=summary"},
	} {
		if got := readModelStatsSource(t, tc.h, tc.path).prs(); !reflect.DeepEqual(got, want) {
			t.Errorf("%s with filter=hive counts %v, want only the hive's own PRs %v", tc.name, got, want)
		}
	}
	got := readModelStatsSource(t, s.handleGovernorPRModels, "/api/governor/pr-models?window=7d&filter=contributor&view=summary").prs()
	if !reflect.DeepEqual(got, map[string]int{"gpt-6-sol": 10}) {
		t.Errorf("ratings with filter=contributor count %v, want only the contributor run's 10 gpt-6-sol PRs", got)
	}
	if got := readModelStatsSource(t, s.handleGovernorPRModels, "/api/governor/pr-models?window=7d&view=summary").prs(); len(got) != 4 {
		t.Errorf("ratings without a filter count %v, want all four models", got)
	}
}

// Every hive agent opens PRs from one account, so the rule that one
// contributor's models are never Good must not apply to them.
func TestModelStatsHiveViewCanRateAModelGood(t *testing.T) {
	s := modelStatsSourceServer(t)
	v := readModelStatsSource(t, s.handleGovernorPRModels, "/api/governor/pr-models?window=7d&filter=hive&agent=scanner&view=summary")
	verdicts := map[string]string{}
	for _, r := range v.Rows {
		verdicts[r.Model] = r.Verdict
		if strings.Contains(r.Reason, "contributor") {
			t.Errorf("%s reason names a contributor: %q", r.Model, r.Reason)
		}
	}
	if verdicts["claude-sonnet-5.6"] != "good" || verdicts["claude-haiku-5.5"] != "poor" {
		t.Errorf("hive agent verdicts = %v, want claude-sonnet-5.6 good and claude-haiku-5.5 poor", verdicts)
	}
	if len(v.ContributorComparison) != 0 {
		t.Errorf("hive view compares contributors: %v", v.ContributorComparison)
	}
	if !strings.Contains(v.Rule, "the one-contributor rule does not apply") {
		t.Errorf("hive view's rule does not say the one-contributor rule is off")
	}
}

// ?agent= keeps one hive agent's PRs, and the agents list stays complete so
// the page can offer the others.
func TestModelStatsHiveViewSplitsByAgent(t *testing.T) {
	s := modelStatsSourceServer(t)
	for agent, want := range map[string]map[string]int{
		"scanner":   {"claude-sonnet-5.6": 40, "claude-haiku-5.5": 20},
		"telemetry": {"claude-sonnet-5.6": 30},
	} {
		v := readModelStatsSource(t, s.handleGovernorPRModels, "/api/governor/pr-models?window=7d&filter=hive&view=summary&agent="+agent)
		if got := v.prs(); !reflect.DeepEqual(got, want) {
			t.Errorf("agent=%s counts %v, want %v", agent, got, want)
		}
		if v.Filter != "hive" || v.Agent != agent || len(v.Agents) != 2 || v.Agents[0].Agent != "scanner" || v.Agents[0].PRs != 60 || v.Agents[1].PRs != 30 {
			t.Errorf("agent=%s answer names filter %q, agent %q, agents %v; want hive, %s, scanner 60 and telemetry 30", agent, v.Filter, v.Agent, v.Agents, agent)
		}
	}
	// An agent name means nothing outside the hive's own work.
	if got := readModelStatsSource(t, s.handleGovernorPRModels, "/api/governor/pr-models?window=7d&agent=telemetry").prs(); len(got) != 4 {
		t.Errorf("agent without filter=hive counts %v, want all four models", got)
	}
}

// The card's buttons ask both views for the chosen work, keep the choice in
// the page URL and offer the agents the hive has.
func TestGovernorPRModelsSourceButtons(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH")
	}
	html := indexHTML(t)
	const from, to = "    // PRs by model verdict summary (#22628)", "    function setGovernorPRModelsDetailed("
	start := strings.Index(html, from)
	end := strings.Index(html, to)
	if start < 0 || end < start || !strings.Contains(html[start:end], `data-action="setGovernorPRModelsSource"`) {
		t.Fatal("PRs by model has no All work / Hive agents / Contributor relays buttons")
	}
	script := `
const assert = require('node:assert/strict');
let href = 'https://hive.example/?models_filter=hive&models_agent=scanner&keep=1';
const window = { location: { get href() { return href; }, get search() { return new URL(href).search; } }, history: { state: null, replaceState: (a, b, u) => { href = String(u); } } };
let govPRModelsWindow = '7d', govPRModelsData = { old: true };
const escapeHtml = s => String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/"/g, '&quot;');
const normalizeGovernorPRModelsWindowName = w => w, renderGovernorFromLastStatus = () => {};
const tables = []; const loadGovernorPRModels = async () => { tables.push(governorPRModelsSourceQuery()); };
const urls = [];
let release = null;
const fetch = async url => { urls.push(url); if (release) await release; return { ok: true, json: async () => ({ window: '7d', rows: [], agents: [{ agent: 'scanner', prs: 60 }, { agent: 'a"b', prs: 3 }] }) }; };
` + html[start:end] + jsFunc(t, html, "governorPRModelsSummaryCurrent") + `
(async () => {
  await loadGovernorPRModelsSummary(false);
  assert.equal(urls[0], '/api/governor/pr-models?window=7d&filter=hive&agent=scanner&view=summary');
  let out = governorPRModelsSourceHtml();
  assert.match(out, /aria-pressed="true"[^>]*data-arg0="hive"/);
  assert.match(out, /<option value="scanner" selected>scanner \(60 PRs\)<\/option>/);
  assert.match(out, /<option value="a&quot;b">/);
  await loadGovernorPRModelsSummary(false);
  assert.equal(urls.length, 1, 'the same view is not fetched twice');

  await setGovernorPRModelsAgent('');
  await new Promise(r => setTimeout(r));
  assert.equal(urls[1], '/api/governor/pr-models?window=7d&filter=hive&view=summary');
  assert.equal(new URL(href).search, '?models_filter=hive&keep=1');
  assert.equal(govPRModelsData, null, 'the table of the previous choice is dropped');

  // A choice made while a request is running is fetched after it, and the
  // answer for the previous choice is never shown.
  let go; release = new Promise(r => { go = r; });
  setGovernorPRModelsSource('contributor');
  setGovernorPRModelsSource('all');
  assert.equal(governorPRModelsSummaryCurrent(), null);
  go(); release = null;
  await new Promise(r => setTimeout(r, 20));
  assert.equal(urls.at(-1), '/api/governor/pr-models?window=7d&view=summary');
  assert.ok(governorPRModelsSummaryCurrent());
  assert.equal(new URL(href).search, '?keep=1');
  assert.deepEqual(tables, ['&filter=hive', '&filter=contributor', '']);
  out = governorPRModelsSourceHtml();
  assert.ok(!out.includes('<select'), 'the agent list shows only for Hive agents');
})().catch(err => { console.error(err && err.stack || err); process.exit(1); });
`
	if out, err := exec.Command(node, "-e", script).CombinedOutput(); err != nil {
		t.Fatalf("source buttons check failed:\n%s", strings.TrimSpace(string(out)))
	}
	for _, fn := range []string{"governorPRModelsSampleQuery", "governorPRModelPRsKey"} {
		if !strings.Contains(jsFunc(t, html, fn), "governorPRModelsSourceQuery()") {
			t.Errorf("%s ignores whose work is counted", fn)
		}
	}
	if !strings.Contains(asyncJSFunc(t, html, "loadGovernorPRModelPRs"), "governorPRModelsSourceQuery()") {
		t.Error("a model's PR list ignores whose work is counted")
	}
}

// Operations: the ratings above the table follow its Hive agents button.
func TestContributeOperationsVerdictsFollowTheFilter(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH")
	}
	script := `
var effectiveVerdictSeq=0,effectiveModelsWindow='30d',effectiveModelsFilter='hive',urls=[];
function fetch(u){urls.push(u);return new Promise(function(){});}
` + extractJSFunc(t, renderContributePage(t), "function loadEffectiveVerdicts(){") + `
loadEffectiveVerdicts();console.log(urls[0]);`
	out, err := exec.Command(node, "-e", script).CombinedOutput()
	if err != nil {
		t.Fatalf("node failed: %v\n%s", err, out)
	}
	if got, want := strings.TrimSpace(string(out)), "/api/contribute/effective-models?window=30d&filter=hive&view=summary"; got != want {
		t.Errorf("Operations ratings ask for %s, want %s", got, want)
	}
}
