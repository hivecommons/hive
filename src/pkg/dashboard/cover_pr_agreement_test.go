package dashboard

import (
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The scanner lane and the board read one fact — an open pull request covers
// this issue — and must agree about it (hivecommons/pluk#601, #611). The lane
// refuses the issue under open_pr_claim; the issue's stage is
// stage/040-covered-by-pr; and Actionable-now does not count it. When that PR
// closes unmerged all three flip back: the lane admits the issue, the stage is
// 010-actionable, and the board counts it again. These tests drive both
// outputs from the same fixture so a future change cannot move one without the
// other.

const (
	coverAgreeBoardIssue = 611
	coverAgreeBoardPR    = 612
	coverAgreeBoardRepo  = "hivecommons/pluk"
	coverAgreeBoardName  = "pluk"
)

// coverAgreeClaim is the ledger claim PR #612 makes on issue #611.
var coverAgreeClaim = ghpkg.IssueClaim{
	Repo: coverAgreeBoardName, Issue: coverAgreeBoardIssue,
	PRNumber: coverAgreeBoardPR, PRRepo: coverAgreeBoardName,
	PRAuthor: "hive[bot]", Closing: true,
}

// coverAgreeAdmission is the scanner lane's answer for the issue when the
// claim ledger answers from claims (nil = no claim).
func coverAgreeAdmission(t *testing.T, claims ...ghpkg.IssueClaim) contributorAdmissionDecision {
	t.Helper()
	hub, s := withheldHub(t, func(issue map[string]any) {
		issue["number"] = float64(coverAgreeBoardIssue)
		issue["title"] = "[operations] no maintainer notification when the release pipeline fails"
	})
	s.deps.IssueClaimed = func(repo string, number int) (ghpkg.IssueClaim, bool) {
		for _, c := range claims {
			if c.Issue == number && (repo == c.Repo || repo == coverAgreeBoardRepo) {
				return c, true
			}
		}
		return ghpkg.IssueClaim{}, false
	}
	return hub.evaluateContributorNeutralAdmission(nil, contributorAdmissionCandidate{
		repoFull: coverAgreeBoardRepo,
		repoName: coverAgreeBoardName,
		number:   coverAgreeBoardIssue,
		ref:      refFromIssueMap(coverAgreeBoardRepo, map[string]any{"number": float64(coverAgreeBoardIssue)}),
	})
}

// coverAgreeStage is the stage the issue stage sweep derives for the same
// fixture: the claim the guard would annotate onto the row.
func coverAgreeStage(claim *ghpkg.IssueClaimContext) stagelabels.Stage {
	stage, _, _ := ghpkg.IssueStageFor(ghpkg.IssueStageInput{
		Repo:   coverAgreeBoardRepo,
		Number: coverAgreeBoardIssue,
		Title:  "[operations] no maintainer notification when the release pipeline fails",
		Claim:  claim,
	}, nil)
	return stage
}

// coverAgreeBoard counts the issue in the board's Actionable-now partition,
// reading the stage label the sweep wrote.
func coverAgreeBoard(t *testing.T, stage stagelabels.Stage) overviewKindPartition {
	t.Helper()
	status := &StatusPayload{HiveID: "hive-test", Repos: []FrontendRepo{{
		Name: coverAgreeBoardName, Full: coverAgreeBoardRepo,
		ActionableIssues: []any{ghpkg.Issue{
			Repo: coverAgreeBoardRepo, Number: coverAgreeBoardIssue,
			Title:             "[operations] no maintainer notification when the release pipeline fails",
			Author:            "hive[bot]",
			HumanAcknowledged: true,
			Labels:            []string{stage.Label()},
			CreatedAt:         ownershipNow11565, UpdatedAt: ownershipNow11565,
		}},
		WorkBreakdown: &ghpkg.RepoWorkBreakdown{Issues: ghpkg.RepoIssueBreakdown{Actionable: 1}},
	}}}
	decideRepoOwnership(status.Repos, config.DashboardIssueBandsConfig{}, ownershipEnv11565(5))
	return overviewPartitionOf(status, "").issues
}

// TestCovererPRLaneAndBoardAgree: with the PR open the lane refuses the issue
// and the board does not count it; with the PR closed unmerged the lane admits
// it and the board counts it. The stage follows the same fact in both cases.
func TestCovererPRLaneAndBoardAgree(t *testing.T) {
	claim := coverAgreeClaim
	open := &ghpkg.IssueClaimContext{PRNumber: claim.PRNumber, PRRepo: claim.PRRepo, PRAuthor: claim.PRAuthor, Closing: claim.Closing}

	// Open covering PR.
	decision := coverAgreeAdmission(t, claim)
	if decision.admitted || decision.reason != contributorAdmissionReasonOpenPRClaim {
		t.Fatalf("lane admitted = %v (reason %q), want refused under %s", decision.admitted, decision.reason, contributorAdmissionReasonOpenPRClaim)
	}
	if got := coverAgreeStage(open); got != stagelabels.CoveredByPR {
		t.Fatalf("stage = %s, want %s", got, stagelabels.CoveredByPR)
	}
	if part := coverAgreeBoard(t, stagelabels.CoveredByPR); part.actionable != 0 || part.waiting != 1 || part.waitingByCause[waitingCauseCovered] != 1 {
		t.Fatalf("board partition = %+v, want the issue waiting (covered), not actionable", part)
	}

	// The PR closed unmerged: no claim, stage 010, admitted and counted.
	decision = coverAgreeAdmission(t)
	if !decision.admitted {
		t.Fatalf("lane refused a released issue: reason %q", decision.reason)
	}
	if got := coverAgreeStage(nil); got != stagelabels.Actionable {
		t.Fatalf("stage = %s, want %s", got, stagelabels.Actionable)
	}
	if part := coverAgreeBoard(t, stagelabels.Actionable); part.actionable != 1 || part.waiting != 0 {
		t.Fatalf("board partition = %+v, want the issue counted actionable", part)
	}
}

// TestCovererPRPartialClaimLaneAndBoardAgree: a non-closing "Refs #N" claim is
// refused by the same lane and staged in the same 040 family (partial), so the
// board does not count it either.
func TestCovererPRPartialClaimLaneAndBoardAgree(t *testing.T) {
	claim := coverAgreeClaim
	claim.Closing, claim.Reference = false, true
	decision := coverAgreeAdmission(t, claim)
	if decision.admitted || decision.reason != contributorAdmissionReasonOpenPRClaim {
		t.Fatalf("lane admitted = %v (reason %q), want refused under %s", decision.admitted, decision.reason, contributorAdmissionReasonOpenPRClaim)
	}
	partial := &ghpkg.IssueClaimContext{PRNumber: claim.PRNumber, PRRepo: claim.PRRepo, Closing: false, Reference: true}
	if got := coverAgreeStage(partial); got != stagelabels.CoveredByPR {
		t.Fatalf("stage = %s, want %s (partial cover)", got, stagelabels.CoveredByPR)
	}
	if part := coverAgreeBoard(t, stagelabels.CoveredByPR); part.actionable != 0 || part.waiting != 1 {
		t.Fatalf("board partition = %+v, want the partial cover not counted actionable", part)
	}
}
