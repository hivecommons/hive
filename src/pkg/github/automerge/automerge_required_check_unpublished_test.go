package automerge

import (
	"testing"

	"github.com/hivecommons/hive/pkg/cistatus"
	hgithub "github.com/hivecommons/hive/pkg/github"
)

// The drift guard rewrites required-check-missing:<ctx> to
// required-check-missing-unpublished:<ctx>. That is a refinement, not a new
// shape: the refiners keyed on the bare prefix must still act on it, or a
// drift flag (possibly a false positive) silently turns off the
// skipped-by-design, never-reported and held-run re-checks.
func TestRequiredCheckMissingUnpublishedReachesRefiners(t *testing.T) {
	const check = "build_main / Check all testing builds successful"
	unpublished := cistatus.RequiredCheckMissingUnpublishedPrefix + check

	if !contributorHeldRunsReason(unpublished) {
		t.Errorf("contributorHeldRunsReason(%q) = false, want true", unpublished)
	}
	if adoptionCIPending(stageObservation{LaneReason: unpublished}) {
		t.Errorf("adoptionCIPending(%q) = true, want false (a missing check is not running)", unpublished)
	}
	st := hgithub.CommitCIState{SkippedCheckRuns: map[string]bool{"build_main": true}}
	var c *Engine
	if got, want := c.requiredCheckSkippedReason("acme/widget", 7, "abc", st, unpublished), requiredCheckSkippedPrefix+check; got != want {
		t.Errorf("requiredCheckSkippedReason(%q) = %q, want %q", unpublished, got, want)
	}
}
