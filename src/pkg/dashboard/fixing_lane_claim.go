package dashboard

import (
	"context"
)

// The fixing lane's claim: one fixer per pull request.
//
// A lane claim is keyed by role (clankerLaneClaimKey), which is right for an
// issue: each issue lane offers its own issues. The stage-070 fixing rows are
// different. Every issue-lane role reads the SAME rows
// (clankerFixingLaneItems), so a role-keyed claim let a scanner and a quality
// worker each take the same PR, each be told "claimed", and both push to one
// branch. The claim on a fixing row is therefore exclusive per PR: a live fix
// claim on repo#number in any other role refuses the take by name, under the
// same store lock and ledger lock as the take itself, so two racing claims in
// two roles (or in two processes sharing the ledger) cannot both succeed.
//
// A review-lane claim is not a fix claim (a reviewer reads the head, it does
// not push to it) and never blocks a fixer.
//
// This file is the ONE claim path for a 070 row:
//
//   - (*Server).takeLaneClaim is what the claim endpoint calls for every
//     lane; it routes a fixing row to ClaimFixingExclusive.
//   - (*clankerLaneClaimStore).ClaimFixingExclusive is the take.
//   - (*clankerLaneClaimStore).LiveFixClaim is the read: "does a role-work
//     worker hold this PR's fix right now", for the board and for any other
//     surface that must not hand the same PR to a second writer.

// fixClaimLocked returns the live fix claim on repo#number across roles,
// skipping exceptRole's own (pass "" to consider every role). A review-lane
// claim is not a fix. When several roles hold the number the most recently
// active claim wins, so the answer does not depend on map order. repo may be
// short or qualified, in either direction, by sameLaneRepo - the one spelling
// rule the claim endpoint uses. Both the "is a fix" test and the repo match
// are the shared helpers of the one-fixer rule (clankerLaneClaimIsFix,
// sameLaneRepo, fixer_exclusivity.go), not local re-spellings of them: the
// fix queue's exclusivity check and this cross-role take sit in the same
// claim path, and a future edit to one encoding must not leave the other
// behind (#25807 review). Callers hold st.mu and have already refreshed and
// pruned.
func (st *clankerLaneClaimStore) fixClaimLocked(repo string, number int, exceptRole string) (clankerLaneClaim, bool) {
	want := normalizeClankerLaneRepo(repo)
	var best clankerLaneClaim
	found := false
	for _, claim := range st.claims {
		if claim.Number != number || !clankerLaneClaimIsFix(claim) {
			continue
		}
		if exceptRole != "" && claim.Role == exceptRole {
			continue
		}
		if !sameLaneRepo(claim.Repo, want) {
			continue
		}
		if !found || lastActivity(claim).After(lastActivity(best)) {
			best, found = claim, true
		}
	}
	return best, found
}

// LiveFixClaim returns the live fix claim on repo#number in any role's lane,
// whatever spelling the claim was taken under. It is the board's read of "a
// role-work worker is fixing this item right now" (stageTrackerLaneClaim), so
// a claimed fixing PR reads Remediating instead of unclaimed, and the lane's
// read of who holds a fixing row across roles. Read-only: it re-reads the
// ledger only when another process changed it, and drops expired claims the
// way liveClaim does.
//
// A review-lane claim never answers here: the reviewer is reading the head,
// not fixing it, so it must not draw a PR as Remediating (the adjudicator's
// finding on #25807).
func (st *clankerLaneClaimStore) LiveFixClaim(repo string, number int) (clankerLaneClaim, bool) {
	if st == nil || number <= 0 {
		return clankerLaneClaim{}, false
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.refreshIfChangedLocked()
	st.pruneLocked(st.now())
	return st.fixClaimLocked(repo, number, "")
}

// ClaimFixingExclusive is ClaimFleetCapped for a stage-070 fixing row: it
// refuses with "held", naming the holder, when a live fix claim on the same
// repo#number exists in ANY other role, and otherwise takes or renews the
// claim exactly as ClaimFleetCapped does (same key, TTL, instance and fleet
// caps). The cross-role check and the take run under st.mu and the ledger's
// file lock, after the ledger was re-read under that lock, so the refusal
// holds across the roles of one process and across processes sharing the
// ledger. Results are ClaimFleetCapped's.
func (st *clankerLaneClaimStore) ClaimFixingExclusive(role, repo string, number int, source, holder string, instanceLimit int, login string, loginLimit int) (clankerLaneClaim, string, *clankerLaneClaim, int, bool) {
	st.mu.Lock()
	defer st.mu.Unlock()
	unlockLedger := st.lockLedgerLocked()
	if unlockLedger != nil {
		defer unlockLedger()
	}
	st.pruneLocked(st.now())
	normRole := normalizeAgentRole(role)
	if other, held := st.fixClaimLocked(repo, number, normRole); held {
		blocked := other
		return clankerLaneClaim{}, "held", &blocked, st.countByHolderLocked(normRole, holder), false
	}
	return st.claimFleetCappedLocked(role, repo, number, source, holder, instanceLimit, login, loginLimit)
}

// takeLaneClaim is the claim endpoint's one take, after claimInLane admitted
// the item. A row the role's lane offers from the board's stage-070 fixing
// set is taken exclusively per PR (ClaimFixingExclusive); every other item
// keeps the role-keyed take. The fixing test is the claim-time re-read
// claimInFixingLane, the same one that admitted the row, so "is this a fixing
// row" cannot be answered two ways in one request.
//
// The exclusive take covers BOTH lanes that can hand out a 070 PR. The issue
// lane offers the fixing rows directly, and the CI queue selects the same PRs
// by their red state (clankerCIQueueCandidates reads the red, not the stage),
// so a claim arriving on the CI lane for a PR that is also a fixing row must
// take the same exclusive claim: without this, a ci-maintainer's role-keyed
// take would coexist with a scanner's live fix claim and both would push to
// one branch. The claim a CI worker takes on a fixing row is itself a fix
// claim (its source is ci_queue, which fixClaimLocked counts), so the
// exclusion is symmetric in both directions.
func (s *Server) takeLaneClaim(ctx context.Context, claims *clankerLaneClaimStore, lane clankerLane, role, repo string, number int, holder string, instanceLimit int, login string, loginLimit int) (clankerLaneClaim, string, *clankerLaneClaim, int, bool) {
	switch lane.Kind {
	case clankerLaneIssues, clankerLaneCIQueue:
		if _, fixing := s.claimInFixingLane(ctx, role, repo, number); fixing {
			return claims.ClaimFixingExclusive(role, repo, number, string(lane.Kind), holder, instanceLimit, login, loginLimit)
		}
	}
	return claims.ClaimFleetCapped(role, repo, number, string(lane.Kind), holder, instanceLimit, login, loginLimit)
}
