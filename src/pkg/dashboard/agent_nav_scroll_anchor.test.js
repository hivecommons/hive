// Agent navigation vs. scroll anchoring (#24050 follow-up).
//
// ocScrollToAgentDetail() used to pass no anchor to ocSettleScroll(), so while
// the navigation was settling captureScrollAnchor() pinned whichever section
// (or #24050 keyed tracker row) happened to sit under the viewport. A render
// that landed during the hold then fed that stale anchor to
// restoreScrollAnchor(), which measured the in-flight scroll as anchor drift
// and scrolled back by the delta. On Safari — no native scroll anchoring —
// that reverse move is visible as the dashboard jumping upward when an agent
// in the left menu is clicked. Chrome's native anchoring masks it.
//
// The settle loop already recomputes the target's document Y each frame, so it
// must be the only writer while it holds; row anchoring must still restore on
// in-section refreshes, which never hold a navigation.
//
// Every assertion below fails on the pre-fix source (restore had no settle
// guard; the agent detail was not handed to the settle helper).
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
    else if (src[i] === '}') {
      depth--;
      if (depth === 0) return src.slice(start, i + 1);
    }
  }
  throw new Error('unbalanced braces extracting ' + name);
}

function rect(top, height) {
  return { top, height, bottom: top + height, left: 0, right: 0, width: 100 };
}

function el(id, top, height) {
  const r = { top, height };
  return {
    id,
    isConnected: true,
    _rect: rect(r.top, r.height),
    getClientRects() { return [this._rect]; },
    getBoundingClientRect() { return this._rect; },
    querySelectorAll() { return []; },
    querySelector() { return null; },
    moveTo(t) { this._rect = rect(t, r.height); },
  };
}

function harness(opts) {
  opts = opts || {};
  const detail = el('oc-agent-detail', opts.detailTop == null ? 400 : opts.detailTop, 800);
  const section = el('agents-section', -1000, 5000);
  section.querySelectorAll = (sel) => (sel === '.agent-card[data-agent]' ? [] : sel === '.ham-row[data-ham-key]' ? (opts.rows || []) : []);
  section.querySelector = (sel) => {
    if (opts.rows) {
      const m = /\.ham-row\[data-ham-key="(.*)"\]/.exec(sel);
      if (m) return opts.rows.find((r) => r._key === m[1]) || null;
    }
    return null;
  };
  const scrollByCalls = [];
  const listeners = {};
  let rafs = [];
  const ctx = vm.createContext({
    window: {
      scrollY: opts.scrollY == null ? 0 : opts.scrollY,
      innerHeight: 800,
      scrollBy(x, y) { scrollByCalls.push([x, y]); ctx.window.scrollY += y; },
      scrollTo() {},
      addEventListener(t, fn) { listeners[t] = fn; },
      removeEventListener(t, fn) { if (listeners[t] === fn) delete listeners[t]; },
    },
    document: {
      documentElement: { scrollHeight: 20000 },
      body: { scrollHeight: 20000 },
      getElementById(id) { return id === 'oc-agent-detail' ? detail : null; },
      querySelectorAll(sel) { return sel === '[data-dashboard-section]' ? [section] : []; },
    },
    CSS: { escape: (s) => String(s) },
    performance: { now: () => 0 },
    requestAnimationFrame(fn) { rafs.push(fn); },
  });
  const names = ['ocMaxScrollY', 'ocSettleScroll', 'ocScrollSettleActive', 'captureScrollAnchor', 'restoreScrollAnchor'];
  const prelude = 'let _ocScrollSettleCancel = null;\nlet _ocNavAnchorEl = null;\n' +
    'const OC_SCROLL_SETTLE_MS = 700;\nconst OC_SCROLL_TOLERANCE_PX = 4;\nconst OC_SCROLL_CANCEL_EVENTS = ["wheel","touchstart","mousedown","keydown"];\n';
  vm.runInContext(
    prelude +
      extract(read('agent-detail.js'), 'ocMaxScrollY') + '\n' +
      extract(read('agent-detail.js'), 'ocSettleScroll') + '\n' +
      extract(read('agent-detail.js'), 'ocScrollSettleActive') + '\n' +
      extract(read('refresh.js'), 'captureScrollAnchor') + '\n' +
      extract(read('refresh.js'), 'restoreScrollAnchor') + '\n' +
      'this.fns = { ocMaxScrollY, ocSettleScroll, ocScrollSettleActive, captureScrollAnchor, restoreScrollAnchor };' +
      'this.holdAnchor = (v) => { _ocNavAnchorEl = v; }; this.holdCancel = (v) => { _ocScrollSettleCancel = v; };',
    ctx
  );
  return { ctx, fns: ctx.fns, section, detail, scrollByCalls, listeners, holdCancel: ctx.holdCancel, runRafs() { const q = rafs; rafs = []; q.forEach((fn) => fn()); } };
}

