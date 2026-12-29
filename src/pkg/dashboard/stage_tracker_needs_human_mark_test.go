package dashboard

import (
	"context"
	"testing"
	"time"

	ghpkg "github.com/hivecommons/hive/pkg/github"
	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/crux#466 and hivecommons/quorum#454 on 2026-12-29: parked by the
// loop guard on a head that was gone, not reviewed yet on the new one, and
// asking the owner from "PR in progress".
func TestAParkAboutAnOldHeadAsksNothingWhileTheNewOneIsWorkedOn(t *testing.T) {
	now := time.Now()
	admitted := stagelabels.Record{LaneAuthorHead: consistencyHead, LaneAuthorLane: "contributor-lane", LaneAuthorAt: now}
	parked := func(review, ci, parkedOn string, labels ...string) StageTrackerItem {
		it := laneRow(simpleReasonNeedsHumanLabel, admitted)
		it.Stage, it.NeedsHuman, it.WaitingOnYou = trackerNumberNeedsDecision, true, true
		it.Labels = append([]string{"needs-human"}, labels...)
		it.CIActivity, it.ReviewActivity = consistencyActivity(ci), consistencyActivity(review)
		it.HumanGate = &StageTrackerHumanGate{Reasons: []string{gateReasonDecision}, Actions: []string{decisionActionApprove}}
		it.DecisionNeeded = &StageTrackerDecision{Question: "A person must decide (marked needs-human). Approve, give direction, or close?", BlockerReason: simpleReasonNeedsHumanLabel,
			Options: []StageTrackerDecisionOption{decisionOption(decisionActionApprove, "Approve", true, "")}}
		if parkedOn != "" {
			it.needsHumanMark = &needsHumanMark{Head: parkedOn}
		}
		return it
	}
	handedOff := parked(reviewStateNotStarted, "passing", "old", ownershipLabelReviewerHandoff)
	handedOff.Ownership = &Ownership{YourTurn: true, ReasonCode: OwnershipReasonAdjudicatorHandedOff, Reason: adjudicatorHandoffReason}
	conflicting := parked(reviewStateNotStarted, "passing", "old")
	conflicting.baseConflict = true
	for _, tc := range []struct {
		name  string
		item  StageTrackerItem
		stage string
	}{
		{"the new head waits for its review", parked(reviewStateNotStarted, "passing", "old"), simpleStageReview},
		{"the same, handed off on the old head", handedOff, simpleStageReview},
		{"the new head conflicts", conflicting, simpleStagePR},
		{"the new head is red", parked(reviewStateNotStarted, "failing", "old"), simpleStagePR},
	} {
		for _, mode := range ruleModes {
			s := settledRow(mode, now, tc.item)
			if s.NeedsDecision || s.Marker != "" || s.Surface == nil || len(s.Surface.Buttons) != 0 || s.Stage != tc.stage {
				t.Errorf("%s, %s: %+v, want %s with no ask and no button", tc.name, mode, s, tc.stage)
			}
		}
	}
	// The decision is asked once the new head is reviewed, and still where the
	// park is about this head, somebody else's, or not read yet.
	for name, it := range map[string]StageTrackerItem{
		"the new head is approved": parked(reviewStateApproved, "passing", "old"),
		"parked on this head":      parked(reviewStateNotStarted, "passing", consistencyHead),
		"the mark is not read yet": parked(reviewStateNotStarted, "passing", ""),
	} {
		if s := consistencyApply(it).Items[0].Simple; !s.NeedsDecision {
			t.Errorf("%s: %+v, want the ask", name, *s)
		}
	}
}

func TestNeedsHumanMarkNamesWhoAddedIt(t *testing.T) {
	at := time.Date(2026, 12, 29, 16, 58, 21, 0, time.UTC)
	labeled := func(actor string, bot bool, after time.Duration) ghpkg.IssueEvent {
		return ghpkg.IssueEvent{Event: "labeled", Label: "needs-human", Actor: actor, ActorIsBot: bot, At: at.Add(after)}
	}
	guard := stagelabels.Record{StallAction: stagelabels.StallActionNeedsHuman, StallReason: simpleUnmovedReason, StallHead: "old", StallAt: at}
	other := guard
	other.StallReason = "ci-in-flight:unit"
	for _, tc := range []struct {
		name   string
		events []ghpkg.IssueEvent
		rec    stagelabels.Record
		want   needsHumanMark
		ok     bool
	}{
		{"the loop guard", []ghpkg.IssueEvent{labeled("hive[bot]", true, time.Second)}, guard, needsHumanMark{Head: "old"}, true},
		{"a person, after the guard", []ghpkg.IssueEvent{labeled("hive[bot]", true, 0), labeled("sam", false, time.Hour)}, guard, needsHumanMark{By: "sam"}, true},
		{"an agent through the relay, later", []ghpkg.IssueEvent{labeled("hive[bot]", true, 0), labeled("hive[bot]", true, time.Hour)}, guard, needsHumanMark{}, true},
		{"another bot at the same time", []ghpkg.IssueEvent{labeled("other[bot]", true, 0)}, guard, needsHumanMark{}, true},
		{"the hive for another reason", []ghpkg.IssueEvent{labeled("hive[bot]", true, 0)}, other, needsHumanMark{}, true},
		{"nothing on the timeline", []ghpkg.IssueEvent{{Event: "labeled", Label: "bug", Actor: "sam", At: at}}, guard, needsHumanMark{}, false},
	} {
		if got, ok := needsHumanMarkOf(tc.events, "hive[bot]", tc.rec); got != tc.want || ok != tc.ok {
			t.Errorf("%s: mark = %+v %v, want %+v %v", tc.name, got, ok, tc.want, tc.ok)
		}
	}
}

// The mark is read once, stays while the label is on, and goes with it.
func TestNeedsHumanMarkIsReadOnceAndForgottenWithTheLabel(t *testing.T) {
	forge := &liftForge{timeline: []map[string]any{{"event": "labeled", "created_at": lift305StallAt.Format(time.RFC3339),
		"label": map[string]any{"name": "needs-human"}, "actor": map[string]any{"login": "sam", "type": "User"}}}}
	s, _, _ := liftServer(t, forge)
	store := stagelabels.NewStore("", nil)
	row := func(labels ...string) StageTrackerItem {
		it := StageTrackerItem{Kind: "pr", Repo: "myorg/repo1", Number: 7, Head: parkedHead, Labels: labels}
		s.readNeedsHumanMarks(context.Background(), []StageTrackerItem{it}, store)
		s.stageTrackerSetNeedsHumanMark(&it)
		return it
	}
	if it := row("needs-human"); it.needsHumanMark == nil || it.needsHumanMark.By != "sam" {
		t.Fatalf("mark = %+v, want sam's", it.needsHumanMark)
	}
	forge.mu.Lock()
	forge.timeline = nil
	forge.mu.Unlock()
	if it := row("needs-human"); it.needsHumanMark == nil {
		t.Fatal("the mark was read again while the label stayed on")
	}
	if it := row(); it.needsHumanMark != nil {
		t.Fatalf("a row without the label carries the mark %+v", it.needsHumanMark)
	}
	if it := row("needs-human"); it.needsHumanMark != nil {
		t.Fatalf("a mark from before the label came off is shown again: %+v", it.needsHumanMark)
	}
}
