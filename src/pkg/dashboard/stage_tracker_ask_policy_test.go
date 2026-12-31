package dashboard

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/review"
	stageengineprstage "github.com/hivecommons/hive/pkg/stageengine/prstage"
)

// What a row reads once the one rule has the last word
// (hivecommons/hive#27691). The derivations upstream of it have their own
// tests, run with the rule off (upstreamOfTheOneRule).

func askedIssueRow(stage string, edit func(*StageTrackerItem)) StageTrackerItem {
	it := StageTrackerItem{Kind: "issue", Repo: "acme/repo", Number: 3,
		Simple: &StageTrackerSimple{Stage: stage, NeedsDecision: true, Approve: decisionActionApprove, Why: "upstream says a person is owed"}}
	if edit != nil {
		edit(&it)
	}
	return it
}

func TestAskFactsOfAnIssueRow(t *testing.T) {
	cases := []struct {
		name  string
		row   StageTrackerItem
		state askpolicy.State
		ask   askpolicy.AskKind
	}{
		{"triage asks", askedIssueRow(simpleStageOpen, func(it *StageTrackerItem) { it.triageWaiting = true }), askpolicy.StateAsks, askpolicy.AskIssueTriage},
		{"the early-stage rule's triage asks", askedIssueRow(simpleStageOpen, func(it *StageTrackerItem) { it.nextStep = &trackerNextStep{Kind: nextStepTriage} }), askpolicy.StateAsks, askpolicy.AskIssueTriage},
		{"offered options ask", askedIssueRow(simpleStageActionable, func(it *StageTrackerItem) { it.Simple.Fact = simpleFactOwnerChooses }), askpolicy.StateAsks, askpolicy.AskIssueChoice},
		{"a recommendation asks", askedIssueRow(simpleStageActionable, func(it *StageTrackerItem) {
			it.DecisionNeeded = &StageTrackerDecision{Question: "The hive recommends closing this. Approve?"}
		}), askpolicy.StateAsks, askpolicy.AskIssueChoice},
		{"a bare park does not ask", askedIssueRow(simpleStageActionable, nil), askpolicy.StateMoving, ""},
		{"a quiet claim is released, not asked about", askedIssueRow(simpleStageClaimed, nil), askpolicy.StateMoving, ""},
		{"a worker's finding does not ask", askedIssueRow(simpleStageOpen, func(it *StageTrackerItem) { it.workerFinding = "nothing is left" }), askpolicy.StateMoving, ""},
		{"only the owner can do it: a plain wait", askedIssueRow(simpleStageOpen, func(it *StageTrackerItem) { it.BlockedOwnerReason = "create the signing certificate" }), askpolicy.StateOwnerWait, ""},
		{"an outside event: an outside wait", askedIssueRow(simpleStageOpen, func(it *StageTrackerItem) { it.BlockedOutsideReason = "the next upstream release" }), askpolicy.StateOutsideWait, ""},
		{"a person's hold", askedIssueRow(simpleStageOpen, func(it *StageTrackerItem) { it.Simple.Marker = simpleMarkerHold }), askpolicy.StateHeld, ""},
		{"a park label nobody proposed anything for reads as a hold", askedIssueRow(simpleStageActionable, func(it *StageTrackerItem) { it.Labels = []string{askpolicy.LabelNeedsHuman} }), askpolicy.StateHeld, ""},
		{"the stuck record", askedIssueRow(simpleStageOpen, func(it *StageTrackerItem) {
			it.Labels, it.workerFinding = []string{askpolicy.LabelNeedsHuman, askpolicy.LabelStuck}, "could not move it"
		}), askpolicy.StateStuck, ""},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			o := askpolicy.Resolve(stageTrackerAskFacts(tc.row), stageTrackerAskTried(tc.row))
			if o.State != tc.state {
				t.Fatalf("state = %q (%s), want %q", o.State, o.Line(), tc.state)
			}
			if tc.ask != "" && (o.Ask == nil || o.Ask.Kind != tc.ask) {
				t.Fatalf("ask = %+v, want %q", o.Ask, tc.ask)
			}
		})
	}
}

