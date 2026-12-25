package dashboard

import (
	"strings"
	"testing"
	"time"
)

// hivecommons/hive#26394: two labelled PRs carrying a maintainer's change
// request made on an older commit held the whole Tide pool for an hour —
// GitHub refused every merge attempt — while the stage tracker showed them
// as approved and waiting to merge, with no named blocker, and showed the
// clean PRs queued behind them as plain "merging". These tests pin the
// regression: the labelled row names the change request as its blocker, and
// the rows queued behind it in the same pool name the PR at fault.

// changeRequestBlockedRow is a labelled PR at the merge gate whose review
// decision is changes requested: @alicia asked for changes on an older
// commit and the PR has since pushed past her review.
func changeRequestBlockedRow(number int) StageTrackerItem {
	const head = "e3b0c44298fc1c149afbf4c8996fb92427ae41e4649b934ca495991b7852b855"
	return StageTrackerItem{Repo: "hivecommons/hive", Number: number, Kind: "pr", Stage: 100, Head: head,
		Labels:                        []string{"lgtm", "approved"},
		ChangesRequestedBy:            []string{"alicia"},
		changesRequestedOnOlderCommit: true,
	}
}

// TestStageTrackerMergeQueueWaitNamesChangeRequest is the acceptance test
// for the blocker's own row: a labelled PR with a blocking review decision
// shows that blocker by name, including the older-commit clause when the
// change request predates the head.
func TestStageTrackerMergeQueueWaitNamesChangeRequest(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)

	blocked := stageTrackerHumanGateFor(changeRequestBlockedRow(26088), now)
	if blocked == nil || blocked.WaitingOn == nil || blocked.WaitingOn.Kind != gateWaitMergeQueue {
		t.Fatalf("gate = %+v, want a merge-queue wait", blocked)
	}
	text := blocked.WaitingOn.Text
	if !strings.Contains(text, "a change request from @alicia on an older commit blocks the merge") {
		t.Fatalf("wait text = %q, want the change request named as the blocker", text)
	}
	if !strings.Contains(text, "GitHub will not merge this head") {
		t.Fatalf("wait text = %q, want what clears the blocker", text)
	}

	// Without the older-commit fact the sentence still names the blocker,
	// but does not claim the review predates the head.
	onHead := changeRequestBlockedRow(26088)
	onHead.changesRequestedOnOlderCommit = false
	gate := stageTrackerHumanGateFor(onHead, now)
	if gate == nil || gate.WaitingOn == nil {
		t.Fatalf("gate = %+v, want a merge-queue wait", gate)
	}
	if !strings.Contains(gate.WaitingOn.Text, "a change request from @alicia blocks the merge") {
		t.Fatalf("wait text = %q, want the change request named as the blocker", gate.WaitingOn.Text)
	}
	if strings.Contains(gate.WaitingOn.Text, "on an older commit") {
		t.Fatalf("wait text = %q, must not claim the older commit without the fact", gate.WaitingOn.Text)
	}

	// A row with no standing change request keeps the historical words.
	clean := changeRequestBlockedRow(26088)
	clean.ChangesRequestedBy = nil
	clean.changesRequestedOnOlderCommit = false
	gate = stageTrackerHumanGateFor(clean, now)
	if gate == nil || gate.WaitingOn == nil || gate.WaitingOn.Kind != gateWaitMergeQueue {
		t.Fatalf("gate = %+v, want a merge-queue wait", gate)
	}
	if strings.Contains(gate.WaitingOn.Text, "change request") {
		t.Fatalf("wait text = %q, must not name a change request that does not stand", gate.WaitingOn.Text)
	}
}

