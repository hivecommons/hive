package main

import (
	"time"

	"github.com/hivecommons/hive/pkg/classify"
	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/issuetier"
	"github.com/hivecommons/hive/pkg/standby"
)

// issueTierResolver is the one resolver behind issues.write_for_floor_tier,
// shared by the scheduler (the checklist in the filing kicks) and the issue
// relay (the tier marker and the missing-parts note). Both use the same
// data and rules; the kick resolves the filing agent's own lane (its [name]
// tag alone, the subject not being written yet) and the relay the filed
// title and labels, so they agree whenever the issue routes to the filer's
// lane, which is the classifier's first rule for an agent-filed issue.
//
//   - The switch and the lane floors are read from the live config on every
//     call, so a dashboard or admin MCP change applies to the next kick and
//     the next request.
//   - The lane is the classifier's keyword lane, the same routing the
//     scheduler gives the filed issue (an agent's [name] title tag first).
//   - The contributor data is the dashboard's task-run log, read only while
//     the switch is on, and cached by the resolver. bootDashboard runs after
//     the scheduler is wired, so the dashboard is resolved per read, and
//     until it exists the answer is "not ready", which the resolver does not
//     cache.
func (b *boot) issueTierResolver() *issuetier.Resolver {
	b.issueTierOnce.Do(func() {
		b.issueTier = issuetier.New(issuetier.Options{
			Config: func() *config.Config { return b.cfg },
			Lane: func(title string, labels []string) string {
				return classify.KeywordLane(github.Issue{Title: title, Labels: labels})
			},
			Observations: func() ([]standby.TierObservation, bool) {
				if b.dashSrv == nil {
					return nil, false
				}
				return b.dashSrv.ContributorTierObservations(standby.DefaultWritingWindow, time.Now()), true
			},
		})
	})
	return b.issueTier
}
