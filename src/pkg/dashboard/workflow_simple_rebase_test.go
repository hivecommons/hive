package dashboard

import (
	"context"
	"encoding/json"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// parkedConflict is a hive pull request that waits on a decision and conflicts
// with its base.
func parkedConflict(edit func(*StageTrackerItem)) StageTrackerItem {
	return simplePR(func(it *StageTrackerItem) {
		it.Title, it.Author, it.AuthorKind = "Fix the thing", hiveReworkBot, authorKindHive
		it.Stage, it.Reason, it.ConflictsWithBase = stagelabels.NeedsDecision.Number(), "", true
		it.Labels, it.Modifiers = []string{"needs-human"}, []string{modNeedsHuman}
		if edit != nil {
			edit(it)
		}
	})
}

func TestParkedPullRequestIsOfferedForItsConflictAlone(t *testing.T) {
	s, _ := hiveReworkTestServer(t, nil)
	simpleMode(s, true)
	for name, tc := range map[string]struct {
		edit    func(*StageTrackerItem)
		offered bool
	}{
		"the hive's own":              {nil, true},
		"an owner's":                  {func(it *StageTrackerItem) { it.Author, it.AuthorKind = laneReworkAuthor, "" }, true},
		"no conflict":                 {func(it *StageTrackerItem) { it.ConflictsWithBase = false }, false},
		"red, no conflict":            {func(it *StageTrackerItem) { it.ConflictsWithBase, it.Reason = false, "check-failing:unit" }, false},
		"a stranger's":                {func(it *StageTrackerItem) { it.Author, it.AuthorKind = "stranger", "" }, false},
		"a fork nobody here can push": {func(it *StageTrackerItem) { it.FromFork = true }, false},
		"on hold":                     {func(it *StageTrackerItem) { it.Modifiers = append(it.Modifiers, modHold) }, false},
		"the conflict beat the fixer": {func(it *StageTrackerItem) { it.Reason = stagelabels.LaneReasonRebaseFailedTwice }, false},
		"a security alert":            {func(it *StageTrackerItem) { it.SentinelAlert = true }, false},
		"its merge train rebases it":  {func(it *StageTrackerItem) { it.MergeTrain = &StageTrackerMergeTrain{} }, false},
		"a draft":                     {func(it *StageTrackerItem) { it.Modifiers = append(it.Modifiers, modDraft) }, false},
	} {
		t.Run(name, func(t *testing.T) {
			// The lane reads the published payload, not the build's own fields.
			raw, err := json.Marshal(parkedConflict(tc.edit))
			if err != nil {
				t.Fatal(err)
			}
			var it StageTrackerItem
			if err := json.Unmarshal(raw, &it); err != nil {
				t.Fatal(err)
			}
			items, _ := s.authorOwnedReworkLaneItems([]StageTrackerItem{it}, true, "scanner", map[string]bool{}, time.Now())
			if len(items) == 1 != tc.offered {
				t.Fatalf("items = %+v, want offered = %v", items, tc.offered)
			}
			if tc.offered && (!items[0].RebaseOnly || !strings.HasPrefix(items[0].Title, rebaseOnlyAsk)) {
				t.Fatalf("item = %+v, want the rebase-only ask in its title", items[0])
			}
		})
	}
}

// Turns that do not move the conflict end like any others, and the owner is not
// asked a second question over the one the row already asks.
func TestParkedRebaseStopsWhenItsTurnsAreSpent(t *testing.T) {
	fake := &stallFallbackGH{}
	s := stallFallbackServer(t, fake)
	simpleMode(s, true)
	store := stagelabels.NewStore("", nil)
	s.stageStore = store
	it := findingPR()
	it.Stage, it.ConflictsWithBase = stagelabels.NeedsDecision.Number(), true
	it.Labels, it.Author = []string{"needs-human"}, "owner"
	s.deps.OwnerLogin = func(login string) bool { return login == "owner" }
	key := stagelabels.Key(it.Repo, it.Number)
	store.Observe(key, stagelabels.NeedsDecision, "")
	turns := func(n int) {
		store.SetReworkRequeue(key, stagelabels.ReworkRequeue{Head: it.Head, Count: n, At: time.Now(), PushChecked: true})
		s.applyStallFallbackItems(context.Background(), []StageTrackerItem{it}, store, time.Now())
	}
	offered := func() bool { return s.simpleReworkLaneVerdict(it, s.clankerLaneClaims()).admitted }

	turns(1)
	if rec, _ := store.Get(key); !offered() || rec.ReworkRequeue.Count != 1 {
		t.Fatalf("after one turn: offered = %v count = %d, want it offered and counted", offered(), rec.ReworkRequeue.Count)
	}
	turns(config.SimpleWorkflowMaxUnmovedTurns)
	if offered() || len(fake.record()) != 0 {
		t.Fatalf("after the last turn: offered = %v writes = %v, want neither", offered(), fake.record())
	}
	items := []StageTrackerItem{it}
	s.stageTrackerApplyWorkerFindings(items, time.Now())
	if items[0].workerFinding != "" {
		t.Fatalf("the row's own question was replaced by %q", items[0].workerFinding)
	}
}
