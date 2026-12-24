package main

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
)

type fakeReviewOffAlertSink struct {
	alerts map[string]string
}

func (f *fakeReviewOffAlertSink) AddSystemAlert(id, severity, message string) {
	if f.alerts == nil {
		f.alerts = map[string]string{}
	}
	f.alerts[id] = severity + ": " + message
}

func (f *fakeReviewOffAlertSink) ClearSystemAlert(id string) { delete(f.alerts, id) }

func reviewOffContradictionConfig() *config.Config {
	return &config.Config{AgentRuntimeConfig: config.AgentRuntimeConfig{Agents: map[string]config.AgentConfig{"critic": {Enabled: true, Role: "reviewer"}}}}
}

// The contributor lane requiring a verdict while review dispatch is off is
// reported as a configuration error naming both settings and the fix, and
// the banner clears once the pair is resolved (hivecommons/hive#25484).
func TestReviewOffVerdictConfigAlertRaisedAndCleared(t *testing.T) {
	cfg := reviewOffContradictionConfig()
	sink := &fakeReviewOffAlertSink{}

	syncReviewOffVerdictConfigAlert(cfg, sink)
	got, ok := sink.alerts[reviewOffVerdictConfigAlertID]
	if !ok {
		t.Fatalf("contradiction not reported; alerts=%v", sink.alerts)
	}
	for _, want := range []string{"error: ", "auto_merge.contributor_lane.require_reviewer_verdict", "review.require_approval", "Fix: set review.require_approval: true"} {
		if !strings.Contains(got, want) {
			t.Errorf("alert %q missing %q", got, want)
		}
	}
	if cfg.Review.RequireApproval || cfg.AutoMerge.ContributorLane.RequireReviewerVerdict != nil {
		t.Fatal("the check must not change either setting")
	}

	cfg.Review.RequireApproval = true
	syncReviewOffVerdictConfigAlert(cfg, sink)
	if _, ok := sink.alerts[reviewOffVerdictConfigAlertID]; ok {
		t.Fatal("alert not cleared after review.require_approval was turned on")
	}

	cfg = reviewOffContradictionConfig()
	off := false
	cfg.AutoMerge.ContributorLane.RequireReviewerVerdict = &off
	syncReviewOffVerdictConfigAlert(cfg, sink)
	if _, ok := sink.alerts[reviewOffVerdictConfigAlertID]; ok {
		t.Fatal("alert raised although the lane does not require a verdict")
	}
}

func TestReviewOffVerdictConfigErrorNeedsLaneAndReviewer(t *testing.T) {
	noReviewer := &config.Config{AgentRuntimeConfig: config.AgentRuntimeConfig{Agents: map[string]config.AgentConfig{"scanner": {Enabled: true, Role: "scanner"}}}}
	if msg := reviewOffVerdictConfigError(noReviewer); msg != "" {
		t.Errorf("no reviewer configured: the lane does not hold on review-off, want no error, got %q", msg)
	}
	laneOff := reviewOffContradictionConfig()
	disabled := false
	laneOff.AutoMerge.ContributorLane.Enabled = &disabled
	if msg := reviewOffVerdictConfigError(laneOff); msg != "" {
		t.Errorf("contributor lane disabled: want no error, got %q", msg)
	}
	if msg := reviewOffVerdictConfigError(nil); msg != "" {
		t.Errorf("nil config: want no error, got %q", msg)
	}
	syncReviewOffVerdictConfigAlert(reviewOffContradictionConfig(), nil) // nil sink is a no-op
}
