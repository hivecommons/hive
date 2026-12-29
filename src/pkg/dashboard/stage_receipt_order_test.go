package dashboard

import (
	"context"
	"testing"
	"time"

	"github.com/hivecommons/hive/pkg/hooks"
)

// A reader that can see the new stage must also see the receipt of the stage
// that just finished.
func TestAdvanceStageLeaseRecordsReceiptBeforeStageIsVisible(t *testing.T) {
	hub, s, _, _ := spekHub(t)
	off := false
	s.deps.Config.Runs.Checkpoints.Spec = &off
	now := time.Now()
	spekLease(t, hub, StageSpec, now)

	// The transition hook fires after the new stage is persisted and unlocked.
	fired, receiptsAtFire := 0, 0
	s.deps.HookFire = func(_ context.Context, p hooks.Payload) {
		if p.Transition != hooks.TransitionStageCompleted {
			return
		}
		fired++
		receiptsAtFire = spekStageReceipts(s, StageSpec)
	}

	if err := s.AdvanceStageLease(spekIdentity, spekTaskID, StagePlan, now, []byte(`{}`), map[string]string{stageAttrRunKey: spekRunKey}); err != nil {
		t.Fatalf("AdvanceStageLease: %v", err)
	}
	if fired != 1 {
		t.Fatalf("stage_completed hooks = %d, want 1", fired)
	}
	if receiptsAtFire != 1 {
		t.Fatalf("spec receipts when the plan stage became visible = %d, want 1", receiptsAtFire)
	}
	if got := spekStageReceipts(s, StageSpec); got != 1 {
		t.Fatalf("spec receipts after advance = %d, want 1", got)
	}
}
