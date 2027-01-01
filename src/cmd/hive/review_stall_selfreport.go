package main

import (
	"fmt"
	"os"
	"slices"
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
// observation report carries a stable fingerprint per cause, so every hive and
// every repository stalled for the same cause joins ONE fleet issue. The
// publisher's fingerprint dedupe keeps that issue open and updates it, and the
// observation ledger closes it when no affected hive still reports the
// condition. No second reporting channel is introduced.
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
	candidates := reviewStallCandidates(cfg, actionable, dispatchEnabled)
	stalls := review.PlanReviewStalls(dispatchEnabled, candidates, plan, cfg.Review.ReviewStallSelfReportCycles())
	if len(stalls) == 0 {
		return
	}
	hive := strings.TrimSpace(cfg.HiveID)
	resolvedConfig := reviewStallResolvedConfig(cfg)
	for i := range stalls {
		stalls[i].Enforcers = enforcers
		stalls[i].ResolvedConfig = resolvedConfig
		if hive != "" {
			stalls[i].Hive = hive
		}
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
	// One issue per cause for the fleet: fold the per-repository stalls into
	// their cause group so the title, body and fingerprint aggregate instead
	// of filing one issue per repository.
	for _, group := range review.GroupReviewStalls(stalls) {
		queueDepth := 0
		for _, s := range group.Stalls {
			queueDepth += reviewStallQueueDepth(actionable, plan.Waiting, cfg.Project.Org, s.Repo)
		}
		finding := fleetreport.ObservationFinding{
			Kind:           group.ReviewStallCauseLabel(),
			Title:          group.ReviewStallTitle(),
			Evidence:       group.ReviewStallEvidence(dispatchEnabled, queueDepth),
			SuspectedCause: reviewStallSuspectedCause(group.Stalls[0]),
			NextStep:       group.ReviewStallAction(),
			Fingerprint:    group.Fingerprint(),
		}
		statusPayload.FleetReport.Reports = append(statusPayload.FleetReport.Reports, fleetreport.BuildObservationReport(finding, meta))
	}
}

// reviewStallResolvedConfig renders the knobs that decide whether a verdict
// can be produced and whether a gate still requires one, with their resolved
// values. A report that only names the keys leaves an operator guessing which
// one is wrong (hivecommons/hive#23198): fan_out as saved in hive.yaml is
// shown next to its effective value, since require_approval implies it. The
// autoscale knob is review.reviewers.autoscale.enabled; the old spelling
// review.reviewer_autoscale.enabled does not exist in hive.yaml (#23163).
// review.trusted_approval_satisfies (#24888) is named too: it is a remedy for
// the no-free-reviewer cause that costs no reviewer capacity, so an operator
// reading the report sees it is available and off (hivecommons/hive#25614).
func reviewStallResolvedConfig(cfg *config.Config) string {
	verdict := "false"
	if cfg.AutoMerge.ContributorLane.IsEnabled() && cfg.AutoMerge.ContributorLane.EffectiveRequireReviewerVerdict() {
		verdict = "true"
	}
	return fmt.Sprintf("review.require_approval=%t, review.fan_out=%t (effective=%t), review.reviewer_agents=%d, review.reviewers.autoscale.enabled=%t, review.trusted_approval_satisfies=%t, governor.review_gate.mode=%s, auto_merge.contributor_lane.require_reviewer_verdict=%s",
		cfg.Review.RequireApproval, cfg.Review.FanOut, cfg.Review.EffectiveFanOut(),
		len(cfg.Review.ReviewerAgents), cfg.Review.Reviewers.Autoscale.Enabled,
		cfg.Review.TrustedApprovalSatisfies, cfg.Governor.ReviewGate.ModeOrDefault(), verdict)
}

// reviewStallQueueDepth is the reviewer backlog the report names for repo: open
// PRs wearing the review-pending stage label, plus the heads the planner left
// waiting. The dispatch plan's Waiting list is empty while dispatch is
// disabled, so its length alone said "review queue depth: 0" beside the green
// heads the gate was holding (hivecommons/hive#23203). The label alone said the
// same with dispatch on: the planner names repos org/repo while the scan keeps
// the bare name, so nothing matched, and a contributor's PR may wait without
// the label (hivecommons/hive#27467).
func reviewStallQueueDepth(actionable *github.ActionableResult, waiting []review.ReviewWait, org, repo string) int {
	wantRepo := fullRepoName(strings.TrimSpace(repo), org)
	inRepo := func(r string) bool {
		return strings.EqualFold(fullRepoName(strings.TrimSpace(r), org), wantRepo)
	}
	queued := map[int]bool{}
	for _, w := range waiting {
		if inRepo(w.Repo) {
			queued[w.Number] = true
		}
	}
	if actionable != nil {
		for _, pr := range actionable.PRs.Items {
			if inRepo(pr.Repo) && slices.Contains(pr.Labels, stagelabels.ReviewPending.Label()) {
				queued[pr.Number] = true
			}
		}
	}
	return len(queued)
}

func reviewStallCandidates(cfg *config.Config, actionable *github.ActionableResult, dispatchEnabled bool) []review.StallCandidate {
	out := make([]review.StallCandidate, 0, len(actionable.PRs.Items))
	for _, pr := range actionable.PRs.Items {
		// A merge gate cannot hold a PR whose repository cannot auto-merge.
		// With dispatch on, the planner's waits are evidence of review
		// starvation independently of auto-merge eligibility.
		if !dispatchEnabled && !cfg.RepoAutoMergeEnabled(pr.Repo) {
			continue
		}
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
