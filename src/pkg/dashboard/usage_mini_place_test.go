package dashboard

import (
	"os/exec"
	"testing"
)

// TestUsageMiniPlaceBehaviour runs usage_mini_place.test.js: the mini usage
// gauges can be dragged and collapsed, and a data refresh leaves both alone
// (hivecommons/hive#28602).
func TestUsageMiniPlaceBehaviour(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH: usage gauge placement was NOT executed by this run")
	}
	if out, err := exec.Command(node, "--test", "usage_mini_place.test.js").CombinedOutput(); err != nil {
		t.Fatalf("usage gauge placement suite failed: %v\n%s", err, out)
	}
}