// The hand-off record says the park beside it is the hive's: the row moves to
// the adjudicator and does not read as a person's hold.
func TestAskFactsOfAHandedOffPullRequest(t *testing.T) {
	it := StageTrackerItem{Kind: "pr", Repo: "acme/repo", Number: 4, hiveAuthored: true,
		Labels: []string{askpolicy.LabelNeedsHuman, askpolicy.LabelAdjudicating},
		Simple: &StageTrackerSimple{Fact: simpleFactRed, Marker: simpleMarkerHold}}
	o := askpolicy.Resolve(stageTrackerAskFacts(it), stageTrackerAskTried(it))
	if o.State != askpolicy.StateMoving || o.Step == nil || o.Step.Kind != askpolicy.StepEscalate {
		t.Fatalf("a handed-off pull request = %q (%s), want it moving to the adjudicator", o.State, o.Line())
	}

	s := newTestServer()
	s.deps = &Dependencies{Config: testConfigForAskPolicy()}
	resp := &StageTrackerResponse{Items: []StageTrackerItem{it}}
	s.stageTrackerApplyAskPolicy(resp)
	if got := resp.Items[0].Simple.Outcome; got.State != string(askpolicy.StateMoving) {
		t.Fatalf("the adjudicator's own park reads as %q (%s), want %q", got.State, got.Line, askpolicy.StateMoving)
	}
}

// TestRowFollowsTheRule: a row the rule does not let ask loses its pill and
// buttons and says what the hive is doing; one it lets ask keeps them.
func TestRowFollowsTheRule(t *testing.T) {
	claim := askedIssueRow(simpleStageClaimed, nil)
	o := askpolicy.Resolve(stageTrackerAskFacts(claim), nil)
	stageTrackerSetRowFromOutcome(claim.Simple, o)
	if claim.Simple.NeedsDecision || claim.Simple.Approve != "" || !strings.Contains(claim.Simple.Why, "releasing the claim") {
		t.Fatalf("a quiet claim's row = %+v", *claim.Simple)
	}

	triage := askedIssueRow(simpleStageOpen, func(it *StageTrackerItem) { it.triageWaiting = true })
	o = askpolicy.Resolve(stageTrackerAskFacts(triage), nil)
	stageTrackerSetRowFromOutcome(triage.Simple, o)
	if !triage.Simple.NeedsDecision || triage.Simple.Approve != decisionActionApprove || triage.Simple.Why != "upstream says a person is owed" {
		t.Fatalf("a triage row must keep its ask as the resolver made it: %+v", *triage.Simple)
	}

	stuck := askedIssueRow(simpleStageOpen, func(it *StageTrackerItem) {
		it.Labels, it.workerFinding = []string{askpolicy.LabelNeedsHuman, askpolicy.LabelStuck}, "could not move it"
	})
	o = askpolicy.Resolve(stageTrackerAskFacts(stuck), stageTrackerAskTried(stuck))
	stageTrackerSetRowFromOutcome(stuck.Simple, o)
	if stuck.Simple.NeedsDecision || stuck.Simple.Fact != simpleFactStuckHive || !strings.HasPrefix(stuck.Simple.Why, "Stuck: ") {
		t.Fatalf("a stuck row = %+v", *stuck.Simple)
	}

	wait := askedIssueRow(simpleStageOpen, func(it *StageTrackerItem) { it.BlockedOwnerReason = "create the signing certificate" })
	o = askpolicy.Resolve(stageTrackerAskFacts(wait), nil)
	stageTrackerSetRowFromOutcome(wait.Simple, o)
	if wait.Simple.NeedsDecision || wait.Simple.Why != askpolicy.OwnerWaitPrefix+"create the signing certificate" {
		t.Fatalf("a plain wait's row = %+v", *wait.Simple)
	}
}

