package dashboard

import (
	"strings"
	"testing"
)

// TestClankerInstanceExpandWiring pins the All agents disclosure the operator
// asked for: the aggregate person+role row keeps its ×N count and ClankeR
// badge, becomes keyboard-expandable with aria-expanded, and expands to one
// row per instance with that instance's active items and an idle marker.
// It reads the generated bundle because that is what the browser loads.
func TestClankerInstanceExpandWiring(t *testing.T) {
	page := indexHTML(t)

	for _, want := range []string{
		// The aggregate row is a real button (Enter/Space work) and a
		// disclosure, while keeping the identity the old div carried.
		`'<button type="button" class="oc-nav-item oc-clanker-agent oc-clanker-group-header'`,
		`' data-action="ocToggleClankerInstances"'`,
		`' aria-expanded="' + (isCollapsed ? 'false' : 'true') + '"'`,
		`' aria-controls="' + esc(domKey) + '"'`,
		// Aggregate content is unchanged: role, @login, ×N and the badge.
		`<span class="oc-clanker-owner">@' + esc(login) + '</span>`,
		`'<span class="oc-clanker-count">×' + esc(String(n)) + '</span>'`,
		`'<span class="oc-runner-badge" role="img" aria-label="Runs in a ClankeR">ClankeR</span></button>'`,
		// Expanded state persists through the sidebar's existing mechanism.
		`localStorage.getItem('hive-sidebar-collapsed')`,
		`saved[key] = collapsed;`,
		`localStorage.setItem('hive-sidebar-collapsed', JSON.stringify(saved))`,
		// One row per instance, then one row per active item.
		`'<div class="oc-clanker-instance">'`,
		`'<span class="oc-clanker-instance-id" title="'`,
		`'<div class="oc-clanker-active-item">'`,
		`'<a class="oc-clanker-active-item" href="' + esc(url) + '" target="_blank" rel="noopener noreferrer"'`,
		`' <span class="oc-clanker-item-title">' + esc(title) + '</span>'`,
		// Idle instances are shown, not hidden.
		`'<div class="oc-clanker-idle">idle - no active items</div>'`,
		// Both transports render; only a non-relay carries the marker.
		`transport !== 'relay'`,
		`'<span class="oc-clanker-transport" title="Announced over the display-only presence channel; not a live relay">'`,
		// A granted role with no live instance is visible, display-only.
		`'<span class="oc-clanker-unregistered-badge">unregistered</span></div>'`,
		// The toggle is wired into the shared action delegation.
		`case 'ocToggleClankerInstances': ocToggleClankerInstances(el); break;`,
		// The full-status render feeds the hint list like the live roster.
		`window._lastClankerUnregistered = data.clankerUnregistered || []`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("generated sidebar is missing Clanker-instance wiring %q (run make dashboard-gen)", want)
		}
	}

	// A collapsed row must start hidden: absence from the saved object means
	// collapsed, and only an explicit false expands it.
	for _, want := range []string{
		`const isCollapsed = clankerCollapsed[persistKey] !== false;`,
		`'<div class="oc-clanker-instances' + (isCollapsed ? ' collapsed' : '') + '"`,
	} {
		if !strings.Contains(page, want) {
			t.Errorf("Clanker rows must be collapsed by default: missing %q", want)
		}
	}

	// Titles are escaped, never injected: the item renderer must go through
	// esc() for every server-supplied string it prints.
	itemFn := jsFunc(t, page, "_clankerActiveItemHTML")
	for _, want := range []string{"esc(ref)", "esc(title)", "esc(state)", "esc(url)"} {
		if !strings.Contains(itemFn, want) {
			t.Errorf("_clankerActiveItemHTML does not escape %q", want)
		}
	}
}
