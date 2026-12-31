package dashboard

import (
	"os/exec"
	"testing"
)

// TestDashboardRepoProducerVisit runs the browser-side suite for the repo
// card's producer rotation flag pill (hivecommons/hive#28769) under node:
// the silent-on-visited / present-on-overdue / present-on-never-visited /
// absent-on-paused rendering and the tooltip's rotation window. Skips loudly
// when node is unavailable, so a run that did not execute the rules says so
// rather than report a pass.
func TestDashboardRepoProducerVisit(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH — repo producer rotation pill rules not executed")
	}
	if out, err := exec.Command(node, "--test", "repo_producer_visit.test.js").CombinedOutput(); err != nil {
		t.Fatalf("repo producer rotation pill suite failed: %v\n%s", err, out)
	}
}
