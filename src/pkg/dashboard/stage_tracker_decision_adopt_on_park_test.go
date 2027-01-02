package dashboard

import (
	"slices"
	"testing"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/rebasemerge"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#24247: a red contributor PR parked at 085 has no adopt path
// today because adoption is only a 074 action. When the stage-074 machinery
// can take the head over, the decision vocabulary must offer the same adopt
// action (decide:adopt).
func TestDecisionParkOffersAdoptWhenAdoptable(t *testing.T) {
	base := StageTrackerItem{Kind: "pr", Repo: "hivecommons/hive", Number: 24094,
		Stage: stagelabels.NeedsDecision.Number(), StageSlug: stagelabels.NeedsDecision.Slug(), Head: "abc123"}
	hasAdopt := func(d *StageTrackerDecision) bool {
		if d == nil {
			return false
		}
		for _, o := range d.Options {
			// The record-creating, supersession-driving adopt action.
			if o.Action == decisionActionAdoptNow && o.Enabled {
				return true
			}
		}
		return false
	}

	adoptable := base
	adoptable.Adoptable = true
	if d := decisionForPR(adoptable, nil, "sentinel", false); !hasAdopt(d) {
		t.Fatalf("an adoptable 085 PR must offer adopt: %+v", d)
	}
	if d := decisionForPR(base, nil, "sentinel", false); hasAdopt(d) {
		t.Fatalf("a non-adoptable 085 PR must not offer adopt: %+v", d)
	}
	held := adoptable
	held.Adoptable, held.Modifiers = true, []string{modHold}
	if d := decisionForPR(held, nil, "sentinel", true); hasAdopt(d) {
		t.Fatalf("a held PR must not offer an enabled adopt: %+v", d)
	}
}

// The unclaimed-queue release (hivecommons/hive#25040) rides the park's
// adopt gate: offered wherever the adopt action is, never where it is not.
func TestDecisionParkOffersReleaseWithAdopt(t *testing.T) {
	base := StageTrackerItem{Kind: "pr", Repo: "hivecommons/hive", Number: 24094,
		Stage: stagelabels.NeedsDecision.Number(), StageSlug: stagelabels.NeedsDecision.Slug(), Head: "abc123"}
	hasRelease := func(d *StageTrackerDecision) bool {
		if d == nil {
			return false
		}
		for _, o := range d.Options {
			if o.Action == decisionActionReleaseQueue && o.Enabled {
				return true
			}
		}
		return false
	}
	adoptable := base
	adoptable.Adoptable = true
	d := decisionForPR(adoptable, nil, "sentinel", false)
	if !hasRelease(d) {
		t.Fatalf("an adoptable 085 PR must offer the release next to adopt: %+v", d)
	}
	// Next to adopt means the slot right after it, not merely somewhere
	// later in the list.
	ai := slices.IndexFunc(d.Options, func(o StageTrackerDecisionOption) bool { return o.Action == decisionActionAdoptNow })
	ri := slices.IndexFunc(d.Options, func(o StageTrackerDecisionOption) bool { return o.Action == decisionActionReleaseQueue })
	if ai < 0 || ri != ai+1 {
		t.Fatalf("the release must sit right after Adopt (adopt=%d release=%d): %+v", ai, ri, d.Options)
	}
	if d := decisionForPR(base, nil, "sentinel", false); hasRelease(d) {
		t.Fatalf("a non-adoptable 085 PR must not offer the release: %+v", d)
	}
	held := adoptable
	held.Adoptable, held.Modifiers = true, []string{modHold}
	if d := decisionForPR(held, nil, "sentinel", true); hasRelease(d) {
		t.Fatalf("a held PR must not offer an enabled release: %+v", d)
	}
}

// The adopt gate reuses the stage-074 rules: adoption on, maintainer policy
// adopt, a head the hive can push (same-repo, or a fork the author allows
// maintainer edits), not a person's PR.
func TestStageTrackerAdoptableOnPark(t *testing.T) {
	clock := stageTrackerAdoptionClock{Enabled: true}
	base := StageTrackerItem{Kind: "pr", AuthorKind: authorKindClanker, Head: "abc123"}
	cases := []struct {
		name  string
		it    StageTrackerItem
		clock stageTrackerAdoptionClock
		pol   string
		want  bool
	}{
		{"same-repo clanker", base, clock, config.AdoptionMaintainerPolicyAdopt, true},
		{"editable fork", func() StageTrackerItem { i := base; i.FromFork, i.MaintainerCanModify = true, true; return i }(), clock, config.AdoptionMaintainerPolicyAdopt, true},
		{"fork without maintainer edits", func() StageTrackerItem { i := base; i.FromFork = true; return i }(), clock, config.AdoptionMaintainerPolicyAdopt, false},
		{"adoption off", base, stageTrackerAdoptionClock{}, config.AdoptionMaintainerPolicyAdopt, false},
		{"maintainer policy never", base, clock, config.AdoptionMaintainerPolicyNever, false},
		{"a person's PR (forced adopt)", func() StageTrackerItem { i := base; i.AuthorKind = authorKindHuman; return i }(), clock, config.AdoptionMaintainerPolicyAdopt, true},
	}
	for _, tc := range cases {
		if got := stageTrackerAdoptable(tc.it, stagelabels.Record{}, false, tc.clock, tc.pol); got != tc.want {
			t.Errorf("%s: adoptable = %v, want %v", tc.name, got, tc.want)
		}
	}
}

// hivecommons/hive#24247: an adoption queued or already recorded is the
// hive's work now, so the item leaves the "waiting on you" count at once.
func TestAdoptionQueuedLeavesTheYourTurnCount(t *testing.T) {
	base := StageTrackerItem{Kind: "pr", Repo: "o/r", Number: 7, Stage: stagelabels.ReturnedToContributor.Number(),
		Author: "x", Adoption: &StageTrackerAdoption{Author: "x", Due: true}}
	if kind, _ := stageTrackerWaitKind(base); kind != waitKindReturnedOffline {
		t.Fatalf("an adoption that is merely due must still wait on the operator, got %q", kind)
	}
	queued := base
	queued.AdoptionQueued = true
	if kind, _ := stageTrackerWaitKind(queued); kind != "" {
		t.Fatalf("a queued adoption still counted as a person's wait: %q", kind)
	}
	adopted := base
	adopted.Adopted = true
	if kind, _ := stageTrackerWaitKind(adopted); kind != "" {
		t.Fatalf("an adopted item still counted as a person's wait: %q", kind)
	}
}

// hivecommons/hive#28704: a person's PR parked at 085 with reason
// contributor-lane:workflow-path is Adoptable, but adoption refuses to
// publish its workflow edits. Adopt now is disabled with the reason and
// the ways out; Release to the fix queue, the answer that works there,
// stays enabled.
func TestDecisionParkWorkflowFencedKeepsReleaseDisablesAdopt(t *testing.T) {
	it := StageTrackerItem{Kind: "pr", Repo: "o/r", Number: 1473,
		Stage: stagelabels.NeedsDecision.Number(), StageSlug: stagelabels.NeedsDecision.Slug(), Head: "7766ead2",
		Reason: "contributor-lane:workflow-path", Adoptable: true, AdoptFenced: true}
	d := decisionForPR(it, nil, "sentinel", false)
	if d == nil {
		t.Fatal("no decision")
	}
	adopt := decisionOptionByAction(t, d, decisionActionAdoptNow)
	if adopt.Enabled || adopt.ReasonIfDisabled != takeoverAdoptNowDisabledWorkflowPath {
		t.Fatalf("fenced head's Adopt now = %+v, want disabled with the workflow-path reason", adopt)
	}
	if release := decisionOptionByAction(t, d, decisionActionReleaseQueue); !release.Enabled {
		t.Fatalf("fenced head lost Release to the fix queue: %+v", d.Options)
	}
	it.AdoptFenced = false
	if adopt := decisionOptionByAction(t, decisionForPR(it, nil, "sentinel", false), decisionActionAdoptNow); !adopt.Enabled {
		t.Fatalf("an unfenced adoptable head must keep an enabled Adopt now: %+v", adopt)
	}
}

// hivecommons/hive#28704: the rebase-failed-twice lead offers adopt into a
// fresh branch, but on a head known to edit a fenced file that adoption is
// one the endpoint refuses. The lead stays in the list, disabled with the
// reason, instead of re-offering the refused decision.
func TestDecisionParkRebaseFailedTwiceFencedDisablesAdopt(t *testing.T) {
	it := StageTrackerItem{Kind: "pr", Repo: "o/r", Number: 14947,
		Stage: stagelabels.NeedsDecision.Number(), StageSlug: stagelabels.NeedsDecision.Slug(), Head: "bc3a6ea",
		Reason: stagelabels.LaneReasonRebaseFailedTwice, Adoptable: true, AdoptFenced: true}
	d := decisionForPR(it, nil, "", false)
	if d == nil {
		t.Fatal("no decision")
	}
	adopt := decisionOptionByAction(t, d, decisionActionAdopt)
	if adopt.Label != rebasemerge.OptionAdoptFreshLabel {
		t.Fatalf("rebase-failed-twice lead = %+v, want the adopt-into-fresh-branch lead", adopt)
	}
	if adopt.Enabled || adopt.ReasonIfDisabled != takeoverAdoptNowDisabledWorkflowPath {
		t.Fatalf("fenced head's adopt lead = %+v, want disabled with the workflow-path reason", adopt)
	}
	it.AdoptFenced = false
	if adopt := decisionOptionByAction(t, decisionForPR(it, nil, "", false), decisionActionAdopt); !adopt.Enabled {
		t.Fatalf("an unfenced rebase-failed-twice head must keep an enabled adopt lead: %+v", adopt)
	}
}

// hivecommons/hive#28704: the fixer-exhausted lead's adopt answer gets the
// same fence: offered disabled with the reason on a head known to edit a
// fenced file, enabled on a clean one.
func TestDecisionParkFixerExhaustedFencedDisablesAdopt(t *testing.T) {
	it := StageTrackerItem{Kind: "pr", Repo: "o/r", Number: 95,
		Stage: stagelabels.NeedsDecision.Number(), StageSlug: stagelabels.NeedsDecision.Slug(), Head: "deadbee",
		Reason: "fixer-exhausted:6", Adoptable: true, AdoptFenced: true}
	d := decisionForPR(it, nil, "", false)
	if d == nil {
		t.Fatal("no decision")
	}
	adopt := decisionOptionByAction(t, d, decisionActionAdopt)
	if adopt.Label != decisionLabelAdoptNow {
		t.Fatalf("fixer-exhausted adopt = %+v, want the Adopt now label", adopt)
	}
	if adopt.Enabled || adopt.ReasonIfDisabled != takeoverAdoptNowDisabledWorkflowPath {
		t.Fatalf("fenced head's fixer-exhausted adopt = %+v, want disabled with the workflow-path reason", adopt)
	}
	it.AdoptFenced = false
	if adopt := decisionOptionByAction(t, decisionForPR(it, nil, "", false), decisionActionAdopt); !adopt.Enabled {
		t.Fatalf("an unfenced fixer-exhausted head must keep an enabled adopt: %+v", adopt)
	}
}
