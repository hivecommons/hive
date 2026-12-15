// Half/third-span card headers (#24085 audit).
//
// A card that shares a row is narrow (half of the grid, a third in the denser
// skins), yet its collapsed summary strip used a fixed min(320-820px, 36-58vw)
// width and the header's flex children could not shrink. In a half column the
// strip started outside the card and painted over the title; inside the tiles
// `grid-template-rows: 1fr 1fr` resolved the second row to zero, so the name,
// status chip and countdown overlapped. Collapsed heights also changed between
// refreshes, which moves the page on Safari (no native scroll anchoring).
//
// The fix is shared CSS for every summary strip, not per-skin hacks. This suite
// pins the invariants: the header and summary can shrink, the title cannot, and
// every strip is capped at its card width so it scrolls or clips instead of
// overflowing.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const CSS = path.join(__dirname, 'static-src/css/sections-collapse.css');
const css = fs.readFileSync(CSS, 'utf8');
// Comments are stripped before parsing: a comment between two rules otherwise
// prefixes the following selector list and the rule stops matching by name.
const parseable = css.replace(/\/\*[\s\S]*?\*\//g, '');

// Rules are matched by their selector LIST, not by a prefix: a later rule such
// as ".dash-card-summary .agents-collapsed-tiles::-webkit-scrollbar" starts with
// the same text and used to shadow the real declaration when this helper took
// the last indexOf() hit.
function rules() {
  const out = [];
  const re = /([^{}]+)\{([^{}]*)\}/g;
  let m;
  while ((m = re.exec(parseable))) {
    out.push({ list: m[1].split(',').map((x) => x.trim()).filter(Boolean), body: m[2] });
  }
  return out;
}

function querySelectors(selector) {
  return selector
    .split(',')
    .map((x) => x.split('{')[0].trim())
    .filter(Boolean);
}

function matchingRules(selector) {
  const want = querySelectors(selector);
  return rules().filter((r) => want.every((w) => r.list.includes(w)));
}

function block(selector) {
  const hits = matchingRules(selector);
  assert.ok(hits.length > 0, 'selector not found: ' + selector);
  return hits[hits.length - 1].body;
}

function selectorList(selector) {
  const i = css.lastIndexOf(selector);
  assert.ok(i >= 0, 'selector not found: ' + selector);
  const open = css.indexOf('{', i);
  return css.slice(css.lastIndexOf('\n', i) + 1, open);
}

test('the card header can shrink while the title keeps its width', () => {
  assert.match(block('.dash-card-header {'), /min-width:\s*0/, 'header must be allowed to shrink');
  const title = block('.dash-card-header .dash-card-title {');
  assert.match(title, /flex:\s*0 1 auto/, 'title may shrink, but only to its floor');
  assert.match(title, /min-width:\s*4rem/, 'title keeps a floor');
  assert.match(block('.dash-card-header .dash-card-title-text {'), /text-overflow:\s*ellipsis/, 'a long title ellipsizes inside the card');
  assert.match(block('.dash-card-header .dash-card-subtitle {'), /max-width:\s*100%/, 'a long subtitle is clipped to the card');
});

test('the collapsed summary is a shrinkable, clipped flex item', () => {
  const summary = block('.dash-card-summary { flex: 1 1 auto;');
  for (const decl of [/flex:\s*1 1 auto/, /min-width:\s*0/, /max-width:\s*100%/, /overflow:\s*hidden/]) {
    assert.match(summary, decl, 'collapsed summary must shrink and clip: ' + decl);
  }
});

test('every summary strip is capped at the card width', () => {
  for (const cls of ['mini-summary-strip', 'audit-collapsed-summary', 'agents-collapsed-tiles', 'repos-collapsed-tiles']) {
    const rule = block('.dash-card-summary .' + cls);
    for (const decl of [/width:\s*auto/, /max-width:\s*100%/, /min-width:\s*0/, /flex:\s*1 1 auto/]) {
      assert.match(rule, decl, cls + ' is not capped to the card: ' + decl);
    }
  }
});

test('collapsed tile strips do not grow their card height', () => {
  const strips = block('.dash-card-summary .agents-collapsed-tiles,');
  assert.match(strips, /height:\s*auto/, 'fixed 26px strip height changes with wrap; use auto');
  assert.match(strips, /overflow-x:\s*auto/);
  assert.match(strips, /overflow-y:\s*hidden/, 'tiles must not spill vertically out of the header');
});

test('agent and repo tiles size their two rows instead of collapsing to zero', () => {
  const tiles = block('.agent-collapsed-tile, .repo-collapsed-tile {');
  assert.match(tiles, /grid-template-rows:\s*auto auto/, '1fr 1fr resolves the second row to zero');
  assert.match(tiles, /min-height:/, 'tiles need a floor so rows cannot collapse');
  assert.match(tiles, /row-gap:/);
});

test('tile text ellipsizes instead of overlapping', () => {
  const decls = block('.agent-collapsed-tile .agent-tile-name');
  assert.match(decls, /text-overflow:\s*ellipsis/);
  assert.match(decls, /white-space:\s*nowrap/);
  assert.match(selectorList('.agent-collapsed-tile .agent-tile-name'), /\.repo-collapsed-tile \.agent-tile-name/,
    'repo tiles share the overlap fix');
});
