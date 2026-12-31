package dashboard

import (
	"encoding/json"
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

	// The lane's claim-time re-check reads rows back through the served
	// payload's JSON round-trip, where the unexported duplicateHeldBy is
	// gone: the gate the payload carries must keep the hold (the #29035
	// review found the unexported field alone did not).
	back, err := jsonRoundTripTrackerItem(it)
	if err != nil {
		t.Fatalf("round-trip: %v", err)
	}
	if back.duplicateHeldBy != 0 {
		t.Fatalf("the unexported field survived the payload: %+v", back)
	}
	if v := s.reworkLaneVerdictOf(back, "scanner", nil, nil); !v.skip {
		t.Fatalf("a held duplicate was offered after the payload round-trip: %+v", v)
	}
	if s.stageTrackerPoolOffered(back) {
		t.Fatal("the board promised a pickup for a held duplicate")
	}

	// The winner closed unmerged: the record is cleared and the row is ordinary.
	lifted := StageTrackerItem{Repo: "hivecommons/hive", Kind: "pr", Number: 28983}
	stageTrackerApplyRecordedDuplicate(&lifted, stagelabels.Record{}, true)
	if lifted.MergeGate != nil || lifted.duplicateHeldBy != 0 || stageTrackerDuplicateCaption(&lifted) != "" {
		t.Fatalf("row = %+v", lifted)
	}
}

// jsonRoundTripTrackerItem decodes a built row the way the lane's
// claim-time re-check does: through the served tracker payload's JSON.
func jsonRoundTripTrackerItem(it StageTrackerItem) (StageTrackerItem, error) {
	body, err := json.Marshal(struct {
		Items []StageTrackerItem `json:"items"`
	}{Items: []StageTrackerItem{it}})
	if err != nil {
		return StageTrackerItem{}, err
	}
	var tracker struct {
		Items []StageTrackerItem `json:"items"`
	}
	if err := json.Unmarshal(body, &tracker); err != nil {
		return StageTrackerItem{}, err
	}
	return tracker.Items[0], nil
}
