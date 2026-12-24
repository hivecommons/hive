package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// hivecommons/hive#26501: an actionable issue the ONE admission ladder
// withholds for issue_churn is the maintainer's turn — several pull requests
// already merged or closed on it, so "not your turn" read as scanner work no
// scanner would ever take (crux#216, crux#209, forager#137, pluk#678).

func TestIssueChurnWithheldIsTheMaintainersTurn(t *testing.T) {
	env := ownershipEnv11565(6)
	in := freshIssue11565()
	in.withheldReason = contributorAdmissionReasonIssueChurn
	got := decideIssueOwnership(in, env)
	checkOwnership11565(t, got, want11565{OwnershipVerbDecide, OwnershipReasonIssueChurn})
	if !strings.Contains(got.Reason, "give it back to agents") {
		t.Fatalf("reason %q must name both answers", got.Reason)
	}
}

// Any other withheld reason keeps the recorded decision: an in-flight hold
// or a cooldown is not the operator's work.
func TestIssueChurnWithheldOtherReasonsStayPut(t *testing.T) {
	env := ownershipEnv11565(6)
	for _, reason := range []string{withheldReasonInFlight, withheldReasonCooldown, contributorAdmissionReasonMergedPRClaim, ""} {
		in := freshIssue11565()
		in.withheldReason = reason
		if got := decideIssueOwnership(in, env); got.YourTurn {
			t.Errorf("withheld %q: got %+v, want not your turn", reason, got)
		}
	}
}

// End to end: the ladder's refusal, keyed by repository and number, turns
// the stored decision for that one issue and nothing else.
func TestRepoOwnershipCountsChurnWithheldIssues(t *testing.T) {
	env := ownershipEnv11565(6)
	env.issueWithheld = func(repo string, number int) string {
		if strings.EqualFold(repo, "acme/widgets") && number == 7 {
			return contributorAdmissionReasonIssueChurn
		}
		return ""
	}
	repos := []FrontendRepo{{Name: "widgets", Full: "acme/widgets", ActionableIssues: []any{
		github.Issue{Repo: "acme/widgets", Number: 7, Labels: []string{}, CreatedAt: ownershipNow11565.Add(-32 * time.Hour), UpdatedAt: ownershipNow11565.Add(-32 * time.Hour)},
		github.Issue{Repo: "acme/widgets", Number: 8, Labels: []string{}, CreatedAt: ownershipNow11565.Add(-time.Hour), UpdatedAt: ownershipNow11565.Add(-time.Hour)},
	}}}
	decideRepoOwnership(repos, config.DashboardIssueBandsConfig{}, env)
	churn := ownershipFor(repos[0].Ownership, ownershipKindIssue, 7)
	if !churn.YourTurn || churn.ReasonCode != OwnershipReasonIssueChurn {
		t.Fatalf("churn issue decision = %+v, want your turn %s", churn, OwnershipReasonIssueChurn)
	}
	if other := ownershipFor(repos[0].Ownership, ownershipKindIssue, 8); other.YourTurn {
		t.Fatalf("an offered issue became the operator's turn: %+v", other)
	}
}
