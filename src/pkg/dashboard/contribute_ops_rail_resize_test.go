package dashboard

import (
	"os/exec"
	"strings"
	"testing"
)

// TestOpsRailResizeBehaviour runs contribute_ops_rail_resize.test.js: the Live
// Activity log is resized by its left edge and remembers its width in
// hive.ops.rail-width.
func TestOpsRailResizeBehaviour(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH - Live Activity resize behaviour not executed")
	}
	if out, err := exec.Command(node, "--test", "contribute_ops_rail_resize.test.js").CombinedOutput(); err != nil {
		t.Fatalf("Live Activity resize suite failed: %v\n%s", err, out)
	}
}

// TestOpsRailResizeStaticWiring pins the markup, CSS and init hooks of the
// resizable log, its wider default, and the rule that keeps a model name whole.
func TestOpsRailResizeStaticWiring(t *testing.T) {
	body := renderContributePage(t)
	for _, want := range []string{
		`.ops-rail{flex:0 0 min(var(--ops-rail-w,clamp(340px,34vw,420px)),50vw);`,
		`.cc-log-body .cc-loadout-model:not(:has(*)){display:inline-block;max-width:100%;overflow-wrap:anywhere}`,
		`id="ops-rail-resize" role="separator" aria-orientation="vertical"`,
		`.ops-rail.collapsed .ops-rail-resize{display:none}`,
		`  .ops-rail-resize{display:none}`,
		`var OPS_RAIL_WIDTH_KEY='hive.ops.rail-width';`,
		`try{initOpsRailResize();}catch`,
		`opsRailPlace();opsRailWidthReset();`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing Live Activity resize wiring %q", want)
		}
	}
	// A direct /contribute/operations load starts the tab while the script is
	// still evaluating, so the width settings must be assigned above that call.
	code := stripJSComments(mainOpsScript(t))
	decl, tabs := strings.Index(code, "var OPS_RAIL_WIDTH_KEY="), strings.Index(code, "var tabs=document.querySelectorAll('.page-tab')")
	if decl < 0 || tabs < 0 || decl > tabs {
		t.Errorf("OPS_RAIL_WIDTH_KEY is not assigned at the top of the script (decl@%d tabs@%d)", decl, tabs)
	}
}
