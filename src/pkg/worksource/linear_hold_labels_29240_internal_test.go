package worksource

import (
	"slices"
	"testing"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// Linear hold gating must use the owner's merge-hold set, so a spelling
// added to stagelabels.MergeHoldLabels gates Linear issues the same way it
// gates GitHub ones (hivecommons/hive#29240).
func TestDefaultLinearHoldLabelsMatchStagelabelsOwner(t *testing.T) {
	if !slices.Equal(defaultLinearHoldLabels, stagelabels.MergeHoldLabels) {
		t.Fatalf("defaultLinearHoldLabels = %q, stagelabels.MergeHoldLabels = %q: the Linear copy drifted from the owner", defaultLinearHoldLabels, stagelabels.MergeHoldLabels)
	}
	if len(defaultLinearHoldLabels) > 0 && &defaultLinearHoldLabels[0] == &stagelabels.MergeHoldLabels[0] {
		t.Fatal("defaultLinearHoldLabels must be a copy, not an alias of the owner's mutable slice")
	}
}
