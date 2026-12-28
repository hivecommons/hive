// A dashboard reload returns to the Activity Monitor row the reader was on
// (hivecommons/hive#27352) and, anywhere else on the page, to the same
// section and scroll position (hivecommons/hive#27645). The reload place
// (static-src/js/tracker-reload-place.js) is lifted out of index.html with
// the view pin it builds on, and run against a stand-in tab whose
// sessionStorage and history entry outlive each load.
// Run: node --test src/pkg/dashboard/stage_tracker_reload_place.test.js
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const html = fs.readFileSync(path.join(__dirname, 'static', 'index.html'), 'utf8');
const lift = head => {
  const begin = html.indexOf(head);
  const end = html.indexOf("if (typeof document !== 'undefined') {", begin);
  assert.ok(begin >= 0 && end > begin, head + ' not found in index.html');
  return html.slice(begin, end);
};
const SRC = lift('// ── Activity Monitor view pin') + '\n' + lift('// ── Dashboard reload place');

const VIEW_H = 800, ABOVE = 5000, ROW_H = 80, STICKY = 100, KEY = 'hive.tracker.place';
const keys = n => Array.from({ length: n }, (_, i) => 'o/r/issue#' + (i + 1));

function makeTab() {
  return { store: {}, history: { scrollRestoration: 'auto' }, url: 'https://hive.example/#section-activity-monitor-section' };
}
// One load of the dashboard in a tab. The list starts empty; draw() renders
// it, and draw(rows, true) is a render from the live payload. secList is
// the page's sections (id, document top, height); the monitor sits at
// ABOVE, below them.
function load(tab) {
  const page = { rows: [], above: ABOVE, scrollY: 0, now: 1000, frames: [], timers: [], on: {}, sections: [], filter: { page: 1 }, secList: [] };
  const rect = (top, h) => ({ top, bottom: top + h, height: h });
  const top = i => page.above + i * ROW_H - page.scrollY;
  const node = i => ({ getAttribute: () => page.rows[i], classList: { contains: () => false }, getBoundingClientRect: () => rect(top(i), ROW_H) });
  const secNode = s => ({ getAttribute: () => s.id, getBoundingClientRect: () => rect(s.docTop - page.scrollY, s.h) });
  const clamp = y => Math.max(0, Math.min(page.above + page.rows.length * ROW_H - VIEW_H, y));
  const panel = {
    getClientRects: () => [1], contains: () => false,
    getBoundingClientRect: () => rect(top(0), page.rows.length * ROW_H),
    querySelectorAll: () => page.rows.map((k, i) => node(i)),
    querySelector: sel => {
      const m = /data-ham-key="([^"]*)"/.exec(sel);
      const i = m ? page.rows.indexOf(m[1]) : -1;
      return i >= 0 ? node(i) : null;
    },
  };
  const listen = (type, fn) => { (page.on[type] = page.on[type] || new Set()).add(fn); };
  const env = {
    window: {
      innerHeight: VIEW_H, location: { href: tab.url }, get scrollY() { return page.scrollY; },
      scrollBy: o => { page.scrollY = clamp(page.scrollY + o.top); },
      scrollTo: o => { page.scrollY = clamp(o.top); },
      addEventListener: listen, removeEventListener: (type, fn) => { if (page.on[type]) page.on[type].delete(fn); },
      CSS: { escape: String },
    },
    document: {
      body: {}, activeElement: null, hidden: false, addEventListener: listen,
      getElementById: id => id === 'activity-monitor-panel' ? panel : null,
      querySelectorAll: sel => sel === '[data-dashboard-section]' ? page.secList.map(secNode) : [{ getBoundingClientRect: () => rect(0, STICKY) }],
    },
    CSS: { escape: String },
    getComputedStyle: () => ({ position: 'sticky' }),
    performance: { now: () => page.now },
    history: tab.history,
    sessionStorage: { getItem: k => k in tab.store ? tab.store[k] : null, setItem: (k, v) => { tab.store[k] = v; }, removeItem: k => { delete tab.store[k]; } },
    requestAnimationFrame: fn => { page.frames.push(fn); },
    setTimeout: fn => page.timers.push(fn), clearTimeout: () => { page.timers = []; },
    dashboardSetInterval: (name, fn) => { page.interval = fn; },
    ocScrollSectionIntoView: id => page.sections.push(id),
    _stageTrackerFilter: page.filter,
  };
  const names = Object.keys(env);
  page.api = new Function(...names, `var _hashScrollPending = false, _stageTrackerMenu = null, _stageTrackerSig = '', _stageTracker = null;
    ${SRC}
    initHamReloadPlace();
    return { parse: hamReloadPlaceParse, owns: hamReloadPlaceOwns, page: hamReloadPlacePage, pending: () => _hamReloadPlacePending, section: hamReloadPlaceSection,
      capture: hamViewPinCapture, live: () => { _stageTrackerSig = 'x'; _stageTracker = { status: 'ok', items: [] }; },
      init: () => { _stageTrackerSig = 'i'; _stageTracker = { status: 'initializing' }; }, nav: on => { _hashScrollPending = on; } };`)(...names.map(n => env[n]));
  page.fire = (type, ev) => { for (const fn of Array.from(page.on[type] || [])) fn(Object.assign({ type }, ev)); };
  page.run = (ms, step) => { for (let t = 0; t < ms; t += step || 50) { page.now += step || 50; page.frames.splice(0).forEach(fn => fn()); } };
  page.draw = (rows, live) => { page.rows = rows; if (live) page.api.live(); };
  page.topOf = key => { const i = page.rows.indexOf(key); return i < 0 ? null : top(i); };
  page.read = y => { page.scrollY = y; page.api.capture(); page.fire('scroll'); page.timers.splice(0).forEach(fn => fn()); };
  return page;
}
// A tab whose reader sat with issue#21 at 130px, on page 2 of the list.
function readTab() {
  const tab = makeTab(), p = load(tab);
  p.draw(keys(60), true);
  p.filter.page = 2;
  p.read(ABOVE + 20 * ROW_H - 130);
  assert.strictEqual(p.topOf('o/r/issue#21'), 130);
  return tab;
}
// A tab whose reader sat in the throughput section, above the monitor, with
// no tracker row on screen.
function awayTab() {
  const tab = makeTab(), p = load(tab);
  p.secList = [{ id: 'overview-section', docTop: 0, h: 2200 }, { id: 'throughput-section', docTop: 2200, h: 2800 }];
  p.read(2300);
  assert.strictEqual(JSON.parse(tab.store[KEY]).sec, 'throughput-section');
  return tab;
}

