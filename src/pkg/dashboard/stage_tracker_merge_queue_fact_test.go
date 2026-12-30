package dashboard

import (
	"strings"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/config"
	"github.com/hivecommons/hive/pkg/github/automerge"
)

// A row at the merge queue says what stands between it and its merge. The
// owner asked of five rows that read only "Merge queue": "when will these
// merge?" (hivecommons/hive#27656).
func TestStageTrackerMergeQueueSaysWhoHoldsTheRefreshSlot(t *testing.T) {
	ticket := func(role, state string) *StageTrackerPreparation {
		return &StageTrackerPreparation{Role: role, State: state, Number: 7}
	}
	for _, tc := range []struct {
		name string
		edit func(*StageTrackerItem)
		fact string
	}{
		{"no ticket", func(*StageTrackerItem) {}, ""},
		{"it holds the slot", func(it *StageTrackerItem) { it.Preparation = ticket(preparationRoleOwner, preparationStateCurrent) }, simpleFactTrainSlot},
		{"a ticket for another head says nothing", func(it *StageTrackerItem) { it.Preparation = ticket(preparationRoleOwner, "unverified") }, ""},
		{"a waiting ticket is not the slot", func(it *StageTrackerItem) { it.Preparation = ticket(preparationRoleWaiting, preparationStateCurrent) }, ""},
		{"waiting for a slot", func(it *StageTrackerItem) {
			it.Preparation, it.Reason = ticket(preparationRoleWaiting, preparationStateCurrent), baseRefreshSlotsInUse
		}, simpleFactTrainSlot},
		{"the batch under test outranks the slot", func(it *StageTrackerItem) {
			it.Preparation, it.TrainBatch = ticket(preparationRoleOwner, preparationStateCurrent), 91
		}, simpleFactTestingInBatch},
		{"no base, no words", func(it *StageTrackerItem) {
			it.Preparation, it.BaseRef = ticket(preparationRoleOwner, preparationStateCurrent), ""
		}, ""},
	} {
		it := consistencyPR(80, "passing", "approved")
		it.BaseRef = "v6"
		tc.edit(&it)
		got, _ := stageTrackerResolveRow(it)
		if got.Stage != simpleStageMerge || got.Fact != tc.fact || got.NeedsDecision {
			t.Errorf("%s: got %+v, want Merge queue with fact %q and no ask", tc.name, got, tc.fact)
		}
	}
}

// With merge trains switched off (auto_merge.merge_train.enabled: false) the
// "waits for merge train slot" text is never produced: nothing runs the
// trains that wait names, so the row says what it actually waits for instead
// (hivecommons/hive#28600).
func TestStageTrackerNoTrainSlotTextWithTrainsDisabled(t *testing.T) {
	ticket := func(role, state string) *StageTrackerPreparation {
		return &StageTrackerPreparation{Role: role, State: state, Number: 7}
	}
	newRow := func() StageTrackerItem {
		it := consistencyPR(80, "passing", "approved")
		it.BaseRef = "v6"
		it.Preparation = ticket(preparationRoleOwner, preparationStateCurrent)
		it.Work = &StageTrackerWork{Review: stageTrackerReviewWorkOf(nil)}
		// The trains-off half resolves through a server that carries a
		// configuration, which also turns the one-decision rule on in its
		// default report mode; the rule asks a person about an outside
		// contributor's ready PR (hivecommons/hive#27832) and would move the
		// row to Review, which is not what this test exercises. The hive's
		// own PR is one the rule asks nothing about.
		it.hiveAuthored = true
		return it
	}
	// Trains on (the default, and a build with no configuration): the row
	// waits for its slot and says so.
	if got, _ := stageTrackerResolveRow(newRow()); got.Fact != simpleFactTrainSlot {
		t.Fatalf("fact = %q, want %q with trains on", got.Fact, simpleFactTrainSlot)
	}
	off := false
	s := &Server{deps: &Dependencies{Config: &config.Config{AutoMerge: config.AutoMergeConfig{
		MergeTrain: config.MergeTrainAutoMergeConfig{Enabled: &off},
	}}}}
	resp := StageTrackerResponse{Items: []StageTrackerItem{newRow()}}
	s.stageTrackerApplyConsistency(&resp)
	row := resp.Items[0]
	if row.Simple == nil || row.Simple.Stage != simpleStageMerge {
		t.Fatalf("row = %+v, want a Merge queue row", row.Simple)
	}
	if row.Simple.Fact == simpleFactTrainSlot || strings.Contains(strings.ToLower(row.Simple.Fact), "train") {
		t.Fatalf("fact = %q, want no merge train slot text with trains disabled", row.Simple.Fact)
	}
	if w := row.Work.Review; w != nil && w.Why == "Waiting for a merge train slot" {
		t.Fatalf("work line = %q, want no merge train slot wait with trains disabled", w.Why)
	}
}

