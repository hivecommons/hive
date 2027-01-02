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
// should offer its work to standby clankers of the lane's role, and with what
// reason. A healthy-but-occupied lane is NOT down: a shared-pool busy bounce
// and a benign start race (already running, a launch already in progress)
// are expected backpressure retried next cycle (#18544 logs them at INFO for
// exactly that reason) and must not fail the lane over — parity, not
// preference, per #29406's non-goals. Every other failure (the native agent
// down — crash-looping, needs-login, stopped — or the send itself failing)
// is a kick whose work dies with it, so it returns the reason to offer.
func kickDeliveryFailoverReason(err error) string {
	if err == nil {
		return ""
	}
	if isSharedPoolBusyErr(err) || stoppedAgentStartErrorIsBenign(err) {
		return ""
	}
	return "kick delivery failed: " + err.Error()
}

// offerFailedKickWork is the offer half of runEvalCycle's onFailed wiring for
// kick failover (#29406), called by failoverUndeliveredKick once the same
// occupied-lane classification has admitted the kick: one kick the runtime
// could not deliver, its work offered to standby clankers of the lane's role
// instead of dying with the delivery — unless the lane is merely occupied,
// which kickDeliveryFailoverReason keeps out. Gated per lane
// (agents.<lane>.standby.kick_failover) inside the dashboard; a lane without
// the switch is silent.
func offerFailedKickWork(dash *dashboard.Server, msg scheduler.KickMessage, err error) {
	reason := kickDeliveryFailoverReason(err)
	if reason == "" {
		return
	}
	dash.OfferWithheldKickWork(msg.Agent, msg.IssueRefs, reason)
}
