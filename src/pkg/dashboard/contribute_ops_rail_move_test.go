package dashboard

import (
	"os/exec"
	"strings"
	"testing"
)

// TestOpsRailMovableOnNarrowScreens runs contribute_ops_rail_move.test.js:
// on narrow screens the Live Activity rail is placed in the card regions at
// its saved hive.ops.rail-slot; wide screens keep it in #ops-shell.
func TestOpsRailMovableOnNarrowScreens(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH - Live Activity move behaviour not executed")
	}
	if out, err := exec.Command(node, "--test", "contribute_ops_rail_move.test.js").CombinedOutput(); err != nil {
		t.Fatalf("Live Activity move suite failed: %v\n%s", err, out)
	}
}

// TestOpsRailMoveStaticWiring pins the markup, CSS and init hooks that make
// the Live Activity rail draggable on narrow screens only.
func TestOpsRailMoveStaticWiring(t *testing.T) {
	body := renderContributePage(t)
	for _, want := range []string{
		`<aside class="ops-rail" id="ops-rail" data-ops-card="log" aria-label="Live Activity">`,
		`class="ops-grip ops-rail-grip" data-ops-grip aria-label="Move Live Activity card"`,
		`var OPS_RAIL_SLOT_KEY='hive.ops.rail-slot';`,
		`.ops-rail .ops-grip.ops-rail-grip{display:none}`,
		`.ops-rail .ops-grip.ops-rail-grip{display:inline-flex}`,
		`.ops-rail.ops-card-ghost{position:fixed}`,
		`opsApplyLayout(opsLayoutNormalize(opsLayoutRead()));opsRailPlace();`,
		`if(id&&id!=='log')out[r].push(id);`,
		`ghost.removeAttribute('id');`,
		`localStorage.removeItem(OPS_RAIL_SLOT_KEY)`,
	} {
		if !strings.Contains(body, want) {
			t.Errorf("missing Live Activity move wiring %q", want)
		}
	}
}
