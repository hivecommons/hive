package dashboard

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// The active-stacking counters (#22849) are exposed per repository with
// the repository's configured stacked-PRs mode as the split: a
// repo running dependent stacking reads apart from one running off.
func TestHandleMetricsStackedExposition(t *testing.T) {
	ghpkg.RecordStackDispatch("acme/metrics-stacked-on")
	ghpkg.RecordStackDispatch("ACME/Metrics-Stacked-On")
	ghpkg.RecordStackRefreshHead("acme/metrics-stacked-on")
	ghpkg.RecordStackRefreshHead("acme/metrics-stacked-off")

	s := covApiServer(t)
	s.deps.Config.HiveID = "test-hive"
	s.deps.Config.Governor.StackedPRs.Mode = config.StackModeDependent
	s.deps.Config.Governor.StackedPRs.PerRepo = map[string]config.StackedPRsRepo{
		"acme/metrics-stacked-off": {Mode: config.StackModeOff},
	}
	t.Setenv("HIVE_METRICS_TOKEN", "sk-metrics")
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	req.Header.Set("Authorization", "Bearer sk-metrics")
	rec := httptest.NewRecorder()
	s.handleMetrics(rec, req)
	body := rec.Body.String()
	for _, want := range []string{
		"# TYPE hive_stacked_dispatch_total counter",
		`hive_stacked_dispatch_total{hive_id="test-hive",repo="acme/metrics-stacked-on",mode="dependent"} 2`,
		`hive_stacked_dispatch_total{hive_id="test-hive",repo="acme/metrics-stacked-off",mode="off"} 0`,
		"# TYPE hive_stack_refresh_heads_total counter",
		`hive_stack_refresh_heads_total{hive_id="test-hive",repo="acme/metrics-stacked-on",mode="dependent"} 1`,
		`hive_stack_refresh_heads_total{hive_id="test-hive",repo="acme/metrics-stacked-off",mode="off"} 1`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("metrics missing %q\n---\n%s", want, body)
		}
	}
}
