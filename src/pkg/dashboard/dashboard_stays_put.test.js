// The dashboard never moves on its own (hivecommons/hive#27640).
//
// Every section is a box of a fixed height whose content scrolls inside it
// (static-src/js/section-boot.js, section-size.js, css/section-size.css), a
// reload comes back to the stored place and holds it while the page fills in
// (js/page-place.js), and an answer from a hive that is still starting is
// never drawn over good rows (js/tracker-filter-fetch.js, js/refresh.js).
// The code is lifted out of the generated index.html and run against small
// stand-ins; each test is one of the measured ways the page moved.
// Run: node --test src/pkg/dashboard/dashboard_stays_put.test.js
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const html = fs.readFileSync(path.join(__dirname, 'static', 'index.html'), 'utf8');
const between = (head, tail) => {
  const begin = html.indexOf(head);
  const end = html.indexOf(tail, begin);
  assert.ok(begin >= 0 && end > begin, head + ' not found in index.html');
  return html.slice(begin, end);
};
// One top-level function, by brace matching.
const fnSrc = name => {
  const begin = html.indexOf('function ' + name + '(');
  assert.ok(begin >= 0, name + ' not found in index.html');
  let depth = 0;
  for (let i = html.indexOf('{', begin); i < html.length; i++) {
    if (html[i] === '{') depth++;
    else if (html[i] === '}' && --depth === 0) return html.slice(begin, i + 1);
  }
  throw new Error(name + ' has no end');
};
const PREFS_SRC = between('// ── Per-viewer dashboard preferences', '// ── View level before the first paint');
const BOOT_SRC = between('// ── Fixed-size dashboard sections: boot', '(function() {\n  // One section full screen');
const SIZE_SRC = between('// ── Fixed-size dashboard sections ─', "if (typeof document !== 'undefined') {");
const PLACE_SRC = between('// ── Dashboard place: fixed-size sections', "if (typeof document !== 'undefined') {");
const PIN_SRC = between('// ── Activity Monitor view pin', "if (typeof document !== 'undefined') {");

const boot = new Function('window', `${PREFS_SRC}\n${BOOT_SRC}
  return { clamp: sectionSizeClamp, parse: sectionSizeParse, defaultCSS: sectionSizeDefaultCSS, css: sectionSizeCSS, boxParse: sectionBoxParse, boxCSS: sectionBoxCSS, noticesParse: sectionBoxNoticesParse,
    defaults: SECTION_SIZE_DEFAULT_PX, min: SECTION_SIZE_MIN_PX, max: SECTION_SIZE_MAX_PX, fill: SECTION_SIZE_FILL, prefs: hivePrefs };`)({});

