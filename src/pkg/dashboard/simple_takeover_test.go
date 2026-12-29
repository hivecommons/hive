package dashboard

import (
	"context"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/delegatedecision"
	"github.com/hivecommons/hive/pkg/github/automerge"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// simpleTakeoverServer is a simple-workflow hive with the default takeover limit and
// findingPR on record.
func simpleTakeoverServer(t *testing.T, fake *stallFallbackGH) (*Server, StageTrackerItem, string) {
	t.Helper()
	directionStore(t)
	s := stallFallbackServer(t, fake)
	simpleMode(s, true)
	s.deps.Config.Hub.PRTakeoverLimit = nil
	s.stageStore = stagelabels.NewStore("", nil)
	it := findingPR()
	key := stagelabels.Key(it.Repo, it.Number)
	s.stageStore.ObserveHead(key, it.Head, stagelabels.ReturnedToContributor, it.Reason)
	return s, it, key
}

func spendTurns(s *Server, key, head string, at time.Time) {
	s.stageStore.SetReworkRequeue(key, stagelabels.ReworkRequeue{Head: head, Count: config.SimpleWorkflowMaxUnmovedTurns, At: at, PushChecked: true})
}

// Five workers left the head as it was. The hive used to ask its owner there;
// now the next worker gets it with the count at zero, and only when that round
// is spent too is the owner asked, with how often it was tried.
func TestSpentTurnsGoToAnotherWorkerBeforeTheOwner(t *testing.T) {
	fake := &stallFallbackGH{}
	s, it, key := simpleTakeoverServer(t, fake)
	now := time.Now()
	sweep := func(at time.Time) {
		s.applyStallFallbackItems(context.Background(), []StageTrackerItem{it}, s.stageStore, at)
	}
	spendTurns(s, key, it.Head, now)

	// Until the sweep comes round the row is work in progress and asks nothing.
	items := []StageTrackerItem{it}
	s.stageTrackerApplyWorkerFindings(items, now)
	if row, _ := stageTrackerResolveRow(items[0]); row.NeedsDecision || row.Stage != simpleStagePR || items[0].DecisionNeeded != nil {
		t.Fatalf("row before the takeover = %+v, decision = %+v; want PR in progress and no ask", row, items[0].DecisionNeeded)
	}
	if f := s.stageTrackerPRWaitFacts(it, now); f.noWorker || f.inFlight != simpleHeldTakeover {
		t.Fatalf("wait facts = %+v, want the hive's own step and not a stuck row", f)
	}

	sweep(now)
	rec, _ := s.stageStore.Get(key)
	if v := s.simpleReworkLaneVerdict(it, s.clankerLaneClaims()); !v.admitted || rec.ReworkRequeue.Count != 0 || rec.WorkerTakeover.Count != 1 {
		t.Fatalf("after the first round: verdict = %+v, turns = %d, takeovers = %d; want on offer, 0 and 1", v, rec.ReworkRequeue.Count, rec.WorkerTakeover.Count)
	}
	if got := fake.record(); len(got) != 0 {
		t.Fatalf("forge writes = %v, want none", got)
	}

	spendTurns(s, key, it.Head, now.Add(time.Minute))
	if v := s.simpleReworkLaneVerdict(it, s.clankerLaneClaims()); v.admitted || v.takeover != takeoverNone || !strings.Contains(v.detail, "taken over once already") {
		t.Fatalf("after the second round = %+v, want a question that says a takeover was tried", v)
	}
	sweep(now.Add(2 * time.Minute))
	if got := fake.record(); !slices.Equal(got, []string{"labels", "comment"}) {
		t.Fatalf("forge writes = %v, want the owner asked once", got)
	}

	// A new head has had no takeover.
	it.Head = "def456"
	spendTurns(s, key, it.Head, now.Add(3*time.Minute))
	if v := s.simpleReworkLaneVerdict(it, s.clankerLaneClaims()); v.takeover != takeoverWorkers {
		t.Fatalf("a new head with spent turns = %+v, want another takeover", v)
	}
}

// Which reports another worker may answer, and which stay a person's.
func TestTakeoverStopsWhereAPersonHasToAct(t *testing.T) {
	report := func(outcome string) func(*Server, *StageTrackerItem) {
		return func(s *Server, it *StageTrackerItem) {
			if !s.clankerLaneClaims().recordNoWork(it.Repo, it.Number, clankerLaneNoWork{HeadSHA: it.Head, Outcome: outcome}) {
				panic("record refused")
			}
		}
	}
	fork := func(editable bool) func(*Server, *StageTrackerItem) {
		return func(s *Server, it *StageTrackerItem) {
			report(clankerLaneOutcomeNotWritable)(s, it)
			it.FromFork, it.MaintainerCanModify = true, editable
		}
	}
	unmoved := report(clankerLaneOutcomeUnmoved)
	for _, tc := range []struct {
		name string
		edit func(*Server, *StageTrackerItem)
		want simpleTakeover
	}{
		{"spent turns", unmoved, takeoverWorkers},
		{"nothing I can change, and it still conflicts", report(clankerLaneOutcomeNoWorkNeeded), takeoverWorkers},
		{"cannot push, a branch of the repository", report(clankerLaneOutcomeNotWritable), takeoverWorkers},
		{"cannot push, an editable fork", fork(true), takeoverFork},
		{"cannot push, a locked fork", fork(false), takeoverNone},
		{"cannot push, a fork that changes a workflow", func(s *Server, it *StageTrackerItem) { fork(true)(s, it); it.WorkflowPath = true }, takeoverNone},
		{"cannot push, a fork, and the policy asks first", func(s *Server, it *StageTrackerItem) {
			fork(true)(s, it)
			s.deps.Config.Governor.Labels.Stage.Adoption.MaintainerPolicy = config.AdoptionMaintainerPolicyAsk
		}, takeoverNone},
		{"already done elsewhere", report(clankerLaneOutcomeSuperseded), takeoverNone},
		{"waits on something else", report(clankerLaneOutcomeBlocked), takeoverNone},
		{"nothing I can change under a person's instruction", func(s *Server, it *StageTrackerItem) {
			report(clankerLaneOutcomeNoWorkNeeded)(s, it)
			_ = repoItemDecisionChangeRequests().Record(review.HumanChangeRequest{Repo: it.Repo, Number: it.Number, HeadSHA: it.Head,
				Source: review.HumanChangeRequestSourceDecision, SourceID: 1, Actor: "maintainer", Body: "rename it", RecordedAt: time.Now().Add(-time.Hour)})
		}, takeoverNone},
		{"on hold", func(s *Server, it *StageTrackerItem) { unmoved(s, it); it.OnHold = true }, takeoverNone},
		{"a security alert", func(s *Server, it *StageTrackerItem) { unmoved(s, it); it.SentinelAlert = true }, takeoverNone},
		{"owner only", func(s *Server, it *StageTrackerItem) {
			unmoved(s, it)
			it.Labels = []string{delegatedecision.LabelNeedsOwner}
		}, takeoverNone},
		{"a person's needs-human", func(s *Server, it *StageTrackerItem) { unmoved(s, it); it.Labels = []string{"needs-human"} }, takeoverNone},
		{"the review asks a person", func(s *Server, it *StageTrackerItem) {
			unmoved(s, it)
			it.ReviewActivity = &StageTrackerActivity{Head: it.Head, State: reviewStateHumanDecision}
		}, takeoverNone},
		{"switched off", func(s *Server, it *StageTrackerItem) { unmoved(s, it); s.deps.Config.Hub.PRTakeoverLimit = new(int) }, takeoverNone},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, it, _ := simpleTakeoverServer(t, &stallFallbackGH{})
			tc.edit(s, &it)
			if got := s.simpleTakeoverComing(it, s.clankerLaneClaims()); got != tc.want {
				t.Fatalf("takeover = %d, want %d", got, tc.want)
			}
		})
	}
}

