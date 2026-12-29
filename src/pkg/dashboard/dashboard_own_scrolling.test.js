// Nothing the page does by itself changes the page's or a section's scroll
// position (hivecommons/hive#27798). Four measured ways it did:
//   - the Inbox (and the Knowledge facts, the same rows) replaced every row
//     on a selection or a timed refresh, and a row that skips drawing while
//     off screen stands at an 80px placeholder until drawn: the list got
//     shorter for a moment, the browser pulled the position, and nothing
//     put it back. Unchanged rows now keep their node
//     (static-src/js/list-rows-keep.js).
//   - a click in the left menu scrolled the page to the section but left the
//     section's own scroll where the last visit had it. The navigation now
//     starts the section's box at its top (static-src/js/agent-detail.js).
//   - a tracker update that comes with a toast redrew part of the page and
//     the browser dropped the page's scroll position (WebKit resets it to
//     0); with the fixed-size section boxes in place no drift was ever
//     measured, so nothing put it back. Both the render-time restore
//     (static-src/js/refresh.js) and the scroll stabilizer
//     (static-src/js/scroll-stabilizer.js) put it back now.
// The Activity Monitor's own three fixes (a change on screen is not scrolled
// away, a size change with no DOM write is corrected, a reader's scrollbar
// drag is never undone) are covered by stage_tracker_view_pin.test.js.
// Run: node --test src/pkg/dashboard/dashboard_own_scrolling.test.js
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const SRC = process.env.HIVE_STATIC_SRC || path.join(__dirname, 'static-src/js');
const read = (f) => fs.readFileSync(path.join(SRC, f), 'utf8');

function extract(src, name) {
  const start = src.indexOf('function ' + name + '(');
  assert.ok(start >= 0, 'function ' + name + ' not found');
  let depth = 0;
  for (let i = src.indexOf('{', start); i < src.length; i++) {
    if (src[i] === '{') depth++;
    else if (src[i] === '}' && --depth === 0) return src.slice(start, i + 1);
  }
  throw new Error('unbalanced braces extracting ' + name);
}
function loadFns(file, names, globals, prelude) {
  const src = read(file);
  const ctx = vm.createContext(Object.assign({}, globals));
  vm.runInContext(
    (prelude || '') + names.map((n) => extract(src, n)).join('\n') +
      '\nthis.fns = {' + names.map((n) => n + ': ' + n).join(', ') + '};',
    ctx
  );
  return { ctx, fns: ctx.fns };
}

// ── The Inbox and the Knowledge facts keep the rows a re-render did not change ──
// A stand-in row: its outerHTML is the html a render would paint, and its
// height is what content-visibility would realize it at.
function makeRow(key, html, height) {
  const props = {};
  return {
    _key: key,
    _html: html,
    _height: height == null ? 160 : height,
    style: { setProperty(k, v) { props[k] = v; }, _props: props },
    classList: { contains: () => key !== 'heading' },
    getAttribute(n) { return n === 'data-inbox-key' ? this._key : null; },
    querySelectorAll() { return [this]; },
    getBoundingClientRect() { return { height: this._height }; },
    get outerHTML() { return this._html; },
  };
}
function makeListPanel(children) {
  const list = {
    _children: children.slice(),
    get children() { return this._children; },
    replaceChild(old, fresh) {
      const i = this._children.indexOf(fresh);
      assert.ok(i >= 0, 'replaceChild: the fresh child is in the list');
      this._children[i] = old;
    },
  };
  const panel = {
    _list: list,
    querySelector(sel) { return sel.indexOf('kb-fact-list') >= 0 || sel.indexOf('#kb-fact-list') >= 0 ? this._list : null; },
    matches() { return false; },
    querySelectorAll() { return []; },
  };
  list._panel = panel;
  return panel;
}
const inboxKeyOf = (n) => (n && n.getAttribute && n.getAttribute('data-inbox-key')) || null;

