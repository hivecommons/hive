package dashboard

// Claim liveness reaper.
//
// Every ledger release that frees a relay contributor's issue claim while its
// holder is still around is driven by the connection being torn down:
// releaseOnDisconnect -> bookAbandonmentAfterGrace ->
// releaseContributorClaimOnDisconnect carries the task and the identity, and
// lease revoke/expiry carries the lease. When the holder simply VANISHES there
// is nothing to tear down: a killed relay process, a restarted spoke or a
// restarted hub leaves the ledger claim (persisted to disk) with no connection
// and no lease release, so the issue keeps rendering "Claimed · @x's clanker"
// and every other producer — scanner, reviewer, another relay — treats it as
// taken. The disconnect release and the contributor flap cool-off
// (contribute_flap.go) both need the connection object; this file is the
// watchdog for the case where it never arrives.
//
// The reaper covers the two kinds of claim whose holder can be proved absent:
//
//   - a KindContributor claim with a HolderID: that id is the contribute-hub
//     identity of a relay session, and a socket proves it alive. A legacy
//     contributor claim with no HolderID is left to its own TTL because
//     nothing attributes it to a socket.
//   - a KindAgent claim: HolderID is the agent name and there is no socket
//     behind it, so the agent runtime's own process state is the proof. This
//     is what frees an issue from a materialized replica that was scaled in or
//     killed (hivecommons/hive#25097: `scanner-3` claimed the issue and would
//     never run again, so the claim parked it until the agent TTL). With no
//     agent liveness source wired the claim is left alone — unknown is not a
//     verdict.
//   - a human's claim (KindHuman) is theirs until they release it or its TTL
//     lapses. That is deliberate, not a gap: a person's claim is not
//     connection-backed and the hive never overrides it behind their back.
//   - a claim held for a covering PR (PRNumber > 0) is the PR-held sweep's
//     (sweepPRHeldClaims): it is supposed to outlive the holder's connection,
//     so the reaper never touches it.
//   - a holder with ANY live connection — the exact identity, or a connection
//     currently holding the same item under a rotated session label — is left
//     alone.
//
// The release goes through releaseClaimForLeaseRevision, the same call the
// disconnect, lease-revoke and lease-expiry paths end at, so the ledger's
// OnReleased hook posts the forge release marker, removes the claim labels and
// emits the ClaimReleased stage fact exactly once. That is what makes the
// freed issue offerable on the next eval cycle: the governor's live-claim
// filter reads the ledger (and the marker only while the hub's ledger still
// holds it), so an issue with no ledger claim is no longer withheld from the
// scanner/coder or from adoption.

import (
	"errors"
	"strings"
	"sync"
	"time"

	"github.com/hivecommons/hive/crux"
	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/config"
)

const (
	// claimReleaseReasonHolderGone is the ledger release reason the reaper
	// records. It is not an expiry, so the OnReleased hook posts the release
	// marker that ends the forge-visible 🔒 until=.
	claimReleaseReasonHolderGone = "holder has no live contributor connection"
	// claimReleaseReasonAgentGone is the same release for a KindAgent claim
	// whose agent the runtime reports stopped, failed or no longer defined.
	claimReleaseReasonAgentGone = "holder agent is not running"
)

// claimAbsenceRecord is one claim's absence history: the instant its CURRENT
// revision was first seen with no live connection for its holder.
type claimAbsenceRecord struct {
	since time.Time
	claim claims.Claim
}

// claimLivenessReaperState is the reaper's in-memory memory of when a claim
// started waiting out the grace window, keyed by holder identity and item
// (the complete Claim is kept so a renewal restarts the clock). In-memory
// only: after a hub restart every absent holder starts a fresh grace window,
// which is exactly the intended behaviour for claims restored from disk.
type claimLivenessReaperState struct {
	reaperMu     sync.Mutex
	absentClaims map[string]claimAbsenceRecord
	// gate is the last gate/scope description the reaper logged, so the
	// operator sees a disabled reaper (or a missing agent liveness source)
	// once per state instead of never or every 30 seconds.
	gate string
}

