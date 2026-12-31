package dashboard

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/review"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// A head whose review asked for changes asks nobody (hivecommons/hive#28794).

// fixOwedRow is hivecommons/hive#28693 as the board had it: an outside
// contributor's head, green, still parked at the decision stage, with a control
// to press. verdicts are its security and correctness perspectives.
func fixOwedRow(state string, security, correctness string) StageTrackerItem {
	it := consistencyPR(trackerNumberNeedsDecision, "passing", state)
	it.Reason, it.NeedsHuman, it.WaitingOnYou, it.WaitKind = "re-review-requested:sam", true, true, waitKindOther
	it.Labels = []string{askpolicy.LabelPRDecision}
	it.HumanGate = &StageTrackerHumanGate{Reasons: []string{gateReasonDecision}}
	it.DecisionNeeded = &StageTrackerDecision{Question: "Approve?", Options: []StageTrackerDecisionOption{decisionOption(decisionActionApprove, "Approve", true, "")}}
	it.ReviewActivity.Perspectives = []StageTrackerPerspective{{Name: reviewPerspectiveSecurity, Verdict: security}, {Name: "correctness", Verdict: correctness}}
	it.ReviewActivity.PerspectivesDone, it.ReviewActivity.PerspectivesTotal = 2, 2
	return it
}

// boardAndEndpoint resolves one row and asks the decision endpoint about it.
func boardAndEndpoint(it StageTrackerItem) (StageTrackerResponse, bool) {
	s := &Server{deps: &Dependencies{Config: testConfigForAskPolicy()}}
	resp := StageTrackerResponse{Items: []StageTrackerItem{it}}
	s.stageTrackerApplyConsistency(&resp)
	s.stageTrackerCacheMu.Lock()
	s.stageTrackerCache.items = resp.Items
	s.stageTrackerCacheMu.Unlock()
	_, refused := s.delegatedDecideRefusal(it.Repo, it.Number, it.Kind)
	return resp, refused
}

func wantFixOwed(t *testing.T, it StageTrackerItem) {
	t.Helper()
	resp, refused := boardAndEndpoint(it)
	row := resp.Items[0].Simple
	if row.Stage != simpleStagePR || row.Fact != simpleFactFixOwed {
		t.Errorf("row = %q · %q, want PR in progress · fix owed", row.Stage, row.Fact)
	}
	if row.NeedsDecision || row.Approve != "" || row.SendBack || row.Security || len(row.Actions) != 0 || row.Surface == nil || len(row.Surface.Buttons) != 0 {
		t.Errorf("the row still offers a decision: %+v (surface %+v)", *row, row.Surface)
	}
	if row.Outcome == nil || row.Outcome.State != string(askpolicy.StateMoving) || !strings.Contains(row.Outcome.Line, "asked the author") {
		t.Errorf("outcome = %+v, want it moving and naming who owes the fix", row.Outcome)
	}
	if resp.Items[0].WaitingOnYou || resp.YourTurn == nil || resp.YourTurn.Count != 0 {
		t.Errorf("your turn = %+v, waiting on you = %v; want it left out", resp.YourTurn, resp.Items[0].WaitingOnYou)
	}
	if !refused {
		t.Error("the decision endpoint still takes a decision the board does not ask for")
	}
}

func wantAsk(t *testing.T, it StageTrackerItem, kind askpolicy.AskKind) {
	t.Helper()
	resp, refused := boardAndEndpoint(it)
	row := resp.Items[0].Simple
	if !row.NeedsDecision || row.Approve == "" || row.Stage != simpleStageReview || row.Fact != simpleFactPassed || row.Outcome == nil || row.Outcome.Ask != string(kind) {
		t.Errorf("row = %+v (outcome %+v), want it to ask %q at Review · passed", *row, row.Outcome, kind)
	}
	if resp.YourTurn == nil || resp.YourTurn.Count != 1 {
		t.Errorf("your turn = %+v, want the row counted", resp.YourTurn)
	}
	if refused {
		t.Error("the decision endpoint refuses what the board asks")
	}
}

func TestFixOwedAsksNobody(t *testing.T) {
	hiveReview := fixOwedRow(reviewStateChangesRequested, reviewVerdictRequiresHuman, reviewStateChangesRequested)
	person := fixOwedRow(reviewStateHumanDecision, reviewVerdictRequiresHuman, "approve")
	person.ChangesRequestedBy, person.changeRequestCommitKnown = []string{"sam"}, true
	flagged := fixOwedRow(reviewStateChangesRequested, "approve", reviewStateChangesRequested)
	flagged.SentinelAlert = true
	bothOlder := fixOwedRow(reviewStateChangesRequested, reviewVerdictRequiresHuman, reviewStateChangesRequested)
	bothOlder.ChangesRequestedBy, bothOlder.changesRequestedOnOlderCommit = []string{"sam"}, true
	for name, it := range map[string]StageTrackerItem{
		"the hive's review asked, a security question beside it":            hiveReview,
		"a person requested changes while a trust question was open":        person,
		"a security flag stands":                                            flagged,
		"the hive's review asked, a person's request is answered by a push": bothOlder,
	} {
		t.Run(name, func(t *testing.T) { wantFixOwed(t, it) })
	}
	resp, _ := boardAndEndpoint(bothOlder)
	if owed := resp.Items[0].Simple.Owed; !strings.Contains(owed, "by the review") {
		t.Errorf("owed = %q, want the review named, not the person already answered", owed)
	}
}

