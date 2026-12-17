package dashboard

import (
	"os/exec"
	"testing"
)

// TestDashboardPagerScrollAnchor runs the browser-side paging anchor suite
// under node. The functions live in the concatenated dashboard script, so the
// suite extracts them (tracker-filter-state.js) and drives a minimal fake DOM:
// it proves hamFilter('page', …) keeps the clicked pager's viewport offset
// across the re-render, so a shorter page no longer drops the reader below the
// Activity Monitor, and that filter changes keep their plain render.
func TestDashboardPagerScrollAnchor(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH — pager scroll anchoring not executed")
	}
	if out, err := exec.Command(node, "--test", "pager_scroll_anchor.test.js").CombinedOutput(); err != nil {
		t.Fatalf("pager scroll-anchor node suite failed: %v\n%s", err, out)
	}
}
