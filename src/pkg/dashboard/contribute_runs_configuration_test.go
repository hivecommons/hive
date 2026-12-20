package dashboard

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"os/exec"
	"strings"
	"testing"
	"time"
)

func TestContributorRunHistoryConfiguration(t *testing.T) {
	if _, err := exec.LookPath("node"); err != nil {
		t.Skip("node is required")
	}
	path := scratchRunLog(t)
	h := &ContributeWSHub{}
	h.markPrewalkHandoff("history")
	config := func(prewalk, advisor bool) *RunConfig {
		return h.runConfigLocked(rcConn(prewalk, advisor), "history", true)
	}
	bothUsed := config(true, true)
	bothUsed.Usage.Advisor = runRoleUsed
	planning := rcConn(true, false)
	planning.model, planning.reasoningEffort = rcPlanner, "max"
	planning.prewalk.Phase, planning.tmuxOutputTask = prewalkPhasePlanning, "planning"
	unknown := config(false, false)
	unknown.Prewalk = RunConfigRole{State: runRoleStateUnknown}
	unknown.Advisor = RunConfigRole{State: runRoleStateUnknown}
	*unknown = unknown.finalize()
	escaped := config(true, true)
	escaped.ExecutorModel = "<qwen>"
	escaped.Prewalk.Model = "<planner>"
	escaped.Advisor.Model = "<advisor>"

	prefix := "omp | executor: " + rcExecutor + " (high) | prewalk: "
	cases := []struct {
		name    string
		config  *RunConfig
		advisor string
		want    string
	}{
		{"both", bothUsed, "", prefix + rcPlanner + " (max), used | advisor: " + rcPlanner + " (max), used"},
		{"prewalk", config(true, false), "", prefix + rcPlanner + " (max), used | advisor: off"},
		{"advisor", config(false, true), "", prefix + "off | advisor: " + rcPlanner + " (max), configured, not observed"},
		{"solo", config(false, false), "", rcExecutor + " (high &middot; unknown)"},
		{"planning", h.runConfigLocked(planning, "planning", false), "", prefix + rcPlanner + " (max), used | advisor: off"},
		// A record stored before #22873 with both roles unknown is read
		// as unreported: its relay never said.
		{"unknown", unknown, "", "omp | executor: " + rcExecutor + " (high) | roles: not reported"},
		{"legacy", nil, "", "recorded model: " + rcPlanner + ":max | legacy / configuration unknown"},
		{"legacy-advisor", nil, rcPlanner, "recorded model: " + rcPlanner + ":max + advisor " + rcPlanner + " (max) | legacy / configuration unknown"},
		{"escaped", escaped, "", "omp | executor: &lt;qwen&gt; (high) | prewalk: &lt;planner&gt; (max), used | advisor: &lt;advisor&gt; (max), configured, not observed"},
	}
	var log bytes.Buffer
	for _, tc := range cases {
		rec := TaskRunRecord{
			TS: time.Now().UTC().Format(time.RFC3339), TaskID: tc.name,
			Username: "rc-user", Backend: "omp", Model: rcPlanner + ":max",
			RunConfig: tc.config, AdvisorModel: tc.advisor, AdvisorEffort: "max",
			Outcome: outcomeCompleted, Scenario: scenarioVerdictComplete, DurationS: 120,
		}
		if err := json.NewEncoder(&log).Encode(rec); err != nil {
			t.Fatal(err)
		}
	}
	if err := os.WriteFile(path, log.Bytes(), 0o600); err != nil {
		t.Fatal(err)
	}

	s := &Server{}
	rr := httptest.NewRecorder()
	s.handleContributeRuns(rr, httptest.NewRequest(http.MethodGet, "/api/contribute/runs?username=rc-user", nil))
	if rr.Code != http.StatusOK {
		t.Fatalf("run history: %d %s", rr.Code, rr.Body.String())
	}
	page := renderContributePage(t)
	script := `
const list = {innerHTML: ''}, count = {textContent: ''};
const document = {getElementById(id) { return id === 'runs-list' ? list : count; }};
function ccIssueURL() { return ''; }
function rel() { return 'now'; }
` + extractJSFunc(t, page, "function esc(s){") + "\n" +
		jsFunc(t, page, "ccEffortWithSource") + "\n" +
		jsFunc(t, page, "ccModelWithSource") + "\n" +
		jsFunc(t, page, "ccAdvisorLabel") + "\n" +
		jsFunc(t, page, "ccFmtDuration") + "\n" +
		jsFunc(t, page, "ccScenarioLabel") + "\n" +
		jsFunc(t, page, "ccAuthorLink") + "\n" +
		jsFunc(t, page, "ccPRAuthorNote") + "\n" +
		jsFunc(t, page, "ccModelsUsedNote") + "\n" +
		jsFunc(t, page, "ccRenderRuns") + "\nconst data = " + rr.Body.String() + `;
const rendered = {};
for (const run of data.runs) {
  ccRenderRuns('rc-user', {runs: [run], window_days: data.window_days});
  rendered[run.task_id] = list.innerHTML;
}
// Older hubs have no run_config at all, including no synthesized legacy view.
const legacy = Object.assign({}, data.runs.find(r => r.task_id === 'legacy-advisor'));
delete legacy.run_config;
ccRenderRuns('rc-user', {runs: [legacy]});
rendered.oldHub = list.innerHTML;
ccRenderRuns('rc-user', {runs: [{backend: 'omp', outcome: 'completed'}]});
rendered.noModel = list.innerHTML;
console.log(JSON.stringify(rendered));
`
	out, err := exec.Command("node", "-e", script).CombinedOutput()
	if err != nil {
		t.Fatalf("run history renderer: %v\n%s", err, out)
	}
	var rendered map[string]string
	if err := json.Unmarshal(out, &rendered); err != nil {
		t.Fatalf("decode renderer output: %v\n%s", err, out)
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := rendered[tc.name]
			want := `<span class="run-meta">2m &middot; ` + tc.want + ` &middot; now</span>`
			if !strings.Contains(got, want) {
				t.Errorf("missing configuration %q in\n%s", want, got)
			}
			if strings.Contains(got, "<qwen>") || strings.Contains(got, "<planner>") || strings.Contains(got, "<advisor>") {
				t.Errorf("unescaped model in run history: %s", got)
			}
		})
	}
	wantLegacy := "recorded model: " + rcPlanner + ":max + advisor " + rcPlanner + " (max) | configuration unknown"
	if got := rendered["oldHub"]; !strings.Contains(got, wantLegacy) {
		t.Errorf("old-hub record is not explicitly unknown: %s", got)
	}
	if got := rendered["noModel"]; !strings.Contains(got, "omp | configuration unknown") {
		t.Errorf("record without a model is not explicitly unknown: %s", got)
	}
}
