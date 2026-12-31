package dashboard

import (
	"testing"
	"time"
)

// projectbluefin/server#701 and #763 on knuckle (2026-12-21): rows already in
// the operator's Waiting on you list (a 090 hand merge, 085 decision parks)
// or already labelled needs-human got the needs-human stall fallback anyway.
func TestStallFallbackSkipsARowAlreadyWaitingOnAPerson(t *testing.T) {
	cases := []struct {
		name string
		it   StageTrackerItem
	}{
		{"ready for a person's merge (server#701)", StageTrackerItem{Kind: "pr", Repo: "o/r", Number: 701, WaitingOnYou: true, WaitKind: waitKindReadyForHumanMerge}},
		{"parked on a decision", StageTrackerItem{Kind: "pr", Repo: "o/r", Number: 1, WaitingOnYou: true, WaitKind: waitKindNeedsDecision}},
		{"approval needed", StageTrackerItem{Kind: "pr", Repo: "o/r", Number: 2, WaitingOnYou: true, WaitKind: waitKindApproveNeeded}},
		{"a reviewer asked to re-review", StageTrackerItem{Kind: "pr", Repo: "o/r", Number: 3, WaitingOnYou: true, WaitKind: waitKindReReview}},
		{"another person's wait", StageTrackerItem{Kind: "pr", Repo: "o/r", Number: 4, WaitingOnYou: true, WaitKind: waitKindOther}},
		{"already labelled needs-human (server#763)", StageTrackerItem{Kind: "pr", Repo: "o/r", Number: 763, Labels: []string{"needs-human", "stage/085-needs-decision"}}},
	}
	for _, c := range cases {
		if !stallFallbackAlreadyAsksPerson(c.it) {
			t.Errorf("%s: stallFallbackAlreadyAsksPerson = false, want true (the needs-human fallback must not fire)", c.name)
		}
	}
}

// A row nobody is asked about, or one returned to its author, still gets the
// escalation: that is what the fallback is for.
func TestStallFallbackStillEscalatesARowNobodyIsAsked(t *testing.T) {
	cases := []struct {
		name string
		it   StageTrackerItem
	}{
		{"not waiting on anyone", StageTrackerItem{Kind: "pr", Repo: "o/r", Number: 5}},
		{"returned to its contributor", StageTrackerItem{Kind: "pr", Repo: "o/r", Number: 6, WaitingOnYou: true, WaitKind: waitKindReturned}},
		{"returned to an offline contributor", StageTrackerItem{Kind: "pr", Repo: "o/r", Number: 7, WaitingOnYou: true, WaitKind: waitKindReturnedOffline}},
	}
	cases = append(cases, struct {
		name string
		it   StageTrackerItem
	}{"read since the restart, nobody asked", StageTrackerItem{Kind: "pr", Repo: "o/r", Number: 8, Simple: &StageTrackerSimple{Stage: simpleStagePR}}})
	for _, c := range cases {
		if stallFallbackAlreadyAsksPerson(c.it) {
			t.Errorf("%s: stallFallbackAlreadyAsksPerson = true, want false (the fallback must still escalate)", c.name)
		}
	}
}

// hivecommons/hive#25724 (2026-12-21): the stall fallback added needs-human for
// check-pending at 13:51:46Z while v2 Tests on the same head was still running
// (it passed at 13:54:09Z). native-queue-policy then failed on the label and
// the PR went back to its author as "CI failed".
func stallFallbackActiveCIItem() (StageTrackerItem, time.Time) {
	now := time.Date(2026, 12, 21, 13, 51, 46, 0, time.UTC)
	started := time.Date(2026, 12, 21, 13, 46, 33, 0, time.UTC)
	head := "124b7deaa44bde48a07a9fd50a158c95095f3bb1"
	return StageTrackerItem{Kind: "pr", Repo: "hivecommons/hive", Number: 25724, Head: head,
		CIActivity: &StageTrackerActivity{Head: head, State: "running", Active: true, Since: &started,
			ChecksTotal: 7, ChecksPassed: 6, ChecksPending: []string{"test (rest 1/4)"}}}, now
}

func TestStallFallbackWaitsOnActiveCurrentHeadCI(t *testing.T) {
	it, now := stallFallbackActiveCIItem()
	if !stallFallbackWaitsOnActiveCI(it, humanNeedReasonCheckPending, now) {
		t.Fatalf("#25724 at 13:51:46Z: stallFallbackWaitsOnActiveCI = false, want true (check-pending while 'test (rest 1/4)' runs on the head must not get needs-human)")
	}
}

