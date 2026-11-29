package main

import (
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/issuewriting"
)

// issueWritingResolver is the one resolver behind
// issues.write_for_floor_tier, shared by the scheduler (the model list and
// checklist in the filing kicks) and the issue relay (the models marker and
// the missing-parts note), so both see the same model list.
//
//   - The switch is read from the live config on every call, so a dashboard
//     or admin MCP change applies to the next kick and the next request.
//   - The model list is the dashboard's contributor task-run log over the
//     last issuewriting.DefaultWindow, read only while the switch is on, and
//     cached by the resolver, which cleans, ranks and caps it. bootDashboard
//     runs after the scheduler is wired, so the dashboard is resolved per
//     read. Until it exists, or while the log cannot be read, the list is
//     unknown, which the resolver does not cache.
func (b *boot) issueWritingResolver() *issuewriting.Resolver {
	b.issueWritingOnce.Do(func() {
		b.issueWriting = issuewriting.New(issuewriting.Options{
			Config: func() *config.Config { return b.cfg },
			Models: b.contributorModelUse,
		})
	})
	return b.issueWriting
}

// contributorModelUse converts the dashboard's contributor model runs to the
// rows pkg/issuewriting ranks. ok is false when the list cannot be read.
func (b *boot) contributorModelUse() ([]issuewriting.ModelUse, bool) {
	if b.dashSrv == nil {
		return nil, false
	}
	runs, err := b.dashSrv.ContributorModelUse(issuewriting.DefaultWindow, time.Now())
	if err != nil {
		if b.logger != nil {
			b.logger.Warn("issue writing: contributor task-run log unreadable; the model list is unknown", "error", err)
		}
		return nil, false
	}
	out := make([]issuewriting.ModelUse, 0, len(runs))
	for _, r := range runs {
		out = append(out, issuewriting.ModelUse{
			Backend: r.Backend, Model: r.Model, Effort: r.Effort,
			Runs: r.Runs, VerifiedPRShare: r.VerifiedPRShare, FailureRate: r.FailureRate,
		})
	}
	return out, true
}
