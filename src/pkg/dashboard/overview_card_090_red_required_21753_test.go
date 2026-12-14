package dashboard

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// hivecommons/hive#21753: a newcomer's fork PR the stage keeps at 090 for its
// author tier while its required Canary check is red. The merge verdict is
// not eligible and no hand merge, so no ownership rule claims it, and the
// card read unexplained:stage_090_not_your_turn ("No rule matched"). It now
// waits on its author, naming the check, the same on every pass.
func TestDecidePRCard090RedRequiredCheckWaitsOnAuthor21753(t *testing.T) {
	pr := cardPR(1304, "newcomer", "stage/090-ready-for-human-merge")
	pr.Mergeable, pr.MergeableState, pr.CIStatus = github.MergeableYes, "blocked", "failure"
	pr.FailingChecks = []string{"Canary"}
	pr.Protection = &github.ProtectionFacts{RequiredChecksKnown: true, RequiredChecksAllReported: true, FailingRequiredChecks: []string{"Canary"}}
	verdict := &github.MergeVerdict{State: github.MergeVerdictBlocked, Reason: "required-check-failing:Canary"}
	env := ownershipEnv11565(6)
	env.now = cardTestNow
	env.mergeLaneTakesAuthor = func(string, string) bool { return false }

	var first OverviewCardBand
	for pass := 0; pass < 2; pass++ {
		o := decidePROwnershipGated(pr, verdict, false, config.DashboardIssueBandsConfig{}, env)
		if o.YourTurn || o.WaitingElsewhere {
			t.Fatalf("pass %d: ownership %+v; the card rule under test is for a PR no ownership rule claims", pass, o)
		}
		got := decidePRCard(cardPRRow{repoFull: cardTestRepo, pr: pr, verdict: verdict, ownership: &o}, cardTestInputs(nil))
		if got.Key != cardBandAuthorUpdate || got.ReasonCode != "stage:090:not_mergeable" {
			t.Fatalf("pass %d: band %q code %q (reason %q), want %q stage:090:not_mergeable", pass, got.Key, got.ReasonCode, got.Reason, cardBandAuthorUpdate)
		}
		if !strings.Contains(got.Reason, "Canary") {
			t.Errorf("pass %d: reason %q does not name the red required check", pass, got.Reason)
		}
		if pass == 0 {
			first = got
		} else if got.Key != first.Key || got.ReasonCode != first.ReasonCode || got.Reason != first.Reason {
			t.Errorf("verdict changed between passes: %+v then %+v", first, got)
		}
	}
}
