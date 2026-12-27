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
	it.Author = "owner"
	s.deps.OwnerLogin = func(login string) bool { return login == "owner" }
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
	it.Labels, it.Modifiers = []string{"needs-human"}, []string{modNeedsHuman}
	sweep()
	if got := fake.record(); offered() || !slices.Equal(got, []string{"labels", "comment"}) {
		t.Fatalf("setup: offered = %v writes = %v, want the head withheld after one ask", offered(), got)
	}

	// The base moves: the same head conflicts now. The record is lifted by the
	// sweep, which is where the row is read, not by the verdict.
	listed.MergeableState, listed.Labels = "dirty", it.Labels
	setListedPR(s, listed)
	it.Reason, it.baseConflict, it.ConflictsWithBase, it.Modifiers = stagelabels.LaneReasonConflicting, true, true, []string{modNeedsHuman, modNeedsRebase}
	sweep()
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

// The lift is for rows the conflict job is offered for. A stranger's parked
// head keeps its spent-turns record when it conflicts, so the CI lane's hold
// on it stands (the review of hivecommons/hive#27387).
func TestSpentRecordStandsForARowTheRebaseIsNotOfferedFor(t *testing.T) {
	fake := &stallFallbackGH{}
	s := stallFallbackServer(t, fake)
	simpleMode(s, true)
	store := stagelabels.NewStore("", nil)
	s.stageStore = store
	it := findingPR()
	it.Reason, it.baseConflict, it.Modifiers = "check-failing:unit", false, nil
	it.Author = "stranger"
	s.deps.OwnerLogin = func(login string) bool { return login == "owner" }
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
	it.Labels, it.Modifiers = []string{"needs-human"}, []string{modNeedsHuman}
	sweep()
	if offered() {
		t.Fatal("setup: the head is withheld after its turns were spent")
	}

	// The same head conflicts now, but nobody here may be handed the rebase.
	listed.MergeableState, listed.Labels = "dirty", it.Labels
	setListedPR(s, listed)
	it.Reason, it.baseConflict, it.ConflictsWithBase, it.Modifiers = stagelabels.LaneReasonConflicting, true, true, []string{modNeedsHuman, modNeedsRebase}
	sweep()
	if offered() {
		t.Fatal("a stranger's parked head: offered = true, want the record to stand")
	}
	repo := s.canonicalLaneRepo(it.Repo)
	if _, standing := s.clankerLaneClaims().noWorkAtHead(repo, it.Number, it.Head); !standing {
		t.Fatal("the spent-turns record was lifted for a row the rebase is never offered for")
	}
	if _, held := s.laneNoWorkWithheld(s.clankerLaneClaims(), repo, it.Number, it.Head, it.Title, it.URL); !held {
		t.Fatal("the CI lane lost its hold on the row")
	}
}
