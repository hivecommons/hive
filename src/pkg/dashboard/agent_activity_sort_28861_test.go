package dashboard

import (
	"os/exec"
	"strings"
	"testing"
)

// TestAgentActivityColumnSort runs the Activity card's column sort (#28861):
// real-time order for "Since last action", soonest end for "Reserved", "—"
// rows last in both directions, ties in the left menu's order, the heading's
// aria-sort, and the click cycle that ends back in the menu's order.
func TestAgentActivityColumnSort(t *testing.T) {
	node, err := exec.LookPath("node")
	if err != nil {
		t.Skip("node not on PATH — Activity card sort was NOT executed by this run")
	}
	html := indexHTML(t)
	script := strings.Join([]string{
		// The package's shared jsConstBlock (dashboard_collapse_defaults_12014_test.go)
		// reads to the first ";\n", which is the closing "];" here: the value's
		// entries end with commas, never semicolons. jsConstLine cannot read
		// this multi-line value — it cuts at the first newline and left the
		// harness a SyntaxError (review of #28865) — and a second, bracket-
		// matching jsConstBlock declared here redeclared the shared one and
		// broke the whole package's build.
		jsConstBlock(t, html, "AGENT_ACTIVITY_COLUMNS"),
		"let _agentActivitySort = null; let rendered = 0; function renderAgentActivity() { rendered++; }",
		"const agentStateText = (a) => a.stateWord || 'idle';",
		"const agentNowHtml = (a) => '<b>' + (a.nowText || 'Idle') + '</b>';",
		"const agentNowAgo = (ms) => Math.round(ms / 60000) + ' min ago';",
		"const agentNowItem = (repo) => repo === 'hidden' ? null : { repo };",
		"const agentNowReservations = (a) => a.res || [];",
		jsFunc(t, html, "agentActivitySinceMs"),
		jsFunc(t, html, "agentActivitySinceText"),
		jsFunc(t, html, "agentActivityReservedEnd"),
		jsFunc(t, html, "agentActivitySortValue"),
		jsFunc(t, html, "agentActivitySortRows"),
		jsFunc(t, html, "agentActivityHeadHtml"),
		jsFunc(t, html, "agentActivitySort"),
	}, "\n") + `
const assert = require('assert');
const MIN = 60000;
const now = 1000 * MIN;
const ctx = { hiveNowMs: now, outdated: false };
const act = (repo, ago) => ({ lastAction: { repo, number: 1, action: 'x', at: new Date(now - ago).toISOString() } });
const agents = [
  Object.assign({ name: 'a', busy: 'idle' }, act('r', 120 * MIN)),   // 2h
  Object.assign({ name: 'b', busy: 'idle' }, act('r', 9 * MIN)),     // 9m
  { name: 'c', busy: 'idle' },                                        // no time: —
  Object.assign({ name: 'd', busy: 'idle' }, act('hidden', MIN)),    // hidden item: —
  { name: 'e', busy: 'working', lastKickAt: new Date(now - 30 * MIN).toISOString() },
  Object.assign({ name: 'f', busy: 'idle' }, act('r', 9 * MIN)),     // ties b
];
const names = (s) => agentActivitySortRows(agents, s, ctx).map(a => a.name).join('');
assert.strictEqual(names(null), 'abcdef');
// 9m before 30m before 2h; "—" rows last; equal rows (b, f) in menu order.
assert.strictEqual(names({ key: 'since', dir: 'asc' }), 'bfeacd');
// Reversed: "—" rows still last, in menu order, hidden time not revealed.
assert.strictEqual(names({ key: 'since', dir: 'desc' }), 'aebfcd');
assert.strictEqual(agentActivitySinceText(agents[4], ctx), 'started 30 min ago');

// Reserved: soonest end first, not the item's name.
const res = [
  { name: 'x', res: [{ c: { repo: 'zzz', issue: 1 }, ends: 500 }] },
  { name: 'y', res: [{ c: { repo: 'aaa', issue: 1 }, ends: 100 }] },
  { name: 'z', res: [{ c: { repo: 'hidden', issue: 1 }, ends: 50 }] },
  { name: 'w' },
];
const rn = (s) => agentActivitySortRows(res, s, ctx).map(a => a.name).join('');
assert.strictEqual(rn({ key: 'reserved', dir: 'asc' }), 'yxzw');
assert.strictEqual(rn({ key: 'reserved', dir: 'desc' }), 'xyzw');

// Text columns, numeric-aware and case-insensitive.
const st = [{ name: 'p', stateWord: 'working' }, { name: 'q', stateWord: 'Idle' }, { name: 'r', stateWord: 'paused' }];
assert.strictEqual(agentActivitySortRows(st, { key: 'state', dir: 'asc' }, ctx).map(a => a.name).join(''), 'qrp');

// Input is not mutated; headings carry aria-sort for the active column only.
assert.strictEqual(agents.map(a => a.name).join(''), 'abcdef');
const head = agentActivityHeadHtml({ key: 'since', dir: 'desc' });
assert.strictEqual((head.match(/aria-sort="descending"/g) || []).length, 1);
assert.strictEqual((head.match(/aria-sort="none"/g) || []).length, 4);
assert.ok(head.includes('tabindex="0"') && head.includes('data-keydown-action="agentActivitySort"'));

// Click cycle: ascending, descending, back to the menu's order; a key press
// other than Enter or Space does nothing.
agentActivitySort(null, 'since');
assert.deepStrictEqual(_agentActivitySort, { key: 'since', dir: 'asc' });
agentActivitySort(null, 'since');
assert.deepStrictEqual(_agentActivitySort, { key: 'since', dir: 'desc' });
agentActivitySort(null, 'since');
assert.strictEqual(_agentActivitySort, null);
agentActivitySort(null, 'name');
agentActivitySort(null, 'state');
assert.deepStrictEqual(_agentActivitySort, { key: 'state', dir: 'asc' });
const before = rendered;
agentActivitySort({ type: 'keydown', key: 'Tab', preventDefault() {} }, 'now');
assert.strictEqual(rendered, before);
agentActivitySort({ type: 'keydown', key: 'Enter', preventDefault() {} }, 'now');
assert.deepStrictEqual(_agentActivitySort, { key: 'now', dir: 'asc' });
`
	if out, err := exec.Command(node, "-e", script).CombinedOutput(); err != nil {
		t.Fatalf("node Activity card sort fixture failed: %v\n%s", err, out)
	}
}
