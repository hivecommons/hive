package dashboard

import (
	"os/exec"
	"strings"
	"testing"
)

// TestNavGroupsBrowserBehavior runs the nav_groups.test.js suite under node,
// exercising order normalization, hidden-group skipping, heading move controls,
// layout lock and display-mode non-persistence (#23547), plus pointer and
// keyboard group moves, collapse with active and waiting markers, and the
// arrangement's round trip through the layout snapshot (#23545).
func TestNavGroupsBrowserBehavior(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH — nav-groups behavior was NOT executed")
	}
	if out, err := exec.Command(node, "--test", "nav_groups.test.js").CombinedOutput(); err != nil {
		t.Fatalf("nav-groups node suite failed: %v\n%s", err, out)
	}
}

// TestNavGroupsStaticWiring pins that the generated dashboard carries the
// nav-groups module, its heading control styles, and its layout-lock rules.
func TestNavGroupsStaticWiring(t *testing.T) {
	html := indexHTML(t)
	for _, want := range []string{
		`var NAV_GROUPS_ORDER_KEY = 'hive.dashboard.navGroupsOrder';`,
		`function navGroupsNormalizeOrder(`,
		`function navGroupsMoveInOrder(`,
		`function navGroupsMove(`,
		`function navGroupsRefresh(`,
		`.oc-nav-group-drag-handle`,
		`.oc-nav-group-move-btn`,
		`body.dashboard-layout-locked .oc-nav-group-drag-handle`,
		`var NAV_GROUPS_COLLAPSED_KEY = 'hive.dashboard.navGroupsCollapsed';`,
		`function navGroupsDropInOrder(`,
		`function navGroupsHandleGripKey(`,
		`function navGroupsSetCollapsed(`,
		`function navGroupsApplySnapshot(`,
		`.oc-nav-group-toggle`,
		`.oc-nav-group.oc-nav-group-collapsed > :not(.oc-nav-label)`,
		`.oc-nav-group-drop-indicator`,
		// The layout snapshot carries the arrangement (presets, export/import,
		// reset with undo, reset to skin, modified indicator).
		`navGroupOrder:(typeof navGroupsSnapshotOrder==='function'?navGroupsSnapshotOrder():[])`,
		`if(typeof navGroupsApplySnapshot==='function')navGroupsApplySnapshot(state.navGroupOrder,state.navGroupCollapsed);`,
		`if(typeof navGroupsApplySnapshot==='function')navGroupsApplySnapshot(null,{});`,
		`JSON.stringify(a.navGroupOrder)!==JSON.stringify(b.navGroupOrder)`,
	} {
		if !strings.Contains(html, want) {
			t.Errorf("generated index.html missing nav-groups wiring %q", want)
		}
	}
}
