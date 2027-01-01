package dashboard

import (
	"net/http"
	"net/http/httptest"
	"strings"
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/scheduler"
)

type metricsSchedulerStub struct{ actionable *ghpkg.ActionableResult }

func (m metricsSchedulerStub) BuildAgentMessage(string, []ghpkg.Issue, *ghpkg.ActionableResult) string {
	return ""
}
func (m metricsSchedulerStub) BuildAgentMessageFromLastActionable(string) string    { return "" }
func (m metricsSchedulerStub) BuildAgentGuidanceForTask(string, ghpkg.Issue) string { return "" }
func (m metricsSchedulerStub) FirstScanDone() bool                                  { return true }
func (m metricsSchedulerStub) DeferKickUntilFirstScan(string, func(string))         {}
func (m metricsSchedulerStub) GetLastActionable() *ghpkg.ActionableResult           { return m.actionable }
func (m metricsSchedulerStub) GetLaneDepths() map[string]int                        { return nil }
func (m metricsSchedulerStub) ResolveTemplate(string) scheduler.TemplateResolution {
	return scheduler.TemplateResolution{}
}
func (m metricsSchedulerStub) TemplateExists(string) (string, bool)      { return "", false }
func (m metricsSchedulerStub) ForContributor(kick string) string         { return kick }
func (m metricsSchedulerStub) ForContributorGuidance(kick string) string { return kick }

func TestMetricsEnabledToggle(t *testing.T) {
	for _, v := range []string{"1", "true", "TRUE", "yes", "on"} {
		t.Setenv("HIVE_METRICS_ENABLED", v)
		if !metricsEnabled() {
			t.Errorf("HIVE_METRICS_ENABLED=%q should enable metrics", v)
		}
	}
	for _, v := range []string{"", "0", "false", "no", "off", "garbage"} {
		t.Setenv("HIVE_METRICS_ENABLED", v)
		if metricsEnabled() {
			t.Errorf("HIVE_METRICS_ENABLED=%q should NOT enable metrics", v)
		}
	}
}

func TestHandleMetricsExposition(t *testing.T) {
	s := covApiServer(t)
	s.deps.Config.HiveID = "test-hive"
	// The route is only registered when metrics are enabled, so exercise the
	// handler directly — the exposition format is what's under test. A token is
	// mandatory (#3785), so authenticate.
	t.Setenv("HIVE_METRICS_TOKEN", "sk-metrics")
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	req.Header.Set("Authorization", "Bearer sk-metrics")
	rec := httptest.NewRecorder()
	s.handleMetrics(rec, req)
	body := rec.Body.String()
	for _, want := range []string{
		"# TYPE hive_estimated_cost_usd_total counter",
		"hive_estimated_cost_usd_total{hive_id=\"test-hive\"}",
		"# HELP hive_model_input_tokens_total",
		"# HELP hive_prs_by_model_total",
	} {
		if !strings.Contains(body, want) {
			t.Errorf("exposition missing %q\n---\n%s", want, body)
		}
	}
	if ct := rec.Header().Get("Content-Type"); !strings.HasPrefix(ct, "text/plain") {
		t.Errorf("Content-Type = %q, want text/plain exposition", ct)
	}
}

