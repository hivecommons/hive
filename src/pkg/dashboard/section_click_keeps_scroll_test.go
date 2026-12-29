package dashboard

import (
	"os/exec"
	"testing"
)

// TestSectionClickKeepsScroll runs section_click_keeps_scroll.test.js: a click
// inside a dashboard section (selecting, opening or expanding an item) leaves
// the scroll position where the reader had it (hivecommons/hive#27798).
func TestSectionClickKeepsScroll(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH: the click-keeps-scroll behaviour was NOT executed by this run")
	}
	if out, err := exec.Command(node, "--test", "section_click_keeps_scroll.test.js").CombinedOutput(); err != nil {
		t.Fatalf("click-keeps-scroll suite failed: %v\n%s", err, out)
	}
}
