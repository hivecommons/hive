package review

import (
	"slices"
	"testing"
	"time"
)

// secAndChanges is a contributor's head whose security review wants a person
// while another perspective asked for changes.
func secAndChanges() []PerspectiveReport {
	sec := baseReport(PerspectiveSecurity, VerdictRequiresHuman)
	sec.Summary = "New App credential minted in a scheduled workflow; a maintainer must confirm the credential choice."
	changes := baseReport(PerspectiveCorrectness, VerdictChangesRequested)
	changes.Summary = "The coverage threshold is never read."
	return []PerspectiveReport{sec, changes}
}

func TestChangesFirstNotWhenFixCycleIsSpentOrRejected(t *testing.T) {
	capped := AggregateReports(secAndChanges(), AggregateOptions{FixAttempts: DefaultFixCycleCap})
	if capped.Verdict != VerdictRequiresHuman || !capped.RequiresHuman || capped.PersonQuestionWaits {
		t.Fatalf("spent fix cycle = %+v, want the person asked: the hive has no fix left", capped)
	}
	reject := baseReport(PerspectiveIntentAlignment, VerdictReject)
	if got := AggregateReports(append(secAndChanges(), reject), AggregateOptions{}); got.Verdict != VerdictReject {
		t.Fatalf("rejected head = %q, want reject", got.Verdict)
	}
}

func TestChangesFirstLeavesASecurityQuestionAloneAsk(t *testing.T) {
	got := AggregateReports(secAndChanges()[:1], AggregateOptions{})
	if got.Verdict != VerdictRequiresHuman || !got.RequiresHuman || got.PersonQuestionWaits {
		t.Fatalf("aggregate = %+v, want the person asked when nobody asked for changes", got)
	}
}

// An operator's escalate rule and a reviewer's explicit high-risk marker are
// a person's ruling on the question: a sibling change request waits behind
// them instead of going ahead, on a stored verdict as on a fresh one
// (hivecommons/hive#28794).
func TestChangesFirstLeavesAnEscalatedQuestionAhead(t *testing.T) {
	ruling := func(mark func(*Aggregate)) Aggregate {
		a := Aggregate{
			Repo: "o/r", Number: 7, HeadSHA: "abc", HiveAuthoredKnown: true,
			Verdict: VerdictRequiresHuman, RequiresHuman: true,
			DecisionRequested: true, DecisionQuestion: "Is the new credential acceptable?", DecisionFinding: "security review withheld approval",
			Perspectives: map[Perspective]Verdict{PerspectiveSecurity: VerdictRequiresHuman, PerspectiveCorrectness: VerdictChangesRequested},
		}
		mark(&a)
		return a.Normalize()
	}
	escalated := ruling(func(a *Aggregate) { a.DecisionEscalated = true })
	if escalated.Verdict != VerdictRequiresHuman || !escalated.RequiresHuman || !escalated.DecisionRequested || escalated.PersonQuestionWaits {
		t.Fatalf("escalate = %+v, want the question kept a person's ahead of the change", escalated)
	}
	highRisk := ruling(func(a *Aggregate) { a.DecisionRiskHigh = true })
	if highRisk.Verdict != VerdictRequiresHuman || highRisk.PersonQuestionWaits {
		t.Fatalf("high-risk marker = %+v, want the question kept a person's", highRisk)
	}
}

// A verdict recorded before the rule reads the same as a fresh one, for a
// security finding and for a question put to the owner, and reading it twice
// changes nothing more.
func TestNormalizePutsStoredChangeRequestFirst(t *testing.T) {
	stored := Aggregate{
		Repo: "o/r", Number: 7, HeadSHA: "abc", HiveAuthoredKnown: true,
		Verdict: VerdictRequiresHuman, RequiresHuman: true,
		DecisionRequested: true, DecisionQuestion: "Is the new credential acceptable?", DecisionFinding: "security review withheld approval",
		SecurityRoutedToPerson: true, MaxFixAttempts: DefaultFixCycleCap,
		Perspectives: map[Perspective]Verdict{PerspectiveSecurity: VerdictRequiresHuman, PerspectiveCorrectness: VerdictChangesRequested},
	}
	got := stored.Normalize()
	if got.Verdict != VerdictChangesRequested || got.RequiresHuman || got.DecisionRequested || !got.PersonQuestionWaits || got.DecisionFinding == "" {
		t.Fatalf("Normalize = %+v, want the changes owed first with the finding kept", got)
	}
	if got.SecurityRequiresPerson() {
		t.Fatal("no reader may ask the security question while changes are owed")
	}
	if stored.Perspectives[PerspectiveSecurity] != VerdictRequiresHuman {
		t.Fatal("Normalize wrote to the stored aggregate's perspectives")
	}
	if again := got.Normalize(); !sameRecordedVerdict(got, again) || !slices.Equal(got.Reasons, again.Reasons) {
		t.Fatalf("second Normalize = %+v, want no further change", again)
	}
}

// The self-merge hold a waiting question places outlives the push that answers
// the change request, exactly as a plain requires_human verdict's does, and is
// cleared by an approving review.
func TestWaitingQuestionHoldsSelfMergeAcrossThePush(t *testing.T) {
	at := time.Date(2026, 12, 30, 12, 0, 0, 0, time.UTC)
	first := AggregateReports(secAndChanges(), AggregateOptions{})
	first.Repo, first.Number, first.HeadSHA, first.FirstRecordedAt = "o/r", 7, "head1", at
	hold, held := LatestVerdictHold([]Aggregate{first})
	if !held || !hold.ChangesOwed || hold.Verdict != VerdictRequiresHuman || hold.HeadSHA != "head1" {
		t.Fatalf("hold = %+v (%v), want the question holding the merge", hold, held)
	}
	fixesAgain := Aggregate{Repo: "o/r", Number: 7, HeadSHA: "head2", FirstRecordedAt: at.Add(time.Hour), Verdict: VerdictChangesRequested, Perspectives: map[Perspective]Verdict{PerspectiveCorrectness: VerdictChangesRequested}}
	if _, held := LatestVerdictHold([]Aggregate{first, fixesAgain}); !held {
		t.Fatal("a later change request released the hold")
	}
	approved := Aggregate{Repo: "o/r", Number: 7, HeadSHA: "head3", FirstRecordedAt: at.Add(2 * time.Hour), Verdict: VerdictApprove, MergeEligible: true, Perspectives: map[Perspective]Verdict{PerspectiveSecurity: VerdictApprove}}
	if _, held := LatestVerdictHold([]Aggregate{first, fixesAgain, approved}); held {
		t.Fatal("an approving review must release the hold")
	}
}

// A hold the dispatcher placed while the verdict still read requires_human is
// that verdict's, so a person's release and the changes-first reading both
// recognise it.
func TestDispatchHoldPlacedBeforeChangesFirst(t *testing.T) {
	old := Aggregate{Verdict: VerdictRequiresHuman, RequiresHuman: true, Reasons: []string{"security requires human: confirm the credential"},
		Perspectives: map[Perspective]Verdict{PerspectiveSecurity: VerdictRequiresHuman, PerspectiveCorrectness: VerdictChangesRequested}}
	hold := HumanReviewHold{Reason: humanReason(old)}
	if !hold.PlacedByVerdict(old.Normalize()) {
		t.Fatal("the hold must read as placed by the same verdict after normalizing")
	}
	if (HumanReviewHold{Reason: FixAttemptsExhaustedHumanDecisionReason}).PlacedByVerdict(old.Normalize()) {
		t.Fatal("a spent fix budget is not the verdict's hold")
	}
}
