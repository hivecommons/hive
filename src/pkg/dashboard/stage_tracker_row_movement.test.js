// Row movement on the Hive activity monitor: a row that ARRIVES in the list
// flashes once and settles; a row that LEAVES (merged, closed, filtered out
// of the board) is marked and held in place before it drops, so the next poll
// never reflows the list silently. Only set membership counts — a row that
// merely re-sorts has not arrived or left — and the first render or a view
// change (filter, sort, page, grouping) animates nothing. The helpers are
// lifted out of static/index.html so this runs against the shipped source.
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const html = fs.readFileSync(path.join(__dirname, 'static', 'index.html'), 'utf8');

// Lift a top-level `function name(...) { ... }` by brace matching.
function lift(name) {
  const at = html.indexOf('function ' + name + '(');
  assert.ok(at >= 0, 'index.html does not define ' + name + '()');
  let depth = 0, started = false;
  for (let i = html.indexOf('{', at); i < html.length; i++) {
    if (html[i] === '{') { depth++; started = true; }
    else if (html[i] === '}') { depth--; if (started && depth === 0) return html.slice(at, i + 1); }
  }
  throw new Error('unbalanced braces extracting ' + name);
}

function pickConst(name) {
  const m = html.match(new RegExp('const ' + name + ' = [^;]+;'));
  assert.ok(m, 'index.html does not define ' + name);
  return m[0];
}

const FN_NAMES = [
  'stageTrackerAfter', 'stageTrackerRowSetDiff', 'stageTrackerViewSignature', 'stageTrackerRowMotionOn',
  'stageTrackerRowReduced', 'stageTrackerRowSay', 'stageTrackerRowSayRemove', 'stageTrackerRowFlashOff',
  'stageTrackerRowFlashNew', 'stageTrackerRowExit', 'stageTrackerRowEnter', 'stageTrackerReconcile',
  'stageTrackerRowSrcKey', 'stageTrackerRowHasMove', 'stageTrackerRowAnimating', 'stageTrackerRowNode',
  'stageTrackerRowSrcOf', 'stageTrackerRowHoldsComposer',
];
const CONST_NAMES = [
  'STAGE_TRACKER_MOTION_MAX_ROWS', 'STAGE_TRACKER_EXIT_MS', 'STAGE_TRACKER_ENTER_MS',
  'STAGE_TRACKER_ROW_FLASH_MS', 'STAGE_TRACKER_ROW_HOLD_MS', 'STAGE_TRACKER_ROW_GONE_MS',
  'STAGE_TRACKER_ROW_SAY_NEW', 'STAGE_TRACKER_ROW_SAY_GONE', 'STAGE_TRACKER_HEADER_KEY',
];


// -- a stub DOM just big enough for the keyed reconcile --------------------
function classList() {
  const set = new Set();
  return { set, contains: c => set.has(c), add(...cs) { cs.forEach(c => set.add(c)); }, remove(...cs) { cs.forEach(c => set.delete(c)); } };
}
function rowNode(src) {
  const listeners = {};
  const n = {
    parentNode: null, children: [], dataset: {}, classList: classList(), offsetHeight: 40, html: src || '',
    style: { props: {}, setProperty(k, v) { this.props[k] = v; }, removeProperty(k) { delete this.props[k]; } },
    setAttribute() {}, getAttribute() { return null; },
    addEventListener(ev, fn) { (listeners[ev] = listeners[ev] || []).push(fn); },
    removeEventListener(ev, fn) { if (listeners[ev]) listeners[ev] = listeners[ev].filter(f => f !== fn); },
    appendChild(c) { n.children.push(c); c.parentNode = n; },
    querySelector(sel) {
      if (sel === '.ham-row-say') return n.children.find(c => c.className === 'ham-row-say') || null;
      if (sel === '.ham-strip[data-ham-phase]') return null;
      return null;
    },
    querySelectorAll() { return []; },
    remove() { if (n.parentNode) { const c = n.parentNode.children; c.splice(c.indexOf(n), 1); n.parentNode = null; } },
    insertBefore(x, ref) { x.remove(); const i = ref ? n.children.indexOf(ref) : n.children.length; n.children.splice(i, 0, x); x.parentNode = n; },
    replaceChild(x, old) { x.remove(); const i = n.children.indexOf(old); x.parentNode = n; n.children[i] = x; old.parentNode = null; },
  };
  n.fireAnimationEnd = (animationName) => {
    const fs = (listeners['animationend'] || []).slice();
    fs.forEach(fn => fn({ target: n, animationName: animationName || 'ham-row-new' }));
  };
  return n;
}
global.document = {
  activeElement: null,
  createElement(tag) {
    if (tag === 'span') return { className: '', textContent: '', parentNode: null, remove() { if (this.parentNode) { const c = this.parentNode.children; c.splice(c.indexOf(this), 1); this.parentNode = null; } } };
    const tpl = { content: {} };
    Object.defineProperty(tpl, 'innerHTML', { set(v) { tpl.content.firstElementChild = rowNode(v); } });
    return tpl;
  },
};

