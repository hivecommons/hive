package dashboard

import (
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/config"
)

// Kick failover: routing a withheld or undeliverable lane kick's work to
// standby clankers of the same role (hivecommons/hive#29406).
//
// #29295 (failover_on_degraded) and #29386 (parity) route a lane's
// ITEM-shaped work — admission-queue rows the lane's name selects — to
// clankers. A lane whose work is KICK-shaped (a rendered turn with a work
// list, e.g. the scanner's cadence kick over the actionable band) has no
// such rows: when its kick is withheld (the per-agent provider quota hold)
// or fails to deliver (the native agent down — crash-looping, needs-login,
// stopped, send failed), the work dies with the kick while clankers of the
// role sit connected and idle, because the standby dispatch path answers
// "no dispatchable standby item in lane".
//
// This latch closes the gap the smallest way that reuses everything: the
// governor's kick pass notes each withheld or failed kick (its lane, its
// issue refs, the reason) here and clears the lane on a delivered kick; the
// standby dispatch gate accepts a lane with an active mark whose standby
// block opted into kick_failover; and the item selection matches the
// admission queue against the mark's refs, so the ONE admission ladder
// (holds, cooldowns, in-flight, one-issue-one-worker) still decides what is
// honestly dispatchable. Qualification, floors, daily caps, suspension and
// hold-gated completion are untouched — the trigger widened, not the path,
// exactly as #29294 and #29386 widened it before.
//
// A delivered kick routes nothing (the mark clears on delivery), a lane
// without the switch keeps today's behaviour, and a mark whose refs match
// no dispatchable queue row ends in the dispatch path's honest "skipped"
// log line naming why.

// kickFailoverTTL bounds how long a mark stays active without a refresh.
// The governor's eval cycle re-notes a withheld or failed kick every cycle
// while the condition holds, so the TTL is a safety net for a lane the
// governor stops kicking (not due, lane removed), not a tuning knob: it
// only keeps a stale mark from holding the dispatch gate open forever.
const kickFailoverTTL = 10 * time.Minute

// kickFailoverMark is one lane's latest withheld or undeliverable kick.
type kickFailoverMark struct {
	// lane is the lower-cased agent name the kick was for.
	lane string
	// refs are the kick's issue refs — the canonical identity keys
	// (worksource.Ref.Key(): "owner/repo#42", "owner/repo!ENG-1") of the
	// work the kick offered. Empty when the kick carried none; such a mark
	// is still honest state (the dispatch path names the emptiness), it
	// just matches no queue row.
	refs []string
	// reason names why the kick did not reach the native agent, e.g.
	// "kick withheld: provider quota exhausted".
	reason string
	// at is when the mark was recorded.
	at time.Time
}

// kickFailoverLatch is the Server's record of lanes whose latest kick was
// withheld or undeliverable (hivecommons/hive#29406). One field on Server,
// like laneHealthLatch: the governor writes through NoteKickFailover /
// ClearKickFailover, and the standby dispatch path reads through
// kickFailoverEligible / kickFailoverRefs. Zero value is an empty latch.
type kickFailoverLatch struct {
	mu    sync.Mutex
	marks map[string]kickFailoverMark
}

// note records or refreshes lane's mark. A blank lane is ignored: a kick
// with no agent names no lane to fail over for.
func (l *kickFailoverLatch) note(lane string, refs []string, reason string, now time.Time) {
	lane = strings.ToLower(strings.TrimSpace(lane))
	if lane == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	if l.marks == nil {
		l.marks = map[string]kickFailoverMark{}
	}
	l.marks[lane] = kickFailoverMark{lane: lane, refs: refs, reason: reason, at: now}
}

