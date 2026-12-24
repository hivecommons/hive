package main

import (
	"github.com/hivecommons/hive/pkg/config"
)

// reviewOffVerdictConfigAlertID is the dashboard system-alert id for the
// contradiction hivecommons/hive#25484 reports: the contributor lane requires
// a reviewer verdict while review dispatch is off, so every green head in
// that lane waits for a verdict that can never arrive.
const reviewOffVerdictConfigAlertID = "config-review-verdict-without-dispatch"

// reviewOffVerdictConfigFix is the one-line remedy, shared by the dashboard
// alert and the held-row captions so both name the same keys.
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
// is configured, and review dispatch is off. Nothing here changes either
// setting; the owner decides which one is wrong.
func reviewOffVerdictConfigError(cfg *config.Config) string {
	if cfg == nil || cfg.Review.ReviewDispatchEnabled() {
		return ""
	}
	lane := cfg.AutoMerge.ContributorLane
	if !lane.IsEnabled() || !lane.EffectiveRequireReviewerVerdict() || !contributorLaneReviewerConfigured(cfg) {
		return ""
	}
	return "Configuration error: auto_merge.contributor_lane.require_reviewer_verdict is true but review.require_approval is false, so this hive never dispatches a reviewer and green contributor-lane PRs wait for a review that is switched off. Fix: " + reviewOffVerdictConfigFix + "."
}

// syncReviewOffVerdictConfigAlert raises or clears the alert from the current
// config. It is level-triggered and runs at boot, after every hive.yaml reload
// and after every config save (dashboard or API), so the banner tracks the
// saved settings and clears as soon as the pair is resolved.
func syncReviewOffVerdictConfigAlert(cfg *config.Config, sink reviewOffVerdictConfigSink) {
	if sink == nil {
		return
	}
	if msg := reviewOffVerdictConfigError(cfg); msg != "" {
		sink.AddSystemAlert(reviewOffVerdictConfigAlertID, "error", msg)
		return
	}
	sink.ClearSystemAlert(reviewOffVerdictConfigAlertID)
}

// syncConfigContradictionAlerts runs the config-contradiction checks against
// the live config and the dashboard, when the dashboard exists.
func (b *boot) syncConfigContradictionAlerts() {
	if b == nil || b.dashSrv == nil {
		return
	}
	syncReviewOffVerdictConfigAlert(b.cfg, b.dashSrv)
}
