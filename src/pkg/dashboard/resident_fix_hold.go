package dashboard

import (
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/review"
)

// The resident fixer's own hold on a pull request (hivecommons/hive#26253).
//
// The planner asks who holds a PR when it plans a fix (ReviewFixerHeld), but
// the kick goes out later in the same eval cycle, after GitHub writes and
// other agents' deliveries, and the dispatch state file names the fix only
// after the kick was delivered. A worker's claim accepted in between would
// put two workers on one branch. So the kick itself is decided here:
// ReserveResidentFix runs immediately before the send, under the same
// fixerExclusionMu a lane claim (lockLaneFixClaim) and a relay booking
// (lockFixersForDispatch) decide under, and records the hold in that one
// step. Whichever of the kick and the worker comes second is refused.
//
// A hold lasts while the kick is being sent and then while the kicked turn
// runs, whether or not the fixer has pushed a head meanwhile. It ends when
// the send fails, when the runtime reports that turn over, or at
// review's pending-fix TTL. When the runtime cannot tell (no record of the
// kick), the hold follows the pending fix row's rule instead: this head only.
//
// Holds are in memory. After a hive restart the dispatch state file speaks
// for the fixer and the claim ledger for the workers, as before.

// residentTurnSlack is how far the runtime's kick time may be from the
// hold's own clock and still be the same kick: both stamp one delivery.
const residentTurnSlack = 2 * time.Minute

// residentFixHold is one fix kick being sent or running.
type residentFixHold struct {
	fix review.PendingFix // Dispatched is when the hold was taken
	// deliveredAt is zero while the kick is being sent.
	deliveredAt time.Time
	// turnKnown: the runtime's last kick for the agent is this one and its
	// turn has not ended.
	turnKnown bool
	// ended: the kicked turn is over. The record stays until the TTL so the
	// kick's row in the dispatch state file stops holding the PR too.
	ended bool
}

// residentFixHolds has its own leaf mutex so listings can read it without the
// exclusion lock. A hold is only ever ADDED under fixerExclusionMu.
type residentFixHolds struct {
	mu    sync.Mutex
	holds []*residentFixHold
}

func (b *residentFixHolds) findLocked(repo string, number int) int {
	for i, h := range b.holds {
		if h.fix.Number == number && sameLaneRepo(h.fix.Repo, repo) {
			return i
		}
	}
	return -1
}

func (b *residentFixHolds) removeLocked(i int) {
	b.holds = append(b.holds[:i:i], b.holds[i+1:]...)
}

// lapsed reports a delivered hold past ttl (negative disables expiry).
func (h *residentFixHold) lapsed(ttl time.Duration, now time.Time) bool {
	return ttl >= 0 && !h.deliveredAt.IsZero() && now.Sub(h.deliveredAt) >= ttl
}

// live reports whether h holds the PR at head ("" = unknown head).
func (h *residentFixHold) live(head string, ttl time.Duration, now time.Time) bool {
	switch {
	case h.deliveredAt.IsZero():
		return true
	case h.ended || h.lapsed(ttl, now):
		return false
	case h.turnKnown || strings.TrimSpace(head) == "" || strings.TrimSpace(h.fix.HeadSHA) == "":
		return true
	}
	return review.SameHeadSHA(h.fix.HeadSHA, head)
}

// residentFixerOn is the one answer to "is the resident fixer on this PR":
// its live hold, or a pending fix row of state (residentFixOn) that no ended
// turn of this process has closed. Callers that decide read it while holding
// fixerExclusionMu; state is read before that lock (residentFixState).
func (s *Server) residentFixerOn(state review.DispatchState, repo string, number int, head string, ttl time.Duration, now time.Time) (review.PendingFix, bool) {
	if !s.residentFixerExclusive() {
		return review.PendingFix{}, false
	}
	b := &s.residentHolds
	b.mu.Lock()
	var endedAt time.Time
	if i := b.findLocked(repo, number); i >= 0 {
		h := b.holds[i]
		if h.live(head, ttl, now) {
			fix := h.fix
			b.mu.Unlock()
			return fix, true
		}
		if h.ended {
			endedAt = h.deliveredAt
		}
	}
	b.mu.Unlock()
	f, ok := residentFixOn(state, repo, number, head, ttl, now)
	if ok && !endedAt.IsZero() && !f.Dispatched.After(endedAt) {
		return review.PendingFix{}, false
	}
	return f, ok
}

// residentFixTurnEnded reports whether the kick dispatched at since for
// repo#number is one whose turn this process saw end.
func (s *Server) residentFixTurnEnded(repo string, number int, since *time.Time) bool {
	if s == nil || since == nil {
		return false
	}
	b := &s.residentHolds
	b.mu.Lock()
	defer b.mu.Unlock()
	i := b.findLocked(repo, number)
	return i >= 0 && b.holds[i].ended && !since.After(b.holds[i].deliveredAt)
}