test('scrolling stores the place without waiting for the page to close, and takes over from the browser', () => {
  const tab = readTab();
  const saved = JSON.parse(tab.store[KEY]);
  // Best first: the row nearest the middle of the screen leads (the pin's
  // own choice of anchor), and the head row is stored with it.
  assert.deepStrictEqual(saved.rows[0], { key: 'o/r/issue#24', top: 370 });
  assert.ok(saved.rows.some(r => r.key === 'o/r/issue#21' && r.top === 130), 'the first row on screen is stored too');
  assert.strictEqual(saved.page, 2);
  assert.strictEqual(tab.history.scrollRestoration, 'manual');
});

test('a reload puts the row back once it is drawn, on its page, though rows arrived above it', () => {
  const p = load(readTab());
  assert.strictEqual(p.api.owns(), true, 'the scroll to the section in the address stands down');
  p.api.page();
  assert.strictEqual(p.filter.page, 2);
  p.run(500);
  assert.strictEqual(p.scrollY, 0, 'nothing drawn, nothing scrolled');
  p.draw(keys(60)); // the cached payload
  p.run(50);
  assert.strictEqual(p.topOf('o/r/issue#21'), 130);
  p.draw(['o/r/pr#900', 'o/r/pr#901'].concat(keys(60)), true);
  p.run(50);
  assert.strictEqual(p.topOf('o/r/issue#21'), 130);
  p.above += 700; // a section above filled in
  p.run(50);
  assert.strictEqual(p.topOf('o/r/issue#21'), 130);
  p.run(3500);
  assert.strictEqual(p.api.pending(), false, 'the view pin has it from here');
  assert.deepStrictEqual(p.sections, []);
});

