package dashboard

import (
	"context"
	"maps"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/fixqueue"
	"github.com/hivecommons/hive/pkg/worksource"
)

// One PR, one fixer, whichever channel it came through
// (hivecommons/hive#25978).
//
// Scanners fix pull requests through two channels that kept separate books:
// the REST role-work lane (clankerLaneClaimStore, the durable claim ledger)
// and the websocket fix queue (pkg/fixqueue, in memory). Neither read the
// other. Measured live (2026-12-22 05:22Z): two PRs were each held by a farm
// worker through the lane AND by a relay from the fix queue, while 17 of 20
// relay instances sat idle - the same PR handed out twice with capacity to
// spare.
//
// This file is the whole cross-check. Each side asks the other store's OWN
// definition of live, at decision time, never the memoised stage-tracker
// payload:
//
//   - a lane claim is live while it is unexpired (the store prunes a lapsed
//     record before it answers), and it is FIX work unless it was taken from
//     the review lane (clankerLaneClaimIsFix);
//   - a fix dispatch is live by the scheduler's reading (LiveInFlight: a live
//     lease, or inside the acceptance window) while its holder still has a
//     relay heartbeat inside the presence window - the same pair
//     connectionFixClaims reads.
//
// A dead holder on either side therefore blocks nothing: a lapsed claim is not
// a claim, and a dispatch nobody is working is not a dispatch.
//
// Lock order. clankerLaneClaimStore.fixerExclusionMu makes the two decisions
// atomic against each other. It lives on the claim store because both sides
// already reach that store, and it sits BETWEEN the hub's dispatch-pass lock
// and every store lock (the claim store's own mu included):
//
//	fixDispatchMu -> fixerExclusionMu -> { fixSendMu -> scheduler lock }
//	                 fixerExclusionMu -> { lane store mu -> ledger file lock }
//	                 fixerExclusionMu -> { hub.mu.RLock -> connection mu }
//
// Neither store ever calls into the other: the scheduler's Accept filter
// (which runs under the scheduler lock) is handed a map built beforehand, and
// the lane store's methods take no hub lock. Nothing is taken in the reverse
// direction, so the order cannot cycle. The mutex is held across in-memory
// reads plus the lane ledger's own lock/refresh/persist step (which the lane
// store's mutex already spans) and the handler's small buffered JSON answer;
// it is never held across a GitHub read. The
// dispatch pass does its GitHub work (takeableFixes, dropClosedFixes) BEFORE
// bookFixDispatch takes it.
//
// What that closes: a lane claim and a dispatch of the same PR at the same
// instant. The lane handler checks the queue and writes its claim under the
// mutex; the dispatch pass re-reads the lane and books under the same mutex.
// Whichever goes second sees the first. The dispatch pass also filters
// lane-held PRs out before it previews, so it skips to the next candidate
// instead of previewing the same refused PR again.

// clankerLaneClaimIsFix reports whether a lane claim is PR FIX work for the
// one-fixer rule. A claim's Source is the lane kind it was taken from
// (handleClankerRoleWorkClaim records string(lane.Kind)), so a review-lane
// claim - a reviewer reading the head, not writing to it - is the one kind
// that is not a fixer and may sit beside a fix. Every other kind (the issue
// lane, which carries the fix_ci / fix_review / rework_author_owned rows, and
// the CI queue) pushes to the head. An issue-lane claim on an ISSUE can never
// collide with a fix: the fix queue carries pull request numbers only, and an
// issue and a pull request never share a number in one repository.
func clankerLaneClaimIsFix(claim clankerLaneClaim) bool {
	// A cadence-lane claim is a turn lease on the role's reserved item
	// (clanker_cadence_lane.go), not a fix on any pull request: it neither
	// blocks a fixer nor is blocked by one.
	// Neither is an adjudicator's turn on an item that asks a person: it
	// writes nothing to the item (your_turn_lane.go).
	return claim.Source != string(clankerLaneReviewQueue) && claim.Source != string(clankerLaneCadence) && claim.Source != string(clankerLaneYourTurn)
}

// sameLaneRepo reports whether two repository spellings name one repository,
// with the latitude laneRepoMatches gives the claim endpoint, in both
// directions: a short name on either side matches the qualified one.
func sameLaneRepo(a, b string) bool {
	a, b = normalizeClankerLaneRepo(a), normalizeClankerLaneRepo(b)
	if a == "" || b == "" {
		return false
	}
	return laneRepoMatches(a, b) || laneRepoMatches(b, a)
}

