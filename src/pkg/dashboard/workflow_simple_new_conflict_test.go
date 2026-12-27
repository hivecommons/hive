package dashboard

import (
	"context"
	"slices"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#27289: the worker turns were spent on a red check the base
// caused, then the base moved and the head conflicted. The record of the spent
// turns kept the conflict from every worker.
func TestAConflictAfterTheTurnsWereSpentIsOffered(t *testing.T) {
	fake := &stallFallbackGH{}
	s := stallFallbackServer(t, fake)
	simpleMode(s, true)
	store := stagelabels.NewStore("", nil)
	s.stageStore = store
	it := findingPR()
	it.Reason, it.baseConflict, it.Modifiers = "check-failing:unit", false, nil
	key := stagelabels.Key(it.Repo, it.Number)
	store.Observe(key, stagelabels.ReturnedToContributor, it.Reason)
	sweep := func() {
		s.applyStallFallbackItems(context.Background(), []StageTrackerItem{it}, store, time.Now())
	}
	turns := func(n int) {
		store.SetReworkRequeue(key, stagelabels.ReworkRequeue{Head: it.Head, Count: n, At: time.Now(), PushChecked: true})
		sweep()
	}
	offered := func() bool { return s.simpleReworkLaneVerdict(it, s.clankerLaneClaims()).admitted }
	listed := ghpkg.PullRequest{Repo: it.Repo, Number: it.Number, HeadSHA: it.Head, MergeableState: "clean"}

	setListedPR(s, listed)
	turns(config.SimpleWorkflowMaxUnmovedTurns)
	it.Labels = []string{"needs-human"}
	sweep()
	if got := fake.record(); offered() || !slices.Equal(got, []string{"labels", "comment"}) {
		t.Fatalf("setup: offered = %v writes = %v, want the head withheld after one ask", offered(), got)
	}

	// The base moves: the same head conflicts now.
	listed.MergeableState, listed.Labels = "dirty", it.Labels
	setListedPR(s, listed)
	it.Reason, it.baseConflict, it.ConflictsWithBase, it.Modifiers = stagelabels.LaneReasonConflicting, true, true, []string{modNeedsRebase}
	if !offered() {
		t.Fatal("the head conflicts since its turns were spent: offered = false, want true")
	}

	// The turns on the conflict count, although needs-human is still on.
	turns(1)
	if rec, _ := store.Get(key); !offered() || rec.ReworkRequeue.Count != 1 {
		t.Fatalf("after one turn on the conflict: offered = %v count = %d, want true and 1", offered(), rec.ReworkRequeue.Count)
	}
	turns(config.SimpleWorkflowMaxUnmovedTurns)
	sweep()
	if offered() || len(fake.record()) != 2 {
		t.Fatalf("after the last turn on the conflict: offered = %v writes = %v, want it withheld and nobody asked twice", offered(), fake.record())
	}
}
