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
// The reaper is deliberately narrow:
//
//   - only a KindContributor claim with a HolderID is a candidate: that id is
//     the contribute-hub identity of a relay session, the only claim a socket
//     can prove alive. A human's claim (KindHuman) is theirs until they
//     release it or its TTL lapses, a hive agent's claim (KindAgent) is not
//     connection-backed, and a legacy contributor claim with no HolderID is
//     left to its own TTL because nothing attributes it to a socket.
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
	"sync"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
	"github.com/hivecommons/hive/pkg/config"
)

const (
	// claimReleaseReasonHolderGone is the ledger release reason the reaper
	// records. It is not an expiry, so the OnReleased hook posts the release
	// marker that ends the forge-visible 🔒 until=.
	claimReleaseReasonHolderGone = "holder has no live contributor connection"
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
	return c.Kind == claims.KindContributor && c.HolderID != "" && c.PRNumber == 0
}

// claimHolderLive reports whether c's holder has a live contributor connection:
// the exact identity, or any connection currently holding the claim's item.
// The second test covers a relay that reconnected under a rotated session label
// (a new identityOf) and re-adopted the lease: it is demonstrably working the
// item even though the ledger still carries the old session's HolderID.
//
// Concurrency: takes h.mu.RLock and each candidate's own mu, the same order
// taskReadoptedByLiveConnection uses, so it cannot participate in a deadlock.
func (h *ContributeWSHub) claimHolderLive(c claims.Claim) bool {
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

// reapStaleContributorClaims releases contributor claims whose holder has had
// no live contributor connection for the grace window, and returns how many it
// released. It is safe to call every cleanup tick: a claim that is live, was
// renewed, or has not yet waited out the window is skipped, and a release only
// ever removes the exact revision that was observed (ReleaseClaimRevision), so
// it cannot undo a renewal that landed in the meantime.
func (h *ContributeWSHub) reapStaleContributorClaims(now time.Time) int {
	if h == nil {
		return 0
	}
	ledger := h.claimsLedger()
	grace := h.claimLivenessGrace()
	if ledger == nil || grace <= 0 {
		h.forgetAbsentClaimsExcept(nil)
		return 0
	}

	keep := make(map[string]bool)
	released := 0
	for _, c := range ledger.List() {
		if !claimLivenessReapable(c) || h.claimHolderLive(c) {
			continue
		}
		key := claimAbsenceKey(c)
		keep[key] = true
		if now.Sub(h.absentSince(key, c, now)) < grace {
			continue
		}
		// Re-check liveness immediately before releasing: a relay that
		// reconnected during this tick must not lose the claim.
		if h.claimHolderLive(c) {
			continue
		}
		// Mirror the disconnect path's lease bookkeeping: the lease stays
		// resumable, but it no longer advertises a claim the ledger dropped.
		h.clearLeaseClaimsForKey(c.HolderID, c.Key())
		if h.releaseClaimForLeaseRevision(c.HolderID, c.Key(), claimReleaseReasonHolderGone, &c) == 0 {
			// Renewed or replaced between the observation and the release, or
			// kept for a covering PR: nothing was freed. The next tick observes
			// the current revision afresh.
			continue
		}
		released++
		h.logger.Info("[claims] stale contributor claim released: holder has no live connection",
			"issue", c.Key(), "holder", c.Holder, "holder_id", c.HolderID, "grace", grace.String())
		delete(keep, key)
	}
	h.forgetAbsentClaimsExcept(keep)
	return released
}