// TestApplyAskPolicyCountsAndSummarises: the pass counts every row something
// upstream made ask against the rule, gives every row its action set, and
// publishes the health line. With the rule off it does nothing.
func TestApplyAskPolicyCountsAndSummarises(t *testing.T) {
	s := newTestServer()
	s.deps = &Dependencies{Config: testConfigForAskPolicy()}
	resp := &StageTrackerResponse{Items: []StageTrackerItem{
		askedIssueRow(simpleStageClaimed, nil),
		askedIssueRow(simpleStageOpen, func(it *StageTrackerItem) { it.Number, it.triageWaiting = 4, true }),
	}}
	broke := s.stageTrackerApplyAskPolicy(resp)
	if len(broke[0]) != 1 || broke[0][0] != conflictRuleAskOutsideRule || len(broke[1]) != 0 {
		t.Fatalf("rules broken = %v", broke)
	}
	for i, it := range resp.Items {
		if it.Simple.Outcome == nil || it.Simple.Surface == nil || len(it.Simple.Surface.Menu) != 3 {
			t.Fatalf("row %d has no outcome or action set: %+v", i, *it.Simple)
		}
	}
	if resp.Items[0].Simple.NeedsDecision || len(resp.Items[0].Simple.Surface.Buttons) != 0 {
		t.Fatalf("the claim row still asks: %+v", *resp.Items[0].Simple)
	}
	if !resp.Items[1].Simple.NeedsDecision || len(resp.Items[1].Simple.Surface.Buttons) != 2 {
		t.Fatalf("the triage row lost its ask: %+v", *resp.Items[1].Simple)
	}
	stageTrackerAlignWaiting(resp)
	stageTrackerCountHealth(resp, true)
	if resp.Health.Moving != 1 || resp.Health.YourTurn != 1 || resp.Health.Decisions[askpolicy.AskIssueTriage] != 1 {
		t.Fatalf("health = %+v", resp.Health)
	}

	off := newTestServer()
	off.deps = &Dependencies{Config: testConfigForAskPolicy()}
	upstreamOfTheOneRule(off)
	untouched := &StageTrackerResponse{Items: []StageTrackerItem{askedIssueRow(simpleStageClaimed, nil)}}
	if broke := off.stageTrackerApplyAskPolicy(untouched); broke != nil || untouched.Health != nil || !untouched.Items[0].Simple.NeedsDecision {
		t.Fatalf("with the rule off the pass must do nothing: %v %+v", broke, *untouched.Items[0].Simple)
	}
}

// TestIssueRowIsJudgedOnItsNewestLivePullRequest: an older pull request its
// author replaced with a newer open one does not make the issue's row stuck.
func TestIssueRowIsJudgedOnItsNewestLivePullRequest(t *testing.T) {
	s := newTestServer()
	s.deps = &Dependencies{Config: testConfigForAskPolicy()}
	older := StageTrackerItem{Kind: "pr", Repo: "acme/repo", Number: 10, Author: "sam", hiveFixStalled: "gave up",
		Simple: &StageTrackerSimple{Stage: simpleStagePR, Fact: simpleFactStuck, NeedsDecision: true}}
	older.Simple.stuckOn = simpleFactRed
	newer := StageTrackerItem{Kind: "pr", Repo: "acme/repo", Number: 12, Author: "sam", Modifiers: []string{modDraft},
		Simple: &StageTrackerSimple{Stage: simpleStageCI, Fact: "3/9"}}
	issue := StageTrackerItem{Kind: "issue", Repo: "acme/repo", Number: 3,
		LinkedPRs: []StageTrackerLinkedPR{{Number: 10}, {Number: 12}},
		Simple:    &StageTrackerSimple{Stage: simpleStagePR, Fact: simpleFactStuck, NeedsDecision: true, PR: 10}}
	resp := &StageTrackerResponse{Items: []StageTrackerItem{issue, older, newer}}
	s.stageTrackerApplyAskPolicy(resp)
	if got := resp.Items[1].Simple.Outcome; got == nil || got.State != string(askpolicy.StateStuck) {
		t.Fatalf("the older pull request by itself = %+v, want stuck", got)
	}
	row := resp.Items[0].Simple
	if row.NeedsDecision || row.Outcome == nil || row.Outcome.State != string(askpolicy.StateMoving) || row.Fact == simpleFactStuckHive {
		t.Fatalf("the issue's row = %+v outcome %+v, want moving on the newer pull request", *row, row.Outcome)
	}
}