// claimAbsenceKey scopes one absence record to the holder identity and the
// item. NUL cannot appear in an identityOf key or a worksource key.
func claimAbsenceKey(c claims.Claim) string {
	return c.HolderID + "\x00" + c.Key()
}

// claimLivenessGrace is the live grace window: liveness_grace_s
// with its default, read per tick so a config change applies without a restart.
// Zero means the reaper is off.
func (h *ContributeWSHub) claimLivenessGrace() time.Duration {
	if h == nil || h.server == nil || h.server.deps == nil || h.server.deps.Config == nil {
		return config.DefaultClaimLivenessGrace
	}
	return h.server.deps.Config.Governor.Claims.EffectiveLivenessGrace()
}

// claimLivenessReapable reports whether c is a claim the reaper may ever
// release. See the file comment for why each exclusion exists.
func claimLivenessReapable(c claims.Claim) bool {
	if c.PRNumber != 0 {
		return false
	}
	switch c.Kind {
	// Both kinds stamp HolderID: the relay session's hub identity for a
	// contributor claim, the agent name for a KindAgent claim (ClaimOnStart).
	// An entry with no HolderID is a legacy write nothing can attribute, so it
	// is left to its own TTL.
	case claims.KindContributor, claims.KindAgent:
		return c.HolderID != ""
	}
	return false
}

// claimBelongsToThisHive reports whether c was recorded by THIS hive. A claim
// built from another hive's forge marker can reach a reader's view
// (stage_tracker_claimant.go); asking this hive's runtime about that hive's
// agent would answer "not found" and release a claim this hive does not own.
// An unstamped entry (Hive "") is this ledger's own legacy write.
func (h *ContributeWSHub) claimBelongsToThisHive(c claims.Claim) bool {
	if c.Hive == "" {
		return true
	}
	hive := ""
	if h != nil && h.server != nil && h.server.deps != nil && h.server.deps.Config != nil {
		hive = strings.TrimSpace(h.server.deps.Config.HiveID)
	}
	return hive != "" && strings.EqualFold(strings.TrimSpace(c.Hive), hive)
}

// agentStatusReader is the single runtime method the reaper needs. It is a
// narrow interface so the state predicate is testable against every
// crux.ProcessState without standing up a whole agent runtime.
type agentStatusReader interface {
	GetStatusFast(name string) (*crux.Process, error)
}

// claimAgentStateAlive reports whether a runtime state means the agent is
// still THERE. A sandboxed agent has no process between kicks and sits in
// StateIdle, and StatePaused is an agent an operator parked for later: both
// are live holders, and only StateStopped and StateFailed mean the holder is
// gone. Treating "not currently executing" as "gone" would release the claim
// of a working agent every time its kick ended (hivecommons/hive#25097).
func claimAgentStateAlive(state crux.ProcessState) bool {
	switch state {
	case crux.StateRunning, crux.StateIdle, crux.StatePaused:
		return true
	}
	return false
}

// claimAgentRunning reports whether the named agent is still there, and
// whether this hive can tell at all. known is false when no agent liveness
// source is wired, when the runtime could not answer, or when the name is
// empty; a caller must then leave the claim alone rather than read unknown as
// "gone". A state verdict — the agent is stopped, failed, or not defined — is
// an answer: gone.
func (h *ContributeWSHub) claimAgentRunning(name string) (alive, known bool) {
	if h == nil || h.server == nil || h.server.deps == nil || name == "" {
		return false, false
	}
	if fn := h.server.deps.AgentLiveness; fn != nil {
		return fn(name), true
	}
	if mgr := h.server.deps.AgentMgr; mgr != nil {
		return claimAgentRunningFrom(mgr, name)
	}
	return false, false
}

