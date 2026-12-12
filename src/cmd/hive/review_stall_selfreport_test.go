package main

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/dashboard"
	"github.com/hivecommons/hive/pkg/fleetreport"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

func greenStallActionable() *github.ActionableResult {
	return &github.ActionableResult{PRs: github.PRResult{Items: []github.PullRequest{
		{Repo: "cncf/endusers", Number: 2137, HeadSHA: "fe50127291eb", CIStatus: "success", Mergeable: github.MergeableYes},
	}}}
}

// hivecommons/hive#23165: with review.require_approval off the planner
// dispatches nothing, but no gate waits for a verdict either unless one is
// configured to. The self-report must not claim the gate holds green PRs then.
func TestReviewStallSelfReportDispatchOffNeedsEnforcer(t *testing.T) {
	off := false
	cases := []struct {
		name string
		cfg  func() *config.Config
		want string
	}{
		{"review off, no reviewer agent", func() *config.Config { return &config.Config{} }, ""},
		{"contributor lane verdict off", func() *config.Config {
			c := &config.Config{AgentRuntimeConfig: config.AgentRuntimeConfig{Agents: map[string]config.AgentConfig{"critic": {Enabled: true, Role: "reviewer"}}}}
			c.AutoMerge.ContributorLane.RequireReviewerVerdict = &off
			return c
		}, ""},
		{"contributor lane requires a verdict", func() *config.Config {
			return &config.Config{AgentRuntimeConfig: config.AgentRuntimeConfig{Agents: map[string]config.AgentConfig{"critic": {Enabled: true, Role: "reviewer"}}}}
		}, "auto_merge.contributor_lane.require_reviewer_verdict"},
		{"self-merge gate enforcing", func() *config.Config {
			c := &config.Config{}
			c.Governor.ReviewGate.Mode = config.ReviewGateModeEnforce
			return c
		}, "governor.review_gate.mode: enforce"},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			cfg := tc.cfg()
			payload := &dashboard.StatusPayload{FleetReport: &fleetreport.Result{}}
			appendReviewStallSelfReports(cfg, greenStallActionable(), review.DispatchPlan{}, payload, nil)
			reports := payload.FleetReport.Reports
			if tc.want == "" {
				if len(reports) != 0 {
					t.Fatalf("filed %d report(s) with no verdict enforcer: %+v", len(reports), reports)
				}
				return
			}
			if len(reports) != 1 {
				t.Fatalf("reports = %d, want 1", len(reports))
			}
			body := reports[0].Body
			for _, want := range []string{tc.want, "review.require_approval is off", "set review.require_approval: true", "#2137"} {
				if !strings.Contains(body, want) {
					t.Fatalf("report body missing %q:\n%s", want, body)
				}
			}
			if strings.Contains(body, "set review.fan_out: true") {
				t.Fatalf("report still advises fan_out alone, which dispatches nothing:\n%s", body)
			}
		})
	}
}

// hivecommons/hive#23203: with dispatch off the dispatch plan's Waiting list
// is empty, so the report used to say "review queue depth: 0" while holding a
// green head. The depth must count the repo's review-pending PRs instead.
func TestReviewStallSelfReportQueueDepthCountsReviewPendingPRs(t *testing.T) {
	cfg := &config.Config{}
	cfg.Governor.ReviewGate.Mode = config.ReviewGateModeEnforce
	actionable := greenStallActionable()
	actionable.PRs.Items[0].Labels = []string{stagelabels.ReviewPending.Label()}
	actionable.PRs.Items = append(actionable.PRs.Items,
		github.PullRequest{Repo: "cncf/endusers", Number: 2138, HeadSHA: "b", CIStatus: "success", Mergeable: github.MergeableYes, Labels: []string{stagelabels.ReviewPending.Label()}},
		github.PullRequest{Repo: "other/repo", Number: 1, HeadSHA: "c", CIStatus: "pending", Labels: []string{stagelabels.ReviewPending.Label()}},
	)
	payload := &dashboard.StatusPayload{FleetReport: &fleetreport.Result{}}
	appendReviewStallSelfReports(cfg, actionable, review.DispatchPlan{}, payload, nil)
	if len(payload.FleetReport.Reports) != 1 {
		t.Fatalf("reports = %d, want 1", len(payload.FleetReport.Reports))
	}
	if body := payload.FleetReport.Reports[0].Body; !strings.Contains(body, "review queue depth: 2") {
		t.Fatalf("report should count this repo's review-pending PRs, not the empty dispatch wait list:\n%s", body)
	}
}
