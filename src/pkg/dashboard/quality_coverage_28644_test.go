package dashboard

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"os/exec"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// degradedCoverageBadge is the body quality-report.yml force-publishes to the
// quality-badges branch when no fresh coverage measurement exists (observed
// 2026-12-30, hivecommons/hive#28644).
const degradedCoverageBadge = `{"schemaVersion": 1, "label": "coverage", "message": "unknown", "color": "lightgrey", "cacheSeconds": 3600}`

// TestMetricsCollector_CollectSurfacesDegradedBadge pins #28644: a badge that
// renders "unknown" must reach the quality agent's metrics as a status the
// dashboard can show, not silently drop the reading (and the ci-maintainer
// card keeps its documented 0 for backwards compatibility).
func TestMetricsCollector_CollectSurfacesDegradedBadge(t *testing.T) {
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(degradedCoverageBadge))
	}))
	defer srv.Close()

	mc := &MetricsCollector{badgeURL: srv.URL, metrics: make(map[string]any), logger: covBLogger()}
	mc.collect(context.Background())

	quality, ok := mc.Get()[qualityAgentName].(map[string]any)
	if !ok {
		t.Fatalf("collect did not publish %q metrics", qualityAgentName)
	}
	if _, present := quality["coverage"]; present {
		t.Errorf("degraded badge must not publish a coverage percentage, got %v", quality["coverage"])
	}
	if got := quality[coverageStatusKey]; got != coverageStatusUnknown {
		t.Errorf("coverageStatus = %v, want %q", got, coverageStatusUnknown)
	}
	if got := quality["coverageTarget"]; got != coverageTarget {
		t.Errorf("coverageTarget = %v, want %d", got, coverageTarget)
	}
	ci, _ := mc.Get()["ci-maintainer"].(map[string]any)
	if ci["coverage"] != 0 {
		t.Errorf("ci-maintainer coverage = %v, want 0", ci["coverage"])
	}
}

// TestBuildOverviewCoverageDegraded pins #28644: the Overview tile survives a
// degraded badge reading carrying the badge's status, instead of vanishing
// and leaving the reader unable to tell a lost measurement from a badge that
// was never configured.
func TestBuildOverviewCoverageDegraded(t *testing.T) {
	cfg := &config.Config{}
	cfg.Project.Org = "hivecommons"
	cfg.Project.PrimaryRepo = "hive"

	got := buildOverviewCoverage(map[string]any{
		qualityAgentName: map[string]any{
			coverageStatusKey: coverageStatusUnknown,
			"coverageTarget":  coverageTarget,
			"coverageSource":  qualityCoverageSource,
		},
	}, cfg)
	if got == nil {
		t.Fatal("degraded badge reading must keep the overview coverage tile")
	}
	if got.Coverage != 0 {
		t.Errorf("degraded coverage = %d, want 0", got.Coverage)
	}
	if got.Status != coverageStatusUnknown {
		t.Errorf("status = %q, want %q", got.Status, coverageStatusUnknown)
	}
	if got.Target != coverageTarget || got.Source != qualityCoverageSource || got.Repo != "hivecommons/hive" {
		t.Fatalf("degraded overview coverage = %+v", got)
	}

	// The /api/status payload must serialize the status so the frontend can
	// render it.
	data, err := json.Marshal(got)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.Contains(string(data), `"status":"unknown"`) {
		t.Errorf("marshaled payload missing degraded status: %s", data)
	}

	// A measured reading carries no status.
	measured := buildOverviewCoverage(map[string]any{
		qualityAgentName: map[string]any{
			"coverage":       87,
			"coverageTarget": coverageTarget,
		},
	}, cfg)
	if measured == nil || measured.Coverage != 87 || measured.Status != "" {
		t.Fatalf("measured overview coverage = %+v", measured)
	}
}

