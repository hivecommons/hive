package dashboard

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
)

// hivecommons/hive#27819: the reviewer lane withholds a head whose checks are
// running from the listing, the count and the claim, unless the setting allows
// it, and offers it once they pass.
func TestReviewerLaneWaitsForChecks(t *testing.T) {
	s := reviewerLaneAdmissionTestServer(t)
	actionable := s.lastActionableForPRModels()
	pr := &actionable.PRs.Items[0]
	if pr.Number != admissionPRGreen050 {
		t.Fatalf("fixture order changed: first PR is #%d", pr.Number)
	}
	claimable := func() (string, bool) {
		_, withheld, inLane, known, err := s.claimInReviewQueueLane(admissionReviewer, "myorg/repo1", admissionPRGreen050)
		if err != nil || !known {
			t.Fatalf("lane unreadable: known=%v err=%v", known, err)
		}
		return withheld, inLane
	}

	if _, ok := claimable(); !ok {
		t.Fatal("a green head is not claimable")
	}
	pr.CIStatus, pr.CIChecksRunning = "pending", true
	if reason, ok := claimable(); ok || reason != withheldReasonReviewChecksRunning {
		t.Fatalf("running head: claimable=%v reason=%q, want withheld as %s", ok, reason, withheldReasonReviewChecksRunning)
	}
	s.deps.Config.Review.SpareCIPending = config.SpareCIPendingAlways
	if _, ok := claimable(); !ok {
		t.Fatal("spare_ci_pending: always must offer a running head")
	}
}

func TestReviewClaimEndsWhenTheHeadMoves(t *testing.T) {
	s := reviewerLaneAdmissionTestServer(t)
	claims := s.clankerLaneClaims()
	holder := laneClaimHolder(admissionReviewer, "w1")
	if _, status, _ := claims.Claim("reviewer", "myorg/repo1", admissionPRGreen050, string(clankerLaneReviewQueue), holder); status != "claimed" {
		t.Fatalf("claim status = %q", status)
	}
	s.bindReviewClaimHead(claims, "reviewer", "myorg/repo1", admissionPRGreen050, holder)
	if s.releaseMovedReviewClaim(claims, "reviewer", "myorg/repo1", admissionPRGreen050, holder) {
		t.Fatal("the claim was released on an unchanged head")
	}
	s.lastActionableForPRModels().PRs.Items[0].HeadSHA = "newhead"
	if !s.releaseMovedReviewClaim(claims, "reviewer", "myorg/repo1", admissionPRGreen050, holder) {
		t.Fatal("the claim survived a new head")
	}
	if _, held := claims.liveClaim("reviewer", "myorg/repo1", admissionPRGreen050); held {
		t.Fatal("the released claim is still live")
	}
}

func TestReviewQueueEntryCarriesChecksRunning(t *testing.T) {
	queue := ghpkg.ReviewQueueFromActionable(&ghpkg.ActionableResult{PRs: ghpkg.PRResult{Items: []ghpkg.PullRequest{
		{Repo: "repo1", Number: 1, HeadSHA: "h", CIStatus: "pending", CIChecksRunning: true, CreatedAt: time.Now()},
	}}}, ghpkg.ReviewQueueOptions{Org: "myorg", Now: time.Now()})
	if len(queue) != 1 || !queue[0].ChecksRunning {
		t.Fatalf("queue = %+v, want checks_running", queue)
	}
}
