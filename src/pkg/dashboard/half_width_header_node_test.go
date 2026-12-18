package dashboard

import (
	"os/exec"
	"testing"
)

// TestDashboardHalfWidthSectionHeaders runs the browser-side suites for the
// half/third-span header audit (#24085): every collapsed summary strip must
// fit inside its card, tile rows must not collapse to zero and overlap, and the
// Control panel's full-width reservation must survive a skin snapshot that asks
// for half. The suites live under node because the behaviour is CSS and
// minified layout JS, invisible to the Go compiler.
func TestDashboardHalfWidthSectionHeaders(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH — half-width header layout not executed")
	}
	for _, suite := range []string{"half_width_section_header.test.js", "reserved_full_width.test.js"} {
		if out, err := exec.Command(node, "--test", suite).CombinedOutput(); err != nil {
			t.Fatalf("%s failed: %v\n%s", suite, err, out)
		}
	}
}
