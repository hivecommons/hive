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
		"[data-dashboard-section][data-section-resizable] > .dash-card > .dash-card-body {",
		"height: var(--section-h, 420px);",
		"overflow-y: auto;",
		"[data-dashboard-section][data-section-resizable][data-section-loading] {",
		// Without the id the phone layout's overflow: clip wins and every
		// monitor row past the fixed height is unreachable.
		"body:not(.kiosk-mode):not(.ham-chromeless) #activity-monitor-section[data-section-resizable] > .dash-card > .dash-card-body { --navbar-sticky-height: 0px; overflow-y: auto; }",
		// Scrolled into view, the monitor's sticky bar must clear the navbar.
		"#activity-monitor-section[data-section-resizable] .ham-sticky { scroll-margin-top: var(--section-navbar-height); }",
		// 12px bar + 2 x 16px = the 44px touch target.
		".section-resize::before { content: ''; position: absolute; inset: -16px 0; }",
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
	// The governor's card body already has the height; giving it to the section
	// too nests two scroll boxes and scrolls the drag bar out of view.
	if strings.Contains(html, "[data-section-resizable].governor {") {
		t.Error("the governor section must not get the fixed height on top of its card body")
	}
	if n := strings.Count(html, "initSectionResize();"); n < 2 {
		t.Errorf("initSectionResize() must be called from both the DOMContentLoaded init and the status render, found %d calls", n)
	}
}