test('a navigation hold suppresses anchor restores (pre-fix: reverses the in-flight scroll)', () => {
  const h = harness({ scrollY: 1000, detailTop: 12000 });
  const anchor = h.fns.captureScrollAnchor();
  assert.equal(anchor.top, -1000, 'anchor captured the topmost section before the click');

  // The click starts the settle hold; the smooth scroll has progressed to 2000.
  h.fns.ocSettleScroll(() => 12000, () => {}, 700, h.detail);
  h.ctx.window.scrollY = 2000;
  h.section.moveTo(-2000);

  h.fns.restoreScrollAnchor(anchor);
  assert.deepEqual(h.scrollByCalls, [], 'a render-time restore must not fight the settle loop');
});

test('the navigation target is the settle anchor, so capture pins it (pre-fix: detail passed as null)', () => {
  const h = harness({ scrollY: 1000, detailTop: 12000 });
  h.fns.ocSettleScroll(() => h.detail.getBoundingClientRect().top, () => {}, 700, h.detail);
  h.detail.moveTo(64);
  h.ctx.window.scrollY = 11936;
  const anchor = h.fns.captureScrollAnchor();
  assert.equal(anchor.el, h.detail, 'captureScrollAnchor must pin the agent detail during the hold');
  assert.equal(anchor.top, 64, 'the detail records its own viewport offset');
});

test('the settle helper exposes an active-hold predicate', () => {
  const h = harness({});
  assert.equal(h.fns.ocScrollSettleActive(), false, 'no hold before navigation');
  h.fns.ocSettleScroll(() => 500, () => {}, 700, null);
  assert.equal(h.fns.ocScrollSettleActive(), true, 'hold is active while settling');
});

test('an in-section refresh still restores against the #24050 keyed row', () => {
  const rows = [{ _key: 'repo/a/issue#1', _rect: rect(-50, 100), isConnected: true, getAttribute(n) { return n === 'data-ham-key' ? this._key : null; }, getClientRects() { return [this._rect]; }, getBoundingClientRect() { return this._rect; }, moveTo(t) { this._rect = rect(t, 100); } }];
  const h = harness({ scrollY: 5000, rows });
  h.ctx.window.scrollY = 5000;
  const anchor = h.fns.captureScrollAnchor();
  assert.equal(anchor.rowKey, 'repo/a/issue#1', 'row anchor captured');
  rows[0].moveTo(150); // content above grew by 200px
  h.fns.restoreScrollAnchor(anchor);
  assert.deepEqual(h.scrollByCalls, [[0, 200]], 'row anchoring preserved when no navigation is in flight');
});

test('restores resume after the navigation hold ends', () => {
  const h = harness({ scrollY: 1000 });
  const anchor = h.fns.captureScrollAnchor();
  h.fns.ocSettleScroll(() => 12000, () => {}, 700, h.detail);
  h.section.moveTo(-2000);
  h.fns.restoreScrollAnchor(anchor);
  assert.deepEqual(h.scrollByCalls, [], 'suppressed while settling');
  h.holdCancel(null); // deadline / user input ended the hold
  h.fns.restoreScrollAnchor(anchor);
  assert.deepEqual(h.scrollByCalls, [[0, -1000]], 'restores work again once the hold is released');
});

test('ocScrollToAgentDetail hands the detail to the settle helper', () => {
  const agent = read('agent-detail.js');
  const fn = extract(agent, 'ocScrollToAgentDetail');
  assert.match(fn, /ocSettleScroll\(targetY,[\s\S]*OC_SCROLL_SETTLE_MS,\s*detail\)/,
    'agent navigation must pass the detail element as the settle anchor');
});
