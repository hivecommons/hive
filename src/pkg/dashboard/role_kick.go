package dashboard

import (
	"time"
)

// A manual kick of an agent also makes the role's next Clanker turn due
// (hivecommons/hive#28317). The kick itself reaches only the hive's own agent of
// that name. A Clanker that runs the role is paced from the turn ledger, so
// the kick is noted there and the cadence decision reads it: the next ask of
// a scheduled run or a lane worker is allowed instead of being told to wait.
//
// A kick replaces only the cadence's own wait or pause. Drain mode is decided
// before the cadence, and an operator's pause of the agent refuses the kick
// itself, so both still win.

// roleKickPendingFor is how long a kick nobody picked up keeps the role due.
// A scheduled run asks every few minutes, so an older kick belongs to a role
// nothing is running and must not start a turn hours later.
const roleKickPendingFor = time.Hour

// noteKick records that an operator kicked role at now. A turn that was
// already beginning when the kick arrived does not answer it: start and
// reportStarted keep a kick whose time is after the turn's own start, so an
// ask that was allowed before the kick cannot lose it.
func (st *roleTurnStore) noteKick(role string, now time.Time) {
	if st == nil || role == "" {
		return
	}
	st.mu.Lock()
	defer st.mu.Unlock()
	rec := st.records[role]
	rec.Role, rec.KickedAt, rec.KickUsedByRelay = role, now, false
	st.records[role] = rec
	st.persistLocked()
}

// roleKickPending reports whether last carries a kick no turn has answered.
func roleKickPending(last roleTurnRecord, now time.Time) bool {
	return !last.KickedAt.IsZero() && now.Sub(last.KickedAt) < roleKickPendingFor
}

// allowKicked turns the governor's own wait or pause into "due" while a kick
// is pending. Any other refusal, and a pause by an operator, stands.
func (info roleCadenceInfo) allowKicked(last roleTurnRecord, now time.Time) roleCadenceInfo {
	if info.Due || info.Source == roleCadenceSourceAgentPaused || !roleKickPending(last, now) {
		return info
	}
	if info.Refusal != refusalGovernorCadence && info.Refusal != refusalGovernorPaused {
		return info
	}
	info.Due, info.Refusal, info.NextAllowedAt = true, "", ""
	info.KickedAt = last.KickedAt.UTC().Format(time.RFC3339)
	info.Reason = "an operator kicked the agent at " + info.KickedAt + ", so its next turn is due now"
	return info
}

// noteClankerKick records a delivered kick for the Clankers of the role. A
// role with no queue-effect class is not paced and needs no record.
func (s *Server) noteClankerKick(name string) {
	if s == nil || s.deps == nil {
		return
	}
	role := normalizeAgentRole(name)
	if !roleTurnTracked(s.laneConfig(), role) {
		return
	}
	s.roleTurns().noteKick(role, time.Now().UTC())
}
