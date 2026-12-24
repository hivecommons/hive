package dashboard

import (
	"time"

	"github.com/hivecommons/hive/pkg/scheduler"
)

// adjudicationHeldElsewhere is the claim's own exclusion rules, asked for the
// listing: a pull request another role's worker, a relay or the hive's own fixer
// is fixing, or a reviewer is reviewing, cannot be claimed for adjudication. The
// hold is right to win. An adjudicator may push a repair to the same branch, and
// a ruling binds to a head the fixer is about to replace. An adjudicator's own
// claim is not "elsewhere": the listing marks that row with its holder.
func (s *Server) adjudicationHeldElsewhere(repo string, number int) (clankerLaneClaim, string, bool) {
	fixer, _, unlock := s.lockLaneFixClaim(clankerLaneAdjudication, "", repo, number, "")
	defer unlock()
	if fixer != nil && resolveClankerLane(s.laneConfig(), fixer.Role).Kind != clankerLaneAdjudication {
		why := "a worker is fixing this pull request: held by " + fixer.Holder
		if !fixer.ExpiresAt.IsZero() {
			why += " until " + fixer.ExpiresAt.UTC().Format(time.RFC3339)
		}
		return *fixer, why + "; it is offered here once that ends without a new head", true
	}
	if review, why := s.reviewAdjudicationConflict(clankerLaneAdjudication, repo, number); review != nil {
		return *review, why, true
	}
	return clankerLaneClaim{}, "", false
}

// adjudicationClaimable moves the rows no adjudicator can claim now from the
// offer to the withheld rows. Without it three workers polled a lane that offered
// three pull requests and refused every claim (hivecommons/hive#26634). The claim
// itself still answers `held` and names the holder.
func (s *Server) adjudicationClaimable(offerable []scheduler.ReviewerLaneRow, withheld []clankerRoleWorkWithheld) ([]scheduler.ReviewerLaneRow, []clankerRoleWorkWithheld) {
	var free []scheduler.ReviewerLaneRow
	for _, row := range offerable {
		claim, why, held := s.adjudicationHeldElsewhere(s.canonicalLaneRepo(row.Repo), row.Number)
		if !held {
			free = append(free, row)
			continue
		}
		withheld = append(withheld, clankerRoleWorkWithheld{
			Repo: row.Repo, Number: row.Number, Title: row.Title,
			Reason:    withheldReasonInFlight,
			Filtered:  withheldFilteredKey(withheldReasonInFlight),
			Short:     withheldShortPhrase(AdmissionWithheldItem{Reason: withheldReasonInFlight}),
			Detail:    why,
			ClaimedBy: claim.Holder,
		})
	}
	return free, withheld
}
