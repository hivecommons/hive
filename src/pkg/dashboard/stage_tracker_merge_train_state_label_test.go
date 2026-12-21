package dashboard

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/stageengine/prstage"
)

// TestStageTrackerMergeTrainStateLabel runs the shipped row-state chip logic
// under node: every train-member state renders its exact plain phrase in the
// row's stage area, a row the lane held out of the train renders none (the
// state rides merge_gate or the overlap hint, never merge_train), the words
// come from one table, and the rail class still renders alongside.
func TestStageTrackerMergeTrainStateLabel(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH - merge-train state label not executed")
	}
	if out, err := exec.Command(node, "--test", "stage_tracker_merge_train_state_label.test.js").CombinedOutput(); err != nil {
		t.Fatalf("merge-train state label behavior failed: %v\n%s", err, out)
	}
}

// trainStateHoldStates are the merge-train states whose rows ride no train:
// stageTrackerApplyMergeTrain parks them with merge_train nil and carries the
// state on merge_gate or the overlap hint instead, so the row's state chip
// (which reads merge_train only) shows nothing for them -- the gate pill, the
// claim-conflict caption and the overlap badge carry their words.
var trainStateHoldStates = map[string]bool{
	prstage.MergeTrainStateDuplicateOf:   true,
	prstage.MergeTrainStateClaimConflict: true,
	prstage.MergeTrainStateAdmitted:      true,
}

// TestMergeTrainStatePhraseTableIsComplete walks the prstage.MergeTrainState*
// constants -- the source of truth the wire carries -- against the dashboard's
// one phrase table, both ways: a state that reaches the row as merge_train
// must have a phrase (a new state cannot reach the board as a slug), and a
// hold state must not have one (its row renders no chip, so a phrase for it
// would be words nothing can render -- hivecommons/hive#25865 review).
func TestMergeTrainStatePhraseTableIsComplete(t *testing.T) {
	block := jsConstBlock(t, indexHTML(t), "STAGE_TRACKER_TRAIN_STATE_PHRASE")
	for _, state := range []string{
		prstage.MergeTrainStateFront,
		prstage.MergeTrainStateQueuedBehind,
		prstage.MergeTrainStateRebasing,
		prstage.MergeTrainStateRebaseExhausted,
		prstage.MergeTrainStateDuplicateOf,
		prstage.MergeTrainStateClaimConflict,
		prstage.MergeTrainStateAdmitted,
	} {
		has := strings.Contains(block, "'"+state+"':")
		if trainStateHoldStates[state] {
			if has {
				t.Errorf("STAGE_TRACKER_TRAIN_STATE_PHRASE has a phrase for hold state %q: its row rides no train and renders no chip", state)
			}
			continue
		}
		if !has {
			t.Errorf("STAGE_TRACKER_TRAIN_STATE_PHRASE has no phrase for state %q", state)
		}
	}
}
