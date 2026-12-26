package main

import (
	"log/slog"

	"github.com/hivecommons/hive/pkg/config"
)

// reviewOffVerdictConfigAlertID is the dashboard system-alert id for the
// contradiction hivecommons/hive#25484 reports: the contributor lane requires
// a reviewer verdict while review dispatch is off, so every green head in
// that lane waits for a verdict that can never arrive.
const reviewOffVerdictConfigAlertID = "config-review-verdict-without-dispatch"

// reviewOffVerdictConfigFix is the one-line remedy the dashboard alert names.
// The held-row captions in pkg/dashboard print a shorter variant naming the
// same two keys (reviewOffConfigFix in stage_tracker_caption.go).
const reviewOffVerdictConfigFix = "set review.require_approval: true (it implies review.fan_out), or set auto_merge.contributor_lane.require_reviewer_verdict: false to merge contributor PRs without a swarm verdict"

// reviewOffVerdictConfigSink is the subset of *dashboard.Server used.
type reviewOffVerdictConfigSink interface {
	AddSystemAlert(id, severity, message string)
	ClearSystemAlert(id string)
}

// reviewOffVerdictConfigError returns the configuration-error message when
// cfg holds the contradiction, or "" when it does not. The condition is the
// one the contributor-lane gate holds heads on (contributorLaneVerdictFunc's
// ReviewOff) and the one the review-stall self-report fires on
// (reviewVerdictEnforcers): the lane is on, it requires a verdict, a reviewer
// is configured, and review dispatch is off. It also requires that the lane
// evaluates at least one repository (contributorLaneEvaluatesSomeRepo): below
// ACMM level 6 RepoAutoMergeEnabled refuses every repository, the sweep skips
// them all and holds nothing, so there is no contradiction for the owner to
// act on (hivecommons/hive#27108). Nothing here changes either setting; the
// owner decides which one is wrong.
func reviewOffVerdictConfigError(cfg *config.Config) string {
	if cfg == nil || cfg.Review.ReviewDispatchEnabled() {
		return ""
	}
	lane := cfg.AutoMerge.ContributorLane
	if !lane.IsEnabled() || !lane.EffectiveRequireReviewerVerdict() || !contributorLaneReviewerConfigured(cfg) {
		return ""
	}
	if !contributorLaneEvaluatesSomeRepo(cfg) {
		return ""
	}
	return "Configuration error: auto_merge.contributor_lane.require_reviewer_verdict is true but review.require_approval is false, so this hive never dispatches a reviewer and green contributor-lane PRs wait for a review that is switched off. Fix: " + reviewOffVerdictConfigFix + "."
}

// contributorLaneEvaluatesSomeRepo reports whether the contributor-lane sweep
// evaluates any of the hive's repositories, and so can hold a head on the
// review-off contradiction. It is the predicate the lanes use to decide
// whether a repository's pull requests are evaluated at all
// (repoLanesEvaluateFunc): auto-merge is on for the repository
// (config.RepoAutoMergeEnabled), or an owner switched it off at L6 and the
// lanes still stage it observe-only (config.RepoAutoMergeSwitchedOff). Both
// are false for every repository below ACMM level 6. A config that lists no
// repositories is judged by the hive-wide rule alone (an empty name resolves
// no repo policy), so the alert is not lost on a hive whose repositories are
// discovered rather than listed.
func contributorLaneEvaluatesSomeRepo(cfg *config.Config) bool {
	repos := cfg.Project.Repos
	if len(repos) == 0 {
		repos = []string{""}
	}
	for _, repo := range repos {
		if cfg.RepoAutoMergeEnabled(repo) || cfg.RepoAutoMergeSwitchedOff(repo) {
			return true
		}
	}
	return false
}

// syncReviewOffVerdictConfigAlert raises or clears the alert from the current
// config. It is level-triggered and runs at boot, after every hive.yaml reload
// and after every config save (dashboard or API), so the banner tracks the
// saved settings and clears as soon as the pair is resolved.
//
// The check is evaluated on a save-lock-serialized copy of cfg
// (SnapshotForPublish), never on cfg itself: it ranges cfg.Agents
// (EnabledAgents), which dashboard and API savers write under the save lock
// on their own goroutines, and the after-save observer runs on the saving
// goroutine once that lock is released, so an unlocked live read there races
// the next saver in a burst of saves — the unrecoverable "concurrent map
// iteration and map write" that kills the process. The merge lanes read the
// same contradiction from their own sweep snapshot, so the banner and the
// held rows cannot disagree. A config whose snapshot cannot be taken leaves
// the alert as it was; the level-triggered next call retries.
func syncReviewOffVerdictConfigAlert(cfg *config.Config, sink reviewOffVerdictConfigSink, logger *slog.Logger) {
	if sink == nil || cfg == nil {
		return
	}
	snapshot, err := cfg.SnapshotForPublish()
	if err != nil {
		if logger != nil {
			logger.Error("cannot snapshot the config for the review-off contradiction alert", "error", err)
		}
		return
	}
	if msg := reviewOffVerdictConfigError(snapshot); msg != "" {
		sink.AddSystemAlert(reviewOffVerdictConfigAlertID, "error", msg)
		return
	}
	sink.ClearSystemAlert(reviewOffVerdictConfigAlertID)
}

// syncConfigContradictionAlerts runs the config-contradiction checks against
// the dashboard, when the dashboard exists.
func (b *boot) syncConfigContradictionAlerts() {
	if b == nil || b.dashSrv == nil {
		return
	}
	syncReviewOffVerdictConfigAlert(b.cfg, b.dashSrv, b.logger)
}