test('a re-render keeps the node of every row whose html did not change, with its height', () => {
  const { fns } = loadFns('list-rows-keep.js', ['listRowHtmlNormalized', 'listRowSameHtml', 'listRowRememberSizes', 'listKeepRowsList', 'listKeepRowsPaint'], {});
  const r1 = makeRow('plaud/a', '<div class="kb-fact-item inbox-item" data-inbox-key="plaud/a">A</div>', 173);
  const r2 = makeRow('plaud/b', '<div class="kb-fact-item inbox-item" data-inbox-key="plaud/b">B</div>', 197);
  const r3 = makeRow('plaud/c', '<div class="kb-fact-item inbox-item" data-inbox-key="plaud/c">C</div>', 153);
  const panel = makeListPanel([r1, r2, r3]);
  // the poll re-renders: r2 changed (a pill), r1 and r3 did not
  const n1 = makeRow('plaud/a', r1._html, 80);
  const n2 = makeRow('plaud/b', '<div class="kb-fact-item inbox-item" data-inbox-key="plaud/b">B changed</div>', 80);
  const n3 = makeRow('plaud/c', r3._html, 80);
  const painted = [];
  fns.listKeepRowsPaint(panel, '.kb-fact-list.inbox-list', inboxKeyOf, function() {
    painted.push(1);
    panel._list._children = [n1, n2, n3];
  });
  assert.strictEqual(painted.length, 1, 'the paint ran');
  const kids = panel._list._children;
  assert.strictEqual(kids[0], r1, 'the unchanged row kept its node');
  assert.strictEqual(kids[2], r3, 'and so did the other one');
  assert.strictEqual(kids[1], n2, 'the changed row is the fresh node');
  assert.strictEqual(r1.style._props['contain-intrinsic-size'], 'auto 173px', 'the kept row carries its drawn height, not the sheet\'s 80px placeholder');
  assert.strictEqual(r3.style._props['contain-intrinsic-size'], 'auto 153px', 'the other kept row too');
});

test('a row whose html only gained the remembered-size style is still the same row', () => {
  const { fns } = loadFns('list-rows-keep.js', ['listRowHtmlNormalized', 'listRowSameHtml'], {});
  const a = makeRow('plaud/a', '<div class="kb-fact-item" data-inbox-key="plaud/a">A</div>');
  // a height remembered on a previous render is an inline style, not content
  a._html = '<div class="kb-fact-item" data-inbox-key="plaud/a" style="contain-intrinsic-size: auto 173px">A</div>';
  const b = makeRow('plaud/a', '<div class="kb-fact-item" data-inbox-key="plaud/a">A</div>');
  assert.equal(fns.listRowSameHtml(a, b), true, 'the style the helper itself wrote does not make the row look changed');
  const c = makeRow('plaud/a', '<div class="kb-fact-item" data-inbox-key="plaud/a">A new pill</div>');
  assert.equal(fns.listRowSameHtml(a, c), false, 'a real change is a change');
});

