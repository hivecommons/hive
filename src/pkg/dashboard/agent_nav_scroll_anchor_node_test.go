package dashboard

import (
	"os/exec"
	"testing"
)

// TestDashboardAgentNavScrollAnchor runs the browser-side suite for the agent
// navigation / scroll-anchor interaction under node. Clicking an agent in the
// left menu starts a settle loop; a render that lands during that window used
// to restore a stale section or #24050 row anchor, reversing the in-flight
// scroll (visible as the dashboard jumping upward on Safari, which has no
// native scroll anchoring). The suite proves the settle loop is the only
// writer while it holds and that in-section row anchoring still restores.
func TestDashboardAgentNavScrollAnchor(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH — agent navigation anchoring not executed")
	}
	if out, err := exec.Command(node, "--test", "agent_nav_scroll_anchor.test.js").CombinedOutput(); err != nil {
		t.Fatalf("agent navigation scroll-anchor suite failed: %v\n%s", err, out)
	}
}
