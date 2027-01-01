package dashboard

import (
	"slices"
	"testing"

	"github.com/hivecommons/hive/pkg/stagelabels"
)

// The band classifier's hold set must stay the owner's set: a spelling added
// to stagelabels.MergeHoldLabels parks the PR in the merge lane, so the
// dashboard must render it as held too (hivecommons/hive#29240).
func TestHoldLabelSpellingsMatchStagelabelsOwner(t *testing.T) {
	if !slices.Equal(holdLabelSpellings, stagelabels.MergeHoldLabels) {
		t.Fatalf("holdLabelSpellings = %q, stagelabels.MergeHoldLabels = %q: the dashboard copy drifted from the owner", holdLabelSpellings, stagelabels.MergeHoldLabels)
	}
	if len(holdLabelSpellings) > 0 && &holdLabelSpellings[0] == &stagelabels.MergeHoldLabels[0] {
		t.Fatal("holdLabelSpellings must be a copy, not an alias of the owner's mutable slice")
	}
	for _, l := range stagelabels.MergeHoldLabels {
		if got := holdLabels([]string{l}, "test-hive"); len(got) != 1 {
			t.Errorf("holdLabels(%q) = %q, want the label reported as a hold", l, got)
		}
	}
}
