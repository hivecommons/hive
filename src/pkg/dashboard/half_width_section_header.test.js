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

// lastRuleIndex finds the last rule whose selector list contains `selector`
// exactly. A later pseudo-element rule (…-tiles::-webkit-scrollbar) repeats the
// class name as a substring, so a bare lastIndexOf lands inside that rule and
// asserts on its declarations instead of the strip's.
function isSelectorEnd(i, selector) {
  const ch = css[i + selector.length] || '';
  return ch === '' || ch === '{' || ch === ',' || /\s/.test(ch);
}

function lastRuleIndex(selector) {
  let found = -1;
  for (let i = css.indexOf(selector); i >= 0; i = css.indexOf(selector, i + 1)) {
    if (isSelectorEnd(i, selector)) found = i;
  }
  return found;
}

function block(selector) {
  // Later rules override earlier ones; the tightened rules are appended after
  // the original declarations, so inspect the last matching rule.
  const i = lastRuleIndex(selector);
  assert.ok(i >= 0, 'selector not found: ' + selector);
  const open = css.indexOf('{', i);
  const close = css.indexOf('}', open);
  assert.ok(open > i && close > open, 'malformed rule: ' + selector);
  return css.slice(open + 1, close);
}

function selectorList(selector) {
  const i = lastRuleIndex(selector);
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
  // The strip scrolls by trackpad/wheel but paints no bar: hidden, not thin,
  // and the WebKit pseudo-element is hidden too (hivecommons/hive#24197).
  assert.match(strips, /scrollbar-width:\s*none/, 'the strip hides its scrollbar');
  assert.doesNotMatch(strips, /scrollbar-width:\s*thin/, 'a thin bar still paints over the tiles');
  const bar = block('.dash-card-summary .agents-collapsed-tiles::-webkit-scrollbar');
  assert.match(bar, /display:\s*none/, 'the WebKit scrollbar is hidden');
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
