package dashboard

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	stageengineprstage "github.com/hivecommons/hive/pkg/stageengine/prstage"
)

// hivecommons/hive#22870: a fork PR the stage pass parked at
// stage/085-needs-decision because GitHub holds its workflow runs for a
// maintainer's Approve and run. The person who acts must see it in Your
// turn, under a reason that names the step, never as
// unexplained:stage_085_not_your_turn.

func heldRunsReason22870() string {
	return stageengineprstage.WorkflowRunsHeldReason([]int64{48134205992, 48134206605})
}

func heldRunsPR22870(labels ...string) github.PullRequest {
	pr := cardPR(1390, "arteeh-bot", labels...)
	pr.FromFork, pr.HeadSHA = true, "001f937b"
	return pr
}

func TestWorkflowRunsHeldParkIsYourTurn22870(t *testing.T) {
	env := ownershipEnv11565(6)
	env.now = cardTestNow
	env.prParkReason = func(github.PullRequest) string { return heldRunsReason22870() }
	pr := heldRunsPR22870(config.PRNeedsDecisionStageLabel)

	o := decidePROwnershipGated(pr, nil, false, config.DashboardIssueBandsConfig{}, env)
	if !o.YourTurn || o.ReasonCode != OwnershipReasonWorkflowRunsHeld || o.Verb != OwnershipVerbDecide {
		t.Fatalf("ownership %+v, want your turn DECIDE %q", o, OwnershipReasonWorkflowRunsHeld)
	}
	if !strings.Contains(o.Reason, "Approve and run") || !strings.Contains(o.Reason, "48134205992, 48134206605") {
		t.Errorf("reason %q does not name the held runs and Approve and run", o.Reason)
	}
	got := decidePRCard(cardPRRow{repoFull: cardTestRepo, pr: pr, ownership: &o}, cardTestInputs(nil))
	if got.Key != cardBandDecide || got.ReasonCode != "ownership:"+OwnershipReasonWorkflowRunsHeld {
		t.Fatalf("card %q code %q (reason %q), want %q ownership:%s", got.Key, got.ReasonCode, got.Reason, cardBandDecide, OwnershipReasonWorkflowRunsHeld)
	}

	// Another 085 reason keeps the generic parking decision.
	env.prParkReason = func(github.PullRequest) string { return "fork-guard:ci" }
	if o := decidePROwnershipGated(pr, nil, false, config.DashboardIssueBandsConfig{}, env); o.ReasonCode != OwnershipReasonParkedNeedsDecision {
		t.Errorf("fork guard park = %+v, want %q", o, OwnershipReasonParkedNeedsDecision)
	}
}

// The snapshot's decisions were made while the PR sat at 060; the stage
// pass re-parked it at 085 a minute later and the webhook patch carried the
// label in. The card read the 085 label against the stale "not your turn"
// and fell to No rule matched until the next full refresh.
func TestRestageParkedPROwnershipAfterWebhookPatch22870(t *testing.T) {
	env := ownershipEnv11565(6)
	env.now = cardTestNow
	at060 := FrontendPR{PullRequest: heldRunsPR22870("stage/060-reviewed")}
	repos := []FrontendRepo{{Name: "demo", Full: cardTestRepo, OpenPrs: []any{at060}}}
	decideRepoOwnership(repos, config.DashboardIssueBandsConfig{}, env)
	before := repos[0].Ownership
	if o := before[ownershipKey(ownershipKindPR, 1390)]; o.YourTurn || o.WaitingElsewhere {
		t.Fatalf("at 060 = %+v, want not your turn", o)
	}

	repo := repos[0]
	repo.OpenPrs = []any{FrontendPR{PullRequest: heldRunsPR22870(config.PRNeedsDecisionStageLabel)}}
	card := func() OverviewCardBand {
		entry := frontendRepoPRs(repo, false)[0]
		return decidePRCard(cardPRRow{repoFull: cardTestRepo, pr: entry.pr, ownership: ownershipFor(repo.Ownership, ownershipKindPR, 1390)}, cardTestInputs(nil))
	}
	if got := card(); got.ReasonCode != "unexplained:stage_085_not_your_turn" {
		t.Fatalf("before the restage the card read %q, want the reported unexplained:stage_085_not_your_turn", got.ReasonCode)
	}

	var asked github.PullRequest
	reason := func(pr github.PullRequest) string { asked = pr; return heldRunsReason22870() }
	if n := restageParkedPROwnership(&repo, reason); n != 1 {
		t.Fatalf("changed %d decisions, want 1", n)
	}
	if asked.Repo != cardTestRepo || asked.HeadSHA != "001f937b" {
		t.Errorf("park reason read for %q@%q, want %s@001f937b", asked.Repo, asked.HeadSHA, cardTestRepo)
	}
	if o := repo.Ownership[ownershipKey(ownershipKindPR, 1390)]; !o.YourTurn || o.ReasonCode != OwnershipReasonWorkflowRunsHeld {
		t.Fatalf("after the restage = %+v, want your turn %q", o, OwnershipReasonWorkflowRunsHeld)
	}
	if got := card(); got.Key != cardBandDecide || got.ReasonCode != "ownership:"+OwnershipReasonWorkflowRunsHeld {
		t.Fatalf("card after the restage %q code %q, want %q ownership:%s", got.Key, got.ReasonCode, cardBandDecide, OwnershipReasonWorkflowRunsHeld)
	}
	if o := before[ownershipKey(ownershipKindPR, 1390)]; o.YourTurn {
		t.Errorf("the previous snapshot's map was written: %+v", o)
	}
	if n := restageParkedPROwnership(&repo, reason); n != 0 {
		t.Errorf("second pass changed %d decisions, want 0", n)
	}

	// Unrelated parks wait for a full refresh with all decision inputs.
	other := repos[0]
	other.OpenPrs = repo.OpenPrs
	if n := restageParkedPROwnership(&other, func(github.PullRequest) string { return "" }); n != 0 {
		t.Fatalf("no reason: changed %d decisions, want 0", n)
	}
}

func TestRestageParkedPROwnershipRespectsExistingGates(t *testing.T) {
	key := ownershipKey(ownershipKindPR, 1390)
	for _, tc := range []struct {
		name      string
		labels    []string
		ownership map[string]Ownership
	}{
		{"needs human", []string{config.PRNeedsDecisionStageLabel, ownershipLabelNeedsHuman}, map[string]Ownership{key: notYourTurn()}},
		{"hold", []string{config.PRNeedsDecisionStageLabel, "hold"}, map[string]Ownership{key: notYourTurn()}},
		{"waiting elsewhere", []string{config.PRNeedsDecisionStageLabel}, map[string]Ownership{key: waitingElsewhere()}},
		{"no prior decision", []string{config.PRNeedsDecisionStageLabel}, nil},
	} {
		t.Run(tc.name, func(t *testing.T) {
			repo := FrontendRepo{Full: cardTestRepo, OpenPrs: []any{FrontendPR{PullRequest: heldRunsPR22870(tc.labels...)}}, Ownership: tc.ownership}
			if n := restageParkedPROwnership(&repo, func(github.PullRequest) string { return heldRunsReason22870() }); n != 0 {
				t.Fatalf("changed %d decisions, want 0", n)
			}
		})
	}
}
