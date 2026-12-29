package dashboard

import (
	"os/exec"
	"strings"
	"testing"
)

// TestOpsLeftResizeBehaviour runs contribute_ops_left_resize.test.js: the left
// Operations column is resized by its right edge and remembers its width in
// hive.ops.left-width.
func TestOpsLeftResizeBehaviour(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH - left column resize behaviour not executed")
	}
	if out, err := exec.Command(node, "--test", "contribute_ops_left_resize.test.js").CombinedOutput(); err != nil {
		t.Fatalf("left column resize suite failed: %v\n%s", err, out)
	}
}

// TestOpsLeftResizeStaticWiring pins the markup, CSS and init hooks of the
// resizable left column, and that the default columns are unchanged.
func TestOpsLeftResizeStaticWiring(t *testing.T) {
	body := renderContributePage(t)
	for _, want := range []string{
		`.ops-grid{display:grid;grid-template-columns:340px minmax(0,1fr);`,
		`.ops-shell.ops-rail-collapsed .ops-grid{grid-template-columns:minmax(340px,.42fr) minmax(0,1fr)}`,
		`.ops-grid.ops-left-sized,.ops-shell.ops-rail-collapsed .ops-grid.ops-left-sized{grid-template-columns:min(var(--ops-left-w),max(50% - var(--sp-8),100% - var(--sp-8) - 360px)) minmax(0,1fr)}`,
		`.ops-grid.ops-left-sized,.ops-shell.ops-rail-collapsed .ops-grid.ops-left-sized{grid-template-columns:minmax(0,1fr)}`,
		// Both lines, or the strip is placed against the whole grid, not the column.
		`.ops-left-resize{position:absolute;grid-column:1/2;`,
		`  .ops-left-resize{display:none}`,
		`id="ops-left-resize" role="separator" aria-orientation="vertical" aria-controls="ops-left-column"`,
		`var OPS_LEFT_WIDTH_KEY='hive.ops.left-width';`,
		`var OPS_LEFT_MIDDLE_MIN=360;`,
		`try{initOpsLeftResize();}catch`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing left column resize wiring %q", want)
		}
	}
	// A direct /contribute/operations load starts the tab while the script is
	// still evaluating, so the width settings must be assigned above that call.
	code := stripJSComments(mainOpsScript(t))
	decl, tabs := strings.Index(code, "var OPS_LEFT_WIDTH_KEY="), strings.Index(code, "var tabs=document.querySelectorAll('.page-tab')")
	if decl < 0 || tabs < 0 || decl > tabs {
		t.Errorf("OPS_LEFT_WIDTH_KEY is not assigned at the top of the script (decl@%d tabs@%d)", decl, tabs)
	}
}