// ruleOnApply resolves rows the way the tracker build does, with the one rule
// enforced.
func ruleOnApply(items ...StageTrackerItem) StageTrackerResponse {
	resp := StageTrackerResponse{Items: items}
	(&Server{deps: &Dependencies{Config: testConfigForAskPolicy()}}).stageTrackerApplyConsistency(&resp)
	return resp
}

func TestRequestedChangesOnTrackerRow(t *testing.T) {
	it := consistencyPR(trackerNumberReviewed, "passing", reviewStateApproved)
	it.ChangesRequestedBy = []string{"amy"}
	it.changesRequestedOnOlderCommit = true
	it.MergeBlocker = &StageTrackerMergeBlocker{Kind: mergeBlockerChanges}
	it.Simple = &StageTrackerSimple{Stage: simpleStageReview, Fact: simpleFactFixPushed, NeedsDecision: true}
	it.RequestedChanges = review.RequestedChanges{
		{Point: "Keep the error", Done: true, Evidence: "retry.go:10"},
		{Point: "Add a test", Done: true, Evidence: "retry_test.go:13"},
	}
	cfg := testConfigForAskPolicy()
	enabled := true
	cfg.Decisions.OneRule.DismissStaleChangeRequest = &enabled
	server := &Server{deps: &Dependencies{Config: cfg}}
	resp := &StageTrackerResponse{Items: []StageTrackerItem{it}}
	server.stageTrackerApplyAskPolicy(resp)
	row := resp.Items[0].Simple
	if row.RequestedChanges != "2 of 2 requested changes done" || row.Outcome.Ask != string(askpolicy.AskPRUntrustedAuthor) || row.Fact != simpleFactPassed {
		t.Fatalf("outside contributor: %+v", row)
	}
	resp.Items[0].hiveAuthored = true
	server.stageTrackerApplyAskPolicy(resp)
	if row.NeedsDecision || row.Outcome.Step != string(askpolicy.StepDismissStaleReview) {
		t.Fatalf("trusted contributor: %+v", row)
	}
	resp.Items[0].RequestedChanges[0].Partial = true
	// The whole build: an ask stands only on a row drawn with its buttons.
	server.stageTrackerApplyConsistency(resp)
	row = resp.Items[0].Simple
	if !row.NeedsDecision || row.Outcome.Ask != string(askpolicy.AskPRHiveMayNotMerge) || !row.Outcome.Temporary {
		t.Fatalf("a partial read must keep the re-review ask: %+v", row)
	}
	resp.Items[0].RequestedChanges[1].Done = false
	server.stageTrackerApplyAskPolicy(resp)
	if row.RequestedChanges != "1 of 2 requested changes done" || row.NeedsDecision || row.Outcome.Step != string(askpolicy.StepSendToFixLane) {
		t.Fatalf("outstanding request: %+v", row)
	}
}

