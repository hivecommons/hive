package main

import (
	"os"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/dashboard"
	"github.com/hivecommons/hive/pkg/fleetreport"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/review"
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
	if dispatchEnabled {
		// When dispatch is on, only a head the planner itself left waiting for
		// a free reviewer is a stall; a head with no verdict yet is ordinary.
		if len(plan.Waiting) == 0 {
			return
		}
	}
	candidates := reviewStallCandidates(actionable)
	stalls := review.PlanReviewStalls(dispatchEnabled, candidates, plan, cfg.Review.ReviewStallSelfReportCycles())
	if len(stalls) == 0 {
		return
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
		finding := fleetreport.ObservationFinding{
			Kind:           s.ReviewStallCauseLabel(),
			Title:          s.ReviewStallTitle(),
			Evidence:       s.ReviewStallEvidence(dispatchEnabled, len(plan.Waiting)),
			SuspectedCause: reviewStallSuspectedCause(s),
			NextStep:       s.ReviewStallEvidence(dispatchEnabled, len(plan.Waiting)),
			Fingerprint:    s.Fingerprint(),
		}
		statusPayload.FleetReport.Reports = append(statusPayload.FleetReport.Reports, fleetreport.BuildObservationReport(finding, meta))
	}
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

func reviewStallSuspectedCause(s review.ReviewStall) string {
	if s.Cause == review.ReviewStallCauseDispatchDisabled {
		return "review.require_approval is on while review dispatch is off: the merge gate enforces a verdict that the planner is not producing"
	}
	return "every eligible reviewer stayed busy for the configured cycles, so the head never received a review kick"
}