test('the row is gone: its nearest surviving neighbour is put back where it was', () => {
  const p = load(readTab());
  p.draw(keys(60).filter(k => k !== 'o/r/issue#21'), true);
  p.run(50);
  assert.strictEqual(p.topOf('o/r/issue#22'), 130 + ROW_H);
});

test('no stored row is left: the head of the monitor, and only after the live payload said so', () => {
  const p = load(readTab());
  p.draw(['o/r/pr#7']);
  p.run(10000);
  assert.deepStrictEqual(p.sections, []);
  p.draw(['o/r/pr#7'], true);
  p.run(3500);
  assert.deepStrictEqual(p.sections, ['activity-monitor-section']);
  assert.strictEqual(p.api.owns(), false);
});

test('a render that clamps the page number does not lose the stored page while the restore is pending', () => {
  const p = load(readTab());
  p.draw(keys(60)); // the cached payload
  p.run(50);
  p.filter.page = 1; // the stars and the viewer login have not arrived: nothing matched, the render clamped
  p.run(50);
  assert.strictEqual(p.filter.page, 2);
  p.fire('keydown'); // the reader's input ends the restore
  p.filter.page = 1;
  p.run(50);
  assert.strictEqual(p.filter.page, 1, 'after the restore the page is the reader\'s again');
});

test('a live payload that is still initializing proves nothing: no row list was received', () => {
  const p = load(readTab());
  p.draw(keys(60)); // the cached payload
  p.run(50);
  p.api.init(); // the server answered 'initializing': the skeleton is still drawn
  p.run(4000);
  assert.strictEqual(p.api.pending(), true);
  assert.deepStrictEqual(p.sections, []);
  p.draw(keys(60), true); // a payload with a row list
  p.run(3500);
  assert.strictEqual(p.api.pending(), false);
  assert.strictEqual(p.topOf('o/r/issue#21'), 130);
});

test('the reader\'s own input ends the restore', () => {
  for (const type of ['wheel', 'touchstart', 'mousedown', 'keydown']) {
    const p = load(readTab());
    p.draw(keys(60));
    p.run(50);
    p.fire(type);
    p.scrollY += 400;
    const at = p.scrollY;
    p.draw(keys(60), true);
    p.run(1000);
    assert.strictEqual(p.scrollY, at, type);
  }
});

test('the stored place survives until the restore is over, also when the tab is reloaded again meanwhile', () => {
  const tab = readTab(), before = tab.store[KEY];
  const p = load(tab);
  p.fire('scroll');
  p.timers.splice(0).forEach(fn => fn());
  p.interval();
  p.fire('pagehide');
  assert.strictEqual(tab.store[KEY], before);
});

test('a tab that reloads in the background still restores when it is shown', () => {
  const p = load(readTab());
  p.run(100);
  p.now += 3600000; // no frames while hidden
  p.run(100);
  p.draw(keys(60), true);
  p.run(100);
  assert.strictEqual(p.topOf('o/r/issue#21'), 130);
});

test('the row is held until the first status frame is done navigating', () => {
  const p = load(readTab());
  p.draw(keys(60), true);
  p.api.nav(true);
  p.run(5000);
  p.above += 300;
  p.run(50);
  assert.strictEqual(p.topOf('o/r/issue#21'), 130);
  p.api.nav(false);
  p.run(100);
  assert.strictEqual(p.api.pending(), false);
});

test('away from the list the scroll position is the place, and the browser restoration stands down', () => {
  const tab = readTab(), p = load(tab);
  p.fire('keydown');
  p.draw(keys(60), true);
  p.read(300);
  const saved = JSON.parse(tab.store[KEY]);
  assert.deepStrictEqual(saved.rows, []);
  assert.strictEqual(saved.scroll, 300);
  assert.strictEqual(tab.history.scrollRestoration, 'manual');
});

