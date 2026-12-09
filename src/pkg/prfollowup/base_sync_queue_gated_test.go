package prfollowup

import (
	"context"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
)

// queueGatedBranchUpdater adds the queue-aware base sync verdict to the
// fake updater (the hive's *github.Client implements the same interface).
type queueGatedBranchUpdater struct {
	*fakeBranchUpdater
	skip bool
}

func (u *queueGatedBranchUpdater) QueueAwareBaseSyncEnforced() bool { return true }

func (u *queueGatedBranchUpdater) ShouldSkipBaseSync(context.Context, github.BaseSyncCandidate) github.BaseSyncDecision {
	return github.BaseSyncDecision{Skip: u.skip, Reason: "base is queue-gated"}
}

// Queue-aware base sync (hivecommons/hive#22646): the owner-gated base sync
// is skipped in enforce on a queue-gated base and still runs otherwise; the
// PR's other follow-up events are unaffected either way.
func TestOwnerGatedBaseSyncSkippedOnQueueGatedBase(t *testing.T) {
	newPR := func() github.PullRequest {
		pr := redPR()
		pr.FromFork = true
		pr.MaintainerCanModify = true
		pr.BaseSHA = "base-one"
		pr.BaseRef = "v5"
		pr.MergeableState = "behind"
		return pr
	}
	for _, tc := range []struct {
		name        string
		skip        bool
		wantUpdates int
	}{
		{"enforce on a queue-gated base skips the sync", true, 0},
		{"shadow or an ungated base still syncs", false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			now := time.Now()
			dir := t.TempDir()
			record(t, dir, "s1", now)
			r := newFakeResumer("s1")
			updater := &fakeBranchUpdater{}
			o := opts(dir)
			o.BaseSyncEnabled = func(string) bool { return true }
			o.BranchUpdater = &queueGatedBranchUpdater{fakeBranchUpdater: updater, skip: tc.skip}
			out := Route(ctx, []github.PullRequest{newPR()}, r, o, now)
			if len(out) == 0 {
				t.Fatal("the PR's follow-up events must still route")
			}
			if len(updater.updates) != tc.wantUpdates {
				t.Fatalf("update-branch calls = %d, want %d", len(updater.updates), tc.wantUpdates)
			}
		})
	}
}
