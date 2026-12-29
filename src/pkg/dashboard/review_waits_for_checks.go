package dashboard

import (
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/review"
)

// Review waits for the head's checks (hivecommons/hive#27819).
//
// review.spare_ci_pending decides whether a head whose checks are still
// running may be reviewed. The planner has always applied it to the hive's own
// reviewers; the functions here apply it to ClankeR reviewers, who take heads
// from the reviewer lane or from a relay offer and never see the planner.

// noHeadroomReading is the headroom AllowsSpareReview reads as "unknown".
const noHeadroomReading = -1

// reviewWaitsForChecks reports whether a head whose checks are running is
// withheld from ClankeR reviewers now.
func (s *Server) reviewWaitsForChecks() bool {
	if s == nil || s.deps == nil || s.deps.Config == nil {
		return true
	}
	setting := s.deps.Config.Review.SpareCIPending
	headroom := float64(noHeadroomReading)
	if strings.HasPrefix(string(setting), config.SpareCIPendingWhenHeadroomAbove) {
		if pct := s.reviewCapacityNow(review.DispatchState{}).HeadroomPct; pct != nil {
			headroom = *pct
		}
	}
	return !setting.AllowsSpareReview(headroom)
}

// bindReviewClaimHead records the head a review claim was taken at, so a
// renewal can tell that a new commit replaced it.
func (s *Server) bindReviewClaimHead(claims *clankerLaneClaimStore, role, repo string, number int, holder string) {
	if entry, found, err := s.reviewQueueEntryFor(repo, number, time.Now()); err == nil && found {
		claims.bindReviewHead(role, repo, number, holder, entry.HeadSHA)
	}
}

// bindReviewHead records head on holder's live review claim. The first head
// stays for the life of the claim, as with bindClaimHead.
func (st *clankerLaneClaimStore) bindReviewHead(role, repo string, number int, holder, head string) {
	head = strings.TrimSpace(head)
	if st == nil || head == "" {
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	if unlockLedger := st.lockLedgerLocked(); unlockLedger != nil {
		defer unlockLedger()
	}
	key := clankerLaneClaimKey(role, repo, number)
	claim, ok := st.claims[key]
	if !ok || !strings.EqualFold(claim.Holder, holder) || claim.ReviewHeadSHA != "" {
		return
	}
	claim.ReviewHeadSHA = head
	st.claims[key] = claim
	st.persistLocked()
}

// releaseMovedReviewClaim releases holder's review claim when the pull request
// has a newer head than the one it was taken at, and reports whether it did.
// It fails closed: an unreadable queue, a pull request the queue does not
// hold, or a claim with no recorded head changes nothing.
func (s *Server) releaseMovedReviewClaim(claims *clankerLaneClaimStore, role, repo string, number int, holder string) bool {
	if resolveClankerLane(s.laneConfig(), role).Kind != clankerLaneReviewQueue {
		return false
	}
	held, ok := claims.claimRecord(role, repo, number)
	if !ok || held.ReviewHeadSHA == "" || !strings.EqualFold(held.Holder, holder) {
		return false
	}
	entry, found, err := s.reviewQueueEntryFor(repo, number, time.Now())
	if err != nil || !found || strings.TrimSpace(entry.HeadSHA) == "" || review.SameHeadSHA(entry.HeadSHA, held.ReviewHeadSHA) {
		return false
	}
	return claims.releaseGone(held)
}
