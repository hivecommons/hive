package dashboard

import (
	"os/exec"
	"strings"
	"testing"
)

// TestSectionResizeBehaviour runs section_resize.test.js: a dashboard section
// is ONE fixed-height box with ONE drag bar (hivecommons/hive#27640). The
// suite fails when a second sizing mechanism appears on the generated page
// (a section sizing function declared twice, a second sized scroll box inside
// a section, a second bar), and checks that a height saved by the removed
// card-body sizing (#27668) is carried over once.
func TestSectionResizeBehaviour(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH - section resize behaviour not executed")
	}
	if out, err := exec.Command(node, "--test", "section_resize.test.js").CombinedOutput(); err != nil {
		t.Fatalf("section resize suite failed: %v\n%s", err, out)
	}
}

// TestSectionSizingHasOneImplementation is the same guard without node: two
// implementations of fixed-height sections once merged cleanly and passed
// every test while the page had a scroll box inside a scroll box, two drag
// bars and sectionResizeBar declared twice with two meanings.
func TestSectionSizingHasOneImplementation(t *testing.T) {
	html := indexHTML(t)
	for _, fn := range []string{"function sectionResizeBar(", "function sectionResizeEnsure(", "function sectionSizeSet(", "function initSectionSize("} {
		if n := strings.Count(html, fn); n != 1 {
			t.Errorf("static/index.html declares %q %d times, want exactly once", fn, n)
		}
	}
	for _, gone := range []string{
		"initSectionResize",
		"data-section-resizable",
		"data-section-loading",
		"--section-h",
		".section-resize",
		"SECTION_HEIGHT_LS_KEY",
	} {
		if strings.Contains(html, gone) {
			t.Errorf("static/index.html contains %q: the card-body sizing must not come back beside the section boxes", gone)
		}
	}
	for _, want := range []string{
		"height: var(--sec-h); overflow-x: auto; overflow-y: auto;",
		"const SECTION_RESIZE_CLASS = 'sec-resize';",
		"var SECTION_SIZE_LEGACY_KEY = 'hive.dashboard.section-heights';",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("static/index.html is missing %q", want)
		}
	}
}
