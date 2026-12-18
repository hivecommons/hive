package main

// Queue-aware base sync (hivecommons/hive#22646): the held-PR mergeability
// refresh is skipped in enforce on a queue-gated base and still runs in
// shadow and on an ungated base.

import (
	"context"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/holdguard"
)

func TestMaintainHeldPRMergeabilityQueueGatedBase(t *testing.T) {
	for _, tc := range []struct {
		name        string
		mode        string
		gated       bool
		wantUpdates int
	}{
		{"enforce on a gated base parks the refresh", config.QueueAwareBaseSyncEnforce, true, 0},
		{"shadow on a gated base still refreshes", config.QueueAwareBaseSyncShadow, true, 1},
		{"enforce on an ungated base still refreshes", config.QueueAwareBaseSyncEnforce, false, 1},
	} {
		t.Run(tc.name, func(t *testing.T) {
			store := newTestHoldGuardStore(t)
			fake := &holdGuardServer{commits: map[int][]map[string]any{
				7: {ghCommit("c1", "strategist-bot", "docs: plan"), ghMergeCommit("c2", "hive-bot", "Merge branch 'main' into feature", "c1", "b1")},
			}}
			client := newHoldGuardClient(t, fake)
			restore := client.InstallQueueGateForTest(tc.mode, tc.gated)
			defer restore()
			cfg := escalationTestConfig()
			if !store.Snapshot("acme/widgets", 7, "c1", []holdguard.Commit{{SHA: "c1", Author: "strategist-bot"}}) {
				t.Fatal("test setup: snapshot must record")
			}
			held := heldPRsActionable(github.PullRequest{Repo: "widgets", Number: 7, HeadSHA: "c1", BaseSHA: "b1", BaseRef: "main", MergeableState: "behind"})
			if got := enforceHoldGuard(context.Background(), cfg, client, client, held, discardLogger()); len(got) != 0 {
				t.Fatalf("the hold guard must not flag the held PR, got %v", got)
			}
			fake.mu.Lock()
			calls := fake.updateBranchCalls[7]
			fake.mu.Unlock()
			if calls != tc.wantUpdates {
				t.Fatalf("update-branch calls for PR 7 = %d, want %d", calls, tc.wantUpdates)
			}
		})
	}
}
