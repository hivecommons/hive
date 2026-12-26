package dashboard

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// Observed 2026-12-26 on hivecommons/hive#27105 (hive v6): the hive's own PR
// waited 3 hours on a check GitHub left in progress after its job ended. Its
// verdict was eligible, so the card said it merges on its own and nobody was
// asked to re-run the job.
func TestCIReportingStalledOnAnEligiblePRIsYourTurn(t *testing.T) {
	pr := ciStallTestPR("stage/060-reviewed")
	pr.Author, pr.AppAuthored = "hive-app[bot]", true
	pr.CreatedAt, pr.UpdatedAt = ownershipNow11565, ownershipNow11565
	verdict := ciStallWith(func(v *github.MergeVerdict) {
		v.State, v.Reason = github.MergeVerdictEligible, "the sweep would merge this now — non-required checks still pending (GitHub: unstable)"
	})
	repos := ciStallTestRepos(pr, verdict)
	o := ownershipFor(repos[0].Ownership, ownershipKindPR, pr.Number)
	if o == nil || !o.YourTurn || o.ReasonCode != OwnershipReasonCIReportingStalled {
		t.Fatalf("eligible PR with a stalled check: decision = %+v, want your turn, ci_reporting_stalled", o)
	}
	if !strings.Contains(o.Reason, "gh run rerun 45586913599 --job 139110732147 -R "+cardTestRepo+".") {
		t.Fatalf("reason %q lacks the re-run command", o.Reason)
	}
	if band := decidePRCard(cardPRRow{repoFull: cardTestRepo, pr: pr, verdict: verdict, ownership: o}, cardTestInputs(nil)); band.Key != cardBandTurnOther {
		t.Fatalf("card = %+v, want your-turn-other", band)
	}

	// Without a recorded stall an eligible PR still merges on its own.
	plain := &github.MergeVerdict{State: github.MergeVerdictEligible, Reason: verdict.Reason}
	if got := decidePROwnershipGated(pr, plain, false, config.DashboardIssueBandsConfig{}, ownershipEnv11565(5)); got.ReasonCode == OwnershipReasonCIReportingStalled {
		t.Fatalf("eligible PR without a recorded stall got the stall decision: %+v", got)
	}
}
