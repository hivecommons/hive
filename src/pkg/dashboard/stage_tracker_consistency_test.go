package dashboard

import (
	"fmt"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/delegatedecision"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

const consistencyHead = "aaa1111"

func consistencyActivity(state string) *StageTrackerActivity {
	return &StageTrackerActivity{Head: consistencyHead, State: state}
}

func consistencyPR(stage int, ci, review string) StageTrackerItem {
	return StageTrackerItem{Repo: "acme/api", Number: 7, Kind: "pr", Stage: stage, Head: consistencyHead,
		CIActivity: consistencyActivity(ci), ReviewActivity: consistencyActivity(review)}
}

var simpleStages = []string{simpleStageOpen, simpleStageActionable, simpleStageClaimed, simpleStagePR, simpleStageCI, simpleStageReview, simpleStageMerge}

// consistencyInvariants are the promises every resolved row keeps.
func consistencyInvariants(t *testing.T, name string, it StageTrackerItem) {
	t.Helper()
	s := it.Simple
	if s == nil || !slices.Contains(simpleStages, s.Stage) {
		t.Fatalf("%s: resolved to %+v, want one of the seven columns", name, s)
	}
	// A red head no worker is offered again asks at PR in progress, with the
	// red checks named: it never reads Review while CI is red
	// (hivecommons/hive#27321).
	redAsk := s.Stage == simpleStagePR && stageTrackerRedOnHead(it) && strings.HasPrefix(s.wholeWhy(), simpleRedLead)
	// A conflicting head parked on a person asks there too, and offers no
	// merge (hivecommons/hive#27631).
	redAsk = redAsk || s.Stage == simpleStagePR && s.Fact == simpleFactStuck
	if s.NeedsDecision && !redAsk && (s.Stage == simpleStagePR || s.Stage == simpleStageClaimed && s.nextStep == nil || s.Marker != "") {
		t.Fatalf("%s: a decision is asked while a worker or a hold has the item: %+v", name, *s)
	}
	if s.Marker == simpleMarkerBlocked && s.Stage == simpleStageMerge {
		t.Fatalf("%s: blocked and in the merge queue at once: %+v", name, *s)
	}
	// A head that cannot merge offers no approval; its other options stay
	// (hivecommons/hive#27631).
	unmergeable := it.Kind == "pr" && (s.Fact == simpleFactStuck || s.Security && s.Fact != simpleFactPassed)
	if s.NeedsDecision && s.PR == 0 && (!stageTrackerOffersDecision(it.DecisionNeeded) || s.Approve == "" && s.nextStep == nil && !unmergeable) {
		t.Fatalf("%s: a decision with no way to give it: %+v, decision %+v", name, *s, it.DecisionNeeded)
	}
	if s.PR == 0 && it.WaitingOnYou != s.NeedsDecision {
		t.Fatalf("%s: waiting_on_you=%v, needs_decision=%v", name, it.WaitingOnYou, s.NeedsDecision)
	}
	if it.Kind == "pr" && it.Stage < stageTrackerHumanGateTerminal && !slices.Contains(it.Modifiers, "merged") && stageTrackerRedOnHead(it) &&
		(s.Stage == simpleStageReview || s.Stage == simpleStageMerge) {
		t.Fatalf("%s: a PR with a red check on its head reads %q · %q, want %q", name, s.Stage, s.Fact, simpleStagePR)
	}
	if it.Kind == "pr" && it.Stage < stageTrackerHumanGateTerminal && !slices.Contains(it.Modifiers, "merged") &&
		(it.baseConflict || slices.Contains(it.Modifiers, modNeedsRebase)) && s.Stage != simpleStagePR &&
		!(it.Stage == trackerNumberNeedsDecision && s.NeedsDecision) {
		t.Fatalf("%s: a PR that conflicts with its base reads %q, want %q", name, s.Stage, simpleStagePR)
	}
}

func consistencyApply(items ...StageTrackerItem) StageTrackerResponse {
	resp := StageTrackerResponse{Items: items}
	(&Server{}).stageTrackerApplyConsistency(&resp)
	return resp
}

func TestStageTrackerResolveRow(t *testing.T) {
	person := &Ownership{YourTurn: true, ReasonCode: "verified_done", Reason: "Hive verified this is done but could not close it"}
	question := "@owner should confirm that the site declines analytics?"
	cases := []struct {
		name     string
		item     StageTrackerItem
		stage    string
		decision bool
		fact     string
		marker   string
		rule     string
	}{
		{name: "CI unknown with every check passed is green, so the review's approval stands",
			item: func() StageTrackerItem {
				it := consistencyPR(50, "unknown", "approved")
				it.CIActivity.ChecksPassed, it.CIActivity.ChecksTotal = 98, 98
				return it
			}(), stage: simpleStageMerge, rule: conflictRuleCIUnknownPassed},
		{name: "needs human with nothing to press gets a decision (hivecommons.github.io#495)",
			item:  StageTrackerItem{Repo: "acme/site", Number: 495, Kind: "issue", NeedsHuman: true, WaitingOnYou: true, WaitKind: waitKindOther, Ownership: person},
			stage: simpleStageOpen, decision: true, rule: conflictRuleNoDecisionControl},
		{name: "needs human while a worker owes the fix",
			item: func() StageTrackerItem {
				it := consistencyPR(70, "passing", "changes_requested")
				it.NeedsHuman, it.WaitingOnYou, it.Ownership, it.CodeActivity = true, true, person, consistencyActivity(codeStateUnassigned)
				return it
			}(), stage: simpleStagePR, fact: simpleFactFixOwed, rule: conflictRuleHumanAndWorker},
		{name: "waiting on you, though ownership says it is not your turn",
			item: func() StageTrackerItem {
				it := consistencyPR(72, "passing", "changes_requested")
				it.WaitingOnYou, it.WaitKind, it.Ownership = true, waitKindReturned, &Ownership{}
				return it
			}(), stage: simpleStagePR, fact: simpleFactFixOwed, rule: conflictRuleNotYourTurn},
		{name: "approved while a fix is owed",
			item: func() StageTrackerItem {
				it := consistencyPR(70, "passing", "approved")
				it.CodeActivity = consistencyActivity(codeStateUnassigned)
				return it
			}(), stage: simpleStagePR, fact: simpleFactFixOwed, rule: conflictRuleApprovedFixOwed},
		{name: "approved with a red check",
			item: consistencyPR(60, "failing", "approved"), stage: simpleStagePR, fact: simpleFactRed, rule: conflictRuleApprovedRed},
		{name: "conflicts with its base and reads Review 5/5 approved (hive#25807)",
			item: func() StageTrackerItem {
				it := consistencyPR(50, "unknown", "approved")
				it.baseConflict, it.NeedsHuman, it.Ownership = true, true, person
				it.MergeBlocker = &StageTrackerMergeBlocker{Kind: mergeBlockerConflict, Text: "conflicts with v6 · rebase it to merge"}
				return it
			}(), stage: simpleStagePR, fact: simpleFactConflicts, rule: conflictRuleConflictInReview},
		{name: "stalled in review stays in review",
			item: func() StageTrackerItem {
				it := consistencyPR(50, "passing", "unassigned")
				it.Modifiers = []string{modStalled}
				return it
			}(), stage: simpleStageReview, rule: conflictRuleStalledInReview},
		{name: "a question for the owner is not a fix owed (hivecommons.github.io#483)",
			item: func() StageTrackerItem {
				it := consistencyPR(70, "passing", "changes_requested")
				it.ReviewActivity.Source, it.ReviewActivity.Blocker = "verified-review-bundle"+reviewSourceAdoptedDecision, question
				it.ReviewActivity.Perspectives = []StageTrackerPerspective{{Name: "security", Verdict: "requires_human"}}
				it.NeedsHuman, it.Ownership, it.AuthorKind, it.CodeActivity = true, person, authorKindClanker, consistencyActivity(codeStateUnassigned)
				it.Decided = &StageTrackerDecided{Action: "let-hive-decide", Verdict: "direction", Rule: delegatedecision.RuleReturnToAuthor, Effect: decidedEffectAdoptable, StageBefore: 85, Stage: 70}
				return it
			}(), stage: simpleStageReview, decision: true, fact: simpleFactPassed, rule: conflictRuleHumanAndWorker},
		{name: "the same question beside a real finding is a fix",
			item: func() StageTrackerItem {
				it := consistencyPR(70, "passing", "changes_requested")
				it.ReviewActivity.Source, it.ReviewActivity.Blocker = "verified-review-bundle"+reviewSourceAdoptedDecision, question
				it.ReviewActivity.Perspectives = []StageTrackerPerspective{{Verdict: "requires_human"}, {Verdict: "changes_requested"}}
				return it
			}(), stage: simpleStagePR, fact: simpleFactFixOwed},
		{name: "a fix the hive gave up on is a person's, not a worker's",
			item: func() StageTrackerItem {
				it := consistencyPR(70, "failing", "changes_requested")
				it.hiveFixStalled, it.hiveFixStalledHead, it.NeedsHuman, it.Ownership = "The fixer ran out of attempts", consistencyHead, true, person
				return it
			}(), stage: simpleStagePR, fact: simpleFactStuck, decision: true, rule: conflictRuleHumanAndWorker},
		{name: "returned to a contributor who went offline",
			item: func() StageTrackerItem {
				it := consistencyPR(72, "passing", "changes_requested")
				it.WaitingOnYou, it.WaitKind, it.DecisionNeeded = true, waitKindReturnedOffline, &StageTrackerDecision{Question: "Adopt it?"}
				return it
			}(), stage: simpleStagePR, decision: true, fact: simpleFactStuck},
		{name: "offline contributor, but the wait is settled another way",
			item: func() StageTrackerItem {
				it := consistencyPR(72, "passing", "changes_requested")
				it.WaitingOnYou, it.WaitKind = true, waitKindReturnedOffline
				return it
			}(), stage: simpleStagePR, fact: simpleFactFixOwed},
		{name: "a bot's dependency dashboard waits on nobody",
			item: StageTrackerItem{Repo: "acme/api", Number: 50, Kind: "issue", Bucket: repoWorkBucketDependencyDashboard, NeedsHuman: true}, stage: simpleStageOpen, rule: conflictRuleNoDecisionControl},
		{name: "in review with a red check and no known required set (hive#25807's shape)",
			item: func() StageTrackerItem {
				it := consistencyPR(50, "unknown", "not_started")
				it.CIActivity.ChecksPassed, it.CIActivity.ChecksTotal, it.CIActivity.ChecksFailed, it.CIActivity.ChecksFailing = 97, 98, 1, []string{"unit"}
				return it
			}(), stage: simpleStagePR, fact: simpleFactRed},
		{name: "a red check the merge policy ignores keeps the review",
			item: func() StageTrackerItem {
				it := consistencyPR(50, "unknown", "not_started")
				it.CIActivity.ChecksPassed, it.CIActivity.ChecksTotal, it.CIActivity.ChecksFailed, it.CIActivity.ChecksFailing = 97, 98, 1, []string{"Playwright"}
				return it
			}(), stage: simpleStageReview},
		{name: "parked on a decision, conflicting and red: no lane offers it, so the owner is asked (hive#26002)",
			item: func() StageTrackerItem {
				it := consistencyPR(85, "failing", "not_started")
				it.baseConflict, it.NeedsHuman, it.Ownership = true, true, person
				it.DecisionNeeded = &StageTrackerDecision{Question: "Who signs off?", Options: []StageTrackerDecisionOption{decisionOption(decisionActionDirection, "Give direction", true, "")}}
				return it
			}(), stage: simpleStagePR, fact: simpleFactStuck, decision: true, rule: conflictRuleConflictInReview},
		{name: "CI running outranks a review", item: consistencyPR(50, "running", "reviewing"), stage: simpleStageCI},
		{name: "an old change request on an approved head is a person's to answer (hive#26167)",
			item: func() StageTrackerItem {
				it := consistencyPR(85, "passing", "approved")
				it.Reason, it.ChangesRequestedBy = "re-review-requested:reviewer", []string{"reviewer"}
				it.MergeBlocker = &StageTrackerMergeBlocker{Kind: mergeBlockerChanges, Text: "held by the change request"}
				return it
			}(), stage: simpleStageReview, decision: true, fact: simpleFactFixPushed, rule: conflictRuleMergeBlocked},
		{name: "an approved head another blocker holds is not in the merge queue",
			item: func() StageTrackerItem {
				it := consistencyPR(80, "passing", "approved")
				it.MergeBlocker = &StageTrackerMergeBlocker{Kind: mergeBlockerBlocked, Text: "held by the blocked label"}
				return it
			}(), stage: simpleStageReview, fact: simpleFactBlocked, marker: simpleMarkerBlocked, rule: conflictRuleMergeBlocked},
		{name: "nor is one on hold",
			item: func() StageTrackerItem {
				it := consistencyPR(80, "passing", "approved")
				it.Modifiers = []string{modHold}
				return it
			}(), stage: simpleStageReview, fact: simpleFactHold, marker: simpleMarkerHold},
		{name: "one still waiting for a base-refresh slot waits in the merge queue",
			item: func() StageTrackerItem {
				it := consistencyPR(50, "passing", "approved")
				it.Reason = baseRefreshSlotsInUse
				return it
			}(), stage: simpleStageMerge, fact: simpleFactTrainSlot},
		{name: "a member of the batch a train pull request is testing says so",
			item: func() StageTrackerItem {
				it := consistencyPR(80, "passing", "approved")
				it.TrainBatch = 91
				return it
			}(), stage: simpleStageMerge, fact: simpleFactTestingInBatch},
		{name: "the batch outranks a slot wait the lane recorded before it",
			item: func() StageTrackerItem {
				it := consistencyPR(80, "passing", "approved")
				it.TrainBatch, it.Reason = 91, baseRefreshSlotsInUse
				return it
			}(), stage: simpleStageMerge, fact: simpleFactTestingInBatch},
		{name: "a batch member on hold is on hold",
			item: func() StageTrackerItem {
				it := consistencyPR(80, "passing", "approved")
				it.TrainBatch, it.Modifiers = 91, []string{modHold}
				return it
			}(), stage: simpleStageReview, fact: simpleFactHold, marker: simpleMarkerHold},
		{name: "a slot wait recorded for an older head says nothing",
			item: func() StageTrackerItem {
				it := consistencyPR(80, "passing", "approved")
				it.Reason, it.reasonOnOtherHead = baseRefreshSlotsInUse, true
				return it
			}(), stage: simpleStageMerge},
		{name: "a hold outranks the decision",
			item: func() StageTrackerItem {
				it := consistencyPR(85, "passing", "human_decision")
				it.Modifiers, it.HumanGate = []string{modHold, modNeedsDecision}, &StageTrackerHumanGate{Reasons: []string{gateReasonReview, gateReasonHold}}
				return it
			}(), stage: simpleStageReview, fact: simpleFactHold, marker: simpleMarkerHold},
		{name: "a claimed issue is the worker's",
			item: StageTrackerItem{Repo: "acme/api", Number: 8, Kind: "issue", Stage: 20, NeedsHuman: true}, stage: simpleStageClaimed, rule: conflictRuleNoDecisionControl},
		{name: "parked on a person before any review began (hive#26343)",
			item: func() StageTrackerItem {
				it := consistencyPR(85, "unknown", reviewStateNotStarted)
				it.HumanGate = &StageTrackerHumanGate{Reasons: []string{gateReasonDecision}}
				return it
			}(), stage: simpleStagePR, decision: true, fact: simpleFactStuck},
		{name: "a PR parked on its own filed-for-help issue names the park on the chevron (hivecommons/hive#26992)",
			item: func() StageTrackerItem {
				it := consistencyPR(85, "passing", reviewStateNotStarted)
				it.FiledForHelp, it.FiledForHelpIssue = "guide", 134
				it.HumanGate = &StageTrackerHumanGate{Reasons: []string{gateReasonDecision}}
				it.DecisionNeeded = &StageTrackerDecision{Question: "guide, which opened this PR, filed #134 without claiming it, so the hive holds this PR for someone else. Let guide work on #134?",
					Options: []StageTrackerDecisionOption{decisionOption(decisionActionReleaseFiledForHelp, "Let guide work on this", true, "")}}
				return it
			}(), stage: simpleStageReview, decision: true, fact: simpleFactFiledForHelp},
		{name: "a review that has not started is still owed when nobody is asked",
			item: consistencyPR(50, "passing", reviewStateNotStarted), stage: simpleStageReview},
		{name: "blocked on another issue",
			item: StageTrackerItem{Repo: "acme/api", Number: 9, Kind: "issue", Stage: 5, Modifiers: []string{modBlocked}, BlockedOn: []string{"acme/api#194"}}, stage: simpleStageOpen, fact: simpleFactBlocked, marker: simpleMarkerBlocked},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			stageTrackerSetNextStep(&tc.item, time.Now(), nextStepClaimStallTest)
			got, rules := stageTrackerResolveRow(tc.item)
			if got.Stage != tc.stage || got.NeedsDecision != tc.decision || got.Fact != tc.fact || got.Marker != tc.marker {
				t.Fatalf("got %+v, want stage %q decision %v fact %q marker %q", got, tc.stage, tc.decision, tc.fact, tc.marker)
			}
			if tc.rule != "" && !slices.Contains(rules, tc.rule) {
				t.Fatalf("rules = %v, want %q named", rules, tc.rule)
			}
			resp := consistencyApply(tc.item)
			consistencyInvariants(t, tc.name, resp.Items[0])
			if tc.rule != "" && resp.Consistency.ByRule[tc.rule] != 1 {
				t.Fatalf("consistency = %+v, want %q counted", resp.Consistency, tc.rule)
			}
			if resp.WaitingOnHuman.Count != len(resp.WaitingOnHuman.Items) || (resp.WaitingOnHuman.Count == 1) != tc.decision {
				t.Fatalf("waiting_on_human = %+v, want the row listed exactly when a decision is owed", resp.WaitingOnHuman)
			}
		})
	}
}

