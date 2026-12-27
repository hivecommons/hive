package dashboard

import (
	"context"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#26669 on 2026-12-24: the simple workflow's loop guard parked
// the pull request, the adjudicator pushed a rebase and cleared the new head 17
// minutes later, and needs-human stayed on. The lift for the hive's own
// needs-human (#25831) reads the stall ledger, and the loop guard never wrote it.
func TestSimpleParkIsInTheLedgerTheAdjudicatorLiftReads(t *testing.T) {
	s := stallFallbackServer(t, &stallFallbackGH{})
	simpleMode(s, true)
	store := stagelabels.NewStore("", nil)
	s.stageStore = store
	it := StageTrackerItem{Kind: "pr", Repo: "myorg/repo1", Number: 7, Head: "401eb890",
		Stage: stagelabels.Fixing.Number(), Reason: "check-failing:unit"}
	key := stagelabels.Key(it.Repo, it.Number)
	store.Observe(key, stagelabels.Fixing, it.Reason)
	parkedAt := time.Now()
	store.SetReworkRequeue(key, stagelabels.ReworkRequeue{Head: it.Head, Count: config.SimpleWorkflowMaxUnmovedTurns, At: parkedAt, PushChecked: true})

	if n := s.applyStallFallbackItems(context.Background(), []StageTrackerItem{it}, store, parkedAt); n != 1 {
		t.Fatalf("parked %d items, want 1", n)
	}
	rec, _ := store.Get(key)
	if rec.StallAction != stagelabels.StallActionNeedsHuman || rec.StallHead != it.Head {
		t.Fatalf("after the loop guard parked the pull request: ledger action = %q head = %q, want %q on %q",
			rec.StallAction, rec.StallHead, stagelabels.StallActionNeedsHuman, it.Head)
	}
	if !rec.StallAt.Equal(parkedAt) || rec.StallReason != simpleUnmovedReason || rec.StallCycles != config.SimpleWorkflowMaxUnmovedTurns {
		t.Fatalf("ledger at = %v reason = %q cycles = %d, want %v, %q and %d",
			rec.StallAt, rec.StallReason, rec.StallCycles, parkedAt, simpleUnmovedReason, config.SimpleWorkflowMaxUnmovedTurns)
	}
	if rec.StallOutcome != clankerLaneOutcomeUnmoved {
		t.Fatalf("ledger outcome = %q, want %q: the loop guard's park records what it asked about", rec.StallOutcome, clankerLaneOutcomeUnmoved)
	}

	// The adjudicator rebased it, cleared the new head and added its label.
	it.Head, it.Reason = "5d454eb4", "label:needs-human"
	it.Labels = []string{"needs-human", "reviewer-passed"}
	it.CIActivity = &StageTrackerActivity{Head: it.Head, State: "passing"}
	if !stallFallbackLiftCandidate(it, rec) {
		t.Fatal("stallFallbackLiftCandidate = false for a cleared pull request the loop guard parked, want true")
	}
	it.Labels = []string{"needs-human"}
	if stallFallbackLiftCandidate(it, rec) {
		t.Fatal("stallFallbackLiftCandidate = true without the adjudicator's reviewer-passed, want false")
	}
}
