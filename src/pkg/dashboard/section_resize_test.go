package dashboard

import (
	"os/exec"
	"strings"
	"testing"
)

// TestSectionResizeBehaviour runs section_resize.test.js: every dashboard
// section keeps a stable height and scrolls inside it, a placeholder of the
// same size shows while a self-rendering section loads, the drag bar on the
// bottom edge resizes it with mouse, touch and keyboard, and the chosen
// height persists in hive.dashboard.section-heights (#27644).
func TestSectionResizeBehaviour(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH - section resize behaviour not executed")
	}
	if out, err := exec.Command(node, "--test", "section_resize.test.js").CombinedOutput(); err != nil {
		t.Fatalf("section resize suite failed: %v\n%s", err, out)
	}
}

// TestSectionResizeStaticWiring pins the CSS, the storage key and the init
// hooks of the fixed-height sections and their resize bar: without the
// stylesheet rule the height never applies, and without the init hooks the
// bar never appears or is not restored after a re-render.
func TestSectionResizeStaticWiring(t *testing.T) {
	html := indexHTML(t)
	for _, want := range []string{
		"[data-dashboard-section][data-section-resizable] > .section-body,",
		"[data-dashboard-section][data-section-resizable].governor {",
		"height: var(--section-h, 420px);",
		"overflow-y: auto;",
		"[data-dashboard-section][data-section-resizable][data-section-loading] { height: var(--section-h, 420px); }",
		"[data-dashboard-section][data-section-loading]::after",
		"[data-dashboard-section].collapsed > .section-resize { display: none; }",
		"const SECTION_HEIGHT_LS_KEY = 'hive.dashboard.section-heights';",
		"function initSectionResize()",
		// The bar must exist before the first status render can re-write the
		// self-rendering sections, and be re-wired after every render pass.
		"dashboardEnsureSections();initializeDashboardSectionCards();initSectionResize();",
		"initializeDashboardSectionCards();\n      // Self-rendering sections (governor, token and cost panels) re-wrote",
	} {
		if !strings.Contains(html, want) {
			t.Errorf("static/index.html is missing section resize wiring %q", want)
		}
	}
	if n := strings.Count(html, "initSectionResize();"); n < 2 {
		t.Errorf("initSectionResize() must be called from both the DOMContentLoaded init and the status render, found %d calls", n)
	}
}