// ReserveResidentFix decides, at the moment of the kick, whether the hive's
// fixer agent may be sent to repo#number, and records its hold in the same
// step. ok is false when a lane worker or a relay holds the PR (holder names
// them) or another hive agent's fix kick does. When ok, the caller sends the
// kick and then calls done exactly once: done(true) after a delivered kick
// keeps the hold for the turn, done(false) gives the PR back at once.
// With the rule off (contribute.hive_authored_rework) every kick is allowed
// and nothing is recorded.
func (s *Server) ReserveResidentFix(repo string, number int, head, agent string) (done func(sent bool), holder string, ok bool) {
	noop := func(bool) {}
	if s == nil || number <= 0 || strings.TrimSpace(repo) == "" || !s.residentFixerExclusive() {
		return noop, "", true
	}
	claims := s.clankerLaneClaims()
	if claims == nil {
		return noop, "", true
	}
	s.settleResidentHolds()
	// The hand-out a relay was given before a restart, off the stage record:
	// outside the lock, as in ReviewFixerHeld. A hand-out of this process is
	// a live dispatch and is read under the lock.
	if holder, held := s.bookedHandoutHolder(repo, number, time.Now()); held {
		return noop, holder, false
	}

	claims.fixerExclusionMu.Lock()
	defer claims.fixerExclusionMu.Unlock()
	now := time.Now()
	if holder, held := s.workerHoldLocked(claims, repo, number, now); held {
		return noop, holder, false
	}
	b := &s.residentHolds
	b.mu.Lock()
	defer b.mu.Unlock()
	h := &residentFixHold{fix: review.PendingFix{Repo: repo, Number: number, HeadSHA: head, Agent: agent, Dispatched: now}}
	var previous *residentFixHold
	if i := b.findLocked(repo, number); i >= 0 {
		previous = b.holds[i]
		if !strings.EqualFold(previous.fix.Agent, agent) && previous.live(head, s.residentFixTTL(), now) {
			return noop, previous.fix.Agent, false
		}
		b.removeLocked(i)
	}
	b.holds = append(b.holds, h)
	return func(sent bool) {
		b.mu.Lock()
		defer b.mu.Unlock()
		if sent {
			h.deliveredAt = time.Now()
			return
		}
		for i := range b.holds {
			if b.holds[i] == h {
				b.removeLocked(i)
				if previous != nil {
					// The earlier kick's turn is what bounced this one.
					b.holds = append(b.holds, previous)
				}
				return
			}
		}
	}, "", true
}

// settleResidentHolds brings the delivered holds up to date with the runtime:
// a turn that ended frees its PR, and lapsed records go. The runtime is read
// with no lock held. Ending only ever frees a PR, so it needs no exclusion.
func (s *Server) settleResidentHolds() {
	if s == nil {
		return
	}
	b := &s.residentHolds
	now, ttl := time.Now(), s.residentFixTTL()
	type running struct {
		hold  *residentFixHold
		agent string
		from  time.Time
		to    time.Time
	}
	var check []running
	b.mu.Lock()
	kept := b.holds[:0:0]
	for _, h := range b.holds {
		if h.lapsed(ttl, now) {
			continue
		}
		kept = append(kept, h)
		if !h.deliveredAt.IsZero() && !h.ended {
			check = append(check, running{hold: h, agent: h.fix.Agent, from: h.fix.Dispatched, to: h.deliveredAt})
		}
	}
	b.holds = kept
	b.mu.Unlock()
	for _, r := range check {
		known, ended := residentTurn(s.residentAgentProcess(r.agent), r.from, r.to)
		b.mu.Lock()
		r.hold.turnKnown, r.hold.ended = known, ended
		b.mu.Unlock()
	}
}

// residentAgentProcess is the runtime's view of agent, or nil.
func (s *Server) residentAgentProcess(agent string) *crux.Process {
	if s.residentProcessHook != nil {
		return s.residentProcessHook(agent)
	}
	if s.deps == nil || s.deps.AgentMgr == nil {
		return nil
	}
	p, err := s.deps.AgentMgr.GetStatusFast(agent)
	if err != nil {
		return nil
	}
	return p
}

// residentTurn reads the turn of the kick sent between from and to: known
// when the runtime still has it as the agent's last kick and it runs, ended
// when it is over. Neither when the runtime has no record of it.
func residentTurn(p *crux.Process, from, to time.Time) (known, ended bool) {
	if p == nil || p.LastKick == nil || p.LastKick.Before(from.Add(-residentTurnSlack)) {
		return false, false
	}
	if p.LastKick.After(to.Add(residentTurnSlack)) {
		// A kick is only delivered to an agent back at its prompt.
		return false, true
	}
	if p.KickOutcome.Settled(p.LastKick) || p.State == crux.StateStopped || p.State == crux.StateFailed {
		return false, true
	}
	return true, false
}
