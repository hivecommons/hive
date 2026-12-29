package dashboard

import (
	"context"
	"encoding/json"
	"slices"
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
		"a recorded red, no check":    {func(it *StageTrackerItem) { it.ConflictsWithBase, it.Reason = false, "check-failing:unit" }, false},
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
			if tc.offered && (!items[0].RebaseOnly || items[0].CIOnly || !strings.HasPrefix(items[0].Title, rebaseOnlyAsk)) {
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

// parkedQuestion is the question a reviewer left for a person.
const parkedQuestion = "Who signs off on the new scope?"

// parkedRed is a hive pull request that waits on a person's answer to a
// reviewer's question and has a red check on its head.
func parkedRed(edit func(*StageTrackerItem)) StageTrackerItem {
	return simplePR(func(it *StageTrackerItem) {
		it.Title, it.Author, it.AuthorKind = "Fix the thing", hiveReworkBot, authorKindHive
		it.Stage, it.Reason = stagelabels.NeedsDecision.Number(), stagelabels.LaneReasonReviewerQuestion
		it.Labels, it.Modifiers = []string{"needs-human"}, []string{modNeedsHuman}
		it.CIActivity = &StageTrackerActivity{Head: it.Head, State: "failing", ChecksTotal: 2, ChecksFailed: 1, ChecksFailing: []string{"unit"}}
		it.ReviewActivity = &StageTrackerActivity{Head: it.Head, State: reviewStateNotStarted}
		it.HumanGate = &StageTrackerHumanGate{Reasons: []string{gateReasonDecision}}
		it.DecisionNeeded = &StageTrackerDecision{Question: parkedQuestion, Options: []StageTrackerDecisionOption{decisionOption(decisionActionDirection, "Give direction", true, "")}}
		if edit != nil {
			edit(it)
		}
	})
}

// The owner asked why a parked pull request with red CI did not go back to PR
// in progress by itself. It does now, for that job alone.
func TestParkedPullRequestIsOfferedForItsRedChecksAlone(t *testing.T) {
	for name, tc := range map[string]struct {
		edit func(*StageTrackerItem)
		off  bool
		job  string
	}{
		"the hive's own":                {nil, false, parkedFixCI},
		"an owner's":                    {func(it *StageTrackerItem) { it.Author, it.AuthorKind = laneReworkAuthor, "" }, false, parkedFixCI},
		"conflicting too: rebase first": {func(it *StageTrackerItem) { it.ConflictsWithBase = true }, false, parkedFixRebase},
		// A person's alone: no red-check job before the person answers.
		"a security hand-off in the reason": {func(it *StageTrackerItem) {
			it.Reason = "reviewer-verdict:requires_human: security review routed to a person"
		}, false, ""},
		"the security review requires a person": {func(it *StageTrackerItem) {
			it.ReviewActivity.Perspectives = []StageTrackerPerspective{{Name: "correctness", Verdict: "approve"}, {Name: "security", Verdict: "requires_human"}}
		}, false, ""},
		"a security requires-human summary": {func(it *StageTrackerItem) {
			it.DecisionNeeded.Blocker = "security requires human: a person signs off the new egress"
		}, false, ""},
		"a sentinel notice":    {func(it *StageTrackerItem) { it.SentinelAlert, it.SentinelNotice = true, true }, false, parkedFixCI},
		"needs-owner":          {func(it *StageTrackerItem) { it.Labels = append(it.Labels, "needs-owner") }, false, ""},
		"human-only":           {func(it *StageTrackerItem) { it.Labels = append(it.Labels, "human-only") }, false, ""},
		"an owner-only reason": {func(it *StageTrackerItem) { it.Reason = "GITHUB_TOKEN lacks packages:write" }, false, ""},
		"another perspective asks a person": {func(it *StageTrackerItem) {
			it.ReviewActivity.Perspectives = []StageTrackerPerspective{{Name: "correctness", Verdict: "requires_human"}, {Name: "security", Verdict: "approve"}}
		}, false, parkedFixCI},
		"security-routed and conflicting: the rebase as before": {func(it *StageTrackerItem) {
			it.Reason, it.ConflictsWithBase = "reviewer-verdict:requires_human: security review routed to a person", true
		}, false, parkedFixRebase},
		"the setting is off":   {nil, true, ""},
		"green":                {func(it *StageTrackerItem) { it.CIActivity = &StageTrackerActivity{Head: it.Head, State: "passing"} }, false, ""},
		"red on an older head": {func(it *StageTrackerItem) { it.CIActivity.Head = "older" }, false, ""},
		"only an ignorable check": {func(it *StageTrackerItem) {
			it.CIActivity.State, it.CIActivity.ChecksFailing = "unknown", []string{"tide"}
		}, false, ""},
		"a stranger's":                {func(it *StageTrackerItem) { it.Author, it.AuthorKind = "stranger", "" }, false, ""},
		"the red beat the fixer":      {func(it *StageTrackerItem) { it.Reason = stagelabels.LaneReasonFixerExhaustedPrefix + "unit" }, false, ""},
		"the rebase beat the fixer":   {func(it *StageTrackerItem) { it.Reason = stagelabels.LaneReasonRebaseFailedTwice }, false, ""},
		"a fork nobody here can push": {func(it *StageTrackerItem) { it.FromFork = true }, false, ""},
		"a fork-guarded check":        {func(it *StageTrackerItem) { it.Reason = stagelabels.LaneReasonForkGuardPrefix + "unit" }, false, ""},
		"a security alert":            {func(it *StageTrackerItem) { it.SentinelAlert = true }, false, ""},
		"on hold":                     {func(it *StageTrackerItem) { it.Modifiers = append(it.Modifiers, modHold) }, false, ""},
		"adopted":                     {func(it *StageTrackerItem) { it.AdoptedBy = 9 }, false, ""},
		"a draft":                     {func(it *StageTrackerItem) { it.Modifiers = append(it.Modifiers, modDraft) }, false, ""},
	} {
		t.Run(name, func(t *testing.T) {
			s, _ := hiveReworkTestServer(t, nil)
			simpleMode(s, true)
			if tc.off {
				off := false
				s.deps.Config.Hub.SimpleParkedFix = &off
			}
			// The lane reads the published payload, not the build's own fields.
			raw, err := json.Marshal(parkedRed(tc.edit))
			if err != nil {
				t.Fatal(err)
			}
			var it StageTrackerItem
			if err := json.Unmarshal(raw, &it); err != nil {
				t.Fatal(err)
			}
			items, _ := s.authorOwnedReworkLaneItems([]StageTrackerItem{it}, true, "scanner", map[string]bool{}, time.Now())
			if len(items) == 1 != (tc.job != "") {
				t.Fatalf("items = %+v, want job %q", items, tc.job)
			}
			if tc.job == "" {
				return
			}
			got := items[0]
			if got.CIOnly != (tc.job == parkedFixCI) || got.RebaseOnly != (tc.job == parkedFixRebase) || !strings.HasPrefix(got.Title, parkedFixAsk(tc.job)) {
				t.Fatalf("item = %+v, want the %s-only ask in its title", got, tc.job)
			}
			if strings.Contains(got.Title, parkedQuestion) {
				t.Fatalf("the worker was handed the person's question: %q", got.Title)
			}
		})
	}
}

// The row of such a pull request reads PR in progress with the decision
// deferred, asks nobody while a worker can move it, and asks its own question
// again when the head is green, when the setting is off, and when the turns are
// spent. Nothing on the way removes the question or approves anything.
func TestParkedRedRowDefersItsQuestionAndAsksItAgain(t *testing.T) {
	fake := &stallFallbackGH{}
	s := stallFallbackServer(t, fake)
	simpleMode(s, true)
	store := stagelabels.NewStore("", nil)
	s.stageStore = store
	s.deps.OwnerLogin = func(login string) bool { return login == "owner" }
	red := parkedRed(func(it *StageTrackerItem) {
		it.Repo, it.Number, it.Author, it.AuthorKind = "myorg/repo1", 7, "owner", ""
	})
	key := stagelabels.Key(red.Repo, red.Number)
	store.Observe(key, stagelabels.NeedsDecision, red.Reason)
	row := func(it StageTrackerItem) (StageTrackerItem, StageTrackerSimple, []string) {
		items := []StageTrackerItem{it}
		s.stageTrackerApplyWorkerFindings(items, time.Now())
		simple, rules := stageTrackerResolveRow(items[0])
		return items[0], simple, rules
	}
	asks := func(name string, it StageTrackerItem) {
		t.Helper()
		got, simple, _ := row(it)
		// A head that is still red asks from PR in progress, with the red
		// checks named first: never from Review (hivecommons/hive#27321).
		stage := simpleStageReview
		if stageTrackerRedOnHead(got) {
			stage = simpleStagePR
			if !strings.HasPrefix(simple.Why, simpleRedLead) {
				t.Fatalf("%s: why = %q, want the red checks named first", name, simple.Why)
			}
		}
		// A head parked before its review ended asks in the stuck state, at
		// PR in progress (hivecommons/hive#27631).
		if simple.Fact == simpleFactStuck {
			stage = simpleStagePR
		}
		if got.ParkedFix != "" || !simple.NeedsDecision || simple.Stage != stage || !strings.Contains(simple.Why, parkedQuestion) {
			t.Fatalf("%s: parked_fix = %q row = %+v, want %s asking %q", name, got.ParkedFix, simple, stage, parkedQuestion)
		}
		if got.DecisionNeeded == nil || got.DecisionNeeded.Question != parkedQuestion || got.workerFinding != "" {
			t.Fatalf("%s: the row's own question was replaced: %+v / %q", name, got.DecisionNeeded, got.workerFinding)
		}
	}

	got, simple, rules := row(red)
	if got.ParkedFix != parkedFixCI || simple.Stage != simpleStagePR || simple.NeedsDecision || simple.Fact != simpleFactRed+", "+simpleFactDeferred {
		t.Fatalf("parked_fix = %q row = %+v, want PR in progress, red, decision deferred", got.ParkedFix, simple)
	}
	if !strings.Contains(simple.Why, parkedQuestion) || !slices.Contains(rules, conflictRuleDecisionDeferred) {
		t.Fatalf("why = %q rules = %v, want the kept question and %s", simple.Why, rules, conflictRuleDecisionDeferred)
	}
	if got.DecisionNeeded == nil || got.DecisionNeeded.Question != parkedQuestion || !slices.Contains(got.Labels, "needs-human") {
		t.Fatalf("the question or its label was dropped: %+v %v", got.DecisionNeeded, got.Labels)
	}

	asks("green again", parkedRed(func(it *StageTrackerItem) {
		it.Repo, it.Number, it.Author, it.AuthorKind = red.Repo, red.Number, "owner", ""
		it.CIActivity = &StageTrackerActivity{Head: it.Head, State: "passing"}
	}))
	off := false
	s.deps.Config.Hub.SimpleParkedFix = &off
	asks("the setting is off", red)
	s.deps.Config.Hub.SimpleParkedFix = nil
	// A security hand-off keeps asking, red or in conflict; the conflict is
	// still offered, as it was before.
	security := func(it *StageTrackerItem) {
		it.Repo, it.Number, it.Author, it.AuthorKind = red.Repo, red.Number, "owner", ""
		it.ReviewActivity.Perspectives = []StageTrackerPerspective{{Name: "security", Verdict: "requires_human"}}
	}
	asks("a security hand-off, red", parkedRed(security))
	conflicting := parkedRed(func(it *StageTrackerItem) { security(it); it.ConflictsWithBase, it.baseConflict = true, true })
	asks("a security hand-off, conflicting", conflicting)
	if v := s.simpleReworkLaneVerdict(conflicting, s.clankerLaneClaims()); !v.admitted || v.parkedFix != parkedFixRebase {
		t.Fatalf("security hand-off in conflict: verdict = %+v, want the rebase offered as before", v)
	}
	asks("a fork nobody here can push", parkedRed(func(it *StageTrackerItem) {
		it.Repo, it.Number, it.Author, it.AuthorKind, it.FromFork = red.Repo, red.Number, "owner", "", true
	}))
	s.deps.Config.Hub.SimpleParkedFix = nil

	// The loop guard: turns that end without a new commit stop the offer, with
	// no write and no second question.
	turns := func(n int) {
		store.SetReworkRequeue(key, stagelabels.ReworkRequeue{Head: red.Head, Count: n, At: time.Now(), PushChecked: true})
		s.applyStallFallbackItems(context.Background(), []StageTrackerItem{red}, store, time.Now())
	}
	offered := func() bool { return s.simpleReworkLaneVerdict(red, s.clankerLaneClaims()).admitted }
	turns(1)
	if rec, _ := store.Get(key); !offered() || rec.ReworkRequeue.Count != 1 {
		t.Fatalf("after one turn: offered = %v count = %d, want it offered and counted", offered(), rec.ReworkRequeue.Count)
	}
	turns(config.SimpleWorkflowMaxUnmovedTurns)
	if offered() || len(fake.record()) != 0 {
		t.Fatalf("after the last turn: offered = %v writes = %v, want neither", offered(), fake.record())
	}
	asks("the turns are spent", red)
}

// One line per head says what was sent back and what was kept.
func TestParkedFixIsLoggedOncePerHead(t *testing.T) {
	var log parkedFixLog
	if !log.first("o/r#1", "aaa") || log.first("o/r#1", "aaa") || !log.first("o/r#1", "bbb") || !log.first("o/r#2", "bbb") {
		t.Fatal("want one line per pull request head")
	}
	if got := parkedFixKept(StageTrackerItem{Reason: " reviewer-verdict:requires_human "}); got != "reviewer-verdict:requires_human" {
		t.Fatalf("kept = %q, want the recorded park reason", got)
	}
	if got := parkedFixKept(StageTrackerItem{}); got != parkedFixKeptUnnamed {
		t.Fatalf("kept = %q", got)
	}
}
