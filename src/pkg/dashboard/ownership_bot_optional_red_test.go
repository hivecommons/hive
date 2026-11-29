package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
)

// botOptionalRedPR is a dependency bot's PR that a person merges
// (needs-owner-merge), every required check reported and green, and one
// check the base does not require red.
func botOptionalRedPR(stageLabel string, labels ...string) github.PullRequest {
	return github.PullRequest{
		Repo: "r", Number: 417, Author: "mergeraptor[bot]", HeadRef: "renovate/ubuntu-26.x", HeadSHA: "4754002b",
		Labels:   append([]string{stageLabel}, labels...),
		CIStatus: "failure", FailingChecks: []string{"e2e (utah)"},
		Mergeable: github.MergeableYes, MergeableState: "unstable",
		Protection: &github.ProtectionFacts{RequiredChecksKnown: true, RequiredChecksAllReported: true},
		CreatedAt:  ownershipNow11565.Add(-6 * time.Hour), UpdatedAt: ownershipNow11565.Add(-time.Hour),
	}
}

// botOptionalRedEnv is the ownership env with the stage store answering
// reason for any PR (prParkReasonFor answers only for a record at 085 on
// the PR's current head; "" stands for anything else).
func botOptionalRedEnv(reason string) ownershipEnv {
	env := ownershipEnv11565(5)
	env.prParkReason = func(github.PullRequest) string { return reason }
	return env
}

// The your-turn row of a bot's PR that only a person merges, red only on a
// check the base does not require, used to be hand_merge_required only
// while the check re-ran: the merge classifier files a red head as CI
// failing where no auto_merge.required_checks set is declared. It now
// follows the stage pass's 085 park for the head: the same decision, naming
// the check, on every pass while the park stands, re-runs included, and no
// ownership transition between them.
func TestBotPROptionalRedOwnershipFollowsTheStagePark(t *testing.T) {
	const parked = "bot-author:optional-red:e2e (utah)"
	ciFailing := &github.MergeVerdict{State: github.MergeVerdictOutstanding, Reason: "CI failing: e2e (utah)"}
	rerun := botOptionalRedPR("stage/085-needs-decision", "needs-owner-merge")
	rerun.CIStatus, rerun.FailingChecks, rerun.CIChecksRunning = "pending", nil, true
	passes := []struct {
		name    string
		pr      github.PullRequest
		verdict *github.MergeVerdict
	}{
		{"parked at 085", botOptionalRedPR("stage/085-needs-decision", "needs-owner-merge"), ciFailing},
		{"the check re-runs on the same head", rerun, &github.MergeVerdict{State: github.MergeVerdictOutstanding, Reason: "needs-owner-merge", HandMerge: true}},
		{"red again on the same head", botOptionalRedPR("stage/085-needs-decision", "needs-owner-merge"), ciFailing},
	}
	got, _ := ownershipTransitionsHarness11571(t)
	base := time.Date(2026, 11, 29, 17, 0, 0, 0, time.UTC)
	for i, p := range passes {
		o := decidePROwnershipGated(p.pr, p.verdict, false, config.DashboardIssueBandsConfig{}, botOptionalRedEnv(parked))
		checkOwnership11565(t, o, want11565{OwnershipVerbDecide, "bot_pr_optional_red"})
		if !strings.Contains(o.Reason, "`e2e (utah)`") || !strings.Contains(o.Reason, "Merge it by hand") || !strings.Contains(o.Reason, "any failed check") {
			t.Fatalf("%s: reason %q", p.name, o.Reason)
		}
		*got = nil
		recordOwnershipTransitions([]FrontendRepo{repo11571("r", map[string]Ownership{ownershipKey(ownershipKindPR, 417): o}, nil)}, base.Add(time.Duration(i)*time.Minute))
		if len(*got) != 0 {
			t.Fatalf("%s: ownership transition recorded %v, want none", p.name, *got)
		}
	}
}

// The stage pass vetted the author before it wrote the reason, so the row
// does not repeat that test: a trusted_bot_authors machine-user login with
// no "[bot]" suffix and no dependency-bot branch gets it too.
func TestBotPROptionalRedOwnershipTrustsTheStagePassAuthor(t *testing.T) {
	pr := botOptionalRedPR("stage/085-needs-decision", "needs-owner-merge")
	pr.Author, pr.HeadRef = "release-machine", "release/next"
	o := decidePROwnershipGated(pr, nil, false, config.DashboardIssueBandsConfig{}, botOptionalRedEnv("bot-author:optional-red:e2e (utah)"))
	checkOwnership11565(t, o, want11565{OwnershipVerbDecide, "bot_pr_optional_red"})
}

// The row never comes from raw CI facts: a trusted bot's PR on a repo where
// the sweep lanes merge it by themselves (no human-merge label) with one
// optional check red sits at 070 optional-check-failing and merges on its
// own; it is not the owner's to decide. Nor does another 085 park read as
// this one.
func TestBotPROptionalRedOwnershipLeavesOtherPRsAlone(t *testing.T) {
	const parked = "bot-author:optional-red:e2e (utah)"
	ciFailing := &github.MergeVerdict{State: github.MergeVerdictOutstanding, Reason: "CI failing"}
	clanker := botOptionalRedPR("stage/085-needs-decision", "author/clanker")
	clanker.Author, clanker.HeadRef = "contrib-agent[bot]", "fix/thing"
	hive := botOptionalRedPR("stage/085-needs-decision")
	hive.AppAuthored = true
	conflicting := botOptionalRedPR("stage/085-needs-decision")
	conflicting.MergeableState = "dirty"
	cases := []struct {
		name   string
		pr     github.PullRequest
		stored string
	}{
		{"a bot's PR the lane merges on its own", botOptionalRedPR("stage/070-fixing"), ""},
		{"another 085 park", botOptionalRedPR("stage/085-needs-decision"), "fork-guard:e2e (utah)"},
		{"a contributor agent's PR", clanker, parked},
		{"the hive's own PR", hive, parked},
		{"on hold", botOptionalRedPR("stage/085-needs-decision", "hold"), parked},
		{"conflicting", conflicting, parked},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			o := decidePROwnershipGated(tc.pr, ciFailing, false, config.DashboardIssueBandsConfig{}, botOptionalRedEnv(tc.stored))
			if o.ReasonCode == "bot_pr_optional_red" {
				t.Fatalf("decided %+v", o)
			}
			if tc.stored == "" && o.YourTurn && o.Verb == OwnershipVerbDecide {
				t.Fatalf("a PR the lane merges on its own is in the Decide inbox: %+v", o)
			}
		})
	}
}
