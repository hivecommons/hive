package main

import (
	"context"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/escalation"
	"github.com/hivecommons/hive/pkg/github"
)

// trainPR turns pr into a merge train's own pull request.
func trainPR(pr github.PullRequest) github.PullRequest {
	pr.HeadRef = github.TrainPRBranchName("main", pr.Number)
	return pr
}

// A red merge train is the merge engine's to split: the stuck-red sweep kicks
// nobody for it and it is never handed to a person (hivecommons/hive#28351).
func TestRedTrainPullRequestIsNobodysFix(t *testing.T) {
	_, clock := newTestEscalationStore(t)
	cfg := escalationTestConfig()
	cfg.Escalation.Threshold = 2
	actionable := actionableWith(trainPR(redPR("widgets", 7, "hive-agent", "abc")))
	recordRedStaleness(cfg, actionable)
	*clock = clock.Add(escalation.RedPRStaleAfter + time.Minute)

	kicker := &fakeKicker{}
	reapStuckRedPRs(cfg, actionable, map[string]bool{}, kicker, nil, discardLogger())
	if len(kicker.kicks) != 0 {
		t.Fatalf("kicks = %+v, want none for a merge train", kicker.kicks)
	}
	w := &fakeIssueWriter{}
	for _, sha := range []string{"sha-1", "sha-2", "sha-3"} {
		if got := runEscalationSweep(context.Background(), cfg, w, actionableWith(trainPR(redPR("widgets", 7, "hive-agent", sha))), nil, nil, discardLogger()); len(got) != 0 {
			t.Fatalf("head %s: escalated = %v, want none", sha, got)
		}
	}
	if len(w.comments) != 0 || len(w.labels) != 0 {
		t.Fatalf("a merge train was escalated: comments=%v labels=%v", w.comments, w.labels)
	}
}

// ci-failing.json, the list fix agents are kicked with, leaves a train out; a
// fork that only borrows the branch name stays in, and so does a person's
// pull request on a borrowed train branch name of the repository itself.
func TestWriteMergeEligible_LeavesTheTrainOut(t *testing.T) {
	useMemoryFixCIRoutes(t)
	train := github.PullRequest{Number: 300, Repo: "widgets", Author: "hive-agent", HeadSHA: "abc", CIStatus: "failure", FailingChecks: []string{"unit"},
		HeadRef: github.TrainPRBranchName("main", 10)}
	member := train
	member.Number, member.HeadRef = 10, "fix/10"
	fork := train
	fork.Number, fork.FromFork = 11, true
	persons := train
	persons.Number, persons.Author = 12, "octocat"
	failing, _ := sweepFixCILoggedCfg(t, escalationTestConfig(), []github.PullRequest{train, member, fork, persons})
	got := map[int]bool{}
	for _, row := range failing {
		got[row.Number] = true
	}
	if got[300] || !got[10] || !got[11] || !got[12] {
		t.Fatalf("ci-failing rows = %v, want #10, #11 and #12 without the train #300", got)
	}
}
