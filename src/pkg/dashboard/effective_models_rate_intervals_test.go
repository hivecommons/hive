package dashboard

import (
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// rateIntervalServer serves one merged first-pass PR and no runs (#22319).
func rateIntervalServer(t *testing.T) *Server {
	t.Helper()
	s := covApiServer(t)
	dir := t.TempDir()
	s.SetContributorsDir(dir)
	if s.contributeHub != nil {
		s.contributeHub.taskRunLogFile = filepath.Join(dir, taskRunLogFileName)
	}
	now := time.Now().UTC()
	s.deps.Scheduler = metricsSchedulerStub{actionable: &ghpkg.ActionableResult{
		PRs: ghpkg.PRResult{Attributed: []ghpkg.PullRequest{
			{Repo: "org/repo", Number: 1, HiveAttributed: true, HiveModel: "opus", HiveBackend: "copilot", CreatedAt: now, MergedAt: now, Rework: ghpkg.PRReworkStats{FirstPass: true}},
		}},
	}}
	return s
}

// assertRateIntervalFields checks a decoded row: first pass has n = merged
// PRs and an interval; run rates report n = 0 and omit their interval.
func assertRateIntervalFields(t *testing.T, where string, row map[string]any) {
	t.Helper()
	if got, ok := row["first_pass_merge_rate_n"].(float64); !ok || got != 1 {
		t.Fatalf("%s first_pass_merge_rate_n = %v, want 1: %v", where, row["first_pass_merge_rate_n"], row)
	}
	if ci, ok := row["first_pass_merge_rate_ci"].([]any); !ok || len(ci) != 2 {
		t.Fatalf("%s first_pass_merge_rate_ci = %v, want [low, high]", where, row["first_pass_merge_rate_ci"])
	}
	for _, k := range []string{"verified_pr_run_rate", "failure_rate", "nothing_to_ship_rate"} {
		if got, ok := row[k+"_n"].(float64); !ok || got != 0 {
			t.Fatalf("%s %s_n = %v, want 0 present: %v", where, k, row[k+"_n"], row)
		}
		if _, ok := row[k+"_ci"]; ok {
			t.Fatalf("%s %s_ci must be omitted when runs == 0: %v", where, k, row)
		}
	}
}

func TestHandleContributeEffectiveModelsReportsRateIntervals(t *testing.T) {
	s := rateIntervalServer(t)
	rec := httptest.NewRecorder()
	s.handleContributeEffectiveModels(rec, httptest.NewRequest(http.MethodGet, "/api/contribute/effective-models?window=7d&min_merged_prs=1", nil))
	var raw struct {
		Ranked       []map[string]any `json:"ranked"`
		Insufficient []map[string]any `json:"insufficient"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode: %v body %s", err, rec.Body.String())
	}
	rows := append(raw.Ranked, raw.Insufficient...)
	if len(rows) != 1 {
		t.Fatalf("rows = %s, want one row", rec.Body.String())
	}
	assertRateIntervalFields(t, "effective-models", rows[0])
	for _, k := range []string{"first_pass_merge_rate", "merged_prs", "runs", "failure_rate", "nothing_to_ship_rate", "verified_pr_run_rate"} {
		if _, ok := rows[0][k]; !ok {
			t.Fatalf("existing key %q missing: %v", k, rows[0])
		}
	}
}

func TestHandleGovernorPRModelsReportsRateSampleSizes(t *testing.T) {
	s := rateIntervalServer(t)
	rec := httptest.NewRecorder()
	s.handleGovernorPRModels(rec, httptest.NewRequest(http.MethodGet, "/api/governor/pr-models?window=7d", nil))
	var raw struct {
		Buckets []struct {
			Effectiveness map[string]any `json:"effectiveness"`
		} `json:"buckets"`
	}
	if err := json.Unmarshal(rec.Body.Bytes(), &raw); err != nil {
		t.Fatalf("decode: %v", err)
	}
	if len(raw.Buckets) != 1 {
		t.Fatalf("response = %s", rec.Body.String())
	}
	assertRateIntervalFields(t, "pr-models", raw.Buckets[0].Effectiveness)
}

func TestEffectiveModelRateIntervalsUseRowCounts(t *testing.T) {
	// The failures are the model's own (task kind), so the interval the
	// model-attributable default computes (#22323) is the one over all runs.
	base := contributeEffectiveModelRow{
		Model: "opus", MergedPRs: 4, FirstPassMerged: 3, FirstPassMergeRate: 0.75,
		RunCount: 10, VerifiedPRRuns: 6, VerifiedPRRunRate: 0.6, FailedRuns: 3, TaskFailedRuns: 3, FailureRate: 0.3, NothingToShipRuns: 1, NothingToShipRate: 0.1,
	}
	resp := contributeEffectiveModelsResponse{
		Ranked:         []contributeEffectiveModelRow{base},
		Configurations: contributeEffectiveConfigurations{Insufficient: []contributeEffectiveConfigRow{{contributeEffectiveModelRow: base}}},
	}
	annotateEffectiveModelRateIntervals(&resp)
	for where, row := range map[string]contributeEffectiveModelRow{
		"model row":         resp.Ranked[0],
		"configuration row": resp.Configurations.Insufficient[0].contributeEffectiveModelRow,
	} {
		if row.FirstPassMergeRateN != 4 || row.VerifiedPRRunRateN != 10 || row.FailureRateN != 10 || row.NothingToShipRateN != 10 {
			t.Fatalf("%s sample sizes = %+v", where, row)
		}
		for name, c := range map[string]struct {
			got        []float64
			successes  int
			sampleSize int
		}{
			"first pass": {row.FirstPassMergeRateCI, 3, 4},
			"PR runs":    {row.VerifiedPRRunRateCI, 6, 10},
			"failure":    {row.FailureRateCI, 3, 10},
			"no ship":    {row.NothingToShipRateCI, 1, 10},
		} {
			if want := wilsonCI(c.successes, c.sampleSize); !reflect.DeepEqual(c.got, want) {
				t.Fatalf("%s %s interval = %v, want %v", where, name, c.got, want)
			}
		}
	}

	eff := governorPRModelEffectivenessFor(base)
	if eff.FirstPassMergeRateN != 4 || eff.VerifiedPRRunRateN != 10 || eff.FailureRateN != 10 || eff.NothingToShipRateN != 10 {
		t.Fatalf("governor effectiveness sample sizes = %+v", eff)
	}
	if !reflect.DeepEqual(eff.FailureRateCI, resp.Ranked[0].FailureRateCI) {
		t.Fatalf("governor failure interval %v differs from effective-models %v", eff.FailureRateCI, resp.Ranked[0].FailureRateCI)
	}
}

func TestEffectiveModelsUIShowsSampleSizeAndInterval(t *testing.T) {
	ops, err := os.ReadFile("contribute_landing.go")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"function effectiveRateCI(x,key,cell){",
		"95%% Wilson interval ",
		`effectiveRateCI(x,'first_pass_merge_rate',`,
		`effectiveRateCI(x,'verified_pr_run_rate',`,
		`effectiveRateCI(x,'failure_rate',`,
		`effectiveRateCI(x,'nothing_to_ship_rate',`,
	} {
		if !strings.Contains(string(ops), want) {
			t.Fatalf("contribute_landing.go missing %q", want)
		}
	}
	dash, err := staticFS.ReadFile("static/index.html")
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"gov-pr-model-ci",
		"95% Wilson interval ",
		"eff.first_pass_merge_rate_n",
		"eff.verified_pr_run_rate_n",
		"eff.failure_rate_n",
		"eff.nothing_to_ship_rate_n",
		"${cells[key]}",
	} {
		if !strings.Contains(string(dash), want) {
			t.Fatalf("static/index.html missing %q", want)
		}
	}
}
