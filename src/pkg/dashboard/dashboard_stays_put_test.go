package dashboard

import (
	"os/exec"
	"testing"
)

// TestDashboardStaysPutBehaviour runs dashboard_stays_put.test.js: sections
// are boxes of a fixed height that scroll inside, a reload returns to the
// stored place and holds it while the page fills in, and an answer from a
// hive that is still starting is not drawn over good rows
// (hivecommons/hive#27640).
func TestDashboardStaysPutBehaviour(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH: the stays-put behaviour was NOT executed by this run")
	}
	if out, err := exec.Command(node, "--test", "dashboard_stays_put.test.js").CombinedOutput(); err != nil {
		t.Fatalf("stays-put suite failed: %v\n%s", err, out)
	}
}