// hivecommons/docs#1098: one reviewer asked for a small change, the folded
// verdict approves, and the workflow-file fence parks the head on a person.
// Neither the pull request's row nor its issue's asks, gives a reason to, or
// carries the adjudicator's note.
func TestFixOwedOnALaneParkCoversTheIssueRow(t *testing.T) {
	it := fixOwedRow(reviewStateUnverified, "approve", reviewStateChangesRequested)
	it.Reason = "contributor-lane:workflow-path"
	wantFixOwed(t, it)

	issue := StageTrackerItem{Repo: it.Repo, Number: it.Number + 1, Kind: "issue", Stage: stagelabels.CoveredByPR.Number(),
		LinkedPRs: []StageTrackerLinkedPR{{Number: it.Number, State: "open"}}}
	s := &Server{deps: &Dependencies{Config: testConfigForAskPolicy()}}
	resp := StageTrackerResponse{Items: []StageTrackerItem{it, issue}}
	s.stageTrackerApplyConsistency(&resp)
	s.stageTrackerApplyRecommendations(resp.Items)
	for _, got := range resp.Items {
		row := got.Simple
		if row.Stage != simpleStagePR || row.Fact != simpleFactFixOwed || row.NeedsDecision || row.SendBack || len(row.Surface.Buttons) != 0 {
			t.Errorf("%s row = %+v (surface %+v), want fix owed with nothing to press", got.Kind, *row, row.Surface)
		}
		if got.Recommendation != nil || got.AdjudicatorSays != "" {
			t.Errorf("%s row carries the adjudicator's note: %q", got.Kind, got.AdjudicatorSays)
		}
	}

	it.ReviewActivity.Perspectives[1].Verdict = "approve"
	if stageTrackerFixOwed(it) {
		t.Error("a review with no change request reads fix owed")
	}
}

// hivecommons/hive#29135: workers could not get CI green and the fence parked
// the head. Red CI is the hive's to clear, never a question.
func TestRedCIAsksNobody(t *testing.T) {
	it := fixOwedRow(reviewStateHumanDecision, reviewVerdictRequiresHuman, "approve")
	it.Reason, it.workerFinding = "contributor-lane:workflow-path", "Workers could not get CI green."
	it.CIActivity.State, it.CIActivity.ChecksFailed, it.CIActivity.ChecksFailing = "failing", 1, []string{"build-and-test"}
	resp, refused := boardAndEndpoint(it)
	if row := resp.Items[0].Simple; row.Stage != simpleStagePR || row.NeedsDecision || len(row.Surface.Buttons) != 0 || !refused {
		t.Errorf("row = %+v (surface %+v, refused %v), want PR in progress with nothing to press", *row, row.Surface, refused)
	}
}

// hivecommons/hive#26111: a worker's note that names its next step is not a
// choice for a person, and the park it left behind is the hive's to clear.
func TestWorkerNoteWithOneNextStepAsksNobody(t *testing.T) {
	note := "A worker says a person has to decide: repeat the comparison?; recommended: yes."
	it := StageTrackerItem{Repo: "acme/api", Number: 26111, Kind: "issue", Stage: stagelabels.Actionable.Number(), Labels: []string{askpolicy.LabelNeedsHuman},
		NeedsHuman: true, workerFinding: note, DecisionNeeded: &StageTrackerDecision{Question: note, BlockerReason: "worker-finding"}}
	resp, _ := boardAndEndpoint(it)
	if row := resp.Items[0].Simple; row.NeedsDecision || len(row.Surface.Buttons) != 0 || row.Outcome.State != string(askpolicy.StateStuck) {
		t.Errorf("row = %+v (outcome %+v), want it stuck with nothing to press", *row, row.Outcome)
	}
}

