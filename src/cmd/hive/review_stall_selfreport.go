package main

import (
	"os"
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/dashboard"
	"github.com/hivecommons/hive/pkg/fleetreport"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// appendReviewStallSelfReports files the hive's own self-report when the
// review gate is holding green PRs on a subsystem that cannot clear them
// (hivecommons/hive#22933).
//
// It reports through the existing fleet-report observation channel: an
// observation report carries a stable fingerprint per (cause, repository), so
// the publisher's fingerprint dedupe keeps ONE issue open and updates it, and
// the observation ledger closes it when the condition stops appearing. No
// second reporting channel is introduced.
//
// A nil FleetReport result is the dry-run / not-attached case: nothing is
// appended and nothing is filed.
func appendReviewStallSelfReports(cfg *config.Config, actionable *github.ActionableResult, plan review.DispatchPlan, statusPayload *dashboard.StatusPayload, dashSrv *dashboard.Server) {
	if cfg == nil || actionable == nil || statusPayload == nil || statusPayload.FleetReport == nil {
		return
	}
	dispatchEnabled := cfg.Review.ReviewDispatchEnabled()
	var enforcers []string
	if dispatchEnabled {
		// When dispatch is on, only a head the planner itself left waiting for
		// a free reviewer is a stall; a head with no verdict yet is ordinary.
		if len(plan.Waiting) == 0 {
			return
		}
	} else {
		// With dispatch off a green head is only held for a verdict when some
		// merge gate still enforces one; otherwise review is simply off and
		// nothing is stalled (hivecommons/hive#23165).
		enforcers = reviewVerdictEnforcers(cfg)
		if len(enforcers) == 0 {
			return
		}
	}
	candidates := reviewStallCandidates(actionable)
	stalls := review.PlanReviewStalls(dispatchEnabled, candidates, plan, cfg.Review.ReviewStallSelfReportCycles())
	if len(stalls) == 0 {
		return
	}
	for i := range stalls {
		stalls[i].Enforcers = enforcers
	}
	slug := ""
	if dashSrv != nil {
		slug = dashSrv.FleetReportHiveSlug()
	}
	meta := fleetreport.ObservationMetadata{
		HiveID:     cfg.HiveID,
		HiveSlug:   slug,
		ProjectOrg: cfg.Project.Org,
		ACMMLevel:  statusPayload.ACMMLevel,
		Version:    reportedVersion(),
		ClusterID:  os.Getenv("HIVE_CLUSTER_ID"),
		Now:        time.Now().UTC(),
	}
	for _, s := range stalls {
		queueDepth := reviewStallQueueDepth(actionable, s.Repo)
		finding := fleetreport.ObservationFinding{
			Kind:           s.ReviewStallCauseLabel(),
			Title:          s.ReviewStallTitle(),
			Evidence:       s.ReviewStallEvidence(dispatchEnabled, queueDepth),
			SuspectedCause: reviewStallSuspectedCause(s),
			NextStep:       s.ReviewStallEvidence(dispatchEnabled, queueDepth),
			Fingerprint:    s.Fingerprint(),
		}
		statusPayload.FleetReport.Reports = append(statusPayload.FleetReport.Reports, fleetreport.BuildObservationReport(finding, meta))
	}
}

// reviewStallQueueDepth is the reviewer backlog the report names: open PRs in
// repo wearing the review-pending stage label, the same queue the reviewer
// lane depth counts. The dispatch plan's Waiting list is empty while dispatch
// is disabled, so reporting its length said "review queue depth: 0" beside
// the green heads the gate was holding (hivecommons/hive#23203).
func reviewStallQueueDepth(actionable *github.ActionableResult, repo string) int {
	if actionable == nil {
		return 0
	}
	want := stagelabels.ReviewPending.Label()
	wantRepo := strings.TrimSpace(repo)
	count := 0
	for _, pr := range actionable.PRs.Items {
		if !strings.EqualFold(strings.TrimSpace(pr.Repo), wantRepo) {
			continue
		}
		for _, label := range pr.Labels {
			if label == want {
				count++
				break
			}
		}
	}
	return count
}

func reviewStallCandidates(actionable *github.ActionableResult) []review.StallCandidate {
	out := make([]review.StallCandidate, 0, len(actionable.PRs.Items))
	for _, pr := range actionable.PRs.Items {
		out = append(out, review.StallCandidate{
			Repo:    pr.Repo,
			Number:  pr.Number,
			HeadSHA: pr.HeadSHA,
			CIState: pr.CIStatus,
			Green:   pr.CIStatus == "success" && pr.Mergeable == github.MergeableYes && !pr.Draft,
		})
	}
	return out
}

// reviewVerdictEnforcers names the merge-gate knobs that hold a green head
// until the review swarm has produced a verdict for it. review.require_approval
// is not listed: it implies fan-out (config.ReviewConfig.EffectiveFanOut), so
// it never enforces while dispatch is off.
func reviewVerdictEnforcers(cfg *config.Config) []string {
	if cfg == nil {
		return nil
	}
	var out []string
	if cfg.Governor.ReviewGate.ModeOrDefault() == config.ReviewGateModeEnforce {
		out = append(out, "governor.review_gate.mode: enforce (self-merge lane)")
	}
	lane := cfg.AutoMerge.ContributorLane
	if lane.IsEnabled() && lane.EffectiveRequireReviewerVerdict() && contributorLaneReviewerConfigured(cfg) {
		out = append(out, "auto_merge.contributor_lane.require_reviewer_verdict (contributor lane)")
	}
	return out
}

func reviewStallSuspectedCause(s review.ReviewStall) string {
	if s.Cause == review.ReviewStallCauseDispatchDisabled {
		return "review.require_approval is off, so the review planner dispatches no reviewer, while " + strings.Join(s.Enforcers, " and ") + " still requires a swarm verdict before merging"
	}
	return "every eligible reviewer stayed busy for the configured cycles, so the head never received a review kick"
}