// Every stage, wait kind and finisher the server can send resolves to one
// column and a yes/no decision, whatever CI and the review say.
func TestStageTrackerResolveRowCoversEveryState(t *testing.T) {
	stages := []int{0, stageTrackerHumanGateTerminal}
	for _, d := range stagelabels.Table {
		stages = append(stages, d.Number)
	}
	waits := []string{"", waitKindNeedsDecision, waitKindReadyForHumanMerge, waitKindReturnedOffline, waitKindReturned, waitKindApproveNeeded, waitKindTriage, waitKindOther, waitKindReReview}
	finishers := []string{"", finisherHive, finisherPerson, finisherElsewhere}
	ciStates := []string{"", "passing", "failing", "running", "queued", "missing", "unknown"}
	reviews := append([]string{"", "approved", "changes_requested", "human_decision", "not_requested", "unverified"}, simpleReviewOwed...)
	for _, kind := range []string{"pr", "issue"} {
		for _, stage := range stages {
			for _, wait := range waits {
				for _, finisher := range finishers {
					for _, ci := range ciStates {
						for _, review := range reviews {
							for _, conflict := range []bool{false, true} {
								if conflict && kind == "issue" {
									continue
								}
								it := consistencyPR(stage, ci, review)
								it.Kind, it.baseConflict = kind, conflict
								it.WaitKind, it.WaitingOnYou, it.Finisher, it.NeedsHuman = wait, wait != "", finisher, finisher == finisherPerson
								it.Ownership = &Ownership{YourTurn: finisher == finisherPerson}
								name := fmt.Sprintf("%s stage=%d wait=%q finisher=%q ci=%q review=%q conflict=%v", kind, stage, wait, finisher, ci, review, conflict)
								resp := consistencyApply(it)
								consistencyInvariants(t, name, resp.Items[0])
							}
						}
					}
				}
			}
		}
	}
}

