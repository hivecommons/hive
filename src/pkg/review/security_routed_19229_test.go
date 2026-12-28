package review

import "testing"

// hivecommons/hive#19229: the security perspective's own requires_human is
// a structured "a person must read this" the aggregate carries, distinct
// from the requires_human the relay stamps on every perspective of a
// decision-requested review.
func TestAggregateSecurityRoutedToPerson(t *testing.T) {
	got := AggregateReports([]PerspectiveReport{
		baseReport(PerspectiveCorrectness, VerdictApprove),
		baseReport(PerspectiveSecurity, VerdictRequiresHuman),
	}, AggregateOptions{})
	if !got.SecurityRoutedToPerson || !got.SecurityRequiresPerson() {
		t.Fatalf("security requires_human must route to a person: %+v", got)
	}
	if len(got.HumanSummaries) == 0 || !SecurityRequiresHumanSummary("A reviewer handed this to a person: "+got.HumanSummaries[0]) {
		t.Fatalf("human summary %v must read as the security hand-off", got.HumanSummaries)
	}
}

func TestAggregateSecurityRoutedIgnoresStampedDecision(t *testing.T) {
	sec := baseReport(PerspectiveSecurity, VerdictRequiresHuman)
	sec.DecisionRequested = true
	sec.DecisionQuestion = "should this merge ahead of the docs PR?"
	got := AggregateReports([]PerspectiveReport{baseReport(PerspectiveCorrectness, VerdictApprove), sec}, AggregateOptions{})
	if got.SecurityRoutedToPerson {
		t.Fatalf("a decision question stamped across perspectives is not a security hand-off: %+v", got)
	}
}

func TestAggregateSecurityRoutedNeedsRequiresHuman(t *testing.T) {
	a := Aggregate{SecurityRoutedToPerson: true}
	if a.SecurityRequiresPerson() {
		t.Fatal("an aggregate whose requires_human was cleared is not routed to a person")
	}
}

// hivecommons/hive#27328: the read-only workflow permission release may
// only take a head whose one holdout is the security perspective — every
// other perspective approved.
func TestAggregateSecuritySoleHoldout(t *testing.T) {
	got := AggregateReports(soleHoldoutReports(nil), AggregateOptions{})
	if !got.SecurityRequiresPerson() {
		t.Fatalf("control: the head must be routed to a person first: %+v", got)
	}
	if !got.SecuritySoleHoldout() {
		t.Fatalf("security as the only holdout must be a sole holdout: %+v", got)
	}
}

// soleHoldoutReports is a complete review the security perspective alone
// withheld, with any perspective's verdict overridden.
func soleHoldoutReports(override map[Perspective]Verdict) []PerspectiveReport {
	var reports []PerspectiveReport
	for _, p := range DefaultPerspectives {
		v := VerdictApprove
		if p == PerspectiveSecurity {
			v = VerdictRequiresHuman
		}
		if o, ok := override[p]; ok {
			v = o
		}
		reports = append(reports, baseReport(p, v))
	}
	return reports
}

func TestAggregateSecuritySoleHoldoutRefusedShapes(t *testing.T) {
	cases := []struct {
		name    string
		reports []PerspectiveReport
	}{
		{
			name:    "a sibling perspective also withheld approval",
			reports: soleHoldoutReports(map[Perspective]Verdict{PerspectiveCorrectness: VerdictRequiresHuman}),
		},
		{
			name:    "a sibling perspective asked for changes",
			reports: soleHoldoutReports(map[Perspective]Verdict{PerspectiveCorrectness: VerdictChangesRequested}),
		},
		{
			name:    "security approved and another perspective held",
			reports: soleHoldoutReports(map[Perspective]Verdict{PerspectiveSecurity: VerdictApprove, PerspectiveStyle: VerdictRequiresHuman}),
		},
		{
			name: "an owed perspective never reported",
			reports: []PerspectiveReport{
				baseReport(PerspectiveCorrectness, VerdictApprove),
				baseReport(PerspectiveSecurity, VerdictRequiresHuman),
			},
		},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			if got := AggregateReports(tc.reports, AggregateOptions{}); got.SecuritySoleHoldout() {
				t.Fatalf("%s: must not be a sole security holdout: %+v", tc.name, got)
			}
		})
	}
	// A security decision question is a person's question, not the bare
	// hand-off the release is for.
	asked := soleHoldoutReports(nil)
	for i := range asked {
		if asked[i].Perspective == PerspectiveSecurity {
			asked[i].DecisionRequested = true
			asked[i].DecisionQuestion = "is the new token scope acceptable?"
		}
	}
	if got := AggregateReports(asked, AggregateOptions{}); got.SecuritySoleHoldout() {
		t.Fatalf("a security decision question must not be a sole holdout: %+v", got)
	}
	// A verdict recorded without the owed set cannot show it was complete.
	legacy := AggregateReports(soleHoldoutReports(nil), AggregateOptions{})
	legacy.Owed = nil
	if legacy.SecuritySoleHoldout() {
		t.Fatalf("an aggregate with no recorded owed set must not be a sole holdout: %+v", legacy)
	}
}

func TestSecurityRequiresHumanSummaryOtherPerspective(t *testing.T) {
	for _, text := range []string{"correctness requires human: unclear intent", "the security of the change looks fine", ""} {
		if SecurityRequiresHumanSummary(text) {
			t.Errorf("%q must not read as a security hand-off", text)
		}
	}
}

func TestClassifyDecisionQuestionSecurityRoutedIsSignOff(t *testing.T) {
	in := DecisionQuestionInput{
		Question:     "A reviewer handed this to a person: security requires human: Not deeply reviewed: the diff touches Hive proxy policy",
		HiveAuthored: true, CIGreen: true, SecurityRequiresPerson: true,
	}
	class, reason := ClassifyDecisionQuestion(in)
	if class != DecisionQuestionPolicySignOff || reason != ReasonSecurityRoutedToPerson {
		t.Fatalf("class = %s (%s), want policy sign-off for a security hand-off", class, reason)
	}
	in.SecurityRequiresPerson = false
	in.Question = "should this also cover the docs page?"
	if class, _ := ClassifyDecisionQuestion(in); class != DecisionQuestionScope {
		t.Fatalf("control: a scope question without the security hand-off stays %s, got %s", DecisionQuestionScope, class)
	}
}
