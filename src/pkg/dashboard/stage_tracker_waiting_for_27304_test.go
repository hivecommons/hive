package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/github"
)

// hivecommons/hive#27304: contributor drafts whose issue a merged PR had
// already closed sat in the Simple view as "PR waiting" with nothing to
// press, while the sweep's record said an operator decision was awaited.

// supersededDraft27304 is one of those rows as the tracker built it.
func supersededDraft27304() StageTrackerItem {
	it := consistencyPR(0, "passed", reviewStateNotStarted)
	it.Number, it.Author, it.AuthorKind = 26881, "kellyaa", authorKindHuman
	it.Modifiers = []string{modDraft}
	it.Actor = "maintainer"
	it.Caption = "Superseded by #26995, decide: " + github.SupersessionHeldReason
	it.Superseded = &github.ReviewQueueSuperseded{Reason: github.ReviewQueueSupersededReason, KeepReason: github.SupersessionHeldReason, CloserPR: 26995}
	it.Work = &StageTrackerWork{Idle: "nobody", Review: &StageTrackerWork{}}
	return it
}

func TestSupersededPRAwaitingOperatorAsksOnTheSimpleRow27304(t *testing.T) {
	cases := map[string]func(*StageTrackerItem){
		"draft":            func(*StageTrackerItem) {},
		"ready for review": func(it *StageTrackerItem) { it.Modifiers = nil },
		"draft, red":       func(it *StageTrackerItem) { it.CIActivity = consistencyActivity("failing") },
		"draft, conflicts": func(it *StageTrackerItem) { it.baseConflict = true },
		"draft, fix stage": func(it *StageTrackerItem) { it.Stage = trackerNumberFixing },
		"parked at 085":    func(it *StageTrackerItem) { it.Stage = trackerNumberNeedsDecision },
		"extra files": func(it *StageTrackerItem) {
			it.Superseded.Reason, it.Superseded.ExtraFiles = github.ReviewQueueSupersededExtraFilesReason, []string{"docs/a.md"}
		},
		"no keep reason":    func(it *StageTrackerItem) { it.Superseded.KeepReason, it.Caption = "", "Superseded by #26995, decide" },
		"decision prebuilt": func(it *StageTrackerItem) { it.DecisionNeeded = stageTrackerDecisionNeeded(*it, nil, "") },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			it := supersededDraft27304()
			mutate(&it)
			resp := consistencyApply(it)
			row := resp.Items[0]
			s := row.Simple
			if s == nil || !s.NeedsDecision || s.Marker != "" {
				t.Fatalf("the row asks nobody: %+v", s)
			}
			if !strings.Contains(s.Why, "#26995 merged") || strings.ContainsAny(s.Why, "—@") {
				t.Fatalf("question = %q, want plain words naming #26995", s.Why)
			}
			if len(s.Actions) != 1 || s.Actions[0].ID != decisionActionCloseSuperseded || s.Actions[0].Label != "Close as superseded by #26995" {
				t.Fatalf("lead action = %+v, want Close as superseded by #26995", s.Actions)
			}
			if !row.WaitingOnYou {
				t.Fatal("the row is not in the list of items waiting on the operator")
			}
			d := row.DecisionNeeded
			if !stageTrackerOffersDecision(d) {
				t.Fatalf("decision_needed offers nothing: %+v", d)
			}
			closeOption := decisionOptionByAction(t, d, decisionActionCloseSuperseded)
			if !closeOption.Enabled || closeOption.Lead == (name == "extra files") {
				t.Fatalf("close option = %+v", closeOption)
			}
			if n := resp.Consistency.ByRule[conflictRuleOperatorWaitNoControl]; n != 0 {
				t.Fatalf("%s counted %d, want 0", conflictRuleOperatorWaitNoControl, n)
			}
		})
	}
}