// The rows of the shared gate table keep the same promises.
func TestStageTrackerResolveRowGateFixtures(t *testing.T) {
	for _, tc := range loadGateStateCases(t) {
		items := []StageTrackerItem{tc.Item}
		stageTrackerResolveHumanGates(items, time.Date(2026, 11, 17, 12, 0, 0, 0, time.UTC))
		stageTrackerResolveMergeBlockers(items)
		resp := consistencyApply(items...)
		consistencyInvariants(t, tc.Name, resp.Items[0])
	}
}

func TestStageTrackerIssueRidesItsPR(t *testing.T) {
	ready := consistencyPR(80, "passing", "approved")
	ask := consistencyPR(85, "passing", "human_decision")
	ask.Number, ask.HumanGate = 8, &StageTrackerHumanGate{Reasons: []string{gateReasonReview}}
	issue := StageTrackerItem{Repo: "acme/api", Number: 3, Kind: "issue", Stage: 40, Mirrored: true,
		LinkedPRs: []StageTrackerLinkedPR{{Number: 7, Stage: 80}, {Number: 8, Stage: 85}}}
	second := issue
	second.Number, second.LinkedPRs = 4, []StageTrackerLinkedPR{{Number: 8, Stage: 85, DrawnUnder: 3}}
	resp := consistencyApply(issue, second, ready, ask)
	if s := resp.Items[0].Simple; s.PR != 8 || !s.NeedsDecision || s.Stage != simpleStageReview {
		t.Fatalf("issue = %+v, want the state of the PR that needs a decision", s)
	}
	if s := resp.Items[1].Simple; s.PR != 8 || s.NeedsDecision {
		t.Fatalf("second issue = %+v, want no second ask for a PR drawn under #3", s)
	}
}

