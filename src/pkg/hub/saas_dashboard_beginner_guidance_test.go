package hub

import (
	"strings"
	"testing"
)

// The Beginner tier of My Hives shows one card per hive with the primary
// action "Open your hive" and, beside it, the SAME ⋯ management menu the
// fleet table renders. #24829 moved the "Your hive ... is ready" callout,
// and its "Use the ⋯ on your hive's row" line, to Beginner while that tier
// still had no menu: the guidance named an affordance the page did not
// render. The fix is the menu, not the copy - beginner cards now build their
// menu from hiveMenuEntries/hiveMenuHTML (one implementation, one set of
// handlers, one set of server-side role checks) filtered to
// BEGINNER_MENU_IDS, so the line is true.
//
// These tests pin: the card renders the shared trigger, the four entries the
// guidance names, the role gating (greyed with a reason, never a weaker
// path), the destructive confirmations, the keyboard contract, and that the
// guidance line names only ids the Beginner menu offers.

// spokePointerMenuLineLiteral returns the shipped SPOKE_POINTER_MENU_LINE
// literal, so assertions cannot be satisfied by a comment that mentions the
// same words.
func spokePointerMenuLineLiteral(t *testing.T, html string) string {
	t.Helper()
	const marker = "var SPOKE_POINTER_MENU_LINE = '"
	start := strings.Index(html, marker)
	if start < 0 {
		t.Fatal("SPOKE_POINTER_MENU_LINE is not defined")
	}
	rest := html[start+len(marker):]
	end := strings.Index(rest, "';")
	if end < 0 {
		t.Fatal("could not find the end of the SPOKE_POINTER_MENU_LINE literal")
	}
	return rest[:end]
}

// renderBeginnerHivesBody returns the body of renderBeginnerHives.
func renderBeginnerHivesBody(t *testing.T, html string) string {
	t.Helper()
	return scriptWindow(t, html, "function renderBeginnerHives(")
}

// scriptWindow returns the text of a top-level function or var block.
func scriptWindow(t *testing.T, html, startMarker string) string {
	t.Helper()
	start := strings.Index(html, startMarker)
	if start < 0 {
		t.Fatalf("%s not found", startMarker)
	}
	window := html[start:]
	if end := strings.Index(window, "\n    function "); end > 0 {
		window = window[:end]
	}
	if end := strings.Index(window, "\n    /*"); end > 0 && end < len(window) {
		window = window[:end]
	}
	return window
}

// TestHubBeginnerCardRendersSharedRowMenu: every Beginner card calls the
// shared menu with the beginner allowlist, in the action area next to
// "Open your hive", and does not hand-copy menu markup.
func TestHubBeginnerCardRendersSharedRowMenu(t *testing.T) {
	html := dashScript(t)
	body := renderBeginnerHivesBody(t, html)

	if !strings.Contains(body, `'<span class="hive-menu-card">' + hiveMenuHTML(h, {only: BEGINNER_MENU_IDS, showDisabled: true, align: 'right'}) + '</span>'`) {
		t.Errorf("a Beginner card must append the shared ⋯ menu in the action area beside the open button; got:%s", body)
	}
	// The menu must sit in the card head, after the open action.
	openAt := strings.Index(body, "open +")
	menuAt := strings.Index(body, "hive-menu-card")
	if openAt < 0 || menuAt < 0 || menuAt < openAt {
		t.Error("the ⋯ menu must follow the 'Open your hive' action inside the card head")
	}
	// One implementation: the card must not rebuild items or dropdown markup.
	for _, copyInCard := range []string{
		`class="hive-menu-dropdown"`,
		`class="hive-menu-item`,
		`openAccessModal(`,
		`setHiveBreaker(`,
		`deleteHive(`,
	} {
		if strings.Contains(body, copyInCard) {
			t.Errorf("renderBeginnerHives must not copy the row-menu implementation (%q found); it must call hiveMenuHTML", copyInCard)
		}
	}
}