// The decision the tracker build derives for such a row, before the Simple
// state is resolved: it used to be nil.
func TestSupersededPRDecisionLeadsWithTheClose27304(t *testing.T) {
	d := stageTrackerDecisionNeeded(supersededDraft27304(), nil, "")
	if d == nil {
		t.Fatal("decision_needed is nil on a superseded draft the hive leaves to an operator")
	}
	o := decisionOptionByAction(t, d, decisionActionCloseSuperseded)
	if !o.Lead || !o.Enabled || o.Label != "Close as superseded by #26995" || !strings.Contains(o.Consequence, "#26995") {
		t.Fatalf("close option = %+v", o)
	}
	if !strings.Contains(d.Blocker, "hold or exempt label") {
		t.Fatalf("blocker = %q, want the label named as what stops the hive", d.Blocker)
	}
}

// Rows the hive is not waiting for an operator on keep their state.
func TestSupersededPRThatIsNotTheOperatorsStaysQuiet27304(t *testing.T) {
	now := time.Date(2026, 12, 27, 2, 0, 0, 0, time.UTC)
	cases := map[string]func(*StageTrackerItem){
		"grace window running": func(it *StageTrackerItem) { it.Superseded.GraceEndsAt = now.Add(5 * time.Hour) },
		"a bot replaces it":    func(it *StageTrackerItem) { it.Actor = StageActorBot },
		"answer on its way":    func(it *StageTrackerItem) { it.Decided = &StageTrackerDecided{Effect: decidedEffectPending} },
	}
	for name, mutate := range cases {
		t.Run(name, func(t *testing.T) {
			it := supersededDraft27304()
			it.Caption = "Superseded by #26995, decide"
			mutate(&it)
			resp := StageTrackerResponse{Items: []StageTrackerItem{it}, GeneratedAt: now}
			(&Server{}).stageTrackerApplyConsistency(&resp)
			if s := resp.Items[0].Simple; s.NeedsDecision {
				t.Fatalf("the row asks the operator: %+v", s)
			}
			if n := resp.Consistency.ByRule[conflictRuleOperatorWaitNoControl]; n != 0 {
				t.Fatalf("%s counted %d, want 0", conflictRuleOperatorWaitNoControl, n)
			}
			if name == "grace window running" {
				if got, want := resp.Items[0].Work.WaitingFor, "the hive to close it in 5h, unless someone replies on it: #26995 merged and closed its issue"; got != want {
					t.Fatalf("waiting_for = %q, want %q", got, want)
				}
			}
		})
	}
}

// A hold is the person's own answer: the row wears the marker, not the ask.
func TestSupersededPROnHoldWearsTheMarker27304(t *testing.T) {
	it := supersededDraft27304()
	it.Modifiers = append(it.Modifiers, modHold)
	resp := consistencyApply(it)
	if s := resp.Items[0].Simple; s.NeedsDecision || s.Marker != simpleMarkerHold {
		t.Fatalf("held row = %+v, want the hold marker and no ask", s)
	}
	if n := resp.Consistency.ByRule[conflictRuleOperatorWaitNoControl]; n != 0 {
		t.Fatalf("%s counted %d on a held row", conflictRuleOperatorWaitNoControl, n)
	}
}

// The rule: a row that awaits an operator and shows neither the decision nor
// a hold is counted, so the count can be watched at zero.
func TestOperatorWaitWithoutDecisionIsCounted27304(t *testing.T) {
	it := supersededDraft27304()
	bare := StageTrackerSimple{Stage: simpleStagePR, Fact: simpleFactDraft}
	if !stageTrackerOperatorWaitUncontrolled(it, bare) {
		t.Fatal("a superseded draft awaiting an operator with no decision is not counted")
	}
	if stageTrackerOperatorWaitUncontrolled(it, StageTrackerSimple{Stage: simpleStagePR, Marker: simpleMarkerHold}) {
		t.Fatal("a held row is counted")
	}
	asked := StageTrackerSimple{Stage: simpleStageReview, NeedsDecision: true, Actions: stageTrackerSupersededActions(it)}
	if stageTrackerOperatorWaitUncontrolled(it, asked) {
		t.Fatal("a row that asks, with its lead action, is counted")
	}
	if !stageTrackerOperatorWaitUncontrolled(it, StageTrackerSimple{Stage: simpleStageReview, NeedsDecision: true}) {
		t.Fatal("a row that asks with nothing to press is not counted")
	}

	// A row whose caption alone says an operator is awaited, and that no rule
	// turns into an ask, is counted by the build.
	captionOnly := consistencyPR(0, "passed", reviewStateNotStarted)
	captionOnly.Modifiers = []string{modDraft}
	captionOnly.Caption = "Waiting: " + github.SupersessionHeldReason
	captionOnly.Work = &StageTrackerWork{Idle: "nobody", Review: &StageTrackerWork{}}
	resp := consistencyApply(captionOnly)
	if n := resp.Consistency.ByRule[conflictRuleOperatorWaitNoControl]; n != 1 {
		t.Fatalf("%s = %d, want 1: by_rule %v", conflictRuleOperatorWaitNoControl, n, resp.Consistency.ByRule)
	}
}

