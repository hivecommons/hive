package dashboard

import (
	"strings"
	"testing"
)

// TestHiveDoctorsEmptySectionHasNoPlaceholder: an empty doctors section keeps
// its header and its (0) count and renders no sentence. Both the first render
// (the static markup) and the live-update path must agree, or the line flashes
// back in when the last doctor disconnects.
func TestHiveDoctorsEmptySectionHasNoPlaceholder(t *testing.T) {
	html := indexHTML(t)
	if strings.Contains(html, "none connected") {
		t.Error("the doctors section still renders a 'none connected' placeholder")
	}
	// The live path must clear the tree rather than write an empty-state row.
	if !strings.Contains(html, "tree.innerHTML = '';") {
		t.Error("the live doctors update no longer clears an empty section")
	}
	// The header and its count stay: empty reads as empty from the count.
	for _, want := range []string{`id="oc-doctor-tree-count"`, "Hive Doctors"} {
		if !strings.Contains(html, want) {
			t.Errorf("the doctors header lost %q", want)
		}
	}
}

// TestContributorClankerRolesBodyHiddenRule: the body sets display: flex, which
// overrides the UA's [hidden] { display: none }. Without a companion rule the
// hidden attribute toggled by toggleContributorClankerRoles does nothing and
// the disclosure never collapses.
func TestContributorClankerRolesBodyHiddenRule(t *testing.T) {
	if !strings.Contains(indexHTML(t), ".contrib-clanker-body[hidden] { display: none; }") {
		t.Error("config-dialog.css lost the .contrib-clanker-body[hidden] { display: none; } rule; the roles disclosure cannot collapse")
	}
}

// TestContributorClankerRolesDisclosureJS executes the role list: collapsed on
// first render with the counts in the summary, open after a toggle and staying
// open across the re-render, and carrying the per-role guidance when open.
func TestContributorClankerRolesDisclosureJS(t *testing.T) {
	html := indexHTML(t)
	script := strings.Join([]string{
		jsFunc(t, html, "esc"),
		jsConstLine(t, html, "CONTRIB_CLANKER_TIER_RANK"),
		jsConstLine(t, html, "CLANKER_ROLES_SETTING_PATH"),
		jsConstLine(t, html, "CLANKER_ROLES_SETTING_HREF"),
		jsFunc(t, html, "contributorClankerInputID"),
		jsFunc(t, html, "contributorClankerRolesBodyID"),
		"const _clankerRolesOpen = new Set();",
		jsFunc(t, html, "toggleContributorClankerRoles"),
		jsFunc(t, html, "contributorClankerSection"),
	}, "\n") + `
const assert = require('assert');

// --- stubs the section reads from module state -----------------------------
const _clankerAgent = {
  roles_available: ['architect', 'brainstorm', 'reviewer'],
  roles_permitted: ['architect', 'reviewer'],
  role_floors: { architect: 'trusted', brainstorm: 'trusted', reviewer: 'trusted' },
};
const _clankerGrantsByLogin = new Map([['alice', new Set(['brainstorm', 'reviewer'])]]);
function contributorCanGrantClankerRole() { return true; }
function contributorClankerGranted(login) { return _clankerGrantsByLogin.get(String(login || '').toLowerCase()) || new Set(); }
function contributorClankerLimit() { return 0; }
function contributorClankerRunning() { return 0; }

const card = { trust_tier: 'trusted' };
const login = 'Alice';

// --- first render: collapsed, summary carries the counts -------------------
let out = contributorClankerSection(card, login);
assert.ok(out.includes('aria-expanded="false"'), 'first render is collapsed: ' + out);
assert.ok(/id="contrib-clanker-roles-alice"[^>]* hidden/.test(out), 'the body starts hidden: ' + out);
assert.ok(out.includes('aria-controls="contrib-clanker-roles-alice"'), out);
assert.ok(out.includes('<span class="contrib-clanker-summary">2 granted of 3 · 1 not permitted yet</span>'),
  'the summary counts the grants AND the saved-but-unpermitted one: ' + out);
// The guidance stays in the markup (inside the collapsed body).
assert.ok(out.includes('Not permitted on this hive yet. Turn it on in <a href="#settings/hub.clanker_agent_roles">'), out);
assert.ok(out.includes('may run this role in a ClankeR'), out);

// --- a role that is available but not permitted is still described ---------
const all = contributorClankerSection({ trust_tier: 'trusted' }, 'bob');
assert.ok(all.includes('<span class="contrib-clanker-summary">0 granted of 3</span>'),
  'a clean identity gets a clean summary: ' + all);

// --- toggling opens it, and the re-render after a grant keeps it open ------
const body = { hidden: true };
const caret = { textContent: '▸' };
const btn = {
  _attrs: {
    'aria-expanded': 'false',
    'data-arg0': out.match(/data-action="toggleContributorClankerRoles" data-arg0="([^"]+)"/)[1],
    'aria-controls': out.match(/aria-controls="([^"]+)"/)[1],
  },
  getAttribute(n) { return this._attrs[n]; },
  setAttribute(n, v) { this._attrs[n] = v; },
  querySelector() { return caret; },
};
global.document = {
  getElementById(id) { return id === 'contrib-clanker-roles-alice' ? body : null; },
  querySelector(sel) {
    const attr = sel.match(/^\.contrib-clanker-toggle\[([\w-]+)="([^"]+)"\]$/);
    return attr && btn.getAttribute(attr[1]) === attr[2] ? btn : null;
  },
};
toggleContributorClankerRoles(login);
assert.strictEqual(btn._attrs['aria-expanded'], 'true');
assert.strictEqual(body.hidden, false);
assert.strictEqual(caret.textContent, '▾');

// A grant/revoke re-renders the card; the section must not snap shut.
out = contributorClankerSection(card, login);
assert.ok(out.includes('aria-expanded="true"'), 'the section stays open after a toggle: ' + out);
assert.ok(!/id="contrib-clanker-roles-alice"[^>]* hidden/.test(out), out);
assert.ok(out.includes('2 granted of 3'), 'the counts refresh on the re-render: ' + out);

// A different identity is unaffected and still starts collapsed.
assert.ok(contributorClankerSection(card, 'carol').includes('aria-expanded="false"'));

// Toggling shut again closes it.
toggleContributorClankerRoles(login);
assert.strictEqual(btn._attrs['aria-expanded'], 'false');
assert.strictEqual(body.hidden, true);
assert.strictEqual(caret.textContent, '▸');
assert.ok(contributorClankerSection(card, login).includes('aria-expanded="false"'));
`
	runStageTrackerRowActionsScript(t, script)
}