// claimAgentRunningFrom is claimAgentRunning's body over a status reader.
func claimAgentRunningFrom(reader agentStatusReader, name string) (alive, known bool) {
	if reader == nil || name == "" {
		return false, false
	}
	proc, err := reader.GetStatusFast(name)
	switch {
	case err == nil && proc != nil:
		return claimAgentStateAlive(proc.State), true
	case errors.Is(err, crux.ErrAgentNotFound):
		// The runtime positively says no such agent exists.
		return false, true
	default:
		// A busy manager lock, an unreachable runtime: the lookup answered
		// nothing. Unknown is not a verdict.
		return false, false
	}
}

// claimAgentLivenessKnown reports whether this hive has any way to tell
// whether an agent still exists. False leaves agent claims to their own TTL.
func (h *ContributeWSHub) claimAgentLivenessKnown() bool {
	return h != nil && h.server != nil && h.server.deps != nil &&
		(h.server.deps.AgentLiveness != nil || h.server.deps.AgentMgr != nil)
}

// noteGate logs the reaper's gate and scope once per state, so an operator can
// tell "the reaper is off / cannot judge agent claims" from "the reaper runs
// and found nothing" without reading the config.
func (h *ContributeWSHub) noteGate(state string) {
	h.reaperMu.Lock()
	changed := h.gate != state
	h.gate = state
	h.reaperMu.Unlock()
	if !changed || h.logger == nil {
		return
	}
	switch state {
	case claimReaperGateOff:
		h.logger.Warn("[claims] claim liveness reaper disabled by governor.claims.liveness_grace_s; a claim is only released by its own TTL or its holder")
	case claimReaperGateNoAgentRuntime:
		h.logger.Info("[claims] claim liveness reaper: relay claims are reaped; agent claims are left to the agent TTL (no agent runtime wired)")
	default:
		h.logger.Info("[claims] claim liveness reaper enabled", "grace", state, "kinds", "contributor,agent")
	}
}

// claimReaperGateOff / claimReaperGateNoAgentRuntime are the two non-default
// gate states noteGate reports.
const (
	claimReaperGateOff            = "off"
	claimReaperGateNoAgentRuntime = "no-agent-runtime"
)

// claimHolderGone reports whether c's holder is provably no longer there.
// known is false when this hive cannot tell, and a caller must never read that
// as gone — the same "unknown is not a verdict" rule the runtime lookup
// follows. gone is only ever true together with known.
func (h *ContributeWSHub) claimHolderGone(c claims.Claim) (gone, known bool) {
	if h == nil {
		return false, false
	}
	if c.Kind == claims.KindAgent {
		// An agent claim has no socket; the runtime's knowledge of it is the
		// proof. A running, idle-between-kicks or paused agent is still there.
		alive, known := h.claimAgentRunning(c.HolderID)
		if !known {
			return false, false
		}
		if alive || h.claimHeldOnLiveConnection(c) {
			return false, true
		}
		return true, true
	}
	if c.HolderID == "" {
		return false, false
	}
	if h.claimHeldOnLiveConnection(c) {
		return false, true
	}
	return true, true
}

// claimHeldOnLiveConnection reports whether a live contributor connection is
// the exact holder identity, or currently holds the claim's item. The second
// test covers a relay that reconnected under a rotated session label (a new
// identityOf) and re-adopted the lease: it is demonstrably working the item
// even though the ledger still carries the old session's HolderID.
//
// Concurrency: takes h.mu.RLock and each candidate's own mu, the same order
// taskReadoptedByLiveConnection uses, so it cannot participate in a deadlock.
func (h *ContributeWSHub) claimHeldOnLiveConnection(c claims.Claim) bool {
	if h == nil || c.HolderID == "" {
		return false
	}
	key := c.Key()
	h.mu.RLock()
	defer h.mu.RUnlock()
	for _, conn := range h.connections {
		if conn == nil || conn.profile == nil {
			continue
		}
		if identityOf(conn) == c.HolderID {
			return true
		}
		conn.mu.Lock()
		held := ""
		if conn.currentTask != nil {
			held = conn.currentTask.identityKey()
		}
		conn.mu.Unlock()
		if held == key {
			return true
		}
	}
	return false
}