test('every dashboard section has a recommended height, and only they do', () => {
  const m = /var DASHBOARD_LAYOUT_TEMPLATE=\{main:\[([^\]]*)\]\}/.exec(html);
  assert.ok(m, 'DASHBOARD_LAYOUT_TEMPLATE not found');
  const ids = m[1].split(',').map(s => s.replace(/'/g, '').trim()).sort();
  assert.deepStrictEqual(Object.keys(boot.defaults).sort(), ids, 'a section without a fixed size grows and shrinks with its data and moves the page');
  for (const id of ids) {
    const d = boot.defaults[id];
    assert.ok(d === boot.fill || (Number.isInteger(d) && d >= boot.min && d <= boot.max), id + ' default ' + d);
  }
  assert.strictEqual(boot.defaults['activity-monitor-section'], boot.fill, 'the monitor is the working surface: it takes the window by default');
});

test('a stored height is kept inside the allowed range; anything malformed is dropped', () => {
  assert.strictEqual(boot.clamp(500.4), 500);
  assert.strictEqual(boot.clamp(10), boot.min);
  assert.strictEqual(boot.clamp(1e9), boot.max);
  assert.strictEqual(boot.clamp('x'), 0);
  assert.strictEqual(boot.clamp(-5), 0);
  assert.deepStrictEqual(boot.parse('{"v":1,"sizes":{"governor":900,"not-a-section":300,"repos-section":"wide","cost-panel":20}}'), { governor: 900, 'cost-panel': boot.min });
  assert.deepStrictEqual(boot.parse('not json'), {});
  assert.deepStrictEqual(boot.parse('{"sizes":[1,2]}'), {});
});

test('the size sheet gives each section one height before the first paint: the reader\'s own, else the recommended one', () => {
  const css = boot.css({ governor: 900 });
  assert.ok(css.includes('#governor{--sec-h:900px;}'), 'the dragged height wins');
  assert.ok(css.includes('#repos-section{--sec-h:max(' + boot.min + 'px, min(640px, calc(100svh - 128px)));}'), 'a default never exceeds the window and does not follow a phone address bar');
  assert.ok(/#activity-monitor-section\{--sec-h:max\(\d+px, calc\(100svh - 128px\)\);\}/.test(css), 'the monitor fills the window');
  for (const id of Object.keys(boot.defaults)) assert.ok(css.includes('#' + id + '{--sec-h:'), id + ' has no height');
});

test('the boxes of the last visit are held until the page has its data', () => {
  const text = JSON.stringify({ v: 1, notices: 44, boxes: { 'pr-throughput-section': { shown: true, collapsed: false, h: 640 }, 'agents-section': { shown: true, collapsed: true, h: 91 }, 'knowledge-section': { shown: false, collapsed: false, h: 0 } } });
  const boxes = boot.boxParse(text);
  const css = boot.boxCSS(boxes, null, boot.noticesParse(text));
  // Throughput only un-hides when its own fetch answers: held open as a placeholder, so nothing below it is pushed down later.
  assert.ok(css.includes('html.hive-sec-sized #pr-throughput-section{display:flex !important;'), css);
  assert.ok(css.includes('height:var(--sec-h)'));
  assert.ok(css.includes('html.hive-sec-sized #agents-section{display:block !important;height:91px !important;overflow:hidden !important;}'), 'a collapsed section keeps its header-only height');
  assert.ok(css.includes('html.hive-sec-sized #knowledge-section{display:none !important;}'), 'a section that was not shown does not flash in');
  assert.ok(css.includes('#dash-notices{min-height:44px;}'), 'the notices slot above every section keeps its height');
  const later = boot.boxCSS(boxes, { 'pr-throughput-section': true, 'dash-notices': true }, 44);
  assert.ok(!later.includes('pr-throughput-section') && !later.includes('dash-notices') && later.includes('agents-section'), 'a released box is let go, the others stay');
  assert.deepStrictEqual(boot.boxParse('garbage'), {});
});

test('the section CSS: a fixed box that scrolls inside and does not drag the page', () => {
  const rule = between('html.hive-sec-sized :is(#hive-dashboard-root, body) > :is([data-dashboard-section], #governor):not(.collapsed):not([hidden])', '}');
  for (const want of ['height: var(--sec-h)', 'overflow-y: auto', 'display: flex', 'overflow-anchor: none']) assert.ok(rule.includes(want), 'missing ' + want);
  // Measured live (hivecommons/hive#27779): with overscroll-behavior: contain, a pointer resting over a
  // box whose content was at its top could not scroll the page with the wheel at all. At its edge a box
  // hands the wheel, the touchpad and the finger on to the page, in both directions.
  const boxCss = between('html.hive-sec-sized:not(.hive-sec-ready)', 'html.hive-sec-booting');
  assert.ok(!/overscroll-behavior\s*:/.test(boxCss.replace(/\/\*[\s\S]*?\*\//g, '')), 'no overscroll-behavior on a section box: the wheel must chain to the page');
  // A collapsed section has no drag bar on purpose (its height is its header's); the bar element is
  // still there, and the same rule shows it again the moment the section is expanded.
  assert.ok(html.includes('.sec-resize { display: none; }'));
  assert.ok(/:not\(\.collapsed\) > \.sec-resize \{\s*display: flex;/.test(html), 'the bar shows whenever the section is not collapsed');
  const hidden = between('html.hive-sec-sized:not(.hive-sec-ready) :is(#hive-dashboard-root, body) > :is([data-dashboard-section], #governor) {', '}');
  assert.ok(hidden.includes('visibility: hidden'), 'sections are drawn only once ordered and scrolled back into place');
  assert.ok(hidden.includes('animation: hive-sec-reveal') && html.includes('@keyframes hive-sec-reveal { to { visibility: visible; } }'), 'and they still show if the script never gets that far');
  assert.ok(/\.sec-resize \{[^}]*position: sticky; bottom: 0;/.test(between('html.hive-sec-sized :is(#hive-dashboard-root, body) > :is([data-dashboard-section], #governor):not(.collapsed) > .sec-resize', '}').replace(/^[^{]*/, '.sec-resize ') + '}'), 'the drag bar stays on the bottom edge');
});

// A stand-in page for section-size.js.
function sizeEnv() {
  const store = {};
  const styles = {};
  const env = {
    window: { localStorage: { getItem: k => (k in store ? store[k] : null), setItem: (k, v) => { store[k] = String(v); }, removeItem: k => { delete store[k]; } } },
    document: {
      documentElement: { classList: { contains: () => true, add() {}, remove() {} } },
      head: { appendChild() {} },
      getElementById: id => styles[id] || env.sections[id] || null,
      createElement: () => { const el = { textContent: '' }; return el; },
      body: { classList: { add() {}, remove() {} } },
    },
    performance: { now: () => 0 },
    setTimeout: () => 1,
    sections: {},
    store,
  };
  styles['hive-sec-size-style'] = { textContent: '' };
  styles['hive-sec-box-style'] = { textContent: '' };
  env.styles = styles;
  const names = ['document', 'window', 'performance', 'setTimeout'];
  env.api = new Function(...names, `${PREFS_SRC}\n${BOOT_SRC}\n${SIZE_SRC}
    return { set: sectionSizeSet, key: sectionResizeKey, start: sectionResizeStart, move: sectionResizeMove, end: sectionResizeEnd, ensure: sectionResizeEnsure,
      readers: sectionScrollIsReaders, step: sectionScrollStepIsReaders, capture: sectionAnchorCapture, apply: sectionAnchorApply, scrolled: sectionScrolled, input: sectionInputNote, restore: sectionAnchorRestore, anchorOf: sectionAnchorOf,
      gutter: sectionGutterWidth, gutterApply: sectionGutterApply, GUTTER_MAX: SECTION_GUTTER_MAX_PX,
      drawn: dashboardDrawnNow, populated: dashboardPopulatedNow, firstRound: sectionFirstRoundPending, sizes: () => _sectionSizes, KEY: SECTION_SIZE_KEY, STEP: SECTION_RESIZE_KEY_STEP_PX, BIG: SECTION_RESIZE_KEY_BIG_STEP_PX };`)(...names.map(n => env[n]));
  return env;
}
// A section box: content of a height, a viewport of a height, a scroll position the browser clamps.
function box(id, clientH, contentH) {
  const sec = {
    id, clientHeight: clientH, contentH, _top: 0, isConnected: true, parentElement: { id: 'hive-dashboard-root' }, events: [],
    classList: { contains: () => false, add() {}, remove() {} },
    style: { props: {}, setProperty(k, v) { this.props[k] = v; }, removeProperty(k) { delete this.props[k]; } },
    get scrollHeight() { return Math.max(this.contentH, this.clientHeight); },
    get scrollTop() { return this._top; },
    set scrollTop(v) { this._top = Math.max(0, Math.min(this.scrollHeight - this.clientHeight, v)); },
    getClientRects: () => [1],
    getBoundingClientRect() { return { top: 100, bottom: 100 + this.clientHeight, height: this.clientHeight }; },
    closest: () => sec,
    querySelector: () => null,
    // the browser pulls the scroll position back when the content gets shorter
    setContent(h) { this.contentH = h; this.scrollTop = this._top; },
  };
  return sec;
}

test('the box\'s own scrollbar takes no width from the rows inside it', () => {
  // Measured in CI (Chrome on Linux, 1110px wide): the box's stable scrollbar
  // gutter made every Activity Monitor row narrower than the page column, and
  // at the narrowest width of the lane layout a row's decision buttons were
  // clipped. The box reaches into the page margin by the scrollbar's width.
  const env = sizeEnv();
  assert.strictEqual(env.api.gutter(100, 89), 11, 'a classic thin scrollbar');
  assert.strictEqual(env.api.gutter(100, 100), 0, 'overlay scrollbars (a phone, a Mac trackpad) take nothing');
  assert.strictEqual(env.api.gutter(100, 85.4), 15);
  assert.strictEqual(env.api.gutter(100, 120), 0, 'never negative');
  assert.strictEqual(env.api.gutter(undefined, 10), 0, 'not a number: nothing');
  assert.strictEqual(env.api.gutter(400, 0), env.api.GUTTER_MAX, 'a broken measurement cannot push the box far out');

  // The page measures a probe with the box's own scrollbar style, publishes
  // the width once, and leaves nothing behind.
  const props = {}, sets = [], live = [];
  env.document.documentElement.style = { setProperty(k, v) { props[k] = v; sets.push(k); } };
  let scrollbar = 11;
  env.document.createElement = () => ({ className: '', get offsetWidth() { return 64; }, get clientWidth() { return 64 - scrollbar; } });
  env.document.body.appendChild = el => { live.push(el); };
  env.document.body.removeChild = el => { live.splice(live.indexOf(el), 1); };
  assert.strictEqual(env.api.gutterApply(), 11);
  assert.strictEqual(props['--sec-gutter-w'], '11px');
  assert.strictEqual(live.length, 0, 'the probe is removed');
  env.api.gutterApply();
  assert.strictEqual(sets.length, 1, 'an unchanged width is not written again (a resize fires many times)');
  scrollbar = 0;
  env.api.gutterApply();
  assert.strictEqual(props['--sec-gutter-w'], '0px', 'a change of scrollbar style is followed');

  // The style sheet: the probe has the box's scrollbar style, the box moves
  // its right edge out by the measured width, never by more than the page
  // margin has, and a section that shares its row stays in its column.
  const boxRule = between('html.hive-sec-sized :is(#hive-dashboard-root, body) > :is([data-dashboard-section], #governor):not(.collapsed):not([hidden])', '}');
  const thin = /scrollbar-width: (\w+)/.exec(boxRule);
  assert.ok(thin && boxRule.includes('scrollbar-gutter: stable'), 'the box reserves its scrollbar');
  const probe = between('.sec-gutter-probe {', '}');
  assert.ok(probe.includes('overflow-y: scroll') && probe.includes('scrollbar-width: ' + thin[1]), 'the probe measures the same scrollbar the box draws');
  assert.ok(probe.includes('visibility: hidden') && probe.includes('position: absolute'), 'and is never seen or laid out in the page');
  assert.ok(html.includes('margin-right: calc(-1 * min(var(--sec-gutter-w, 0px), var(--sec-gutter-room)))'), 'the box gives the scrollbar width back to its content');
  assert.ok(html.includes(':root { --sec-gutter-room: var(--sp-5); }'), 'no further than the page margin');
  assert.ok(html.includes('html[data-ff="phone"] { --sec-gutter-room: 0px; }'), 'the phone page margin is too thin to reach into');
  assert.ok(/\[data-dashboard-section\]:is\(\.span-half, \.span-third\),[^{]*\{ --sec-gutter-room: 0px; \}/.test(html), 'a section beside another keeps to its column');
});

test('the drag bar is a keyboard-operable separator: arrows resize, Home is the minimum, Enter returns to the recommended height', () => {
  const src = fnSrc('sectionResizeEnsure');
  for (const want of ["setAttribute('role', 'separator')", "setAttribute('aria-orientation', 'horizontal')", "setAttribute('tabindex', '0')"]) assert.ok(src.includes(want), 'missing ' + want);
  const env = sizeEnv();
  const sec = box('governor', 640, 3000);
  env.sections.governor = sec;
  const bar = { parentElement: sec };
  const press = (key, shiftKey) => env.api.key({ key, shiftKey: !!shiftKey, preventDefault() {} }, bar);
  press('ArrowDown');
  assert.deepStrictEqual(env.api.sizes(), { governor: 640 + env.api.STEP });
  assert.deepStrictEqual(JSON.parse(env.store[env.api.KEY]), { v: 1, sizes: { governor: 640 + env.api.STEP } }, 'kept for the next load');
  assert.ok(env.styles['hive-sec-size-style'].textContent.includes('#governor{--sec-h:' + (640 + env.api.STEP) + 'px;}'), 'and applied at once');
  press('ArrowUp', true);
  assert.deepStrictEqual(env.api.sizes(), { governor: 640 - env.api.BIG });
  press('Home');
  assert.deepStrictEqual(env.api.sizes(), { governor: boot.min });
  press('Enter');
  assert.deepStrictEqual(env.api.sizes(), {}, 'Enter returns the section to its recommended height');
  assert.strictEqual(env.store[env.api.KEY], undefined);
});

test('dragging the bar resizes the section and stores the size on release; a cancelled drag changes nothing', () => {
  const env = sizeEnv();
  const sec = box('repos-section', 640, 3000);
  env.sections['repos-section'] = sec;
  const bar = { parentElement: sec, classList: { add() {}, remove() {} }, setPointerCapture() {}, setAttribute() {} };
  env.api.start({ button: 0, clientY: 700, pointerId: 1, preventDefault() {} }, bar);
  env.api.move({ clientY: 900, preventDefault() {} });
  assert.strictEqual(sec.style.props['--sec-h'], '840px', 'the box follows the pointer');
  env.api.end(true);
  assert.deepStrictEqual(env.api.sizes(), { 'repos-section': 840 });
  assert.strictEqual(sec.style.props['--sec-h'], undefined, 'the stored size takes over from the drag');
  env.api.start({ button: 0, clientY: 700, pointerId: 1, preventDefault() {} }, bar);
  env.api.move({ clientY: 100, preventDefault() {} });
  assert.strictEqual(sec.style.props['--sec-h'], boot.min + 'px', 'never smaller than the minimum');
  env.api.end(false);
  assert.deepStrictEqual(env.api.sizes(), { 'repos-section': 840 });
});

test('a section stored collapsed has no bar while it is collapsed; expanding it brings the bar back', () => {
  // hivecommons/hive#27779, item 5: a collapsed section rightly shows no
  // drag bar (there is no box to resize), but the bar must come back with
  // the expansion — also after the section's content was redrawn while it
  // was collapsed, which drops every child it had.
  // While collapsed the bar is hidden by the style sheet, not absent.
  const shown = between('html.hive-sec-sized :is(#hive-dashboard-root, body) > :is([data-dashboard-section], #governor):not(.collapsed) > .sec-resize', '}');
  assert.ok(shown.includes('display: flex'), 'an expanded section shows its bar');
  assert.ok(/\.sec-resize \{ display: none; \}/.test(html), 'and a collapsed section shows none');
  // The bar is (re)made for a collapsed section too, and put back as its
  // last child after a redraw dropped it, so expanding finds it there.
  const env = sizeEnv();
  const made = [];
  env.document.createElement = () => {
    const bar = { attrs: {}, setAttribute(k, v) { this.attrs[k] = v; }, classList: { add() {}, remove() {} } };
    made.push(bar);
    return bar;
  };
  const sec = box('agents-section', 200, 0);
  sec.classList = { contains: c => c === 'collapsed', add() {}, remove() {} };
  const kids = [];
  sec.appendChild = el => { kids.push(el); };
  Object.defineProperty(sec, 'lastElementChild', { get: () => kids[kids.length - 1] || null });
  let bar = null;
  sec.querySelector = () => bar;
  env.sections['agents-section'] = sec;
  env.api.ensure(sec);
  assert.equal(kids.length, 1, 'the collapsed section gets its bar');
  assert.equal(made[0].attrs['role'], 'separator');
  // A redraw while collapsed drops every child; the observer puts the bar
  // back, collapsed or not.
  bar = null; kids.splice(0);
  env.api.ensure(sec);
  assert.equal(kids.length, 1, 'the bar is put back after a redraw while collapsed');
  assert.equal(kids[0].attrs['data-sec-resize'], 'agents-section', 'it is this section\'s bar');
  assert.equal(kids[0].attrs['role'], 'separator', 'and a bar, not part of the card');
});

test('a redraw that empties a section for a moment does not lose the reader\'s place inside it', () => {
  // Measured: reading Throughput 2,297px into its box, a poll redrew the cards, the browser pulled the
  // section back to its top, and it stayed there.
  const env = sizeEnv();
  let now = 10000;
  env.performance.now = () => now;
  const sec = box('pr-throughput-section', 640, 4400);
  const wheel = top => { env.api.input({ type: 'wheel' }); sec.scrollTop = top; env.api.scrolled(sec); };
  wheel(2297); // the reader's own scroll
  now += 20000;
  sec.setContent(300); // innerHTML: the content is gone for a moment
  assert.strictEqual(sec.scrollTop, 0, 'the browser clamps');
  env.api.scrolled(sec); // ...and fires a scroll event for it
  sec.setContent(4400);
  env.api.apply(sec);
  assert.strictEqual(sec.scrollTop, 2297, 'back where the reader was');
  // an empty or failed poll that leaves the section short for a while, then data again
  sec.setContent(900);
  env.api.scrolled(sec);
  assert.strictEqual(sec.scrollTop, 260, 'as far as the short content goes');
  sec.setContent(5000);
  env.api.apply(sec);
  assert.strictEqual(sec.scrollTop, 2297);
  // the section is hidden while its poll is empty and shown again: the browser brings it back at its top
  sec._top = 0;
  env.api.scrolled(sec);
  assert.strictEqual(sec.scrollTop, 2297, 'a scroll nobody made is undone');
  // the reader scrolling up is the reader: it is followed
  now += 5000;
  wheel(500);
  now += 20000;
  sec.setContent(5100);
  env.api.apply(sec);
  assert.strictEqual(sec.scrollTop, 500);
  // and scrolling back to the top lets go of the place
  wheel(0);
  now += 20000;
  sec.setContent(4000);
  env.api.apply(sec);
  assert.strictEqual(sec.scrollTop, 0);
});

test('a section is put back on the block the reader was at, not only at a pixel offset', () => {
  // After a reload the content above the reader inside a section can be longer or shorter than it
  // was (measured in Throughput: 787px longer): the same pixel offset then shows something else.
  const env = sizeEnv();
  const sec = box('pr-throughput-section', 640, 5000);
  let blockDocTop = 3087; // where the remembered card starts inside the section's content
  env.dashboardBlockFind = () => ({ getBoundingClientRect: () => ({ top: 100 + blockDocTop - sec.scrollTop }) });
  const stored = { top: 2297, block: { sel: 'div.prt-card', idx: 3, print: 'div|Evidence' }, off: 3 };
  const api2 = new Function('document', 'window', 'performance', 'setTimeout', 'dashboardBlockFind', `${PREFS_SRC}\n${BOOT_SRC}\n${SIZE_SRC}\nreturn { restore: sectionAnchorRestore, of: sectionAnchorOf };`)(env.document, env.window, env.performance, env.setTimeout, env.dashboardBlockFind);
  assert.strictEqual(api2.restore(sec, stored), true);
  assert.strictEqual(sec.scrollTop, 3084, 'the card is 3px below the top of the box, as it was');
  blockDocTop = 2300; // the content above it is 787px shorter on this load
  assert.strictEqual(api2.restore(sec, stored), true);
  assert.strictEqual(sec.scrollTop, 2297);
  assert.deepStrictEqual(api2.of(sec), { top: 2297, block: stored.block, off: 3 }, 'and this is what the next reload stores');
  // the block is not drawn yet: the stored position stands in
  const api3 = new Function('document', 'window', 'performance', 'setTimeout', 'dashboardBlockFind', `${PREFS_SRC}\n${BOOT_SRC}\n${SIZE_SRC}\nreturn { restore: sectionAnchorRestore };`)(env.document, env.window, env.performance, env.setTimeout, () => null);
  sec.scrollTop = 0;
  assert.strictEqual(api3.restore(sec, stored), true);
  assert.strictEqual(sec.scrollTop, 2297);
  sec.setContent(900);
  assert.strictEqual(api3.restore(sec, stored), false, 'content too short for it: not in place yet');
});

test('only input scrolls for the reader: a wheel or key just now, a finger or pointer down, or touch momentum', () => {
  const env = sizeEnv();
  const r = env.api.readers;
  assert.strictEqual(r({ at: 1000, touch: false, down: false }, 1200), true, 'a wheel turn a moment ago');
  assert.strictEqual(r({ at: 1000, touch: false, down: false }, 9000), false, 'nothing for 8 seconds: the page did it');
  assert.strictEqual(r({ at: 1000, touch: false, down: true }, 60000), true, 'the scrollbar is being dragged');
  assert.strictEqual(r({ at: 1000, touch: true, down: false }, 4500), true, 'momentum after a flick');
  assert.strictEqual(r({ at: 1000, touch: true, down: false }, 9000), false);
  assert.strictEqual(r({ at: -Infinity, touch: false, down: false }, 5), false, 'no input yet');
});

test('a scroll the page saw no input for is the reader\'s, unless the browser can have made it', () => {
  const env = sizeEnv();
  let now = 10000;
  env.performance.now = () => now;
  const sec = box('pr-throughput-section', 640, 4400);
  const move = top => { now += 20000; sec.scrollTop = top; env.api.scrolled(sec); return sec.scrollTop; };
  // a scrollbar in a browser that reports no press on it, find in page, a screen reader
  assert.strictEqual(move(3760), 3760, 'to the end of the list, from its top');
  assert.strictEqual(move(3400), 3400, 'a step back up');
  // what the browser does by itself is still undone
  assert.strictEqual(move(0), 3400, 'reset to the top');
  sec.setContent(1500);
  now += 20000;
  env.api.scrolled(sec);
  sec.setContent(4400);
  env.api.apply(sec);
  assert.strictEqual(sec.scrollTop, 3400, 'pulled back by content that was short for a moment');
  // a script moved the focus and the browser scrolled to it
  const step = env.api.step;
  assert.strictEqual(step(100, 900, 3760, 640), true);
  assert.strictEqual(step(3400, 2000, 3760, 640), false, 'up by more than a screen');
  assert.strictEqual(step(900, 900, 3760, 640), false, 'nothing moved');
});

test('the page has its data only when everything is loaded and drawn and the hive is not still starting', () => {
  const env = sizeEnv();
  const full = { status: true, deferredDone: true, loading: 0, drawing: 0, tracker: true, trackerShown: true, warming: false };
  assert.strictEqual(env.api.populated(full), true);
  for (const k of ['status', 'deferredDone', 'tracker']) assert.strictEqual(env.api.populated(Object.assign({}, full, { [k]: false })), false, k);
  for (const k of ['loading', 'drawing']) assert.strictEqual(env.api.populated(Object.assign({}, full, { [k]: 2 })), false, k);
  assert.strictEqual(env.api.populated(Object.assign({}, full, { tracker: false, trackerShown: false })), true, 'a hidden monitor is not waited for');
  // the page polls for ever: what counts is that everything that was waiting has finished once
  const seen = new Map();
  assert.strictEqual(env.api.firstRound(seen, ['load:cost', 'load:pr-throughput', 'draw:repos']), 3);
  assert.strictEqual(env.api.firstRound(seen, ['load:pr-throughput']), 1, 'two finished');
  assert.strictEqual(env.api.firstRound(seen, ['load:cost']), 0, 'throughput finished; cost is on its second round, which is not waited for');
  assert.strictEqual(env.api.firstRound(seen, ['load:cost', 'load:approvals']), 1, 'a loader first seen later is waited for once');
  assert.strictEqual(env.api.firstRound(seen, []), 0);
  const warming = Object.assign({}, full, { warming: true });
  assert.strictEqual(env.api.drawn(warming), true, 'the placeholders are done');
  assert.strictEqual(env.api.populated(warming), false, 'but a restored place is still held: the hive has not caught up');
});

test('the preferences helper never throws: denied or full storage answers the fallback', () => {
  const mk = area => new Function('window', `${PREFS_SRC}\nreturn hivePrefs;`)(area);
  const store = {};
  const ok = { getItem: k => (k in store ? store[k] : null), setItem: (k, v) => { store[k] = String(v); }, removeItem: k => { delete store[k]; } };
  const prefs = mk({ localStorage: ok, sessionStorage: ok });
  assert.strictEqual(prefs.get('hive.dashboard.x', 7), 7);
  assert.strictEqual(prefs.set('hive.dashboard.x', { v: 1, open: ['a'] }), true);
  assert.deepStrictEqual(prefs.get('hive.dashboard.x', null), { v: 1, open: ['a'] });
  assert.strictEqual(prefs.text('hive.dashboard.x'), '{"v":1,"open":["a"]}');
  prefs.set('hive.dashboard.x', null);
  assert.strictEqual(prefs.text('hive.dashboard.x'), '', 'null removes');
  store['hive.dashboard.bad'] = '{not json';
  assert.strictEqual(prefs.get('hive.dashboard.bad', 'fallback'), 'fallback');
  assert.strictEqual(typeof prefs.session.get, 'function', 'the same API for this tab only');
  const denied = mk({ get localStorage() { throw new Error('denied'); }, get sessionStorage() { throw new Error('denied'); } });
  assert.strictEqual(denied.get('k', 1), 1);
  assert.strictEqual(denied.set('k', 2), false);
  const full = mk({ localStorage: { getItem: () => null, setItem: () => { throw new Error('quota'); }, removeItem() {} } });
  assert.strictEqual(full.set('k', 2), false);
});

test('a status frame does not re-insert sections that are already in order', () => {
  // Every status frame applies the layout; moving a section node resets the scroll position inside
  // it. Measured: reading Throughput 2,297px into its box, thrown back to its top by a refresh.
  const run = (domOrder, wanted, off) => {
    const moves = [];
    const cards = {}; domOrder.forEach(id => { cards[id] = { getAttribute: () => id }; });
    const region = { order: domOrder.slice(), querySelectorAll: () => region.order.map(id => cards[id]) };
    const env = {
      DASHBOARD_LAYOUT_CARD_SELECTOR: '[data-dashboard-section]',
      dashboardRegionEl: () => region, dashboardPinNoticeAnchor() {}, dashboardApplyHiddenSections() {}, dashboardUpdateResetButton() {}, dashboardSortSidebar() {},
      dashboardFeatureSectionHidden: id => (off || []).indexOf(id) >= 0,
      dashboardCardEl: id => cards[id] || null,
      dashboardFirstSection: () => cards[region.order[0]],
      dashboardInsertSection: (r, card) => { const id = card.getAttribute(); moves.push(id); region.order = [id].concat(region.order.filter(x => x !== id)); },
    };
    const names = Object.keys(env);
    new Function(...names, `${fnSrc('dashboardApplyLayout')}\nreturn dashboardApplyLayout;`)(...names.map(n => env[n]))({ main: wanted });
    return { moves, order: region.order };
  };
  assert.deepStrictEqual(run(['a', 'b', 'c'], ['a', 'b', 'c']).moves, [], 'already in order: no node is moved');
  assert.deepStrictEqual(run(['a', 'x', 'b', 'c'], ['a', 'b', 'c', 'x'], ['x']).moves, [], 'a section whose feature is off in between changes nothing');
  const moved = run(['a', 'c', 'b'], ['a', 'b', 'c']);
  assert.ok(moved.moves.length > 0, 'a different order is applied');
  assert.deepStrictEqual(moved.order, ['a', 'b', 'c']);
});

// ---- the reload place -------------------------------------------------
// One load of the dashboard in a tab whose sessionStorage outlives it.
function loadPage(tab, opts) {
  opts = opts || {};
  const page = { viewH: 900, docH: opts.docH || 7000, y: 0, frames: [], on: {}, docOn: {}, populated: null, sections: {}, saves: 0, ys: [], hidden: opts.hidden || [] };
  // each section sits in the document below the notices slot, whose height differs between loads
  page.notices = opts.notices || 0;
  const sec = (id, clientH, contentH, docTop) => {
    const s = box(id, clientH, contentH);
    s.getBoundingClientRect = function() { const top = page.notices + (docTop || 0) - page.y; return { top, bottom: top + this.clientHeight, height: this.clientHeight }; };
    page.sections[id] = s; return s;
  };
  (opts.sections || []).forEach(s => sec(s[0], s[1], s[2], s[3]));
  const win = {
    HIVE_KIOSK: false,
    get innerHeight() { return page.viewH; },
    sessionStorage: { getItem: k => (k in tab.store ? tab.store[k] : null), setItem: (k, v) => { tab.store[k] = String(v); page.saves++; }, removeItem: k => { delete tab.store[k]; } },
    location: { pathname: '/', search: '', hash: tab.hash || '#section-pr-throughput-section' },
    get scrollY() { return page.y; },
    scrollTo: o => { page.y = Math.max(0, Math.min(page.docH - page.viewH, o.top)); page.ys.push(page.y); },
    addEventListener: (t, fn) => { (page.on[t] = page.on[t] || new Set()).add(fn); },
    removeEventListener: (t, fn) => { if (page.on[t]) page.on[t].delete(fn); },
  };
  const env = {
    window: win,
    document: { hidden: false, documentElement: { get scrollHeight() { return page.docH; } }, getElementById: id => page.sections[id] || null, addEventListener: (t, fn) => { (page.docOn[t] = page.docOn[t] || new Set()).add(fn); } },
    history: tab.history,
    requestAnimationFrame: fn => { page.frames.push(fn); },
    setTimeout: fn => { page.timer = fn; return 1; },
    clearTimeout: () => { page.timer = null; },
    dashboardSetInterval: () => {},
    sectionSizeOn: () => opts.sized !== false,
    sectionSizeIds: () => Object.keys(page.sections),
    sectionScrollerOf: s => (page.hidden.includes(s.id) ? null : s),
    ocSectionHiddenByView: id => page.hidden.includes(id),
    sectionAnchorOf: () => null,
    sectionAnchorRestore: (s, stored) => { s.anchored = stored.top; if (Math.abs(s.scrollTop - stored.top) >= 1) s.scrollTop = stored.top; return Math.abs(s.scrollTop - stored.top) < 1; },
    dashboardWhenPopulated: fn => { page.populated = fn; },
    oneSectionOn: () => !!opts.one,
  };
  const names = Object.keys(env);
  page.api = new Function(...names, `${PREFS_SRC}\n${PLACE_SRC}
    return { init: initDashboardPlace, save: dashboardPlaceSave, queue: dashboardPlaceQueueSave, owns: dashboardPlaceOwns, holding: dashboardPlaceHolding, INPUTS: DASHBOARD_PLACE_INPUTS, parse: dashboardPlaceParse, text: dashboardPlaceText, rowDelta: dashboardPlaceRowDelta, anchor: dashboardPlaceAnchor, address: dashboardPlaceAddress, KEY: DASHBOARD_PLACE_KEY };`)(...names.map(n => env[n]));
  page.frame = () => { const q = page.frames.splice(0); q.forEach(fn => fn()); };
  page.input = type => { [...(page.on[type] || [])].forEach(fn => fn({ type })); };
  // A scroll event, as the browser fires one: window scrolls report the
  // document as their target, a section's report the section.
  page.scroll = target => { [...(page.on.scroll || [])].forEach(fn => fn({ type: 'scroll', target })); };
  page.doc = env.document;
  page.win = win;
  return page;
}
const newTab = () => ({ store: {}, history: { scrollRestoration: 'auto' } });

test('the stored place: only for the same address, and only well-formed', () => {
  const p = loadPage(newTab());
  const text = p.api.text('/#section-governor', 1485.4, { governor: { top: 2297 }, 'cost-panel': { top: 'x' }, 'faq-section': 12 }, [{ key: 'o/r/issue#7', off: 120.5 }], 2);
  assert.deepStrictEqual(p.api.parse(text, '/#section-governor'), { at: '/#section-governor', y: 1485, anchor: null, sections: { governor: { top: 2297, block: null, off: 0 } }, rows: [{ key: 'o/r/issue#7', off: 120.5 }], page: 2 });
  assert.deepStrictEqual(p.api.parse(p.api.text('/', 10, {}, [], 1, { id: 'governor', top: -40.5 }), '/').anchor, { id: 'governor', top: -40.5 });
  // the section under the centre of the screen is the anchor; else the first one on screen
  assert.deepStrictEqual(p.api.anchor([{ id: 'a', top: -900, bottom: -260 }, { id: 'b', top: -240, bottom: 400 }, { id: 'c', top: 420, bottom: 1060 }], 900), { id: 'c', top: 420 });
  assert.deepStrictEqual(p.api.anchor([{ id: 'a', top: -900, bottom: 20 }, { id: 'b', top: 600, bottom: 1240 }], 900), { id: 'a', top: -900 });
  assert.strictEqual(p.api.anchor([], 900), null);
  assert.strictEqual(p.api.parse(text, '/#section-repos-section'), null, 'a deep link opened in the same tab says where to go itself');
  assert.strictEqual(p.api.parse('{"v":1,"at":"/","y":"up"}', '/'), null);
  assert.strictEqual(p.api.parse('junk', '/'), null);
  assert.strictEqual(p.api.address({ pathname: '/', search: '?a=1', hash: '#x' }), '/?a=1#x');
  // the first stored row that is drawn decides, at its own offset
  const off = { b: 300, c: 380 };
  assert.strictEqual(p.api.rowDelta([{ key: 'a', off: 100 }, { key: 'b', off: 180 }, { key: 'c', off: 260 }], k => (k in off ? off[k] : null)), 120);
  assert.strictEqual(p.api.rowDelta([{ key: 'a', off: 100 }], () => null), null, 'none of them drawn: nothing to align on yet');
});

test('with one section at a time no place is stored for the long page', () => {
  // Every save ends in dashboardPlaceSave: the queued one, leaving the page, hiding the tab, the timer.
  const stored = opts => {
    const tab = newTab(), p = loadPage(tab, opts);
    p.api.queue();
    p.timer();
    p.api.save();
    return tab.store[p.api.KEY];
  };
  assert.strictEqual(stored({ one: true }), undefined, 'the two layouts measure a place differently');
  assert.ok(stored({}));
});

test('a reload lands on the same scroll position at once and holds it while the page fills in', () => {
  // Acceptance case one: the hive restarted, the page reloaded, the sections are empty, then
  // partly filled, then full. The page was 6,875px down and used to be thrown to the top each time.
  const tab = newTab();
  const first = loadPage(tab, { sections: [['pr-throughput-section', 640, 4400]] });
  first.api.init();
  assert.strictEqual(first.api.owns(), false, 'nothing stored: an ordinary first load');
  first.y = 1485; first.sections['pr-throughput-section'].scrollTop = 2297;
  first.api.save();
  assert.ok(tab.store[first.api.KEY], 'written while the page is open: a tab the browser kills gets no pagehide');

  // the reload: boxes at their full size from the first paint, but nothing in them yet
  const p = loadPage(tab, { sections: [['pr-throughput-section', 640, 0]] });
  p.api.init();
  assert.strictEqual(tab.history.scrollRestoration, 'manual', 'the browser does not restore against a page that is still short');
  assert.strictEqual(p.api.owns(), true);
  assert.strictEqual(p.y, 1485, 'the window is back before the first frame is drawn');
  const sec = p.sections['pr-throughput-section'];
  assert.strictEqual(sec.scrollTop, 0, 'the section has no content to scroll yet');
  // the page is saved on a timer too; while on the way back that must not overwrite the place
  p.api.save();
  assert.deepStrictEqual(JSON.parse(tab.store[p.api.KEY]).sections, { 'pr-throughput-section': { top: 2297, block: null, off: 0 } });
  // a hive that just restarted: nothing, then a tenth, then all of it; it is not "populated" until the end
  p.frame();
  sec.setContent(700); p.frame();
  assert.strictEqual(sec.scrollTop, 60, 'as far as the partial content goes');
  for (let i = 0; i < 300; i++) p.frame();
  assert.strictEqual(p.api.holding(), true, 'no timer ends the hold while the page is not populated');
  sec.setContent(4400); p.frame();
  assert.strictEqual(sec.scrollTop, 2297, 'and all the way once the content is there');
  assert.strictEqual(p.y, 1485);
  assert.strictEqual(sec.anchored, 2297, 'the section keeps the position through its own redraws');
  p.populated();
  assert.strictEqual(p.api.holding(), false, 'everything in place and the page populated: the hold ends');
  assert.ok(!p.ys.some(y => y < 1485), 'the window was never anywhere else: ' + p.ys.join(','));
});

test('a stored section the view hides does not keep the hold on for good', () => {
  const tab = newTab();
  const first = loadPage(tab, { sections: [['pr-throughput-section', 640, 4400]] });
  first.api.init();
  first.y = 1485; first.sections['pr-throughput-section'].scrollTop = 2297;
  first.api.save();
  const p = loadPage(tab, { sections: [['pr-throughput-section', 640, 4400]], hidden: ['pr-throughput-section'] });
  p.api.init();
  assert.strictEqual(p.api.holding(), true);
  p.populated();
  assert.strictEqual(p.api.holding(), false, 'the hidden section must not keep the hold on');
});

test('a page that shrinks under a held place is put back as soon as it has its height again', () => {
  const tab = newTab();
  const first = loadPage(tab);
  first.api.init(); first.y = 5200; first.api.save();
  const p = loadPage(tab, { docH: 1700 }); // every section hidden for a moment: the document is short
  p.api.init();
  assert.strictEqual(p.y, 800, 'clamped by the browser');
  p.frame(); p.docH = 3000; p.frame();
  assert.strictEqual(p.y, 2100);
  p.docH = 7000; p.frame();
  assert.strictEqual(p.y, 5200, 'back at the stored position, not left where the short page put it');
  // no timer ends the hold: many frames later it is still held
  for (let i = 0; i < 600; i++) p.frame();
  assert.strictEqual(p.api.holding(), true);
  // with all the data in, a page that really is shorter now ends the hold where it can get to
  p.docH = 4000; p.y = 3100; p.frame(); // the browser clamps
  p.populated();
  assert.strictEqual(p.api.holding(), false);
  assert.strictEqual(p.y, 3100);
});

test('the reader\'s own input ends the hold at once', () => {
  for (const type of ['wheel', 'touchstart', 'mousedown', 'keydown']) {
    const tab = newTab();
    const first = loadPage(tab);
    first.api.init(); first.y = 5200; first.api.save();
    const p = loadPage(tab, { docH: 1700 });
    p.api.init();
    p.input(type);
    assert.strictEqual(p.api.holding(), false, type);
    p.docH = 7000; p.y = 300; p.frame();
    assert.strictEqual(p.y, 300, 'the reader is not pulled back after ' + type);
  }
});

test('the restore never fights the reader: their first scroll ends it for good, whenever it comes', () => {
  // Measured live (hivecommons/hive#27779): a scroll to the top 10 s after the load snapped back
  // within 0.3 s, and a wheel-up at 17.1 s was undone at 18.3 s, when the page had its data.
  const start = () => {
    const tab = newTab();
    const first = loadPage(tab);
    first.api.init(); first.y = 5200; first.api.save();
    const p = loadPage(tab);
    p.api.init();
    assert.strictEqual(p.y, 5200);
    p.frame();
    return p;
  };
  // 1. The page's own scrollbar sends the page no pointer event, and a scroll made on the reader's
  // behalf sends none either: the window is simply somewhere the hold did not put it.
  let p = start();
  p.y = 0; p.scroll(p.doc);
  assert.strictEqual(p.api.holding(), false, 'a window scroll the hold did not make ends it');
  for (let i = 0; i < 50; i++) p.frame();
  assert.strictEqual(p.y, 0, 'the reader stays at the top');
  // 2. The data arriving later is no reason to take the reader back.
  p = start();
  p.input('wheel'); p.y = 4800;
  assert.strictEqual(p.api.holding(), false);
  p.populated();
  for (let i = 0; i < 50; i++) p.frame();
  assert.strictEqual(p.y, 4800, 'not undone when the page has all its data');
  // 3. Every kind of input ends it, late as well as early.
  for (const type of p.api.INPUTS) {
    p = start();
    for (let i = 0; i < 2000; i++) p.frame(); // tens of seconds later
    assert.strictEqual(p.api.holding(), true, 'still held with nobody touching the page');
    p.input(type);
    assert.strictEqual(p.api.holding(), false, type);
    p.y = 100; p.populated(); p.frame();
    assert.strictEqual(p.y, 100, 'not pulled back after ' + type);
  }
  assert.deepStrictEqual([...p.api.INPUTS].sort(), ['keydown', 'mousedown', 'pointerdown', 'touchmove', 'touchstart', 'wheel']);
  // 4. A position the browser clamped because the page is short for a moment is not the reader's.
  p = start();
  p.docH = 1700; p.y = 800; p.scroll(p.doc);
  assert.strictEqual(p.api.holding(), true);
  p.docH = 7000; p.frame();
  assert.strictEqual(p.y, 5200, 'and the place is put back when the page has its height again');
});

test('a scroll the page itself made does not end the hold; the reader\'s scrollbar drag does', () => {
  // Measured (hivecommons/hive#27779): a scroll to the top ten seconds
  // after a load was pulled back to the stored position within 0.3s. A
  // scrollbar drag sends no wheel, touch or mouse event to the page at
  // all, so the scroll itself is the only signal — while the hold's own
  // writes, a clamp on a page that is still short and a section reset by
  // its own redraw must still not count as the reader.
  const tab = newTab();
  const first = loadPage(tab, { sections: [['pr-throughput-section', 640, 4400]] });
  first.api.init(); first.y = 1485; first.sections['pr-throughput-section'].scrollTop = 2297; first.api.save();
  const p = loadPage(tab, { sections: [['pr-throughput-section', 640, 4400]] });
  p.api.init();
  assert.strictEqual(p.api.holding(), true);
  const sec = p.sections['pr-throughput-section'];
  // The hold's own scrolls, as the browser reports them: the viewport's
  // scroll event carries the document, a section's carries the section.
  p.scroll(p.doc);
  assert.strictEqual(p.api.holding(), true, 'the hold putting the window back is not the reader');
  p.scroll(sec);
  assert.strictEqual(p.api.holding(), true, 'the hold putting a section back is not the reader');
  // The browser clamping a document that is shorter than the place.
  p.docH = 2100; p.y = 1200; // the maximum a 2100px document reaches in a 900px view
  p.scroll(p.doc);
  assert.strictEqual(p.api.holding(), true, 'a clamp to the end of a short page is not the reader');
  // A section emptied for a moment by its own redraw comes back at its top.
  sec.setContent(0); sec.scrollTop = 0;
  p.scroll(sec);
  assert.strictEqual(p.api.holding(), true, 'a section reset by its redraw is not the reader');
  // The reader's scrollbar drag: a position nothing else wrote. A drag to
  // an edge passes through the positions before it, so the edges can stay
  // on the page's side of the line without a drag ever being missed.
  p.frame();
  p.y = 400;
  p.scroll(p.doc);
  assert.strictEqual(p.api.holding(), false, 'a scrollbar drag is the reader');
  p.docH = 7000; p.frame();
  assert.strictEqual(p.y, 400, 'and the reader is not pulled back after it');
});

test('a place the reader took back is not put back over them when the page finally has its data', () => {
  // Measured (hivecommons/hive#27779): a wheel-up 17.1s after a load was
  // undone at 18.3s — the hold had ended at the wheel, and the moment the
  // page had all its data the stored place was applied one last time over
  // the reader.
  const tab = newTab();
  const first = loadPage(tab, { sections: [['pr-throughput-section', 640, 4400]] });
  first.api.init(); first.y = 1485; first.sections['pr-throughput-section'].scrollTop = 2297; first.api.save();
  const p = loadPage(tab, { sections: [['pr-throughput-section', 640, 0]] });
  p.api.init();
  p.input('wheel');
  assert.strictEqual(p.api.holding(), false, 'the reader took the place back while the page was still filling in');
  p.y = 300;
  const sec = p.sections['pr-throughput-section'];
  sec.setContent(4400); sec.scrollTop = 100;
  p.populated();
  assert.strictEqual(p.y, 300, 'the page having its data does not take the place back');
  assert.strictEqual(sec.scrollTop, 100);
  assert.strictEqual(p.api.holding(), false);
});

test('without fixed-size sections (kiosk, pop-out) the place is not used', () => {
  const tab = newTab();
  const p = loadPage(tab, { sized: false });
  p.api.init();
  assert.strictEqual(tab.history.scrollRestoration, 'auto');
  assert.strictEqual(p.api.owns(), false);
});

test('the window is put back on the section, so a banner that was not there before does not shift the place', () => {
  // Measured: after an upgrade reload the release banner is in the notices slot above every section;
  // the stored window position alone left the reader 64px off.
  const tab = newTab();
  const layout = [['governor', 640, 3000, 800], ['pr-throughput-section', 640, 4400, 1460]];
  const first = loadPage(tab, { sections: layout, notices: 108 });
  first.api.init(); first.y = 1500; first.api.save();
  const before = first.sections['pr-throughput-section'].getBoundingClientRect().top;
  const p = loadPage(tab, { sections: layout.map(s => [s[0], s[1], s[2], s[3]]), notices: 172 }); // a 64px banner more
  p.api.init();
  assert.strictEqual(p.sections['pr-throughput-section'].getBoundingClientRect().top, before, 'the section is where it was on screen');
  assert.strictEqual(p.y, 1564);
  // the banner goes away while the place is held: the section stays put
  p.notices = 108; p.frame();
  assert.strictEqual(p.sections['pr-throughput-section'].getBoundingClientRect().top, before);
});

test('a banner that comes and goes does not leave the page a pixel off each time (the slow creep)', () => {
  // Measured in WebKit: the window scrolls in whole pixels; a 44.4px banner appearing and going again
  // was corrected by +44 and then -45: one pixel per banner, always the same way.
  const page = { y: 1371, notices: 0, rafs: [] };
  const sectionEl = { isConnected: true, getClientRects: () => [1], getBoundingClientRect: () => ({ top: 1501 + page.notices - page.y }) };
  const env = {
    window: { get scrollY() { return page.y; }, scrollBy: (x, d) => { page.y = Math.floor(page.y + d + 0.5 - (d < 0 ? 1e-9 : 0)); if (d < 0) page.y = Math.floor(page.y); } },
    performance: { now: () => 0 },
    requestAnimationFrame: fn => { page.rafs.push(fn); },
    sectionSizeOn: () => true,
    captureScrollAnchor: () => ({ el: sectionEl, top: sectionEl.getBoundingClientRect().top }),
  };
  // WebKit: a fractional target is cut down to a whole pixel
  env.window.scrollBy = (x, d) => { page.y = Math.floor(page.y + d); };
  const names = Object.keys(env);
  const api = new Function(...names, `const SCROLL_STABILIZER_MIN_DELTA_PX = 1; let _ssAnchor = null, _ssCaptureQueued = false, _ssSelfScroll = false, _ssResizeQuietUntil = 0; var _hashScrollPending = false;
    ${between('let _ssOwedPx = 0;', 'function _ssQueueCapture()')}\n${fnSrc('_ssQueueCapture')}\n${fnSrc('_ssSuppressed')}\n${fnSrc('_ssDrift')}\n${fnSrc('_ssCorrect')}
    return { correct: _ssCorrect, capture: _ssCapture };`)(...names.map(n => env[n]));
  const frame = () => { page.rafs.splice(0).forEach(fn => fn()); };
  api.capture();
  const start = sectionEl.getBoundingClientRect().top;
  for (let i = 0; i < 20; i++) {
    page.notices = 44.4; api.correct(); frame();
    page.notices = 0; api.correct(); frame();
  }
  assert.ok(Math.abs(sectionEl.getBoundingClientRect().top - start) < 1, 'after 20 banners the section is ' + (sectionEl.getBoundingClientRect().top - start) + 'px from where it was');
  assert.strictEqual(page.y, 1371);
});

test('a banner that appears while a reload is still being put back is corrected in the frame it appears in', () => {
  // The hold re-applies the stored place from an animation frame, which runs
  // before that frame's layout: a banner inserted afterwards was painted 44px
  // off and put right one frame later. The resize callback runs after the
  // layout and before the paint, so the place is put back from there.
  let holding = true, applied = 0, scrolled = 0;
  const env = {
    window: { scrollY: 900, scrollBy: () => { scrolled++; } },
    performance: { now: () => 0 },
    requestAnimationFrame: () => 0,
    sectionSizeOn: () => true,
    captureScrollAnchor: () => null,
    dashboardPlaceHolding: () => holding,
    dashboardPlaceApply: () => { applied++; return true; },
  };
  const names = Object.keys(env);
  const correct = new Function(...names, `const SCROLL_STABILIZER_MIN_DELTA_PX = 1; let _ssAnchor = { el: { isConnected: true, getClientRects: () => [1], getBoundingClientRect: () => ({ top: 144 }) }, top: 100 }, _ssCaptureQueued = false, _ssSelfScroll = false, _ssResizeQuietUntil = 0, _ssOwedPx = 0; var _hashScrollPending = false;
    ${fnSrc('_ssQueueCapture')}\n${fnSrc('_ssSuppressed')}\n${fnSrc('_ssDrift')}\n${fnSrc('_ssCorrect')}\nfunction _ssCapture() {}
    return _ssCorrect;`)(...names.map(n => env[n]));
  correct();
  assert.strictEqual(applied, 1, 'the stored place is put back before the paint');
  assert.strictEqual(scrolled, 0, 'and the stabilizer does not add a correction of its own on top');
  holding = false;
  correct();
  assert.strictEqual(applied, 1, 'with no hold the place is not touched');
  assert.strictEqual(scrolled, 1, 'and the stabilizer corrects the 44px itself, as before');
});

// ---- sections with their own polls ---------------------------------------
test('Throughput, Cost and the review queue keep what they show while a starting hive answers with nothing or a part', () => {
  let warming = false;
  const api = new Function('hiveWarmingUp', `${between('const DASHBOARD_WARMUP_POLL_KEEP_RATIO', 'var SCROLL_SETTLE_DELAY_MS')}
    ${fnSrc('prtAnswerSize')}\n${fnSrc('costAnswerSize')}
    return { keep: dashboardWarmupKeepPoll, hold: dashboardWarmupHoldPoll, prt: prtAnswerSize, cost: costAnswerSize };`)(() => warming);
  // Pure rule.
  assert.strictEqual(api.keep(40, 0, true), true, 'an empty answer from a starting hive is not drawn over 40 rows');
  assert.strictEqual(api.keep(40, 19, true), true, 'nor is under half of them');
  assert.strictEqual(api.keep(40, 20, true), false, 'half or more is drawn');
  assert.strictEqual(api.keep(40, 0, false), false, 'a ready hive that answers empty is telling the truth');
  assert.strictEqual(api.keep(0, 0, true), false, 'nothing on screen: nothing to keep');
  assert.strictEqual(api.keep(undefined, 5, true), false);
  // Per poller: what was drawn is remembered; another selection is another list.
  assert.strictEqual(api.hold('pr-throughput:24::all', 30), false, 'the first answer is drawn');
  warming = true;
  assert.strictEqual(api.hold('pr-throughput:24::all', 0), true, 'the restart empties the answer: the cards stay');
  assert.strictEqual(api.hold('pr-throughput:24::all', 3), true, 'a tenth of the data: they still stay');
  assert.strictEqual(api.hold('pr-throughput:1::all', 0), false, 'the reader picked another window: that is drawn, whatever it holds');
  assert.strictEqual(api.hold('pr-throughput:24::all', 28), false, 'most of it is back: drawn');
  warming = false;
  assert.strictEqual(api.hold('pr-throughput:24::all', 0), false, 'the hive is up and the window really is empty: drawn');
  warming = true;
  assert.strictEqual(api.hold('pr-throughput:24::all', 0), false, 'an empty section has nothing to keep');
  // What each answer carries.
  assert.strictEqual(api.prt({ opened: 4, merged: 3, closed: 1 }), 8);
  assert.strictEqual(api.prt({}), 0);
  assert.strictEqual(api.prt(null), 0);
  assert.strictEqual(api.cost(null), 0);
  assert.strictEqual(api.cost({ gateways: [] }), 0, 'exactly the answer renderCost draws as the empty panel');
  assert.strictEqual(api.cost({ estimated: { by_model: [1, 2], by_agent: [1] }, gateways: [1] }), 4);
  assert.strictEqual(api.cost({ estimated: {} }), 1, 'an estimate with no rows is still not the empty panel');
});

test('each of the three pollers asks before it draws, and a held answer is not kept as the last one', async () => {
  let warming = false;
  const drawn = [];
  const answers = [];
  const env = {
    fetch: async () => ({ ok: true, json: async () => answers.shift() }),
    hiveWarmingUp: () => warming,
    renderPRThroughput: dto => { drawn.push(dto); },
    fetchEvidenceSummary() {}, fetchBuzzsawPanel() {},
  };
  const names = Object.keys(env);
  const api = new Function(...names, `let prtHours = 24, prtRepo = '', prtRole = 'all', prtLast = null; function prtSayCounts() {} function prtKeep() {}
    ${between('const DASHBOARD_WARMUP_POLL_KEEP_RATIO', 'var SCROLL_SETTLE_DELAY_MS')}
    ${fnSrc('prtAnswerSize')}\nasync ${fnSrc('fetchPRThroughput')}
    return { poll: fetchPRThroughput, last: () => prtLast };`)(...names.map(n => env[n]));
  const full = { opened: 20, merged: 15, closed: 5 }, part = { opened: 2, merged: 1, closed: 0 }, none = { opened: 0, merged: 0, closed: 0 };
  answers.push(full, none, part, full);
  await api.poll();
  warming = true;
  await api.poll();
  await api.poll();
  assert.deepStrictEqual(drawn, [full], 'the empty and the partial answer of a starting hive are not drawn');
  assert.strictEqual(api.last(), full, 'and a change of window redraws from the good one');
  warming = false;
  await api.poll();
  assert.strictEqual(drawn.length, 2);
  // Cost and the review queue use the same gate.
  assert.match(fnSrc('fetchCost'), /dashboardWarmupHoldPoll\('cost', costAnswerSize\(cost\)\)\) return;\s+renderCost\(cost\);/);
  assert.match(fnSrc('fetchReviewQueue'), /dashboardWarmupHoldPoll\('review-queue:' \+ offset, [^;]*\) return;\s+renderReviewQueue\(data\);/);
});

// ---- the view level before the first status frame ------------------------
test('before the first status frame the page stands at the last visit\'s level and view, not at level 1 beginner', () => {
  // Found live (hivecommons/hive#27779): after a reload the left menu's headings were hidden for about
  // 36 s. Until the first status frame the page knew neither the hive nor its level and applied level 1
  // and the beginner view, whoever was looking.
  const resolve = new Function(`${fnSrc('hiveExperienceHiveID')}\n${fnSrc('hiveExperienceClampLevel')}\n${fnSrc('hiveExperienceLevel')}\n${fnSrc('hiveExperienceResolveNow')}
    var window = {}; return hiveExperienceResolveNow;`)();
  const tiers = { 'hive-a': 'advanced' };
  const tierOf = id => tiers[id] || 'beginner';
  const remembered = { hiveId: 'hive-a', level: 6, tier: 'advanced' };
  // no frame yet: the last visit stands in, with the viewer's own stored view for that hive
  assert.deepStrictEqual(resolve({}, remembered, tierOf), { hiveID: 'hive-a', level: 6, tier: 'advanced', known: false });
  // a frame that names the hive and its level is the truth, and corrects it
  assert.deepStrictEqual(resolve({ hiveId: 'hive-a', acmmLevel: 4 }, remembered, tierOf), { hiveID: 'hive-a', level: 4, tier: 'advanced', known: true });
  assert.deepStrictEqual(resolve({ hiveId: 'hive-b', acmmLevel: 2 }, remembered, tierOf), { hiveID: 'hive-b', level: 2, tier: 'beginner', known: true });
  // a first visit has nothing to stand in: as before
  assert.deepStrictEqual(resolve({}, null, tierOf), { hiveID: '', level: 1, tier: 'beginner', known: false });

  // The boot script puts the same answer on the document before anything is drawn.
  const BOOT = between('// ── View level before the first paint', '// Restores the held menu style before first paint');
  const bootOn = stored => {
    const classes = [], attrs = {};
    const store = stored === undefined ? {} : { 'hive.dashboard.experienceLast': typeof stored === 'string' ? stored : JSON.stringify(stored) };
    new Function('window', 'document', `${PREFS_SRC}\n${BOOT}`)(
      { localStorage: { getItem: k => (k in store ? store[k] : null), setItem() {}, removeItem() {} } },
      { documentElement: { classList: { add: (...c) => classes.push(...c) }, setAttribute: (k, v) => { attrs[k] = v; } } });
    return { classes, attrs };
  };
  assert.deepStrictEqual(bootOn({ v: 1, hiveId: 'hive-a', level: 6, tier: 'advanced' }), { classes: ['xp-l6', 'xp-tier-advanced'], attrs: { 'data-xp-level': '6', 'data-xp-tier': 'advanced' } });
  for (const bad of [undefined, '{not json', { v: 2, level: 6, tier: 'advanced' }, { v: 1, level: 9, tier: 'advanced' }, { v: 1, level: 3, tier: 'wizard' }]) {
    assert.deepStrictEqual(bootOn(bad).classes, [], 'nothing usable stored: the document is left alone');
  }
  // It runs in the boot part of the page, after the preferences helper and before the sections.
  const at = name => html.indexOf(name);
  assert.ok(at('// ── Per-viewer dashboard preferences') < at('// ── View level before the first paint') && at('// ── View level before the first paint') < at('// ── Fixed-size dashboard sections: boot'));
});

// ---- a hive that is restarting -----------------------------------------
test('an answer from a hive that is still starting is never drawn over good rows', () => {
  const keep = new Function(`const STAGE_TRACKER_WARMING_KEEP_RATIO = ${/const STAGE_TRACKER_WARMING_KEEP_RATIO = ([\d.]+);/.exec(html)[1]};\n${fnSrc('stageTrackerKeepLastGood')}\nreturn stageTrackerKeepLastGood;`)();
  const rows = n => ({ items: Array.from({ length: n }, (_, i) => ({ number: i })) });
  assert.strictEqual(keep(rows(94), { status: 'initializing' }, false), true, 'initializing: the rows stay');
  assert.strictEqual(keep(rows(94), {}, true), true, 'no list at all: the rows stay');
  assert.strictEqual(keep(rows(94), rows(10), true), true, 'a tenth of the list while the hive says it is starting: the rows stay');
  assert.strictEqual(keep(rows(94), rows(80), true), false, 'most of the list: drawn');
  assert.strictEqual(keep(rows(94), rows(3), false), false, 'a short list from a hive that is up is the truth');
  assert.strictEqual(keep(rows(94), rows(0), false), false, 'so is an empty one');
  assert.strictEqual(keep(null, { status: 'initializing' }, true), false, 'nothing on screen: nothing to keep');
  assert.strictEqual(keep(rows(0), rows(0), true), false);
  const fetchSrc = fnSrc('fetchStageTracker');
  assert.ok(fetchSrc.indexOf('stageTrackerKeepLastGood(') < fetchSrc.indexOf('stageTrackerCacheSave(text)'), 'the cached payload a reload draws from is not overwritten by a starting hive either');
});

test('the hive says when it is starting: initializing, the restart refresh window, or a dropped stream', () => {
  const warming = new Function(`${fnSrc('dashboardFrameStillStarting')}\n${fnSrc('hiveWarmingState')}\nreturn hiveWarmingState;`)();
  assert.strictEqual(warming(false, false, { repos: [] }), false);
  assert.strictEqual(warming(true, false, null), true, '/api/status answered initializing');
  assert.strictEqual(warming(false, true, { repos: [] }), true, 'the event stream dropped');
  assert.strictEqual(warming(false, false, { restartRefresh: { restoredAt: '2026-12-28T10:00:00Z', reposScanned: 3, reposTotal: 16 } }), true, 'serving the snapshot restored from disk');
  assert.strictEqual(warming(false, false, { restartRefresh: null }), false);
  const looks = new Function(`${fnSrc('dashboardLooksLikeStatus')}\nreturn dashboardLooksLikeStatus;`)();
  assert.strictEqual(looks({}), false, 'an empty body is not a status frame: drawing it emptied every section');
  assert.strictEqual(looks({ statusSeq: 4, agents: [] }), true);
  assert.strictEqual(looks({ timestamp: '2026-12-28T10:00:00Z' }), true, 'an older spoke without a sequence');
  const render = fnSrc('render');
  assert.ok(render.includes('if (!dashboardLooksLikeStatus(data)) return;'));
  assert.ok(render.indexOf("data.status === 'initializing') { _hiveInitializing = true;") >= 0 && render.indexOf("data.status === 'initializing') return;") > 0, 'an initializing status is noted and not drawn');
});

// ---- the view pin inside the monitor's own box --------------------------
test('in its own box the monitor is corrected by scrolling the box, never the window', () => {
  const ROW = 80, BOX_TOP = 150, BOX_H = 700;
  const page = { rows: Array.from({ length: 40 }, (_, i) => 'o/r/issue#' + (i + 1)), boxScroll: 1000, winScrolls: [], now: 0 };
  const rect = (top, h) => ({ top, bottom: top + h, height: h });
  const rowTop = i => BOX_TOP + i * ROW - page.boxScroll;
  const node = i => ({ getAttribute: () => page.rows[i], classList: { contains: () => false }, getBoundingClientRect: () => rect(rowTop(i), ROW) });
  const boxEl = {
    get scrollTop() { return page.boxScroll; }, set scrollTop(v) { page.boxScroll = Math.max(0, v); },
    getBoundingClientRect: () => rect(BOX_TOP, BOX_H), querySelector: () => null,
  };
  const panel = {
    getClientRects: () => [1], contains: () => false, getBoundingClientRect: () => rect(rowTop(0), page.rows.length * ROW),
    querySelectorAll: () => page.rows.map((k, i) => node(i)),
    querySelector: sel => { const m = /data-ham-key="([^"]*)"/.exec(sel); const i = m ? page.rows.indexOf(m[1].replace(/\\(.)/g, '$1')) : -1; return i >= 0 ? node(i) : null; },
  };
  const env = {
    window: { innerHeight: 900, scrollY: 3000, scrollBy: o => { page.winScrolls.push(o.top); }, CSS: { escape: s => String(s).replace(/["\\#/]/g, '\\$&') } },
    document: { body: {}, activeElement: null, hidden: false, getElementById: id => (id === 'activity-monitor-panel' ? panel : null), documentElement: { classList: { toggle() {} } }, querySelectorAll: () => [] },
    getComputedStyle: () => ({ position: 'static' }),
    performance: { now: () => page.now },
    CSS: { escape: s => String(s).replace(/["\\#/]/g, '\\$&') },
    requestAnimationFrame: () => 0,
    sectionScrollerOf: () => boxEl,
    sectionReaderScrolling: () => false,
  };
  const names = Object.keys(env);
  const api = new Function(...names, `var _hashScrollPending = false; var _stageTrackerMenu = null;\n${PIN_SRC}\nreturn { capture: hamViewPinCapture, apply: hamViewPinApply, since: hamViewPinSince, pos: hamViewPinScrollPos };`)(...names.map(n => env[n]));
  const pin = api.capture();
  assert.ok(pin && pin.cands.length, 'rows inside the box are pinned');
  const lead = pin.cands[0].key;
  const before = rowTop(page.rows.indexOf(lead));
  assert.ok(before >= BOX_TOP && before < BOX_TOP + BOX_H, 'the anchor is a row shown inside the box');
  // three rows arrive above the reader
  page.rows.unshift('o/r/pr#901', 'o/r/pr#902', 'o/r/pr#903');
  api.apply();
  assert.strictEqual(rowTop(page.rows.indexOf(lead)), before, 'the row is where it was');
  assert.strictEqual(page.boxScroll, 1000 + 3 * ROW, 'by scrolling the box');
  assert.deepStrictEqual(page.winScrolls, [], 'the window is not touched');
  // the window moving (the reader scrolling the page) is not something for the pin to undo
  assert.strictEqual(api.since({ scrollY: 2000, pin: api.capture() }), 0);
  // the list is redrawn as a skeleton for a moment: the box is pulled to its top by the browser
  api.capture();
  const rows = page.rows; const at = page.boxScroll; const top0 = rowTop(rows.indexOf(lead));
  page.rows = []; page.boxScroll = 0;
  api.apply();
  page.rows = rows;
  api.apply();
  assert.strictEqual(page.boxScroll, at, 'the rows come back where they were, not at the top of the box');
  assert.strictEqual(rowTop(rows.indexOf(lead)), top0);
  // the list comes back with other rows only for one poll (the reader's rows all gone), then whole again
  api.capture();
  const at2 = page.boxScroll;
  page.rows = ['o/r/pr#1', 'o/r/pr#2', 'o/r/pr#3']; page.boxScroll = 0;
  api.apply();
  page.rows = rows;
  api.apply();
  assert.strictEqual(page.boxScroll, at2, 'rows that all left at once and came back are returned to');
});

// A refresh never moves the reader (hivecommons/hive#28434): the monitor's box
// with a page of rows and the pager under them, scrolled the way a browser does.
function monitorBox(count) {
  const ROW = 80, PAGER = 120, BOX_H = 700;
  const page = { top: 150, rows: Array.from({ length: count }, (_, i) => 'o/r/issue#' + (i + 1)), at: 0, now: 100000, readerAt: -1e9, tall: {} };
  const foot = { style: { marginBottom: '' } };
  const rowH = k => page.tall[k] || ROW;
  const height = () => page.rows.reduce((a, k) => a + rowH(k), 0) + PAGER + (parseInt(foot.style.marginBottom, 10) || 0);
  const end = () => Math.max(0, height() - BOX_H);
  const rect = (top, h) => ({ top, bottom: top + h, height: h });
  const rowTop = i => page.top + page.rows.slice(0, i).reduce((a, k) => a + rowH(k), 0) - page.at;
  const node = i => ({ getAttribute: () => page.rows[i], classList: { contains: c => c === 'ham-leaving' && page.leaving }, getBoundingClientRect: () => rect(rowTop(i), rowH(page.rows[i])) });
  const boxEl = {
    get scrollTop() { return page.at; }, set scrollTop(v) { page.at = Math.max(0, Math.min(end(), v)); },
    get scrollHeight() { return height(); }, clientHeight: BOX_H,
    getBoundingClientRect: () => rect(page.top, BOX_H), querySelector: () => null,
  };
  const panel = {
    getClientRects: () => [1], contains: () => false, getBoundingClientRect: () => rect(rowTop(0), height() - PAGER),
    querySelectorAll: () => page.rows.map((k, i) => node(i)),
    querySelector: sel => { const m = /data-ham-key="([^"]*)"/.exec(sel); const i = m && !page.leaving ? page.rows.indexOf(m[1].replace(/\\(.)/g, '$1')) : -1; return i >= 0 ? node(i) : null; },
  };
  const env = {
    window: { innerHeight: 900, scrollY: 0, scrollBy: () => assert.fail('the window was scrolled'), CSS: { escape: s => String(s).replace(/["\\#/]/g, '\\$&') } },
    document: { body: {}, activeElement: null, hidden: false, getElementById: id => (id === 'activity-monitor-panel' ? panel : id === 'activity-monitor-meta-foot' ? foot : null), documentElement: { classList: { toggle() {} } }, querySelectorAll: () => [] },
    getComputedStyle: () => ({ position: 'static' }),
    performance: { now: () => page.now },
    CSS: { escape: s => String(s).replace(/["\\#/]/g, '\\$&') },
    requestAnimationFrame: () => 0,
    setTimeout: fn => { page.timers.push(fn); return page.timers.length; },
    stageTrackerDraw: d => { page.drawn.push(d); },
    renderStageTracker: () => { page.drawn.push('again'); },
    sectionReaderScrolledAt: () => page.readerAt,
    sectionScrollerOf: () => boxEl,
    sectionFills: () => true, // one section on screen: positions are the screen's
    sectionReaderScrolling: () => page.now - page.readerAt < 1500,
  };
  page.timers = []; page.drawn = [];
  const originSrc = fnSrc('sectionOrigin');
  const names = Object.keys(env);
  const pin = new Function(...names, `var _hashScrollPending = false; var _stageTrackerMenu = null; var _stageTracker = null;\n${originSrc}\n${PIN_SRC}\nreturn { capture: hamViewPinCapture, apply: hamViewPinApply, kick: hamViewPinKick, begin: hamUpdateBegin, end: hamUpdateEnd, waits: hamUpdateWaits, take: hamUpdateTake,
    pageBegin: hamPageBegin, pageDrawn: hamPageDrawn, pageHold: hamPageHold, menu: m => { _stageTrackerMenu = m; } };`)(...names.map(n => env[n]));
  return {
    page, pin, foot, end, rowTop: key => rowTop(page.rows.indexOf(key)),
    lead: () => page.rows.find((k, i) => rowTop(i) >= page.top),
    read(to) { page.readerAt = page.now; boxEl.scrollTop = to; pin.capture(); page.now += 20000; },
    refresh(rows) { page.rows = rows; boxEl.scrollTop = page.at; pin.apply(); page.now += 5000; },
    // An update as renderStageTracker runs it: this page of `list` is dealt,
    // drawn and put back, in one task.
    update(list, size) {
      pin.pageBegin('list', 1);
      const at = pin.pageHold(list.map((k, i) => ({ page: Math.floor(i / size) + 1 })), list, 1);
      const rows = list.filter((k, i) => at[i].page === 1);
      const mark = pin.begin();
      page.rows = rows; boxEl.scrollTop = page.at; // the browser pulls the box back
      pin.end(mark);
      pin.pageDrawn('list', 1, rows.length === list.length, rows);
    },
    settle: () => pin.apply(),
    change: () => pin.kick(), // what every write to the page runs
  };
}

// hivecommons/hive#28759: at the end of a page the rows on screen and the end both stay.
const board = n => Array.from({ length: n }, (_, i) => 'o/r/issue#' + (i + 1));
function atEnd() {
  const m = monitorBox(50), all = board(140);
  m.pin.pageDrawn('list', 1, false, m.page.rows);
  m.read(1e9);
  assert.strictEqual(m.page.at, m.end());
  const lead = m.lead();
  return { m, all, lead, off: m.rowTop(lead) };
}

test('at the end of the page, rows that leave, arrive or change places above move neither the rows on screen nor the end', () => {
  const { m, all, lead, off } = atEnd();
  const still = (list, why) => {
    m.update(list, 50); m.page.now += 5000;
    assert.strictEqual(m.rowTop(lead), off, why + ': the first row on screen');
    assert.strictEqual(m.page.at, m.end(), why + ': the end');
  };
  let list = all.slice(10);
  still(list, 'ten rows left above');
  list = ['o/r/pr#1', 'o/r/pr#2', 'o/r/pr#3'].concat(list);
  still(list, 'three arrived above');
  list = list.slice(5, 20).reverse().concat(list.slice(0, 5), list.slice(20));
  still(list, 'twenty changed places above');
  still(list.filter((k, i) => i % 7 || i > 25), 'some more left');
});

test('a row above that gets taller does not move the rows on screen', () => {
  const { m, all, lead, off } = atEnd();
  m.page.tall['o/r/issue#4'] = 116;
  m.update(all, 50);
  assert.strictEqual(m.rowTop(lead), off);
});

test('the first row on screen leaves: the next one that is left stays where it was', () => {
  const m = monitorBox(50);
  m.read(1250);
  const lead = m.lead(), next = m.page.rows[m.page.rows.indexOf(lead) + 1], off = m.rowTop(next);
  m.update(m.page.rows.filter(k => k !== lead), 50);
  assert.strictEqual(m.rowTop(next), off);
});

test('a list that gets too short to hold the rows gets blank room, not a jump, and gives it back', () => {
  const m = monitorBox(20);
  m.read(1e9);
  const lead = m.lead(), off = m.rowTop(lead), rows = m.page.rows;
  m.update(rows.slice(0, 18), 50); // the last two left, on screen
  assert.strictEqual(m.rowTop(lead), off);
  assert.strictEqual(m.foot.style.marginBottom, '160px');
  m.update(rows, 50);
  assert.strictEqual(m.rowTop(lead), off);
  m.read(400);
  m.update(rows.slice(0, 19), 50);
  assert.strictEqual(m.foot.style.marginBottom, '', 'away from the end there is none');
});

test('right after a wheel turn too: a box the browser pulled back during a draw is put back', () => {
  const m = monitorBox(20);
  m.read(1e9);
  const lead = m.lead(), off = m.rowTop(lead);
  m.page.readerAt = m.page.now - 300;
  m.update(m.page.rows.slice(0, 18), 50);
  assert.strictEqual(m.rowTop(lead), off);
});

test('while the reader is scrolling no update is drawn and nothing is scrolled; the newest one is drawn after', () => {
  const m = monitorBox(50);
  m.read(1250);
  m.page.readerAt = m.page.now;
  assert.strictEqual(m.pin.waits({ n: 1 }, false, false), true);
  assert.strictEqual(m.pin.waits({ n: 2 }, false, false), true);
  assert.strictEqual(m.pin.waits(undefined, true, false), true, 'a redraw without new data waits as well');
  const at = m.page.at;
  m.page.rows = m.page.rows.slice(3); m.settle();
  assert.strictEqual(m.page.at, at, 'whatever else changes, their scrolling is not written over');
  m.page.timers.shift()();
  assert.deepStrictEqual(m.page.drawn, [], 'still scrolling');
  m.page.now += 250;
  m.page.timers.shift()();
  assert.deepStrictEqual(m.page.drawn, [{ n: 2 }]);
  assert.strictEqual(m.pin.waits({ n: 3 }, false, true), false, 'what the reader asks for is drawn at once');
  assert.deepStrictEqual(m.pin.take(undefined, true), { n: 2 }, 'and draws what was waiting');
});

test('an open row menu keeps an update waiting, not the answer to a click, and not for good', () => {
  const m = monitorBox(50);
  m.read(1250);
  m.pin.menu({ items: [{}, {}] });
  assert.strictEqual(m.pin.waits(undefined, false, false), false);
  assert.strictEqual(m.pin.waits({ n: 1 }, false, false), true);
  assert.strictEqual(m.pin.waits(undefined, false, false), false, 'a click is answered');
  assert.strictEqual(m.pin.take(undefined, false), undefined, 'with the rows as they are');
  m.pin.menu(null);
  assert.deepStrictEqual(m.pin.take(undefined, false), { n: 1 }, 'and the update that waited is not lost');
  m.pin.menu({ items: [{}, {}] });
  assert.strictEqual(m.pin.waits({ n: 1 }, false, false), true);
  m.page.now += 31000;
  assert.strictEqual(m.pin.waits({ n: 2 }, false, false), false);
});

test('which rows a page holds: dealt as always away from its edges, held at them', () => {
  const { pin } = monitorBox(1), keys = board(30);
  const deal = list => list.map((k, i) => ({ page: Math.floor(i / 10) + 1 }));
  const on = (list, hold, page) => { const at = pin.pageHold(deal(list), list, page, hold); return list.filter((k, i) => at[i].page === page); };
  const near = (page, over) => Object.assign({ page, last: false, keys: keys.slice(page * 10 - 10, page * 10), lead: keys[page * 10 - 4], shown: keys.slice(page * 10 - 4, page * 10), nearStart: false, nearEnd: true }, over);
  assert.deepStrictEqual(on(keys.slice(3), near(1), 1), keys.slice(3, 10), 'three left above: no others are brought in below the reader');
  assert.deepStrictEqual(on(['x', 'y'].concat(keys), near(1), 1), ['x', 'y'].concat(keys.slice(0, 10)), 'two arrived above: none is pushed out');
  assert.deepStrictEqual(on(keys.slice(3), near(1, { nearEnd: false }), 1), keys.slice(3, 13), 'the end is far below: dealt as always');
  assert.deepStrictEqual(on(keys.filter(k => k !== keys[8]), near(1), 1), keys.slice(0, 11).filter(k => k !== keys[8]), 'one left on screen: the next one takes the free place');
  const top = near(2, { lead: keys[10], shown: keys.slice(10, 15), nearStart: true, nearEnd: false });
  assert.deepStrictEqual(on(keys.slice(2), top, 2)[0], keys[10], 'the start of page 2 stays when rows leave page 1');
  assert.deepStrictEqual(on(['x'].concat(keys), top, 2)[0], keys[10], 'and when one arrives there');
  assert.deepStrictEqual(on(keys.slice(20), near(1), 1), keys.slice(20), 'none of the rows on screen is left: dealt as always');
  assert.deepStrictEqual(on(keys.slice(2), near(3, { last: true, nearEnd: true }), 3), keys.slice(22), 'nothing is held back on the last page');
});

test('a reader at the top of the list stays at the top when rows arrive first', () => {
  const m = monitorBox(50);
  m.read(0);
  m.refresh(['o/r/pr#1', 'o/r/pr#2', 'o/r/pr#3'].concat(m.page.rows));
  assert.strictEqual(m.page.at, 0);
});

test('one short answer does not leave a reader in the middle of the list at its top', () => {
  const m = monitorBox(50);
  m.read(1250);
  const lead = m.lead(), at = m.rowTop(lead), rows = m.page.rows;
  // only the first row on screen is still there; it would be held near the top of a short list
  m.refresh(rows.slice(0, rows.indexOf(lead) + 1));
  m.settle();
  m.refresh(rows);
  assert.strictEqual(m.rowTop(lead), at, 'the row they were reading is where it was');
  assert.strictEqual(m.page.at, 1250);
});

test('rows that all leave at once and come back in one write are back where they were', () => {
  const m = monitorBox(50);
  m.read(1250);
  const lead = m.lead(), at = m.rowTop(lead), rows = m.page.rows;
  m.page.leaving = true; m.change(); // collapsing, still in the page
  m.page.rows = []; m.page.at = 0; m.page.leaving = false; m.change();
  m.page.rows = rows; m.change();
  assert.strictEqual(m.rowTop(lead), at);
  assert.strictEqual(m.page.at, 1250);
});

test('a notice that pushes the box down does not move the rows on screen', () => {
  const m = monitorBox(50);
  m.read(1250);
  const lead = m.lead(), at = m.rowTop(lead);
  m.page.top += 64;
  m.settle();
  assert.strictEqual(m.rowTop(lead), at, 'the box is scrolled by the height of the notice');
  m.page.top -= 64;
  m.settle();
  assert.strictEqual(m.rowTop(lead), at);
  assert.strictEqual(m.page.at, 1250);
});

// ---- a long-lived tab ----------------------------------------------------
test('the sidebar agent tree adds its own drag listeners once, not on every redraw', () => {
  // Measured in a 53-minute soak: the page's listener count grew by about 24 a minute, two per
  // roster poll, all on #oc-agent-tree (the element outlives the rows redrawn inside it).
  const src = fnSrc('_sidebarAttachDragHandlers');
  const guard = src.indexOf("if (tree.dataset.dragListeners === '1') return;");
  assert.ok(guard >= 0, 'the once-only guard is gone');
  assert.ok(guard < src.indexOf("tree.addEventListener('dragover'") && guard < src.indexOf("tree.addEventListener('drop'"), 'the tree listeners are added before the guard');
  // the rows' own listeners die with the rows, so they are still attached on every redraw
  assert.ok(src.indexOf("handle.addEventListener('dragstart'") < guard);
});
