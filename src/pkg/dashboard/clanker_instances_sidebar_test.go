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
		// Aggregate content is unchanged: role, @login, ×N and the badge,
		// with the not-authorized lock pill last when a row carries one.
		`<span class="oc-clanker-owner">@' + esc(login) + '</span>`,
		`'<span class="oc-clanker-count">×' + esc(String(n)) + '</span>'`,
		`aria-label="Runs in a ClankeR">ClankeR</span>'`,
		`badge + unauthPill + '</button>' +`,
		// Expanded state persists through the sidebar's existing mechanism.
		`localStorage.getItem('hive-sidebar-collapsed')`,
		`saved[key] = collapsed;`,
		`localStorage.setItem('hive-sidebar-collapsed', JSON.stringify(saved))`,
		// One row per instance: the id and its active items (or the idle
		// marker) share that one line, separated by a middot.
		`'<div class="oc-clanker-instance">'`,
		`'<span class="oc-clanker-instance-id" title="'`,
		`'<span class="oc-clanker-instance-sep" aria-hidden="true">·</span>'`,
		`'<span class="oc-clanker-active-item">'`,
		`'<a class="oc-clanker-active-item" href="' + esc(url) + '" target="_blank" rel="noopener noreferrer"'`,
		`' <span class="oc-clanker-item-title">' + esc(title) + '</span>'`,
		// Idle instances are shown, not hidden.
		`'<span class="oc-clanker-idle">idle</span>'`,
		// Both transports render; only a non-relay carries the marker.
		`transport !== 'relay'`,
		`'<span class="oc-clanker-transport" title="Announced over the display-only presence channel; not a live relay">'`,
		// The toggle is wired into the shared action delegation, and so are
		// the owner's not-authorized actions.
		`case 'ocToggleClankerInstances': ocToggleClankerInstances(el); break;`,
		`case 'ocClankerAuthorize': ocClankerAuthorize(el); break;`,
		`case 'ocClankerBlock': ocClankerBlock(el); break;`,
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

// TestClankerGroupKeyIsRoleAndLoginOnly pins the operator's grouping rule at
// the bundle level: ONE top-level row per (role, login) across BOTH transports.
// The key once appended ":external:<instance>" for presence-heartbeat rows, so
// a five-worker reviewer farm rendered five separate "reviewer @login" rows
// while relay instances of the same role grouped into one "×N" row. The
// instances (and their items) must live in the child rows, never in the key.
func TestClankerGroupKeyIsRoleAndLoginOnly(t *testing.T) {
	page := indexHTML(t)
	keyFn := jsFunc(t, page, "_clankerGroupKey")
	// Comments may name the transports; the KEY may not read them. The check
	// is on member accesses and the split literal, not on prose.
	for _, forbidden := range []string{".transport", ".instance", ":external:"} {
		if strings.Contains(keyFn, forbidden) {
			t.Errorf("_clankerGroupKey still reads %q; grouping must be role+login only: %s", forbidden, keyFn)
		}
	}
	if !strings.Contains(keyFn, `String((a && a.role) || '') + ':' + String((a && a.login) || '')`) {
		t.Errorf("_clankerGroupKey lost its role:login key: %s", keyFn)
	}
	// Role rows use the pair alone. Sessions without a role need separate
	// keys so they can coexist with a real role named "task" for the same login.
	renderFn := jsFunc(t, page, "ocUpdateSidebarAgents")
	for _, want := range []string{
		`const isTask = !!(first && first.taskDriven);`,
		`const domKey = isTask ? clankerTaskDomKey(login) : _clankerDomKey(role, login);`,
		`const persistKey = isTask ? clankerTaskPersistKey(login) : _clankerPersistKey(role, login);`,
	} {
		if !strings.Contains(renderFn, want) {
			t.Errorf("ocUpdateSidebarAgents must use role+login for role groups and separate keys for task sessions, missing %q", want)
		}
	}
}
