package dashboard

import (
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/delegatedecision"
	"github.com/hivecommons/hive/pkg/github/automerge"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#24094 / #24152: "Ask author to fix CI" recorded a direction
// but the row stayed on "Needs human · decision" and the stall said only that
// CI was red. The row must enter an explicit deferred state naming the lane
// and when it was asked, then become adoptable past the author-silence window.
func TestStageTrackerDecidedDirectionWaitsThenAdopts(t *testing.T) {
	now := time.Date(2026, 12, 16, 0, 41, 47, 0, time.UTC)
	silence := 6 * time.Hour
	// The ledger entry the stall settled: a no-effect outcome, not applied.
	a := &StageTrackerOperatorAction{
		Action: operatorActionLetHiveDecide, Actor: "clubanderson",
		At: now.Add(-12 * time.Minute), Outcome: operatorActionOutcomeNoEffect,
		Verdict: string(delegatedecision.VerdictDirection), Rule: "fix-then-merge",
		HeadSHA: "feedfacefeedfacefeedfacefeedfacefeedface",
	}
	it := StageTrackerItem{
		Kind: "pr", Repo: "hivecommons/hive", Number: 24094,
		Stage: stagelabels.ReturnedToContributor.Number(), StageSlug: stagelabels.ReturnedToContributor.Slug(),
		Author: "Karibhou", AuthorKind: authorKindClanker,
		Head:               "feedfacefeedfacefeedfacefeedfacefeedface",
		Modifiers:          []string{modNeedsHuman, modNeedsDecision},
		DecisionNeeded:     &StageTrackerDecision{Question: "make CI green"},
		Reason:             "contributor-lane:changes-requested",
		LastOperatorAction: a,
	}
	s := &Server{}
	s.sweepState = func() automerge.SweepState { return automerge.SweepState{} }

	d := stageTrackerDecidedWith(it, automerge.SweepState{}, now, 30*time.Minute, false, silence)
	if d == nil || d.Effect != decidedEffectDeferred {
		t.Fatalf("decided = %+v, want deferred", d)
	}
	if d.Asked != "@Karibhou's clanker" {
		t.Errorf("asked = %q, want the clanker lane", d.Asked)
	}
	if d.WaitingSeconds != int64((12*time.Minute)/time.Second) || d.NewCommit || d.Adoptable {
		t.Errorf("waiting=%d new=%v adoptable=%v", d.WaitingSeconds, d.NewCommit, d.Adoptable)
	}
	if !strings.Contains(d.Text, "Asked @Karibhou's clanker at 00:29 UTC · waiting 12 min") {
		t.Errorf("deferred text = %q", d.Text)
	}

	// The row renders the deferred state, not "Needs human · decision".
	it.Decided = d
	stageTrackerProjectDecided(&it, d, automerge.SweepState{}, now)
	if it.DecisionNeeded != nil || contains(it.Modifiers, modNeedsHuman) || contains(it.Modifiers, modNeedsDecision) {
		t.Fatalf("stale Needs human state survived: %+v", it)
	}
	if !strings.Contains(it.Caption, "waiting 12 min") {
		t.Fatalf("caption = %q", it.Caption)
	}

	// Past the configurable window with no new commit, the row is adoptable.
	later := now.Add(6 * time.Hour)
	d2 := stageTrackerDecidedWith(it, automerge.SweepState{}, later, 30*time.Minute, false, silence)
	if d2 == nil || d2.Effect != decidedEffectAdoptable || !d2.Adoptable {
		t.Fatalf("decided past window = %+v, want adoptable", d2)
	}
	if !strings.Contains(d2.Text, "Author silent 6 h · adopt due to no response") {
		t.Errorf("adoptable text = %q", d2.Text)
	}
	it.Decided = d2
	stageTrackerProjectDecided(&it, d2, automerge.SweepState{}, later)
	if it.Adoption == nil || !it.Adoption.Due || it.Adoption.Action != decisionActionAdopt {
		t.Fatalf("adoptable row did not offer adoption: %+v", it.Adoption)
	}

	// A new commit ends the wait: the ask was carried out.
	newHead := it
	newHead.Head = "0123456789abcdef0123456789abcdef01234567"
	d3 := stageTrackerDecidedWith(newHead, automerge.SweepState{}, later, 30*time.Minute, false, silence)
	if d3 == nil || d3.Effect != decidedEffectLanded || !d3.NewCommit {
		t.Fatalf("decided after a new commit = %+v, want landed", d3)
	}
}

// A person's PR has no lane to carry a direction: the deferred state says so
// instead of pretending an author agent was told.
func TestStageTrackerDecidedDirectionWithoutALane(t *testing.T) {
	now := time.Date(2026, 12, 16, 0, 41, 47, 0, time.UTC)
	a := &StageTrackerOperatorAction{
		Action: operatorActionLetHiveDecide, At: now.Add(-5 * time.Minute),
		Outcome: operatorActionOutcomeApplied, Verdict: string(delegatedecision.VerdictDirection), Rule: "fix-then-merge",
	}
	it := StageTrackerItem{Kind: "pr", Repo: "o/r", Number: 1, Stage: stagelabels.NeedsAuthor.Number(), Author: "pat", AuthorKind: authorKindHuman, LastOperatorAction: a}
	d := stageTrackerDecidedWith(it, automerge.SweepState{}, now, 30*time.Minute, false, 6*time.Hour)
	if d == nil || d.Effect != decidedEffectDeferred || d.Asked != "" {
		t.Fatalf("decided = %+v", d)
	}
	if !strings.Contains(d.Text, "no author lane carries it") {
		t.Errorf("text = %q", d.Text)
	}
}

// projectbluefin/utah#1737: a direction on a fork head the adoption engine
// declined. Past the silence window the row must not say "adopt due to no
// response" (adoption cannot take that head) and must keep its park.
func TestStageTrackerDecidedDirectionOnAForkHeadAdoptionCannotTake(t *testing.T) {
	now := time.Date(2026, 12, 19, 13, 47, 0, 0, time.UTC)
	silence := 6 * time.Hour
	const head = "03c4482b03c4482b03c4482b03c4482b03c4482b"
	a := &StageTrackerOperatorAction{
		Action: operatorActionLetHiveDecide, Actor: "operator",
		At: now.Add(-22 * time.Hour), Outcome: operatorActionOutcomeApplied,
		Verdict: string(delegatedecision.VerdictDirection), Rule: "fix-then-merge",
		HeadSHA: head,
	}
	it := StageTrackerItem{
		Kind: "pr", Repo: "projectbluefin/utah", Number: 1737,
		Stage: stagelabels.NeedsDecision.Number(), StageSlug: stagelabels.NeedsDecision.Slug(),
		Author: "contributor", AuthorKind: authorKindClanker,
		Head:               head,
		Modifiers:          []string{modNeedsHuman, modNeedsDecision},
		DecisionNeeded:     &StageTrackerDecision{Question: "the hive cannot push to this fork's branch"},
		Reason:             "adoption-stalled:fork-rehome-refused",
		LastOperatorAction: a,
	}

	d := stageTrackerDecidedWith(it, automerge.SweepState{}, now, 30*time.Minute, false, silence)
	if d == nil || d.Effect != decidedEffectTimedOut || d.Adoptable {
		t.Fatalf("decided = %+v, want timed-out and not adoptable", d)
	}
	if strings.Contains(d.Text, "adopt due to no response") || !strings.Contains(d.Text, "the hive cannot adopt this fork head") {
		t.Errorf("text = %q", d.Text)
	}
	if d.Stage != 0 || d.Acting != "" {
		t.Errorf("stage = %d acting = %q, want no projected stage and no spinner", d.Stage, d.Acting)
	}

	it.Decided = d
	stageTrackerProjectDecided(&it, d, automerge.SweepState{}, now)
	if it.Stage != stagelabels.NeedsDecision.Number() || it.DecisionNeeded == nil || !slices.Contains(it.Modifiers, modNeedsHuman) {
		t.Fatalf("row left its park: stage=%d decision=%v modifiers=%v", it.Stage, it.DecisionNeeded, it.Modifiers)
	}

	// The same row reports the block through the adoption projection.
	it2 := it
	it2.Reason = "contributor-lane:changes-requested"
	it2.Adoption = &StageTrackerAdoption{Due: true, BlockedBy: stagelabels.AdoptBlockedForkRehomeRefused}
	if d2 := stageTrackerDecidedWith(it2, automerge.SweepState{}, now, 30*time.Minute, false, silence); d2 == nil || d2.Effect != decidedEffectTimedOut {
		t.Fatalf("decided with a blocked adoption = %+v, want timed-out", d2)
	}

	// Inside the window the author lane is still being waited on.
	early := now.Add(-21 * time.Hour)
	if d3 := stageTrackerDecidedWith(it, automerge.SweepState{}, early, 30*time.Minute, false, silence); d3 == nil || d3.Effect != decidedEffectDeferred {
		t.Fatalf("decided inside the window = %+v, want deferred", d3)
	}
}
