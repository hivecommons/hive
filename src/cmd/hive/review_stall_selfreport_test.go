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
	level := config.SelfMergeMinACMMLevel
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
		// hivecommons/hive#29254: dispatch-disabled reports require repo auto-merge.
		{"contributor lane below the auto-merge level", func() *config.Config {
			c := reviewOffContradictionConfig()
			belowLevel := config.SelfMergeMinACMMLevel - 1
			c.ACMMLevel = &belowLevel
			return c
		}, ""},
		{"contributor lane at L6 with repo auto-merge off", func() *config.Config {
			c := reviewOffContradictionConfig()
			c.Project.RepoPolicies = []config.RepoPolicy{{Repo: "cncf/endusers", AutoMerge: &off}}
			return c
		}, ""},
		{"contributor lane requires a verdict", func() *config.Config {
			return reviewOffContradictionConfig()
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
			if cfg.ACMMLevel == nil {
				cfg.ACMMLevel = &level
			}
			payload := &dashboard.StatusPayload{FleetReport: &fleetreport.Result{}}
			appendReviewStallSelfReports(cfg, greenStallActionable(), review.DispatchPlan{}, payload, nil)
			reports := payload.FleetReport.Reports
			if tc.want == "" {
				if len(reports) != 0 {
					t.Fatalf("expected no stall reports, got %d: %+v", len(reports), reports)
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

// hivecommons/hive#23198: the evidence named config keys without their values
// and the next step repeated the whole evidence block. Both make the report
// hard to act on, so show the resolved values and a single next action. The
// autoscale knob is review.reviewers.autoscale.enabled (#23163); the old
// spelling does not exist in hive.yaml.
func TestReviewStallSelfReportResolvedConfigAndNextStep(t *testing.T) {
	level := config.SelfMergeMinACMMLevel
	cfg := &config.Config{ACMMLevel: &level}
	cfg.HiveID = "hive-a"
	cfg.Governor.ReviewGate.Mode = config.ReviewGateModeEnforce
	payload := &dashboard.StatusPayload{FleetReport: &fleetreport.Result{}}
	appendReviewStallSelfReports(cfg, greenStallActionable(), review.DispatchPlan{}, payload, nil)
	if len(payload.FleetReport.Reports) != 1 {
		t.Fatalf("reports = %d, want 1", len(payload.FleetReport.Reports))
	}
	body := payload.FleetReport.Reports[0].Body
	for _, want := range []string{
		"review.require_approval=false",
		"review.fan_out=false (effective=false)",
		"review.reviewers.autoscale.enabled=false",
		"governor.review_gate.mode=enforce",
		"| next step | set review.require_approval: true",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("report body missing %q:\n%s", want, body)
		}
	}
	if strings.Contains(body, "review.reviewer_autoscale.enabled") {
		t.Fatalf("report names the nonexistent review.reviewer_autoscale.enabled key:\n%s", body)
	}
	if strings.Contains(body, "| next step | gate reason:") {
		t.Fatalf("next step repeats the evidence block:\n%s", body)
	}
}

// hivecommons/hive#25614: the no-free-reviewer stall's next step advised
// reviewer capacity alone (replica, autoscale) because it was written before
// review.trusted_approval_satisfies existed (#24888 landed a week after the
// action text, #22934). The report must name that knob's remedy and show its
// resolved value, so an operator whose held head already carries a maintainer
// approval learns one config key clears the stall without more capacity.
func TestReviewStallSelfReportNoFreeReviewerNamesTrustedApprovalRemedy(t *testing.T) {
	cfg := &config.Config{}
	cfg.HiveID = "hive-a"
	cfg.Review.RequireApproval = true
	head := "fe50127291eb"
	wait := review.ReviewWait{Repo: "cncf/endusers", Number: 2137, HeadSHA: head, Reason: review.ReviewWaitNoFreeReviewer}
	plan := review.DispatchPlan{
		Waiting: []review.ReviewWait{wait},
		State: review.DispatchState{Waits: []review.ReviewWaitRecord{{
			Repo: "cncf/endusers", Number: 2137, HeadSHA: head,
			Reason: review.ReviewWaitNoFreeReviewer, Cycles: 6,
		}}},
	}
	payload := &dashboard.StatusPayload{FleetReport: &fleetreport.Result{}}
	appendReviewStallSelfReports(cfg, greenStallActionable(), plan, payload, nil)
	if len(payload.FleetReport.Reports) != 1 {
		t.Fatalf("reports = %d, want 1", len(payload.FleetReport.Reports))
	}
	body := payload.FleetReport.Reports[0].Body
	for _, want := range []string{
		"review.trusted_approval_satisfies=false",
		"review.trusted_approval_satisfies: true",
		"add a replica to a fixed reviewer pool",
	} {
		if !strings.Contains(body, want) {
			t.Fatalf("report body missing %q:\n%s", want, body)
		}
	}
}

// hivecommons/hive#23203: with dispatch off the dispatch plan's Waiting list
// is empty, so the report used to say "review queue depth: 0" while holding a
// green head. The depth must count the repo's review-pending PRs instead.
func TestReviewStallSelfReportQueueDepthCountsReviewPendingPRs(t *testing.T) {
	level := config.SelfMergeMinACMMLevel
	cfg := &config.Config{ACMMLevel: &level}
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

// hivecommons/hive#27467: with dispatch on, the report said "review queue
// depth: 0" while naming six waiting heads. The planner names repos org/repo,
// the scan keeps the bare name, and a waiting head may carry no stage label.
func TestReviewStallSelfReportQueueDepthCountsWaitingHeads(t *testing.T) {
	cfg := &config.Config{}
	cfg.HiveID = "hive-a"
	cfg.Project.Org = "acme"
	cfg.Review.RequireApproval = true
	pending := []string{stagelabels.ReviewPending.Label()}
	actionable := &github.ActionableResult{PRs: github.PRResult{Items: []github.PullRequest{
		{Repo: "widget", Number: 1, HeadSHA: "a", CIStatus: "success", Mergeable: github.MergeableYes, Labels: pending},
		{Repo: "widget", Number: 2, HeadSHA: "b", CIStatus: "success", Mergeable: github.MergeableYes},
		{Repo: "widget", Number: 3, HeadSHA: "c", CIStatus: "success", Mergeable: github.MergeableYes, Labels: pending},
		{Repo: "other", Number: 4, HeadSHA: "d", CIStatus: "success", Mergeable: github.MergeableYes, Labels: pending},
	}}}
	plan := review.DispatchPlan{}
	for n, head := range map[int]string{1: "a", 2: "b"} {
		plan.Waiting = append(plan.Waiting, review.ReviewWait{Repo: "acme/widget", Number: n, HeadSHA: head, Reason: review.ReviewWaitNoFreeReviewer})
		plan.State.Waits = append(plan.State.Waits, review.ReviewWaitRecord{Repo: "acme/widget", Number: n, HeadSHA: head, Reason: review.ReviewWaitNoFreeReviewer, Cycles: 6})
	}
	payload := &dashboard.StatusPayload{FleetReport: &fleetreport.Result{}}
	appendReviewStallSelfReports(cfg, actionable, plan, payload, nil)
	if len(payload.FleetReport.Reports) != 1 {
		t.Fatalf("reports = %d, want 1", len(payload.FleetReport.Reports))
	}
	// #1 waits and is labelled, #2 only waits, #3 is only labelled; #4 is
	// another repository's.
	if body := payload.FleetReport.Reports[0].Body; !strings.Contains(body, "review queue depth: 3") {
		t.Fatalf("report should count this repo's waiting and review-pending PRs once each:\n%s", body)
	}
}
