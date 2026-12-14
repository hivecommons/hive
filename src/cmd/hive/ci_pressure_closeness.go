package main

import (
	"github.com/hivecommons/hive/pkg/cipressure"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/redmain"
)

// publishCIPressureCloseness publishes what this cycle knows about how close
// each open PR is to merging, so the fix queue and the push watcher rank
// saturated work by it (hivecommons/hive#22651). It makes no API call: the
// review decision, the failing required checks and the mergeability come from
// the enumeration's own enrichment, fix-main from the red-main facts and
// carried from the stack consolidation index. One snapshot per cycle is also
// what drops the PRs that closed or left the enumeration.
func publishCIPressureCloseness(actionable *github.ActionableResult, org string, carried func(repo string, number int) bool) {
	if actionable == nil {
		return
	}
	entries := make([]cipressure.Entry, 0, len(actionable.PRs.Items)+len(actionable.PRs.Held))
	for _, prs := range [][]github.PullRequest{actionable.PRs.Items, actionable.PRs.Held} {
		for _, pr := range prs {
			repo := github.ReviewQueueFullRepo(pr.Repo, org)
			e := cipressure.Entry{Repo: repo, Number: pr.Number, Branch: pr.HeadRef}
			e.Closeness = closenessFromPullRequest(pr, actionable.RedMain[repo])
			if carried != nil {
				e.Carried = carried(repo, pr.Number)
			}
			entries = append(entries, e)
		}
	}
	cipressure.DefaultBook.Replace(entries)
}

// closenessFromPullRequest reads the closeness tiers one enriched PR carries:
// approved when GitHub's aggregate review decision is APPROVED (so no
// outstanding changes request), the red checks when the required set is known
// (every failing check otherwise), and the queue front when nothing is left
// but the queue: approved, every required check passed and mergeable. A red
// default branch's fix PR is fix-main (#22656).
func closenessFromPullRequest(pr github.PullRequest, redMain *redmain.Fact) cipressure.Closeness {
	var c cipressure.Closeness
	c.RedChecks = len(pr.FailingChecks)
	if p := pr.Protection; p != nil {
		c.Approved = p.ReviewDecision == github.ReviewDecisionApproved
		if p.RequiredChecksKnown {
			c.RedChecks = len(p.FailingRequiredChecks)
		}
		c.QueueFront = c.Approved && p.RequiredChecksPassed && pr.Mergeable == github.MergeableYes
	}
	c.FixMain = redMain.IsFixPR(pr.Number)
	return c
}
