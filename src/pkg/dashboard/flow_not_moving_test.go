package dashboard

import (
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/askpolicy"
	"github.com/hivecommons/hive/pkg/autobalance"
	"github.com/hivecommons/hive/pkg/github"
)

// What is not moving, by reason, counted from the board's own rows
// (hivecommons/hive#28745). The rules that use the counts are tested in
// pkg/autobalance.

func notMovingRow(number int) StageTrackerItem {
	at := mergedTestNow
	return StageTrackerItem{Kind: "pr", Repo: "acme/console", Number: number, StageSince: &at,
		Simple: &StageTrackerSimple{Stage: simpleStageMerge, Outcome: &StageTrackerOutcome{State: string(askpolicy.StateMoving)}}}
}

// notMovingIsNone reports the zero value: no reason, no refs, no line.
func notMovingIsNone(nm autobalance.FlowNotMoving) bool {
	return nm.ReadyNotMerging == 0 && nm.OldestReady == 0 && nm.AICreditLine == 0 && nm.FailedChecks == 0 &&
		nm.Conflicts == 0 && nm.Duplicates == 0 && nm.Disconnected == 0 && nm.Refs == nil
}

func TestFlowNotMovingCountsEachReasonOnce(t *testing.T) {
	now := mergedTestNow
	ready := notMovingRow(10)
	ready.Simple.Outcome.Step = string(askpolicy.StepMerge)
	ready.StageSince = timePtr(now.Add(-2 * time.Hour))
	credit := notMovingRow(11)
	credit.Simple.Stage, credit.Simple.Outcome = simpleStagePR, nil
	credit.CIActivity = &StageTrackerActivity{ChecksFailing: []string{github.SquashSignoffCheck}}
	failed := notMovingRow(12)
	failed.Simple.Stage, failed.Simple.Outcome = simpleStagePR, nil
	failed.CIActivity = &StageTrackerActivity{ChecksFailing: []string{"unit", "lint"}}
	conflict := notMovingRow(13)
	conflict.Simple.Stage, conflict.Simple.Outcome, conflict.ConflictsWithBase = simpleStagePR, nil, true
	duplicate := notMovingRow(14)
	duplicate.Simple.Stage, duplicate.Simple.Outcome = simpleStageMerge, nil
	duplicate.MergeGate = &StageTrackerMergeGate{DuplicateOf: 9}
	disconnected := notMovingRow(15)
	disconnected.Kind, disconnected.Simple.Stage, disconnected.Simple.Outcome = "issue", simpleStageActionable, nil
	disconnected.workerUnmoved = true
	resp := &StageTrackerResponse{Items: []StageTrackerItem{ready, credit, failed, conflict, duplicate, disconnected}}
	got := flowNotMoving(resp, now)
	want := autobalance.FlowNotMoving{ReadyNotMerging: 1, OldestReady: 2 * time.Hour, AICreditLine: 1, FailedChecks: 1, Conflicts: 1, Duplicates: 1, Disconnected: 1}
	if got.ReadyNotMerging != want.ReadyNotMerging || got.OldestReady != want.OldestReady || got.AICreditLine != want.AICreditLine ||
		got.FailedChecks != want.FailedChecks || got.Conflicts != want.Conflicts || got.Duplicates != want.Duplicates || got.Disconnected != want.Disconnected {
		t.Fatalf("counts = %+v, want %+v", got, want)
	}
	for reason, ref := range map[string]string{
		autobalance.FlowNotMovingReadyNotMerging: "acme/console#10", autobalance.FlowNotMovingAICreditLine: "acme/console#11",
		autobalance.FlowNotMovingFailedChecks: "acme/console#12", autobalance.FlowNotMovingConflicts: "acme/console#13",
		autobalance.FlowNotMovingDuplicates: "acme/console#14", autobalance.FlowNotMovingDisconnected: "acme/console#15",
	} {
		if refs := got.Refs[reason]; len(refs) != 1 || refs[0] != ref {
			t.Errorf("refs[%s] = %v, want [%s]", reason, refs, ref)
		}
	}

	// A row that fits two reasons counts once, under the first: a head that
	// fails the squash sign-off check and conflicts with its base is an AI
	// credit line here, and not also a conflict.
	both := notMovingRow(16)
	both.Simple.Stage, both.Simple.Outcome = simpleStagePR, nil
	both.CIActivity = &StageTrackerActivity{ChecksFailing: []string{github.SquashSignoffCheck, "unit"}}
	both.ConflictsWithBase = true
	got = flowNotMoving(&StageTrackerResponse{Items: []StageTrackerItem{both}}, now)
	if got.AICreditLine != 1 || got.Conflicts != 0 || got.FailedChecks != 0 {
		t.Errorf("two reasons on one row: %+v, want it counted once as an AI credit line", got)
	}

	// The sibling repositories' shared check name counts as an AI credit line
	// too: MessageRewriteCheck accepts both it and the squash sign-off check
	// (hivecommons/hive#28768).
	shared := notMovingRow(19)
	shared.Simple.Stage, shared.Simple.Outcome = simpleStagePR, nil
	shared.CIActivity = &StageTrackerActivity{ChecksFailing: []string{github.AICreditCheck}}
	got = flowNotMoving(&StageTrackerResponse{Items: []StageTrackerItem{shared}}, now)
	if got.AICreditLine != 1 || got.FailedChecks != 0 {
		t.Errorf("shared check name: %+v, want it counted once as an AI credit line", got)
	}

	// Only the loop guard's own park counts as disconnected: a worker's
	// standing conclusion the owner is asked about (workerFinding) is a
	// question, not a park, so it must not land in this number
	// (hivecommons/hive#28745).
	conclusion := notMovingRow(17)
	conclusion.Kind, conclusion.Simple.Stage, conclusion.Simple.Outcome = "issue", simpleStageActionable, nil
	conclusion.workerFinding = "A worker says a person has to decide: which of the two endpoints should go?"
	got = flowNotMoving(&StageTrackerResponse{Items: []StageTrackerItem{conclusion}}, now)
	if got.Disconnected != 0 {
		t.Errorf("a standing conclusion counted as disconnected: %+v, want 0", got)
	}
	// A partly done issue the guard parked keeps both its sentence and the
	// park: it counts once, as disconnected.
	parked := notMovingRow(18)
	parked.Kind, parked.Simple.Stage, parked.Simple.Outcome = "issue", simpleStageActionable, nil
	parked.workerFinding, parked.workerUnmoved = "3 workers in a row could not finish this. Say what to do next.", true
	got = flowNotMoving(&StageTrackerResponse{Items: []StageTrackerItem{parked}}, now)
	if got.Disconnected != 1 {
		t.Errorf("a parked row with its sentence: %+v, want it counted once as disconnected", got)
	}
}

