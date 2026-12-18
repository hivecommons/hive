package dashboard

import (
	"os/exec"
	"testing"
)

// TestDashboardScrollAnchorRow runs the browser-side scroll-anchor suite under
// node. The anchor functions live in the concatenated dashboard script, so the
// suite extracts them and drives a minimal fake DOM: it proves the Activity
// Monitor anchors on the first visible keyed tracker row (not the section top
// edge, which sits far above the viewport) so a refresh that changes rows above
// the reader no longer fights native scroll anchoring and shifts the page.
func TestDashboardScrollAnchorRow(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH — scroll anchoring not executed")
	}
	if out, err := exec.Command(node, "--test", "scroll_anchor_row.test.js").CombinedOutput(); err != nil {
		t.Fatalf("scroll-anchor node suite failed: %v\n%s", err, out)
	}
}
