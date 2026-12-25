package dashboard

import (
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#26501: an issue the ONE admission ladder withholds must
// never say it is waiting for the scanner — no scanner will ever take it.
// The caption, the chevron's actor and the next-move line each name what
// holds the issue and what releases it.

func withheldTestRow(caption string) *StageTrackerItem {
	return &StageTrackerItem{Kind: "issue", Repo: "acme/widgets", Number: 7, Stage: stagelabels.Actionable.Number(),
		Caption: caption, Actor: "scanner"}
}

func TestStageTrackerWithheldPresentationRewritesTheScannerWait(t *testing.T) {
	for _, tc := range []struct {
		name, wantCaption, wantActor string
		w                            AdmissionWithheldItem
		wantHuman                    bool
	}{
		{"merged PR claim asks the maintainer",
			"Withheld from agents — fixed by a merged pull request · close it, or say what is left",
			"maintainer", AdmissionWithheldItem{Reason: contributorAdmissionReasonMergedPRClaim}, true},
		{"open PR claim waits on the PR",
			"Withheld from agents — waiting for its open pull request to merge or close",
			"its PR", AdmissionWithheldItem{Reason: contributorAdmissionReasonOpenPRLinked}, false},
		{"in flight waits on the session",
			"Withheld from agents — an agent is working on it · free again when that session ends",
			"claimant", AdmissionWithheldItem{Reason: withheldReasonInFlight}, false},
		{"cooldown hands it out again",
			"Withheld from agents — paused after the last attempt · handed out again when the pause ends",
			"hive", AdmissionWithheldItem{Reason: withheldReasonCooldown}, false},
		{"umbrella without its badge says the ladder's words",
			"Withheld from agents — not handed out to agents: umbrella",
			"hive", AdmissionWithheldItem{Reason: withheldReasonUmbrella}, false},
	} {
		t.Run(tc.name, func(t *testing.T) {
			it := withheldTestRow("Triaged and eligible; waiting for the scanner to pick it up")
			it.Withheld = &StageTrackerWithheld{Reason: tc.w.Reason, Pill: stageTrackerWithheldPill(*it, tc.w)}
			stageTrackerWithheldPresentation(it, tc.w)
			if it.Caption != tc.wantCaption {
				t.Fatalf("caption = %q, want %q", it.Caption, tc.wantCaption)
			}
			if it.Actor != tc.wantActor {
				t.Fatalf("actor = %q, want %q", it.Actor, tc.wantActor)
			}
			if it.StageActor == nil || it.StageActor.Why == "" || strings.Contains(it.StageActor.Why, "scanner") {
				t.Fatalf("stage actor = %+v, want a next-move line that names the hold", it.StageActor)
			}
			if human := it.StageActor.Kind == StageActorHuman; human != tc.wantHuman {
				t.Fatalf("stage actor kind = %q, want human %v", it.StageActor.Kind, tc.wantHuman)
			}
		})
	}
}

// A row whose pill is empty because it shows the reason elsewhere (the
// umbrella badge) falls back to the ladder's own one-line English.
func TestStageTrackerWithheldPresentationFallsBackToTheReasonLabel(t *testing.T) {
	it := withheldTestRow("Triaged and eligible; waiting for the scanner to pick it up")
	it.Umbrella = "title-prefix"
	w := AdmissionWithheldItem{Reason: withheldReasonUmbrella}
	it.Withheld = &StageTrackerWithheld{Reason: w.Reason, Pill: stageTrackerWithheldPill(*it, w)}
	stageTrackerWithheldPresentation(it, w)
	if !strings.Contains(it.Caption, "Umbrella issue: the owner and the hive coordinate it") {
		t.Fatalf("caption = %q, want the ladder's umbrella sentence", it.Caption)
	}
}

// A row that already tells its own story keeps it: the churn caption and a
// covered row never carried the scanner wait.
func TestStageTrackerWithheldPresentationLeavesToldRowsAlone(t *testing.T) {
	for _, tc := range []struct {
		name, caption, kind string
		w                   AdmissionWithheldItem
	}{
		{"churn caption", "3 merged and 1 closed PRs — close it if it is done, or give it back to agents", "issue",
			AdmissionWithheldItem{Reason: contributorAdmissionReasonIssueChurn}},
		{"covered row", "An open PR #12 covers this issue", "issue", AdmissionWithheldItem{Reason: contributorAdmissionReasonOpenPRClaim}},
		{"PR row", "An agent has a PR under way; not yet opened", "pr", AdmissionWithheldItem{Reason: withheldReasonInFlight}},
	} {
		it := withheldTestRow(tc.caption)
		it.Kind = tc.kind
		stageTrackerWithheldPresentation(it, tc.w)
		if it.Caption != tc.caption || it.Actor != "scanner" || it.StageActor != nil {
			t.Errorf("%s: row changed: %q %q %+v", tc.name, it.Caption, it.Actor, it.StageActor)
		}
	}
}

// The actor word names who moves a withheld issue for every reason the
// ladder's pill vocabulary covers, and never the scanner.
func TestStageTrackerWithheldActor(t *testing.T) {
	for reason, want := range map[string]string{
		contributorAdmissionReasonMergedClaimStale:  "maintainer",
		contributorAdmissionReasonIssueChurn:        "maintainer",
		contributorAdmissionReasonCoveringPRStalled: "maintainer",
		contributorAdmissionReasonAwaitingTriage:    "maintainer",
		withheldReasonHumanOnly:                     "maintainer",
		contributorAdmissionReasonOpenPRClaim:       "its PR",
		contributorAdmissionReasonIssueClaim:        "claimant",
		withheldReasonInFlight:                      "claimant",
		withheldReasonOwnerWorking:                  "the owner",
		contributorAdmissionReasonClosesOnNextRun:   "the repository's workflow",
		withheldReasonDisabledRepo:                  "an operator",
		filterOperatorHold:                          "an operator",
		withheldReasonCooldown:                      "hive",
		"some-future-reason":                        "hive",
	} {
		if got := stageTrackerWithheldActor(reason); got != want || got == "scanner" {
			t.Errorf("%s: actor = %q, want %q", reason, got, want)
		}
	}
}
