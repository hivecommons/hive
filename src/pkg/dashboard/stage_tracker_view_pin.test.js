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
  const env = {
    window: {
      get innerHeight() { return page.viewH; },
      get scrollY() { return page.scrollY; },
      scrollBy: o => { const want = page.scrollY + o.top; const got = Math.max(0, Math.min(page.maxScroll, opts.whole ? Math.round(want) : want)); if (got !== page.scrollY) page.scrolls.push(got - page.scrollY); page.scrollY = got; },
      CSS: { escape: s => String(s).replace(/["\\#/]/g, '\\$&') },
    },
    document: {
      body: {}, activeElement: null, hidden: false,
      getElementById: id => id === 'activity-monitor-panel' ? panel : null,
      querySelectorAll: () => [sticky],
    },
    getComputedStyle: () => ({ position: 'sticky' }),
    performance: { now: () => page.now },
    CSS: { escape: s => String(s).replace(/["\\#/]/g, '\\$&') },
    stageTrackerItemKey: it => it.key,
    ocScrollSettleActive: () => page.settling,
    requestAnimationFrame: () => 0,
  };
  const names = Object.keys(env);
  const api = new Function(...names, 'page', `var _hashScrollPending = false; var _stageTrackerMenu = null;
    ${PIN_SRC}
    return { pick: hamViewPinPick, delta: hamViewPinDelta, capture: hamViewPinCapture, apply: hamViewPinApply, active: hamViewPinActive, drop: hamViewPinDrop, selfScrolling: hamViewPinSelfScrolling,
      mutated: hamViewPinMutated, following: () => _hamViewPinFollowing, followUntil: () => _hamViewPinFollowUntil,
      setMenu: m => { _stageTrackerMenu = m; }, touch: (key, at) => { _hamViewPinTouched = { key, at }; }, pin: () => _hamViewPin };`)(...names.map(n => env[n]), page);
  page.api = api;
  page.topOf = key => { const i = page.rows.findIndex(r => r.key === key); return i < 0 ? null : rowTop(i); };
  return page;
}
const keys = n => Array.from({ length: n }, (_, i) => ({ key: 'o/r/issue#' + (i + 1) }));

test('the first fully visible row leads; a row cut by the sticky bar and a collapsing row do not', () => {
  const p = makePage(keys(30), { scrollY: 5000 + 5 * 80 + 30 - STICKY_BOTTOM }); // row 6 is cut by 30px
  p.rows[6].leaving = true; // the first whole row is on its way out
  const pin = p.api.capture();
  assert.strictEqual(pin.cands[0].key, 'o/r/issue#8', 'first whole row that is staying');
  assert.ok(pin.cands.some(c => c.key === 'o/r/issue#6'), 'the cut row is still a fallback');
  assert.ok(!pin.cands.some(c => c.key === 'o/r/issue#7'), 'a collapsing row is never an anchor');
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
  assert.strictEqual(pin.cands[0].key, 'o/r/issue#11');
  const next = p.topOf('o/r/issue#12');
  p.rows.splice(0, 2); // two rows gone above
  p.rows = p.rows.filter(r => r.key !== 'o/r/issue#11'); // and the anchor itself
  p.api.apply();
  assert.strictEqual(p.topOf('o/r/issue#12'), next, 'the row below the old anchor did not move');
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
  assert.strictEqual(pin.cands[0].key, 'o/r/issue#11');
  assert.strictEqual(pin.cands[0].held, false);
  // the refresh re-sorted the list: the anchor row moved to the end of it
  p.rows.push(p.rows.splice(10, 1)[0]);
  assert.ok(p.topOf('o/r/issue#11') > VIEW_H, 'the re-sorted row is far below the viewport');
  p.api.apply();
  // the next row that stayed in place is held instead: the list moves by one
  // row's worth of shift, not by the distance the anchor was re-sorted by
  assert.deepStrictEqual(p.scrolls, [-80]);
  assert.strictEqual(p.topOf('o/r/issue#12'), pin.cands[1].top);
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

test('a refresh that re-sorts rows across the head of the screen does not scroll', () => {
  // Three rows sorting above the two rows at the top of the screen (or back
  // below them) swap order with those two just as much as those two swap
  // with the three, so order cannot say which side moved
  // (hivecommons/hive#27337). The rows
  // that did not move are the anchor: the view stays where it is and only
  // the re-sorted rows change place on screen.
  const rows = keys(40).map(r => Object.assign(r, { h: 60 }));
  const p = makePage(rows, { scrollY: 5000 + 10 * 60 - STICKY_BOTTOM });
  p.api.capture();
  const top11 = p.topOf('o/r/issue#11'), top16 = p.topOf('o/r/issue#16');
  const moving = p.rows.splice(12, 3); // the rows reading #13..#15, below the top two
  p.rows.splice(10, 0, moving[0], moving[1], moving[2]);
  p.api.apply();
  assert.deepStrictEqual(p.scrolls, [], 'a re-sort is not a reason to scroll');
  assert.strictEqual(p.topOf('o/r/issue#16'), top16, 'the rows that stayed together keep their place');
  assert.strictEqual(p.topOf('o/r/issue#11'), top11 + 180, 'the re-sorted rows change place on screen');
  // and sorting the group back below the top two is not a reason either
  const back = p.rows.splice(10, 3);
  p.rows.splice(12, 0, back[0], back[1], back[2]);
  p.api.apply();
  assert.deepStrictEqual(p.scrolls, []);
  assert.strictEqual(p.topOf('o/r/issue#11'), top11);
  assert.strictEqual(p.topOf('o/r/issue#16'), top16);
});

test('the row a correction anchored on is not adopted as a row the viewer is on', () => {
  // A refresh with no changes anchors the first readable row, and apply()
  // re-captures with it as the kept lead. The kept row only leads the
  // candidate order — it is not a row the viewer is on — so when the group
  // sorts back below the top two, the displacement rule decides and the view
  // stays where it is: nobody has touched the page. The kept lead used to be
  // marked preferred, and the pin followed the re-sorted group by +120
  // (hivecommons/hive#27337's rework review; the re-sort test above misses
  // this because its anchor happens to be a row that does not move).
  const rows = keys(40).map(r => Object.assign(r, { h: 60 }));
  const p = makePage(rows, { scrollY: 5000 + 10 * 60 - STICKY_BOTTOM });
  // the list as the re-sort test above leaves it: #13..#15 above the top two
  const moving = p.rows.splice(12, 3);
  p.rows.splice(10, 0, moving[0], moving[1], moving[2]);
  p.api.capture();
  p.api.apply(); // nothing changed: the anchor is re-captured as the kept lead
  const lead = p.api.pin().cands[0];
  assert.strictEqual(lead.key, 'o/r/issue#13', 'the group\'s head row leads the re-capture');
  assert.strictEqual(lead.preferred, false, 'the kept lead is not a row the viewer is on');
  const top13 = p.topOf('o/r/issue#13'), top16 = p.topOf('o/r/issue#16');
  // the group sorts back below the top two: the kept lead is pushed down
  const back = p.rows.splice(10, 3);
  p.rows.splice(12, 0, back[0], back[1], back[2]);
  p.api.apply();
  assert.deepStrictEqual(p.scrolls, [], 'a re-sort is not a reason to scroll');
  assert.strictEqual(p.topOf('o/r/issue#16'), top16, 'the rows that stayed together keep their place');
  assert.strictEqual(p.topOf('o/r/issue#13'), top13 + 120, 'the re-sorted rows change place on screen');
});

test('the row under the pointer is still followed when another row is re-sorted above it', () => {
  // The preferred row is set aside only when it is the row that moved. A
  // row from below sorting to above the pointer's row pushes it down by
  // one row's worth: the mover changed order against every candidate
  // between its old and new place, the pushed row against the mover alone,
  // so v6's worst-first removal sets the mover aside and the pushed row
  // survives — followed, like a row above it growing or arriving
  // (hivecommons/hive#27342).
  // Taking any crossing for the preferred row having moved let it slide
  // out from under the pointer (this change's review).
  const p = makePage(keys(12), { scrollY: 5000 - STICKY_BOTTOM });
  p.hoverKey = 'o/r/issue#4';
  const pin = p.api.capture();
  assert.strictEqual(pin.cands[0].key, 'o/r/issue#4', 'the hovered row leads');
  const before = p.topOf('o/r/issue#4');
  // the last readable row sorts to between the second and the third
  p.rows.splice(2, 0, p.rows.splice(7, 1)[0]);
  p.api.apply();
  assert.deepStrictEqual(p.scrolls, [80], 'the push of the re-sorted row is counteracted');
  assert.strictEqual(p.topOf('o/r/issue#4'), before, 'the row under the pointer keeps its place on screen');
});

test('a row arriving at the head of the screen still shifts the view with the rows being read', () => {
  // The rows that did not move have to be on screen to read: rows above the
  // viewport staying put while every readable row is pushed down is an
  // arrival at the head of the screen, and the pin counteracts it.
  const rows = keys(40).map(r => Object.assign(r, { h: 60 }));
  const p = makePage(rows, { scrollY: 5000 + 10 * 60 - STICKY_BOTTOM });
  p.api.capture();
  const top11 = p.topOf('o/r/issue#11');
  p.rows.splice(10, 0, { key: 'o/r/pr#900', h: 60 });
  p.api.apply();
  assert.deepStrictEqual(p.scrolls, [60]);
  assert.strictEqual(p.topOf('o/r/issue#11'), top11, 'the row being read keeps its place on screen');
});

test('at the very tail of the list the rows being read outweigh the rows above the viewport', () => {
  // Reading the end of a list of tall rows there is no neighbour below the
  // viewport and only a couple of rows fit on screen, so the six unmoved
  // rows above it outnumber the readable ones: the anchor is the group the
  // rows being read belong to, or a change just above the reading position
  // is not corrected.
  const rows = keys(40).map(r => Object.assign(r, { h: 300 }));
  const p = makePage(rows, { scrollY: 16150 });
  const pin = p.api.capture();
  assert.deepStrictEqual(pin.cands.filter(c => c.read).map(c => c.key), ['o/r/issue#39', 'o/r/issue#40']);
  const cut = pin.cands.find(c => c.key === 'o/r/issue#38');
  assert.ok(cut && cut.top < STICKY_BOTTOM, 'the row cut by the sticky chrome sits above the reading rows');
  const before = p.topOf('o/r/issue#39');
  // the cut row grows (a result line appeared on it): every readable row is pushed down
  p.rows.find(r => r.key === 'o/r/issue#38').h += 120;
  p.api.apply();
  assert.deepStrictEqual(p.scrolls, [120], 'the shift of the rows being read is corrected');
  assert.strictEqual(p.topOf('o/r/issue#39'), before);
});

test('a row re-sorted by the result of the viewer\'s own action is not chased', () => {
  // hivecommons/hive#27307: "Let hive decide" finished, its toast appeared,
  // and the refresh re-sorted the pressed row to the head of the list — the
  // pin took the pressed row for held and followed it, and the page jumped
  // thousands of pixels away from where the reader was. The pressed row is
  // preferred, never held: the view anchors on the rows that the re-sort
  // did not move and does not scroll at all.
  const p = makePage(keys(30), { scrollY: 5000 + 10 * 80 - STICKY_BOTTOM });
  const K = 'o/r/issue#15';
  p.api.touch(K, p.now);
  const pin = p.api.capture();
  assert.strictEqual(pin.cands[0].key, K, 'the pressed row leads while it stays put');
  assert.strictEqual(pin.cands[0].held, false, 'a pressed row is not held');
  // the rows below the pressed row's old place did not move; the rows above
  // it were pushed down by the one row that left
  const stayed = pin.cands.find(c => c.key === 'o/r/issue#16');
  const before = p.topOf(stayed.key);
  // the action's result re-sorted the pressed row to the head of the list
  p.rows.unshift(p.rows.splice(p.rows.findIndex(r => r.key === K), 1)[0]);
  assert.ok(p.topOf(K) < STICKY_BOTTOM, 'the re-sorted row left the viewport upwards');
  p.api.apply();
  assert.deepStrictEqual(p.scrolls, [], 'the view does not follow the re-sort at all');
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

test('a row arriving between the top of the screen and the row under the pointer is counteracted', () => {
  // The row the viewer is on is followed while the refresh did not re-sort
  // it, so whatever is inserted above it is corrected and the row stays
  // under the pointer — the same rule as a row above it growing (#27342).
  // A refresh that re-sorts the row itself still does not chase it (#27307).
  const p = makePage(keys(30), { scrollY: 5000 + 10 * 80 - STICKY_BOTTOM });
  p.hoverKey = 'o/r/issue#15';
  const pin = p.api.capture();
  assert.strictEqual(pin.cands[0].key, 'o/r/issue#15');
  const before = p.topOf('o/r/issue#15');
  p.rows.splice(12, 0, { key: 'o/r/pr#900', h: 80 }); // between the top of the screen and the hovered row
  p.api.apply();
  assert.deepStrictEqual(p.scrolls, [80], 'the view shifts with the row under the pointer');
  assert.strictEqual(p.topOf('o/r/issue#15'), before);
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
  const stayed = pin.cands.find(c => c.key === 'o/r/issue#16');
  const before = p.topOf(stayed.key);
  p.rows.unshift(p.rows.splice(p.rows.findIndex(r => r.key === K), 1)[0]);
  p.api.apply();
  assert.deepStrictEqual(p.scrolls, [], 'the closed menu\'s row is not chased either');
  assert.strictEqual(p.topOf(stayed.key), before, 'the row that stayed in place keeps its position');
});

test('a row that only grows is still followed: growing does not change order', () => {
  const p = makePage(keys(30), { scrollY: 5000 + 10 * 80 - STICKY_BOTTOM });
  const pin = p.api.capture();
  // a row above the viewport was expanded by the refresh
  p.rows[5].h = 260;
  p.api.apply();
  assert.strictEqual(p.topOf('o/r/issue#11'), pin.cands[0].top);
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
