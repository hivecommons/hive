package dashboard

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github/automerge"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#24311: PR #24311 sat at stage/070-fixing (a "let hive
// decide" direction projected it there) while its contributor clanker was
// offline. The activity monitor showed no Adopt: stage 070 was not an adopt
// park, the row only carries an Adopt when `adoption` is set, and a recorded
// fork-rehome-refused hid the operator's choice even on an editable fork.
// The invariants pinned here:
//
//   - an item at a park with no live lane offers adopt;
//   - an item whose lane is live does not;
//   - adoption disabled does not;
//   - a fork without maintainer edits does not.
func adoptOfflineLaneFixture(clankerOnline bool) (StageTrackerItem, func(string) (automerge.ContributorPresence, bool)) {
	since := time.Date(2026, 12, 16, 6, 0, 0, 0, time.UTC)
	it := StageTrackerItem{
		Kind: "pr", Repo: "hivecommons/hive", Number: 24311, Author: "thatguywob",
		AuthorKind: authorKindClanker, Head: "49f7c93",
		Stage: stagelabels.Fixing.Number(), StageSince: &since,
		FromFork: true, MaintainerCanModify: true,
	}
	presence := func(login string) (automerge.ContributorPresence, bool) {
		if login != "thatguywob" {
			return automerge.ContributorPresence{}, false
		}
		return automerge.ContributorPresence{Registered: true, Online: clankerOnline, LastSeen: since.Add(-3 * time.Hour)}, true
	}
	return it, presence
}

func TestStageTrackerAdoptOfferedAtDeadLanePark(t *testing.T) {
	now := time.Date(2026, 12, 16, 9, 0, 0, 0, time.UTC)
	clock := stageTrackerAdoptionClock{Enabled: true}
	it, presence := adoptOfflineLaneFixture(false)

	// Stage 070 is the park #24311 was stranded on; 071/072/074/085 are the
	// other parks a dead lane can strand.
	for _, stage := range []stagelabels.Stage{
		stagelabels.Fixing, stagelabels.NeedsAuthor, stagelabels.ReturnedToContributor,
		stagelabels.AdoptedByHive, stagelabels.NeedsDecision,
	} {
		parked := it
		parked.Stage = stage.Number()
		got := stageTrackerAdoptRowOffer(parked, stagelabels.Record{}, false, presence, clock, config.AdoptionMaintainerPolicyAdopt, now)
		if got == nil || !got.Due || got.Action != decisionActionAdopt {
			t.Fatalf("stage %s with a dead lane must offer adopt, got %+v", stage, got)
		}
	}
	if !stageTrackerAdoptParkStage(stagelabels.Fixing.Number()) {
		t.Fatal("stage 070 fixing is not an adopt park")
	}

	// A live lane progresses the item on its own: no takeover.
	_, online := adoptOfflineLaneFixture(true)
	if got := stageTrackerAdoptRowOffer(it, stagelabels.Record{}, false, online, clock, config.AdoptionMaintainerPolicyAdopt, now); got != nil {
		t.Fatalf("a live lane must not offer adopt, got %+v", got)
	}

	// Adoption off, or a policy that is not adopt, offers nothing.
	if got := stageTrackerAdoptRowOffer(it, stagelabels.Record{}, false, presence, stageTrackerAdoptionClock{}, config.AdoptionMaintainerPolicyAdopt, now); got != nil {
		t.Fatalf("adoption disabled offered adopt: %+v", got)
	}
	for _, policy := range []string{config.AdoptionMaintainerPolicyNever, config.AdoptionMaintainerPolicyAsk} {
		if got := stageTrackerAdoptRowOffer(it, stagelabels.Record{}, false, presence, clock, policy, now); got != nil {
			t.Fatalf("maintainer policy %q offered adopt: %+v", policy, got)
		}
	}

	// A person's PR has no clanker lane to be offline: the forced Adopt now
	// stays on the decision park, not the row.
	human := it
	human.AuthorKind = authorKindHuman
	if got := stageTrackerAdoptRowOffer(human, stagelabels.Record{}, false, presence, clock, config.AdoptionMaintainerPolicyAdopt, now); got != nil {
		t.Fatalf("a person's PR offered the row adopt: %+v", got)
	}
}

// A fork without maintainer edits stays outside the adopt machinery, while an
// editable fork is adoptable even after the engine declined an in-place push
// on an earlier pass: an operator's adopt supersedes it into a hive copy.
func TestStageTrackerAdoptableEditableForkAfterRefusal(t *testing.T) {
	clock := stageTrackerAdoptionClock{Enabled: true}
	it, _ := adoptOfflineLaneFixture(false)
	rec := stagelabels.Record{ForkRehomeRefusedHead: it.Head}

	if !stageTrackerAdoptable(it, rec, true, clock, config.AdoptionMaintainerPolicyAdopt) {
		t.Fatal("an editable fork declined in place must stay adoptable by the operator")
	}
	locked := it
	locked.MaintainerCanModify = false
	if stageTrackerAdoptable(locked, stagelabels.Record{}, false, clock, config.AdoptionMaintainerPolicyAdopt) {
		t.Fatal("a fork without maintainer edits must not be adoptable")
	}
}