// TestPullRequestRowsUnderTheRule: what the rule answers for a pull request
// row, through the whole tracker build, for the cases that ask and for the
// rows GitHub still parks.
func TestPullRequestRowsUnderTheRule(t *testing.T) {
	flagged := func(ci, review string) StageTrackerItem {
		it := consistencyPR(trackerNumberNeedsDecision, ci, review)
		it.NeedsHuman, it.SentinelAlert, it.hiveAuthored = true, true, true
		it.HumanGate = &StageTrackerHumanGate{Reasons: []string{gateReasonDecision}}
		return it
	}
	parked := func(reason string, edit func(*StageTrackerItem)) StageTrackerItem {
		it := consistencyPR(trackerNumberNeedsDecision, "passing", reviewStateApproved)
		it.Reason, it.NeedsHuman = reason, true
		it.HumanGate = &StageTrackerHumanGate{Reasons: []string{gateReasonDecision}}
		it.DecisionNeeded = &StageTrackerDecision{Question: "A person must decide (" + reason + "). Approve, give direction, or close?", BlockerReason: reason,
			Options: []StageTrackerDecisionOption{decisionOption(decisionActionApprove, "Approve", true, "")}}
		if edit != nil {
			edit(&it)
		}
		return it
	}
	reviewed := func(blocker string) StageTrackerItem {
		it := consistencyPR(trackerNumberNeedsDecision, "passing", reviewStateHumanDecision)
		it.ReviewActivity.Blocker, it.NeedsHuman, it.hiveAuthored = blocker, true, true
		it.ReviewActivity.Perspectives = []StageTrackerPerspective{{Name: reviewPerspectiveSecurity, Verdict: "approve"}, {Name: "correctness", Verdict: reviewVerdictRequiresHuman}}
		return it
	}
	hive := func(it *StageTrackerItem) { it.hiveAuthored = true }

	asks := []struct {
		name string
		it   StageTrackerItem
		want askpolicy.AskKind
	}{
		// Case 1: a security flag asks once the review has passed.
		{"security flag, approved and green", flagged("passing", reviewStateApproved), askpolicy.AskPRSecurity},
		{"sensitive-path gate reason", parked("sensitive-path-decision", hive), askpolicy.AskPRSecurity},
		// Case 2: an outside contributor's ready pull request, and a trust hold.
		{"untrusted author, ready", parked("untrusted-author", nil), askpolicy.AskPRUntrustedAuthor},
		{"author permission missing", parked("author-permission-missing", nil), askpolicy.AskPRUntrustedAuthor},
		{"reporter-trust hold", parked("contributor-lane:reporter-trust-hold", hive), askpolicy.AskPRUntrustedAuthor},
		{"self-authorization hold", parked("self-authorization-hold-released", hive), askpolicy.AskPRUntrustedAuthor},
		// Case 5: a kind the hive may not merge.
		{"workflow files", parked("workflow-files", hive), askpolicy.AskPRHiveMayNotMerge},
		{"branch protection wants a review", parked("merge-refused:review-required", hive), askpolicy.AskPRHiveMayNotMerge},
		{"a repository the hive never merges in", parked("", func(it *StageTrackerItem) { it.hiveAuthored, it.ManualMerge = true, true }), askpolicy.AskPRHiveMayNotMerge},
		// A review's question for the owner.
		{"the review asked the owner a question", reviewed("A reviewer handed this to a person: decision needed: should every kick allow X?"), askpolicy.AskIssueChoice},
	}
	for _, tc := range asks {
		t.Run(tc.name, func(t *testing.T) {
			o := ruleOnApply(tc.it).Items[0].Simple.Outcome
			if o == nil || o.State != string(askpolicy.StateAsks) || o.Ask != string(tc.want) {
				t.Fatalf("outcome = %+v, want it to ask %q", o, tc.want)
			}
			if strings.Contains(o.Line, "CI is running") || o.Line == "" {
				t.Fatalf("the line of a row that asks = %q", o.Line)
			}
		})
	}

	// The flag's question is not open while the head still needs a fix or its
	// review (hivecommons/hive#28794): the row asks nobody and says what it
	// waits for.
	for name, it := range map[string]StageTrackerItem{
		"security flag, CI red":             flagged("failing", reviewStateApproved),
		"security flag, review not started": flagged("passing", reviewStateNotStarted),
	} {
		t.Run(name, func(t *testing.T) {
			row := ruleOnApply(it).Items[0].Simple
			if o := row.Outcome; o == nil || o.State != string(askpolicy.StateMoving) || row.NeedsDecision || row.Approve != "" {
				t.Fatalf("row = %+v (outcome %+v), want it moving with no question", *row, o)
			}
		})
	}

	// A row may stop asking only when the park is lifted. These are still
	// parked on GitHub for something the rule does not ask about: the row
	// keeps its ask and says it is parked; it never reads as moving.
	stillParked := []struct {
		name string
		it   StageTrackerItem
	}{
		{"a linked issue's hold", parked("linked-issue:hold:12", hive)},
		{"a linked issue's decision", parked("linked-issue:needs-decision:12", hive)},
		{"a reason the rule does not know", parked("something-new", hive)},
		{"no review bundle", parked("review-gate:no-review-bundle", hive)},
		{"the stuck record on a head that became green and approved", parked(simpleReasonNeedsHumanLabel, func(it *StageTrackerItem) {
			it.hiveAuthored, it.Labels = true, []string{askpolicy.LabelNeedsHuman, askpolicy.LabelStuck}
		})},
	}
	for _, tc := range stillParked {
		t.Run(tc.name, func(t *testing.T) {
			row := ruleOnApply(tc.it).Items[0].Simple
			o := row.Outcome
			if o == nil || o.State == string(askpolicy.StateMoving) || o.State == string(askpolicy.StateOutsideWait) {
				t.Fatalf("a row GitHub still parks reads as moving: %+v (row %+v)", o, *row)
			}
			if strings.Contains(o.Line, "In the merge queue") && !strings.HasPrefix(o.Line, "Still parked on GitHub") {
				t.Fatalf("a parked row says it is in the merge queue: %q", o.Line)
			}
			if row.Fact == simpleFactStuckHive && o.State != string(askpolicy.StateStuck) {
				t.Fatalf("a row that is not stuck reads stuck: %+v", *row)
			}
		})
	}

	// "fix cycle cap reached" is the hive's steps running out, never a question.
	if o := ruleOnApply(reviewed("fix cycle cap reached (3/3)")).Items[0].Simple.Outcome; o == nil || o.Ask == string(askpolicy.AskIssueChoice) {
		t.Fatalf("a spent fix cycle reads as a choice for the owner: %+v", o)
	}
}

