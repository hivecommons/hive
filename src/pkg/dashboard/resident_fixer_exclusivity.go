package dashboard

import (
	"strings"
	"time"

	"github.com/hivecommons/hive/pkg/fixqueue"
	"github.com/hivecommons/hive/pkg/review"
)

// The resident fixer joins the one-fixer rule
// (hivecommons/hive#26253, extending hivecommons/hive#25978).
//
// The rule already kept the role-work lane and the websocket fix queue apart
// (fixer_exclusivity.go), but the third channel that pushes to PR branches —
// the hive's own resident fixer, the fix kick review.PlanDispatch plans for
// review.fixer_agent — kept separate books nobody else read. One agent
// session works one PR at a time (the kick is deferred while that session is
// busy), so a hive with a board full of rework can leave most of it waiting
// while lane workers and relays that could take those PRs are never offered
// them, and a PR both channels picked up got two fixers on one branch.
//
// This file is the resident fixer's half of the rule, in both directions:
//
//   - ReviewFixerHeld is what the planner reads before it kicks a fix
//     (DispatchOptions.FixerHeld): the same live reads the rule already uses,
//     a live lane fix claim or a live fix dispatch. The resident fixer
//     yields to whoever holds the PR.
//   - residentFixOn reads the dispatcher's own persisted pending fixes
//     (review-dispatch-state.json, the file the stage engine and the CI lane
//     already consult) the other way, so a PR with a pending resident fix is
//     withheld from the fix queue's dispatch pass and a lane claim on it is
//     refused as held.
//
// Granularity: the pending fixes are the eval cycle's persisted record, not a
// lock the dispatch pass can join, so a fix planned and a dispatch booked in
// the same instant can still both go out once. The next pass re-reads the
// file (the CI lane accepts the same bound), and the planner's own exclusion
// keeps the resident fixer from re-kicking while the other channel holds the
// PR.

// fixerHolderSourceResidentFixer marks a holder record synthesized from the
// resident fixer's pending fix row (residentFixHolderClaim). Like
// fixerHolderSourceFixQueue it is never stored in the lane ledger.
const fixerHolderSourceResidentFixer = "resident_fixer"

// residentFixOn returns the resident fixer's pending fix row on repo#number,
// any head, the newest one first. It reads the same dispatch state the stage
// engine and the CI lane do (review.FixDispatchStatusFor's own books), with
// the same latitude on the repository spelling; a missing or unreadable file
// reads as "no fix pending", which only means the lane cannot see the
// resident fixer and the claim store alone keeps workers apart. The row's TTL
// is not applied here: a pending row past review.pending_fix_ttl is replaced
// or re-kicked by the next eval cycle, and until then the conservative
// reading (the fixer may still be on it) withholds the PR.
func residentFixOn(state review.DispatchState, repo string, number int) (review.PendingFix, bool) {
	if number <= 0 || strings.TrimSpace(repo) == "" {
		return review.PendingFix{}, false
	}
	var best review.PendingFix
	found := false
	for _, f := range state.Fixes {
		if f.Number != number || !sameLaneRepo(f.Repo, repo) {
			continue
		}
		if !found || f.Dispatched.After(best.Dispatched) {
			best, found = f, true
		}
	}
	return best, found
}

// residentFixHolderClaim renders the resident fixer's pending fix in the
// lane's claim record shape, so a refused lane claim answers with the
// existing `held` fields (held_by, expires_at). The holder is the fix kick's
// agent lane; the expiry is the pending fix's own window (Dispatched plus
// review.pending_fix_ttl), which bounds how long the row can hold a PR
// before the eval cycle re-plans it.
func (s *Server) residentFixHolderClaim(f review.PendingFix, repo string, number int) clankerLaneClaim {
	ttl := review.DefaultPendingFixTTL
	if s != nil && s.deps != nil && s.deps.Config != nil {
		if configured := s.deps.Config.Review.PendingReviewFixTTL(); configured > 0 {
			ttl = configured
		}
	}
	return clankerLaneClaim{
		Repo:      normalizeClankerLaneRepo(repo),
		Number:    number,
		Source:    fixerHolderSourceResidentFixer,
		Holder:    strings.TrimSpace(f.Agent),
		ClaimedAt: f.Dispatched,
		ExpiresAt: f.Dispatched.Add(ttl),
	}
}