// An issue speaks for the pull request drawn on its own row, and never for one
// it is only blocked on.
func TestStageTrackerIssueRidesItsOwnPR(t *testing.T) {
	ci := consistencyPR(50, "running", "reviewing")
	ci.NestedUnder = 3
	review := consistencyPR(50, "passing", "reviewing")
	review.Number, review.NestedUnder = 8, 4
	fixing := consistencyPR(70, "passing", "changes_requested")
	fixing.Number, fixing.NestedUnder = 9, 4
	both := StageTrackerItem{Repo: "acme/api", Number: 3, Kind: "issue", Stage: 40,
		LinkedPRs: []StageTrackerLinkedPR{{Number: 7, Stage: 50, DrawnUnder: 3}, {Number: 8, Stage: 50, DrawnUnder: 4}}}
	blocked := StageTrackerItem{Repo: "acme/api", Number: 5, Kind: "issue", Stage: 5, Modifiers: []string{modBlocked},
		BlockedOnPR: &StageTrackerBlockedOnPR{Repo: "acme/api", Number: 9}, LinkedPRs: []StageTrackerLinkedPR{{Number: 9, Stage: 70, DrawnUnder: 4}}}
	resp := consistencyApply(both, blocked, ci, review, fixing)
	if s := resp.Items[0].Simple; s.PR != 7 || s.Stage != simpleStageCI {
		t.Fatalf("issue = %+v, want its own PR #7 in CI, not #8 drawn under another issue", s)
	}
	if s := resp.Items[1].Simple; s.PR != 0 || s.Stage != simpleStageOpen || s.Marker != simpleMarkerBlocked || s.Why != "Waiting for #9 to be done." || s.Fact != simpleFactBlocked {
		t.Fatalf("blocked issue = %+v, want Open and Blocked, not the stage of the PR it waits for", s)
	}
}

