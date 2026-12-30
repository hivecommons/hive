// Phone top bar (responsive.css, phone tier below 640px or coarse below
// 820px): the right strip scrolls
// sideways when its chips don't fit. topbar-strip.js keeps it scrolled to
// the end (Help and the account menu) as chips come and go, until the user
// scrolls it. Runs the shipped source against a fake strip.
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const src = fs.readFileSync(path.join(__dirname, 'static-src/js/topbar-strip.js'), 'utf8');

function load({ withStrip = true, byId = {} } = {}) {
  const listeners = {};
  const observers = [];
  const strip = withStrip ? {
    dataset: {}, scrollWidth: 400, clientWidth: 200, _left: 0,
    get scrollLeft() { return this._left; },
    set scrollLeft(v) { this._left = Math.max(0, Math.min(v, this.scrollWidth - this.clientWidth)); },
    addEventListener(type, fn) { listeners[type] = fn; },
  } : null;
  let queried = 0;
  const document = {
    querySelector(sel) { queried++; assert.strictEqual(sel, '.oc-topbar-right'); return strip; },
    getElementById(id) { return byId[id] || null; },
  };
  const window = { addEventListener(type, fn) { listeners['window:' + type] = fn; } };
  function MutationObserver(fn) { this.observe = () => observers.push(fn); }
  function ResizeObserver(fn) { this.observe = () => observers.push(fn); }
  const api = new Function('document', 'window', 'MutationObserver', 'ResizeObserver',
    src + '\nreturn { initTopbarStripScroll, topbarStripAtEnd, initTopbarCenterFloor };')(document, window, MutationObserver, ResizeObserver);
  const userScroll = (to) => { strip.scrollLeft = to; listeners.scroll(); };
  const change = (scrollWidth) => { strip.scrollWidth = scrollWidth; strip.scrollLeft = strip.scrollLeft; observers.forEach(fn => fn()); };
  return { api, strip, userScroll, change, observers, queried: () => queried };
}

test('starts scrolled to the end and follows chips while pinned', () => {
  const { strip, change, observers } = load();
  assert.strictEqual(observers.length, 2, 'resize and mutation observers');
  assert.strictEqual(strip.scrollLeft, 200);
  change(450);
  assert.strictEqual(strip.scrollLeft, 250, 'a new chip keeps the end in view');
});

test('a user scroll holds until they scroll back to the end', () => {
  const { strip, userScroll, change } = load();
  userScroll(0);
  change(450);
  assert.strictEqual(strip.scrollLeft, 0, 'an update does not yank the strip back');
  userScroll(250);
  change(500);
  assert.strictEqual(strip.scrollLeft, 300, 'back at the end, it pins again');
});

test('wires once and tolerates a page without the strip', () => {
  const { api, observers } = load();
  api.initTopbarStripScroll();
  assert.strictEqual(observers.length, 2);
  assert.doesNotThrow(() => load({ withStrip: false }));
});

test('at-end check allows sub-pixel rounding', () => {
  const { api } = load();
  assert.ok(api.topbarStripAtEnd({ scrollLeft: 198.5, clientWidth: 200, scrollWidth: 400 }));
  assert.ok(!api.topbarStripAtEnd({ scrollLeft: 190, clientWidth: 200, scrollWidth: 400 }));
});

// Desktop top bar (#20787): the center group is a size container, so the
// fleet breaker chip never set the middle grid track's minimum and a long
// project name clipped it to "ning". topbar-strip.js publishes the chip
// group's width as --topbar-center-min, the floor topbar.css gives the track.
function fakeCenter(width) {
  const props = {};
  const bar = { style: { setProperty(name, value) { props[name] = value; } } };
  const wrap = { dataset: {}, width, getBoundingClientRect() { return { width: this.width }; } };
  return { bar, wrap, props };
}