// Fake timers live inside the lifted scope, so the module's own setTimeout
// binding is the fake one and node:test's real timers are untouched.
const TIMERS = `
  let __now = 0; const __timers = [];
  function setTimeout(fn, ms) { __timers.push({ at: __now + (ms || 0), fn }); return __timers.length; }
  function __flush() {
    __timers.sort((a, b) => a.at - b.at);
    while (__timers.length) { const t = __timers.shift(); __now = t.at; t.fn(); }
  }
`;
const h = new Function(
  TIMERS +
  CONST_NAMES.map(pickConst).join('\n') + '\n' +
  'var _stageTrackerRowSrc = new WeakMap();\n' +
  FN_NAMES.map(lift).join('\n') + '\n' +
  '; return { flush: __flush,' + FN_NAMES.join(', ') + ',' + CONST_NAMES.join(', ') + '};'
)();
const flush = () => h.flush();

function panel() {
  const el = rowNode('panel');
  el.dataset = {};
  return el;
}
// Keys are the item's repo + kind + number (stageTrackerItemKey).
const R = (repo, kind, num) => repo + '/' + kind + '#' + num;
const row = key => ({ key, html: '<div class="ham-row" data-k="' + key + '">' + key + '</div>' });
const rowsOf = keys => keys.map(row);
const nodeFor = (el, key) => el.children.find(c => c.dataset.hamKey === key) || null;

test('set difference: exactly the added and removed keys', () => {
  const d = h.stageTrackerRowSetDiff(['a', 'b', 'c'], ['b', 'c', 'd']);
  assert.deepStrictEqual(d.added, ['d']);
  assert.deepStrictEqual(d.removed, ['a']);
});

test('a pure re-order has no added and no removed keys', () => {
  const keys = ['o/r/issue#1', 'o/r/issue#2', 'o/r/pr#3', 'o/r/pr#9'];
  const d = h.stageTrackerRowSetDiff(keys, keys.slice().reverse());
  assert.deepStrictEqual(d.added, []);
  assert.deepStrictEqual(d.removed, []);
});

test('the view signature is order-independent and changes with the view', () => {
  const a = h.stageTrackerViewSignature({ repo: 'o/r', page: 1, sort: 'stage' }, 'repo');
  const b = h.stageTrackerViewSignature({ sort: 'stage', page: 1, repo: 'o/r' }, 'repo');
  assert.strictEqual(a, b, 'key order does not matter');
  assert.notStrictEqual(a, h.stageTrackerViewSignature({ repo: 'o/x', page: 1, sort: 'stage' }, 'repo'));
  assert.notStrictEqual(a, h.stageTrackerViewSignature({ repo: 'o/r', page: 2, sort: 'stage' }, 'repo'));
  assert.notStrictEqual(a, h.stageTrackerViewSignature({ repo: 'o/r', page: 1, sort: 'stage' }, ''));
});

test('first render flashes nothing and marks nothing', () => {
  const el = panel();
  const out = h.stageTrackerReconcile(el, rowsOf([R('o/r', 'issue', 1), R('o/r', 'issue', 2)]), { effect: 'wash', reduced: false });
  assert.strictEqual(out.entered, 2);
  for (const c of el.children) {
    assert.ok(!c.classList.contains('ham-row-new'), 'first paint must not flash ' + c.dataset.hamKey);
    assert.ok(!c.classList.contains('ham-leaving'));
    assert.strictEqual(c.querySelector('.ham-row-say'), null, 'first paint says nothing either');
  }
});

