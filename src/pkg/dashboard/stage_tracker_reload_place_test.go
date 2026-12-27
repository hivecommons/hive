package dashboard

import (
	"os/exec"
	"testing"
)

// TestStageTrackerReloadPlaceBehaviour runs stage_tracker_reload_place.test.js:
// a reload returns to the tracker row the reader was on, or its nearest
// surviving neighbour (hivecommons/hive#27352).
func TestStageTrackerReloadPlaceBehaviour(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH: reload place behaviour was NOT executed by this run")
	}
	if out, err := exec.Command(node, "--test", "stage_tracker_reload_place.test.js").CombinedOutput(); err != nil {
		t.Fatalf("reload place suite failed: %v\n%s", err, out)
	}
}
