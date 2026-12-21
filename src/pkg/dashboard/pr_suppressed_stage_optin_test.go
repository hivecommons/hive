package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

func TestOptInOnlySuppressedNeedsDecisionPRIsDecide(t *testing.T) {
	pr := cardPR(22435, "clubanderson", "dco-signoff: yes", "approved", "size/XXL")
	facts := cardStageFacts{Stage: stagelabels.NeedsDecision, Reason: "hive-signoff-attribution", EnteredAt: cardTestNow.Add(-time.Hour), LabelsSuppressed: true, LabelsSuppressedReason: "needs-opt-in-label — #22435 carries none of hive-review; stage_label needs the label at L5"}
	got := decidePRCard(cardPRRow{repoFull: cardTestRepo, pr: pr}, cardTestInputs(cardStageStash(22435, facts)))
	if got.Key != cardBandDecide || got.Group != cardGroupYourTurn || got.ReasonCode != "stage:085:labels_suppressed" {
		t.Fatalf("opt-in-only suppressed 085: %+v, want Decide stage:085:labels_suppressed", got)
	}

	other := facts
	other.LabelsSuppressedReason = "backfill-off — #22435 predates first_seen"
	got = decidePRCard(cardPRRow{repoFull: cardTestRepo, pr: pr}, cardTestInputs(cardStageStash(22435, other)))
	if got.Key != cardBandWritebackSuppressed {
		t.Fatalf("backfill-off suppressed 085: %+v, want WritebackSuppressed", got)
	}

	// The stamp alone also carries the recorded stage when facts are unavailable.
	stamped := withSuppressedStage(pr, stagelabels.NeedsDecision.Label())
	got = decidePRCard(cardPRRow{repoFull: cardTestRepo, pr: stamped, suppressedStage: stagelabels.NeedsDecision.Label(), suppressedStageReason: facts.LabelsSuppressedReason}, cardTestInputs(nil))
	if got.Key != cardBandDecide || got.Group != cardGroupYourTurn || got.ReasonCode != "stage:085:labels_suppressed" {
		t.Fatalf("stamped opt-in-only suppressed 085: %+v, want Decide stage:085:labels_suppressed", got)
	}

	// The recorded stage takes precedence over a stale label on GitHub.
	pr.Labels = append(pr.Labels, stagelabels.AdoptedByHive.Label())
	got = decidePRCard(cardPRRow{repoFull: cardTestRepo, pr: pr}, cardTestInputs(cardStageStash(22435, facts)))
	if got.Key != cardBandDecide || got.ReasonCode != "stage:085:labels_suppressed" {
		t.Fatalf("stale 074 label with opt-in-only suppressed 085: %+v, want Decide", got)
	}
}

func TestOptInOnlySuppressedPROwnership(t *testing.T) {
	for _, tc := range []struct {
		name  string
		pr    github.PullRequest
		stage stagelabels.Stage
		code  string
		band  string
	}{
		{"decision", personPR11565(), stagelabels.NeedsDecision, OwnershipReasonParkedNeedsDecision, cardBandDecide},
		{"approval", refusalPR(), stagelabels.ReviewPending, OwnershipReasonReviewDecision, cardBandApprove},
	} {
		t.Run(tc.name, func(t *testing.T) {
			fp := FrontendPR{PullRequest: tc.pr, SuppressedStage: tc.stage.Label(), SuppressedStageReason: "needs-opt-in-label — missing hive-review"}
			repos := []FrontendRepo{{Name: "r", Full: "o/r", OpenPrs: []any{fp}}}
			decideRepoOwnership(repos, config.DashboardIssueBandsConfig{}, ownershipEnv11565(5))
			got := repos[0].Ownership[ownershipKey(ownershipKindPR, tc.pr.Number)]
			if !got.YourTurn || got.ReasonCode != tc.code || !strings.Contains(got.Reason, "the write-back gate kept the label off GitHub") {
				t.Fatalf("ownership = %+v, want your turn (%s) with suppressed stage note", got, tc.code)
			}
			entry, _ := frontendPullRequest(fp)
			band := decidePRCard(cardPRRow{repoFull: "o/r", pr: entry.pr, ownership: &got, suppressedStage: fp.SuppressedStage, suppressedStageReason: fp.SuppressedStageReason}, cardTestInputs(nil))
			if band.Key != tc.band || band.Group != cardGroupYourTurn {
				t.Fatalf("card = %+v, want %s in Your turn", band, tc.band)
			}
		})
	}
}
