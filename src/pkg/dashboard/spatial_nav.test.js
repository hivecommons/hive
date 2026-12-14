// Spatial navigation (RFC #22969 S-21): the pure scoring core of
// js/spatial-nav.js — arrow keys pick the best focusable in the pressed
// direction — driven with plain rectangles, plus the tv ticker's
// frame→lines mapping (js/tv-ticker.js).
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const read = (f) => fs.readFileSync(path.join(__dirname, 'static-src/js', f), 'utf8');

function loadScript(file, globals) {
  const defaults = {
    window: { addEventListener: () => {}, dispatchEvent: () => {} },
    document: {
      documentElement: {
        attrs: {},
        setAttribute(k, v) { this.attrs[k] = v; },
        getAttribute(k) { return this.attrs[k]; },
      },
      getElementById: () => null,
      createElement: () => ({ setAttribute: () => {}, appendChild: () => {} }),
      addEventListener: () => {},
    },
  };
  const ctx = vm.createContext(Object.assign(defaults, globals || {}));
  vm.runInContext(read(file) +
    '\nthis.pick = window.hiveSpatialNavPick; this.tickerLines = window.hiveTVTickerLines;', ctx);
  return ctx;
}

function loadSpatialNav() { return loadScript('spatial-nav.js'); }
function loadTvTicker() { return loadScript('tv-ticker.js'); }

test('spatial nav: picks the nearest card below', () => {
  const { pick } = loadSpatialNav();
  const current = { left: 100, top: 100, width: 50, height: 50 };
  const near = { left: 110, top: 300, width: 50, height: 50 };
  const far = { left: 120, top: 600, width: 50, height: 50 };
  const beside = { left: 300, top: 100, width: 50, height: 50 };
  assert.equal(pick(current, [far, near, beside], 'down'), 1);
});

test('spatial nav: alignment beats distance on the cross axis', () => {
  const { pick } = loadSpatialNav();
  const current = { left: 100, top: 100, width: 50, height: 50 };
  const inLineFar = { left: 105, top: 500, width: 50, height: 50 };
  const diagonalNear = { left: 600, top: 140, width: 50, height: 50 };
  assert.equal(pick(current, [inLineFar, diagonalNear], 'down'), 0);
});

test('spatial nav: never moves backwards or onto itself', () => {
  const { pick } = loadSpatialNav();
  const current = { left: 100, top: 100, width: 50, height: 50 };
  const above = { left: 100, top: 0, width: 50, height: 50 };
  const left = { left: 0, top: 100, width: 50, height: 50 };
  assert.equal(pick(current, [above], 'down'), -1);
  assert.equal(pick(current, [left], 'right'), -1);
  assert.equal(pick(current, [current], 'right'), -1);
  assert.equal(pick(null, [current], 'right'), -1);
  assert.equal(pick(current, [], 'right'), -1);
});

test('spatial nav: left and up mirror right and down', () => {
  const { pick } = loadSpatialNav();
  const current = { left: 300, top: 300, width: 50, height: 50 };
  const west = { left: 100, top: 305, width: 50, height: 50 };
  const north = { left: 305, top: 100, width: 50, height: 50 };
  assert.equal(pick(current, [west], 'left'), 0);
  assert.equal(pick(current, [north], 'up'), 0);
});

// The keydown wiring, not just the pure scoring core: an open dialog, menu
// or popover owns the arrow keys, so the D-pad never pulls focus out from
// under it (the tracker decision dialog's ArrowDown entry,
// hivecommons/hive#23140).
function loadSpatialNavPage(ff, overlays, focusables) {
  const listeners = {};
  const rect = (left, top) => ({
    left, top, width: 50, height: 50, right: left + 50, bottom: top + 50,
  });
  const elements = (list) => list.map((r) => ({
    tagName: 'BUTTON',
    _rect: rect(r[0], r[1]),
    getBoundingClientRect() { return this._rect; },
    getClientRects() { return this._hidden ? [] : [this._rect]; },
    focus() { this._page.focused = this; },
  }));
  const page = { focused: null, prevented: false };
  const overlayEls = elements(overlays).map((el) => { el._page = page; return el; });
  const focusableEls = elements(focusables).map((el) => { el._page = page; return el; });
  const document = {
    documentElement: {
      attrs: { 'data-ff': ff },
      setAttribute(k, v) { this.attrs[k] = v; },
      getAttribute(k) { return this.attrs[k]; },
    },
    addEventListener: (type, fn) => { listeners[type] = fn; },
    // The script's overlay probe selects on [role=…]; its focusable scan
    // selects on tag/universal selectors.
    querySelectorAll: (sel) => (sel.indexOf('[role=') === 0 ? overlayEls : focusableEls),
  };
  const ctx = loadScript('spatial-nav.js', {
    document,
    window: {
      addEventListener: () => {},
      dispatchEvent: () => {},
      innerWidth: 1920,
      innerHeight: 1080,
      getComputedStyle: () => ({ visibility: 'visible', display: 'block' }),
    },
  });
  page.listeners = listeners;
  return page;
}

test('spatial nav: an open overlay keeps the arrows', () => {
  const page = loadSpatialNavPage('tv', [[100, 200]], [[100, 400], [100, 700]]);
  page.listeners.keydown({
    key: 'ArrowDown',
    target: { tagName: 'BUTTON' },
    preventDefault() { page.prevented = true; },
  });
  assert.equal(page.focused, null, 'the D-pad must not move focus while a dialog owns the keys');
  assert.equal(page.prevented, false, 'the key is left for the overlay handler');
});

test('spatial nav: with no overlay the D-pad moves focus', () => {
  const page = loadSpatialNavPage('tv', [], [[100, 400], [100, 700]]);
  page.listeners.keydown({
    key: 'ArrowDown',
    target: { tagName: 'BUTTON' },
    preventDefault() { page.prevented = true; },
  });
  assert.ok(page.focused, 'focus moved to a candidate');
  assert.equal(page.prevented, true);
});

test('spatial nav: outside the tv form factor the arrows are untouched', () => {
  const page = loadSpatialNavPage('desktop', [], [[100, 400], [100, 700]]);
  page.listeners.keydown({
    key: 'ArrowDown',
    target: { tagName: 'BUTTON' },
    preventDefault() { page.prevented = true; },
  });
  assert.equal(page.focused, null);
  assert.equal(page.prevented, false);
});

test('tv ticker: a status frame maps to one line per source', () => {
  const { tickerLines } = loadTvTicker();
  const lines = tickerLines({
    governor: { active: true, mode: 'busy', issues: 3, prs: 2 },
    agents: [{ state: 'running' }, { state: 'idle' }, { state: 'running' }],
    yourTurn: { issues: 1, prs: 0 },
  });
  assert.equal(lines.length, 3);
  assert.equal(lines[0].source, 'governor');
  assert.match(lines[0].text, /busy/);
  assert.match(lines[1].text, /3 agents · 2 running/);
  assert.match(lines[2].text, /your turn: 1 issues · 0 PRs/);
});

test('tv ticker: an empty or partial frame yields fewer lines', () => {
  const { tickerLines } = loadTvTicker();
  // The lines come from the vm realm, so compare lengths, not prototypes.
  assert.equal(tickerLines(null).length, 0);
  assert.equal(tickerLines({}).length, 0);
  assert.equal(tickerLines({ agents: [] }).length, 0);
  assert.equal(tickerLines({ governor: { mode: 'idle', issues: 0, prs: 0 } }).length, 1);
});
