package github

import (
	"context"
	"testing"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// projectbluefin/website#1125: the hive adopted a contributor clanker's fork
// PR in place, then promised its own fixer for a maintainer's direction three
// times while the person's-PR push guard refused every fixer push. A
// direction reaches the hive's fixer only when the guard would let it push:
// the PR carries merge-method/merge.
func TestPullRequestDirectionReachesHiveFixerPersonPRGuard(t *testing.T) {
	const guardedPR, exemptPR = 1125, 1126
	labels := []string{PRNeedsDecisionStageLabel, "author/clanker", "contributor-lane:adopted-by-hive"}
	guarded := parkedPR(guardedPR, "clankerdev", labels)
	guarded.HeadRepo, guarded.MaintainerCanModify = "clankerdev/repo", true
	exempt := parkedPR(exemptPR, "clankerdev", append([]string{stagelabels.MergeCommitLabel}, labels...))
	exempt.HeadRepo, exempt.MaintainerCanModify = "clankerdev/repo", true
	c, _ := newUnparkPRClient(t, []unparkWireIssue{guarded, exempt}, nil)
	adoptInPlace(t, guardedPR, liveDecisionHead)
	adoptInPlace(t, exemptPR, liveDecisionHead)
	if !c.PullRequestDirectionReachesHiveFixer(context.Background(), "org/repo", exemptPR) {
		t.Fatal("adopted clanker PR with merge-method/merge: want the hive's fixer")
	}
	if c.PullRequestDirectionReachesHiveFixer(context.Background(), "org/repo", guardedPR) {
		t.Fatal("adopted clanker PR without merge-method/merge: the push guard refuses the hive's fixer, so no fixer")
	}
}
