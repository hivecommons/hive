package main

import (
	"context"
	"fmt"
	"log/slog"
	"strings"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/governor"
	"github.com/hivecommons/hive/pkg/review/autoscale"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// scannerDemandKeys is the scanner lane's demand signal: the stable keys of
// unclaimed stage/010-actionable issues that the scanner lane may pick up.
// Its second result is the number of candidates left out because an open PR
// already covers them. It excludes
//   - issues with PR evidence (#21427: the dispatcher suppresses these at
//     claim time via the same predicate, so counting them scales the lane on
//     phantom backlog),
//   - issues already claimed by any holder (any replica included),
//   - issues wearing a hold or a hard-suppress label (needs-human, a park),
//   - trackers, which decompose rather than get worked,
//   - issues assigned to a different lane, and
//   - issues whose filed-for-help marker refuses agent, the scanner lane's
//     base (FiledForHelpRefusal compares by replica base, so it refuses
//     every replica), until project.filed_for_help_release_after releases
//     them (hivecommons/hive#23543). An issue filed for help by some other
//     agent still counts: scanners can claim it.
//
// The controller ages the keys across cycles, so "oldest wait" is the age of
// the longest-waiting unclaimed issue, not the issue's own age.
func scannerDemandKeys(actionable *github.ActionableResult, agent string, off bool, after time.Duration, now time.Time) (keys []string, coveredByPR int) {
	if actionable == nil {
		return nil, 0
	}
	suppress := make(map[string]bool)
	for _, l := range github.HardSuppressIssueLabels() {
		suppress[strings.ToLower(l)] = true
	}
	out := make([]string, 0, len(actionable.Issues.Items))
	for _, issue := range actionable.Issues.Items {
		// The PR-claim guard covers the issue, so no replica can pick it up.
		// Count it before the other exclusions so the log names every covered
		// issue even when it is also claimed or held.
		if github.IssueHasPREvidence(issue) {
			coveredByPR++
			continue
		}
		if issue.IsTracker || strings.TrimSpace(issue.ClaimedBy) != "" {
			continue
		}
		if github.HasHoldLabel(issue.Labels) || hasAnyLabelInSet(issue.Labels, suppress) {
			continue
		}
		if lane := strings.TrimSpace(issue.Lane); lane != "" && !strings.EqualFold(lane, "scanner") {
			continue
		}
		if github.FiledForHelpRefusal(github.ParseFiledForHelpMarker(issue.Body), agent, off, after, issue.CreatedAt, now) != "" {
			continue
		}
		out = append(out, scannerIssueKey(issue))
	}
	return out, coveredByPR
}

func hasAnyLabelInSet(labels []string, set map[string]bool) bool {
	for _, l := range labels {
		if set[strings.ToLower(strings.TrimSpace(l))] {
			return true
		}
	}
	return false
}

// scannerIssueKey is the stable backlog key for one issue. A non-GitHub work
// item has no number, so its source identity keeps it distinct.
func scannerIssueKey(issue github.Issue) string {
	if issue.Number > 0 {
		return fmt.Sprintf("%s#%d", issue.Repo, issue.Number)
	}
	if issue.SourceType != "" || issue.ExternalID != "" {
		return issue.SourceType + ":" + issue.ExternalID
	}
	return issue.Repo + "#0"
}

// RunScanner folds this cycle's unclaimed actionable backlog into the
// scanner lane controller and applies its decision.
func (r *scannerAutoscaleRuntime) RunScanner(ctx context.Context, cfg *config.Config, actionable *github.ActionableResult, agentMgr crux.Runtime, gov *governor.Governor, logger *slog.Logger, now time.Time) {
	if cfg == nil || actionable == nil {
		return
	}
	acfg := cfg.Scanner.Autoscale
	agent := cfg.ScannerAutoscaleAgent()
	names := cfg.ScannerAutoscaleReplicas()
	off, after := cfg.Project.EffectiveFiledForHelpRelease()
	demandKeys, coveredByPR := scannerDemandKeys(actionable, agent, off, after, now)
	obs := autoscale.Observation{
		Now:                 now,
		WaitingKeys:         demandKeys,
		ExcludedPREvidence:  coveredByPR,
		DwellThreshold:      stagelabels.Dwell(stagelabels.Actionable, cfg.Governor.Labels.Stage.DwellOverrides()),
		Resources:           r.prober.Probe(now),
		ProviderHeadroomPct: unknownProviderHeadroom,
	}
	obs.ProviderBudgetExceeded, obs.ProviderHeadroomPct = r.providerGuardInputs(laneProvider(cfg, agent), laneModel(cfg, agent))
	for _, name := range names {
		rv := autoscale.Reviewer{Name: name, Index: cfg.Agents[name].ReplicaIndex}
		if agentMgr != nil {
			if proc, err := agentMgr.GetStatusFast(name); err == nil && proc != nil {
				rv.Busy = proc.TurnInFlight()
				rv.Saturated = proc.KicksUndeliverable > 0
				if rv.Busy {
					obs.InFlight++
				}
			}
		}
		obs.Reviewers = append(obs.Reviewers, rv)
	}
	r.apply(ctx, cfg, acfg, agent, cfg.ScannerAutoscaleEnabled(), obs, &cfg.ScannerAutoscaleActive, cfg.SetScannerAutoscaleActive, agentMgr, gov, logger)
}
