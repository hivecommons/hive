package dashboard

import (
	"slices"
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

// One adopt offer per row, on the co-occurring payload a 072 ask row really
// sends: the policy ask (adoption.action decide:adopt) and the takeover clock
// (takeover.adopt_now) are two spellings of the same offer, and both decision
// options read "Adopt now" while posting different payloads (the takeover's
// adds force). The popover lists the takeover's entry alone; the policy
// duplicate returns once the takeover's offer is spent or not live.
func TestDecisionForAdoptionOneAdoptOfferWithLiveTakeover(t *testing.T) {
	now := time.Date(2026, 12, 21, 23, 30, 0, 0, time.UTC)
	since := now.Add(-26 * time.Hour)
	base := StageTrackerItem{
		Kind: "pr", Repo: "hivecommons/hive", Number: 25866, Author: "hanthor",
		Head: "abc123", Stage: stagelabels.ReturnedToContributor.Number(), StageSince: &since,
		Adoption: &StageTrackerAdoption{Author: "hanthor", Due: true, BlockedBy: stagelabels.AdoptBlockedAuthorMaintainer,
			Action: decisionActionAdopt, Policy: config.AdoptionMaintainerPolicyAsk, Since: &since},
	}
	adoptOptions := func(d *StageTrackerDecision) (actions []string, enabled []string) {
		for _, o := range d.Options {
			if o.Action == decisionActionAdopt || o.Action == decisionActionAdoptNow {
				actions = append(actions, o.Action)
				if o.Enabled {
					enabled = append(enabled, o.Action)
				}
			}
		}
		return actions, enabled
	}

	// The takeover offer is live: only its decide:adopt-now is listed.
	live := base
	live.Takeover = &StageTrackerTakeover{Author: "hanthor", AdoptNow: true, GraceElapsed: true}
	actions, enabled := adoptOptions(decisionForAdoption(live, false, now))
	if len(actions) != 1 || actions[0] != decisionActionAdoptNow {
		t.Fatalf("live takeover: adopt options = %v, want exactly [%s]", actions, decisionActionAdoptNow)
	}
	if len(enabled) != 1 || enabled[0] != decisionActionAdoptNow {
		t.Fatalf("live takeover: enabled adopt options = %v, want [%s]", enabled, decisionActionAdoptNow)
	}

	// Spent (forced_by records the press): the takeover lists none, so the
	// policy ask is the one offer again.
	spent := base
	spent.Takeover = &StageTrackerTakeover{Author: "hanthor", AdoptNow: true, ForcedBy: "clubanderson", GraceElapsed: true}
	actions, _ = adoptOptions(decisionForAdoption(spent, false, now))
	if len(actions) != 1 || actions[0] != decisionActionAdopt {
		t.Fatalf("spent takeover: adopt options = %v, want exactly [%s]", actions, decisionActionAdopt)
	}

	// Not live (a disabled reason, no forced press): the policy ask is the
	// one offer; the takeover's disabled duplicate is not listed either.
	// The skip is that entry alone: the takeover's other options (reroute)
	// still list, so suppressing the adopt duplicate does not lose the
	// takeover's remaining answers.
	off := base
	off.Takeover = &StageTrackerTakeover{Author: "hanthor", AdoptNowReason: takeoverAdoptNowDisabledOff, Reroute: true, GraceElapsed: true}
	offD := decisionForAdoption(off, false, now)
	actions, _ = adoptOptions(offD)
	if len(actions) != 1 || actions[0] != decisionActionAdopt {
		t.Fatalf("takeover off: adopt options = %v, want exactly [%s]", actions, decisionActionAdopt)
	}
	if !slices.ContainsFunc(offD.Options, func(o StageTrackerDecisionOption) bool { return o.Action == decisionActionReroute }) {
		t.Fatalf("takeover off: the takeover's reroute option was lost with the adopt duplicate: %+v", offD.Options)
	}

	// No takeover at all: the ask keeps its own entry (the #14524 shape).
	actions, _ = adoptOptions(decisionForAdoption(base, false, now))
	if len(actions) != 1 || actions[0] != decisionActionAdopt {
		t.Fatalf("no takeover: adopt options = %v, want exactly [%s]", actions, decisionActionAdopt)
	}
}