// A worker that reported it cannot push is not the one that takes over
// (hivecommons/hive#28233), also when another report came after its own.
func TestATakeoverIsNotForTheWorkerThatCannotPush(t *testing.T) {
	for _, later := range []string{"", clankerLaneOutcomeUnmoved} {
		s, it, key := simpleTakeoverServer(t, &stallFallbackGH{})
		claims, now := s.clankerLaneClaims(), time.Now()
		claims.recordNoWork(it.Repo, it.Number, clankerLaneNoWork{HeadSHA: it.Head, Outcome: clankerLaneOutcomeNotWritable, Holder: "bob#1"})
		if later != "" {
			claims.recordNoWork(it.Repo, it.Number, clankerLaneNoWork{HeadSHA: it.Head, Outcome: later})
		}
		s.applyStallFallbackItems(context.Background(), []StageTrackerItem{it}, s.stageStore, now)
		if v := s.simpleReworkLaneVerdict(it, claims); !v.admitted {
			t.Fatalf("later report %q: verdict = %+v, want on offer to the others", later, v)
		}
		if s.ownCannotPushRefusal(it.Repo, it.Number, it.Head, "bob") == "" || s.ownCannotPushRefusal(it.Repo, it.Number, it.Head, "alice") != "" {
			t.Fatalf("later report %q: want bob refused and alice not", later)
		}
		// The next round moves nothing either: the owner is asked.
		spendTurns(s, key, it.Head, now.Add(time.Minute))
		if v := s.simpleReworkLaneVerdict(it, claims); v.admitted || v.takeover != takeoverNone {
			t.Fatalf("later report %q: after the second round = %+v, want the question", later, v)
		}
	}
}