test('a view change (filter / sort / page) flashes nothing', () => {
  const el = panel();
  h.stageTrackerReconcile(el, rowsOf([R('o/r', 'issue', 1)]), { effect: 'wash', reduced: false });
  const out = h.stageTrackerReconcile(el, rowsOf([R('o/r', 'issue', 2)]), { effect: 'wash', reduced: false, suppress: true });
  assert.strictEqual(out.entered, 1);
  assert.strictEqual(out.exited, 1);
  assert.strictEqual(el.children.length, 1, 'the filtered-away row is dropped at once');
  const c = el.children[0];
  assert.ok(!c.classList.contains('ham-row-new'), 'a filtered-in row did not arrive');
  assert.ok(!c.classList.contains('ham-leaving'));
});

test('a row whose set membership changed flashes once, then settles', () => {
  const el = panel();
  const a = R('o/r', 'issue', 1), b = R('o/r', 'issue', 2);
  h.stageTrackerReconcile(el, rowsOf([a]), { effect: 'wash', reduced: false });
  flush(); // the first render armed nothing; drain regardless
  const out = h.stageTrackerReconcile(el, rowsOf([a, b]), { effect: 'wash', reduced: false });
  assert.strictEqual(out.entered, 1);
  const nb = nodeFor(el, b);
  assert.ok(nb.classList.contains('ham-row-new'), 'the new row carries the flash class');
  assert.ok(!nb.classList.contains('static'), 'an animated flash, not the reduced-motion tint');
  assert.strictEqual(nb.querySelector('.ham-row-say').textContent.trim(), 'new', 'the meaning is in words for assistive tech');
  // The flash ends on its own animation, and the class cannot leak forward.
  nb.fireAnimationEnd('ham-row-new');
  assert.ok(!nb.classList.contains('ham-row-new'));
  assert.strictEqual(nb.querySelector('.ham-row-say'), null);
  assert.ok(nodeFor(el, a).classList.contains('ham-row-new') === false, 'only the added row flashed');
});

test('the flash class is dropped by the safety timer even if frames never run', () => {
  const el = panel();
  const a = R('o/r', 'issue', 1), b = R('o/r', 'issue', 2);
  h.stageTrackerReconcile(el, rowsOf([a]), { effect: 'wash', reduced: false });
  h.stageTrackerReconcile(el, rowsOf([a, b]), { effect: 'wash', reduced: false });
  const nb = nodeFor(el, b);
  assert.ok(nb.classList.contains('ham-row-new'));
  flush(); // a hidden tab: no animationend, the timeout is the net
  assert.ok(!nb.classList.contains('ham-row-new'), 'styles cannot leak into later renders');
  assert.strictEqual(nb.querySelector('.ham-row-say'), null);
});

test('a re-sort flashes nothing', () => {
  const el = panel();
  const keys = [R('o/r', 'issue', 1), R('o/r', 'issue', 2), R('o/r', 'pr', 3)];
  h.stageTrackerReconcile(el, rowsOf(keys), { effect: 'wash', reduced: false });
  flush();
  const out = h.stageTrackerReconcile(el, rowsOf(keys.slice().reverse()), { effect: 'wash', reduced: false });
  assert.strictEqual(out.entered, 0);
  assert.strictEqual(out.exited, 0);
  assert.deepStrictEqual(el.children.map(c => c.dataset.hamKey), keys.slice().reverse(), 'the rows moved');
  for (const c of el.children) assert.ok(!c.classList.contains('ham-row-new') && !c.classList.contains('ham-leaving'));
});

