package prfollowup

import (
	"context"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
)

// hivecommons/hive#23328: the owner-gated base sync never updates a PR an
// open hive adoption copy supersedes; the PR's other follow-up events still
// route.
func TestOwnerGatedBaseSyncSkippedOnSupersededOriginal(t *testing.T) {
	for _, tc := range []struct {
		name        string
		superseded  bool
		wantUpdates int
	}{
		{"superseded by an open adoption copy", true, 0},
		{"no adoption copy", false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			ctx := context.Background()
			now := time.Now()
			dir := t.TempDir()
			record(t, dir, "s1", now)
			r := newFakeResumer("s1")
			pr := redPR()
			pr.FromFork = true
			pr.MaintainerCanModify = true
			pr.BaseSHA = "base-one"
			pr.MergeableState = "behind"
			updater := &fakeBranchUpdater{}
			o := opts(dir)
			o.BaseSyncEnabled = func(string) bool { return true }
			o.BranchUpdater = updater
			o.BaseSyncSuperseded = func(repo string, number int) bool {
				return tc.superseded && repo == pr.Repo && number == pr.Number
			}
			out := Route(ctx, []github.PullRequest{pr}, r, o, now)
			if len(out) == 0 {
				t.Fatal("the PR's follow-up events must still route")
			}
			if len(updater.updates) != tc.wantUpdates {
				t.Fatalf("update-branch calls = %d, want %d", len(updater.updates), tc.wantUpdates)
			}
		})
	}
}