// The verdict may be ready for a quarter of an hour before the change counts
// as not moving: the merge path gets that long to take its turn.
func TestFlowNotMovingReadyWait(t *testing.T) {
	now := mergedTestNow
	row := func(since time.Time) StageTrackerItem {
		it := notMovingRow(10)
		it.Simple.Outcome.Step = string(askpolicy.StepMerge)
		it.StageSince = &since
		return it
	}
	verdict := func(items ...StageTrackerItem) int {
		return flowNotMoving(&StageTrackerResponse{Items: items}, now).ReadyNotMerging
	}
	if got := verdict(row(now.Add(-autobalance.FlowReadyWait))); got != 1 {
		t.Errorf("ready for exactly the wait: %d, want 1", got)
	}
	if got := verdict(row(now.Add(-autobalance.FlowReadyWait + time.Second))); got != 0 {
		t.Errorf("ready for a second less: %d, want 0", got)
	}
	// The verdict is the hive's own, not a label: without the one rule's
	// merge step the row does not count, however long it has stood.
	noVerdict := row(now.Add(-2 * time.Hour))
	noVerdict.Simple.Outcome.Step = ""
	if got := verdict(noVerdict); got != 0 {
		t.Errorf("no verdict of its own: %d, want 0", got)
	}
	// A stage entry the board does not know falls back to when it was opened.
	opened := row(now.Add(-3 * time.Hour))
	opened.StageSince, opened.CreatedAt = nil, timePtr(now.Add(-3*time.Hour))
	if got := verdict(opened); got != 1 {
		t.Errorf("age from the opened time: %d, want 1", got)
	}
}

// A row on hold is paused on purpose, a finished one is done, and one whose
// facts are being read again states nothing the panel may rely on: none of
// them counts as not moving.
func TestFlowNotMovingSkipsHeldDoneAndChecking(t *testing.T) {
	now := mergedTestNow
	held := notMovingRow(10)
	held.Simple.Outcome.State, held.Simple.Outcome.Step = string(askpolicy.StateHeld), string(askpolicy.StepMerge)
	held.StageSince = timePtr(now.Add(-2 * time.Hour))
	done := notMovingRow(11)
	done.Simple.Outcome.State, done.Simple.Outcome.Step = string(askpolicy.StateDone), string(askpolicy.StepMerge)
	done.StageSince = timePtr(now.Add(-2 * time.Hour))
	checking := notMovingRow(12)
	checking.Simple.Outcome.Step, checking.Simple.Checking = string(askpolicy.StepMerge), true
	checking.StageSince = timePtr(now.Add(-2 * time.Hour))
	got := flowNotMoving(&StageTrackerResponse{Items: []StageTrackerItem{held, done, checking}}, now)
	if !notMovingIsNone(got) {
		t.Errorf("counts = %+v, want none", got)
	}
}

// With nothing not moving the line is not there: no count and no refs.
func TestFlowNotMovingEmpty(t *testing.T) {
	moving := notMovingRow(10)
	got := flowNotMoving(&StageTrackerResponse{Items: []StageTrackerItem{moving}}, mergedTestNow)
	if !notMovingIsNone(got) {
		t.Errorf("counts = %+v, want the zero value", got)
	}
}

// The rows a number is made of are named, capped, so a number can open the
// activity monitor on them.
func TestFlowNotMovingRefs(t *testing.T) {
	now := mergedTestNow
	items := make([]StageTrackerItem, flowNotMovingRefs+5)
	for i := range items {
		it := notMovingRow(100 + i)
		it.Simple.Outcome.Step = string(askpolicy.StepMerge)
		it.StageSince = timePtr(now.Add(-time.Hour))
		items[i] = it
	}
	got := flowNotMoving(&StageTrackerResponse{Items: items}, now)
	if got.ReadyNotMerging != flowNotMovingRefs+5 {
		t.Errorf("count = %d, want every row", got.ReadyNotMerging)
	}
	if refs := got.Refs[autobalance.FlowNotMovingReadyNotMerging]; len(refs) != flowNotMovingRefs {
		t.Errorf("refs = %d, want the cap %d", len(refs), flowNotMovingRefs)
	}
}
