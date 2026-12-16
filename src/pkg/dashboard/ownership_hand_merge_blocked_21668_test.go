package dashboard

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// hivecommons/hive#21668: a hand-merge row says "merge it by hand" only when
// GitHub would merge the PR. Runs awaiting a maintainer's approval are named
// first and stay in Needs a person; a conflict or a failing required check
// waits on the author; an unknown mergeability keeps today's wording.
func TestHandMergeRowReadsGitHubBlock21668(t *testing.T) {
	const head = "abc123"
	const verdictReason = "auto-merge is off for this repo; a person merges it"
	verdict := &github.MergeVerdict{State: github.MergeVerdictOutstanding, HandMerge: true, Reason: verdictReason}
	pr := func(mergeable github.Mergeable, state string) github.PullRequest {
		p := personPR11565()
		p.HeadSHA = head
		p.Mergeable = mergeable
		p.MergeableState = state
		return p
	}
	awaiting := func(p github.PullRequest, activityHead string, n int) github.PullRequest {
		p.CIActivity = &github.PRCIActivity{Head: activityHead, WorkflowApproval: &github.PRWorkflowApproval{Pending: n, RunIDs: []int64{1}}}
		return p
	}
	redRequired := pr(github.MergeableNo, "blocked")
	redRequired.CIStatus = "failure"
	redRequired.FailingChecks = []string{"build"}
	redRequired.Protection = &github.ProtectionFacts{RequiredChecksKnown: true, FailingRequiredChecks: []string{"build"}}

	dirtyHeld := awaiting(pr(github.MergeableNo, "dirty"), head, 2)
	unknownRequired := pr(github.MergeableNo, "blocked")
	unknownRequired.CIStatus = "failure"
	unknownRequired.FailingChecks = []string{"lint"}
	missingRequired := pr(github.MergeableNo, "blocked")
	missingRequired.Protection = &github.ProtectionFacts{RequiredChecksKnown: true, MissingRequiredChecks: []string{"e2e"}}

	cases := []struct {
		name       string
		pr         github.PullRequest
		yourTurn   bool
		code       string
		band       string
		reasonHas  string
		reasonNot  string
		waitingFor bool
	}{
		{"mergeable is unchanged", awaiting(pr(github.MergeableYes, "clean"), head, 2), true, OwnershipReasonHandMerge, cardBandHandMerge, "Hive will not merge this PR: " + verdictReason, "Approve", false},
		{"runs awaiting approval", awaiting(pr(github.MergeableNo, "blocked"), head, 37), true, OwnershipReasonHandMergeRunsAwaitingApproval, cardBandTurnOther, "Approve the waiting workflow runs (37)", "", false},
		{"conflict", pr(github.MergeableNo, "dirty"), false, OwnershipReasonHandMergeNotMergeable, cardBandAuthorUpdate, "merge conflict", "merges it", true},
		{"conflict with held runs", dirtyHeld, false, OwnershipReasonHandMergeNotMergeable, cardBandAuthorUpdate, "merge conflict", "Approve", true},
		{"red with unknown required set", unknownRequired, true, OwnershipReasonHandMerge, cardBandHandMerge, verdictReason, "required check", false},
		{"missing required check", missingRequired, true, OwnershipReasonHandMergeCheckMissing, cardBandTurnOther, "required check e2e not reported", "merges it", false},
		{"failing required check", redRequired, false, OwnershipReasonHandMergeNotMergeable, cardBandAuthorUpdate, "required check build failing", "merges it", true},
		{"mergeability unknown keeps today's text", awaiting(pr(github.MergeableUnknown, ""), head, 3), true, OwnershipReasonHandMerge, cardBandHandMerge, "Hive will not merge this PR: " + verdictReason, "Approve", false},
		{"runs awaiting on another head", awaiting(pr(github.MergeableNo, "blocked"), "old", 3), true, OwnershipReasonHandMerge, cardBandHandMerge, "Hive will not merge this PR: " + verdictReason, "Approve", false},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := decidePROwnershipGated(tc.pr, verdict, false, config.DashboardIssueBandsConfig{}, ownershipEnv11565(5))
			if got.YourTurn != tc.yourTurn || got.ReasonCode != tc.code || got.WaitingElsewhere != tc.waitingFor {
				t.Fatalf("got %+v, want your_turn=%v waiting=%v code %q", got, tc.yourTurn, tc.waitingFor, tc.code)
			}
			if tc.yourTurn && got.Verb != OwnershipVerbReview {
				t.Fatalf("verb = %q, want %q", got.Verb, OwnershipVerbReview)
			}
			if !strings.Contains(got.Reason, tc.reasonHas) {
				t.Fatalf("reason = %q, want it to contain %q", got.Reason, tc.reasonHas)
			}
			if tc.reasonNot != "" && strings.Contains(got.Reason, tc.reasonNot) {
				t.Fatalf("reason = %q, must not contain %q", got.Reason, tc.reasonNot)
			}
			band := decidePRCard(cardPRRow{repoFull: cardTestRepo, pr: tc.pr, verdict: verdict, ownership: &got}, cardTestInputs(nil))
			if band.Key != tc.band {
				t.Fatalf("card band = %q (%s), want %q", band.Key, band.ReasonCode, tc.band)
			}
			if wantGroup := cardBandDefs[tc.band].group; band.Group != wantGroup {
				t.Fatalf("card group = %q, want %q", band.Group, wantGroup)
			}
			if tc.yourTurn && band.Group != cardGroupYourTurn {
				t.Fatalf("card group = %q, want the Your turn group", band.Group)
			}
		})
	}
}