// Everything except a recent, running, non-red, non-stuck check on the exact
// head keeps today's escalation.
func TestStallFallbackDoesNotWaitWithoutActiveCurrentHeadCI(t *testing.T) {
	_, now := stallFallbackActiveCIItem()
	old := now.Add(-trackerCheckStuckAfter() - time.Minute)
	cases := []struct {
		name   string
		reason string
		edit   func(*StageTrackerItem)
	}{
		{"another reason", "unmapped-reason", func(*StageTrackerItem) {}},
		{"no CI activity", humanNeedReasonCheckPending, func(it *StageTrackerItem) { it.CIActivity = nil }},
		{"no head on the row", humanNeedReasonCheckPending, func(it *StageTrackerItem) { it.Head = "" }},
		{"activity for an older head", humanNeedReasonCheckPending, func(it *StageTrackerItem) { it.CIActivity.Head = "bd5994cc8b46ce4067990debd6f920bef1e27635" }},
		{"only queued", humanNeedReasonCheckPending, func(it *StageTrackerItem) { it.CIActivity.State = "queued" }},
		{"CI green", humanNeedReasonCheckPending, func(it *StageTrackerItem) { it.CIActivity.State, it.CIActivity.Active = "passing", false }},
		{"not active", humanNeedReasonCheckPending, func(it *StageTrackerItem) { it.CIActivity.Active = false }},
		{"a check already red", humanNeedReasonCheckPending, func(it *StageTrackerItem) { it.CIActivity.ChecksFailed = 1 }},
		{"a check stuck", humanNeedReasonCheckPending, func(it *StageTrackerItem) { it.CIActivity.ChecksStuck = []string{"test (rest 1/4)"} }},
		{"no start time", humanNeedReasonCheckPending, func(it *StageTrackerItem) { it.CIActivity.Since = nil }},
		{"newest check older than the stuck window", humanNeedReasonCheckPending, func(it *StageTrackerItem) { it.CIActivity.Since = &old }},
	}
	for _, c := range cases {
		it, _ := stallFallbackActiveCIItem()
		c.edit(&it)
		if stallFallbackWaitsOnActiveCI(it, c.reason, now) {
			t.Errorf("%s: stallFallbackWaitsOnActiveCI = true, want false (the fallback must still escalate)", c.name)
		}
	}
}

// hivecommons/hive#29192: projectbluefin/common#1982 waited at 085 for a second
// approval. Within 30 seconds of a restart the fallback labelled it
// needs-human, because the board had withdrawn every row's question until the
// row was read again.
func TestStallFallbackWaitsForARowNotReadSinceTheRestart(t *testing.T) {
	now := time.Date(2026, 12, 30, 19, 0, 23, 0, time.UTC)
	build := func(restoredAt time.Time) StageTrackerItem {
		row := freshnessRow(trackerNumberNeedsDecision, StageTrackerSimple{Stage: simpleStageMerge, NeedsDecision: true}, func(it *StageTrackerItem) {
			it.Number, it.WaitingOnYou, it.WaitKind = 1982, true, waitKindApproveNeeded
		})
		f := freshnessAt(now, now.Add(-time.Minute))
		f.restoredAt = restoredAt
		resp := &StageTrackerResponse{Items: []StageTrackerItem{row}, freshness: f}
		stageTrackerApplyFreshness(resp)
		stageTrackerAlignWaiting(resp)
		stageTrackerSayRestart(resp)
		return resp.Items[0]
	}
	unread := build(now.Add(-20 * time.Second))
	if unread.WaitingOnYou || !unread.Simple.Unread {
		t.Fatalf("test premise: an unread row keeps no question: %+v", *unread.Simple)
	}
	if !stallFallbackAlreadyAsksPerson(unread) {
		t.Error("a row not read since the restart must not get needs-human")
	}
	if !stallFallbackAlreadyAsksPerson(build(time.Time{})) {
		t.Error("the same row, once read, still asks a person")
	}
	saved := StageTrackerItem{Kind: "pr", Repo: "o/r", Number: 9, fromSavedBoard: true}
	if !stallFallbackAlreadyAsksPerson(saved) {
		t.Error("a row shown from the saved board has not been read yet")
	}
}