test('a removed row is held, marked, then dropped and never returns', () => {
  const el = panel();
  const a = R('o/r', 'issue', 1), b = R('o/r', 'issue', 2);
  h.stageTrackerReconcile(el, rowsOf([a, b]), { effect: 'wash', reduced: false });
  flush();
  const out = h.stageTrackerReconcile(el, rowsOf([a]), { effect: 'wash', reduced: false });
  assert.strictEqual(out.exited, 1);
  const nb = nodeFor(el, b);
  assert.ok(nb, 'the departing row is still in place');
  assert.ok(nb.classList.contains('ham-leaving'), 'the reconcile already treats it as gone');
  assert.ok(nb.classList.contains('ham-held'), 'it is still held, not yet collapsing');
  assert.strictEqual(nb.querySelector('.ham-row-say').textContent.trim(), 'removed');
  // The next poll drops the same row again: nothing re-adds it, nothing doubles.
  const again = h.stageTrackerReconcile(el, rowsOf([a]), { effect: 'wash', reduced: false });
  assert.strictEqual(again.exited, 0);
  assert.strictEqual(el.children.filter(c => c.dataset.hamKey === b).length, 1, 'no duplicate appears');
  // Hold ends → collapse → removed.
  flush();
  assert.strictEqual(nodeFor(el, b), null, 'after hold and collapse the row is gone');
  const third = h.stageTrackerReconcile(el, rowsOf([a]), { effect: 'wash', reduced: false });
  assert.strictEqual(third.exited, 0);
  assert.strictEqual(nodeFor(el, b), null, 'and it does not reappear on the next poll');
});

test('a row that returns inside its hold cancels its own departure', () => {
  const el = panel();
  const a = R('o/r', 'issue', 1), b = R('o/r', 'issue', 2);
  h.stageTrackerReconcile(el, rowsOf([a, b]), { effect: 'wash', reduced: false });
  flush();
  h.stageTrackerReconcile(el, rowsOf([a]), { effect: 'wash', reduced: false });
  assert.strictEqual(el.children.filter(c => c.dataset.hamKey === b).length, 1);
  const out = h.stageTrackerReconcile(el, rowsOf([a, b]), { effect: 'wash', reduced: false });
  assert.strictEqual(out.entered, 1);
  assert.strictEqual(el.children.filter(c => c.dataset.hamKey === b).length, 1, 'no duplicate held + live row');
  assert.ok(!nodeFor(el, b).classList.contains('ham-leaving'));
  flush();
  assert.ok(nodeFor(el, b), 'the returned row is still there');
});

test('reduced motion never animates: a static emphasis only', () => {
  const el = panel();
  const a = R('o/r', 'issue', 1), b = R('o/r', 'issue', 2);
  h.stageTrackerReconcile(el, rowsOf([a]), { effect: 'wash', reduced: true });
  flush();
  const out = h.stageTrackerReconcile(el, rowsOf([a, b]), { effect: 'wash', reduced: true });
  assert.strictEqual(out.entered, 1);
  const nb = nodeFor(el, b);
  assert.ok(nb.classList.contains('ham-row-new') && nb.classList.contains('static'), 'static tint, no animation');
  assert.strictEqual(nb.querySelector('.ham-row-say').textContent.trim(), 'new');
  // Departure: marked and held, but dropped without a collapse animation.
  h.stageTrackerReconcile(el, rowsOf([a]), { effect: 'wash', reduced: true });
  const ab = nodeFor(el, b);
  assert.ok(ab.classList.contains('ham-leaving'));
  assert.ok(ab.classList.contains('ham-held'), 'held static: the collapse animation never starts');
  assert.strictEqual(ab.querySelector('.ham-row-say').textContent.trim(), 'removed');
  flush();
  assert.strictEqual(nodeFor(el, b), null, 'held for the same span, then dropped');
  assert.ok(!nodeFor(el, a).classList.contains('ham-row-new'));
});

test('the flash is one fade, not a strobe, and stays under the poll', () => {
  assert.ok(h.STAGE_TRACKER_ROW_FLASH_MS >= 300, 'long enough to see');
  assert.ok(h.STAGE_TRACKER_ROW_FLASH_MS <= 1200, 'a flash, not a lingering tint');
  assert.ok(h.STAGE_TRACKER_ROW_HOLD_MS >= 300, 'the departure is held long enough to see');
  assert.strictEqual(h.STAGE_TRACKER_ROW_GONE_MS, h.STAGE_TRACKER_ROW_HOLD_MS + h.STAGE_TRACKER_EXIT_MS);
});