// TestBaseRedRowNamesTheSharedCITracker: a row that waits for its base branch
// names the `[shared-ci]` tracker the head's failure is filed under, from the
// incident the stage engine recorded or the standing deferral
// (hivecommons/hive#27774).
func TestBaseRedRowNamesTheSharedCITracker(t *testing.T) {
	s := newTestServer()
	s.deps = &Dependencies{Config: testConfigForAskPolicy()}
	row := func(edit func(*StageTrackerItem)) StageTrackerItem {
		it := StageTrackerItem{Kind: "pr", Repo: "acme/repo", Number: 5, Head: "abc123", hiveAuthored: true,
			CIActivity: &StageTrackerActivity{Head: "abc123", State: "failing", ChecksTotal: 90, ChecksFailed: 1, ChecksFailing: []string{"zizmor"}},
			Simple:     &StageTrackerSimple{Stage: simpleStagePR, Fact: simpleFactRed}}
		if edit != nil {
			edit(&it)
		}
		return it
	}
	for _, tc := range []struct {
		name string
		it   StageTrackerItem
	}{
		{"the stage engine recorded the incident", row(func(it *StageTrackerItem) { it.Reason = "shared-ci-incident:42" })},
		{"the standing deferral names it", row(func(it *StageTrackerItem) {
			it.baseRedWait = "Waiting for v6 to be green again: zizmor fails there too."
			it.Deferral = &StageTrackerDeferral{Head: "abc123", Incident: 42}
		})},
	} {
		t.Run(tc.name, func(t *testing.T) {
			resp := &StageTrackerResponse{Items: []StageTrackerItem{tc.it}}
			s.stageTrackerApplyAskPolicy(resp)
			o := resp.Items[0].Simple.Outcome
			if o == nil || o.State != string(askpolicy.StateOutsideWait) || o.Step != string(askpolicy.StepWait) {
				t.Fatalf("outcome = %+v, want an outside wait", o)
			}
			if !strings.Contains(o.Line, "its base branch is red (#42)") {
				t.Fatalf("the wait must say the base is red and name the tracker: %q", o.Line)
			}
		})
	}

	// A base-red wait with no tracker to name waits all the same, naming nothing.
	resp := &StageTrackerResponse{Items: []StageTrackerItem{row(func(it *StageTrackerItem) {
		it.baseRedWait = "Waiting for v6 to be green again: zizmor fails there too."
	})}}
	s.stageTrackerApplyAskPolicy(resp)
	o := resp.Items[0].Simple.Outcome
	if o == nil || o.State != string(askpolicy.StateOutsideWait) || !strings.Contains(o.Line, "its base branch is red") || strings.Contains(o.Line, "#") {
		t.Fatalf("a base-red wait with no tracker named = %+v, line %q", o, o.Line)
	}
}