// absentSince records c as having no live holder at now, or returns the
// instant its current revision was first seen that way. A changed claim — a
// renewal moved ExpiresAt, a takeover or PR hold replaced it — restarts the
// clock, so a claim re-asserted inside the grace window is never released on
// the strength of the older observation.
func (h *ContributeWSHub) absentSince(key string, c claims.Claim, now time.Time) time.Time {
	h.reaperMu.Lock()
	defer h.reaperMu.Unlock()
	if h.absentClaims == nil {
		h.absentClaims = make(map[string]claimAbsenceRecord)
	}
	if rec, ok := h.absentClaims[key]; ok && rec.claim == c {
		return rec.since
	}
	h.absentClaims[key] = claimAbsenceRecord{since: now, claim: c}
	return now
}

// forgetAbsentClaimsExcept drops absence records for claims not in keep (nil
// clears the whole map, used when the reaper is off or the ledger is absent).
func (h *ContributeWSHub) forgetAbsentClaimsExcept(keep map[string]bool) {
	h.reaperMu.Lock()
	defer h.reaperMu.Unlock()
	for k := range h.absentClaims {
		if !keep[k] {
			delete(h.absentClaims, k)
		}
	}
}

// reapStaleHolderClaims releases a claim whose holder has been provably
// absent for the grace window — a relay contributor with no live connection,
// or a hive agent the runtime reports stopped, failed or no longer defined —
// and returns how many it released. It is safe to call every cleanup tick: a
// claim that is live, was renewed, or has not yet waited out the window is
// skipped, and a release only
// ever removes the exact revision that was observed (ReleaseClaimRevision), so
// it cannot undo a renewal that landed in the meantime.
func (h *ContributeWSHub) reapStaleHolderClaims(now time.Time) int {
	if h == nil {
		return 0
	}
	ledger := h.claimsLedger()
	grace := h.claimLivenessGrace()
	if ledger == nil || grace <= 0 {
		h.forgetAbsentClaimsExcept(nil)
		if ledger != nil {
			h.noteGate(claimReaperGateOff)
		}
		return 0
	}
	if !h.claimAgentLivenessKnown() {
		h.noteGate(claimReaperGateNoAgentRuntime)
	} else {
		h.noteGate(grace.String())
	}

	keep := make(map[string]bool)
	released := 0
	for _, c := range ledger.List() {
		if !claimLivenessReapable(c) || !h.claimBelongsToThisHive(c) {
			continue
		}
		// A holder this hive cannot judge (no runtime, a busy manager lock,
		// an agent name with no source) is left to its own TTL.
		gone, known := h.claimHolderGone(c)
		if !known || !gone {
			continue
		}
		key := claimAbsenceKey(c)
		keep[key] = true
		if now.Sub(h.absentSince(key, c, now)) < grace {
			continue
		}
		// Re-check immediately before releasing: a relay that reconnected, or
		// an agent that just relaunched, must not lose the claim. A check that
		// cannot answer this time also stops the release.
		gone, known = h.claimHolderGone(c)
		if !known || !gone {
			continue
		}
		// Mirror the disconnect path's lease bookkeeping: the lease stays
		// resumable, but it no longer advertises a claim the ledger dropped.
		h.clearLeaseClaimsForKey(c.HolderID, c.Key())
		reason := claimReleaseReasonHolderGone
		if c.Kind == claims.KindAgent {
			reason = claimReleaseReasonAgentGone
		}
		if h.releaseClaimForLeaseRevision(c.HolderID, c.Key(), reason, &c) == 0 {
			// Renewed or replaced between the observation and the release, or
			// kept for a covering PR: nothing was freed. The next tick observes
			// the current revision afresh.
			continue
		}
		released++
		h.logger.Info("[claims] stale claim released: the holder is gone",
			"issue", c.Key(), "holder", c.Holder, "holder_id", c.HolderID,
			"kind", string(c.Kind), "reason", reason, "grace", grace.String())
		delete(keep, key)
	}
	h.forgetAbsentClaimsExcept(keep)
	return released
}