test('the Inbox and the Knowledge facts paint their rows through the keeper', () => {
  assert.match(read('inbox.js'), /listKeepRowsPaint\(panel, '\.kb-fact-list\.inbox-list', inboxListChildKey/, 'renderInbox no longer keeps unchanged rows');
  assert.match(read('knowledge.js'), /listKeepRowsPaint\(el, '#kb-fact-list', kbFactChildKey/, 'renderKnowledgeFacts no longer keeps unchanged facts');
});

// ── One click in the left menu shows the section from its top ──
test('a navigation to a section starts the section\'s own box at its top', () => {
  const scrolled = [];
  const intended = [];
  const section = {
    id: 'activity-monitor-section',
    scrollTop: 640,
    classList: { remove() {}, add() {} },
    getBoundingClientRect: () => ({ top: 120, height: 700 }),
    scrollIntoView: () => scrolled.push('section'),
  };
  Object.defineProperty(section, 'offsetWidth', { get: () => 100 });
  const globals = {
    document: { getElementById: (id) => (id === 'activity-monitor-section' ? section : null), documentElement: { scrollHeight: 20000 }, body: { scrollHeight: 20000 } },
    window: { scrollY: 900, innerHeight: 900, scrollBy: () => {}, scrollTo: () => {}, addEventListener() {}, removeEventListener() {} },
    performance: { now: () => 0 },
    requestAnimationFrame: () => 0,
    sectionScrollerOf: (el) => (el === section ? section : null),
    sectionScrollIntended: () => intended.push(1),
  };
  const prelude = 'let _ocScrollSettleCancel = null;\nlet _ocNavAnchorEl = null;\n' +
    'const OC_SCROLL_SETTLE_MS = 700;\nconst OC_NAV_SETTLE_MS = 2500;\nconst OC_SCROLL_TOLERANCE_PX = 4;\n' +
    'const OC_SCROLL_CANCEL_EVENTS = ["wheel","touchstart","mousedown","keydown"];\n';
  const loaded = loadFns('agent-detail.js', ['ocMaxScrollY', 'ocSettleScroll', 'ocScrollSectionIntoView', 'ocSectionScrollToTop'], globals, prelude);
  const fns = loaded.fns;
  fns.ocScrollSectionIntoView('activity-monitor-section');
  assert.strictEqual(section.scrollTop, 0, 'the section\'s own scroll was left where the last visit had it');
  assert.strictEqual(intended.length, 1, 'the reset is marked as a scroll the page asked for, so the section\'s anchor is dropped, not put back');
  assert.ok(scrolled.length, 'the page still scrolls to the section');
  // a navigation that names its own target inside the section keeps the scroll
  section.scrollTop = 640;
  fns.ocScrollSectionIntoView('activity-monitor-section', true);
  assert.strictEqual(section.scrollTop, 640, 'a deep link\'s section keeps its scroll for the target\'s own focus code');
  // a section that is not a box of its own (collapsed, sizing off) is not touched
  loaded.ctx.sectionScrollerOf = () => null;
  section.scrollTop = 640;
  fns.ocScrollSectionIntoView('activity-monitor-section');
  assert.strictEqual(section.scrollTop, 640, 'nothing to reset when the section scrolls with the page');
});

test('a hash deep link keeps the section\'s scroll, a plain section hash does not', () => {
  const src = read('shimmy-handlers.js');
  const at = src.indexOf("window.addEventListener('hashchange'");
  assert.ok(at >= 0, 'hashchange handler not found');
  const handler = src.slice(at, src.indexOf('});', at));
  assert.match(handler, /ocNavigate\(section, false, .*indexOf\('\?'\)/, 'a deep link with a query is not told to reset the section');
});

// ── The browser dropping the page's position is put back ──
test('a re-render that leaves the window somewhere else is put back when the anchor\'s box did not move', () => {
  const scrolls = [];
  const sectionEl = { isConnected: true, getClientRects: () => [1], getBoundingClientRect: () => ({ top: 120 }) };
  let intended = false;
  const globals = {
    document: { querySelectorAll: () => [], getElementById: () => null },
    window: { scrollY: 0, innerHeight: 900, scrollBy: (x, d) => { scrolls.push(['by', d]); }, scrollTo: (x, y) => { scrolls.push(['to', y]); } },
    CSS: { escape: (s) => String(s) },
    performance: { now: () => 0 },
    sectionSizeOn: () => true,
    sectionAnchorApply: () => 0,
    hamViewPinActive: () => false,
    sectionScrollIntendedActive: () => intended,
  };
  const { fns } = loadFns('refresh.js', ['restoreScrollAnchor'], globals);
  // the anchor's section box is exactly where it was; the window is at 0
  const anchor = { el: sectionEl, top: 120, scrollY: 1418, cardKey: '', rowKey: '', block: null };
  fns.restoreScrollAnchor(anchor);
  assert.deepStrictEqual(scrolls, [['to', 1418]], 'the window is put back where the reader was');
  // a scroll the render asked for on the reader's behalf stands
  scrolls.length = 0;
  intended = true;
  globals.window.scrollY = 0;
  fns.restoreScrollAnchor(anchor);
  assert.deepStrictEqual(scrolls, [], 'a deep link\'s focus scroll is not undone');
});

test('the scroll stabilizer puts back a jump onto the top that no input explains', () => {
  const writes = [];
  let now = 1000;
  const sectionEl = { isConnected: true, getClientRects: () => [1], getBoundingClientRect: () => ({ top: 120 }) };
  const page = { y: 1418 };
  const globals = {
    window: {
      get scrollY() { return page.y; },
      scrollTo: (o) => { writes.push(o.top); page.y = o.top; },
      scrollBy: () => {},
      innerHeight: 900,
    },
    document: { documentElement: {}, body: {} },
    performance: { now: () => now },
    requestAnimationFrame: () => 0,
    sectionScrollIntendedActive: () => false,
    hamReloadPlacePending: () => false,
    captureScrollAnchor: () => null,
  };
  const prelude = 'const SCROLL_STABILIZER_MIN_DELTA_PX = 1;\n' +
    'const SCROLL_STABILIZER_FORCED_TOP_MIN_PX = 120;\nconst SCROLL_STABILIZER_FORCED_QUIET_MS = 150;\n' +
    'let _ssAnchor = { el: sectionEl, top: 120, scrollY: 1418 };\n' +
    'let _ssCaptureQueued = false;\nlet _ssSelfScroll = false;\nlet _ssResizeQuietUntil = 0;\nlet _ssOwedPx = 0;\n' +
    'let _ssLastScrollY = 0;\nlet _ssLastScrollAt = -Infinity;\nlet _ssLastInputAt = -Infinity;\n' +
    'var _hashScrollPending = false;\nvar _ocScrollSettleCancel = null;\nfunction _ssCapture() {}\n';
  const ctx = vm.createContext(Object.assign({}, globals, { sectionEl }));
  vm.runInContext(prelude +
    extract(read('scroll-stabilizer.js'), '_ssSuppressed') + '\n' +
    extract(read('scroll-stabilizer.js'), '_ssQueueCapture') + '\n' +
    extract(read('scroll-stabilizer.js'), 'scrollStabilizerOnScroll') + '\n' +
    'this.api = { onScroll: scrollStabilizerOnScroll, noteInput: () => { _ssLastInputAt = performance.now(); } };', ctx);
  const api = ctx.api;
  // the reader scrolled to their place a while ago
  api.onScroll();
  now = 5000;
  // a redraw resets the window to 0 (WebKit): no wheel, no touch, no key
  page.y = 0;
  api.onScroll();
  assert.deepStrictEqual(writes, [1418], 'the reader is put back where they were');
  assert.strictEqual(page.y, 1418);
  // the reader reaching the top by their own means is left alone: a wheel
  // just now, or a scrollbar drag passing through the positions before 0
  writes.length = 0;
  page.y = 30; api.onScroll();   // the drag's last steps are small
  page.y = 0; api.onScroll();
  assert.deepStrictEqual(writes, [], 'a scrollbar drag onto the top is the reader\'s, not a reset');
  writes.length = 0;
  now = 9000;
  page.y = 1418; api.onScroll();
  now = 12000;
  api.noteInput();               // a wheel, a touch or a key just now
  page.y = 0;
  api.onScroll();
  assert.deepStrictEqual(writes, [], 'the reader driving to the top (Home, a fling) is not fought');
});

test('the stabilizer notes the reader\'s scroll-driving inputs when it wires its listeners', () => {
  const src = read('scroll-stabilizer.js');
  const at = src.indexOf("window.addEventListener('scroll', scrollStabilizerOnScroll");
  assert.ok(at >= 0, 'the stabilizer no longer has a named scroll handler');
  assert.match(src.slice(at, at + 400), /\['wheel', 'touchstart', 'touchmove', 'keydown'\]/, 'the inputs that reach the top are noted');
});