// TestHiveStatusHeadlineDegradedCoverage pins #28644: the meeting headline
// reports the badge's degraded status instead of silently dropping coverage
// (or claiming a number the source no longer carries).
func TestHiveStatusHeadlineDegradedCoverage(t *testing.T) {
	st := &StatusPayload{
		OverviewCoverage: &FrontendOverviewCoverage{
			Target: coverageTarget,
			Source: qualityCoverageSource,
			Status: coverageStatusUnknown,
		},
	}
	var b strings.Builder
	hiveStatusHeadline(&b, st, hiveCountScope{})
	if got := b.String(); !strings.Contains(got, "Test coverage: unknown.") {
		t.Fatalf("headline lacks the degraded coverage status: %q", got)
	}
	if strings.Contains(b.String(), "0%") {
		t.Fatalf("headline fabricated a coverage percentage: %q", b.String())
	}
}

// TestOverviewKPIHistorySkipsDegradedCoverage pins #28644: a degraded reading
// must not sample a fabricated 0 into the coverage sparkline history.
func TestOverviewKPIHistorySkipsDegradedCoverage(t *testing.T) {
	s := &Server{}
	status := &StatusPayload{
		OverviewCoverage: &FrontendOverviewCoverage{
			Target: coverageTarget,
			Source: qualityCoverageSource,
			Repo:   "hivecommons/hive",
			Status: coverageStatusUnknown,
		},
	}
	s.appendTrendHistoryAt(status, time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC))
	history := s.OverviewKPIHistory(0)
	if len(history) != 1 {
		t.Fatalf("history len = %d, want 1", len(history))
	}
	if history[0].OverviewCoverage != nil {
		t.Fatalf("degraded reading must not sample a coverage value, got %d", *history[0].OverviewCoverage)
	}
	data, err := json.Marshal(history)
	if err != nil {
		t.Fatal(err)
	}
	if strings.Contains(string(data), `"overviewCoverage"`) {
		t.Fatalf("marshaled history must omit degraded coverage: %s", data)
	}
}

// TestOverviewCoverageDegradedRendersStatus runs the real dashboard JS: a
// badge degraded to "unknown" keeps the Test coverage tile showing the status
// word — never a fabricated 0%, never a progress bar, and no KPI history
// sample (#28644).
func TestOverviewCoverageDegradedRendersStatus(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node unavailable: degraded coverage rendering was not executed")
	}
	html := indexHTML(t)
	script := overviewKPIRenderPrelude(t, html) + `
const state = { showKPIs: true };
const repos = [{ issues: 10, prs: 2, actionableIssues: [1], heldIssues: [], openPrs: [{}], heldPrs: [] }];
_overviewLastRepos = repos;
window._lastStatus.overviewCoverage = { coverage: 0, target: 91, source: 'coverage badge (HIVE_COVERAGE_BADGE_URL)', repo: 'hivecommons/hive', status: 'unknown' };
const out = renderOverviewKPIs(repos, [], [], state);
assert.match(out, /<span class="overview-kpi-value">unknown<\/span><span class="overview-kpi-label">Test coverage/);
assert.match(out, /data-coverage-state="danger"/);
assert.match(out, /goal 91% · hivecommons\/hive/);
assert.doesNotMatch(out, /overview-coverage-bar/);
assert.doesNotMatch(out, /data-overview-kpi-key="test-coverage"/);
const stored = JSON.parse(localStorage.getItem(overviewKPILocalKey()) || '[]');
assert.equal(stored.filter(s => Object.hasOwn(s, 'overviewCoverage')).length, 0, 'degraded reading must not sample a coverage value');

// A "stale" badge keeps the tile too, flagged as a warning rather than a
// lost measurement.
window._lastStatus.overviewCoverage = { coverage: 0, target: 91, source: 'coverage badge (HIVE_COVERAGE_BADGE_URL)', repo: 'hivecommons/hive', status: 'stale' };
const staleOut = renderOverviewKPIs(repos, [], [], state);
assert.match(staleOut, /<span class="overview-kpi-value">stale<\/span>/);
assert.match(staleOut, /data-coverage-state="warn"/);
`
	out, err := exec.Command(node, "-e", script).CombinedOutput()
	if err != nil {
		t.Fatalf("node overview KPI render failed: %v\n%s", err, strings.TrimSpace(string(out)))
	}
}
