package dashboard

import (
	"strings"
	"testing"
)

// The Control panel (agents-section) collapsed header renders one tile per
// agent in a horizontal strip. Before this fix the strip kept a fixed
// min(820px, 56vw) width and the header's flex children did not shrink, so the
// tiles started outside the card and painted over the section title; a
// half-span card made it far worse. Inside each tile `grid-template-rows: 1fr
// 1fr` resolved the second row to zero on an auto-height grid, so the name,
// status chip and countdown overlapped. The header must also not change height
// between refreshes: a height change above the reader moves the page on Safari,
// which has no native scroll anchoring.
func TestControlPanelCollapsedHeaderConstrainsTiles(t *testing.T) {
	html := indexHTML(t)
	for _, snippet := range []string{
		".dash-card-header { min-width: 0; }",
		".dash-card-header .dash-card-title { flex: 0 0 auto; white-space: nowrap; }",
		".dash-card-summary { flex: 1 1 auto; min-width: 0; max-width: 100%; overflow: hidden;",
		".dash-card-summary .agents-collapsed-tiles,",
		"grid-template-rows: auto auto;",
		"text-overflow: ellipsis;",
		"--control-panel-tile-h:",
	} {
		if !strings.Contains(html, snippet) {
			t.Errorf("static/index.html is missing %q — Control panel header layout regressed", snippet)
		}
	}
}

// Clicking an agent in the left menu starts ocSettleScroll, which recomputes
// the target's document Y every frame. The render-time anchor restore must
// stand down for that window: an anchor captured before the click measures the
// in-flight scroll as drift and scrolls the reader backwards. The agent detail
// is handed to the settle helper so captureScrollAnchor pins the navigation
// target, not whichever section or tracker row is under the viewport.
func TestAgentNavHandsDetailToSettleAndSuppressesRestore(t *testing.T) {
	html := indexHTML(t)
	nav := jsFunc(t, html, "ocScrollToAgentDetail")
	if !strings.Contains(nav, "OC_SCROLL_SETTLE_MS, detail)") {
		t.Errorf("ocScrollToAgentDetail does not pass the detail element as the settle anchor:\n%s", nav)
	}
	if !strings.Contains(html, "function ocScrollSettleActive()") {
		t.Error("ocScrollSettleActive is missing — the settle-hold predicate is gone")
	}
	restore := jsFunc(t, html, "restoreScrollAnchor")
	if !strings.Contains(restore, "ocScrollSettleActive()") {
		t.Errorf("restoreScrollAnchor does not stand down while a navigation settles:\n%s", restore)
	}
	// The #24050 row anchor must still be applied when no navigation holds.
	if !strings.Contains(restore, "anchor.rowKey") {
		t.Errorf("restoreScrollAnchor lost its #24050 keyed-row anchoring:\n%s", restore)
	}
}
