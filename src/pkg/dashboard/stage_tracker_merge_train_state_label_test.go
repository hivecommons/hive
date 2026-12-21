package dashboard

import (
	"os/exec"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/stageengine/prstage"
)

// TestStageTrackerMergeTrainStateLabel runs the shipped row-state chip logic
// under node: every merge-train state renders its exact plain phrase in the
// row's stage area, a non-train row renders none, the words come from one
// table, and the rail class still renders alongside.
func TestStageTrackerMergeTrainStateLabel(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH - merge-train state label not executed")
	}
	if out, err := exec.Command(node, "--test", "stage_tracker_merge_train_state_label.test.js").CombinedOutput(); err != nil {
		t.Fatalf("merge-train state label behavior failed: %v\n%s", err, out)
	}
}

// TestMergeTrainStatePhraseTableIsComplete walks the prstage.MergeTrainState*
// constants -- the source of truth the wire carries -- against the dashboard's
// one phrase table, so a new train state cannot reach the board as a slug.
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
		if !strings.Contains(block, "'"+state+"':") {
			t.Errorf("STAGE_TRACKER_TRAIN_STATE_PHRASE has no phrase for state %q", state)
		}
	}
}
