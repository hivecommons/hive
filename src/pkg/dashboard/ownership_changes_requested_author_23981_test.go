package dashboard

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// hivecommons/hive#23981: a same-repo PR whose current head carries a
// trusted person's CHANGES_REQUESTED review is waiting on its author, not on
// the reviewer. The stage engine already says so (stage/071-needs-author),
// but the your-turn review rule fired first on GitHub's reviewDecision and
// put the PR in the Approve band, offering a review that cannot move it until
// the author pushes. Once a new head is pushed the change request is no
// longer against the head, and the reviewer's turn returns.

const (
	head23981   = "fa68ba6670d4a1e2f3b4c5d6e7f8091a2b3c4d5e"
	pushed23981 = "72ab0051c9e8d7c6b5a4938271605f4e3d2c1b0a"
)

// changeRequestOn23981 stamps a trusted person's standing CHANGES_REQUESTED
// review, submitted against commit, on pr.
func changeRequestOn23981(pr github.PullRequest, commit string) github.PullRequest {
	pr.Protection = &github.ProtectionFacts{
		ReviewDecision:               github.ReviewDecisionChangesRequested,
		ChangesRequestedBy:           []string{"Danathar"},
		ChangesRequestedByWriters:    []string{"Danathar"},
		LatestHumanReviewState:       github.ReviewDecisionChangesRequested,
		LatestHumanReviewBy:          "Danathar",
		LatestHumanReviewCommit:      commit,
		LatestHumanReviewSubmittedAt: ownershipNow11565.Add(-2 * time.Hour),
	}
	return pr
}

func TestChangeRequestOnCurrentHeadIsAuthorTurn23981(t *testing.T) {
	onHead := changeRequestOn23981(personPR11565("stage/071-needs-author"), head23981)
	onHead.HeadSHA = head23981

	pushed := changeRequestOn23981(personPR11565("stage/071-needs-author"), head23981)
	pushed.HeadSHA = pushed23981

	reRequested := changeRequestOn23981(personPR11565("stage/071-needs-author"), head23981)
	reRequested.HeadSHA = head23981
	reRequested.RequestedReviewers = []string{"Danathar"}

	unknownCommit := changeRequestOn23981(personPR11565("stage/071-needs-author"), "")
	unknownCommit.HeadSHA = head23981

	reviewRequired := personPR11565("stage/071-needs-author")
	reviewRequired.HeadSHA = head23981
	reviewRequired.Protection = &github.ProtectionFacts{ReviewDecision: github.ReviewDecisionReviewRequired}

	cases := []struct {
		name string
		pr   github.PullRequest
		want want11565
	}{
		// The reported defect: the review is against the head, so the author
		// must push. Not the reviewer's turn.
		{"changes requested on the current head", onHead, notYours11565},
		// The author pushed after the review: now the reviewer re-reviews.
		{"author pushed after the change request", pushed, reviewDecision12378},
		// The hive addressed the points and re-requested the review (#19538):
		// a re-approval, not another author push.
		{"review re-requested after the points were addressed", reRequested, reviewDecision12378},
		// Without the commit the review was submitted against, the card
		// cannot prove the author has not pushed: keep the reviewer's turn.
		{"review commit not read", unknownCommit, reviewDecision12378},
		// A genuinely outstanding verdict is still the reviewer's turn.
		{"approving review genuinely required", reviewRequired, reviewDecision12378},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			got := decidePROwnershipGated(tc.pr, nil, false, config.DashboardIssueBandsConfig{}, ownershipEnv11565(5))
			checkOwnership11565(t, got, tc.want)
		})
	}
}

// TestChangeRequestAuthorTurnCardBand23981 pins the band a person sees: the
// reported Approve row becomes Blocked -> Author to update the PR, and a new
// head hands it back to the reviewer.
func TestChangeRequestAuthorTurnCardBand23981(t *testing.T) {
	cfg := config.DashboardIssueBandsConfig{}
	env := ownershipEnv11565(5)

	onHead := changeRequestOn23981(personPR11565("stage/071-needs-author"), head23981)
	onHead.HeadSHA = head23981
	o := decidePROwnershipGated(onHead, nil, false, cfg, env)
	band := decidePRCard(cardPRRow{repoFull: onHead.Repo, pr: onHead, ownership: &o}, cardTestInputs(nil))
	if band.Key != cardBandAuthorUpdate || band.Group != cardGroupBlocked {
		t.Fatalf("changes requested on the head: band %q group %q, want %q %q (%s)", band.Key, band.Group, cardBandAuthorUpdate, cardGroupBlocked, band.Reason)
	}

	// The same head before the stage pass labels it: the card still waits on
	// the author rather than saying the hive moves it on its own.
	unstaged := changeRequestOn23981(personPR11565(), head23981)
	unstaged.HeadSHA = head23981
	o = decidePROwnershipGated(unstaged, nil, false, cfg, env)
	band = decidePRCard(cardPRRow{repoFull: unstaged.Repo, pr: unstaged, ownership: &o}, cardTestInputs(nil))
	if band.Key != cardBandAuthorUpdate || band.ReasonCode != "flags:no_stage:review_changes" {
		t.Fatalf("changes requested on the head with no stage: band %q code %q, want %q flags:no_stage:review_changes (%s)", band.Key, band.ReasonCode, cardBandAuthorUpdate, band.Reason)
	}

	pushed := changeRequestOn23981(personPR11565("stage/071-needs-author"), head23981)
	pushed.HeadSHA = pushed23981
	o = decidePROwnershipGated(pushed, nil, false, cfg, env)
	band = decidePRCard(cardPRRow{repoFull: pushed.Repo, pr: pushed, ownership: &o}, cardTestInputs(nil))
	if band.Key != cardBandApprove || band.Group != cardGroupYourTurn {
		t.Fatalf("after the author pushed: band %q group %q, want %q %q (%s)", band.Key, band.Group, cardBandApprove, cardGroupYourTurn, band.Reason)
	}
}
