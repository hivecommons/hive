package dashboard

import (
	"os/exec"
	"testing"
)

// TestDashboardRepoRoleCoverage runs the browser-side suite for the repo
// card's role coverage pill (hivecommons/hive#28769) under node: the summary
// counts, the tooltip's setting names, and the pill's silent-on-full /
// present-on-gap / absent-on-paused rendering. Skips loudly when node is
// unavailable, so a run that did not execute the rules says so rather than
// report a pass.
func TestDashboardRepoRoleCoverage(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH — repo role coverage pill rules not executed")
	}
	if out, err := exec.Command(node, "--test", "repo_role_coverage.test.js").CombinedOutput(); err != nil {
		t.Fatalf("repo role coverage suite failed: %v\n%s", err, out)
	}
}