func TestHandleMetricsPRsByModelExposition(t *testing.T) {
	s := covApiServer(t)
	s.deps.Config.HiveID = "test-hive"
	now := time.Now()
	s.deps.Scheduler = metricsSchedulerStub{actionable: &ghpkg.ActionableResult{
		PRs: ghpkg.PRResult{Attributed: []ghpkg.PullRequest{
			{HiveAttributed: true, HiveModel: "sonnet", CreatedAt: now, MergedAt: now},
			{HiveAttributed: true, HiveModel: "sonnet", CreatedAt: now, MergedAt: now, Rework: ghpkg.PRReworkStats{ReviewRounds: 2, FixAttempts: 1}},
			{HiveAttributed: true, HiveModel: "auto", CreatedAt: now, State: "closed", ClosedAt: now},
			{HiveAttributed: true, HiveModel: "sonnet", CreatedAt: now, State: "open"},
		}},
	}}
	t.Setenv("HIVE_METRICS_TOKEN", "sk-metrics")
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	req.Header.Set("Authorization", "Bearer sk-metrics")
	rec := httptest.NewRecorder()
	s.handleMetrics(rec, req)
	body := rec.Body.String()
	for _, want := range []string{
		`hive_prs_by_model_total{hive_id="test-hive",model="sonnet",outcome="merged"} 2`,
		`hive_prs_by_model_total{hive_id="test-hive",model="sonnet",outcome="open"} 1`,
		`hive_prs_by_model_total{hive_id="test-hive",model="unknown",outcome="closed_unmerged"} 1`,
		`hive_pr_rework_by_model{hive_id="test-hive",model="sonnet",metric="avg_review_rounds"} 1`,
		`hive_pr_rework_by_model{hive_id="test-hive",model="sonnet",metric="avg_fix_attempts"} 0.5`,
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("metrics missing %q\n---\n%s", want, body)
		}
	}
}

func TestHandleMetricsReviewModelPairExposition(t *testing.T) {
	dir := t.TempDir()
	t.Cleanup(review.SetVerdictsPathForTest(dir + "/review-verdicts.json"))
	if err := review.WriteArtifact("", review.Artifact{Items: []review.Aggregate{
		{AuthorModel: "gpt-5.6-terra", ReviewModel: "gemini-3.7-flash", Verdict: review.VerdictApprove},
		// An outside review that named no model (#29378) is no model pair.
		{AuthorModel: "gpt-5.6-terra", ReviewModel: "unknown", Verdict: review.VerdictApprove},
	}}); err != nil {
		t.Fatalf("WriteArtifact: %v", err)
	}
	s := covApiServer(t)
	s.deps.Config.HiveID = "test-hive"
	t.Setenv("HIVE_METRICS_TOKEN", "sk-metrics")
	req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
	req.Header.Set("Authorization", "Bearer sk-metrics")
	rec := httptest.NewRecorder()
	s.handleMetrics(rec, req)
	body := rec.Body.String()
	want := `hive_reviews_by_model_pair_total{hive_id="test-hive",author_model="gpt-5.6-terra",review_model="gemini-3.7-flash",verdict="approve"} 1`
	if !strings.Contains(body, want) {
		t.Fatalf("metrics missing %q\n---\n%s", want, body)
	}
	if strings.Contains(body, `review_model="unknown"`) {
		t.Fatalf("an unnamed review model was counted as a model pair:\n%s", body)
	}
}

