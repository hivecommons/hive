package review

import "time"

// effectivePendingTTL resolves PendingTTL: zero is the default, negative
// turns expiry off.
func (o DispatchOptions) effectivePendingTTL() time.Duration {
	if o.PendingTTL < 0 {
		return 0
	}
	if o.PendingTTL == 0 {
		return DefaultPendingReviewTTL
	}
	return o.PendingTTL
}

// PendingLiveFor reports whether any pending row for this head still means a
// review is in flight under the planner's pending-TTL and redispatch-exhaustion
// rules. PendingSince is deliberately a lifetime record and can outlive the
// work it describes; consumers deciding whether to withhold a head must use
// this live predicate instead.
func (s DispatchState) PendingLiveFor(repo string, number int, headSHA string, pendingTTL time.Duration, now time.Time, agentBlocked ...func(string) bool) bool {
	plan := DispatchPlan{State: s}
	opts := DispatchOptions{PendingTTL: pendingTTL}
	if len(agentBlocked) > 0 {
		opts.AgentBlocked = agentBlocked[0]
	}
	for _, pending := range plan.inFlight(opts, now) {
		if samePRHead(pending.Repo, pending.Number, pending.HeadSHA, repo, number, headSHA) {
			return true
		}
	}
	return false
}