// liveFixClaims returns every live FIX claim in the ledger, across roles and
// instances, as a snapshot: one lock and one ledger refresh for a whole
// dispatch pass instead of one per queued item. Like its neighbours it
// refreshes from the ledger and prunes lapsed records first, so an expired
// claim is never returned.
func (st *clankerLaneClaimStore) liveFixClaims() []clankerLaneClaim {
	if st == nil {
		return nil
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	st.refreshIfChangedLocked()
	st.pruneLocked(st.now())
	var out []clankerLaneClaim
	for _, claim := range st.claims {
		if clankerLaneClaimIsFix(claim) {
			out = append(out, claim)
		}
	}
	return out
}

// laneFixClaimOn finds the claim on repo#number in a liveFixClaims snapshot.
// When several roles hold it (possible only for claims taken before this
// rule), the most recently active one is named, so the holder reported is the
// one still working.
func laneFixClaimOn(claims []clankerLaneClaim, repo string, number int) (clankerLaneClaim, bool) {
	var best clankerLaneClaim
	found := false
	for _, claim := range claims {
		if claim.Number != number || !sameLaneRepo(claim.Repo, repo) {
			continue
		}
		if !found || lastActivity(claim).After(lastActivity(best)) {
			best, found = claim, true
		}
	}
	return best, found
}

// liveLaneFixClaims is the fix queue's read of the lane: the live fix claims
// of the server's claim store, or nil when the hub has no server (a bare hub
// has no lane to collide with).
func (h *ContributeWSHub) liveLaneFixClaims() []clankerLaneClaim {
	if h == nil || h.server == nil {
		return nil
	}
	return h.server.clankerLaneClaims().liveFixClaims()
}

// withoutLaneHeldFixes drops from takeable every queued PR a lane worker is
// fixing right now, so the dispatch pass previews the next candidate instead
// of the held one. The item stays queued: when the lane claim is released or
// lapses, the next pass offers it again. It is the pass's early read;
// bookFixDispatch repeats it under fixerExclusionMu, which is what decides.
func (h *ContributeWSHub) withoutLaneHeldFixes(takeable map[string]fixTake, queued []fixqueue.Item) map[string]fixTake {
	if len(takeable) == 0 {
		return takeable
	}
	claims := h.liveLaneFixClaims()
	for _, it := range queued {
		if _, ok := takeable[it.Key()]; !ok {
			continue
		}
		// Its issue may be a relay's task already: one draft, one worker,
		// whoever's draft it is and whatever it was queued for
		// (draft_worker_exclusivity.go).
		if _, worked := h.draftIssueWorker(it.Repo, it.Number); worked {
			delete(takeable, it.Key())
			continue
		}
		if claim, held := laneFixClaimOn(claims, it.Repo, it.Number); held {
			delete(takeable, it.Key())
			// Debug, not Info: every dispatch pass of every relay repeats the
			// read for as long as the claim lives.
			if h.logger != nil {
				h.logger.Debug("[contribute-ws] fix queue: skipped a PR a lane worker is fixing",
					"pr", it.Key(), "holder", claim.Holder, "role", claim.Role, "until", claim.ExpiresAt.UTC().Format(time.RFC3339))
			}
		}
	}
	return takeable
}

// lockFixersForDispatch takes fixerExclusionMu for one booking and reports
// whether every previewed item is still free of a live lane fix claim or a
// pending resident fix. The caller books only when free is true and always
// calls unlock. A hub with no server has no lane and no mutex: unlock is a
// no-op and free is true. The resident fixer's pending fixes are read from
// the dispatch state file BEFORE the lock, so no file read runs under it
// (hivecommons/hive#26253); a fix kicked since that read is seen all the
// same, through the hold its kick took under this lock (ReserveResidentFix).
func (h *ContributeWSHub) lockFixersForDispatch(next []fixqueue.Item, asker fixerAsker) (unlock func(), free bool) {
	if h == nil || h.server == nil {
		return func() {}, true
	}
	e := h.fixerStores(asker, time.Now())
	h.server.clankerLaneClaims().fixerExclusionMu.Lock()
	unlock = h.server.clankerLaneClaims().fixerExclusionMu.Unlock
	claims := h.liveLaneFixClaims()
	e.readLive()
	for _, it := range next {
		_, own := laneFixClaimOn(claims, it.Repo, it.Number)
		if !own {
			_, own = h.draftIssueWorker(it.Repo, it.Number)
		}
		if !own {
			_, own = h.server.residentFixerOn(e.resident, it.Repo, it.Number, it.HeadSHA, e.residentTTL, e.now)
		}
		hold, held := e.whoIsFixing(it.Repo, it.Number, it.HeadSHA)
		if h.server.takesFixerHold(fixerCallerBooking, it.Repo, it.Number, own, hold, held) {
			own = held
		}
		if own {
			return unlock, false
		}
	}
	return unlock, true
}

// withoutHeldFixes drops from takeable every queued PR somebody is fixing
// already, so the dispatch pass previews the next candidate instead. The item
// stays queued and goes out once its holder is done. ready says target asked
// for work itself, so it runs nothing.
func (h *ContributeWSHub) withoutHeldFixes(target *ContributorConnection, ready bool, takeable map[string]fixTake, queued []fixqueue.Item) map[string]fixTake {
	offered := maps.Clone(takeable)
	takeable = h.withoutLaneHeldFixes(takeable, queued)
	var idle *ContributorConnection
	if ready {
		idle = target
	}
	takeable = h.withoutRecordedFixes(idle, takeable)
	takeable = h.withoutResidentHeldFixes(takeable, queued)
	takeable = h.withoutFixesHeldElsewhere(target, takeable, queued, time.Now())
	if h.server == nil || len(offered) == 0 {
		return takeable
	}
	e := h.fixerStores(fixerAsker{relay: target, idle: ready}, time.Now())
	e.readLive()
	for _, it := range queued {
		take, ok := offered[it.Key()]
		if !ok {
			continue
		}
		_, free := takeable[it.Key()]
		hold, held := e.whoIsFixing(it.Repo, it.Number, it.HeadSHA)
		if !h.server.takesFixerHold(fixerCallerHandOut, it.Repo, it.Number, !free, hold, held) {
			continue
		}
		if held {
			delete(takeable, it.Key())
		} else {
			takeable[it.Key()] = take
		}
	}
	return takeable
}

// liveFixDispatchFor returns the fix dispatch that is working repo#number
// now, or ok=false. Live is the fix queue's own reading: the scheduler's
// LiveInFlight (a live lease, or inside the acceptance window after the
// handout) AND a holder with a relay heartbeat inside the presence window.
// A dispatch whose lease expired or was released, one nobody leased in time,
// one booked for nobody, or one whose holder's relays have all gone quiet is
// not somebody fixing the PR and must not refuse a lane worker.
func (h *ContributeWSHub) liveFixDispatchFor(repo string, number int, now time.Time) (fixqueue.Dispatch, bool) {
	if h == nil || number <= 0 || strings.TrimSpace(repo) == "" {
		return fixqueue.Dispatch{}, false
	}
	for _, d := range h.fixQueue().LiveInFlight(now, h.reworkAcceptWindow()) {
		carries := false
		for _, it := range d.Items {
			if it.Number == number && sameLaneRepo(it.Repo, repo) {
				carries = true
				break
			}
		}
		if !carries {
			continue
		}
		holder := strings.TrimSpace(d.Holder)
		if holder == "" {
			continue
		}
		if _, online := h.liveConnectionsFor(holder, now); !online {
			continue
		}
		return d, true
	}
	return fixqueue.Dispatch{}, false
}

// fixDispatchHolderClaim renders a live fix dispatch in the lane's claim
// record shape, so a refused lane claim answers with the existing `held`
// fields (held_by, expires_at) and a lane row can name the holder through
// claimed_by / claim_expires_at. The holder is the relay's login plus the
// connection working the task when one records it ("alice#conn-7"), the same
// login#instance form a lane holder uses. The expiry is the dispatch's lease
// expiry, or the end of the acceptance window for a dispatch not leased yet.
func (h *ContributeWSHub) fixDispatchHolderClaim(d fixqueue.Dispatch, repo string, number int) clankerLaneClaim {
	instance := ""
	if d.Lease != nil {
		instance = strings.TrimSpace(d.Lease.RelayID)
	}
	if instance == "" {
		if c := h.fixTaskHolder(d.ID); c != nil {
			instance = strings.TrimSpace(c.connID)
		}
	}
	expires := d.At.Add(h.reworkAcceptWindow())
	if d.Lease != nil && !d.Lease.ExpiresAt.IsZero() {
		expires = d.Lease.ExpiresAt
	}
	return clankerLaneClaim{
		Repo:      normalizeClankerLaneRepo(repo),
		Number:    number,
		Source:    fixerHolderSourceFixQueue,
		Holder:    laneClaimHolder(strings.TrimSpace(d.Holder), instance),
		ClaimedAt: d.At,
		ExpiresAt: expires,
	}
}

// fixerHolderSourceFixQueue marks a holder record synthesized from a fix
// dispatch (fixDispatchHolderClaim). It is never stored in the ledger.
const fixerHolderSourceFixQueue = "fix_queue"

// laneItemIsActionableIssue reports whether repo#number is an actionable
// ISSUE in the status snapshot. The issue lane's claims all record the same
// lane kind, so this is how the one-fixer rule tells a pull request (which
// two roles must not fix at once) from an issue (whose cross-role behaviour
// this rule leaves exactly as it was; a relay working the issue is the
// one-issue-one-worker rule's business, issue_worker_exclusivity.go).
func (s *Server) laneItemIsActionableIssue(repo string, number int) bool {
	if s == nil {
		return false
	}
	s.statusMu.RLock()
	status := s.status
	s.statusMu.RUnlock()
	if status == nil {
		return false
	}
	found := false
	for _, r := range status.Repos {
		if !sameLaneRepo(r.Full, repo) && !sameLaneRepo(r.Name, repo) {
			continue
		}
		forEachActionableIssue(nil, "", r.Full, r.ActionableIssues, func(_ map[string]any, ref worksource.Ref) {
			if ref.Number == number {
				found = true
			}
		})
	}
	return found
}

// lockLaneFixClaim is the lane's half of the one-fixer rule, and the ONE place
// the lane decides it: every lane claim (handleClankerRoleWorkClaim) passes
// through here before it reaches the claim store, whatever lane listed the
// item, so a new fixing lane inherits the rule by claiming through the same
// handler.
//
// It takes fixerExclusionMu and reports who already fixes repo#number: a relay
// working it from the fix queue (viaQueue true), the hive's resident fixer
// holding a pending fix kick on it (hivecommons/hive#26253), a fixing claim
// another ROLE's lane holds on the same pull request, or, for an ISSUE, the
// relay working it from task selection (issue_worker_exclusivity.go,
// hivecommons/hive#26157). blocked is nil when the caller
// may go on to claim; the caller MUST keep the mutex until its own claim is
// written and then call unlock (safe to call more than once), so no dispatch
// can be booked in between. One caller only reads: adjudicationHeldElsewhere
// (clanker_adjudication_held.go) probes with an empty role and holder, never
// writes a claim, and unlocks at once.
//
// What it leaves alone:
//   - a review-lane claim: a different kind of work, neither blocked by a fix
//     nor blocking one, so it does not even take the mutex;
//   - the caller's own live claim: re-claiming is the holder's renewal and is
//     never refused;
//   - a same-role holder: the claim store answers that one itself, by name;
//   - two roles' lanes claiming one ISSUE: unchanged. A relay on the issue
//     does refuse the claim.
func (s *Server) lockLaneFixClaim(kind clankerLaneKind, role, repo string, number int, holder string) (blocked *clankerLaneClaim, viaQueue bool, unlock func()) {
	unlock = func() {}
	if s == nil || kind == clankerLaneReviewQueue || kind == clankerLaneCadence || kind == clankerLaneYourTurn {
		return nil, false, unlock
	}
	// The resident fixer's pending fix on this PR, read from the dispatch
	// state file BEFORE the exclusion lock so no file read runs under it
	// (hivecommons/hive#26253).
	// The head is the one the lanes list for the PR: a pending fix for an
	// older head is history, not the fixer working it.
	normRole := normalizeAgentRole(role)
	e := s.fixerStores(repo, number, fixerAsker{role: normRole, laneHolder: holder}, time.Now())
	head := ""
	// Any head first: only a PR that has a live row at all pays the tracker
	// read for its current head.
	if _, any := s.residentFixerOn(e.resident, repo, number, "", e.residentTTL, e.now); any {
		head = s.lanePRHead(context.Background(), repo, number)
	}
	// Never nil for a non-nil server: clankerLaneClaims builds it on first use.
	claims := s.clankerLaneClaims()
	claims.fixerExclusionMu.Lock()
	// Once-guarded: the handler defers the call and also makes it early on
	// a refusal, before it writes the answer.
	var once sync.Once
	unlock = func() { once.Do(claims.fixerExclusionMu.Unlock) }
	if own, ok := claims.liveClaim(role, repo, number); ok && strings.EqualFold(own.Holder, holder) {
		return nil, false, unlock
	}
	if kind == clankerLaneIssues && s.laneItemIsActionableIssue(repo, number) {
		// One issue, one worker (hivecommons/hive#26157): a relay working the
		// issue from task selection holds it. Selection commits its task under
		// this same mutex (lockIssueForRelay), so a claim and a selection of
		// one issue at the same instant cannot both be granted.
		if rec, held := s.contributeHub.relayIssueHolder(repo, number); held {
			return &rec, false, unlock
		}
		return nil, false, unlock
	}
	blocked, viaQueue = s.laneFixBlockerLocked(claims, e, normRole, repo, number, head)
	e.readLive()
	hold, held := e.whoIsFixing(repo, number, head)
	if s.takesFixerHold(fixerCallerLaneClaim, repo, number, blocked != nil, hold, held) {
		if !held {
			return nil, false, unlock
		}
		return &hold.claim, hold.throughRelay(), unlock
	}
	return blocked, viaQueue, unlock
}

// laneFixBlockerLocked is the lane claim's own reading of who fixes pull
// request repo#number, compared with whoIsFixing by lockLaneFixClaim, which
// holds fixerExclusionMu.
func (s *Server) laneFixBlockerLocked(claims *clankerLaneClaimStore, e *fixerEvidence, normRole, repo string, number int, head string) (blocked *clankerLaneClaim, viaQueue bool) {
	if hub := s.contributeHub; hub != nil {
		if d, ok := hub.liveFixDispatchFor(repo, number, time.Now()); ok {
			rec := hub.fixDispatchHolderClaim(d, repo, number)
			return &rec, true
		}
		if worker, ok := hub.draftIssueWorker(repo, number); ok {
			return &worker, false
		}
	}
	// Asked under the lock: a fix kick that took its hold since the reads
	// above is seen here, and one that comes after this claim sees the claim
	// (ReserveResidentFix).
	if resident, held := s.residentFixerOn(e.resident, repo, number, head, e.residentTTL, time.Now()); held {
		rec := s.residentFixHolderClaim(resident, repo, number)
		return &rec, false
	}
	var other []clankerLaneClaim
	for _, claim := range claims.liveFixClaims() {
		if claim.Role != normRole {
			other = append(other, claim)
		}
	}
	if rec, ok := laneFixClaimOn(other, repo, number); ok {
		return &rec, false
	}
	return nil, false
}

// markFixQueueHolders names the relay working a listed rework row from the fix
// queue, through the row's existing claimed_by / claim_expires_at fields. The
// row's own hold reads the memoised tracker payload, so a dispatch booked
// after that payload was built would otherwise list as free while its claim
// answers `held`: the listing and the claim must not disagree. A row the
// ledger already names a live holder for is left as it is; a lapsed record
// gives way to the relay that is actually on the PR.
func (s *Server) markFixQueueHolders(items []clankerRoleWorkItem) {
	if s == nil || s.contributeHub == nil || len(items) == 0 {
		return
	}
	hub := s.contributeHub
	now := time.Now()
	for i := range items {
		if items[i].ClaimedBy != "" && items[i].ClaimExpiresAt.After(now) {
			continue
		}
		if d, ok := hub.liveFixDispatchFor(items[i].Repo, items[i].Number, now); ok {
			rec := hub.fixDispatchHolderClaim(d, items[i].Repo, items[i].Number)
			items[i].ClaimedBy = rec.Holder
			items[i].ClaimExpiresAt = rec.ExpiresAt
		}
	}
}

// markFixers names, on every listed pull request row, whoever is fixing it, so
// the listing never offers what the claim refuses. A row that already names a
// live holder is left as it is. It decides nothing and takes no lock.
func (s *Server) markFixers(items []clankerRoleWorkItem) {
	if s == nil {
		return
	}
	var e *fixerEvidence
	now := time.Now()
	for i := range items {
		it := &items[i]
		if it.Source == clankerLaneSourceIssue {
			continue
		}
		if e == nil {
			e = s.fixerStores("", 0, fixerAsker{display: true}, now)
			e.readLive()
		}
		own := it.ClaimedBy != "" && it.ClaimExpiresAt.After(now)
		hold, held := e.whoIsFixing(it.Repo, it.Number, it.HeadSHA)
		if s.takesFixerHold(fixerCallerListing, it.Repo, it.Number, own, hold, held) && held && !own {
			it.ClaimedBy, it.ClaimExpiresAt = hold.claim.Holder, laneClaimWireTime(hold.claim.ExpiresAt)
			it.residentFixer = hold.source == fixerSourceResident
		}
	}
}
