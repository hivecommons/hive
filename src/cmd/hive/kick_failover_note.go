package main

import (
	"github.com/hivecommons/hive/pkg/dashboard"
	"github.com/hivecommons/hive/pkg/scheduler"
)

// Kick failover's governor-side decision (hivecommons/hive#29406), extracted
// from runEvalCycle's onFailed callback so the "which delivery failures are a
// lane being down" rule is testable without a live kick pass, the same split
// as the quota hold's gate (#18112).

// kickDeliveryFailoverReason says whether a kick that failed to deliver
// should note a standby kick-failover mark for its lane, and with what
// reason. A healthy-but-occupied lane is NOT down: a shared-pool busy bounce
// and a benign start race (already running, a launch already in progress)
// are retried next cycle and must not fail the lane over — parity, not
// preference, per #29406's non-goals. Every other failure (the native agent
// down — crash-looping, needs-login, stopped — or the send itself failing)
// is a kick whose work dies with it, so it returns the reason to note.
func kickDeliveryFailoverReason(err error) string {
	if err == nil {
		return ""
	}
	if isSharedPoolBusyErr(err) || stoppedAgentStartErrorIsBenign(err) {
		return ""
	}
	return "kick delivery failed: " + err.Error()
}

// kickFailoverNotes is runEvalCycle's per-pass kick-failover bookkeeping
// (#29406): the withheld and undeliverable kicks it notes on the dashboard's
// latch, and the delivered kicks that clear a lane's mark. Kept out of
// main_eval_cycle.go so that file stays under its size ratchet; the rule it
// encodes is below, next to the method that applies it.
type kickFailoverNotes struct {
	dash *dashboard.Server
	// failedThisPass holds the lanes whose kick failed to deliver this
	// pass. A delivered kick clears its lane's failover mark — a delivered
	// kick routes nothing to clankers — but a lane that had one message
	// fail and a later one deliver keeps the mark: the failed message's
	// work died with it. Effects run in message order and a lane's
	// messages are attempted in order, so the failure is always recorded
	// before the delivery that would clear it.
	failedThisPass map[string]bool
}

func newKickFailoverNotes(dash *dashboard.Server) kickFailoverNotes {
	return kickFailoverNotes{dash: dash, failedThisPass: map[string]bool{}}
}

// noteWithheld notes every kick the per-agent quota hold withheld this pass:
// a kick withheld there dies with its work — for a kick-shaped lane (the
// scanner's cadence kick over the actionable band) there are no
// admission-queue rows of the lane's name for the standby path to dispatch,
// so the work would park while clankers of the role sit idle. Each withheld
// kick (lane, issue refs, reason) goes on the dashboard latch: a lane whose
// standby block opted into agents.<lane>.standby.kick_failover has the refs
// matched against the admission queue by the standby dispatch path, the same
// admission ladder deciding what is dispatchable. A delivered kick (the
// quota probe, or a later cycle's kick) clears the lane's mark.
func (n kickFailoverNotes) noteWithheld(msgs []scheduler.KickMessage) {
	for _, msg := range msgs {
		n.dash.NoteKickFailover(msg.Agent, msg.IssueRefs, "kick withheld: provider quota exhausted")
	}
}

// noteDeliveryFailed notes a kick the runtime could not deliver — the native
// agent is down (crash-looping, needs-login, stopped, send failed) — which
// dies with its work, for the standby dispatch path like a withheld kick.
// A healthy-but-occupied lane is NOT down: kickDeliveryFailoverReason keeps
// a shared-pool busy bounce and a benign start race out of here.
func (n kickFailoverNotes) noteDeliveryFailed(msg scheduler.KickMessage, err error) {
	reason := kickDeliveryFailoverReason(err)
	if reason == "" {
		return
	}
	n.failedThisPass[msg.Agent] = true
	n.dash.NoteKickFailover(msg.Agent, msg.IssueRefs, reason)
}

// noteDelivered records that a kick reached its native agent, so its work is
// with the lane and nothing is routed to clankers for it: the lane's
// failover mark is cleared unless another of its messages failed this pass.
func (n kickFailoverNotes) noteDelivered(msg scheduler.KickMessage) {
	if n.failedThisPass[msg.Agent] {
		return
	}
	n.dash.ClearKickFailover(msg.Agent)
}
