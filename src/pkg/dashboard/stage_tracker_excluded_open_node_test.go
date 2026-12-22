package dashboard

import (
	"os/exec"
	"testing"
)

// TestStageTrackerExcludedOpenWordJS runs stage_tracker_excluded_open.test.js:
// the stage/005 word is the shared "Open · <reason>" helper, and the board
// no longer carries the "Out of the pipeline" wording.
func TestStageTrackerExcludedOpenWordJS(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH — the excluded Open qualifier table was NOT executed by this run")
	}
	if out, err := exec.Command(node, "--test", "stage_tracker_excluded_open.test.js").CombinedOutput(); err != nil {
		t.Fatalf("stage_tracker_excluded_open.test.js: %v\n%s", err, out)
	}
}
