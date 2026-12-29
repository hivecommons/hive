// The Activity Monitor keeps the rows a viewer is reading at the same place
// on screen while the dashboard refreshes (hivecommons/hive#27006). The view
// pin (static-src/js/tracker-view-pin.js) is lifted out of index.html and run
// against a small stand-in page: rows with a height, a window that scrolls,
// and a sticky bar. Each test is one of the measured ways the list moved.
// Run: node --test src/pkg/dashboard/stage_tracker_view_pin.test.js
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const html = fs.readFileSync(path.join(__dirname, 'static', 'index.html'), 'utf8');
const begin = html.indexOf('// ── Activity Monitor view pin');
const end = html.indexOf("if (typeof document !== 'undefined') {", begin);
assert.ok(begin >= 0 && end > begin, 'tracker-view-pin.js not found in index.html');
const PIN_SRC = html.slice(begin, end);

const STICKY_BOTTOM = 100;
const VIEW_H = 800;

// A page: a document offset where the list starts, rows of { key, h, leaving },
// and a scroll position. Row rects are derived, so changing the rows or the
// offset above them moves every rect the way a real layout would.
function makePage(rows, opts) {
  opts = opts || {};
  const page = { rows: rows.map(r => Object.assign({ h: 80 }, r)), above: opts.above == null ? 5000 : opts.above, scrollY: opts.scrollY || 0, maxScroll: opts.maxScroll == null ? 1e9 : opts.maxScroll, scrolls: [], viewH: VIEW_H, menu: null, focusKey: '', hoverKey: '', settling: false, now: 1000 };
  const rect = (top, h) => ({ top, bottom: top + h, height: h });
  const rowTop = i => page.above + page.rows.slice(0, i).reduce((a, r) => a + r.h, 0) - page.scrollY;
  const rowNode = i => {
    const r = page.rows[i];
    return { getAttribute: () => r.key, classList: { contains: c => c === 'ham-leaving' && !!r.leaving }, getBoundingClientRect: () => rect(rowTop(i), r.h) };
  };
  const panel = {
    getClientRects: () => [1],
    getBoundingClientRect: () => rect(page.above - page.scrollY, page.rows.reduce((a, r) => a + r.h, 0)),
    contains: () => false,
    querySelectorAll: () => page.rows.map((r, i) => rowNode(i)),
    querySelector: sel => {
      if (sel.indexOf(':hover') >= 0) { const i = page.rows.findIndex(r => r.key === page.hoverKey); return i >= 0 ? rowNode(i) : null; }
      const m = /data-ham-key="([^"]*)"/.exec(sel);
      const key = m ? m[1].replace(/\\(.)/g, '$1') : '';
      const i = page.rows.findIndex(r => r.key === key && !(sel.indexOf(':not(.ham-leaving)') >= 0 && r.leaving));
      return i >= 0 ? rowNode(i) : null;
    },
  };
  const sticky = { getBoundingClientRect: () => rect(0, STICKY_BOTTOM) };
  page.rootClasses = [];
  // Stand-ins for the observers initHamViewPin wires (a row resize with no
  // DOM write, #27798): instances are kept so a test can fire one.
  page.resizeObservers = [];
  page.mutationObservers = [];
  class ResizeObserver {
    constructor(cb) { this.cb = cb; page.resizeObservers.push(this); this.targets = []; }
    observe(t) { this.targets.push(t); }
    disconnect() {}
  }
  class MutationObserver {
    constructor(cb) { this.cb = cb; page.mutationObservers.push(this); }
    observe() {}
    disconnect() {}
    takeRecords() { return []; }
  }
  const env = {
    window: {
      get innerHeight() { return page.viewH; },
      get scrollY() { return page.scrollY; },
      scrollBy: o => { const want = page.scrollY + o.top; const got = Math.max(0, Math.min(page.maxScroll, opts.whole ? Math.round(want) : want)); if (got !== page.scrollY) page.scrolls.push(got - page.scrollY); page.scrollY = got; },
      addEventListener() {},
      removeEventListener() {},
      CSS: { escape: s => String(s).replace(/["\\#/]/g, '\\$&') },
    },
    document: {
      body: {}, activeElement: null, hidden: false,
      getElementById: id => id === 'activity-monitor-panel' ? panel : null,
      documentElement: { classList: { toggle: (name, on) => { page.rootClasses.push((on ? '+' : '-') + name); } } },
      querySelectorAll: () => [sticky],
      addEventListener() {},
      removeEventListener() {},
    },
    getComputedStyle: () => ({ position: 'sticky' }),
    performance: { now: () => page.now },
    CSS: { escape: s => String(s).replace(/["\\#/]/g, '\\$&') },
    stageTrackerItemKey: it => it.key,
    ocScrollSettleActive: () => page.settling,
    requestAnimationFrame: () => 0,
    MutationObserver,
    ResizeObserver,
  };
  const names = Object.keys(env);
  const api = new Function(...names, 'page', `var _hashScrollPending = false; var _stageTrackerMenu = null;
    ${PIN_SRC}
    return { pick: hamViewPinPick, delta: hamViewPinDelta, capture: hamViewPinCapture, apply: hamViewPinApply, active: hamViewPinActive, drop: hamViewPinDrop, selfScrolling: hamViewPinSelfScrolling,
      mutated: hamViewPinMutated, following: () => _hamViewPinFollowing, followUntil: () => _hamViewPinFollowUntil,
      since: hamViewPinSince, current: hamViewPinCurrent, setMenu: m => { _stageTrackerMenu = m; }, touch: (key, at) => { _hamViewPinTouched = { key, at }; }, pin: () => _hamViewPin,
      scrollEvent: hamViewPinScrollEvent, init: initHamViewPin, watchRows: hamViewPinWatchRows, doc: document };`)(...names.map(n => env[n]), page);
  page.api = api;
  page.topOf = key => { const i = page.rows.findIndex(r => r.key === key); return i < 0 ? null : rowTop(i); };
  return page;
}
const keys = n => Array.from({ length: n }, (_, i) => ({ key: 'o/r/issue#' + (i + 1) }));

test('the row nearest the middle of the view leads; a row cut by the sticky bar and a collapsing row do not', () => {
  const p = makePage(keys(30), { scrollY: 5000 + 5 * 80 + 30 - STICKY_BOTTOM }); // row 6 is cut by 30px
  p.rows[6].leaving = true; // the first whole row is on its way out
  const pin = p.api.capture();
  const mid = (STICKY_BOTTOM + VIEW_H) / 2;
  const lead = pin.cands[0];
  assert.strictEqual(lead.key, 'o/r/issue#10');
  assert.ok(lead.top <= mid && lead.top + 80 >= mid, 'the row under the middle of the view is the one the reader is on');
  const order = pin.cands.map(c => c.key);
  assert.ok(order.indexOf('o/r/issue#8') > 0, 'the first whole row that is staying is a fallback');
  assert.ok(order.indexOf('o/r/issue#8') < order.indexOf('o/r/issue#6'), 'ahead of the row the sticky bar cuts');
  assert.ok(!pin.cands.some(c => c.key === 'o/r/issue#7'), 'a collapsing row is never an anchor');
});

test('the candidates run outward from the middle of the view, rows equally near in page order', () => {
  const p = makePage(keys(1));
  const rows = [100, 180, 260, 340, 420, 500, 580, 660, 740].map((top, i) => ({ key: 'r' + (i + 1), top, bottom: top + 80 }));
  // the view is 100..800, its middle 450: r5 (420..500) spans it
  assert.deepStrictEqual(p.api.pick(rows, 100, 800, '', 0, '').map(c => c.key), ['r5', 'r4', 'r6', 'r3', 'r7', 'r2', 'r8', 'r1', 'r9']);
  // the row under the pointer, the focus or an open menu still leads
  assert.strictEqual(p.api.pick(rows, 100, 800, 'r2', 0, '')[0].key, 'r2');
});

test('no tracker row on screen: the pin is off and hands the scroll back', () => {
  const p = makePage(keys(10), { scrollY: 0 });
  assert.strictEqual(p.api.capture(), null);
  assert.strictEqual(p.api.active(), false);
  assert.strictEqual(p.api.apply(), 0);
  assert.deepStrictEqual(p.scrolls, []);
});

test('rows added above the viewport: the anchor row is back at the same offset', () => {
  const p = makePage(keys(30), { scrollY: 5000 + 10 * 80 - STICKY_BOTTOM });
  p.api.capture();
  const before = p.topOf('o/r/issue#11');
  p.rows.unshift({ key: 'o/r/issue#901', h: 80 }, { key: 'o/r/issue#902', h: 95 }, { key: 'o/r/issue#903', h: 80 });
  assert.strictEqual(p.topOf('o/r/issue#11'), before + 255, 'the refresh pushed the row down');
  p.api.apply();
  assert.strictEqual(p.topOf('o/r/issue#11'), before);
  assert.deepStrictEqual(p.scrolls, [255]);
});

test('rows removed above the viewport, and content above the list changing height', () => {
  const p = makePage(keys(30), { scrollY: 5000 + 10 * 80 - STICKY_BOTTOM });
  p.api.capture();
  const before = p.topOf('o/r/issue#11');
  p.rows.splice(0, 3);
  p.api.apply();
  assert.strictEqual(p.topOf('o/r/issue#11'), before);
  p.above += 137; // a banner appeared above the monitor
  p.api.apply();
  assert.strictEqual(p.topOf('o/r/issue#11'), before);
  p.above -= 137;
  p.api.apply();
  assert.strictEqual(p.topOf('o/r/issue#11'), before);
});

test('rows re-ordered above the viewport with the same total height are corrected too', () => {
  const rows = keys(30); rows[2].h = 200;
  const p = makePage(rows, { scrollY: 5000 + 1500 });
  const pin = p.api.capture();
  const lead = pin.cands[0].key;
  const before = p.topOf(lead);
  // the tall row moves from above the viewport to the end: nothing resized
  p.rows.push(p.rows.splice(2, 1)[0]);
  assert.notStrictEqual(p.topOf(lead), before);
  p.api.apply();
  assert.strictEqual(p.topOf(lead), before);
});

test('the anchor row leaves: the nearest surviving neighbour is held instead', () => {
  const p = makePage(keys(30), { scrollY: 5000 + 10 * 80 - STICKY_BOTTOM });
  const pin = p.api.capture();
  const lead = pin.cands[0].key, second = pin.cands[1].key;
  assert.strictEqual(lead, 'o/r/issue#15');
  const next = p.topOf(second);
  p.rows.splice(0, 2); // two rows gone above
  p.rows = p.rows.filter(r => r.key !== lead); // and the anchor itself
  p.api.apply();
  assert.strictEqual(p.topOf(second), next, 'the row next to the old anchor did not move');
});

test('every visible row left the page: a neighbour beyond the viewport still anchors, and with none left nothing scrolls', () => {
  const p = makePage(keys(40), { scrollY: 5000 + 10 * 80 - STICKY_BOTTOM });
  const pin = p.api.capture();
  const visible = pin.cands.filter(c => c.top >= STICKY_BOTTOM && c.top < VIEW_H).map(c => c.key);
  const below = pin.cands.find(c => c.top >= VIEW_H);
  assert.ok(below, 'a neighbour below the viewport is remembered');
  const before = p.topOf(below.key);
  p.rows = p.rows.filter(r => visible.indexOf(r.key) < 0).slice(3);
  p.api.apply();
  assert.strictEqual(p.topOf(below.key), before);
  const q = makePage(keys(20), { scrollY: 5000 + 400 });
  q.api.capture();
  q.rows = [{ key: 'o/r/pr#777', h: 80 }];
  const at = q.scrollY;
  q.api.apply();
  assert.strictEqual(q.scrollY, at, 'nothing to anchor to: the scroll position is left alone');
});

test('the viewer scrolling is never fought: targets move with the window', () => {
  const p = makePage(keys(30), { scrollY: 5000 + 10 * 80 - STICKY_BOTTOM });
  p.api.capture();
  p.scrollY += 333; // wheel or touch momentum, no scroll event delivered yet
  p.api.apply();
  assert.deepStrictEqual(p.scrolls, [], 'no correction for the viewer\'s own scroll');
  // a refresh lands in the same frame as that scroll: only the refresh is undone
  const q = makePage(keys(30), { scrollY: 5000 + 10 * 80 - STICKY_BOTTOM });
  q.api.capture();
  q.scrollY += 333;
  q.rows.unshift({ key: 'o/r/issue#900', h: 64 });
  q.api.apply();
  assert.deepStrictEqual(q.scrolls, [64]);
});

test('the row under the pointer, the focus or an open row menu is the one preferred', () => {
  const p = makePage(keys(30), { scrollY: 5000 + 10 * 80 - STICKY_BOTTOM });
  p.hoverKey = 'o/r/issue#15';
  assert.strictEqual(p.api.capture().cands[0].key, 'o/r/issue#15');
  p.api.setMenu({ items: [{ key: 'o/r/issue#14' }] });
  assert.strictEqual(p.api.capture().cands[0].key, 'o/r/issue#14', 'the menu row wins over the pointer');
  // a row the viewer pressed outranks the pointer for a while (the confirm dialog moved the pointer away)
  p.api.setMenu(null);
  p.api.touch('o/r/issue#16', p.now);
  assert.strictEqual(p.api.capture().cands[0].key, 'o/r/issue#16');
  p.now += 60000;
  assert.strictEqual(p.api.capture().cands[0].key, 'o/r/issue#15', 'and then the pointer row leads again');
  p.api.setMenu({ items: [{ key: 'o/r/issue#14' }] });
  p.api.capture();
  const before = p.topOf('o/r/issue#14');
  // a row between the top of the viewport and the menu row grows (it was expanded by a refresh)
  p.rows.find(r => r.key === 'o/r/issue#12').h = 260;
  p.api.apply();
  assert.strictEqual(p.topOf('o/r/issue#14'), before, 'the row with the open menu stays under the menu');
});

test('a correction is the pin\'s own scroll, so the row menu does not close on it', () => {
  const p = makePage(keys(30), { scrollY: 5000 + 10 * 80 - STICKY_BOTTOM });
  p.api.capture();
  assert.strictEqual(p.api.selfScrolling(), false);
  p.rows.unshift({ key: 'o/r/issue#900', h: 64 });
  p.api.apply();
  assert.strictEqual(p.api.selfScrolling(), true);
  p.now += 1000;
  assert.strictEqual(p.api.selfScrolling(), false, 'a later scroll is the viewer\'s again');
  // the menu's dismiss handler, as shipped: a pin scroll is ignored, any other scroll closes
  const m = html.match(/m\.onAway = e => \{[\s\S]*?\n      \};/);
  assert.ok(m, 'row menu onAway handler not found');
  let closed = 0;
  const onAway = new Function('hamViewPinSelfScrolling', 'stageTrackerCloseMenu', 'el', 'const m = {}; ' + m[0] + ' return m.onAway;');
  onAway(() => true, () => { closed++; }, { contains: () => false })({ type: 'scroll' });
  assert.strictEqual(closed, 0);
  onAway(() => false, () => { closed++; }, { contains: () => false })({ type: 'scroll' });
  assert.strictEqual(closed, 1);
  onAway(() => true, () => { closed++; }, { contains: () => false })({ type: 'pointerdown', target: {} });
  assert.strictEqual(closed, 2, 'a click away still closes during a correction');
});

test('many small corrections do not add up to a drift when the window only scrolls whole pixels', () => {
  const p = makePage(keys(60), { scrollY: 5000 + 20 * 80 - STICKY_BOTTOM, whole: true });
  p.api.capture();
  const before = p.topOf('o/r/issue#21');
  for (let i = 0; i < 200; i++) { p.above += 0.3; p.api.apply(); }
  assert.ok(Math.abs(p.topOf('o/r/issue#21') - before) <= 0.5, 'off by ' + (p.topOf('o/r/issue#21') - before));
});

test('a filter, sort or page change by the viewer is not chased', () => {
  const p = makePage(keys(30), { scrollY: 5000 + 10 * 80 - STICKY_BOTTOM });
  p.api.capture();
  // the viewer re-sorted: the old anchor row is now far down the list
  p.api.drop();
  p.rows.push(p.rows.splice(10, 1)[0]);
  const at = p.scrollY;
  p.api.apply();
  assert.strictEqual(p.scrollY, at);
  // and the render path does drop the pin on a view change, as shipped
  assert.ok(/if \(viewChanged && typeof hamViewPinDrop === 'function'\) hamViewPinDrop\(\);/.test(html), 'renderStageTracker no longer drops the pin on a view change');
});

test('a viewport resize keeps the pin: a phone address bar sliding does not move the list', () => {
  const p = makePage(keys(30), { scrollY: 5000 + 10 * 80 - STICKY_BOTTOM });
  p.api.capture();
  const before = p.topOf('o/r/issue#11');
  // the bar slides away: the viewport is 80px taller and a section sized in viewport units above the list grew with it
  p.viewH += 80; p.above += 52;
  p.api.apply();
  assert.strictEqual(p.topOf('o/r/issue#11'), before);
  p.viewH -= 80; p.above -= 52;
  p.api.apply();
  assert.strictEqual(p.topOf('o/r/issue#11'), before);
  assert.ok(/window\.addEventListener\('resize', hamViewPinKick/.test(html), 'a resize no longer applies the pin');
});

test('a sidebar navigation that is still settling owns the scroll', () => {
  const p = makePage(keys(30), { scrollY: 5000 + 10 * 80 - STICKY_BOTTOM });
  p.api.capture();
  p.settling = true;
  p.rows.unshift({ key: 'o/r/issue#900', h: 64 });
  p.api.apply();
  assert.deepStrictEqual(p.scrolls, []);
});

test('a refresh that re-sorts the anchor row does not drag the view after it', () => {
  const p = makePage(keys(30), { scrollY: 5000 + 10 * 80 - STICKY_BOTTOM });
  const pin = p.api.capture();
  const lead = pin.cands[0].key;
  assert.strictEqual(lead, 'o/r/issue#15');
  assert.strictEqual(pin.cands[0].held, false);
  // the refresh re-sorted the list: the anchor row moved to the end of it
  p.rows.push(p.rows.splice(p.rows.findIndex(r => r.key === lead), 1)[0]);
  assert.ok(p.topOf(lead) > VIEW_H, 'the re-sorted row is far below the viewport');
  p.api.apply();
  // the next candidate that stayed in place is held instead: the view does
  // not go after the re-sorted row, and here the rows above it do not move
  // at all (the rows below closed up by one row's height)
  assert.deepStrictEqual(p.scrolls, []);
  assert.strictEqual(p.topOf(pin.cands[1].key), pin.cands[1].top);
  assert.strictEqual(p.topOf('o/r/issue#11'), STICKY_BOTTOM, 'the head of the screen is where it was');
});

test('the row the viewer is holding is followed even when the refresh re-sorts it', () => {
  const p = makePage(keys(30), { scrollY: 5000 + 10 * 80 - STICKY_BOTTOM });
  p.api.setMenu({ items: [{ key: 'o/r/issue#11' }] });
  const pin = p.api.capture();
  assert.strictEqual(pin.cands[0].key, 'o/r/issue#11');
  assert.strictEqual(pin.cands[0].held, true);
  p.rows.push(p.rows.splice(10, 1)[0]);
  p.api.apply();
  assert.deepStrictEqual(p.scrolls, [1520], 'the view follows the menu row down the list');
  assert.strictEqual(p.topOf('o/r/issue#11'), pin.cands[0].top);
});

test('a row re-sorted by the result of the viewer\'s own action is not chased', () => {
  // hivecommons/hive#27307: "Let hive decide" finished, its toast appeared,
  // and the refresh re-sorted the pressed row to the head of the list — the
  // pin took the pressed row for held and followed it, and the page jumped
  // thousands of pixels away from where the reader was. The pressed row is
  // preferred, never held: the rows that stayed in place keep their position.
  const p = makePage(keys(30), { scrollY: 5000 + 10 * 80 - STICKY_BOTTOM });
  const K = 'o/r/issue#15';
  p.api.touch(K, p.now);
  const pin = p.api.capture();
  assert.strictEqual(pin.cands[0].key, K, 'the pressed row leads while it stays put');
  assert.strictEqual(pin.cands[0].held, false, 'a pressed row is not held');
  const stayed = pin.cands[1];
  const before = p.topOf(stayed.key);
  // the action's result re-sorted the pressed row to the head of the list
  p.rows.unshift(p.rows.splice(p.rows.findIndex(r => r.key === K), 1)[0]);
  assert.ok(p.topOf(K) < STICKY_BOTTOM, 'the re-sorted row left the viewport upwards');
  p.api.apply();
  assert.deepStrictEqual(p.scrolls, [80], 'one row\'s worth of shift, not the distance the pressed row was re-sorted by');
  assert.strictEqual(p.topOf(stayed.key), before, 'the row that stayed in place keeps its position');
});

// hivecommons/hive#27342: the re-sorted row was told apart by counting order changes over the first
// five candidates (the pressed row and the visible rows from the top down), which missed these two.
test('a pressed row re-sorted to below the viewport is not chased', () => {
  // The pressed row sits under four visible rows and its result moves it fifteen places down: it
  // crossed none of the rows above it, only the ones below and the neighbours beyond the viewport.
  const p = makePage(keys(60), { scrollY: 5000 + 10 * 80 - STICKY_BOTTOM });
  const K = 'o/r/issue#15';
  p.api.touch(K, p.now);
  assert.strictEqual(p.api.capture().cands[0].key, K);
  const above = p.topOf('o/r/issue#14');
  p.rows.splice(29, 0, p.rows.splice(14, 1)[0]);
  assert.ok(p.topOf(K) > VIEW_H, 'the re-sorted row left the viewport downwards');
  p.api.apply();
  assert.deepStrictEqual(p.scrolls, [], 'no scroll: the rows above the pressed one stayed put');
  assert.strictEqual(p.topOf('o/r/issue#14'), above);
});

test('a pressed row re-sorted by only two places is not chased', () => {
  const p = makePage(keys(60), { scrollY: 5000 + 10 * 80 - STICKY_BOTTOM });
  const K = 'o/r/issue#13';
  p.api.touch(K, p.now);
  assert.strictEqual(p.api.capture().cands[0].key, K);
  const above = p.topOf('o/r/issue#12');
  p.rows.splice(14, 0, p.rows.splice(12, 1)[0]); // now below #14 and #15
  p.api.apply();
  assert.deepStrictEqual(p.scrolls, [], 'no scroll: the pressed row moved, the rows above it did not');
  assert.strictEqual(p.topOf('o/r/issue#12'), above);
});

test('a pressed row that stays in its place is still the anchor when a row above it grows', () => {
  const p = makePage(keys(30), { scrollY: 5000 + 10 * 80 - STICKY_BOTTOM });
  const K = 'o/r/issue#15';
  p.api.touch(K, p.now);
  p.api.capture();
  const before = p.topOf(K);
  p.rows.find(r => r.key === 'o/r/issue#13').h = 140; // a visible row above gained its result line
  p.api.apply();
  assert.strictEqual(p.topOf(K), before);
});

test('choosing an action from the row menu ends the following before the result lands', () => {
  // The menu closes the moment its item is chosen; the refresh that shows
  // the action's result lands later. Only while the menu is open is its row
  // followed across a re-sort (hivecommons/hive#27307).
  const p = makePage(keys(30), { scrollY: 5000 + 10 * 80 - STICKY_BOTTOM });
  const K = 'o/r/issue#15';
  p.api.setMenu({ items: [{ key: K }] });
  const pin = p.api.capture();
  assert.strictEqual(pin.cands[0].held, true, 'the menu row is held while the menu is open');
  p.api.setMenu(null); // the action was chosen: the menu closed
  p.api.apply();       // the menu leaving the DOM re-measures: the held ends with it
  const stayed = pin.cands[1];
  const before = p.topOf(stayed.key);
  p.rows.unshift(p.rows.splice(p.rows.findIndex(r => r.key === K), 1)[0]);
  p.api.apply();
  assert.deepStrictEqual(p.scrolls, [80], 'the closed menu\'s row is not chased either');
  assert.strictEqual(p.topOf(stayed.key), before, 'the row that stayed in place keeps its position');
});

test('a row that only grows is still followed: growing does not change order', () => {
  const p = makePage(keys(30), { scrollY: 5000 + 10 * 80 - STICKY_BOTTOM });
  const pin = p.api.capture();
  // a row above the viewport was expanded by the refresh
  p.rows[5].h = 260;
  p.api.apply();
  assert.strictEqual(p.topOf(pin.cands[0].key), pin.cands[0].top);
  assert.strictEqual(p.topOf('o/r/issue#11'), STICKY_BOTTOM, 'and every row on screen with it');
});

test('a run-activity timer tick corrects once without restarting the follow loop', () => {
  const p = makePage(keys(30), { scrollY: 5000 + 10 * 80 - STICKY_BOTTOM });
  p.api.capture();
  assert.strictEqual(p.api.following(), false);
  // the elapsed-time label of a running row rewrites itself every 1000ms,
  // shorter than the 1200ms follow window (governor-view.js)
  const tick = { target: { nodeType: 3, parentElement: { closest: () => true } } };
  p.rows.unshift({ key: 'o/r/issue#900', h: 64 });
  p.api.mutated([tick]);
  assert.deepStrictEqual(p.scrolls, [64], 'the shift is still corrected');
  assert.strictEqual(p.api.following(), false, 'the per-frame loop is not restarted');
  assert.strictEqual(p.api.followUntil(), 0, 'the follow window is not extended');
});

test('a mutation batch that mixes a timer tick with a real change still kicks', () => {
  const p = makePage(keys(30), { scrollY: 5000 + 10 * 80 - STICKY_BOTTOM });
  p.api.capture();
  const tick = { target: { nodeType: 3, parentElement: { closest: () => true } } };
  const real = { target: { nodeType: 1, closest: () => null } };
  p.rows.unshift({ key: 'o/r/issue#900', h: 64 });
  p.api.mutated([tick, real]);
  assert.strictEqual(p.api.following(), true, 'a real change in the batch kicks the loop');
  assert.ok(p.api.followUntil() > 0);
  assert.deepStrictEqual(p.scrolls, [64]);
});

test('one owner: the section anchors stand down while a tracker row is pinned', () => {
  assert.ok(/if \(typeof hamViewPinActive === 'function' && hamViewPinActive\(\)\) \{ hamViewPinApply\(\); return; \}/.test(html), 'restoreScrollAnchor no longer defers to the view pin');
  assert.ok(/if \(typeof hamViewPinActive === 'function' && hamViewPinActive\(\)\) \{ hamViewPinKick\(\); _ssQueueCapture\(\); return; \}/.test(html), 'the scroll stabilizer no longer defers to the view pin');
  // the stabilizer's resize callback is the last one before the paint: the pin must act in it even
  // inside the stabilizer's own resize quiet window, or a viewport resize is corrected a frame late
  const ss = html.slice(html.indexOf('function _ssCorrect()'));
  assert.ok(ss.indexOf('hamViewPinKick()') < ss.indexOf('_ssResizeQuietUntil'), 'the scroll stabilizer checks its resize quiet window before deferring to the view pin');
  assert.ok(/#activity-monitor-section \{ overflow-anchor: none; \}/.test(html), 'native scroll anchoring is back on inside the monitor: it double-counts the pin');
});

test('the evidence card keeps its status line while idle, so a poll does not move what is below it', () => {
  // "Refreshing evidence…" used to be inserted for the length of each poll and removed again: 20.5px
  // of movement, twice per poll, for anyone reading the throughput section below the card.
  const start = html.indexOf('function renderEvidenceSummary(');
  assert.ok(start >= 0, 'renderEvidenceSummary not found');
  const body = html.slice(start, html.indexOf('function evFetchStatusText(', start));
  assert.ok(body.includes(`(evStatusHtml(true) || '<div class="ev-status ev-status-idle" aria-hidden="true">&nbsp;</div>')`), 'the idle status line is no longer reserved');
});

test('a pressed row that comes back one row lower while its stand-in collapses is not adopted at that passing offset', () => {
  // The sequence a row action produces: the row is pressed, leaves the payload (held in place, marked),
  // a row takes its slot, the re-read brings the pressed row back below the stand-in that is now the one
  // collapsing out, and then the stand-in is gone and the list is as it was.
  const p = makePage(keys(30), { scrollY: 5000 + 10 * 80 - STICKY_BOTTOM });
  const K = 'o/r/issue#15';
  const before = p.topOf(K), top = p.topOf('o/r/issue#11');
  p.api.touch(K, p.now);
  assert.strictEqual(p.api.capture().cands[0].key, K);
  const i = p.rows.findIndex(r => r.key === K);
  p.rows[i].leaving = true;
  p.rows.splice(i + 1, 0, { key: 'o/r/pr#900', h: 80 });
  p.api.apply();
  p.rows.splice(i, 2, { key: 'o/r/pr#900', h: 80, leaving: true }, { key: K, h: 80 });
  p.api.apply();
  assert.strictEqual(p.topOf(K), before + 80, 'for the length of the collapse the pressed row sits one row lower');
  p.rows.splice(i, 1);
  p.api.apply();
  assert.deepStrictEqual(p.scrolls, [], 'no correction at any step: the rows above never moved');
  assert.strictEqual(p.topOf(K), before, 'the pressed row is back where it was pressed');
  assert.strictEqual(p.topOf('o/r/issue#11'), top);
});

// ── A re-sort is not a reason to scroll (hivecommons/hive#27337) ──
// The dashboard scrolled by itself, hundreds of pixels at a time, when a
// refresh sorted rows from the screen to above its first rows. The stand-in window has
// no scroll anchoring of its own (its scrollY changes only through
// scrollBy), which is the Safari case: the pin is the only thing that moves
// the page, so every pixel below is the pin's.

// The two decisions recorded on a replay of a live hive (1440x900, page 2 of
// the list, nobody touching the page), as [row, top when captured, top now].
const RESORT_UP = [['pr#26961', 51, 312], ['issue#26969', 128, 389], ['issue#26973', 232, -231], ['issue#26984', 308, -155], ['issue#26864', 387, -76], ['issue#463', 466, 466], ['issue#146', 543, 543], ['issue#26972', 621, 622], ['issue#465', 698, 699], ['issue#26977', 775, 776], ['issue#26981', 854, 855], ['pr#26955', -26, 235], ['issue#26985', 931, 932], ['issue#446', 1008, 1009], ['issue#26992', 1087, 1088], ['issue#26993', 1164, 1165], ['issue#26889', 1241, 1242], ['issue#26996', 1320, 1320], ['pr#26941', -103, 158], ['issue#954', -182, 79], ['pr#26914', -259, 2]];
const RESORT_DOWN = [['issue#954', 540, 283], ['issue#26973', 229, 697], ['issue#26984', 305, 773], ['issue#26864', 384, 852], ['pr#26914', 463, 207], ['pr#26941', 618, 361], ['pr#26955', 695, 438], ['pr#26961', 772, 515], ['issue#26969', 850, 592], ['issue#463', 927, 930], ['issue#146', 1004, 1007], ['issue#26972', 1082, 1086], ['issue#465', 1159, 1163], ['issue#26977', 1236, 1240], ['issue#26981', 1315, 1319]];
const RECORDED_VIEW = { top: 50, bottom: 900 };
const RESORT_TOGETHER_PX = 2;
function recordedDelta(rec) {
  const p = makePage(keys(1));
  const now = {}; rec.forEach(r => { now[r[0]] = r[2]; });
  return p.api.delta(rec.map(r => ({ key: r[0], top: r[1], held: false })), key => now[key], 0, RECORDED_VIEW);
}
// How many of the rows that were on screen end up moved by more than a
// rounding error when the page scrolls by delta.
function recordedMoved(rec, delta) {
  return rec.filter(r => r[1] >= RECORDED_VIEW.top && r[1] < RECORDED_VIEW.bottom && Math.abs(r[2] - r[1] - delta) > RESORT_TOGETHER_PX).length;
}

test('recorded: three rows sorting above the head of the screen do not scroll the page (was 463px up)', () => {
  const hit = recordedDelta(RESORT_UP);
  assert.ok(Math.abs(hit.delta) <= RESORT_TOGETHER_PX, 'the six rows that did not move stay put, got ' + hit.delta);
  assert.strictEqual(hit.key, 'issue#463');
  assert.strictEqual(recordedMoved(RESORT_UP, hit.delta), 5, 'only the five rows that changed places move');
  assert.strictEqual(recordedMoved(RESORT_UP, -463.25), 8, 'what v6 did moved eight of the eleven');
});

test('recorded: three rows sorting below the rows on screen do not drag the page down after them (was 468px down)', () => {
  const hit = recordedDelta(RESORT_DOWN);
  assert.strictEqual(hit.key, 'issue#954', 'the lead stayed with the largest group, so it is still the anchor');
  assert.strictEqual(hit.delta, -257);
  assert.strictEqual(recordedMoved(RESORT_DOWN, hit.delta), 3, 'only the three re-sorted rows move');
  assert.strictEqual(recordedMoved(RESORT_DOWN, 467.609375), 6, 'what v6 did moved every other row on screen');
});

test('a held row is followed through a re-sort, and a re-sort that moves most of the screen still holds the anchor', () => {
  const p = makePage(keys(1));
  const view = { top: 100, bottom: 800 };
  const cands = [{ key: 'a', top: 100 }, { key: 'b', top: 200 }, { key: 'c', top: 300 }, { key: 'd', top: 400 }];
  // the menu row sorted far down the list: the view goes with it
  const held = [{ key: 'c', top: 300, held: true }].concat(cands.filter(c => c.key !== 'c'));
  const far = { a: 100, b: 200, c: 900, d: 320 };
  assert.deepStrictEqual(p.api.delta(held, k => far[k], 0, view), { key: 'c', delta: 600 });
  // d sorted to the head: a, b and c were pushed down together and nothing
  // on screen stood still, so the anchor is held as before
  const pushed = { a: 180, b: 280, c: 380, d: 100 };
  assert.deepStrictEqual(p.api.delta(cands, k => pushed[k], 0, view), { key: 'a', delta: 80 });
});

test('no re-sort: a row arriving on screen below the lead leaves the lead where it is', () => {
  const p = makePage(keys(40), { scrollY: 5000 + 10 * 80 - STICKY_BOTTOM });
  const pin = p.api.capture();
  const lead = pin.cands[0].key;
  p.rows.splice(p.rows.findIndex(r => r.key === lead) + 1, 0, { key: 'o/r/issue#900', h: 80 });
  p.api.apply();
  assert.deepStrictEqual(p.scrolls, [], 'the rows below moved together, but nothing changed order');
  assert.strictEqual(p.topOf(lead), pin.cands[0].top);
});

test('no re-sort: a row arriving between the head of the screen and its middle leaves the middle row where it is', () => {
  // The head row used to lead, so rows arriving under it pushed the middle
  // of the screen down by their height (hivecommons/hive#27640: 45 to 541px
  // after a reconnect). The row the reader is on stays; the rows above it
  // move up to make room.
  const p = makePage(keys(40), { scrollY: 5000 + 10 * 80 - STICKY_BOTTOM });
  const pin = p.api.capture();
  const lead = pin.cands[0];
  assert.strictEqual(lead.key, 'o/r/issue#15');
  p.rows.splice(11, 0, { key: 'o/r/issue#900', h: 80 }, { key: 'o/r/issue#901', h: 64 }); // under the head row, #11
  p.api.apply();
  assert.deepStrictEqual(p.scrolls, [144]);
  assert.strictEqual(p.topOf(lead.key), lead.top, 'the middle row did not move');
});

// N refreshes with the churn a live list has: rows arrive and leave above
// the viewport, a row above grows and shrinks, and three rows sort from the
// screen to above its first rows and back. The page scrolls by exactly what
// arrived above the viewer and by nothing when rows only changed places, so
// the scrolling never adds up: every cycle ends where it began.
const CHURN_CYCLES = 20;
const CHURN_ROW_H = 80;
const CHURN_GROW_PX = 20.4;
const CHURN_ARRIVE = 2;
const CHURN_RESORT = 3;
function churn(whole) {
  const p = makePage(keys(40), { scrollY: 5000 + 10 * CHURN_ROW_H - STICKY_BOTTOM, whole });
  p.api.capture();
  const start = p.scrollY;
  const at = key => p.rows.findIndex(r => r.key === key);
  // each step changes the list and returns how much taller the content above the viewer became
  const steps = [
    () => { for (let n = CHURN_ARRIVE; n > 0; n--) p.rows.unshift({ key: 'o/r/pr#' + n, h: CHURN_ROW_H }); return CHURN_ARRIVE * CHURN_ROW_H; },
    // three rows on screen sort above the head of the screen
    () => { const trio = p.rows.splice(at('o/r/issue#13'), CHURN_RESORT); p.rows.splice(at('o/r/issue#8'), 0, ...trio); return 0; },
    // a row above the viewport grows by a fraction of a pixel short of a line
    () => { p.rows[at('o/r/issue#3')].h += CHURN_GROW_PX; return CHURN_GROW_PX; },
    // the three rows sort back
    () => { const trio = p.rows.splice(at('o/r/issue#13'), CHURN_RESORT); p.rows.splice(at('o/r/issue#12') + 1, 0, ...trio); return 0; },
    () => { p.rows.splice(0, CHURN_ARRIVE); return -CHURN_ARRIVE * CHURN_ROW_H; },
    () => { p.rows[at('o/r/issue#3')].h -= CHURN_GROW_PX; return -CHURN_GROW_PX; },
  ];
  let above = 0, worst = 0, resortScroll = 0;
  const ends = [];
  for (let i = 0; i < CHURN_CYCLES * steps.length; i++) {
    const before = p.scrollY;
    const grew = steps[i % steps.length]();
    p.api.apply();
    above += grew;
    if (!grew) resortScroll += Math.abs(p.scrollY - before);
    // how far the page is from where the content above the viewer puts it
    worst = Math.max(worst, Math.abs(p.scrollY - start - above));
    if (i % steps.length === steps.length - 1) ends.push(p.scrollY - start);
  }
  return { worst, resortScroll, ends };
}

test('120 refreshes of churn and re-sorts: the page scrolls only by what arrived above the viewer', () => {
  const r = churn(false);
  assert.strictEqual(r.resortScroll, 0, 'rows changing places scrolled the page ' + r.resortScroll + 'px in all (#27307 alone: 240px per cycle, v6: 400px each way)');
  assert.ok(r.worst < 0.01, 'the page was ' + r.worst + 'px off at its worst');
  assert.ok(r.ends.every(e => Math.abs(e) < 0.01), 'every cycle ends where it began: ' + r.ends.join(' '));
});

test('the same churn where the window scrolls whole pixels only (Safari): no drift either', () => {
  const r = churn(true);
  assert.strictEqual(r.resortScroll, 0, 'rows changing places scrolled the page ' + r.resortScroll + 'px in all');
  assert.ok(r.worst <= 1, 'the page was ' + r.worst + 'px off at its worst: a fraction of a pixel is owed, never more');
  assert.ok(r.ends.every(e => Math.abs(e) <= 1), 'every cycle ends where it began: ' + r.ends.join(' '));
});

// ── The browser moving the window is not the viewer scrolling ──────────
// Recorded in WebKit (not in Chromium), 1440x900 and 390x844, about three
// and a half minutes after load with nobody touching the page: a full status
// frame re-rendered the dashboard, the window was at 0 by the time the
// re-render handed back to the anchor, and the pin took the 10,131px for the
// viewer's own scrolling and corrected 33px. The reader was left at the top
// of the dashboard (hivecommons/hive#27337).
const WEBKIT_RESET_FROM = 10131;
test('WebKit: a re-render that leaves the window at 0 is put back, not taken for the viewer scrolling', () => {
  const p = makePage(keys(60), { above: 9000, scrollY: WEBKIT_RESET_FROM });
  const pin = p.api.capture();
  const lead = pin.cands[0].key, before = p.topOf(lead);
  // render(): the anchor is captured, the page is rebuilt (33px taller above the list), the window is at 0
  const mark = { scrollY: p.scrollY, pin: p.api.current() };
  p.above += 33;
  p.scrollY = 0;
  assert.strictEqual(p.api.since(mark), -WEBKIT_RESET_FROM, 'the browser moved the window by the whole offset');
  p.api.apply();
  assert.strictEqual(p.scrollY, WEBKIT_RESET_FROM + 33);
  assert.strictEqual(p.topOf(lead), before, 'the row the reader was on is where it was');
});

test('without the mark the same change is the viewer scrolling and is left alone (what v6 did on every re-render in WebKit)', () => {
  const p = makePage(keys(60), { above: 9000, scrollY: WEBKIT_RESET_FROM });
  p.api.capture();
  p.above += 33;
  p.scrollY = 0;
  p.api.apply();
  assert.strictEqual(p.scrollY, 33, 'only the 33px are corrected: the reader is at the top of the page');
});

test('a mark is used once, and not at all once the pin has measured afresh', () => {
  const p = makePage(keys(60), { above: 9000, scrollY: WEBKIT_RESET_FROM });
  p.api.capture();
  const mark = { scrollY: p.scrollY, pin: p.api.current() };
  p.scrollY = 0;
  assert.strictEqual(p.api.since(mark), -WEBKIT_RESET_FROM);
  assert.strictEqual(p.api.since(mark), 0, 'a nested restore with the same anchor does not count the move twice');
  p.api.apply();
  assert.strictEqual(p.scrollY, WEBKIT_RESET_FROM);
  // the pin corrected (and measured afresh) between a capture and its restore: nothing is owed
  const stale = { scrollY: p.scrollY, pin: p.api.current() };
  p.above += 80;
  p.api.apply();
  assert.strictEqual(p.scrollY, WEBKIT_RESET_FROM + 80);
  assert.strictEqual(p.api.since(stale), 0, 'the pin that took the mark is gone: its own correction is not undone');
  p.api.apply();
  assert.strictEqual(p.scrollY, WEBKIT_RESET_FROM + 80);
  // no pin, no mark, nothing moved: all no-ops
  assert.strictEqual(p.api.since(null), 0);
  assert.strictEqual(p.api.since({ scrollY: p.scrollY, pin: p.api.current() }), 0);
});

test('the anchor render() captures carries the mark, and restoreScrollAnchor hands it to the pin first', () => {
  assert.ok(/block: null, pin: typeof hamViewPinCurrent === 'function' \? hamViewPinCurrent\(\) : null \};/.test(html), 'captureScrollAnchor no longer notes the pin');
  const restore = html.slice(html.indexOf('function restoreScrollAnchor(anchor)'));
  const since = restore.indexOf("if (typeof hamViewPinSince === 'function') hamViewPinSince(anchor);");
  assert.ok(since >= 0 && since < restore.indexOf('hamViewPinApply(); return; }'), 'restoreScrollAnchor applies the pin before telling it where the window was');
});

test('while a tracker row is pinned the browser\'s own scroll anchoring is off for the whole page, and back on when the list leaves the screen', () => {
  const p = makePage(keys(30), { scrollY: 5000 + 10 * 80 - STICKY_BOTTOM });
  p.api.capture();
  assert.deepStrictEqual(p.rootClasses, ['+ham-view-pinned']);
  // corrections and re-measures do not write the class again
  p.above += 120; p.api.apply(); p.api.capture();
  assert.deepStrictEqual(p.rootClasses, ['+ham-view-pinned']);
  // the reader scrolled to a section above the list: the section anchors and the browser take over
  p.scrollY = 0;
  assert.strictEqual(p.api.capture(), null);
  assert.deepStrictEqual(p.rootClasses, ['+ham-view-pinned', '-ham-view-pinned']);
  assert.ok(/html\.ham-view-pinned \{ overflow-anchor: none; \}/.test(html), 'the class no longer turns scroll anchoring off');
});

// ── A change on screen is not scrolled away (hivecommons/hive#27798) ──
test('a row on screen above the anchor gains a line: the list does not scroll', () => {
  const p = makePage(keys(30), { scrollY: 5000 + 10 * 80 - STICKY_BOTTOM });
  const pin = p.api.capture();
  assert.strictEqual(pin.cands[0].key, 'o/r/issue#15', 'the anchor is the middle row');
  const before = p.topOf('o/r/issue#15');
  // a visible row above the anchor gained its result line: the reader
  // watched it happen, and what moved below it is that change
  p.rows.find(r => r.key === 'o/r/issue#13').h = 120;
  assert.strictEqual(p.topOf('o/r/issue#15'), before + 40, 'the rows below the change moved down');
  p.api.apply();
  assert.deepStrictEqual(p.scrolls, [], 'the list did not scroll: scrolling would move every row above the change');
  assert.strictEqual(p.topOf('o/r/issue#15'), before + 40, 'the change stands as it happened');
  // the anchor is now the first row that did not move, so a later change
  // above the view is still corrected from there
  assert.strictEqual(p.api.pin().cands[0].key, 'o/r/issue#11', 'the topmost row that stayed leads');
  p.rows.unshift({ key: 'o/r/issue#900', h: 64 });
  p.api.apply();
  assert.strictEqual(p.topOf('o/r/issue#11'), 100, 'a change above the top of the view still scrolls to hold it');
});

test('a reader scrollbar drag right after a correction is not taken for the pin\'s own scroll', () => {
  const p = makePage(keys(30), { scrollY: 5000 + 10 * 80 - STICKY_BOTTOM });
  p.api.capture();
  p.rows.unshift({ key: 'o/r/issue#900', h: 64 });
  p.api.apply();
  assert.ok(p.scrolls.length, 'the pin corrected');
  const corrected = p.scrollY;
  // the reader drags the scrollbar: no wheel, no touch, no key — the scroll
  // event is the only signal, and it arrives right after the correction
  p.scrollY = corrected - 260;
  p.api.scrollEvent({ target: p.api.doc });
  assert.strictEqual(p.api.pin().scrollY, corrected - 260, 'the pin measured afresh at the reader\'s position');
  // the pin's own correction, by contrast, is recognized by the position it
  // lands on and does not re-measure
  p.scrollY = corrected;
  p.api.scrollEvent({ target: p.api.doc });
  assert.strictEqual(p.api.pin().scrollY, corrected - 260, 'the pin\'s own scroll did not re-measure the pin');
});

test('a row that changes size with no DOM write still kicks the pin', () => {
  const p = makePage(keys(30), { scrollY: 5000 + 10 * 80 - STICKY_BOTTOM });
  p.api.init();
  assert.ok(p.resizeObservers.length, 'the rows are watched for a size change');
  const ro = p.resizeObservers[p.resizeObservers.length - 1];
  assert.ok(ro.targets.length >= 20, 'every drawn row is observed');
  const before = p.topOf('o/r/issue#15');
  // a reflow from a width change, content-visibility drawing a skipped row:
  // the row's height changed and no mutation observer saw anything
  p.rows[5].h = 200;
  ro.cb();
  assert.strictEqual(p.topOf('o/r/issue#15'), before, 'the rows below are put back');
});
