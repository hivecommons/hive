package governor

import (
	"time"
)

// The in-pod adjudicator's cadence follows the items waiting
// (hivecommons/hive#28822), the same signal the worker pool is sized on. A
// scheduled kick that finds nothing to adjudicate is already skipped outright
// (#11046), so an empty lane idles at no cost; what was missing is the other
// direction — a queue that filled between two cadence intervals waited for
// the next one, hours after the oldest item was already over target.

// adjudicatorRekickDelay is how long after one kick the waiting work itself
// makes the cadence due again. Like questionRekickDelay (#7421) it is a floor
// under an early re-kick, not a cadence: a lane that keeps offering work runs
// the adjudicator back to back, but never faster than one turn per delay, and
// the per-kick cap (three rows, scheduler/reviewer_lane.go) still bounds one
// turn. More waiting work never means more rows per kick than that configured
// maximum.
const adjudicatorRekickDelay = 5 * time.Minute

// SetAdjudicatorLaneWaiting replaces the governor's view of how many rows
// await each agent that works the adjudication lane. The runtime feeds it
// once per eval tick from the scheduler's own lane read
// (Scheduler.ReviewerLaneQueuedWork) — the same read a kick's work list is
// built from, so a re-kick and the kick it schedules never disagree about
// whether the lane has work. A nil or empty map means nothing waits, and the
// cadence runs as configured.
func (g *Governor) SetAdjudicatorLaneWaiting(waiting map[string]int) {
	g.mu.Lock()
	defer g.mu.Unlock()
	g.adjudicatorWaiting = waiting
}

// adjudicatorWorkRekickDueLocked reports whether agentName's cadence is due
// because rows are waiting in its adjudication lane, at least
// adjudicatorRekickDelay after its last kick (#28822). Called under g.mu from
// the cadence loop, beside the question re-kick (#7421); every gate that
// precedes that point — a paused cadence, an on-demand agent, an exhausted
// budget, a lane a contributor relay covers — applies to this re-kick too.
func (g *Governor) adjudicatorWorkRekickDueLocked(agentName string, lastKick, now time.Time) bool {
	if g.adjudicatorWaiting == nil || g.adjudicatorWaiting[agentName] <= 0 {
		return false
	}
	if lastKick.IsZero() || now.Sub(lastKick) < adjudicatorRekickDelay {
		return false
	}
	if g.logger != nil {
		g.logger.Info("re-kicking agent early: its adjudication lane has work waiting (#28822)",
			"agent", agentName,
			"waiting", g.adjudicatorWaiting[agentName],
			"since_last_kick", now.Sub(lastKick).Round(time.Second).String())
	}
	return true
}