// TestHandleMetricsBearerToken covers the mandatory HIVE_METRICS_TOKEN gate
// (#3399, hardened in #3785): fails closed (403) when no token is configured,
// and requires a matching Bearer token when set.
func TestHandleMetricsBearerToken(t *testing.T) {
	newRec := func(auth string) *httptest.ResponseRecorder {
		s := covApiServer(t)
		s.deps.Config.HiveID = "test-hive"
		req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		rec := httptest.NewRecorder()
		s.handleMetrics(rec, req)
		return rec
	}

	t.Run("no token configured fails closed", func(t *testing.T) {
		// SECURITY (#3785): enabling metrics without HIVE_METRICS_TOKEN must
		// NOT expose the cost/agent series — the handler refuses to serve.
		t.Setenv("HIVE_METRICS_TOKEN", "")
		rec := newRec("")
		if rec.Code != http.StatusForbidden {
			t.Errorf("unauthenticated /metrics with no token = %d, want 403", rec.Code)
		}
		if strings.Contains(rec.Body.String(), "hive_estimated_cost_usd") {
			t.Error("fail-closed response must not include the cost exposition")
		}
		if !strings.Contains(rec.Body.String(), "HIVE_METRICS_TOKEN") {
			t.Error("fail-closed response should name HIVE_METRICS_TOKEN so the operator knows the fix")
		}
	})

	t.Run("token configured rejects missing bearer", func(t *testing.T) {
		t.Setenv("HIVE_METRICS_TOKEN", "sk-metrics")
		rec := newRec("")
		if rec.Code != http.StatusUnauthorized {
			t.Errorf("missing bearer = %d, want 401", rec.Code)
		}
		if got := rec.Header().Get("WWW-Authenticate"); !strings.Contains(got, "Bearer") {
			t.Errorf("WWW-Authenticate = %q, want a Bearer challenge", got)
		}
	})

	t.Run("token configured rejects wrong bearer", func(t *testing.T) {
		t.Setenv("HIVE_METRICS_TOKEN", "sk-metrics")
		if rec := newRec("Bearer wrong"); rec.Code != http.StatusUnauthorized {
			t.Errorf("wrong bearer = %d, want 401", rec.Code)
		}
	})

	t.Run("token configured accepts correct bearer", func(t *testing.T) {
		t.Setenv("HIVE_METRICS_TOKEN", "sk-metrics")
		rec := newRec("Bearer sk-metrics")
		if rec.Code != http.StatusOK {
			t.Errorf("correct bearer = %d, want 200", rec.Code)
		}
		if !strings.Contains(rec.Body.String(), "hive_estimated_cost_usd_total") {
			t.Error("authenticated /metrics should return the exposition")
		}
	})
}

// TestMetricsRouteRegistration exercises /metrics end-to-end through the mux:
// the route only exists when HIVE_METRICS_ENABLED is set at server
// construction (404 otherwise), and the registered route enforces the
// mandatory HIVE_METRICS_TOKEN gate (#3785).
func TestMetricsRouteRegistration(t *testing.T) {
	serve := func(t *testing.T, auth string) *httptest.ResponseRecorder {
		t.Helper()
		s := covApiServer(t) // registerCoreRoutes runs here, reading the env
		s.deps.Config.HiveID = "test-hive"
		req := httptest.NewRequest(http.MethodGet, "/metrics", nil)
		if auth != "" {
			req.Header.Set("Authorization", auth)
		}
		rec := httptest.NewRecorder()
		s.mux.ServeHTTP(rec, req)
		return rec
	}

	t.Run("disabled means no route", func(t *testing.T) {
		t.Setenv("HIVE_METRICS_ENABLED", "")
		t.Setenv("HIVE_METRICS_TOKEN", "")
		if rec := serve(t, ""); rec.Code != http.StatusNotFound {
			t.Errorf("/metrics while disabled = %d, want 404", rec.Code)
		}
	})

	t.Run("enabled without token fails closed", func(t *testing.T) {
		t.Setenv("HIVE_METRICS_ENABLED", "1")
		t.Setenv("HIVE_METRICS_TOKEN", "")
		rec := serve(t, "")
		if rec.Code != http.StatusForbidden {
			t.Errorf("/metrics enabled w/o token = %d, want 403", rec.Code)
		}
		if strings.Contains(rec.Body.String(), "hive_estimated_cost_usd") {
			t.Error("fail-closed route must not leak the cost exposition")
		}
	})

	t.Run("enabled with token serves authenticated scrape", func(t *testing.T) {
		t.Setenv("HIVE_METRICS_ENABLED", "1")
		t.Setenv("HIVE_METRICS_TOKEN", "sk-route")
		rec := serve(t, "Bearer sk-route")
		if rec.Code != http.StatusOK {
			t.Errorf("authenticated scrape = %d, want 200", rec.Code)
		}
		if !strings.Contains(rec.Body.String(), "hive_estimated_cost_usd_total") {
			t.Error("authenticated scrape should return the exposition")
		}
	})
}
