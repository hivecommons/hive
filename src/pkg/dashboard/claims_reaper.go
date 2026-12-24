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
// The reaper covers the two kinds of claim whose holder can be proved to have
// stopped working the item:
//
//   - a KindContributor claim with a HolderID: that id is the contribute-hub
//     identity of a relay session. The holder is judged by the BROADER question
//     this reaper now asks — is anyone actually WORKING the item? A fresh
//     connection whose currentTask is this item keeps it; a connection that is
//     merely logged in, busy with another item, or gone does not, and the claim
//     is released after the short idle grace (or the liveness grace when the
//     holder is absent). This covers the relay that sits connected and idle and
//     parks an item for hours, which the no-connection case (#25357) and the
//     fix-queue acceptance window (#25475) both miss.
//   - a KindContributor claim with NO HolderID: a legacy write, or a claim
//     rebuilt from the forge marker or an assignment. Nothing attributes it to
//     a socket, so it is judged on the item alone: if no relay connection's
//     currentTask is the item and no live role-work lane claim covers it,
//     nobody is working it, and it is released after the same liveness grace
//     (hivecommons/hive#26272). Before this, such a claim hid the issue from
//     every other contributor's scanner for its whole TTL.
//
// "Is anyone working it" reads two sources for a contributor claim: relay
// connections (currentTask) and the role-work lane claim store, because a
// lane worker (REST role-work) holds a lane claim, not a relay task.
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
//   - a fresh connection currently holding the item, including under a
//     rotated session label, protects the claim. A connected holder that is
//     idle or working another item gets a shorter grace window.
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
	// claimReleaseReasonHolderIdle is the release reason for the BROADER case
	// this reaper now covers: the holder's relay connection is fresh, but the
	// item is in no worker's in-flight set — no connection's currentTask is
	// this item. The claim sat for hours on work nobody was doing; releasing
	// it returns the item to the ready queue.
	claimReleaseReasonHolderIdle = "holder connected but not working this item"
	// claimIdleHolderGrace is the short, named grace a connected-but-idle
	// holder gets before its claim is released. It is deliberately shorter
	// than the liveness grace: an absent holder may simply be reconnecting,
	// while a connected relay that is not working the item has no such excuse.
	// The grace still absorbs the window between a task's completion and its
	// claim release, and between assignment and currentTask being committed.
	claimIdleHolderGrace = 2 * time.Minute
)

// claimHolderState is the release predicate a claim's holder currently
// satisfies. The two states carry different grace windows, so a record must
// remember which one its clock measures: a holder that was absent and then
// reconnects idle must not be judged against time it accumulated while absent.
type claimHolderState int

const (
	// claimHolderAbsent: no live holder (or an agent the runtime reports gone).
	claimHolderAbsent claimHolderState = iota
	// claimHolderConnectedIdle: a fresh connection exists but is not working
	// this item.
	claimHolderConnectedIdle
)

// claimAbsenceRecord is one claim's history under the current predicate: the
// instant its CURRENT revision was first seen in this state, and which state
// that was. A change of state (absent <-> connected-idle) restarts the clock
// so each grace window is measured in full from the transition.
type claimAbsenceRecord struct {
	since time.Time
	claim claims.Claim
	state claimHolderState
}

