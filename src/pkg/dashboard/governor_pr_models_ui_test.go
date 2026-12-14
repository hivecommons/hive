package dashboard

import (
	"strings"
	"testing"
)

func TestGovernorPRModelsUIRendersReworkStats(t *testing.T) {
	body, err := staticFS.ReadFile("static/index.html")
	if err != nil {
		t.Fatalf("reading embedded static/index.html: %v", err)
	}
	s := string(body)
	for _, want := range []string{
		"First-pass",
		"Review rounds",
		"Fix attempts",
		"Most reworked PRs",
		"most_reworked",
		"avg_review_rounds",
		"govPRModelsSort = 'effectiveness'",
		"setGovernorPRModelsSort",
		"PR runs",
		"No ship",
		"b.effectiveness",
		"Reviewer accuracy",
		"/api/reviewer/accuracy",
		"false approve",
		"Confidence calibration by model",
		"no runs recorded, not a measured 0%",
		"first_pass_merge_rate_ci",
		"closed_prs_partial",
		// Per-model PR list (#18722).
		"toggleGovernorPRModelPRs",
		"data-action=\"toggleGovernorPRModelPRs\"",
		"&model=${encodeURIComponent(model)}",
		"gov-pr-model-prlist",
		"prs_truncated",
		"b.efforts",
		"By effort:",
		"avg_fix_attempts",
		"sample_prs",
		"governorPRModelSliceDetail",
		"b?.repos",
		"b?.weeks",
		"week_start",
		"By repository:",
		"Weekly trend",
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("static/index.html missing %q", want)
		}
	}
}

// The failure-attribution half of the PRs-by-model card (#22325, part of
// #22313): the toggle, the attribution columns, and the coverage note for
// runs excluded before the PR history. The governor view reads the same
// response fields as the contributor Operations card, so one fixture drives
// both pages.
// The quality and efficiency bundle (#22315): the rank_by composite
// selector, the recency half-life selector, the 14-day revert column, the
// split view and the per-executor configuration comparison.
func TestGovernorPRModelsUIRendersQualityEfficiencyBundle(t *testing.T) {
	body, err := staticFS.ReadFile("static/index.html")
	if err != nil {
		t.Fatalf("reading embedded static/index.html: %v", err)
	}
	s := string(body)
	for _, want := range []string{
		// rank_by (#22335) and the recency half-life (#22346) ride the
		// request and the URL like the sample selection does.
		"setGovernorPRModelsRankBy",
		"setGovernorPRModelsHalfLife",
		"rank_by=${s.rankBy}",
		"half_life=${s.halfLife}",
		"eff.revert_rate_14d",
		"eff.revert_eligible_14d",
		"Revert 14d",
		// The per-executor comparison (#22356) and the split view (#22318).
		"governorPRModelComparisonHtml",
		"config_comparison",
		"not enough data",
		"governorPRModelSplitRowsHtml",
		"split_rows",
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("static/index.html missing %q", want)
		}
	}
}

func TestGovernorPRModelsUIRendersFailureAttribution(t *testing.T) {
	body, err := staticFS.ReadFile("static/index.html")
	if err != nil {
		t.Fatalf("reading embedded static/index.html: %v", err)
	}
	s := string(body)
	for _, want := range []string{
		// The toggle: model-attributable by default, all-failures restores
		// the old behavior, and the choice rides the request and the URL.
		"setGovernorPRModelsFailureAttribution",
		"govPRModelsFailures",
		"Model fails",
		"All fails",
		"&failures=${encodeURIComponent(govPRModelsFailures)}",
		"failure_attribution",
		// The columns, fed by the same fields the Operations card renders.
		"eff.task_failed_runs",
		"eff.setup_failed_runs",
		"eff.setup_reliability",
		"eff.unspecified_failed_runs",
		"eff.environment_failed_runs",
		"Task fails",
		"Setup reliability",
		"Unspec.",
		// The PR-history clamp note (#22324).
		"runs_excluded_before_pr_history",
		"scored_runs_since",
	} {
		if !strings.Contains(s, want) {
			t.Fatalf("static/index.html missing %q", want)
		}
	}
}