// Issues that share a pull request are drawn as lines under it, so each keeps
// its own question or blocker; an issue alone on its pull request does not.
func TestStageTrackerIssueKeepsItsOwnAskInAGroup(t *testing.T) {
	issue := func(number, pr int) StageTrackerItem {
		return StageTrackerItem{Repo: "acme/api", Number: number, Kind: "issue", Stage: 40, Mirrored: true,
			LinkedPRs: []StageTrackerLinkedPR{{Number: pr, Stage: 80}}}
	}
	first := consistencyPR(80, "passing", "approved")
	alone := first
	alone.Number = 8
	plain, blocked, held, single := issue(3, 7), issue(4, 7), issue(5, 7), issue(6, 8)
	for _, it := range []*StageTrackerItem{&blocked, &single} {
		it.Modifiers = []string{"blocked"}
	}
	held.Hold = &StageTrackerHold{Pill: "waits for the vendor"}
	waits := blocked
	waits.Number, waits.BlockedOnPR = 9, &StageTrackerBlockedOnPR{Repo: "acme/api", Number: 7}
	resp := consistencyApply(plain, blocked, held, single, waits, first, alone)
	for i, want := range []struct {
		marker string
		own    bool
	}{{"", false}, {simpleMarkerBlocked, true}, {simpleMarkerHold, true}, {"", false}, {"", false}} {
		s := resp.Items[i].Simple
		if s.Marker != want.marker || s.Own != want.own || s.PR == 0 {
			t.Errorf("issue #%d = %+v, want marker %q own %v", resp.Items[i].Number, s, want.marker, want.own)
		}
		if s.Stage != resp.Items[5].Simple.Stage {
			t.Errorf("issue #%d is at %q, want its pull request's %q", resp.Items[i].Number, s.Stage, resp.Items[5].Simple.Stage)
		}
	}
}