// clear drops lane's mark — the lane's kick was delivered, so its work is
// with the native agent and nothing is routed to clankers
// (hivecommons/hive#29406 acceptance: a delivered kick routes nothing).
func (l *kickFailoverLatch) clear(lane string) {
	lane = strings.ToLower(strings.TrimSpace(lane))
	if lane == "" {
		return
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	delete(l.marks, lane)
}

// active reports lane's live mark, if any: a mark older than kickFailoverTTL
// is stale (the governor re-notes a live condition every cycle) and reads as
// absent, so a lane the governor stops kicking does not hold the dispatch
// gate open forever.
func (l *kickFailoverLatch) active(lane string, now time.Time) (kickFailoverMark, bool) {
	lane = strings.ToLower(strings.TrimSpace(lane))
	if lane == "" {
		return kickFailoverMark{}, false
	}
	l.mu.Lock()
	defer l.mu.Unlock()
	m, ok := l.marks[lane]
	if !ok || now.Sub(m.at) > kickFailoverTTL {
		return kickFailoverMark{}, false
	}
	return m, true
}

// lanes lists the lanes with a live mark, in map order; callers that need a
// stable order sort it themselves.
func (l *kickFailoverLatch) lanes(now time.Time) []string {
	l.mu.Lock()
	defer l.mu.Unlock()
	var out []string
	for lane, m := range l.marks {
		if now.Sub(m.at) <= kickFailoverTTL {
			out = append(out, lane)
		}
	}
	return out
}

// NoteKickFailover records that lane's kick was withheld or could not be
// delivered, naming the reason and carrying the kick's issue refs. The
// governor's kick pass calls it; a lane whose standby block opted into
// kick_failover (agents.<lane>.standby.kick_failover, default off) has the
// mark's refs matched against the admission queue by the standby dispatch
// path on its next pass.
func (s *Server) NoteKickFailover(lane string, refs []string, reason string) {
	if s == nil {
		return
	}
	s.kickFailover.note(lane, refs, reason, time.Now())
}

// ClearKickFailover records that lane's kick was delivered to its native
// agent: the work is with the native agent, so nothing is routed to clankers
// for it (parity, not preference — a delivered kick routes nothing,
// hivecommons/hive#29406).
func (s *Server) ClearKickFailover(lane string) {
	if s == nil {
		return
	}
	s.kickFailover.clear(lane)
}

// kickFailoverEligibleLane is the eligibility question both standby
// dispatch halves ask: does the lane have a live withheld-or-failed kick
// mark, and did its standby block opt into kick_failover? The mark says the
// kick died; the switch says the operator wants its work offered anyway. A
// nil latch or config answers no.
func kickFailoverEligibleLane(latch *kickFailoverLatch, cfg *config.Config, lane string, now time.Time) bool {
	if latch == nil || cfg == nil {
		return false
	}
	lane = strings.ToLower(strings.TrimSpace(lane))
	if lane == "" {
		return false
	}
	if _, ok := latch.active(lane, now); !ok {
		return false
	}
	agentCfg, ok := cfg.Agents[lane]
	return ok && agentCfg.Standby != nil && agentCfg.Standby.Enabled && agentCfg.Standby.StandbyKickFailover()
}

// kickFailoverDispatchLanes lists the lanes the standby dispatch path
// additionally considers: lanes with a live mark whose standby block opted
// into kick_failover (hivecommons/hive#29406). A hive where no lane opted
// in, or whose every mark went stale, adds nothing. Map order; callers that
// need a stable order sort it themselves.
func kickFailoverDispatchLanes(latch *kickFailoverLatch, cfg *config.Config, now time.Time) []string {
	if latch == nil {
		return nil
	}
	var out []string
	for _, lane := range latch.lanes(now) {
		if kickFailoverEligibleLane(latch, cfg, lane, now) {
			out = append(out, lane)
		}
	}
	return out
}

// kickFailoverReasonText renders a mark's reason for an error line, so an
// empty reason still reads honestly.
func kickFailoverReasonText(reason string) string {
	if strings.TrimSpace(reason) == "" {
		return "no reason recorded"
	}
	return reason
}

// kickFailoverEligible reports whether lane is eligible for standby kick
// failover: the hub-side half the standby dispatch gate reads. It reads the
// server's latch and config the same way standbyLaneFailoverEligible reads
// the published status.
func (h *ContributeWSHub) kickFailoverEligible(lane string) bool {
	if h == nil || h.server == nil || h.server.deps == nil || h.server.deps.Config == nil {
		return false
	}
	return kickFailoverEligibleLane(&h.server.kickFailover, h.server.deps.Config, lane, time.Now())
}

// kickFailoverRefs returns the set of canonical identity keys of lane's
// withheld-or-undeliverable kick plus the reason it died, both empty when
// the lane has no live mark: the admission-queue join standbyDispatchItem
// matches dispatchable rows against, and the reason its honest refusal
// names. The keys are the scheduler's own KickMessage.IssueRefs spelling,
// which is worksource.Ref.Key() — the same identity ReadyQueueItem reports
// through identityKey.
func (h *ContributeWSHub) kickFailoverRefs(lane string) (map[string]bool, string) {
	if h == nil || h.server == nil {
		return nil, ""
	}
	m, ok := h.server.kickFailover.active(lane, time.Now())
	if !ok {
		return nil, ""
	}
	var refs map[string]bool
	if len(m.refs) > 0 {
		refs = make(map[string]bool, len(m.refs))
		for _, ref := range m.refs {
			if ref = strings.TrimSpace(ref); ref != "" {
				refs[ref] = true
			}
		}
	}
	return refs, m.reason
}