// TestStageTrackerMergePoolNamesBlockedFront is the pool regression test
// for hivecommons/hive#26394: in a pool of labelled PRs where one has a
// stale change request, the blocked row names the change request and the
// clean rows behind it name that PR. A clean PR in another repository is
// not told it waits behind anything.
func TestStageTrackerMergePoolNamesBlockedFront(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	blocked := changeRequestBlockedRow(26129)
	clean := changeRequestBlockedRow(26107)
	clean.ChangesRequestedBy = nil
	clean.changesRequestedOnOlderCommit = false
	otherRepo := changeRequestBlockedRow(555)
	otherRepo.Repo = "hivecommons/other"
	otherRepo.ChangesRequestedBy = nil
	otherRepo.changesRequestedOnOlderCommit = false

	items := []StageTrackerItem{clean, blocked, otherRepo}
	stageTrackerResolveHumanGates(items, now)

	if items[0].HumanGate == nil || items[0].HumanGate.WaitingOn == nil {
		t.Fatalf("clean gate = %+v, want a wait", items[0].HumanGate)
	}
	if text := items[0].HumanGate.WaitingOn.Text; !strings.Contains(text, "waits behind #26129") ||
		!strings.Contains(text, "a change request from @alicia on an older commit blocks") {
		t.Fatalf("clean wait text = %q, want it to name the blocked PR it waits behind", text)
	}
	if items[1].HumanGate == nil || items[1].HumanGate.WaitingOn == nil {
		t.Fatalf("blocked gate = %+v, want a wait", items[1].HumanGate)
	}
	if text := items[1].HumanGate.WaitingOn.Text; !strings.Contains(text, "a change request from @alicia on an older commit blocks the merge") {
		t.Fatalf("blocked wait text = %q, want the change request named", text)
	}
	if strings.Contains(items[1].HumanGate.WaitingOn.Text, "waits behind") {
		t.Fatalf("blocked wait text = %q, must not say it waits behind itself", items[1].HumanGate.WaitingOn.Text)
	}
	if items[2].HumanGate == nil || items[2].HumanGate.WaitingOn == nil {
		t.Fatalf("other-repo gate = %+v, want a wait", items[2].HumanGate)
	}
	if strings.Contains(items[2].HumanGate.WaitingOn.Text, "waits behind") {
		t.Fatalf("other-repo wait text = %q, another repository's pool is not this one", items[2].HumanGate.WaitingOn.Text)
	}
}

// TestMergeTrainHeadStateNamesChangeRequest: a train front whose review
// decision is changes requested is waiting on its reviewer, not merging —
// GitHub refuses the merge attempt the "merging" state implied
// (hivecommons/hive#26394) — and the members behind it learn the same
// reason on their queue chip.
func TestMergeTrainHeadStateNamesChangeRequest(t *testing.T) {
	now := time.Date(2026, 12, 23, 12, 0, 0, 0, time.UTC)
	front := changeRequestBlockedRow(26088)
	state, reason, _, known := mergeTrainHeadState(&front, now)
	if state != mergeTrainHeadNeedsHuman {
		t.Fatalf("head state = %q, want %q", state, mergeTrainHeadNeedsHuman)
	}
	if known {
		t.Fatal("a change-request-blocked head has no merge clock to estimate")
	}
	if !strings.Contains(reason, "a change request from @alicia on an older commit blocks the merge") {
		t.Fatalf("head reason = %q, want the change request named", reason)
	}

	member := changeRequestBlockedRow(26107)
	member.ChangesRequestedBy = nil
	member.changesRequestedOnOlderCommit = false
	member.MergeTrain = &StageTrackerMergeTrain{ID: "main#26088", State: MergeGateStateQueuedBehind, Front: 26088, Position: 2, Size: 2}
	stageTrackerMergeTrainQueueFacts(&member, []*StageTrackerItem{&front}, &front, mergeTrainQueueOptions{Now: now}, nil)
	mt := member.MergeTrain
	if mt.HeadState != mergeTrainHeadNeedsHuman {
		t.Fatalf("member head state = %q, want %q", mt.HeadState, mergeTrainHeadNeedsHuman)
	}
	if !strings.Contains(mt.HeadReason, "a change request from @alicia") {
		t.Fatalf("member head reason = %q, want the front's blocker named", mt.HeadReason)
	}
	if mt.EtaS != 0 {
		t.Fatalf("member eta = %ds, want no estimate while a person blocks the front", mt.EtaS)
	}
}