// "PR waiting" names who or what it waits for.
func TestWaitingPRNamesWhatItWaitsFor27304(t *testing.T) {
	now := time.Date(2026, 12, 27, 2, 0, 0, 0, time.UTC)
	seen := now.Add(-3 * time.Hour)
	adopt := now.Add(90 * time.Minute)
	draft := func(number int, author, kind string) StageTrackerItem {
		it := consistencyPR(0, "passed", reviewStateNotStarted)
		it.Number, it.Author, it.AuthorKind = number, author, kind
		it.Modifiers = []string{modDraft}
		it.Work = &StageTrackerWork{Idle: "nobody", Review: &StageTrackerWork{}}
		return it
	}
	relay := func(number int, state string) StageTrackerItem {
		it := draft(number, "kellyaa", authorKindClanker)
		it.Modifiers = nil
		it.Stage = trackerNumberReturned
		it.Presence = &StageTrackerPresence{Login: "kellyaa", Kind: presenceKindClanker, State: state, Next: presenceNextWait}
		return it
	}
	offline := relay(14, presenceStateOffline)
	offline.Presence.Login, offline.Presence.LastSeen = "Danathar", &seen
	offline.Presence.Next, offline.Presence.AdoptAt = presenceNextAdopt, &adopt
	working := relay(15, presenceStateOnline)
	working.Work = &StageTrackerWork{Active: true, Kind: workKindClanker, Login: "kellyaa", Review: &StageTrackerWork{}}
	plain := draft(16, "sam", authorKindHuman)
	plain.Modifiers = nil
	plain.Stage = trackerNumberFixing

	resp := StageTrackerResponse{GeneratedAt: now, Items: []StageTrackerItem{
		draft(10, "sam", authorKindHuman),
		relay(11, presenceStateOnline), relay(12, presenceStateOnline), relay(13, presenceStateOnline),
		offline, working,
		draft(17, "dependabot[bot]", ""),
		draft(18, "", authorKindHive),
		plain,
	}}
	(&Server{}).stageTrackerApplyConsistency(&resp)
	want := map[int]string{
		10: "the author (sam) to mark this draft ready for review",
		11: "kellyaa's relay (online, 2 other pull requests also wait for it)",
		14: "Danathar's relay (offline, last seen 3h ago); the hive takes it over in 1h30m if nothing is pushed",
		15: "",
		17: "dependabot's next run: the hive does not push to a bot's pull request",
		18: "a hive worker to finish this draft and mark it ready for review",
		16: "sam to push",
	}
	for _, it := range resp.Items {
		w, ok := want[it.Number]
		if !ok {
			continue
		}
		if it.Work == nil || it.Work.WaitingFor != w {
			t.Errorf("#%d (%s): waiting_for = %q, want %q", it.Number, it.Simple.Stage, it.Work.WaitingFor, w)
		}
		if strings.ContainsAny(it.Work.WaitingFor, "—@") {
			t.Errorf("#%d: waiting_for %q carries a dash or a mention", it.Number, it.Work.WaitingFor)
		}
	}
}
