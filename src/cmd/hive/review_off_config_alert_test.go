package main

import (
	"io"
	"log/slog"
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

// reviewOffContradictionConfig is an L6 hive with a reviewer agent and no
// review: or contributor_lane block: the defaults hold the contradiction and
// the lane can merge, so the alert describes a real hold.
func reviewOffContradictionConfig() *config.Config {
	level := config.SelfMergeMinACMMLevel
	return &config.Config{
		ACMMLevel:          &level,
		AgentRuntimeConfig: config.AgentRuntimeConfig{Agents: map[string]config.AgentConfig{"critic": {Enabled: true, Role: "reviewer"}}},
	}
}

// The contributor lane requiring a verdict while review dispatch is off is
// reported as a configuration error naming both settings and the fix, and
// the banner clears once the pair is resolved (hivecommons/hive#25484).
// The check runs on a save-lock-serialized snapshot of the config, so these
// assertions hold through the SnapshotForPublish round trip a real hive's
// after-save observer takes.
func TestReviewOffVerdictConfigAlertRaisedAndCleared(t *testing.T) {
	cfg := reviewOffContradictionConfig()
	sink := &fakeReviewOffAlertSink{}

	syncReviewOffVerdictConfigAlert(cfg, sink, nil)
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
	syncReviewOffVerdictConfigAlert(cfg, sink, nil)
	if _, ok := sink.alerts[reviewOffVerdictConfigAlertID]; ok {
		t.Fatal("alert not cleared after review.require_approval was turned on")
	}

	cfg = reviewOffContradictionConfig()
	off := false
	cfg.AutoMerge.ContributorLane.RequireReviewerVerdict = &off
	syncReviewOffVerdictConfigAlert(cfg, sink, nil)
	if _, ok := sink.alerts[reviewOffVerdictConfigAlertID]; ok {
		t.Fatal("alert raised although the lane does not require a verdict")
	}
}

// The alert check never reads the live config: it evaluates a
// save-lock-serialized SnapshotForPublish copy, because the after-save
// observer runs on the saving goroutine after the save lock is released and
// the check ranges cfg.Agents, which the next saver in a burst of saves
// writes under that lock — an unlocked live read is the unrecoverable
// "concurrent map iteration and map write". The snapshot must therefore
// carry the reviewer configuration the gate reads (a lost enabled flag or
// role would silently stop the alert firing on a real hive), and a config
// that cannot be snapshotted must leave the alert as it was rather than
// clear it from an unreadable copy (hivecommons/hive#25484).
func TestReviewOffVerdictConfigAlertReadsSnapshotNotLiveConfig(t *testing.T) {
	sink := &fakeReviewOffAlertSink{}
	logger := slog.New(slog.NewTextHandler(io.Discard, nil))

	// Raised through the snapshot copy, not the live config.
	syncReviewOffVerdictConfigAlert(reviewOffContradictionConfig(), sink, logger)
	if _, ok := sink.alerts[reviewOffVerdictConfigAlertID]; !ok {
		t.Fatalf("contradiction not reported through the snapshot; alerts=%v", sink.alerts)
	}

	// A nil config (or one whose snapshot cannot be taken) leaves the
	// existing alert untouched instead of clearing it.
	syncReviewOffVerdictConfigAlert(nil, sink, logger)
	if _, ok := sink.alerts[reviewOffVerdictConfigAlertID]; !ok {
		t.Fatal("nil config must leave the existing alert untouched")
	}

	// The boot method is a no-op without a dashboard to report to.
	(&boot{}).syncConfigContradictionAlerts()
	(&boot{cfg: reviewOffContradictionConfig()}).syncConfigContradictionAlerts()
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
	syncReviewOffVerdictConfigAlert(reviewOffContradictionConfig(), nil, nil) // nil sink is a no-op
}

// Below ACMM level 6 RepoAutoMergeEnabled refuses every repository, so the
// contributor-lane sweep skips them all and holds nothing: the defaults that
// form the contradiction describe nothing that can go wrong, and the alert
// stays down. At L6 it fires for a listed repository whose auto-merge is on or
// switched off (the lanes still stage it observe-only), and stays down when
// every listed repository is refused for another reason (hivecommons/hive#27108).
func TestReviewOffVerdictConfigErrorNeedsLaneThatEvaluatesARepo(t *testing.T) {
	for _, level := range []int{0, 1, 5} {
		cfg := reviewOffContradictionConfig()
		lvl := level
		cfg.ACMMLevel = &lvl
		cfg.Project.Org = "acme"
		cfg.Project.Repos = []string{"config"}
		if msg := reviewOffVerdictConfigError(cfg); msg != "" {
			t.Errorf("ACMM level %d: the contributor lane merges nothing, want no error, got %q", level, msg)
		}
	}
	unset := reviewOffContradictionConfig()
	unset.ACMMLevel = nil
	if msg := reviewOffVerdictConfigError(unset); msg != "" {
		t.Errorf("ACMM level unset: want no error, got %q", msg)
	}
	sink := &fakeReviewOffAlertSink{}
	low := reviewOffContradictionConfig()
	five := 5
	low.ACMMLevel = &five
	syncReviewOffVerdictConfigAlert(low, sink, nil)
	if _, ok := sink.alerts[reviewOffVerdictConfigAlertID]; ok {
		t.Fatal("alert raised on an L5 hive whose contributor lane holds nothing")
	}

	listed := reviewOffContradictionConfig()
	listed.Project.Org = "acme"
	listed.Project.Repos = []string{"config"}
	if msg := reviewOffVerdictConfigError(listed); msg == "" {
		t.Error("L6 hive with auto-merge on for its repository: want the error")
	}

	off := false
	switchedOff := reviewOffContradictionConfig()
	switchedOff.Project.Org = "acme"
	switchedOff.Project.Repos = []string{"config"}
	switchedOff.Project.RepoPolicies = []config.RepoPolicy{{Repo: "config", AutoMerge: &off}}
	if msg := reviewOffVerdictConfigError(switchedOff); msg == "" {
		t.Error("L6 repository switched off is still staged observe-only: want the error")
	}

	badStrategy := reviewOffContradictionConfig()
	badStrategy.Project.Org = "acme"
	badStrategy.Project.Repos = []string{"config"}
	badStrategy.Project.RepoPolicies = []config.RepoPolicy{{Repo: "config", MergeStrategy: "no-such-strategy"}}
	if msg := reviewOffVerdictConfigError(badStrategy); msg != "" {
		t.Errorf("L6 repository refused by an invalid merge_strategy: the lane evaluates nothing, want no error, got %q", msg)
	}
}
