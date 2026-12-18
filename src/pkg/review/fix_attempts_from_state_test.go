package review

import (
	"fmt"
	"testing"

	"github.com/hivecommons/hive/pkg/outputschema"
)

// The fix cycle cap never fired in production: the verdict refresh set no
// FixAttempts, so an adopted contributor PR the dispatcher had stopped
// fixing (six kicks, fix-attempts-exhausted) kept a changes_requested
// verdict, and every person's release (GitHub Approve, `/hive approve`,
// `/hive decision approve`) needs a requires_human one. FixAttemptsFor
// feeds the dispatcher's per-PR count into each aggregate.

// handsFreeFixReports is the production shape: a contributor PR whose
// review asks a question with something to fix and no security finding,
// every other perspective approving.
func handsFreeFixReports() []PerspectiveReport {
	return handsFreeReports("", func(r *PerspectiveReport) {
		askDecision(r)
		r.Findings = append(r.Findings, outputschema.Finding{Title: "Close error is dropped", Severity: outputschema.SeverityLow, ReviewScope: "in-scope"})
	})
}

func TestAggregateReportsFixAttemptsForCapsContributorHandsFree(t *testing.T) {
	reports := handsFreeFixReports()
	repo, number := reports[0].Repo, reports[0].Number
	all := func(string, int) bool { return true }
	history := func(attempts int) []FixAttempt {
		return []FixAttempt{{Repo: repo, Number: number, HeadSHA: "olderhead", Agent: "fixer", Attempts: attempts}}
	}
	capReason := fmt.Sprintf("fix cycle cap reached (%d/%d)", DefaultFixCycleCap, DefaultFixCycleCap)

	got := AggregateReports(reports, AggregateOptions{FixAttemptsFor: FixAttemptsFromState(DispatchState{FixAttempts: history(DefaultFixCycleCap)}, all)})
	if got.Verdict != VerdictRequiresHuman || !got.RequiresHuman || got.DecisionRequested || got.FixCycle || got.MergeEligible {
		t.Fatalf("at the cap = %+v, want requires_human with no decision question", got)
	}
	if got.DecisionFinding != capReason || got.FixAttempts != DefaultFixCycleCap || !FixCycleCapReached(got) {
		t.Fatalf("at the cap: finding %q attempts %d, want %q and %d", got.DecisionFinding, got.FixAttempts, capReason, DefaultFixCycleCap)
	}
	if n := got.Normalize(); n.Verdict != VerdictRequiresHuman {
		t.Fatalf("normalized = %s, the cap hold must stand", n.Verdict)
	}

	stays := []struct {
		name    string
		state   DispatchState
		include func(string, int) bool
	}{
		{name: "below the cap", state: DispatchState{FixAttempts: history(DefaultFixCycleCap - 1)}, include: all},
		{name: "a sixth fix still running on the head", include: all, state: DispatchState{
			FixAttempts: history(DefaultFixCycleCap - 1),
			Fixes:       []PendingFix{{Repo: repo, Number: number, HeadSHA: testSHA, Agent: "fixer", Attempts: DefaultFixCycleCap}},
		}},
		{name: "a PR the caller left out", state: DispatchState{FixAttempts: history(DefaultFixCycleCap)}, include: func(string, int) bool { return false }},
	}
	for _, tc := range stays {
		t.Run(tc.name, func(t *testing.T) {
			got := AggregateReports(reports, AggregateOptions{FixAttemptsFor: FixAttemptsFromState(tc.state, tc.include)})
			if got.Verdict != VerdictChangesRequested || !got.FixCycle || got.RequiresHuman {
				t.Fatalf("aggregate = %s (fix=%t human=%t %q), want the fixer lane", got.Verdict, got.FixCycle, got.RequiresHuman, got.DecisionFinding)
			}
		})
	}
}

// The scalar still applies to every PR, and the larger count wins.
func TestAggregateReportsFixAttemptsForKeepsTheScalar(t *testing.T) {
	reports := handsFreeFixReports()
	none := func(string, int, string) int { return 0 }
	got := AggregateReports(reports, AggregateOptions{FixAttempts: DefaultFixCycleCap, FixAttemptsFor: none})
	if got.Verdict != VerdictRequiresHuman || got.FixAttempts != DefaultFixCycleCap {
		t.Fatalf("scalar at the cap with a zero per-PR count = %s (%d), want requires_human", got.Verdict, got.FixAttempts)
	}
	if FixAttemptsFromState(DispatchState{}, nil) != nil {
		t.Fatal("FixAttemptsFromState with no PRs included must leave FixAttempts alone (nil)")
	}
}