// No worker may push to the fork, so the hive asks its adoption engine to open
// its own pull request, and asks the owner only when nothing came of that.
func TestAForkNobodyMayPushToIsTakenOverByTheHive(t *testing.T) {
	fake := &stallFallbackGH{}
	s, it, key := simpleTakeoverServer(t, fake)
	it.FromFork, it.MaintainerCanModify = true, true
	report := clankerLaneNoWork{HeadSHA: it.Head, Outcome: clankerLaneOutcomeNotWritable}
	if !s.clankerLaneClaims().recordNoWork(it.Repo, it.Number, report) {
		t.Fatal("setup: record refused")
	}
	now := time.Now()
	if !s.simpleTakeOver(context.Background(), it, report, takeoverFork, s.stageStore, now) {
		t.Fatal("the takeover was not requested")
	}
	rec, _ := s.stageStore.Get(key)
	if by, _ := rec.AdoptionForced(); by != stagelabels.AdoptForcedByAbandoned || !slices.Equal(fake.record(), []string{"labels"}) {
		t.Fatalf("forced by %q, forge writes = %v; want the hive's own request and its label only", by, fake.record())
	}
	if got := s.simpleTakeoverComing(it, s.clankerLaneClaims()); got != takeoverRunning {
		t.Fatalf("takeover while the engine works = %d, want %d", got, takeoverRunning)
	}
	// The engine tried and opened nothing.
	s.stageStore.ClearAdoptionForced(key)
	if got := s.simpleTakeoverComing(it, s.clankerLaneClaims()); got != takeoverNone {
		t.Fatalf("takeover after a failed one = %d, want the owner asked", got)
	}
	// It opened its copy.
	s.stageStore.MarkAdopted(key, it.Head, 99, now)
	if got := s.simpleTakeoverComing(it, s.clankerLaneClaims()); got != takeoverRunning {
		t.Fatalf("takeover with the copy open = %d, want %d", got, takeoverRunning)
	}
}

// A park from before this rule stands on the very head nobody took over. The
// hive takes its own needs-human off once and offers the head again.
func TestAnOldParkOnTheSameHeadIsTakenOverOnce(t *testing.T) {
	forge := &liftForge{}
	s, _, _ := liftServer(t, forge)
	directionStore(t)
	simpleMode(s, true)
	s.deps.Config.Hub.PRTakeoverLimit = nil
	s.stageStore = stagelabels.NewStore("", nil)
	key := stagelabels.Key("myorg/repo1", 7)
	it := StageTrackerItem{Kind: "pr", Repo: "myorg/repo1", Number: 7, Head: parkedHead, Stage: stagelabels.NeedsDecision.Number(),
		Reason: "label:needs-human", Labels: []string{"needs-human", "stage/085-needs-decision"}, Modifiers: []string{modNeedsHuman}}
	s.stageStore.ObserveHead(key, it.Head, stagelabels.NeedsDecision, it.Reason)
	s.stageStore.NoteStallFallback(key, simpleUnmovedReason, it.Head, stagelabels.StallActionNeedsHuman, clankerLaneOutcomeUnmoved, 5, lift305StallAt)
	setListedPR(s, listedHead(parkedHead, "failure", []string{"unit"}, map[string]string{"unit": "failure"}))
	if !s.clankerLaneClaims().recordNoWork(it.Repo, it.Number, clankerLaneNoWork{HeadSHA: it.Head, Outcome: clankerLaneOutcomeUnmoved, Asked: true}) {
		t.Fatal("setup: record refused")
	}
	for range 2 {
		s.applyStallFallbackItems(context.Background(), []StageTrackerItem{it}, s.stageStore, lift305StallAt.Add(2*time.Hour))
	}
	rec, _ := s.stageStore.Get(key)
	if got := forge.removals(); got != 1 || rec.WorkerTakeover.Count != 1 {
		t.Fatalf("needs-human removals = %d, takeovers = %d; want one of each", got, rec.WorkerTakeover.Count)
	}
	if _, standing := s.clankerLaneClaims().noWorkAtHead(it.Repo, it.Number, it.Head); standing {
		t.Fatal("the answered report still keeps the head off the lanes")
	}
}