// claimLivenessReaperState is the reaper's in-memory memory of when a claim
// started waiting out the grace window, keyed by holder identity and item
// (the complete Claim is kept so a renewal restarts the clock). In-memory
// only: after a hub restart every absent holder starts a fresh grace window,
// which is exactly the intended behaviour for claims restored from disk.
type claimLivenessReaperState struct {
	reaperMu     sync.Mutex
	absentClaims map[string]claimAbsenceRecord
	// workSeen is when each holder's claim last showed work on the forge, and
	// workRead when the forge was last asked (claims_work_seen.go).
	workSeen, workRead map[string]time.Time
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
	// A contributor claim is judged on whether anyone is working the item, so
	// it is reapable with or without a HolderID (hivecommons/hive#26272).
	case claims.KindContributor:
		return true
	// An agent claim's HolderID is the agent name (ClaimOnStart); an entry with
	// none names no agent the runtime could be asked about, so it is left to
	// its own TTL.
	case claims.KindAgent:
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

// claimHolderWorking reports whether c's holder is ACTIVELY working the item:
// a FRESH contributor connection (its last pong is inside the heartbeat
// window) whose currentTask IS this item. The task may be held under a rotated
// session label (a new identityOf) — a reconnect that re-adopted the lease is
// demonstrably working the item even though the ledger still carries the old
// session's HolderID.
//
// A connection that merely has the same identity, or that is connected but
// busy with a DIFFERENT item, is NOT evidence the item is being worked. That
// is the gap neither #25357 (no connection at all) nor #25475 (fix-queue
// acceptance window) covers, and it is why this check exists.
//
// This check is only consulted for KindContributor claims. Human claims
// (KindHuman) are not candidates at all, and an agent claim (KindAgent) has no
// socket: its liveness is the runtime's process state, judged by
// claimHolderGone, so an in-hive agent's in-flight claim is never touched here.
//
// Concurrency: takes h.mu.RLock and each candidate's own mu, the same order
// taskReadoptedByLiveConnection uses, so it cannot participate in a deadlock.
func (h *ContributeWSHub) claimHolderWorking(c claims.Claim, now time.Time) bool {
	if h == nil {
		return false
	}
	if h.claimItemHeldByLaneWorker(c) {
		return true
	}
	key := c.Key()
	h.mu.RLock()
	defer h.mu.RUnlock()
	for _, conn := range h.connections {
		if conn == nil || conn.profile == nil {
			continue
		}
		conn.mu.Lock()
		held := ""
		if conn.currentTask != nil {
			held = conn.currentTask.identityKey()
		}
		fresh := conn.lastPong.IsZero() || !now.After(conn.lastPong.Add(wsHeartbeatTimeout))
		conn.mu.Unlock()
		if held == key && fresh {
			return true
		}
	}
	return false
}

// claimItemHeldByLaneWorker reports whether a live role-work lane claim covers
// c's item. A lane worker (REST role-work) holds a lane claim, not a relay
// task, so without this the reaper would read an item a lane worker is on as
// unworked (hivecommons/hive#26272). Any role's live claim on the item counts:
// someone is working it, and the reaper only ever errs toward keeping a claim.
func (h *ContributeWSHub) claimItemHeldByLaneWorker(c claims.Claim) bool {
	if h == nil || h.server == nil || c.Issue <= 0 {
		return false
	}
	_, ok := h.server.clankerLaneClaims().liveClaimForItem(c.Repo, c.Issue)
	return ok
}

// claimHolderConnected reports whether c's holder still has a FRESH
// contributor connection, whether or not it is working this item. It only
// selects the grace window and the release reason: a connected holder gets the
// short idle grace, an absent one the longer liveness grace.
func (h *ContributeWSHub) claimHolderConnected(c claims.Claim, now time.Time) bool {
	if h == nil || c.HolderID == "" {
		return false
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	for _, conn := range h.connections {
		if conn == nil || conn.profile == nil || identityOf(conn) != c.HolderID {
			continue
		}
		conn.mu.Lock()
		fresh := conn.lastPong.IsZero() || !now.After(conn.lastPong.Add(wsHeartbeatTimeout))
		conn.mu.Unlock()
		if fresh {
			return true
		}
	}
	return false
}

// absentSince records c as being in state at now, or returns the instant its
// current revision was first seen in that state. A changed claim — a renewal
// moved ExpiresAt, a takeover or PR hold replaced it — restarts the clock, and
// so does a change of state: a holder that reconnects idle after an absence,
// or goes absent after sitting connected-idle, gets its full grace window from
// the moment of the transition rather than inheriting time measured under the
// other predicate.
func (h *ContributeWSHub) absentSince(key string, c claims.Claim, state claimHolderState, now time.Time) time.Time {
	h.reaperMu.Lock()
	defer h.reaperMu.Unlock()
	if h.absentClaims == nil {
		h.absentClaims = make(map[string]claimAbsenceRecord)
	}
	if rec, ok := h.absentClaims[key]; ok && rec.claim == c && rec.state == state {
		return rec.since
	}
	h.absentClaims[key] = claimAbsenceRecord{since: now, claim: c, state: state}
	return now
}

// claimHolderObservation classifies c's holder for the reaper at now. skip is
// true when the claim is being worked or its liveness cannot be judged, in
// which case the caller leaves it alone. Otherwise state, wait and reason
// describe the release predicate: connected-but-idle (short grace) or absent
// (liveness grace), including an agent the runtime reports gone.
//
// The returned state is what absentSince keys the grace window on, so the two
// callers (before the wait and again immediately before the release) agree on
// which predicate the clock measures.
func (h *ContributeWSHub) claimHolderObservation(c claims.Claim, now time.Time, grace time.Duration) (skip bool, state claimHolderState, wait time.Duration, reason string) {
	if c.Kind == claims.KindAgent {
		gone, known := h.claimHolderGone(c)
		if !known || !gone {
			return true, 0, 0, ""
		}
		return false, claimHolderAbsent, grace, claimReleaseReasonAgentGone
	}
	if h.claimHolderWorking(c, now) {
		return true, 0, 0, ""
	}
	if h.claimHolderConnected(c, now) {
		return false, claimHolderConnectedIdle, claimIdleHolderGrace, claimReleaseReasonHolderIdle
	}
	return false, claimHolderAbsent, grace, claimReleaseReasonHolderGone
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

// reapStaleHolderClaims releases a claim whose holder is no longer working the
// item and returns how many it released: a relay contributor whose fresh
// connection is not working this item (after the short idle grace) or has no
// live connection at all (after the liveness grace), or a hive agent the
// runtime reports stopped, failed or no longer defined. It is safe to call
// every cleanup tick: a claim that is live, was renewed, or has not yet waited
// out the window is skipped, and a release only ever removes the exact
// revision that was observed (ReleaseClaimRevision), so it cannot undo a
// renewal that landed in the meantime.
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

		// Two independent rules meet here. A KindAgent claim has no socket, so
		// the runtime's process state is its liveness proof; a holder this hive
		// cannot judge (no runtime, a busy manager lock, an agent name with no
		// source) is left to its own TTL. A KindContributor claim is judged by
		// the BROADER question: is anyone actually WORKING this item? A fresh
		// connection whose currentTask is this item is; a connection that is
		// merely logged in, busy elsewhere, or gone is not.
		skip, state, wait, reason := h.claimHolderObservation(c, now, grace)
		if skip {
			continue
		}
		key := claimAbsenceKey(c)
		keep[key] = true
		if now.Sub(h.absentSince(key, c, state, now)) < wait {
			continue
		}
		// Re-check immediately before releasing: a relay that reconnected, an
		// agent that just relaunched, or a worker that picked the item up during
		// this tick must not lose the claim. A check that cannot answer this
		// time also stops the release. If the holder moved between predicates
		// (absent <-> connected-idle), its grace window belongs to the other
		// state and restarts now: a worker that just reconnected idle must get
		// a full idle grace, not the tail of the absence clock.
		skip, stateNow, _, _ := h.claimHolderObservation(c, now, grace)
		if skip {
			continue
		}
		if stateNow != state {
			h.absentSince(key, c, stateNow, now)
			continue
		}
		if c.HolderID == "" {
			// No relay session owns this claim, so there is no lease to clear
			// and releaseClaimForLeaseRevision (keyed on the session identity)
			// cannot reach it. Release the observed revision directly: the
			// ledger's OnReleased hook removes the forge marker and claim label
			// exactly as for any other release.
			if !h.releaseUnattributedContributorClaim(c, reason) {
				continue
			}
		} else {
			// Mirror the disconnect path's lease bookkeeping: the lease stays
			// resumable, but it no longer advertises a claim the ledger dropped.
			h.clearLeaseClaimsForKey(c.HolderID, c.Key())
			if h.releaseClaimForLeaseRevision(c.HolderID, c.Key(), reason, &c) == 0 {
				// Renewed or replaced between the observation and the release,
				// or kept for a covering PR: nothing was freed. The next tick
				// observes the current revision afresh.
				continue
			}
		}
		released++
		h.logger.Info("[claims] stale claim released: the holder is not working the item",
			"issue", c.Key(), "holder", c.Holder, "holder_id", c.HolderID,
			"kind", string(c.Kind), "reason", reason, "grace", wait.String())
		delete(keep, key)
	}
	h.forgetAbsentClaimsExcept(keep)
	return released
}

// releaseUnattributedContributorClaim releases the observed revision of a
// contributor claim that carries no HolderID. An open PR by the claim's holder
// that covers the issue keeps it: HoldForPR needs a session identity, so the
// claim is left to its own TTL rather than freed under a PR that is still
// working the issue.
func (h *ContributeWSHub) releaseUnattributedContributorClaim(c claims.Claim, reason string) bool {
	l := h.claimsLedger()
	if l == nil {
		return false
	}
	if _, covered := h.coveringPRByHolder(c); covered {
		return false
	}
	return l.ReleaseClaimRevision(c, reason)
}