// TestHubBeginnerMenuOffersGuidanceActions: the card's allowlist is exactly
// the four actions the guidance line names, and the shared builder emits an
// entry id for each. The line lives in the Beginner-only callout, so this is
// what makes it truthful.
func TestHubBeginnerMenuOffersGuidanceActions(t *testing.T) {
	html := dashScript(t)

	const wantIDs = `var BEGINNER_MENU_IDS = ['permissions', 'pause', 'funding', 'delete'];`
	if !strings.Contains(html, wantIDs) {
		t.Errorf("BEGINNER_MENU_IDS must stay exactly the four guidance actions; want %q", wantIDs)
	}
	entries := scriptWindow(t, html, "function hiveMenuEntries(")
	for _, id := range []string{"'permissions'", "'pause'", "'funding'", "'delete'"} {
		if !strings.Contains(entries, "add("+id) {
			t.Errorf("hiveMenuEntries must build the %s entry through the shared add() gate; got:%s", id, entries)
		}
	}

	line := spokePointerMenuLineLiteral(t, html)
	for _, action := range []string{"<b>permissions</b>", "<b>pause</b>", "<b>funding</b>", "<b>delete</b>"} {
		if !strings.Contains(line, action) {
			t.Errorf("the guidance must name %q, the menu entry the card offers; got:%s", action, line)
		}
	}
	if !strings.Contains(line, "row menu") && !strings.Contains(line, `aria-label="the row menu"`) {
		t.Errorf("the guidance must point at the row menu the card now renders; got:%s", line)
	}
	if !strings.Contains(line, "on your hive’s row to manage") {
		t.Errorf("the original guidance sentence must stay; the fix is the affordance, not the copy; got:%s", line)
	}
}

// TestHubBeginnerMenuUsesTableGates: the beginner menu is gated by the same
// predicates as the fleet table's menu, so it introduces no weaker path. An
// entry the viewer may not use is rendered disabled with a reason (allowed by
// showDisabled), never as a clickable shortcut.
func TestHubBeginnerMenuUsesTableGates(t *testing.T) {
	html := dashScript(t)
	entries := scriptWindow(t, html, "function hiveMenuEntries(")

	for _, gate := range []string{
		"canManageAccess(h)",                // permissions
		"canBreaker",                        // pause
		"roleAtLeast(h.role, 'read-write')", // funding
		"isHosted && h.role === 'owner'",    // delete
	} {
		if !strings.Contains(entries, gate) {
			t.Errorf("hiveMenuEntries must keep the table's gate %q; got:%s", gate, entries)
		}
	}
	// No beginner-only write path: the entries call the existing handlers,
	// which POST to the endpoints that re-check the role server-side.
	for _, handler := range []string{
		"openAccessModal(",
		"setHiveBreaker(",
		"openOpenRouterFundModal(",
		"deleteHive(",
	} {
		if !strings.Contains(entries, handler) {
			t.Errorf("hiveMenuEntries must reuse the existing handler %q; got:%s", handler, entries)
		}
	}
	// Disabled entries carry their reason to mouse and assistive tech, and
	// cannot be clicked.
	if !strings.Contains(entries, `hive-menu-item--disabled" aria-disabled="true" aria-label="' + escAttr(label + ': ' + reason) + '" title="' + escAttr(reason)`) {
		t.Errorf("a non-permitted entry must render disabled with its reason; got:%s", entries)
	}
	// Every beginner entry supplies a label and a reason, so no action is
	// silently dropped from the card's advertised set.
	for _, reason := range []string{
		"'Needs read-write or higher on this hive'",
		"'Only the hive owner or a hub admin can pause this hive'",
		"'Only the hive owner can delete this hive'",
	} {
		if !strings.Contains(entries, reason) {
			t.Errorf("hiveMenuEntries must explain the %s refusal; got:%s", reason, entries)
		}
	}
}