test('a reload away from the list returns to the same scroll position, held while the page fills in', () => {
  const tab = awayTab(), saved = JSON.parse(tab.store[KEY]);
  assert.deepStrictEqual(saved.rows, []);
  assert.strictEqual(saved.scroll, 2300);
  const p = load(tab);
  assert.strictEqual(p.api.owns(), true, 'the scroll to the section in the address stands down');
  assert.strictEqual(p.api.section(), 'throughput-section', 'the stored section wins over the address hash');
  p.above = 1200; // the sections are still skeletons: the page is short
  p.run(500);
  assert.strictEqual(p.scrollY, 1200 - VIEW_H, 'the short page clamps the position');
  p.above = ABOVE; // the sections filled in
  p.run(50);
  assert.strictEqual(p.scrollY, 2300, 'the stored position is put back');
  p.draw([], true); // a live payload with a row list
  p.run(3500);
  assert.strictEqual(p.api.pending(), false, 'the place is held until the page settles, then let go');
  assert.strictEqual(p.scrollY, 2300);
  assert.deepStrictEqual(p.sections, []);
});

test('the reader\'s own input ends the scroll restore away from the list', () => {
  const p = load(awayTab());
  p.run(50);
  assert.strictEqual(p.scrollY, 2300);
  p.fire('keydown');
  p.scrollY = 900;
  const at = p.scrollY;
  p.run(1000);
  assert.strictEqual(p.scrollY, at);
});

test('the top of the page is not a place to restore', () => {
  const tab = makeTab(), p = load(tab);
  p.read(0);
  assert.strictEqual(KEY in tab.store, false);
  assert.strictEqual(tab.history.scrollRestoration, 'auto');
});

test('returning to a frozen page puts the scroll place back by hand', () => {
  const p = load(awayTab());
  p.run(50);
  p.fire('keydown'); // the restore is over
  p.scrollY = 0; // the browser's own restoration stands down (manual)
  p.fire('pageshow', { persisted: true }); // the reader used Back
  assert.strictEqual(p.scrollY, 2300);
  p.scrollY = 0;
  p.fire('pageshow'); // a plain load's pageshow is not a return
  assert.strictEqual(p.scrollY, 0);
});

test('another address, or a malformed entry, is not a place to return to', () => {
  const tab = readTab(), text = tab.store[KEY];
  tab.url = 'https://hive.example/#section-inbox-section';
  const p = load(tab);
  assert.strictEqual(p.api.owns(), false);
  assert.strictEqual(tab.history.scrollRestoration, 'auto');
  const url = JSON.parse(text).url;
  assert.ok(p.api.parse(text, url));
  assert.ok(p.api.parse(JSON.stringify({ url, rows: [], scroll: 400, sec: 'throughput-section' }), url));
  for (const bad of ['', 'x', 'null', '{}', JSON.stringify({ url, rows: [] }), JSON.stringify({ url, rows: [], scroll: 0 }), JSON.stringify({ url, rows: [], scroll: -5 }), JSON.stringify({ url, rows: [{ key: 'a' }, null] })]) assert.strictEqual(p.api.parse(bad, url), null, bad);
});

test('the dashboard asks for the place where it loads the filter and where it follows the address', () => {
  assert.ok(html.includes("if (firstLoad && typeof hamReloadPlacePage === 'function') hamReloadPlacePage();"));
  assert.ok(html.includes("const savedSection = (typeof hamReloadPlaceSection === 'function' && hamReloadPlaceSection()) || _ocSectionFromHash();"));
  assert.ok(html.includes("ocNavigate(savedSection, typeof hamReloadPlaceOwns === 'function' && hamReloadPlaceOwns());"));
  assert.ok(html.includes("if (typeof hamReloadPlaceOwns !== 'function' || !hamReloadPlaceOwns()) ocScrollToAgentDetail('instant');"));
  assert.ok(html.includes("if (typeof hamReloadPlacePending === 'function' && hamReloadPlacePending()) return;"), 'the render anchor stands down while the place is put back');
});