// merge-queue-without-fact counts the pull request rows that read "Merge
// queue" and nothing else.
func TestStageTrackerMergeQueueWithoutFactIsCounted(t *testing.T) {
	row := func(stage int, simple StageTrackerSimple, edit func(*StageTrackerItem)) StageTrackerItem {
		it := StageTrackerItem{Repo: "acme/api", Number: 7, Kind: "pr", Stage: stage, Simple: &simple}
		if edit != nil {
			edit(&it)
		}
		return it
	}
	merge := StageTrackerSimple{Stage: simpleStageMerge}
	train := func(size, position int) func(*StageTrackerItem) {
		return func(it *StageTrackerItem) {
			it.MergeTrain = &StageTrackerMergeTrain{Size: size, Position: position, Front: 5}
		}
	}
	for _, tc := range []struct {
		name string
		item StageTrackerItem
		bare bool
	}{
		{"nothing after the stage", row(80, merge, nil), true},
		{"a train of one has no place to show", row(80, merge, train(1, 1)), true},
		{"a place in a train", row(80, merge, train(3, 2)), false},
		{"waiting for a slot", row(80, StageTrackerSimple{Stage: simpleStageMerge, Fact: simpleFactTrainSlot}, nil), false},
		{"testing in batch", row(80, StageTrackerSimple{Stage: simpleStageMerge, Fact: simpleFactTestingInBatch}, nil), false},
		{"soaking reads the time left", row(95, merge, nil), false},
		{"merging", row(100, merge, nil), false},
		{"merged", row(stageTrackerHumanGateTerminal, merge, nil), false},
		{"on hold", row(80, StageTrackerSimple{Stage: simpleStageMerge, Marker: simpleMarkerHold}, nil), false},
		{"another column", row(50, StageTrackerSimple{Stage: simpleStageReview}, nil), false},
		{"an issue's row speaks for a pull request", row(80, merge, func(it *StageTrackerItem) { it.Kind = "issue" }), false},
		{"no resolved row", StageTrackerItem{Kind: "pr", Stage: 80}, false},
	} {
		if got := stageTrackerMergeQueueBare(tc.item); got != tc.bare {
			t.Errorf("%s: bare = %v, want %v", tc.name, got, tc.bare)
		}
	}
	resp := consistencyApply(consistencyPR(80, "passing", "approved"))
	if got := resp.Items[0].Simple; got == nil || got.Stage != simpleStageMerge || got.Fact != "" {
		t.Fatalf("resolved to %+v, want a bare Merge queue row", got)
	}
	if resp.Consistency.ByRule[conflictRuleMergeQueueBare] != 1 {
		t.Fatalf("consistency = %+v, want %q counted once", resp.Consistency, conflictRuleMergeQueueBare)
	}
	waiting := consistencyPR(80, "passing", "approved")
	waiting.Reason = baseRefreshSlotsInUse
	if resp := consistencyApply(waiting); resp.Consistency.ByRule[conflictRuleMergeQueueBare] != 0 {
		t.Fatalf("consistency = %+v, want a row that says what it waits for left out", resp.Consistency)
	}
}

// A waiting ticket carries its place among the tickets waiting for the slot,
// first in first out, and the owner's carries none.
func TestStageTrackerPreparationPosition(t *testing.T) {
	now := time.Date(2026, 12, 28, 18, 0, 0, 0, time.UTC)
	ticket := func(n int, waited time.Duration) automerge.BasePreparationMember {
		return automerge.BasePreparationMember{Number: n, HeadSHA: "head", Since: now.Add(-waited), ExpiresAt: now.Add(time.Hour)}
	}
	owner := ticket(7, time.Minute)
	snapshot := automerge.BasePreparationSnapshot{Enabled: true, Present: true, Repo: "acme/widget", BaseRef: "v6", ObservedAt: now, Owner: &owner,
		Waiting: []automerge.BasePreparationMember{ticket(8, 23*time.Hour), ticket(9, time.Hour)}}
	s := &Server{deps: &Dependencies{Config: &config.Config{AutoMerge: config.AutoMergeConfig{RequireCurrentBase: []string{"acme/widget"}}}}}
	s.deps.BasePreparation = func(string, string) (automerge.BasePreparationSnapshot, error) { return snapshot, nil }
	rows := []StageTrackerItem{
		{Repo: "acme/widget", Kind: "pr", Number: 7, BaseRef: "v6", Head: "head", Stage: 80},
		{Repo: "acme/widget", Kind: "pr", Number: 8, BaseRef: "v6", Head: "head", Stage: 80},
		{Repo: "acme/widget", Kind: "pr", Number: 9, BaseRef: "v6", Head: "head", Stage: 80},
	}
	q := s.stageTrackerPreparation(rows, now)
	if len(q) != 1 || q[0].Owner == nil || q[0].Owner.Position != 0 || len(q[0].Waiting) != 2 || q[0].Waiting[0].Position != 1 || q[0].Waiting[1].Position != 2 {
		t.Fatalf("queue = %+v, want the waiting tickets placed 1 and 2 and the owner unplaced", q)
	}
	for i, want := range []int{0, 1, 2} {
		if p := rows[i].Preparation; p == nil || p.Position != want {
			t.Fatalf("row #%d preparation = %+v, want position %d", rows[i].Number, p, want)
		}
	}
	if p := rows[1].Preparation; !p.Since.Equal(now.Add(-23 * time.Hour)) {
		t.Fatalf("row #8 since = %v, want when its ticket was issued", p.Since)
	}
}