// TestHubBeginnerMenuDestructiveConfirmations: pause and delete keep their
// existing confirmations, so delete is never one click from a beginner card.
func TestHubBeginnerMenuDestructiveConfirmations(t *testing.T) {
	html := dashScript(t)

	del := scriptWindow(t, html, "async function deleteHive(")
	if !strings.Contains(del, "await hiveConfirm('Delete \"' + name + '\"? This removes the namespace, PV, OCI storage, and all data.')") {
		t.Errorf("deleteHive must keep its confirmation; got:%s", del)
	}
	breaker := scriptWindow(t, html, "async function setHiveBreaker(")
	if !strings.Contains(breaker, "await hiveConfirm(") {
		t.Errorf("setHiveBreaker must keep its confirmation; got:%s", breaker)
	}
	// The delete entry routes through deleteHive (the confirming handler),
	// never a direct fetch.
	entries := scriptWindow(t, html, "function hiveMenuEntries(")
	if !strings.Contains(entries, `onclick="deleteHive(`) {
		t.Errorf("the delete entry must call deleteHive so it inherits the confirmation; got:%s", entries)
	}
	if strings.Contains(entries, "/api/saas/hives/") {
		t.Errorf("the menu must not call the delete endpoint directly; got:%s", entries)
	}
}

// TestHubBeginnerMenuAccessibility: the trigger is a real button with
// aria-haspopup/aria-expanded, the expanded state tracks the dropdown, Escape
// closes the menu and returns focus to the trigger.
func TestHubBeginnerMenuAccessibility(t *testing.T) {
	html := dashScript(t)

	menu := scriptWindow(t, html, "function hiveMenuHTML(")
	for _, want := range []string{
		`<button type="button" class="hive-menu-trigger"`,
		`aria-haspopup="menu"`,
		`aria-expanded="false"`,
		`onkeydown="hiveMenuKey(event)"`,
		`onclick="toggleHiveMenu(`,
	} {
		if !strings.Contains(menu, want) {
			t.Errorf("the shared trigger must carry %q; got:%s", want, menu)
		}
	}

	toggle := scriptWindow(t, html, "function toggleHiveMenu(")
	if !strings.Contains(toggle, `trigger.setAttribute('aria-expanded', 'true')`) ||
		!strings.Contains(toggle, `t.setAttribute('aria-expanded', 'false')`) {
		t.Errorf("toggleHiveMenu must keep aria-expanded in step; got:%s", toggle)
	}

	key := scriptWindow(t, html, "function hiveMenuKey(")
	if !strings.Contains(key, "ev.key === 'Escape'") || !strings.Contains(key, "hiveMenuClose(cell, true)") {
		t.Errorf("Escape must close the menu and ask for focus return; got:%s", key)
	}
	closeFn := scriptWindow(t, html, "function hiveMenuClose(")
	if !strings.Contains(closeFn, "if (focusTrigger) trigger.focus()") {
		t.Errorf("closing on Escape must return focus to the trigger; got:%s", closeFn)
	}
	// The trigger is reachable by Tab and the expanded dropdown is exposed.
	if !strings.Contains(html, `.hive-menu-trigger:focus-visible`) {
		t.Error("the ⋯ trigger must have a visible focus style")
	}
}

// TestHubBeginnerGuidanceTierIsBeginner: the guide that names the menu, and
// the menu's card, are the same tier. The callout stays Beginner-only.
func TestHubBeginnerGuidanceTierIsBeginner(t *testing.T) {
	html := dashScript(t)

	if !strings.Contains(html, `id="spoke-pointer" data-experience-control="spoke-pointer" data-ux-tier="beginner"`) {
		t.Error("#spoke-pointer must render at Beginner, the tier whose cards it explains")
	}
	if !strings.Contains(html, `if (requiredTier === 'beginner') return normalized === 'beginner';`) {
		t.Error("beginner-gated controls must stay beginner-only, so the guidance never appears beside a table it does not describe")
	}
	// The menu's container is inside the beginner-cards render path, which the
	// fleet table's tiers never show.
	if !strings.Contains(html, `'beginner-cards':        { tier: 'beginner' }`) {
		t.Error("beginner-cards must stay beginner-only; the menu belongs to that surface")
	}
}
