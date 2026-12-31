package main

import (
	"context"
	"log/slog"
	"strings"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/escalation"
	"github.com/hivecommons/hive/pkg/github"
)

// stalledCheckRerunner asks for one re-run of a job GitHub left unfinished;
// *github.Client implements it. maxPerHead is auto_merge.ci_rerun.max_per_head,
// the bound on the run's attempts the hive side enforces.
type stalledCheckRerunner interface {
	RerunStalledCheck(ctx context.Context, pr github.PullRequest, stall github.CIReportingObservation, maxPerHead int) string
}

// rerunStalledChecks re-runs, for each of the hive's own PRs whose verdict
// carries a confirmed reporting stall, the stalled job once
// (hivecommons/hive#29015), and writes what happens next into the verdict, so
// the dashboard asks a person only when the hive cannot. Only App-authored
// PRs: the hive that opened one is its single executor. Held, draft,
// conflicting, needs-human, escalated and returned-for-changes PRs are left
// alone, and so is a repo the CI-pressure gate parks for the cycle: nothing
// is asked there, and the verdict keeps the ask the observation recorded.
//
// This is one of the ci_rerun re-runs: auto_merge.ci_rerun.enabled: false
// switches it off with the others, and its bound per head is
// auto_merge.ci_rerun.max_per_head.
func rerunStalledChecks(ctx context.Context, cfg *config.Config, rerunner stalledCheckRerunner, actionable *github.ActionableResult,
	verdicts map[string]github.MergeVerdict, escalatedPRs map[string]bool, logger *slog.Logger) {
	if cfg == nil || rerunner == nil || actionable == nil || !cfg.AutoMerge.CIRerun.NoChangeIsEnabled() {
		// The re-runs are switched off: nothing is asked, and the recorded ask
		// (a person's) stands.
		return
	}
	maxPerHead := cfg.AutoMerge.CIRerun.EffectiveMaxPerHead()
	held := map[string]bool{}
	for _, h := range actionable.Hold.Items {
		held[escalation.Key(fullRepoName(h.Repo, cfg.Project.Org), h.Number)] = true
	}
	gate := newCIPressureGate(cfg, "stalled_check_rerun", logger)
	for _, pr := range actionable.PRs.Items {
		key := github.MergeVerdictKey(pr)
		verdict, ok := verdicts[key]
		if !ok || verdict.CIReportingStall == nil || !pr.AppAuthored || pr.Draft || verdict.ReviewChangesRequested ||
			conflictMergeState(pr) || held[escalation.Key(fullRepoName(pr.Repo, cfg.Project.Org), pr.Number)] ||
			escalatedPRs[escalation.Key(fullRepoName(pr.Repo, cfg.Project.Org), pr.Number)] || escalation.HasNeedsHumanLabel(pr.Labels) ||
			automergeBlockLabelReason(pr.Labels, true) != "" {
			continue
		}
		stall := *verdict.CIReportingStall
		if gate.parked(pr.Repo) {
			// CI pressure parks the repo for the cycle: the re-run waits for
			// the first cycle after the level drops, and nothing was asked,
			// so the recorded ask (a person's) stands — the row must not
			// claim a re-run the hive did not make.
			continue
		}
		stall.Recovery = rerunner.RerunStalledCheck(ctx, pr, stall, maxPerHead)
		verdict.CIReportingStall = &stall
		verdicts[key] = verdict
	}
}

// relayRefusalCIReportingStall is the structured stall behind a relay
// refusal whose lane reason is the hive's own ci-reporting-stalled reason
// (anchored at the start of the lane reason relayRefusalReason splits
// off the refusal), read from the observation the CI evaluation recorded for this
// PR's exact head (github.CIReportingStallFor). The reason text is only the
// trigger, never the data: a lane reason such as "check-failing:<name>"
// carries a contributor-chosen check name and is not the stall. Display only
// (MergeVerdict.CIReportingStall).
func relayRefusalCIReportingStall(refusal, fullRepo string, pr github.PullRequest) *github.CIReportingObservation {
	if strings.TrimSpace(pr.HeadSHA) == "" {
		return nil
	}
	reason, ok := relayRefusalReason(refusal)
	if !ok || !strings.HasPrefix(reason, github.CIReportingStalledPrefix) {
		return nil
	}
	observation, ok := ciReportingStallFor(fullRepo, pr.Number, pr.HeadSHA)
	if !ok || observation.State != "stalled" || !strings.EqualFold(observation.HeadSHA, pr.HeadSHA) {
		return nil
	}
	return &observation
}

// eligibleCIReportingStall is the recorded stall behind a verdict whose CI
// still reads pending: the hive's own PRs take at most a
// current-base relay refusal, never a CI-reporting one, so
// relayRefusalCIReportingStall never sees theirs, and the merge step waits on
// the check all the same. Display only (MergeVerdict.CIReportingStall).
func eligibleCIReportingStall(fullRepo string, pr github.PullRequest) *github.CIReportingObservation {
	if pr.CIStatus != "pending" || strings.TrimSpace(pr.HeadSHA) == "" {
		return nil
	}
	observation, ok := ciReportingStallFor(fullRepo, pr.Number, pr.HeadSHA)
	if !ok || observation.State != "stalled" || !strings.EqualFold(observation.HeadSHA, pr.HeadSHA) {
		return nil
	}
	return &observation
}
