package dashboard

import (
	"slices"
	"strings"
	"testing"
	"unicode/utf8"

	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#27631: three rows waited for a security sign-off and their
// chevrons disagreed ("Review · passed" on the one the security check flagged,
// another wording on the two the review's security perspective handed to a
// person). All three read "passed" with the security mark; a question from
// another perspective reads "passed" without it; a red check or a requested
// change never reads "passed".
func TestStageTrackerSecuritySignOffReadsPassed(t *testing.T) {
	const question = "A reviewer handed this to a person: security requires human: no vulnerability found"
	perspectives := func(verdicts ...string) []StageTrackerPerspective {
		names := []string{reviewPerspectiveSecurity, "correctness", "style"}
		out := make([]StageTrackerPerspective, 0, len(verdicts))
		for i, v := range verdicts {
			out = append(out, StageTrackerPerspective{Name: names[i], Verdict: v})
		}
		return out
	}
	asked := func(ci string, verdicts ...string) StageTrackerItem {
		it := consistencyPR(85, ci, reviewStateHumanDecision)
		it.ReviewActivity.Blocker, it.NeedsHuman = question, true
		it.ReviewActivity.Perspectives = perspectives(verdicts...)
		return it
	}
	flagged := func(ci string) StageTrackerItem {
		it := consistencyPR(85, ci, reviewStateApproved)
		it.NeedsHuman, it.SentinelAlert = true, true
		it.HumanGate = &StageTrackerHumanGate{Reasons: []string{gateReasonDecision, gateReasonSentinel}}
		it.ReviewActivity.Perspectives = perspectives("approve", "approve", "approve")
		return it
	}
	notice := flagged("passing")
	notice.SentinelNotice = true
	for _, tc := range []struct {
		name     string
		item     StageTrackerItem
		stage    string
		fact     string
		security bool
	}{
		{"the security check flagged an approved head", flagged("passing"), simpleStageReview, simpleFactPassed, true},
		{"the security perspective handed it to a person", asked("passing", reviewVerdictRequiresHuman, "approve", "approve"), simpleStageReview, simpleFactPassed, true},
		{"another perspective handed it to a person", asked("passing", "approve", reviewVerdictRequiresHuman, "approve"), simpleStageReview, simpleFactPassed, false},
		{"security and another perspective both did", asked("passing", reviewVerdictRequiresHuman, reviewVerdictRequiresHuman, "approve"), simpleStageReview, simpleFactPassed, true},
		{"the review asked with every perspective approving", asked("passing", "approve", "approve", "approve"), simpleStageReview, simpleFactPassed, false},
		{"an informational notice is not a flag", notice, simpleStageReview, simpleFactPassed, false},
		{"a flagged head with a red check", flagged("failing"), simpleStagePR, simpleFactRed, false},
	} {
		s := consistencyApply(tc.item).Items[0].Simple
		if s.Stage != tc.stage || s.Fact != tc.fact || s.Security != tc.security {
			t.Errorf("%s: %q %q security=%v, want %q %q security=%v", tc.name, s.Stage, s.Fact, s.Security, tc.stage, tc.fact, tc.security)
		}
	}
	// A reviewer who asked for changes is never worded "passed", whatever the
	// security perspective said beside it. The verdict is still a person's, so
	// it asks in Review with its buttons (hivecommons/hive#27861).
	changes := asked("passing", reviewVerdictRequiresHuman, reviewStateChangesRequested, "approve")
	if s := consistencyApply(changes).Items[0].Simple; !s.Security || s.Stage != simpleStageReview || s.Fact != simpleFactChangesRequested || s.Approve == "" || s.Why != simpleWhyReviewerOn+"security." {
		t.Errorf("a requested change beside a security question = %+v, want it to ask in Review, marked, with its approval", *s)
	}
}

// The mark is decided on the resolved row alone, so it cannot outlive a row
// that left Review or stopped asking.
func TestStageTrackerSecurityMarkNeedsAReviewAsk(t *testing.T) {
	flagged := StageTrackerItem{Kind: "pr", SentinelAlert: true}
	for _, tc := range []struct {
		name string
		out  StageTrackerSimple
		item StageTrackerItem
		want bool
	}{
		{"asks in Review", StageTrackerSimple{Stage: simpleStageReview, NeedsDecision: true, Fact: simpleFactPassed}, flagged, true},
		{"does not ask", StageTrackerSimple{Stage: simpleStageReview, Fact: simpleFactPassed}, flagged, false},
		{"on hold", StageTrackerSimple{Stage: simpleStageReview, NeedsDecision: true, Fact: simpleFactPassed, Marker: simpleMarkerHold}, flagged, false},
		{"red, in PR in progress", StageTrackerSimple{Stage: simpleStagePR, NeedsDecision: true, Fact: simpleFactRed}, flagged, false},
		{"another fact in Review", StageTrackerSimple{Stage: simpleStageReview, NeedsDecision: true, Fact: "2/5"}, flagged, false},
		{"an issue", StageTrackerSimple{Stage: simpleStageReview, NeedsDecision: true, Fact: simpleFactPassed}, StageTrackerItem{Kind: "issue", SentinelAlert: true}, false},
		{"no flag and no security question", StageTrackerSimple{Stage: simpleStageReview, NeedsDecision: true, Fact: simpleFactPassed}, StageTrackerItem{Kind: "pr"}, false},
	} {
		out := tc.out
		stageTrackerReviewVocabulary(tc.item, StageTrackerActivity{}, &out)
		if out.Security != tc.want || out.Fact != tc.out.Fact {
			t.Errorf("%s: security=%v fact=%q, want security=%v fact=%q", tc.name, out.Security, out.Fact, tc.want, tc.out.Fact)
		}
	}
}

// The lead button of a row the security check flagged is the approval, which
// takes the alert off and approves in one press; "Confirm safe" alone left the
// row asking again, under a bare "Approve".
func TestStageTrackerSimpleApproveOnAFlaggedHeadIsTheApproval(t *testing.T) {
	pr := StageTrackerItem{Kind: "pr"}
	for _, reasons := range [][]string{{gateReasonSentinel}, {gateReasonDecision, gateReasonSentinel}, {gateReasonReview}, {gateReasonDecision}, nil} {
		if got := simpleApproveAction(pr, reasons); got != decisionActionApprove {
			t.Errorf("reasons %v: approve = %q, want %q", reasons, got, decisionActionApprove)
		}
	}
}

// A pull request that needs a decision and is listed under an issue whose row
// speaks for another pull request had its pill and buttons drawn nowhere. The
// other issue it names now asks; with no such issue the rule counts it.
func TestStageTrackerNestedAskIsDrawnOnARow(t *testing.T) {
	asking := func(number int) StageTrackerItem {
		it := consistencyPR(85, "passing", reviewStateHumanDecision)
		it.Number, it.NestedUnder = number, 3
		it.HumanGate = &StageTrackerHumanGate{Reasons: []string{gateReasonReview}}
		return it
	}
	first := StageTrackerItem{Repo: "acme/api", Number: 3, Kind: "issue", Stage: 40, Mirrored: true,
		LinkedPRs: []StageTrackerLinkedPR{{Number: 7, Stage: 85, DrawnUnder: 3}, {Number: 8, Stage: 85, DrawnUnder: 3}}}
	second := StageTrackerItem{Repo: "acme/api", Number: 4, Kind: "issue", Stage: 40, Mirrored: true,
		LinkedPRs: []StageTrackerLinkedPR{{Number: 8, Stage: 85, DrawnUnder: 3}}}

	resp := consistencyApply(first, second, asking(7), asking(8))
	if s := resp.Items[0].Simple; s.PR != 7 || !s.NeedsDecision {
		t.Fatalf("first issue = %+v, want the ask of #7", *s)
	}
	if s := resp.Items[1].Simple; s.PR != 8 || !s.NeedsDecision || s.Approve == "" || s.Stage != simpleStageReview {
		t.Fatalf("second issue = %+v, want the ask of #8, which no other row draws", *s)
	}
	if n := resp.Consistency.ByRule[conflictRuleDecisionUndrawn]; n != 0 {
		t.Fatalf("%s = %d, want 0: every ask is on a row", conflictRuleDecisionUndrawn, n)
	}

	resp = consistencyApply(first, asking(7), asking(8))
	if n := resp.Consistency.ByRule[conflictRuleDecisionUndrawn]; n != 1 {
		t.Fatalf("%s = %d, want 1: no row speaks for #8", conflictRuleDecisionUndrawn, n)
	}
}

// What stageTrackerDrawNestedAsks leaves alone: a pull request that is a row
// itself, a group (its heading is the pull request's own state), a rider that
// asks already, and an issue on hold.
func TestStageTrackerDrawNestedAsksLeavesDrawnRowsAlone(t *testing.T) {
	ask := func() *StageTrackerSimple {
		return &StageTrackerSimple{Stage: simpleStageReview, NeedsDecision: true, Approve: decisionActionApprove}
	}
	pr := func(nested int) StageTrackerItem {
		return StageTrackerItem{Repo: "acme/api", Number: 8, Kind: "pr", NestedUnder: nested, Simple: ask()}
	}
	issue := func(number, rides int, s StageTrackerSimple) StageTrackerItem {
		s.PR = rides
		return StageTrackerItem{Repo: "acme/api", Number: number, Kind: "issue", Simple: &s}
	}
	quiet := StageTrackerSimple{Stage: simpleStageReview}
	for _, tc := range []struct {
		name    string
		items   []StageTrackerItem
		undrawn []int
		asks    []bool
	}{
		{"the pull request is its own row", []StageTrackerItem{pr(0), issue(4, 8, quiet)}, nil, []bool{true, false}},
		{"one rider that does not ask", []StageTrackerItem{pr(3), issue(3, 7, quiet), issue(4, 8, quiet)}, nil, []bool{true, false, true}},
		{"a group of two riders", []StageTrackerItem{pr(3), issue(3, 8, quiet), issue(4, 8, quiet)}, nil, []bool{true, false, false}},
		{"a rider that asks already", []StageTrackerItem{pr(3), issue(3, 8, *ask())}, nil, []bool{true, true}},
		{"a rider on hold", []StageTrackerItem{pr(3), issue(3, 8, StageTrackerSimple{Stage: simpleStageReview, Marker: simpleMarkerHold, Own: true})}, nil, []bool{true, false}},
		{"no rider", []StageTrackerItem{pr(3), issue(3, 7, quiet)}, []int{0}, []bool{true, false}},
	} {
		undrawn := stageTrackerDrawNestedAsks(tc.items)
		if !slices.Equal(undrawn, tc.undrawn) {
			t.Errorf("%s: undrawn = %v, want %v", tc.name, undrawn, tc.undrawn)
		}
		for i, want := range tc.asks {
			if got := tc.items[i].Simple.NeedsDecision; got != want {
				t.Errorf("%s: item %d asks = %v, want %v", tc.name, i, got, want)
			}
		}
	}
}

// A maintainer's change request on the current head is the decision: the row
// asks nothing and reads "PR in progress · fix owed" while it waits for the
// author, the same words as a request of the hive's review (hivecommons/hive#28794). A recorded request for an older head says nothing about this
// one (hivecommons/hive#27321 item 6).
func TestStageTrackerMaintainerChangeRequestIsTheDecision(t *testing.T) {
	sentBack := func() StageTrackerItem {
		it := consistencyPR(trackerNumberReturned, "passing", reviewStateChangesRequested)
		it.ReviewActivity.Source = "verified-review-bundle" + reviewSourceAdoptedDecision
		it.ReviewActivity.Perspectives = []StageTrackerPerspective{{Name: reviewPerspectiveSecurity, Verdict: reviewVerdictRequiresHuman}, {Name: "style", Verdict: "approve"}}
		it.Reason, it.NeedsHuman, it.SentinelAlert = stagelabels.LaneReasonHumanChangesRequested, true, true
		it.HumanGate = &StageTrackerHumanGate{Reasons: []string{gateReasonSentinel}}
		return it
	}
	s := consistencyApply(sentBack()).Items[0].Simple
	if s.NeedsDecision || s.Stage != simpleStagePR || s.Fact != simpleFactFixOwed || s.Security {
		t.Fatalf("sent back by a maintainer = %+v, want PR in progress · fix owed and no ask", *s)
	}
	older := sentBack()
	older.reasonOnOtherHead = true
	if s := consistencyApply(older).Items[0].Simple; s.Stage == simpleStagePR && s.Fact == simpleFactFixOwed {
		t.Fatalf("a request recorded for an older head = %+v, want this head's own state", *s)
	}
}

// Every row that asks gives one short sentence from the template set, keeps
// the whole reason for the hover, and fits the grammar the rule checks.
func TestStageTrackerAskingRowsShareOneGrammar(t *testing.T) {
	prose := "A reviewer handed this to a person: security requires human: I verified the diff is exactly a 19-line rationale comment plus one 40-hex SHA appended to the waiver list, and no permission, trigger, checkout, secret or execution change."
	parked := func(reason string) StageTrackerItem {
		it := consistencyPR(trackerNumberNeedsDecision, "passing", reviewStateApproved)
		it.Reason, it.NeedsHuman = reason, true
		it.HumanGate = &StageTrackerHumanGate{Reasons: []string{gateReasonDecision}}
		it.DecisionNeeded = &StageTrackerDecision{Question: "A person must decide (" + reason + "). Approve, give direction, or close?", BlockerReason: reason,
			Options: []StageTrackerDecisionOption{decisionOption(decisionActionApprove, "Approve", true, "")}}
		return it
	}
	marked := func(m needsHumanMark, labels ...string) StageTrackerItem {
		it := parked(simpleReasonNeedsHumanLabel)
		it.Labels, it.needsHumanMark = append([]string{"needs-human"}, labels...), &m
		return it
	}
	by := func(author, reason string) StageTrackerItem {
		it := parked(reason)
		it.Author = author
		return it
	}
	asked := func(perspective string) StageTrackerItem {
		it := consistencyPR(trackerNumberNeedsDecision, "passing", reviewStateHumanDecision)
		it.ReviewActivity.Blocker, it.NeedsHuman = prose, true
		it.ReviewActivity.Perspectives = []StageTrackerPerspective{{Name: perspective, Verdict: reviewVerdictRequiresHuman}}
		return it
	}
	flagged := parked("contributor-lane:sentinel-blocked")
	flagged.SentinelAlert = true
	flagged.SentinelDetails = []SentinelDetail{{Paths: []string{"deploy/k8s/sandbox-job-admission.yaml", "b", "c"}}}
	deep := parked("contributor-lane:sentinel-blocked")
	deep.SentinelAlert = true
	deep.SentinelDetails = []SentinelDetail{{Paths: []string{strings.Repeat("very/deep/", 12) + "job.yaml"}}}
	notReviewed := parked(simpleReasonSignOff)
	notReviewed.ReviewActivity = consistencyActivity(reviewStateNotStarted)
	issue := StageTrackerItem{Repo: "acme/api", Number: 3, Kind: "issue", Stage: trackerNumberIssueDecision, NeedsHuman: true,
		DecisionNeeded: &StageTrackerDecision{Question: "The hive parked this issue for a person. Approve the direction, send it back with direction, or close it?",
			Options: []StageTrackerDecisionOption{decisionOption(decisionActionApprove, "Approve", true, "")}}}
	for _, tc := range []struct {
		name string
		item StageTrackerItem
		fact string
		why  string
	}{
		{"security perspective", asked(reviewPerspectiveSecurity), simpleFactPassed, simpleWhySecurity},
		{"another perspective", asked("intent-alignment"), simpleFactPassed, "The reviewer wants your sign-off on intent alignment."},
		{"security check flag", flagged, simpleFactPassed, "Security sign-off: the change touches deploy/k8s/sandbox-job-admission.yaml and 2 more."},
		{"a path longer than the line", deep, simpleFactPassed, ""},
		{"a hold on the issue it closes", parked("linked-issue:hold:#27491:blocked"), simpleFactPassed, "The issue it closes is on hold: #27491."},
		{"a park on the issue it works on", parked("linked-issue:needs-decision:#12:needs-human"), simpleFactPassed, "The issue it works on waits for a decision: #12."},
		{"the needs-human label, not read yet", parked(simpleReasonNeedsHumanLabel), simpleFactPassed, "It is marked needs-human."},
		{"needs-human from the loop guard", marked(needsHumanMark{Head: consistencyHead}), simpleFactPassed, "The hive's loop guard marked it needs-human: workers could not move it."},
		{"needs-human from a person", marked(needsHumanMark{By: "sam"}), simpleFactPassed, "sam marked it needs-human."},
		{"needs-human from an agent", marked(needsHumanMark{}), simpleFactPassed, "One of the hive's agents marked it needs-human."},
		{"handed off by the adjudicator", marked(needsHumanMark{Head: consistencyHead}, ownershipLabelReviewerHandoff), simpleFactPassed, "The hive's adjudicator handed it to a person."},
		{"the sign-off check, before any review", notReviewed, simpleFactStuck, simpleWhySignOff},
		{"no review verdict", parked("review-gate:no-review-bundle"), simpleFactPassed, simpleWhyNoVerdict},
		{"a trusted author who cannot write to the repository", by("sam", humanNeedReasonAuthorPermission), simpleFactPassed, "sam has no write access to this repo: approve it to merge."},
		{"the same with no author recorded", parked(humanNeedReasonAuthorPermission), simpleFactPassed, "The author has no write access to this repo: approve it to merge."},
		{"a fork of somebody outside the org", by("sam", humanNeedReasonForkNonMember), simpleFactPassed, "It comes from a fork and sam isn't a member of the org: approve it to merge."},
		{"a login longer than the line", by(strings.Repeat("a", 39), humanNeedReasonForkNonMember), simpleFactPassed, "It comes from a fork and the author isn't a member of the org: approve it to merge."},
		{"an unknown reason", parked("something-new"), simpleFactPassed, "Nothing says what this needs. It was parked as something-new."},
		{"a parked issue", issue, "", simpleWhyIssueParked},
	} {
		resp := consistencyApply(tc.item)
		s := resp.Items[0].Simple
		if !s.NeedsDecision {
			t.Errorf("%s: does not ask: %+v", tc.name, *s)
			continue
		}
		if s.Fact != tc.fact || tc.why != "" && s.Why != tc.why {
			t.Errorf("%s: fact %q why %q, want %q %q", tc.name, s.Fact, s.Why, tc.fact, tc.why)
		}
		if n := utf8.RuneCountInString(s.Why); n == 0 || n > simpleWhyMax || !strings.HasSuffix(s.Why, ".") {
			t.Errorf("%s: why %q is %d characters, want one whole sentence of at most %d", tc.name, s.Why, n, simpleWhyMax)
		}
		if strings.Contains(s.Why, "A person must decide") || strings.Contains(s.Why, "I verified") {
			t.Errorf("%s: why %q pastes the reason", tc.name, s.Why)
		}
		if s.WhyFull == "" || s.WhyFull == s.Why {
			t.Errorf("%s: the whole reason is not kept for the hover: %+v", tc.name, *s)
		}
		for _, rule := range simpleGrammarFaults {
			if n := resp.Consistency.ByRule[rule]; n != 0 {
				t.Errorf("%s: %s = %d, want 0 (%+v)", tc.name, rule, n, *s)
			}
		}
	}
}

// simpleGrammarFaults are the rules that must stay at zero.
var simpleGrammarFaults = []string{conflictRuleAskOutsideStage, conflictRuleApproveUnmergeable, conflictRuleEndpointRefuses, conflictRuleChevronVocabulary, conflictRuleAskOffGrammar, conflictRuleAskWithoutDelegate}

// The rules name what a row says outside the grammar. A pull request asks at
// "Review · passed", "Review · fix pushed" and "PR in progress · stuck: needs
// you", and nowhere else.
func TestStageTrackerAskOffGrammarNamesTheDeviation(t *testing.T) {
	ask := func(edit func(*StageTrackerSimple)) StageTrackerItem {
		s := StageTrackerSimple{Stage: simpleStageReview, NeedsDecision: true, Fact: simpleFactPassed, Why: simpleWhyReviewer, Approve: decisionActionApprove}
		edit(&s)
		return StageTrackerItem{Kind: "pr", Simple: &s}
	}
	at := func(stage, fact string) func(*StageTrackerSimple) {
		return func(s *StageTrackerSimple) { s.Stage, s.Fact = stage, fact }
	}
	for _, tc := range []struct {
		name string
		item StageTrackerItem
		want []string
	}{
		{"Review · passed", ask(func(*StageTrackerSimple) {}), nil},
		{"Review · fix pushed", ask(at(simpleStageReview, simpleFactFixPushed)), nil},
		{"the stuck state is counted, not a fault", ask(func(s *StageTrackerSimple) { s.Stage, s.Fact, s.Approve = simpleStagePR, simpleFactStuck, "" }), []string{conflictRuleStuckNeedsYou}},
		{"PR in progress · red", ask(at(simpleStagePR, simpleFactRed)), []string{conflictRuleAskOutsideStage, conflictRuleApproveUnmergeable}},
		{"PR in progress · conflicts", ask(at(simpleStagePR, simpleFactConflicts)), []string{conflictRuleAskOutsideStage, conflictRuleApproveUnmergeable}},
		{"PR in progress · fix owed", ask(at(simpleStagePR, simpleFactFixOwed)), []string{conflictRuleAskOutsideStage}},
		{"PR in progress · draft", ask(at(simpleStagePR, simpleFactDraft)), []string{conflictRuleAskOutsideStage}},
		{"CI running", ask(at(simpleStageCI, "3/9")), []string{conflictRuleAskOutsideStage}},
		{"CI re-running", ask(at(simpleStageCI, simpleFactRerunning)), []string{conflictRuleAskOutsideStage}},
		{"Review still counting", ask(at(simpleStageReview, "2/5")), []string{conflictRuleAskOutsideStage}},
		{"Review with no word", ask(at(simpleStageReview, "")), []string{conflictRuleAskOutsideStage}},
		{"Review · changes requested", ask(at(simpleStageReview, simpleFactChangesRequested)), []string{conflictRuleAskOutsideStage, conflictRuleApproveUnmergeable}},
		{"Merge queue", ask(at(simpleStageMerge, "")), []string{conflictRuleAskOutsideStage}},
		{"a word outside the vocabulary", ask(at(simpleStageReview, simpleFactAsksPerson)), []string{conflictRuleChevronVocabulary, conflictRuleAskOutsideStage}},
		{"that word on a row that does not ask", ask(func(s *StageTrackerSimple) { s.NeedsDecision, s.Fact = false, simpleFactAsksPerson }), []string{conflictRuleChevronVocabulary}},
		{"no reason", ask(func(s *StageTrackerSimple) { s.Why = "" }), []string{conflictRuleAskOffGrammar}},
		{"a pasted reason", ask(func(s *StageTrackerSimple) { s.Why = strings.Repeat("word ", simpleWhyMax) }), []string{conflictRuleAskOffGrammar}},
		{"a lead button that is not an approval", ask(func(s *StageTrackerSimple) { s.Approve = gateActionConfirmSentinel }), []string{conflictRuleAskOffGrammar}},
		{"not asking", ask(func(s *StageTrackerSimple) { s.NeedsDecision, s.Why = false, "" }), nil},
		{"on hold", ask(func(s *StageTrackerSimple) { s.Marker, s.Why = simpleMarkerHold, "" }), nil},
	} {
		if got := stageTrackerAskOffGrammar(tc.item); !slices.Equal(got, tc.want) {
			t.Errorf("%s: rules = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// Every state the signals can put a pull request in resolves to a row that
// either does not ask or asks in one of the three states that may: the ask is
// part of the resolved state, so a pill beside a chevron that says work is in
// progress, waiting or running cannot be built.
func TestStageTrackerNoPullRequestAsksOutsideTheAllowedStates(t *testing.T) {
	stages := []int{0, 30, 50, 60, 70, 71, 72, 73, 80, 85, 90}
	reviews := []string{"", reviewStateNotStarted, "reviewing", reviewStateApproved, reviewStateChangesRequested, reviewStateHumanDecision}
	cis := []string{"passing", "failing", "running", "unknown"}
	rows, asking, stuck := 0, 0, 0
	for _, stage := range stages {
		for _, review := range reviews {
			for _, ci := range cis {
				for variant := 0; variant < 6; variant++ {
					it := consistencyPR(stage, ci, review)
					it.NeedsHuman = true
					switch variant {
					case 1:
						it.baseConflict = true
					case 2:
						it.workerFinding = "A worker found nothing it could change."
					case 3:
						it.SentinelAlert = true
						it.HumanGate = &StageTrackerHumanGate{Reasons: []string{gateReasonSentinel}}
					case 4:
						it.Reason = simpleReasonSignOff
						it.HumanGate = &StageTrackerHumanGate{Reasons: []string{gateReasonDecision}}
						it.DecisionNeeded = &StageTrackerDecision{Question: "A person must decide.", BlockerReason: simpleReasonSignOff,
							Options: []StageTrackerDecisionOption{decisionOption(decisionActionApprove, "Approve", true, ""), decisionDelegateOption(false, "")}}
					case 5:
						it.WaitingOnYou, it.WaitKind, it.DecisionNeeded = true, waitKindReturnedOffline, &StageTrackerDecision{Question: "Adopt it?"}
					}
					// The predicate the decision endpoints refuse on.
					it.MidFlight = stageTrackerMidFlightFor(it)
					resp := consistencyApply(it)
					s := resp.Items[0].Simple
					rows++
					if it.MidFlight != nil && s.NeedsDecision && s.Marker == "" && s.Answer == "" {
						t.Errorf("stage %d, review %q, CI %s, variant %d: asks while the endpoint would answer not yet (%s): %+v", stage, review, ci, variant, it.MidFlight.Text, *s)
					}
					for _, rule := range simpleGrammarFaults {
						if n := resp.Consistency.ByRule[rule]; n != 0 {
							t.Errorf("stage %d, review %q, CI %s, variant %d: %s (%+v)", stage, review, ci, variant, rule, *s)
						}
					}
					if !s.NeedsDecision || s.Marker != "" || s.Answer != "" {
						continue
					}
					asking++
					allowed := s.Stage == simpleStageReview && (s.Fact == simpleFactPassed || s.Fact == simpleFactFixPushed || s.Fact == simpleFactFiledForHelp || s.Security) || s.Stage == simpleStagePR && s.Fact == simpleFactStuck
					if !allowed {
						t.Errorf("stage %d, review %q, CI %s, variant %d: asks at %q · %q", stage, review, ci, variant, s.Stage, s.Fact)
					}
					if s.Fact == simpleFactStuck {
						stuck++
						if resp.Consistency.ByRule[conflictRuleStuckNeedsYou] != 1 {
							t.Errorf("stage %d, review %q, CI %s, variant %d: a stuck row is not counted", stage, review, ci, variant)
						}
					}
				}
			}
		}
	}
	if asking == 0 || stuck == 0 || asking == rows {
		t.Fatalf("%d rows, %d asking, %d stuck: the table does not cover asking, stuck and quiet rows", rows, asking, stuck)
	}
}

// A head that cannot merge never offers the merge, and its chevron says what
// stands in the way: one row, one truth.
func TestStageTrackerUnmergeableHeadOffersNoMerge(t *testing.T) {
	parked := func(ci, review string) StageTrackerItem {
		it := consistencyPR(trackerNumberNeedsDecision, ci, review)
		it.Reason, it.NeedsHuman = simpleReasonSignOff, true
		it.HumanGate = &StageTrackerHumanGate{Reasons: []string{gateReasonDecision}}
		it.DecisionNeeded = &StageTrackerDecision{Question: "A person must decide (hive signoff attribution). Approve, give direction, or close?", BlockerReason: simpleReasonSignOff,
			Options: []StageTrackerDecisionOption{decisionOption(decisionActionApprove, "Approve", true, ""), decisionDelegateOption(false, "")}}
		return it
	}
	conflicting := parked("passing", reviewStateNotStarted)
	conflicting.baseConflict = true
	resp := consistencyApply(conflicting)
	if s := resp.Items[0].Simple; s.Stage != simpleStagePR || s.Fact != simpleFactStuck || s.Approve != "" || s.Why != simpleWhyConflict {
		t.Fatalf("a parked head that conflicts = %+v, want PR in progress · stuck: needs you, no merge offered, and the conflict as the reason", *s)
	}
	clean := consistencyApply(parked("passing", reviewStateApproved))
	if s := clean.Items[0].Simple; s.Stage != simpleStageReview || s.Fact != simpleFactPassed || s.Approve != decisionActionApprove || s.NoDelegate {
		t.Fatalf("a parked head that can merge = %+v, want Review · passed with both buttons", *s)
	}
	for _, r := range []StageTrackerResponse{resp, clean} {
		for _, rule := range simpleGrammarFaults {
			if n := r.Consistency.ByRule[rule]; n != 0 {
				t.Errorf("%s = %d, want 0 (%+v)", rule, n, *r.Items[0].Simple)
			}
		}
	}
	// The rule itself names a merge offered on a head that cannot merge.
	if n := resp.Consistency.ByRule[conflictRuleStuckNeedsYou]; n != 1 {
		t.Errorf("%s = %d, want the stuck row counted", conflictRuleStuckNeedsYou, n)
	}
	off := StageTrackerItem{Kind: "pr", Simple: &StageTrackerSimple{Stage: simpleStagePR, NeedsDecision: true, Fact: simpleFactStuck, stuckOn: simpleFactConflicts, Why: simpleWhyConflict, Approve: decisionActionApprove}}
	if got := stageTrackerAskOffGrammar(off); !slices.Equal(got, []string{conflictRuleStuckNeedsYou, conflictRuleApproveUnmergeable}) {
		t.Errorf("a merge offered on a conflicting head: rules = %v", got)
	}
}

// An issue offers Approve only where the hive proposed something; a step only
// the owner can take offers no "Let hive decide"; and what a blocked issue
// waits for is its "Why you" sentence.
func TestStageTrackerIssueAsksOfferOnlyWhatMoves(t *testing.T) {
	stuck := StageTrackerItem{Repo: "acme/api", Number: 3, Kind: "issue", Stage: 10, NeedsHuman: true, workerFinding: "A worker says this issue is blocked: " + strings.Repeat("it waits on the next release. ", 8)}
	if got := simpleApproveAction(stuck, nil); got != "" {
		t.Fatalf("approve on a worker's report = %q, want none: nothing was proposed", got)
	}
	if got := simpleApproveAction(StageTrackerItem{Kind: "issue", Stage: trackerNumberIssueDecision}, nil); got != decisionActionApprove {
		t.Fatalf("approve on a parked direction = %q, want %q", got, decisionActionApprove)
	}
	items := []StageTrackerItem{
		{Repo: "acme/api", Number: 4, Kind: "issue", Simple: &StageTrackerSimple{Stage: simpleStageOpen, NeedsDecision: true, Blocked: true, Fact: simpleFactBlocked, Why: "Waiting for you: create the self-signed certificate."}},
		{Repo: "acme/api", Number: 5, Kind: "issue", workerFinding: stuck.workerFinding, Simple: &StageTrackerSimple{Stage: simpleStageOpen, NeedsDecision: true, Why: stuck.workerFinding}},
	}
	stageTrackerShortWhys(items)
	if s := items[0].Simple; s.Why != "Waiting for you: create the self-signed certificate." || s.WhyFull != "" {
		t.Errorf("a blocked ask = %+v, want its own sentence", *s)
	}
	if s := items[1].Simple; s.Why != simpleWhyWorker || s.WhyFull != strings.TrimSpace(stuck.workerFinding) {
		t.Errorf("a worker's report = %+v, want the template and the report kept whole", *s)
	}
	for i := range items {
		if got := stageTrackerAskOffGrammar(items[i]); len(got) != 0 {
			t.Errorf("item %d: rules = %v, want none", i, got)
		}
	}
	if !stageTrackerOffersDelegate(&StageTrackerDecision{Options: []StageTrackerDecisionOption{decisionDelegateOption(false, "")}}) ||
		stageTrackerOffersDelegate(&StageTrackerDecision{Options: []StageTrackerDecisionOption{decisionOption(decisionActionDelegate, "Let hive decide", false, decisionWhyPersonOnly)}}) {
		t.Error("\"Let hive decide\" is on offer exactly when the decision has it enabled")
	}
}

// A pull request is listed under the lowest-numbered issue it closes. One it
// only refers to is used only when it closes no listed issue: that issue has
// work of its own, and its row may speak for another pull request.
func TestStageTrackerPullRequestNestsUnderAnIssueItCloses(t *testing.T) {
	build := func(links ...StageTrackerLinkedIssue) []StageTrackerItem {
		return []StageTrackerItem{
			{Repo: "acme/api", Kind: "issue", Number: 3, LinkedPRs: []StageTrackerLinkedPR{{Number: 8}}},
			{Repo: "acme/api", Kind: "issue", Number: 5, LinkedPRs: []StageTrackerLinkedPR{{Number: 8}}},
			{Repo: "acme/api", Kind: "issue", Number: 6, LinkedPRs: []StageTrackerLinkedPR{{Number: 8}}},
			{Repo: "acme/api", Kind: "pr", Number: 8, Head: consistencyHead, Stage: trackerNumberNeedsDecision, LinkedIssues: links},
		}
	}
	refs := func(n int) StageTrackerLinkedIssue {
		return StageTrackerLinkedIssue{Number: n, State: "open", Via: github.PRLinkViaRefs}
	}
	closes := func(n int) StageTrackerLinkedIssue { return StageTrackerLinkedIssue{Number: n, State: "open"} }
	for _, tc := range []struct {
		name  string
		links []StageTrackerLinkedIssue
		want  int
	}{
		{"refers to #3, closes #5 and #6", []StageTrackerLinkedIssue{refs(3), closes(5), closes(6)}, 5},
		{"closes #6 only", []StageTrackerLinkedIssue{refs(3), refs(5), closes(6)}, 6},
		{"closes all three", []StageTrackerLinkedIssue{closes(3), closes(5), closes(6)}, 3},
		{"refers to all three", []StageTrackerLinkedIssue{refs(3), refs(5), refs(6)}, 3},
	} {
		items := build(tc.links...)
		stageTrackerResolveLinkedPRs(items, func(string, int) bool { return true })
		if got := items[3].NestedUnder; got != tc.want {
			t.Errorf("%s: nested under #%d, want #%d", tc.name, got, tc.want)
		}
	}
}

// The owner pressed "Let hive decide" on a row that read "Review · passed" and
// was told "not yet": a check on the head had been re-run and CI was running.
// The row now reads the predicate the endpoint refuses on, so it is in CI,
// counting, with nothing to press, even though a review verdict stands.
func TestStageTrackerMidFlightHeadAsksNothing(t *testing.T) {
	parked := func() StageTrackerItem {
		it := consistencyPR(trackerNumberNeedsDecision, "passing", reviewStateApproved)
		it.NeedsHuman, it.workerFinding = true, "A worker found nothing it could change."
		it.HumanGate = &StageTrackerHumanGate{Reasons: []string{gateReasonDecision}}
		return it
	}
	settled := parked()
	settled.MidFlight = stageTrackerMidFlightFor(settled)
	if s := consistencyApply(settled).Items[0].Simple; settled.MidFlight != nil || !s.NeedsDecision {
		t.Fatalf("a settled head = %+v (mid-flight %+v), want it to ask", *s, settled.MidFlight)
	}
	rerun := parked()
	rerun.CIActivity.State, rerun.CIActivity.ChecksPassed, rerun.CIActivity.ChecksTotal = "running", 94, 96
	rerun.MidFlight = stageTrackerMidFlightFor(rerun)
	resp := consistencyApply(rerun)
	if s := resp.Items[0].Simple; rerun.MidFlight == nil || s.NeedsDecision || s.Approve != "" || s.Stage != simpleStageCI || s.Fact != "94/96" {
		t.Fatalf("a head whose check is re-running = %+v, want CI · 94/96 and no ask", *s)
	}
	reviewing := parked()
	reviewing.ReviewActivity.State, reviewing.ReviewActivity.PerspectivesDone, reviewing.ReviewActivity.PerspectivesTotal = "reviewing", 2, 5
	reviewing.MidFlight = stageTrackerMidFlightFor(reviewing)
	if s := consistencyApply(reviewing).Items[0].Simple; reviewing.MidFlight == nil || s.NeedsDecision || s.Stage != simpleStageReview || s.Fact != "2/5" {
		t.Fatalf("a head under review = %+v, want Review · 2/5 and no ask", *s)
	}
	if n := resp.Consistency.ByRule[conflictRuleEndpointRefuses]; n != 0 {
		t.Fatalf("%s = %d, want 0", conflictRuleEndpointRefuses, n)
	}
	// The rule names a row that still offers what the endpoint refuses.
	off := rerun
	off.Simple = &StageTrackerSimple{Stage: simpleStageReview, NeedsDecision: true, Fact: simpleFactPassed, Why: simpleWhyReviewer, Approve: decisionActionApprove}
	if got := stageTrackerAskOffGrammar(off); !slices.Contains(got, conflictRuleEndpointRefuses) {
		t.Fatalf("rules = %v, want %s", got, conflictRuleEndpointRefuses)
	}
}
