package dashboard

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github/automerge"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#25168: PR #25168 sat at 072 with changes requested, its
// author offline 56m and its clanker's fix dispatch handed out but never
// leased and never pushed. The row's `rework` read "in_progress (evidence:
// claim)" off that dispatch, so stageTrackerReworkHeld said the lane held
// the rework and every takeover surface — Adopt now, Reroute, Release to
// the fix queue — was disabled on a PR nobody was working. The dispatch is
// what aged out (fixqueue.Scheduler.LiveInFlight); these invariants are the
// tracker side of it:
//
//   - a rework held by a live dispatch still blocks adoption (mid-work);
//   - once that evidence is gone, an offline author's PR offers Adopt;
//   - an online author keeps their turn;
//   - a fork that cannot be adopted in place still does not offer it (the
//     operator's forced decision supersedes it instead of parking).
func adoptLaneHoldFixture() (StageTrackerItem, func(string) (automerge.ContributorPresence, bool)) {
	since := time.Date(2026, 12, 19, 9, 47, 53, 0, time.UTC)
	it := StageTrackerItem{
		Kind: "pr", Repo: "hivecommons/hive", Number: 25168, Author: "kellyaa",
		AuthorKind: authorKindClanker, Head: "dfeee12e",
		Stage: stagelabels.ReturnedToContributor.Number(), StageSince: &since,
	}
	presence := func(login string) (automerge.ContributorPresence, bool) {
		if login != "kellyaa" {
			return automerge.ContributorPresence{}, false
		}
		return automerge.ContributorPresence{Registered: true, Online: false, LastSeen: since.Add(-56 * time.Minute)}, true
	}
	return it, presence
}

func TestAdoptLaneHoldLiftsWhenTheDispatchIsGone(t *testing.T) {
	now := time.Date(2026, 12, 19, 16, 0, 0, 0, time.UTC)
	clock := stageTrackerAdoptionClock{Enabled: true}
	it, presence := adoptLaneHoldFixture()

	// The zombie evidence: a fix dispatch that still reads in_progress.
	held := it
	held.Rework = &StageTrackerRework{State: reworkStateInProgress, Evidence: reworkEvidenceClaim, Actor: "kellyaa"}
	if why := stageTrackerAdoptOfferHeld(held); why != stageTrackerAdoptHeldLane {
		t.Fatalf("a live dispatch must hold the lane, got %q", why)
	}
	if got := stageTrackerAdoptRowOffer(held, stagelabels.Record{}, false, presence, clock, config.AdoptionMaintainerPolicyAdopt, now); got != nil {
		t.Fatalf("a live dispatch must not offer adopt, got %+v", got)
	}

	// The dispatch aged out (never leased past the acceptance window, or its
	// lease expired): FixWorkFor now reports no in-flight work, the rework
	// falls back to "requested, no evidence", and the offline author's PR is
	// take-over-able again.
	dead := it
	dead.Rework = &StageTrackerRework{State: reworkStateRequested, Actor: "kellyaa"}
	if why := stageTrackerAdoptOfferHeld(dead); why != "" {
		t.Fatalf("a dead dispatch must not hold the lane, got %q", why)
	}
	got := stageTrackerAdoptRowOffer(dead, stagelabels.Record{}, false, presence, clock, config.AdoptionMaintainerPolicyAdopt, now)
	if got == nil || !got.Due || got.Action != decisionActionAdopt || got.ReleaseAction != decisionActionReleaseQueue {
		t.Fatalf("an offline author past the window must offer adopt, got %+v", got)
	}

	// An online author is working their own turn: no takeover.
	_, online := adoptLaneHoldFixture()
	onlinePresence := func(login string) (automerge.ContributorPresence, bool) {
		p, ok := online(login)
		p.Online = true
		return p, ok
	}
	if got := stageTrackerAdoptRowOffer(dead, stagelabels.Record{}, false, onlinePresence, clock, config.AdoptionMaintainerPolicyAdopt, now); got != nil {
		t.Fatalf("an online author keeps their turn, got %+v", got)
	}

	// A fork the hive cannot push to is not adoptable in place, dead
	// dispatch or not: the operator's forced decision supersedes it into a
	// hive copy instead of parking it.
	fork := dead
	fork.FromFork, fork.MaintainerCanModify = true, false
	if stageTrackerAdoptable(fork, stagelabels.Record{}, false, clock, config.AdoptionMaintainerPolicyAdopt) {
		t.Fatal("a fork without maintainer edits is not adoptable in place")
	}
	if got := stageTrackerAdoptRowOffer(fork, stagelabels.Record{}, false, presence, clock, config.AdoptionMaintainerPolicyAdopt, now); got != nil {
		t.Fatalf("an unadoptable fork must not offer in-place adopt, got %+v", got)
	}
}
