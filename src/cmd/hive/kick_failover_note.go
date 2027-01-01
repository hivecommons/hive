package main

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
