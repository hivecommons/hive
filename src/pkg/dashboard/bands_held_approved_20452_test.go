package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// hivecommons/hive#20452: a held PR that a trusted human approved at its
// current head shows as waiting for the operator, naming the hold label.
func TestPRBandHeldApprovedAtCurrentHeadWaitsForYou20452(t *testing.T) {
	now := time.Date(2026, 11, 29, 0, 0, 0, 0, time.UTC)
	const head = "fb8cd940aaaabbbbccccddddeeeeffff00001111"
	tests := []struct {
		name       string
		labels     []string
		held       bool
		protection *github.ProtectionFacts
		want       bool
	}{
		{
			name:   "human approval at current head",
			labels: []string{"decision-needed"},
			protection: &github.ProtectionFacts{
				ReviewDecision:          github.ReviewDecisionApproved,
				ApprovalsGiven:          1,
				LatestHumanReviewState:  github.ReviewDecisionApproved,
				LatestHumanReviewBy:     "owner",
				LatestHumanReviewCommit: strings.ToUpper(head),
			},
			want: true,
		},
		{
			name:   "human approval at an older head",
			labels: []string{"decision-needed"},
			protection: &github.ProtectionFacts{
				ReviewDecision:          github.ReviewDecisionApproved,
				ApprovalsGiven:          1,
				LatestHumanReviewState:  github.ReviewDecisionApproved,
				LatestHumanReviewBy:     "owner",
				LatestHumanReviewCommit: "0123456789abcdef0123456789abcdef01234567",
			},
		},
		{
			name:   "bot approval only",
			labels: []string{"decision-needed"},
			protection: &github.ProtectionFacts{
				ReviewDecision: github.ReviewDecisionApproved,
				ApprovalsGiven: 1,
			},
		},
		{
			name:   "human changes requested at current head",
			labels: []string{"decision-needed"},
			protection: &github.ProtectionFacts{
				LatestHumanReviewState:  github.ReviewDecisionChangesRequested,
				LatestHumanReviewBy:     "owner",
				LatestHumanReviewCommit: head,
			},
		},
		{
			name:   "approval at current head with a standing change request",
			labels: []string{"decision-needed"},
			protection: &github.ProtectionFacts{
				ReviewDecision:          github.ReviewDecisionChangesRequested,
				ApprovalsGiven:          1,
				ChangesRequestedBy:      []string{"reviewer"},
				LatestHumanReviewState:  github.ReviewDecisionApproved,
				LatestHumanReviewBy:     "owner",
				LatestHumanReviewCommit: head,
			},
		},
		{
			name: "not held",
			protection: &github.ProtectionFacts{
				LatestHumanReviewState:  github.ReviewDecisionApproved,
				LatestHumanReviewBy:     "owner",
				LatestHumanReviewCommit: head,
			},
		},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			pr := github.PullRequest{
				Number:     7,
				Labels:     tt.labels,
				HeadSHA:    head,
				Mergeable:  github.MergeableNo,
				Protection: tt.protection,
				UpdatedAt:  now,
				CreatedAt:  now,
			}
			got := prBand(pr, nil, tt.held, config.DashboardIssueBandsConfig{}, now, github.AutoMergeQueuedLabel, "")
			signal := false
			for _, s := range got.Signals {
				if strings.HasPrefix(s.Label, "waiting for you") {
					signal = true
				}
			}
			if !tt.want {
				if got.WaitingForYou != "" || signal {
					t.Fatalf("waiting_for_you = %q (signal %v), want none", got.WaitingForYou, signal)
				}
				return
			}
			if got.Band != "waiting" {
				t.Fatalf("band = %q, want waiting", got.Band)
			}
			if !signal {
				t.Fatalf("signals = %+v, want a waiting-for-you signal", got.Signals)
			}
			for _, part := range []string{"waiting for you", "@owner", "current head", "remove `decision-needed`", "release the hold from the dashboard"} {
				if !strings.Contains(got.WaitingForYou, part) {
					t.Fatalf("waiting_for_you = %q, want it to contain %q", got.WaitingForYou, part)
				}
			}
		})
	}
}
