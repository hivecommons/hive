package dashboard

import "testing"

// hivecommons/hive#15008: the "Needs human" chip count and the filter share
// stageTrackerNeedsHuman — only rows a person alone can advance qualify;
// hold is "On hold", and 040 "PR in progress" / stalled / blocked /
// ready-for-automerge rows never count.
func TestStageTrackerNeedsHuman(t *testing.T) {
	cases := []struct {
		name             string
		it               StageTrackerItem
		needsHuman, hold bool
	}{
		{"040 covered, no mods (#14976)", StageTrackerItem{Stage: 40, Modifiers: []string{}}, false, false},
		{"015 triage", StageTrackerItem{Stage: 15}, true, false},
		{"045 needs decision", StageTrackerItem{Stage: 45}, true, false},
		{"085 needs decision", StageTrackerItem{Stage: 85}, true, false},
		{"090 human merge", StageTrackerItem{Stage: 90}, true, false},
		{"071 human author", StageTrackerItem{Stage: 71, AuthorKind: authorKindHuman}, true, false},
		{"071 clanker author", StageTrackerItem{Stage: 71, AuthorKind: "clanker"}, false, false},
		{"072 human author", StageTrackerItem{Stage: 72, AuthorKind: authorKindHuman}, true, false},
		// hivecommons/hive#16021: the author pushed; CI / the re-review for
		// the new head are the hive's to run.
		{"071 human author who pushed", StageTrackerItem{Stage: 71, AuthorKind: authorKindHuman, Push: &StageTrackerPush{State: pushStatePushed}}, false, false},
		{"071 human author still waited on", StageTrackerItem{Stage: 71, AuthorKind: authorKindHuman, Push: &StageTrackerPush{State: pushStateWaiting}}, true, false},
		{"needs-human pill", StageTrackerItem{Stage: 20, Modifiers: []string{modNeedsHuman}}, true, false},
		{"needs-decision pill", StageTrackerItem{Stage: 50, Modifiers: []string{modNeedsDecision}}, true, false},
		{"unauthorized pill", StageTrackerItem{Stage: 50, Modifiers: []string{modUnauthorized}}, true, false},
		{"hold on 045 wins", StageTrackerItem{Stage: 45, Modifiers: []string{modHold}}, false, true},
		{"ready for auto merge + hold (#7563)", StageTrackerItem{Stage: 80, Modifiers: []string{modHold}}, false, true},
		{"stalled", StageTrackerItem{Stage: 60, Modifiers: []string{modStalled}}, false, false},
		{"blocked on pr", StageTrackerItem{Stage: 60, Modifiers: []string{"blocked-on-pr"}}, false, false},
		{"regressed handled", StageTrackerItem{Stage: 30, Modifiers: []string{"regressed"}}, false, false},
		{"merge queue", StageTrackerItem{Stage: 100}, false, false},
	}
	for _, c := range cases {
		t.Run(c.name, func(t *testing.T) {
			if got := stageTrackerNeedsHuman(c.it); got != c.needsHuman {
				t.Fatalf("needsHuman = %v, want %v", got, c.needsHuman)
			}
			if got := stageTrackerOnHold(c.it); got != c.hold {
				t.Fatalf("onHold = %v, want %v", got, c.hold)
			}
		})
	}

	items := make([]StageTrackerItem, 0, len(cases))
	for _, c := range cases {
		items = append(items, c.it)
	}
	nh, oh, _ := stageTrackerHumanCounts(items)
	if nh != 10 || oh != 2 {
		t.Fatalf("counts = (%d, %d), want (10, 2)", nh, oh)
	}
	for i, c := range cases {
		if items[i].NeedsHuman != c.needsHuman || items[i].OnHold != c.hold {
			t.Fatalf("%s: flags (%v,%v) want (%v,%v)", c.name, items[i].NeedsHuman, items[i].OnHold, c.needsHuman, c.hold)
		}
	}
}

