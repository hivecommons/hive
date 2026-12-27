package dashboard

import (
	"os/exec"
	"testing"
)

// TestStageTrackerPRLastBoundBehaviour runs
// stage_tracker_pr_last_bound.test.js: a long-lived tab drops the tracker
// item of a PR once it merged (hivecommons/hive#27352).
func TestStageTrackerPRLastBoundBehaviour(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH: PR item retention was NOT executed by this run")
	}
	if out, err := exec.Command(node, "--test", "stage_tracker_pr_last_bound.test.js").CombinedOutput(); err != nil {
		t.Fatalf("PR item retention suite failed: %v\n%s", err, out)
	}
}
