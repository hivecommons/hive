package dashboard

import (
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	stageengineprstage "github.com/hivecommons/hive/pkg/stageengine/prstage"
)

// hivecommons/hive#22264: a PR the hive approved on its head, parked at
// stage/085-needs-decision because branch protection wants an approving
// review the Hive App cannot give. Every required check passed; one
// non-required check (renovate/stability-days) stays pending by design for
// days. With that check red the card read Approve; with it pending the
// review rule read GitHub's "blocked" as possibly the running check, no rule
// claimed the PR, and the card fell through to
// unexplained:stage_085_not_your_turn ("No rule matched"). A pending check
// outside the required set now leaves it in Approve, as the red one does.
func TestDecidePRCard085PendingCheckStaysApprove22264(t *testing.T) {
	env := ownershipEnv11565(6)
	env.now = cardTestNow
	env.mergeLaneTakesAuthor = func(string, string) bool { return false }
	env.prParkReason = func(github.PullRequest) string { return stageengineprstage.AutoMergeReasonMergeRefusedReview }

	for _, tc := range []struct {
		name    string
		ci      string
		failing []string
	}{
		{name: "non-required check pending", ci: "pending"},
		{name: "non-required check red", ci: "failure", failing: []string{"renovate/stability-days"}},
	} {
		t.Run(tc.name, func(t *testing.T) {
			pr := cardPR(2264, "newcomer", config.PRNeedsDecisionStageLabel)
			pr.Mergeable, pr.MergeableState, pr.CIStatus = github.MergeableYes, "blocked", tc.ci
			pr.FailingChecks = tc.failing
			pr.Protection = &github.ProtectionFacts{
				ReviewDecision:            github.ReviewDecisionNone,
				CodeOwnerReviewRequired:   true,
				CodeOwnerRuleSource:       "branch protection",
				RequiredChecksKnown:       true,
				RequiredChecksAllReported: true,
				RequiredChecksPassed:      true,
			}
			verdict := &github.MergeVerdict{State: github.MergeVerdictBlocked, Reason: "blocked"}

			o := decidePROwnershipGated(pr, verdict, false, config.DashboardIssueBandsConfig{}, env)
			if !o.YourTurn || o.ReasonCode != OwnershipReasonReviewDecision {
				t.Fatalf("ownership %+v, want your turn with %q", o, OwnershipReasonReviewDecision)
			}
			got := decidePRCard(cardPRRow{repoFull: cardTestRepo, pr: pr, verdict: verdict, ownership: &o}, cardTestInputs(nil))
			if got.Key != cardBandApprove || got.ReasonCode != "ownership:"+OwnershipReasonReviewDecision {
				t.Fatalf("band %q code %q (reason %q), want %q ownership:%s", got.Key, got.ReasonCode, got.Reason, cardBandApprove, OwnershipReasonReviewDecision)
			}
		})
	}
}