// A question of the issue's own is on the issue's line and in Your turn, though
// it rides a pull request that asks nothing.
func TestStageTrackerIssueInAGroupWaitsForItsOwnAnswer(t *testing.T) {
	issue := func(number int) StageTrackerItem {
		return StageTrackerItem{Repo: "acme/api", Number: number, Kind: "issue", Stage: 40, Mirrored: true, LinkedPRs: []StageTrackerLinkedPR{{Number: 7, Stage: 80}}}
	}
	asking := issue(4)
	asking.workerFinding = "Which of the two endpoints should go?"
	resp := consistencyApply(issue(3), asking, consistencyPR(80, "passing", "approved"))
	if s := resp.Items[1].Simple; !s.Own || !s.NeedsDecision || s.PR != 7 {
		t.Fatalf("asking issue = %+v, want its own question kept", s)
	}
	if resp.Items[0].WaitingOnYou || !resp.Items[1].WaitingOnYou {
		t.Errorf("waiting = %v, %v; want the asking issue alone", resp.Items[0].WaitingOnYou, resp.Items[1].WaitingOnYou)
	}
	if w := resp.WaitingOnHuman; w.Count != 1 || w.Items[0].Number != 4 {
		t.Errorf("your turn = %+v, want #4", w)
	}
}

// A decision the resolver has to add carries both answers the row offers.
func TestStageTrackerOwedDecisionHasBothAnswers(t *testing.T) {
	d := decisionForOwed(StageTrackerItem{Kind: "issue"}, "why")
	for _, action := range []string{decisionActionApprove, decisionActionDelegate} {
		if !hasAction(d.Options, action) {
			t.Fatalf("options %v lack %q", optionActions(d.Options), action)
		}
	}
	if !strings.Contains(d.Question, "why") {
		t.Fatalf("question = %q", d.Question)
	}
}

