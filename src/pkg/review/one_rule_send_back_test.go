package review

import (
	"strings"
	"testing"
)

// The one rule for asking a person (hivecommons/hive#27691): a perspective
// other than security that returns "requires a person" is a change request,
// unless the review put a question to the owner, which stays the owner's.
func TestSendBackNonSecurityPersonVerdict(t *testing.T) {
	const question = "should every kick allow a keyword `gh search` for duplicates before filing?"
	on := AggregateOptions{SendBackNonSecurityPersonVerdict: true}
	parked := func() Aggregate {
		return Aggregate{Verdict: VerdictRequiresHuman, RequiresHuman: true, Perspectives: map[Perspective]Verdict{PerspectiveCorrectness: VerdictRequiresHuman}}
	}
	plain := []PerspectiveReport{{Perspective: PerspectiveCorrectness, Verdict: VerdictRequiresHuman}}

	got := sendBackNonSecurityPersonVerdict(parked(), plain, on)
	if got.Verdict != VerdictChangesRequested || got.RequiresHuman || !got.FixCycle || got.Perspectives[PerspectiveCorrectness] != VerdictChangesRequested {
		t.Fatalf("a plain requires-a-person verdict must go back as changes requested: %+v", got)
	}
	if !strings.Contains(strings.Join(got.Reasons, "\n"), NonSecurityPersonVerdictReason) {
		t.Fatalf("the reason must say why it was sent back: %v", got.Reasons)
	}

	kept := []struct {
		name    string
		agg     func() Aggregate
		reports []PerspectiveReport
		opts    AggregateOptions
	}{
		{"the review asked the owner a question", func() Aggregate {
			a := parked()
			a.DecisionRequested, a.DecisionQuestion = true, question
			return a
		}, []PerspectiveReport{{Perspective: PerspectiveCorrectness, Verdict: VerdictRequiresHuman, DecisionRequested: true, DecisionQuestion: question}}, on},
		{"a report carries the question though the aggregate lost it", parked,
			[]PerspectiveReport{{Perspective: PerspectiveCorrectness, Verdict: VerdictRequiresHuman, DecisionRequested: true, DecisionQuestion: question}}, on},
		{"the security perspective asked", parked, []PerspectiveReport{{Perspective: PerspectiveSecurity, Verdict: VerdictRequiresHuman}}, on},
		{"the security review routed it to a person", func() Aggregate {
			a := parked()
			a.SecurityRoutedToPerson = true
			return a
		}, plain, on},
		{"a security finding stands behind it", func() Aggregate {
			a := parked()
			a.DecisionFinding = "a new credential path"
			return a
		}, plain, on},
		{"another perspective marked the change high-risk", parked,
			[]PerspectiveReport{{Perspective: PerspectiveCorrectness, Verdict: VerdictRequiresHuman, HiveAuthored: true, DecisionRiskHigh: true}}, on},
		{"another perspective's words flag insecure behaviour", parked,
			[]PerspectiveReport{{Perspective: PerspectiveCorrectness, Verdict: VerdictRequiresHuman, HiveAuthored: true, Summary: "This logs the bearer credential to the audit file."}}, on},
		{"the fix cycle is spent", parked, plain, AggregateOptions{SendBackNonSecurityPersonVerdict: true, FixAttempts: DefaultFixCycleCap}},
		{"no perspective stands behind the verdict", parked, nil, on},
		{"the rule is not asked for", parked, plain, AggregateOptions{}},
	}
	for _, tc := range kept {
		t.Run(tc.name, func(t *testing.T) {
			got := sendBackNonSecurityPersonVerdict(tc.agg(), tc.reports, tc.opts)
			if got.Verdict != VerdictRequiresHuman || !got.RequiresHuman {
				t.Fatalf("got %+v, want it left for a person", got)
			}
		})
	}
	approved := Aggregate{Verdict: VerdictApprove}
	if got := sendBackNonSecurityPersonVerdict(approved, plain, on); got.Verdict != VerdictApprove {
		t.Fatalf("an approved aggregate was touched: %+v", got)
	}
}
