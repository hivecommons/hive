package dashboard

import (
	"os/exec"
	"testing"
)

// TestStageTrackerSinceFilter runs the browser-side Since-filter suite under
// node. The suite lifts the shipped functions out of static/index.html and
// pins the basis semantics: bare windows read the item's age (created_at, the
// default), `stage-` windows read time in the current stage (stage_since), a
// row with no timestamp for the chosen basis is excluded, `stale` is
// unchanged, the filter composes with kind / repo / search / author, and the
// count badge equals the filtered row count.
func TestStageTrackerSinceFilter(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH — Since filter not executed")
	}
	if out, err := exec.Command(node, "--test", "stage_tracker_since_filter.test.js").CombinedOutput(); err != nil {
		t.Fatalf("Since-filter node suite failed: %v\n%s", err, out)
	}
}
