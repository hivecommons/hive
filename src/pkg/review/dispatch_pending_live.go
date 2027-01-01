package review

import "time"

// PendingLiveFor reports whether any pending row for this head still means a
// review is in flight under the planner's pending-TTL and redispatch-exhaustion
// rules. PendingSince is deliberately a lifetime record and can outlive the
// work it describes; consumers deciding whether to withhold a head must use
// this live predicate instead.
func (s DispatchState) PendingLiveFor(repo string, number int, headSHA string, pendingTTL time.Duration, now time.Time) bool {
	plan := DispatchPlan{State: s}
	for _, pending := range plan.LiveReviews(pendingTTL, now) {
		if samePRHead(pending.Repo, pending.Number, pending.HeadSHA, repo, number, headSHA) {
			return true
		}
	}
	return false
}
