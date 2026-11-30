package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// authorRepliedRow is a contributor PR parked at 085 because its author
// replied to the review instead of pushing, nudged ten hours ago (the
// adoption clock long run out), with its takeover built as the tracker
// builds it.
func authorRepliedRow(t *testing.T, reason string, now time.Time) StageTrackerItem {
	t.Helper()
	it := StageTrackerItem{Repo: "acme/widgets", Number: 52, Kind: "pr", Stage: trackerNumberNeedsDecision, Head: "abc1234def5678", Author: "contrib1", Reason: reason}
	rec := stagelabels.Record{NudgeHead: it.Head, NudgeCount: 1, FirstNudgeAt: now.Add(-10 * time.Hour), AuthorRepliedHead: it.Head, AuthorRepliedAt: now.Add(-9 * time.Hour)}
	it.Takeover = stageTrackerTakeover(it, rec, true, nil, nil, stageTrackerAdoptionClock{Enabled: true}, now)
	if it.Takeover == nil || !it.Takeover.AdoptNow {
		t.Fatalf("takeover = %+v, want Adopt now offered on the 085 row", it.Takeover)
	}
	// No automatic adoption is coming: no countdown, no elapsed grace.
	if it.Takeover.AutoAdoptAt != nil || it.Takeover.GraceElapsed {
		t.Fatalf("takeover promises an automatic adoption: auto_adopt_at=%v grace_elapsed=%v", it.Takeover.AutoAdoptAt, it.Takeover.GraceElapsed)
	}
	return it
}

// A contributor PR parked at 085 because its author replied to the review
// instead of pushing: the row keeps the operator's takeover, and the
// Decide card names the author and offers the existing answers (Approve to
// merge as is, Give direction, Adopt now) with no new action.
func TestDecisionForPRAuthorReplied(t *testing.T) {
	now := time.Date(2026, 11, 30, 6, 0, 0, 0, time.UTC)
	it := authorRepliedRow(t, stagelabels.LaneReasonAuthorRepliedAfterNudge, now)

	d := decisionForPR(it, nil, "", false)
	if d == nil || !strings.HasPrefix(d.Question, "\x40contrib1 replied to the review instead of pushing a change.") ||
		!strings.Contains(d.Question, "merge it as is (Approve), give direction, or let the hive adopt it (Adopt now)?") {
		t.Fatalf("decision = %+v", d)
	}
	if !strings.Contains(d.Blocker, "an adoption cannot be undone") {
		t.Fatalf("blocker = %q", d.Blocker)
	}
	known := map[string]bool{
		decisionActionDelegate: true, decisionActionApprove: true, decisionActionDirection: true,
		decisionActionCloseSuperseded: true, decisionActionCloseWontfix: true, decisionActionHold: true,
		decisionActionAdoptNow: true, decisionActionReroute: true,
	}
	enabled := map[string]bool{}
	var order []string
	for _, o := range d.Options {
		if !known[o.Action] {
			t.Fatalf("unexpected option %+v", o)
		}
		enabled[o.Action] = o.Enabled
		order = append(order, o.Action)
	}
	for _, want := range []string{decisionActionApprove, decisionActionDirection, decisionActionAdoptNow} {
		if !enabled[want] {
			t.Fatalf("%s not offered (enabled) in %v", want, order)
		}
	}
	if len(order) < 4 || order[2] != decisionActionDirection || order[3] != decisionActionAdoptNow {
		t.Fatalf("Adopt now should follow Give direction: %v", order)
	}

	caption, actor := stageTrackerCaption(stagelabels.NeedsDecision, stagelabels.LaneReasonAuthorRepliedAfterNudge, "contrib1", "", false, stagelabels.Record{}, false, 0, "abc1234")
	if !strings.Contains(caption, "the author replied to the review instead of pushing a change") || actor != "maintainer" {
		t.Fatalf("caption = %q actor = %q", caption, actor)
	}

	// Any other 085 keeps the takeover off its row.
	other := it
	other.Reason = stagelabels.LaneReasonBotAuthorFinding
	if tk := stageTrackerTakeover(other, stagelabels.Record{}, true, nil, nil, stageTrackerAdoptionClock{Enabled: true}, now); tk != nil {
		t.Fatalf("takeover on another 085: %+v", tk)
	}
}

