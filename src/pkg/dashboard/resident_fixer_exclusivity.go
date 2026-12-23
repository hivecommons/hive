package dashboard

import (
	"os"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/fixqueue"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stagelabels"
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
// Atomicity: both of those are reads of stored state, and the plan is made
// long before its kick goes out. What decides is the hold the kick itself
// takes under fixerExclusionMu right before it is sent (ReserveResidentFix,
// resident_fix_hold.go): a claim or booking made since the plan refuses the
// kick, and a kick being sent or running refuses a claim and a booking.
//
// Restart. Every side of the rule is read from a store that outlives the
// process: the lane's claims (the claim ledger), the fixer's pending fixes
// (the dispatch state file) and the hand-out a relay was given (the stage
// record's ReworkRequeue). Only a relay's dispatch is in memory, and the
// booked hand-out stands in for it until the relay reconnects.
//
// contribute.hive_authored_rework (default on) switches the resident fixer's
// half off with the rest of the feature: the planner is told nothing is held
// and no pending fix withholds a PR.

// fixerHolderSourceResidentFixer marks a holder record synthesized from the
// resident fixer's pending fix row (residentFixHolderClaim). Like
// fixerHolderSourceFixQueue it is never stored in the lane ledger.
const fixerHolderSourceResidentFixer = "resident_fixer"

// residentFixOn returns the pending fix row that says the resident fixer is
// working repo#number now, the newest one first. It reads the same dispatch
// state the stage engine and the CI lane do (review.FixDispatchStatusFor's
// own books), with the same latitude on the repository spelling; a missing or
// unreadable file reads as "no fix pending", which only means the lane cannot
// see the resident fixer and the claim store alone keeps workers apart.
//
// A row holds the PR only while the fixer can still be on it, the same test
// the tracker's own evidence applies (remediationFromFixDispatch):
//
//   - it is for the PR's current head. The dispatch state keeps a PR's rows
//     for as long as the PR is open (the attempt count is read from them), so
//     a row for an older head is history, not work in progress. head is the
//     head the caller holds; "" (unknown) matches any head, the conservative
//     reading;
//   - it is inside the pending-fix TTL (ttl; negative disables expiry). A
//     fix that outlived its window with the head unchanged has lapsed, and
//     the PR goes back to the workers and to the next kick alike.
//
// Without these two tests every PR the fixer was ever kicked for would stay
// withheld from workers until it closed, which is most of the hive-authored
// rework this rule exists to share out (hivecommons/hive#26253).
func residentFixOn(state review.DispatchState, repo string, number int, head string, ttl time.Duration, now time.Time) (review.PendingFix, bool) {
	if number <= 0 || strings.TrimSpace(repo) == "" {
		return review.PendingFix{}, false
	}
	head = strings.TrimSpace(head)
	var best review.PendingFix
	found := false
	for _, f := range state.Fixes {
		if f.Number != number || !sameLaneRepo(f.Repo, repo) {
			continue
		}
		if head != "" && strings.TrimSpace(f.HeadSHA) != "" && !review.SameHeadSHA(f.HeadSHA, head) {
			continue
		}
		if ttl >= 0 && !f.Dispatched.IsZero() && now.Sub(f.Dispatched) >= ttl {
			continue
		}
		if !found || f.Dispatched.After(best.Dispatched) {
			best, found = f, true
		}
	}
	return best, found
}

// residentFixTTL is the review settings' pending_fix_ttl: how long a delivered
// fix kick holds its PR with no new head.
func (s *Server) residentFixTTL() time.Duration {
	if s != nil && s.deps != nil && s.deps.Config != nil {
		return s.deps.Config.Review.PendingReviewFixTTL()
	}
	return review.DefaultPendingFixTTL
}

// residentFixerExclusive reports whether the resident fixer takes part in the
// one-fixer rule: contribute.hive_authored_rework. Off, the fixer and the
// workers read nothing of each other, as before the rule.
func (s *Server) residentFixerExclusive() bool {
	return s != nil && s.hiveAuthoredReworkEnabled()
}

// residentFixState reads the dispatch state for the resident-fixer half of
// the rule, or an empty state when the rule is off.
func (s *Server) residentFixState() review.DispatchState {
	if !s.residentFixerExclusive() {
		return review.DispatchState{}
	}
	s.settleResidentHolds()
	return residentFixStateRead()
}

// residentFixStateMemo keeps the last parse of the dispatch state file for as
// long as the file is unchanged (same path, size and modification time). The
// rule reads the file on every lane page, claim and dispatch pass, a fleet of
// workers asks several times a second, and the eval cycle rewrites the file
// once a cycle: parsing it once per change is enough.
var residentFixStateMemo struct {
	sync.Mutex
	path    string
	size    int64
	modTime time.Time
	state   review.DispatchState
	ok      bool
}

// residentFixStateRead is clankerCIDispatchState through residentFixStateMemo.
// A file that cannot be stat'ed (missing, or only the legacy location exists)
// is read the plain way and never memoised.
func residentFixStateRead() review.DispatchState {
	path := review.ReviewDispatchStatePath
	info, err := os.Stat(path)
	if err != nil {
		return clankerCIDispatchState()
	}
	m := &residentFixStateMemo
	m.Lock()
	defer m.Unlock()
	if m.ok && m.path == path && m.size == info.Size() && m.modTime.Equal(info.ModTime()) {
		return m.state
	}
	m.state = clankerCIDispatchState()
	m.path, m.size, m.modTime, m.ok = path, info.Size(), info.ModTime(), true
	return m.state
}

// residentFixHolderClaim renders the resident fixer's pending fix in the
// lane's claim record shape, so a refused lane claim answers with the
// existing `held` fields (held_by, expires_at). The holder is the fix kick's
// agent lane; the expiry is the pending fix's own window (Dispatched plus
// the pending-fix TTL), after which residentFixOn stops reporting it.
func (s *Server) residentFixHolderClaim(f review.PendingFix, repo string, number int) clankerLaneClaim {
	ttl := s.residentFixTTL()
	if ttl <= 0 {
		ttl = review.DefaultPendingFixTTL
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

// reviewFixerHeldHandout is the holder ReviewFixerHeld names when the only
// evidence is the stage record's booked hand-out.
const reviewFixerHeldHandout = "a scanner worker (rework handed out moments ago)"

// ReviewFixerHeld reports whether a lane worker or a relay is fixing
// repo#number right now, and who holds it: the one-fixer rule's own live
// reads, taken together under the rule's exclusion mutex so the answer cannot
// interleave a claim write with a dispatch booking. It is what the review
// dispatcher is handed as DispatchOptions.FixerHeld; the resident fixer
// yields to whoever it names. Empty holder with held false when nothing
// holds the PR or the server has no lane (a bare hub).
func (s *Server) ReviewFixerHeld(repo string, number int) (string, bool) {
	if s == nil || number <= 0 || strings.TrimSpace(repo) == "" || !s.residentFixerExclusive() {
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
	now := time.Now()
	if holder, held := func() (string, bool) {
		claims.fixerExclusionMu.Lock()
		defer claims.fixerExclusionMu.Unlock()
		return s.workerHoldLocked(claims, repo, number, now)
	}(); held {
		return holder, true
	}
	return s.bookedHandoutHolder(repo, number, now)
}

// workerHoldLocked names the lane worker or relay fixing repo#number now.
// Callers hold fixerExclusionMu.
func (s *Server) workerHoldLocked(claims *clankerLaneClaimStore, repo string, number int, now time.Time) (string, bool) {
	if claim, held := laneFixClaimOn(claims.liveFixClaims(), repo, number); held {
		return claim.Holder, true
	}
	if hub := s.contributeHub; hub != nil {
		if d, ok := hub.liveFixDispatchFor(repo, number, now); ok {
			return hub.fixDispatchHolderClaim(d, repo, number).Holder, true
		}
	}
	return "", false
}

// bookedHandoutHolder reports a relay hand-out the stage record booked
// moments ago. Callers do not hold fixerExclusionMu.
func (s *Server) bookedHandoutHolder(repo string, number int, now time.Time) (string, bool) {
	hub := s.contributeHub
	if hub == nil {
		return "", false
	}
	// A hand-out the stage record booked less than
	// contribute.rework_requeue_interval ago. The lane's claims are durable
	// (the claim ledger), but a relay's dispatch lives in memory: after a
	// hive restart the relay still works its task and the fix queue has
	// forgotten it until the relay reconnects and re-adopts. The booked
	// hand-out is on the stage record, which survives the restart, so the
	// fixer does not kick a PR a relay was handed moments ago. It is the same
	// interval that keeps the head from being handed to a second relay. Read
	// after the exclusion mutex is released: the record is not part of what
	// that mutex makes atomic, and no store lock is taken under it here.
	if store := hub.stageStoreOrShared(); store != nil {
		if rec, ok := store.Get(stagelabels.Key(hub.canonicalRepoKey(repo), number)); ok {
			if age, booked := reworkHandoutAge(rec, now); booked && age < hub.reworkRequeueInterval() {
				return reviewFixerHeldHandout, true
			}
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
	state := s.residentFixState()
	now := time.Now()
	ttl := s.residentFixTTL()
	for i := range items {
		if items[i].ClaimedBy != "" && items[i].ClaimExpiresAt.After(now) {
			continue
		}
		f, ok := s.residentFixerOn(state, items[i].Repo, items[i].Number, items[i].HeadSHA, ttl, now)
		if !ok {
			continue
		}
		rec := s.residentFixHolderClaim(f, items[i].Repo, items[i].Number)
		items[i].ClaimedBy = rec.Holder
		items[i].ClaimExpiresAt = laneClaimWireTime(rec.ExpiresAt)
		items[i].residentFixer = true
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
	state := h.server.residentFixState()
	now := time.Now()
	ttl := h.server.residentFixTTL()
	held := 0
	for _, it := range queued {
		if _, ok := takeable[it.Key()]; !ok {
			continue
		}
		if _, pending := h.server.residentFixerOn(state, it.Repo, it.Number, it.HeadSHA, ttl, now); pending {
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
