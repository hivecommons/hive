package dashboard

import (
	"slices"
	"strings"
	"testing"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// hivecommons/hive#29023: a held duplicate is not offered for repair and its
// row names the PR it waits for, whatever the latest reason says.
func TestRecordedDuplicateHoldOnRowAndLane(t *testing.T) {
	rec := stagelabels.Record{DuplicateHold: stagelabels.DuplicateHold{Winner: 28979, Issue: 28931}}
	it := StageTrackerItem{Repo: "hivecommons/hive", Kind: "pr", Number: 28983, Reason: "check-failing:unit"}
	stageTrackerApplyRecordedDuplicate(&it, rec, true)
	if it.MergeGate == nil || it.MergeGate.DuplicateOf != 28979 || !slices.Contains(it.Modifiers, modNeedsDecision) {
		t.Fatalf("row = %+v", it)
	}
	if got := stageTrackerDuplicateCaption(&it); !strings.Contains(got, "waits for #28979") {
		t.Fatalf("caption = %q", got)
	}
	s := &Server{}
	if v := s.reworkLaneVerdictOf(it, "scanner", nil, nil); !v.skip {
		t.Fatalf("a held duplicate was offered: %+v", v)
	}

	// The winner closed unmerged: the record is cleared and the row is ordinary.
	lifted := StageTrackerItem{Repo: "hivecommons/hive", Kind: "pr", Number: 28983}
	stageTrackerApplyRecordedDuplicate(&lifted, stagelabels.Record{}, true)
	if lifted.MergeGate != nil || lifted.duplicateHeldBy != 0 || stageTrackerDuplicateCaption(&lifted) != "" {
		t.Fatalf("row = %+v", lifted)
	}
}