// The contributor's relay is offline. The row asks nobody while workers are
// offered the pull request or the engine's own takeover is due.
func TestAnOfflineContributorIsNotTheOwnersQuestion(t *testing.T) {
	now := time.Now()
	offlineRow := func(it StageTrackerItem) StageTrackerItem {
		it.Author, it.AuthorKind = "zed", authorKindClanker
		it.Takeover = &StageTrackerTakeover{GraceElapsed: true}
		it.Adoption = &StageTrackerAdoption{Author: "zed", Due: true}
		it.DecisionNeeded = &StageTrackerDecision{Question: "zed is offline; take the PR over?", Options: []StageTrackerDecisionOption{{Action: decisionActionAdoptNow, Enabled: true}}}
		return it
	}
	strangersFork := func(s *Server, it *StageTrackerItem, key string) {
		it.FromFork, it.MaintainerCanModify = true, true
		it.Adoption.BlockedBy = stagelabels.AdoptBlockedForkRehomeRefused
		s.stageStore.MarkNudged(key, it.Head, 1, false, now.Add(-20*time.Minute))
		s.stageStore.MarkForkRehomeRefused(key, it.Head)
		s.presenceLookup = func(string) (automerge.ContributorPresence, bool) {
			return automerge.ContributorPresence{Registered: true, LastSeen: now.Add(-time.Hour)}, true
		}
	}
	for _, tc := range []struct {
		name string
		at   time.Time
		edit func(*Server, *StageTrackerItem, string)
		asks bool
	}{
		{name: "a branch workers may push to", at: now},
		{name: "an outside fork the hive takes over at its clock", at: now, edit: strangersFork},
		{name: "that takeover is long overdue", at: now.Add(3 * time.Hour), edit: strangersFork, asks: true},
		{name: "a fork that is locked", at: now, asks: true, edit: func(s *Server, it *StageTrackerItem, key string) {
			strangersFork(s, it, key)
			it.MaintainerCanModify = false
		}},
		{name: "a fork the policy asks about", at: now, asks: true, edit: func(s *Server, it *StageTrackerItem, key string) {
			it.FromFork, it.MaintainerCanModify = true, true
			it.Adoption.BlockedBy = stagelabels.AdoptBlockedAuthorMaintainer
		}},
		{name: "a security alert", at: now, asks: true, edit: func(_ *Server, it *StageTrackerItem, _ string) { it.SentinelAlert = true }},
		{name: "switched off", at: now, asks: true, edit: func(s *Server, _ *StageTrackerItem, _ string) { s.deps.Config.Hub.PRTakeoverLimit = new(int) }},
	} {
		t.Run(tc.name, func(t *testing.T) {
			s, base, key := simpleTakeoverServer(t, &stallFallbackGH{})
			it := offlineRow(base)
			if tc.edit != nil {
				tc.edit(s, &it, key)
			}
			items := []StageTrackerItem{it}
			s.stageTrackerCoverAbandoned(items, s.stageStore, tc.at)
			stageTrackerWaitingOnHuman(items)
			row, _ := stageTrackerResolveRow(items[0])
			if asks := items[0].DecisionNeeded != nil; asks != tc.asks || items[0].WaitingOnYou != tc.asks || !tc.asks && (row.NeedsDecision || row.Stage != simpleStagePR) {
				t.Fatalf("asks = %v, waiting on you = %v, row = %+v; want asks = %v", asks, items[0].WaitingOnYou, row, tc.asks)
			}
		})
	}
}