func TestOwnerQuestionIsReadFromItsMarkersOnly(t *testing.T) {
	for in, want := range map[string]string{
		"A reviewer handed this to a person: decision needed: should every kick allow X?": "should every kick allow X?",
		"maintainer decision requested: keep the flag?":                                   "keep the flag?",
		"**Decision requested:** which base branch?":                                      "which base branch?",
		"fix cycle cap reached (3/3)":                                                     "",
		"the reviewer marked this change high-risk":                                       "",
		"": "",
	} {
		if got := stageTrackerOwnerQuestion(in); got != want {
			t.Errorf("stageTrackerOwnerQuestion(%q) = %q, want %q", in, got, want)
		}
	}
}

// TestSharedCIWaitNamesTheTracker: the wait a shared-CI failure puts a row
// on names the [shared-ci] tracker the head is deferred to, and the fix
// pull request when the tracker's own row carries an open one; a row no
// tracker defers keeps the plain wait (hivecommons/hive#27772).
func TestSharedCIWaitNamesTheTracker(t *testing.T) {
	s := newTestServer()
	s.deps = &Dependencies{Config: testConfigForAskPolicy()}
	redOnSharedCheck := func(number int, reason string) StageTrackerItem {
		it := consistencyPR(trackerNumberReviewPending, "failing", reviewStateApproved)
		it.Number, it.Reason = number, reason
		it.CIActivity.ChecksFailing = []string{"build"}
		it.Simple = &StageTrackerSimple{Stage: simpleStageCI}
		return it
	}
	tracker := StageTrackerItem{Kind: "issue", Repo: "acme/api", Number: 12,
		LinkedPRs: []StageTrackerLinkedPR{{Number: 15}},
		Simple:    &StageTrackerSimple{Stage: simpleStageOpen}}
	resp := &StageTrackerResponse{Items: []StageTrackerItem{
		tracker,
		redOnSharedCheck(7, stageengineprstage.StageReasonSharedCIIncident+"12"),
		redOnSharedCheck(8, stageengineprstage.StageReasonSharedCIIncident+"12"),
		redOnSharedCheck(9, ""),
	}}
	s.stageTrackerApplyAskPolicy(resp)
	deferred := resp.Items[1].Simple.Outcome
	if deferred == nil || deferred.State != string(askpolicy.StateOutsideWait) {
		t.Fatalf("a pull request deferred to the tracker = %+v, want an outside wait", deferred)
	}
	if line := deferred.Line; !strings.Contains(line, "build") || !strings.Contains(line, "#12, fix in #15") {
		t.Fatalf("the wait must name the check, the tracker and the fix pull request: %q", line)
	}
	plain := resp.Items[3].Simple.Outcome
	if plain == nil || plain.State != string(askpolicy.StateOutsideWait) {
		t.Fatalf("a pull request no tracker defers = %+v, want an outside wait", plain)
	}
	if line := plain.Line; !strings.Contains(line, "build") || strings.Contains(line, "#12") {
		t.Fatalf("the wait without a tracker names no number: %q", line)
	}
}
