package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// churnTestStash is a card stash whose contributor queue withholds
// acme/widgets#7 under reason.
func churnTestStash(reason string) *cardStash {
	return &cardStash{withheld: map[string]AdmissionWithheldItem{
		cardStashKey("acme/widgets", 7): {
			Repo: "acme/widgets", Number: 7, Key: "acme/widgets#7", Reason: reason,
			Detail: "An issue with 3 merged and 1 closed PRs needs a maintainer to say what is left",
		},
	}}
}

func churnTestRow(stage stagelabels.Stage) StageTrackerItem {
	return StageTrackerItem{Kind: "issue", Repo: "acme/widgets", Number: 7, Stage: stage.Number(),
		Caption: "Triaged and eligible; waiting for the scanner to pick it up", Actor: "scanner"}
}

// hivecommons/hive#25797: an actionable issue the contributor queue
// withholds for issue_churn waits on a maintainer, so its row must say so
// instead of "waiting for the scanner to pick it up".
func TestStageTrackerIssueChurnRowNamesTheMaintainer(t *testing.T) {
	it := churnTestRow(stagelabels.Actionable)
	stageTrackerApplyIssueChurn(&it, churnTestStash(contributorAdmissionReasonIssueChurn), "acme/widgets")
	if strings.Contains(it.Caption, "waiting for the scanner") {
		t.Fatalf("caption = %q, want no scanner wait on an issue_churn row", it.Caption)
	}
	if !strings.Contains(it.Caption, "3 merged and 1 closed") || !strings.Contains(it.Caption, "give it back to agents") {
		t.Fatalf("caption = %q, want the churn counts and the hand-back answer", it.Caption)
	}
	if it.Actor != "maintainer" {
		t.Fatalf("actor = %q, want maintainer", it.Actor)
	}
	if a := stageTrackerStageActor(it, nil, time.Now()); a.Kind != StageActorHuman {
		t.Fatalf("stage actor = %q (%q), want %q", a.Kind, a.Why, StageActorHuman)
	}
	// hivecommons/hive#26501: the maintainer's turn, with the reason the
	// caption names, so the chip, the chevron word and the waiting-on-you
	// list agree with it.
	why := stageTrackerNeedsHumanWhyFor(it)
	if why == nil || why.Source != needsHumanSourceIssueChurn || !strings.Contains(why.Reason, "3 merged and 1 closed") {
		t.Fatalf("needs human why = %+v, want the issue-churn source with the churn detail", why)
	}
}

// The post-pass touches only actionable issue rows withheld for issue_churn.
func TestStageTrackerIssueChurnLeavesOtherRowsAlone(t *testing.T) {
	cases := []struct {
		name  string
		stash *cardStash
		stage stagelabels.Stage
	}{
		{"no stash", nil, stagelabels.Actionable},
		{"other withheld reason", churnTestStash(withheldReasonUmbrella), stagelabels.Actionable},
		{"claimed row", churnTestStash(contributorAdmissionReasonIssueChurn), stagelabels.Claimed},
	}
	for _, tc := range cases {
		it := churnTestRow(tc.stage)
		stageTrackerApplyIssueChurn(&it, tc.stash, "acme/widgets")
		if it.Caption != "Triaged and eligible; waiting for the scanner to pick it up" || it.Actor != "scanner" {
			t.Errorf("%s: caption %q actor %q changed", tc.name, it.Caption, it.Actor)
		}
	}
}

// The churn row's reason reads as a person's check, and its decision leads
// with the close so the maintainer's answer is inline, not behind the menu.
func TestStageTrackerIssueChurnHumanReasonAndDecision(t *testing.T) {
	it := churnTestRow(stagelabels.Actionable)
	stageTrackerApplyIssueChurn(&it, churnTestStash(contributorAdmissionReasonIssueChurn), "acme/widgets")
	a := stageTrackerStageActor(it, nil, time.Now())
	if got := stageTrackerHumanReason(it, a); got != "check if it is finished" {
		t.Fatalf("human reason = %q, want %q", got, "check if it is finished")
	}
	d := stageTrackerDecisionNeededWith(it, nil, "", time.Now(), blockerOptionsContext{})
	if d == nil || len(d.Options) == 0 || !d.Options[0].Lead || d.Options[0].Action != decisionActionCloseIssue {
		t.Fatalf("decision = %+v, want a lead close-issue option", d)
	}
	// hivecommons/hive#26501: the hand-back sits next to Close, so a row
	// with work left has an answer other than closing.
	var giveBack *StageTrackerDecisionOption
	for i := range d.Options {
		if d.Options[i].Action == decisionActionGiveBackToAgents {
			giveBack = &d.Options[i]
		}
	}
	if giveBack == nil || !giveBack.Enabled || !strings.Contains(giveBack.Consequence, churnTriagedMarker) {
		t.Fatalf("give-back option = %+v, want an enabled option that applies %q", giveBack, churnTriagedMarker)
	}
	if !strings.Contains(d.Question, "give it back to agents") {
		t.Fatalf("question = %q, want the hand-back answer named", d.Question)
	}
}
