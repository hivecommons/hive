package dashboard

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#25710: seen on knuckle (hive v6) on 2026-12-20. A
// dependency bot's PR parked at 070 got the row-level Adopt offer (#24311),
// which exists only under maintainer_policy adopt, and the decision said the
// bot "maintains this repository" and that "maintainer_policy is ask".
func TestDecisionForAdoptionRowOfferDoesNotClaimMaintainer(t *testing.T) {
	now := time.Date(2026, 12, 20, 22, 21, 0, 0, time.UTC)
	since := now.Add(-45 * time.Hour)
	it := StageTrackerItem{
		Kind: "pr", Repo: "projectbluefin/utah", Number: 2101, Author: "mergeraptor[bot]",
		Head: "abc123", Stage: stagelabels.Fixing.Number(), StageSince: &since,
		Adoption: &StageTrackerAdoption{Author: "mergeraptor[bot]", Due: true, Action: decisionActionAdopt,
			ReleaseAction: decisionActionReleaseQueue, Policy: config.AdoptionMaintainerPolicyAdopt, Since: &since},
	}
	d := decisionForAdoption(it, false, now)
	wantQ := "@mergeraptor[bot] has had no live lane for 45h, so nothing is moving this PR; adopt the PR? The hive would take it over as it does any contributor's (the author's commits and sign-off are kept)."
	if d.Question != wantQ {
		t.Fatalf("question = %q, want %q", d.Question, wantQ)
	}
	wantB := "No live lane is working on this PR, and the hive does not adopt a PR at this stage on its own; a person decides."
	if d.Blocker != wantB {
		t.Fatalf("blocker = %q, want %q", d.Blocker, wantB)
	}
	if d.BlockerReason != "adoption:lane-offline" {
		t.Fatalf("blocker_reason = %q, want %q", d.BlockerReason, "adoption:lane-offline")
	}
	if len(d.Options) == 0 || d.Options[0].Action != decisionActionAdopt || !d.Options[0].Enabled {
		t.Fatalf("first option must be an enabled %s: %+v", decisionActionAdopt, d.Options)
	}

	// The maintainer ask (#14524) keeps its wording.
	ask := it
	askAdoption := *it.Adoption
	askAdoption.BlockedBy, askAdoption.Policy = stagelabels.AdoptBlockedAuthorMaintainer, config.AdoptionMaintainerPolicyAsk
	ask.Adoption = &askAdoption
	d = decisionForAdoption(ask, false, now)
	wantAsk := "@mergeraptor[bot] maintains this repository and has been offline for 45h; adopt the PR? The hive would take it over as it does any contributor's (the author's commits and sign-off are kept)."
	if d.Question != wantAsk || d.BlockerReason != "adoption:author-is-maintainer" {
		t.Fatalf("maintainer ask changed: question=%q reason=%q", d.Question, d.BlockerReason)
	}
}