// A row carrying an ownership decision reads it alone for NeedsHuman /
// OnHold — the same decision the SPA's chip and filter use — so the payload's
// flags and totals cannot disagree with the chips. A held row that is not the
// operator's turn counts as on hold whether or not it waits on someone else:
// no row wearing the hold pill drops out of both chips.
func TestStageTrackerHumanCountsOwnership(t *testing.T) {
	items := []StageTrackerItem{
		// your turn, low stage
		{Kind: "issue", Stage: 40, Ownership: &Ownership{YourTurn: true}},
		// 045 alone no longer counts: the decision is authoritative
		{Kind: "issue", Stage: 45, Ownership: &Ownership{}},
		// held, waiting on someone else
		{Kind: "pr", Stage: 80, Modifiers: []string{modHold}, Ownership: &Ownership{WaitingElsewhere: true}},
		// held, the hive's turn: still on hold
		{Kind: "pr", Stage: 80, Modifiers: []string{modHold}, Ownership: &Ownership{}},
		// held but your turn: needs human, not on hold
		{Kind: "pr", Stage: 80, Modifiers: []string{modHold}, Ownership: &Ownership{YourTurn: true}},
		// waiting elsewhere without a hold pill: not on hold
		{Kind: "issue", Stage: 15, Ownership: &Ownership{WaitingElsewhere: true, ReasonCode: OwnershipReasonAdjudicatorWaitElapsed}},
	}
	nh, oh, _ := stageTrackerHumanCounts(items)
	if nh != 2 || oh != 2 {
		t.Fatalf("counts = (%d, %d), want (2, 2)", nh, oh)
	}
	want := [][2]bool{{true, false}, {false, false}, {false, true}, {false, true}, {true, false}, {false, false}}
	for i, w := range want {
		if items[i].NeedsHuman != w[0] || items[i].OnHold != w[1] {
			t.Fatalf("item %d: flags (%v,%v), want (%v,%v)", i, items[i].NeedsHuman, items[i].OnHold, w[0], w[1])
		}
	}
}

// PR #24822 review: on a row carrying an ownership decision an advisory is
// still never NeedsHuman (the SPA's stageTrackerItemNeedsHuman checks
// item.advisory first), and NeedsHumanWhy rides only a NeedsHuman row: the
// SPA shows the reason on needs_human rows alone, so a reason on a row the
// decision says is not the operator's turn would be silently dropped.
func TestStageTrackerHumanCountsOwnershipAdvisoryAndWhy(t *testing.T) {
	const blocker = "needs an owner action: rotate the deploy key"
	items := []StageTrackerItem{
		// an advisory the decision calls your turn: still waits on nobody
		{Kind: "issue", Stage: 15, Advisory: &StageTrackerAdvisory{Kind: "note"}, Ownership: &Ownership{YourTurn: true}},
		// a reason-bearing row the decision says is not your turn: no reason
		{Kind: "issue", Stage: 40, BlockedOwnerReason: blocker, Ownership: &Ownership{WaitingElsewhere: true}},
		// the same row on your turn keeps its reason
		{Kind: "issue", Stage: 40, BlockedOwnerReason: blocker, Ownership: &Ownership{YourTurn: true}},
	}
	nh, _, _ := stageTrackerHumanCounts(items)
	if nh != 1 {
		t.Fatalf("needs human = %d, want 1", nh)
	}
	if items[0].NeedsHuman {
		t.Errorf("advisory row: NeedsHuman must be false")
	}
	if items[1].NeedsHuman || items[1].NeedsHumanWhy != nil {
		t.Errorf("not-your-turn row: NeedsHuman=%v why=%+v, want false and no reason", items[1].NeedsHuman, items[1].NeedsHumanWhy)
	}
	if !items[2].NeedsHuman || items[2].NeedsHumanWhy == nil || items[2].NeedsHumanWhy.Reason != blocker {
		t.Errorf("your-turn row: NeedsHuman=%v why=%+v, want true with the blocker reason", items[2].NeedsHuman, items[2].NeedsHumanWhy)
	}
	for i, it := range items {
		if it.NeedsHumanWhy != nil && !it.NeedsHuman {
			t.Errorf("item %d: reason set on a row that is not NeedsHuman", i)
		}
	}
}