// ReviewFixerHeld reports whether a lane worker or a relay is fixing
// repo#number right now, and who holds it: the one-fixer rule's own live
// reads, taken together under the rule's exclusion mutex so the answer cannot
// interleave a claim write with a dispatch booking. It is what the review
// dispatcher is handed as DispatchOptions.FixerHeld; the resident fixer
// yields to whoever it names. Empty holder with held false when nothing
// holds the PR or the server has no lane (a bare hub).
func (s *Server) ReviewFixerHeld(repo string, number int) (string, bool) {
	if s == nil || number <= 0 || strings.TrimSpace(repo) == "" {
		return "", false
	}
	claims := s.clankerLaneClaims()
	if claims == nil {
		return "", false
	}
	// The same lock order lockLaneFixClaim and bookFixDispatch keep: the
	// exclusion mutex above the lane store and the hub's dispatch reads, so
	// a claim being written or a dispatch being booked while this runs is
	// either seen whole or not yet visible.
	claims.fixerExclusionMu.Lock()
	defer claims.fixerExclusionMu.Unlock()
	if claim, held := laneFixClaimOn(claims.liveFixClaims(), repo, number); held {
		return claim.Holder, true
	}
	if hub := s.contributeHub; hub != nil {
		if d, ok := hub.liveFixDispatchFor(repo, number, time.Now()); ok {
			return hub.fixDispatchHolderClaim(d, repo, number).Holder, true
		}
	}
	return "", false
}

// markResidentFixerHolders names the hive's resident fixer on a listed lane
// row whose PR carries a pending fix kick, through the row's existing
// claimed_by / claim_expires_at fields — the same treatment a relay working
// the row from the fix queue gets (markFixQueueHolders) — so the listing
// names who owns the work while a claim on it is refused as held by the same
// reading (lockLaneFixClaim). A row the ledger already names a live holder
// for is left as it is; a lapsed record gives way to the fixer that is
// actually on the PR.
func (s *Server) markResidentFixerHolders(items []clankerRoleWorkItem) {
	if s == nil || len(items) == 0 {
		return
	}
	state := clankerCIDispatchState()
	if len(state.Fixes) == 0 {
		return
	}
	now := time.Now()
	for i := range items {
		if items[i].ClaimedBy != "" && items[i].ClaimExpiresAt.After(now) {
			continue
		}
		f, ok := residentFixOn(state, items[i].Repo, items[i].Number)
		if !ok {
			continue
		}
		rec := s.residentFixHolderClaim(f, items[i].Repo, items[i].Number)
		items[i].ClaimedBy = rec.Holder
		items[i].ClaimExpiresAt = laneClaimWireTime(rec.ExpiresAt)
	}
}

// withoutResidentHeldFixes drops from takeable every queued PR the resident
// fixer has a pending fix kick on, so the dispatch pass hands the relay the
// next candidate instead. The item stays queued: when the pending fix lands
// a head, expires or is re-planned elsewhere, the next pass offers it again.
// The lane's fix rows are the same queue, so the listing and the claim-time
// re-check (lockLaneFixClaim) read the same file and cannot disagree with
// this for long.
func (h *ContributeWSHub) withoutResidentHeldFixes(takeable map[string]fixTake, queued []fixqueue.Item) map[string]fixTake {
	if h == nil || h.server == nil || len(takeable) == 0 || len(queued) == 0 {
		return takeable
	}
	state, err := review.LoadDispatchState("")
	if err != nil {
		// No resident fixer on the books this pass: the claim store alone
		// keeps workers apart, exactly as before this rule existed.
		return takeable
	}
	held := 0
	for _, it := range queued {
		if _, ok := takeable[it.Key()]; !ok {
			continue
		}
		if _, pending := residentFixOn(state, it.Repo, it.Number); pending {
			delete(takeable, it.Key())
			held++
		}
	}
	if held > 0 && h.logger != nil {
		h.logger.Debug("[contribute-ws] fix queue: skipped a PR the hive's resident fixer holds a pending fix on",
			"prs", held)
	}
	return takeable
}
