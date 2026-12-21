package dashboard

import (
	"time"
)

// A claimed review must read as work in flight on the board
// (operator directive, 2026-12-21: 16 open PRs reported
// review_activity.state "unassigned" while a ClankeR reviewer held them).
//
// stageTrackerReviewActivity derives the review track from the verdict
// artifact, the hub's own dispatch state and the review waits — none of which
// knows about an EXTERNAL reviewer. A Clanker that claimed the PR from the
// role-work review lane (POST /api/contribute/role-work/claim), or a
// reviewer-farm worker whose presence heartbeat names the PR, holds it in
// memory on the hub; until the first perspective verdict lands, the track
// still said "unassigned" / "not started", so the board showed nothing being
// worked and an operator could not tell a claimed review from an idle one.
//
// This file adds those two claim surfaces as an input to the track: a live
// claim moves the state to "assigned" with the holder as the actor, before
// any perspective completes. The hive's own dispatch path ("assigned" /
// "reviewing" from dispatch.Pending) is unchanged and still wins where it
// applies, and every settled verdict state (approved, changes_requested,
// human_decision, …) is never overridden.

// reviewClaimSourceLaneClaim names the role-work review-lane claim as the
// review track's source; reviewClaimSourcePresence names a reviewer-farm
// presence heartbeat.
const (
	reviewClaimSourceLaneClaim  = "review-lane-claim"
	reviewClaimSourcePresence   = "reviewer-presence"
	reviewClaimedCaptionPrefix  = "Review claimed · "
	reviewClaimedStateAssigned  = "assigned"
	reviewClaimedDetailSentence = "An external reviewer holds a live claim on this PR (a role-work review-lane claim, or a reviewer-farm presence heartbeat); no perspective verdict has landed yet, so the count still reads zero."
)

// stageTrackerReviewClaim is one live external review claim on a PR: who
// holds it, which surface recorded it, and since when.
type stageTrackerReviewClaim struct {
	Holder string
	Source string
	Since  time.Time
}

// stageTrackerApplyReviewClaim moves a review track that says nobody is on
// the PR ("unassigned" — queued with no reviewer — "not_started", or
// "unknown" with no data fetched for the head) to "assigned" with the holder
// as the actor. Any other state is left exactly as derived: a dispatched
// hive reviewer, a working reviewer or a settled verdict already says more
// than the claim does.
func stageTrackerApplyReviewClaim(out *StageTrackerActivity, claim stageTrackerReviewClaim, now time.Time) {
	if out == nil || claim.Holder == "" {
		return
	}
	switch out.State {
	case "unassigned", "unknown", reviewStateNotStarted:
	default:
		return
	}
	out.State = reviewClaimedStateAssigned
	out.Caption = reviewClaimedCaptionPrefix + claim.Holder
	out.Actor, out.Source = claim.Holder, claim.Source
	if out.Since == nil && !claim.Since.IsZero() {
		since := claim.Since
		out.Since = &since
	}
	out.ObservedAt = timePtr(now)
	out.Detail = reviewClaimedDetailSentence
}

// reviewClaimOn reads the hub's two external claim surfaces for one PR and
// returns the claim the review track should show, if any. The role-work
// review-lane claim wins over a presence heartbeat: it is the stronger
// claim (the claim endpoint refused every other worker by name). repo may
// be short or qualified; both surfaces tolerate either spelling.
func (s *Server) reviewClaimOn(repo string, number int) (stageTrackerReviewClaim, bool) {
	if s == nil {
		return stageTrackerReviewClaim{}, false
	}
	if claims := s.clankerLaneClaims().liveReviewClaims(repo, number); len(claims) > 0 {
		// More than one live claim on one PR should not happen (Claim
		// refuses a second holder); if it ever does, the earliest claim is
		// the one the row narrates.
		claim := claims[0]
		for _, c := range claims[1:] {
			if c.ClaimedAt.Before(claim.ClaimedAt) {
				claim = c
			}
		}
		return stageTrackerReviewClaim{Holder: claim.Holder, Source: reviewClaimSourceLaneClaim, Since: claim.ClaimedAt}, true
	}
	// A presence record is a liveness lease, not a permission lease: the
	// row must not read "Review claimed" for a worker the live gate refuses
	// (a revoked grant, a downgraded trust tier) or whose item reports the
	// work finished. List is ordered (role, login, instance); the earliest
	// live record wins, as the lane branch above does.
	presence := s.workerPresence().reviewClaims(repo, number)
	var claim *externalWorkerPresence
	for i := range presence {
		if !s.presenceClaimAuthorized(presence[i]) {
			continue
		}
		if claim == nil || presence[i].Since.Before(claim.Since) {
			claim = &presence[i]
		}
	}
	if claim != nil {
		return stageTrackerReviewClaim{Holder: claim.Login, Source: reviewClaimSourcePresence, Since: claim.Since}, true
	}
	return stageTrackerReviewClaim{}, false
}

// presenceClaimAuthorized re-validates a presence record against the live
// role, grant and trust tier before its claim is shown, with the same gate
// the heartbeat passed and the roster re-runs on every render
// (externalWorkerAgents). A hub with no contributor configuration cannot have
// stored a record at all — the heartbeat endpoint refuses one — so there is
// no gate to apply and nothing to hide.
func (s *Server) presenceClaimAuthorized(rec externalWorkerPresence) bool {
	if s == nil || s.deps == nil || s.deps.Config == nil {
		return true
	}
	allowed, _, _ := s.localClankerGate(rec.Login, rec.Role)
	return allowed
}
