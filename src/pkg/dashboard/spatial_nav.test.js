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