test('publishes the fleet breaker chip width as the center track floor', () => {
  const { bar, wrap, props } = fakeCenter(101.2);
  const { observers } = load({ byId: { 'oc-topbar': bar, 'fleet-breaker-wrap': wrap } });
  assert.strictEqual(props['--topbar-center-min'], '102px', 'rounded up so the chip is never a sub-pixel short');
  assert.strictEqual(observers.length, 3, 'strip resize + mutation, and the chip resize observer');
  wrap.width = 0;
  observers.forEach(fn => fn());
  assert.strictEqual(props['--topbar-center-min'], '0px', 'a hidden breaker reserves nothing');
  wrap.width = 240;
  observers.forEach(fn => fn());
  assert.strictEqual(props['--topbar-center-min'], '240px', 'the hub link widening the group widens the floor');
});

test('center floor wires once and tolerates a page without the breaker', () => {
  const { bar, wrap } = fakeCenter(90);
  const { api, observers } = load({ byId: { 'oc-topbar': bar, 'fleet-breaker-wrap': wrap } });
  api.initTopbarCenterFloor();
  assert.strictEqual(observers.length, 3);
  assert.doesNotThrow(() => load({ byId: { 'oc-topbar': bar } }));
});

test('topbar.css floors the center track with the published width', () => {
  const css = fs.readFileSync(path.join(__dirname, 'static-src/css/topbar.css'), 'utf8');
  assert.ok(css.includes('--topbar-grid-columns: auto minmax(var(--topbar-center-min, 0px), 1fr) auto;'),
    'the middle track must not collapse below the fleet breaker chip');
  assert.ok(/\.oc-topbar-center \.nav-chip \{[^}]*flex-shrink: 0;[^}]*white-space: nowrap;/.test(css),
    'center chips keep their full label');
  assert.ok(/@media \(min-width: 641px\) \{\s*\.oc-topbar-right \{ min-width: max-content; \}/.test(css),
    'the right cluster keeps its width at every desktop width, so it cannot spill over the center');
});

test('the browser lane probes top-bar chip overlap from 700 to 1600 px', () => {
  const harness = fs.readFileSync(path.join(__dirname, '../../scripts/dashboard-mobile-shots.mjs'), 'utf8');
  const fixture = fs.readFileSync(path.join(__dirname, '../../scripts/fixtures/dashboard-topbar-chips.mjs'), 'utf8');
  const widths = JSON.parse(harness.match(/const TOPBAR_WIDTHS = (\[[^\]]*\])/)[1]);
  assert.strictEqual(Math.min(...widths), 700);
  assert.strictEqual(Math.max(...widths), 1600);
  assert.match(harness, /topbarChipOverlapFixture\.toString\(\)/);
  assert.match(harness, /if \(topbarFailures\.length\) throw new Error/);
  assert.match(fixture, /overlaps/);
  assert.match(fixture, /in the center group is clipped/);
});

test('marks the strip as scrolled from its start while chips are hidden to the left', () => {
  const { strip, userScroll } = load();
  assert.strictEqual(strip.dataset.overflowStart, 'true');
  userScroll(0);
  assert.strictEqual(strip.dataset.overflowStart, 'false');
  userScroll(200);
  assert.strictEqual(strip.dataset.overflowStart, 'true');
});

test('topbar.css hides the GitHub budget label before the right cluster can overflow its track (#23279)', () => {
  const css = fs.readFileSync(path.join(__dirname, 'static-src/css/topbar.css'), 'utf8');
  const m = css.match(/@container oc-topbar \(max-width: (\d+)px\) \{\s*#oc-gh-budget \.nav-chip__label \{ display: none; \}/);
  assert.ok(m, 'budget label container rule exists');
  assert.ok(Number(m[1]) >= 1750, 'label hides on bars up to 1750px wide, not only under 1000px');
  assert.match(css, /#oc-gh-budget \{ flex-shrink: 1; overflow: hidden; text-overflow: ellipsis; \}/);
});