// The same park over a person's change request on the head: Approve is
// off (an approval does not clear that review), as on any changes park,
// while Give direction and Adopt now stay.
func TestDecisionForPRAuthorRepliedOverPersonChangeRequest(t *testing.T) {
	now := time.Date(2026, 11, 30, 6, 0, 0, 0, time.UTC)
	reason := stagelabels.AuthorRepliedReason(true)
	it := authorRepliedRow(t, reason, now)
	d := decisionForPR(it, nil, "", false)
	if d == nil || !strings.Contains(d.Question, "a person's change request stands on this head") {
		t.Fatalf("decision = %+v", d)
	}
	for _, o := range d.Options {
		switch o.Action {
		case decisionActionApprove:
			if o.Enabled || !strings.Contains(o.ReasonIfDisabled, "does not clear that review") {
				t.Fatalf("approve option = %+v, want disabled", o)
			}
		case decisionActionDirection, decisionActionAdoptNow:
			if !o.Enabled {
				t.Fatalf("%s disabled: %+v", o.Action, o)
			}
		}
	}
	caption, _ := stageTrackerCaption(stagelabels.NeedsDecision, reason, "contrib1", "", false, stagelabels.Record{}, false, 0, "abc1234")
	if !strings.Contains(caption, "the author replied to the review instead of pushing a change") {
		t.Fatalf("caption = %q", caption)
	}
}

// After an approval lifted the author-replied park, a head the lane still
// reads at 072 while the review asks for changes is held on purpose
// (stagelabels.AdoptBlockedApprovedAsIs): the row's adoption text and
// caption, and the decision's blocker, say a maintainer approved it as is
// and that a push or Adopt now moves it on, and no countdown is shown.
func TestAdoptionRowApprovedAsIsHold(t *testing.T) {
	now := time.Date(2026, 11, 30, 6, 0, 0, 0, time.UTC)
	it := StageTrackerItem{Repo: "acme/widgets", Number: 52, Kind: "pr", Stage: trackerNumberReturned, Head: "abc1234def5678", Author: "contrib1", Reason: "required-check-failing:unit"}
	rec := stagelabels.Record{NudgeHead: it.Head, NudgeCount: 1, FirstNudgeAt: now.Add(-10 * time.Hour), AuthorRepliedHead: it.Head, AuthorRepliedAt: now.Add(-9 * time.Hour),
		AdoptBlockedHead: it.Head, AdoptBlockedBy: stagelabels.AdoptBlockedApprovedAsIs, AdoptBlockedAt: now.Add(-time.Hour)}
	clock := stageTrackerAdoptionClock{Enabled: true}
	it.Adoption = stageTrackerAdoption(it, rec, true, nil, "", clock, now)
	if it.Adoption == nil || !it.Adoption.Due || it.Adoption.BlockedBy != stagelabels.AdoptBlockedApprovedAsIs || it.Adoption.AutoAdoptAt != nil {
		t.Fatalf("adoption = %+v", it.Adoption)
	}
	const clause = "a maintainer approved it as is while the review still asks for changes, so the hive will not adopt it on its own; a push or Adopt now moves it on"
	if !strings.Contains(it.Adoption.Text, clause) {
		t.Fatalf("adoption text = %q", it.Adoption.Text)
	}
	if caption := stageTrackerAdoptionCaption("Waiting on the author", it.Adoption); !strings.Contains(caption, clause) {
		t.Fatalf("caption = %q", caption)
	}
	it.Takeover = stageTrackerTakeover(it, rec, true, nil, nil, clock, now)
	d := stageTrackerDecisionNeededAt(it, nil, "", now)
	if d == nil || !strings.Contains(d.Blocker, "approved this PR as is while the review still asks for changes") || !strings.Contains(d.Blocker, "Adopt now moves it on") {
		t.Fatalf("decision = %+v", d)
	}
	adoptNow := false
	for _, o := range d.Options {
		if o.Action == decisionActionAdoptNow && o.Enabled {
			adoptNow = true
		}
	}
	if !adoptNow {
		t.Fatalf("Adopt now not offered: %+v", d.Options)
	}
}
