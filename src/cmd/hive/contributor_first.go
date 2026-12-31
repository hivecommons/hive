package main

import (
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/dashboard"
	"github.com/hivecommons/hive/pkg/governor"
	"github.com/hivecommons/hive/pkg/scheduler"
)

// contributorRoleCoverage is the eval cycle's feed for contributor-first lanes
// (`agents.<name>.contributor_first`): which agent roles a connected
// contributor relay is acting as right now. The governor withholds those
// agents' kicks so the hive's own budget is not spent on work a contributor
// is already covering. Nil — no dashboard, no contribute hub, nobody
// connected — means nobody is covering anything, which the governor treats
// as "kick as usual".
func contributorRoleCoverage(dashSrv *dashboard.Server, now time.Time) map[string]governor.ContributorCoverage {
	if dashSrv == nil {
		return nil
	}
	return dashSrv.ContributorRoleCoverage(now)
}

// paceOffloadRoster is the eval cycle's feed for the budget pace offload
// policy (#24945): every connected contributor relay the governor may hand a
// hive agent role to. Nil without a dashboard.
func paceOffloadRoster(dashSrv *dashboard.Server, now time.Time) []governor.PaceContributor {
	if dashSrv == nil {
		return nil
	}
	return dashSrv.PaceOffloadRoster(now)
}

// adjudicatorLaneWaiting is the eval cycle's feed for the in-pod
// adjudicator's self-tuning cadence (#28822): how many rows await each
// enabled agent that works the adjudication lane, read the same way a kick's
// work list is built. Agents whose kick does not route to the lane (nil from
// ReviewerLaneQueuedWork) and agents with nothing waiting are left out, so
// an empty map means "nothing waits" and the cadence runs as configured.
func adjudicatorLaneWaiting(cfg *config.Config, sched *scheduler.Scheduler) map[string]int {
	if cfg == nil || sched == nil {
		return nil
	}
	waiting := make(map[string]int)
	for name := range cfg.EnabledAgents() {
		if n := sched.ReviewerLaneQueuedWork(name); n != nil && *n > 0 {
			waiting[name] = *n
		}
	}
	return waiting
}