// A decision with nothing left to press keeps its question and the option
// that says why it is off.
func TestStageTrackerOwedDecisionKeepsTheQuestionAsked(t *testing.T) {
	asked := &StageTrackerDecision{Question: "Adopt it?", Options: []StageTrackerDecisionOption{decisionOption(decisionActionAdopt, "Adopt now", false, "edits a workflow")}}
	d := decisionForOwed(StageTrackerItem{Kind: "issue", DecisionNeeded: asked}, "why")
	if d.Question != asked.Question || !stageTrackerOffersDecision(d) || !hasAction(d.Options, decisionActionAdopt) {
		t.Fatalf("decision = %+v", d)
	}
	if len(asked.Options) != 1 {
		t.Fatalf("the original decision was changed: %+v", asked)
	}
}

// A held issue keeps who filed it, so the Author filters find it.
func TestHeldIssueKeepsItsAuthor(t *testing.T) {
	issue, ok := frontendIssue(github.HoldItem{Repo: "acme/api", Number: 3, Type: "issue", Author: "reporter", AuthorIsHuman: true})
	if !ok || issue.Author != "reporter" || !issue.AuthorIsHuman {
		t.Fatalf("held issue = %+v, want its reporter kept", issue)
	}
}

// The fifth verdict is on file and approves, and the hive has not folded the
// five into one yet: the row says "Review · passed", never a bare "5/5".
func TestTheLastApprovalReadsReviewPassed(t *testing.T) {
	row := func(verdicts ...string) StageTrackerItem {
		return rowPR("adjudicating", func(it *StageTrackerItem) {
			it.Stage = trackerNumberReviewPending
			a := it.ReviewActivity
			a.PerspectivesTotal, a.PerspectivesDone = 5, len(verdicts)
			for i, v := range verdicts {
				a.Perspectives = append(a.Perspectives, StageTrackerPerspective{Name: string(rune('a' + i)), Verdict: v})
			}
		})
	}
	eachRuleMode(t, "five approvals", row("approve", "approve", "approve", "approve", "approve"), func(s StageTrackerSimple) string {
		if s.Stage != simpleStageReview || s.Fact != simpleFactPassed || s.NeedsDecision {
			return "want Review · passed and no ask"
		}
		if strings.Contains(s.Outcome.Line, "not finished") {
			return "the hover says the review is not finished"
		}
		return ""
	})
	for want, it := range map[string]StageTrackerItem{
		"4/5": row("approve", "approve", "approve", "approve"),
		"5/5": row("approve", "approve", "approve", "approve", reviewStateChangesRequested),
	} {
		eachRuleMode(t, want, it, func(s StageTrackerSimple) string {
			if s.Fact != want {
				return "want the count " + want
			}
			return ""
		})
	}
}
