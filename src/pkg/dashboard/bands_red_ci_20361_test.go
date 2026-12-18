package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// ciStatusFailure20361 mirrors the unexported ciStatusFailure constant the
// GitHub client sets on a red PR (src/pkg/github/client.go).
const ciStatusFailure20361 = "failure"

func TestPRBandRedCIIsBlocked20361(t *testing.T) {
	now := time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)
	outstanding := &github.MergeVerdict{State: github.MergeVerdictOutstanding}

	tests := []struct {
		name    string
		labels  []string
		verdict *github.MergeVerdict
		status  string
	}{
		{name: "client failure, not queued", verdict: outstanding, status: ciStatusFailure20361},
		{name: "client failure, queued with auto-merge label", labels: []string{github.AutoMergeQueuedLabel}, verdict: outstanding, status: ciStatusFailure20361},
		{name: "legacy failing, queued with auto-merge label", labels: []string{github.AutoMergeQueuedLabel}, status: "failing"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pr := github.PullRequest{
				Number:        1,
				Labels:        tt.labels,
				Mergeable:     github.MergeableYes,
				CIStatus:      tt.status,
				FailingChecks: []string{"build"},
				UpdatedAt:     now,
				CreatedAt:     now,
			}
			got := prBand(pr, tt.verdict, false, config.DashboardIssueBandsConfig{}, now, github.AutoMergeQueuedLabel, "")
			if got.Band != "blocked" {
				t.Fatalf("band = %q, want blocked", got.Band)
			}
			found := false
			for _, s := range got.Signals {
				if s.Glyph == "✗ CI" {
					found = true
				}
				if s.Glyph == "✓" {
					t.Errorf("blocked red-CI PR still carries the merge-eligible signal %q", s.Label)
				}
			}
			if !found {
				t.Errorf("signals %+v missing the failing CI signal", got.Signals)
			}
		})
	}
}

// The sweep returns an eligible verdict for a PR red only on non-required
// checks and merges it, so that verdict keeps the PR merge-eligible.
func TestPRBandEligibleVerdictWithOptionalRedStaysEligible20361(t *testing.T) {
	now := time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)
	verdict := &github.MergeVerdict{State: github.MergeVerdictEligible}
	pr := github.PullRequest{Number: 1, Mergeable: github.MergeableYes, CIStatus: ciStatusFailure20361, FailingChecks: []string{"e2e-optional"}, UpdatedAt: now, CreatedAt: now}
	if got := prBand(pr, verdict, false, config.DashboardIssueBandsConfig{}, now, github.AutoMergeQueuedLabel, ""); got.Band != "eligible" {
		t.Fatalf("band = %q, want eligible", got.Band)
	}
}

func TestPRBandRedCIStillWaitingWhenHeld20361(t *testing.T) {
	now := time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)
	pr := github.PullRequest{Number: 1, CIStatus: ciStatusFailure20361, FailingChecks: []string{"build"}, UpdatedAt: now, CreatedAt: now}
	if got := prBand(pr, nil, true, config.DashboardIssueBandsConfig{}, now, github.AutoMergeQueuedLabel, ""); got.Band != "waiting" {
		t.Fatalf("band = %q, want waiting", got.Band)
	}
}

func TestPRBandGreenQueuedStaysEligible20361(t *testing.T) {
	now := time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)
	pr := github.PullRequest{Number: 1, Labels: []string{github.AutoMergeQueuedLabel}, CIStatus: "success", UpdatedAt: now, CreatedAt: now}
	if got := prBand(pr, nil, false, config.DashboardIssueBandsConfig{}, now, github.AutoMergeQueuedLabel, ""); got.Band != "eligible" {
		t.Fatalf("band = %q, want eligible", got.Band)
	}
	if rule := prBandSpec("eligible", config.DashboardIssueBandsConfig{}).Rule; strings.Contains(rule, "merges on its own") {
		t.Errorf("eligible rule %q still promises a red queued PR merges on its own", rule)
	}
}
