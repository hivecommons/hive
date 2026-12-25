package dashboard

import (
	"context"
	"path/filepath"
	"slices"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/claims"
)

// hivecommons/forager#441: two relays left no pull request, then an agent
// finished the change, and the hive refused its pull request because an open
// one edited the same files. An hour later the hive asked the owner about the
// two turns from before the change was finished, and its needs-human then
// stopped the agent from opening the pull request.
func TestAFinishedChangeThatWaitsForAPullRequestStartsTheIssueCountOver(t *testing.T) {
	fake := &stallFallbackGH{}
	s, hub, it := issueFindingServer(t, fake)
	const key = "myorg/repo1#7"
	// The ledger is wired before the status update: the update starts the
	// background stall-fallback sweep, and that sweep reads deps.IssueClaims
	// while the test would still be writing it.
	ledger, err := claims.New(filepath.Join(t.TempDir(), "claims.json"), claims.DefaultPolicy(), claims.Hooks{})
	if err != nil {
		t.Fatal(err)
	}
	s.deps.IssueClaims = ledger
	s.UpdateStatus(statusWith(it.Repo, map[string]any{"number": float64(it.Number), "title": "x"}))
	now := time.Now()
	sweep := func() []string {
		s.applyStallFallbackItems(context.Background(), []StageTrackerItem{it}, s.stageStore, now)
		return fake.record()
	}

	hub.simpleBookVanishedTurn(key, now.Add(-50*time.Minute))
	hub.simpleBookVanishedTurn(key, now.Add(-30*time.Minute))
	if !hub.simpleIssueSpent(key, now) {
		t.Fatal("two turns without a pull request must count")
	}
	claimedAt := now.Add(-20 * time.Minute)
	reaperSeedAgentClaim(t, ledger, &claimedAt, it.Number, "scanner")
	if !ledger.NotePRBlocked(it.Repo, it.Number, "scanner", 8) {
		t.Fatal("the claim was not marked as waiting for #8")
	}
	if _, released, err := ledger.Release(it.Repo, it.Number, "scanner", claims.KindAgent, "run ended"); err != nil || !released {
		t.Fatalf("release = %v, %v", released, err)
	}
	if got := sweep(); len(got) != 0 {
		t.Fatalf("writes after an agent finished the change = %v, want none", got)
	}

	// Turns after the finished change count again.
	hub.simpleBookVanishedTurn(key, now.Add(-10*time.Minute))
	if got := sweep(); len(got) != 0 {
		t.Fatalf("writes after one new turn = %v, want none", got)
	}
	hub.simpleBookVanishedTurn(key, now.Add(-5*time.Minute))
	if got := sweep(); !slices.Equal(got, []string{"labels", "comment"}) {
		t.Fatalf("writes after two new turns = %v, want the needs-human label and one comment", got)
	}
}