// A new head goes back to review without a question, and the question returns
// only once that review has passed.
func TestFixOwedQuestionReturnsAfterTheNewHeadPasses(t *testing.T) {
	pushed := fixOwedRow("reviewing", "", "")
	pushed.Stage, pushed.Reason, pushed.Labels, pushed.DecisionNeeded, pushed.HumanGate = trackerNumberReviewPending, "", nil, nil, nil
	pushed.NeedsHuman, pushed.WaitingOnYou, pushed.WaitKind = false, false, ""
	pushed.ReviewActivity.Perspectives, pushed.ReviewActivity.PerspectivesDone = nil, 0
	pushed.ChangesRequestedBy, pushed.changesRequestedOnOlderCommit, pushed.SentinelAlert = []string{"sam"}, true, true
	resp, _ := boardAndEndpoint(pushed)
	if row := resp.Items[0].Simple; row.Stage != simpleStageReview || row.NeedsDecision || resp.YourTurn.Count != 0 {
		t.Fatalf("pushed head = %+v (your turn %+v), want it in Review with no question", *row, resp.YourTurn)
	}

	wantAsk(t, fixOwedRow(reviewStateHumanDecision, reviewVerdictRequiresHuman, "approve"), askpolicy.AskPRSecurity)
	flagged := fixOwedRow(reviewStateApproved, "approve", "approve")
	flagged.SentinelAlert, flagged.Reason = true, "contributor-lane:sentinel-blocked"
	wantAsk(t, flagged, askpolicy.AskPRSecurity)
	outsider := fixOwedRow(reviewStateApproved, "approve", "approve")
	outsider.Reason = "untrusted-author"
	wantAsk(t, outsider, askpolicy.AskPRUntrustedAuthor)
}

// The rows no worker can move keep their own state.
func TestFixOwedLeavesRowsNoWorkerCanMove(t *testing.T) {
	for name, edit := range map[string]func(*StageTrackerItem){
		"a person's hold":       func(it *StageTrackerItem) { it.Labels = []string{askpolicy.LabelNeedsHuman} },
		"a worker's report":     func(it *StageTrackerItem) { it.workerFinding = "it cannot be done" },
		"merged":                func(it *StageTrackerItem) { it.Modifiers = []string{"merged"} },
		"another head's review": func(it *StageTrackerItem) { it.ReviewActivity.Head = "0000000" },
		"another head's request": func(it *StageTrackerItem) {
			it.Reason, it.reasonOnOtherHead, it.ReviewActivity = stagelabels.LaneReasonHumanChangesRequested, true, nil
		},
	} {
		it := fixOwedRow(reviewStateChangesRequested, "approve", reviewStateChangesRequested)
		if !stageTrackerFixOwed(it) {
			t.Fatal("the row under test must owe a fix before the edit")
		}
		edit(&it)
		if stageTrackerFixOwed(it) {
			t.Errorf("%s: the row reads fix owed", name)
		}
	}
}

// The verdict a review records for this mix is what puts the row there: the
// question's own perspective no longer decides for the whole head.
func TestFixOwedFromTheRecordedVerdict(t *testing.T) {
	stored := review.Aggregate{Repo: "acme/api", Number: 7, HeadSHA: consistencyHead, HiveAuthoredKnown: true, Verdict: review.VerdictRequiresHuman, RequiresHuman: true,
		DecisionFinding: "security review withheld approval", Perspectives: map[review.Perspective]review.Verdict{review.PerspectiveSecurity: review.VerdictRequiresHuman, review.PerspectiveCorrectness: review.VerdictChangesRequested}}
	if got := stored.Normalize().Verdict; got != review.VerdictChangesRequested {
		t.Fatalf("recorded verdict reads %q, want changes_requested", got)
	}
	// hivecommons/hive#29029: the request counts when its findings are all low
	// and the question is marked high risk.
	noted := stored
	noted.DecisionRequested, noted.DecisionQuestion, noted.DecisionRiskHigh = true, "Accept this gate change?", true
	noted.Perspectives = map[review.Perspective]review.Verdict{review.PerspectiveSecurity: review.VerdictRequiresHuman, review.PerspectiveDocsCurrency: review.VerdictApprove}
	noted.NotedChangeRequests = []review.Perspective{review.PerspectiveDocsCurrency}
	if got := noted.Normalize(); got.Verdict != review.VerdictChangesRequested || got.DecisionRequested {
		t.Fatalf("noted request reads %+v, want changes_requested with no question", got)
	}
	it := fixOwedRow(reviewStateChangesRequested, reviewVerdictRequiresHuman, reviewStateChangesRequested)
	if stageTrackerHumanNeed(it) == HumanNeedPerson || len(stageTrackerHumanGateReasons(it)) != 0 || simpleReviewAsksPerson(it) {
		t.Error("the gate, the human need or the takeover guard still puts the row on a person")
	}
	items := []StageTrackerItem{it}
	stageTrackerSettleFixOwed(items)
	if items[0].DecisionNeeded != nil {
		t.Errorf("decision = %+v, want none while the fix is owed", items[0].DecisionNeeded)
	}
}
