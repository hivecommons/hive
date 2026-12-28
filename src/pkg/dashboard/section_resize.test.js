'use strict';

// Fixed-height dashboard sections with a persisted drag-to-resize bar
// (hivecommons/hive#27644): every section keeps a stable height and scrolls
// inside it, a placeholder of the same size shows while a self-rendering
// section is still empty, the bar on the bottom edge resizes the section
// with mouse, touch and keyboard, and the chosen height is kept in
// hive.dashboard.section-heights across reloads, restarts and upgrades.
const { test } = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const html = fs.readFileSync(path.join(__dirname, 'static/index.html'), 'utf8');
const START = '// ── Fixed-height sections with a persisted drag-to-resize bar (#27644) ──';
const start = html.indexOf(START);
const end = html.indexOf('function initDashboardSectionLayout(){', start);
assert.ok(start >= 0, 'section resize block is missing from static/index.html');
assert.ok(end > start, 'section resize block is not closed before initDashboardSectionLayout');
const code = html.slice(start, end);

// The harness stubs the DOM the block touches: a section with a header and a
// .section-body, a localStorage backed by a plain object, and a
// MutationObserver that records observations so a test can fire them by hand.
class FakeMutationObserver {
  constructor(callback) { this.callback = callback; this.targets = []; FakeMutationObserver.all.push(this); }
  observe(target) { this.targets.push(target); }
  disconnect() {}
}
FakeMutationObserver.all = [];

function makeEl(classes, children) {
  const el = {
    _classes: classes || '',
    children: children || [],
    _attrs: {},
    listeners: {},
    style: { props: {}, setProperty(k, v) { this.props[k] = v; }, removeProperty(k) { delete this.props[k]; } },
  };
  el.classList = {
    add(c) { if (!this.contains(c)) el._classes = (el._classes + ' ' + c).trim(); },
    remove(c) { el._classes = el._classes.split(/\s+/).filter(x => x && x !== c).join(' '); },
    contains(c) { return el._classes.split(/\s+/).indexOf(c) >= 0; },
  };
  // className and classList share one value, as in the DOM.
  Object.defineProperty(el, 'className', { get: () => el._classes, set: (v) => { el._classes = String(v); } });
  el.getAttribute = (k) => (k in el._attrs ? el._attrs[k] : null);
  el.setAttribute = (k, v) => { el._attrs[k] = String(v); };
  el.removeAttribute = (k) => { delete el._attrs[k]; };
  el.appendChild = (ch) => { el.children.push(ch); return ch; };
  el.addEventListener = (type, fn) => { el.listeners[type] = fn; };
  return el;
}

function makeSection(id, opts) {
  opts = opts || {};
  const body = makeEl('section-body', opts.bodyChildren || [makeEl('repo-grid')]);
  const header = makeEl('section-header-toggle');
  const section = makeEl(opts.classes || '', opts.children || [header, body]);
  section.id = id;
  section._attrs['data-dashboard-section'] = id;
  body.getBoundingClientRect = () => ({ height: parseInt(section.style.props['--section-h'], 10) || 420 });
  return section;
}

function page(opts) {
  opts = opts || {};
  const store = opts.store || {};
  const sections = opts.sections || [makeSection('runs-section')];
  FakeMutationObserver.all.length = 0;
  const ctx = {
    document: { createElement: () => makeEl(''), querySelectorAll: () => sections },
    localStorage: {
      getItem: (k) => (k in store ? store[k] : null),
      setItem: (k, v) => { store[k] = String(v); },
      removeItem: (k) => { delete store[k]; },
    },
    MutationObserver: FakeMutationObserver,
    window: {},
  };
  vm.runInNewContext(code, ctx);
  ctx.initSectionResize();
  return { ctx, store, sections, section: sections[0] };
}

const bar = (section) => section.children.find((c) => c.classList.contains('section-resize'));
const height = (section) => section.style.props['--section-h'];
const fire = (el, type, ev) => el.listeners[type](Object.assign({ preventDefault() {}, button: 0, pointerId: 1 }, ev));

test('with nothing saved a section renders at its recommended height and nothing is written', () => {
  const p = page();
  assert.equal(p.section.getAttribute('data-section-resizable'), '1');
  assert.equal(height(p.section), '380px');
  assert.equal(bar(p.section).getAttribute('aria-valuenow'), '380');
  assert.equal(bar(p.section).getAttribute('aria-valuemin'), '160');
  assert.equal(bar(p.section).getAttribute('aria-valuemax'), '2400');
  assert.equal(bar(p.section).getAttribute('role'), 'separator');
  assert.equal(bar(p.section).getAttribute('aria-orientation'), 'horizontal');
  assert.deepEqual(p.store, {});
});

test('a section without a recommended height uses the shared default', () => {
  const p = page({ sections: [makeSection('faq-section')] });
  assert.equal(height(p.section), '420px');
});

test('a saved height is applied on load and survives a reload', () => {
  const store = {};
  const p1 = page({ store });
  fire(bar(p1.section), 'pointerdown', { clientY: 500 });
  fire(bar(p1.section), 'pointermove', { clientY: 560 });
  fire(bar(p1.section), 'pointerup', { clientY: 560 });
  assert.equal(store['hive.dashboard.section-heights'], JSON.stringify({ 'runs-section': 440 }));
  // A fresh page (reload, restart, upgrade) reads the same store.
  const p2 = page({ store });
  assert.equal(height(p2.section), '440px');
});

test('a saved height above the maximum is capped', () => {
  const p = page({ store: { 'hive.dashboard.section-heights': JSON.stringify({ 'runs-section': 9000 }) } });
  assert.equal(height(p.section), '2400px');
});

test('the audit log keeps its own resizable table and gets no second height', () => {
  const p = page({ sections: [makeSection('audit-section'), makeSection('runs-section')] });
  assert.equal(p.section.getAttribute('data-section-resizable'), null);
  assert.equal(height(p.section), undefined);
  assert.equal(bar(p.section), undefined);
  assert.ok(bar(p.sections[1]), 'the other sections still get a bar');
});

test('a broken or too small saved height is ignored', () => {
  const broken = page({ store: { 'hive.dashboard.section-heights': JSON.stringify({ 'runs-section': 'abc' }) } });
  assert.equal(height(broken.section), '380px');
  const tiny = page({ store: { 'hive.dashboard.section-heights': JSON.stringify({ 'runs-section': 12 }) } });
  assert.equal(height(tiny.section), '380px');
});

test('dragging the bar down grows the section and saves the height on release', () => {
  const p = page();
  fire(bar(p.section), 'pointerdown', { clientY: 500 });
  assert.ok(p.section.classList.contains('section-resizing'));
  fire(bar(p.section), 'pointermove', { clientY: 560 });
  assert.equal(height(p.section), '440px');
  assert.equal(p.store['hive.dashboard.section-heights'], undefined); // not saved mid-drag
  fire(bar(p.section), 'pointerup', { clientY: 560 });
  assert.equal(JSON.parse(p.store['hive.dashboard.section-heights'])['runs-section'], 440);
  assert.ok(!p.section.classList.contains('section-resizing'));
});

test('a drag stops at the minimum and maximum height', () => {
  const p = page();
  fire(bar(p.section), 'pointerdown', { clientY: 500 });
  fire(bar(p.section), 'pointermove', { clientY: 10000 });
  assert.equal(height(p.section), '2400px');
  fire(bar(p.section), 'pointermove', { clientY: -10000 });
  assert.equal(height(p.section), '160px');
});

test('a click without a move saves nothing', () => {
  const p = page();
  fire(bar(p.section), 'pointerdown', { clientY: 500 });
  fire(bar(p.section), 'pointerup', { clientY: 500 });
  assert.deepEqual(p.store, {});
});

test('a cancelled drag goes back to the saved height', () => {
  const p = page({ store: { 'hive.dashboard.section-heights': JSON.stringify({ 'runs-section': 640 }) } });
  fire(bar(p.section), 'pointerdown', { clientY: 500 });
  fire(bar(p.section), 'pointermove', { clientY: 700 });
  assert.equal(height(p.section), '840px');
  fire(bar(p.section), 'pointercancel', {});
  assert.equal(height(p.section), '640px');
  assert.equal(JSON.parse(p.store['hive.dashboard.section-heights'])['runs-section'], 640);
});

test('arrow keys resize by a step and persist; Escape discards a drag', () => {
  const p = page();
  fire(bar(p.section), 'keydown', { key: 'ArrowUp' });
  assert.equal(height(p.section), '420px'); // 380 + step
  assert.equal(JSON.parse(p.store['hive.dashboard.section-heights'])['runs-section'], 420);
  fire(bar(p.section), 'keydown', { key: 'ArrowDown' });
  assert.equal(height(p.section), '380px');
  fire(bar(p.section), 'pointerdown', { clientY: 500 });
  fire(bar(p.section), 'pointermove', { clientY: 600 });
  fire(bar(p.section), 'keydown', { key: 'Escape' });
  assert.equal(height(p.section), '380px'); // the drag is discarded
  assert.equal(JSON.parse(p.store['hive.dashboard.section-heights'])['runs-section'], 380);
});

test('double-click drops the saved height and returns to the recommended default', () => {
  const p = page({ store: { 'hive.dashboard.section-heights': JSON.stringify({ 'runs-section': 900 }) } });
  fire(bar(p.section), 'dblclick', {});
  assert.equal(height(p.section), '380px');
  assert.equal(p.store['hive.dashboard.section-heights'], undefined);
});

test('a self-rendering section shows a same-size placeholder until its content arrives', () => {
  const governor = makeSection('governor', { classes: 'governor', children: [] });
  const p = page({ sections: [governor] });
  assert.equal(governor.getAttribute('data-section-loading'), '1'); // placeholder holds the section's height
  assert.equal(height(governor), '440px');
  // The renderer rewrites the section's markup, which drops the bar…
  governor.children = [makeEl('gov-grid')];
  // …and the observer puts the bar back and drops the placeholder.
  FakeMutationObserver.all.forEach((o) => o.callback());
  assert.equal(governor.getAttribute('data-section-loading'), null);
  assert.ok(bar(governor), 'the drag bar is restored after a re-render');
});

test('a re-render in the middle of a drag keeps the bar and the drag', () => {
  const governor = makeSection('governor', { classes: 'governor', children: [makeEl('gov-grid')] });
  const p = page({ sections: [governor] });
  const dragged = bar(governor);
  const captured = [];
  dragged.setPointerCapture = (id) => captured.push(id);
  dragged.focus = () => {};
  fire(dragged, 'pointerdown', { clientY: 500, pointerId: 7 });
  governor.children = [makeEl('gov-grid')];
  FakeMutationObserver.all.forEach((o) => o.callback());
  assert.equal(bar(governor), dragged, 'the same bar goes back, with its listeners');
  assert.deepEqual(captured, [7, 7], 'the drag takes its pointer again');
  fire(dragged, 'pointermove', { clientY: 560, pointerId: 7 });
  fire(dragged, 'pointerup', { clientY: 560, pointerId: 7 });
  assert.equal(JSON.parse(p.store['hive.dashboard.section-heights']).governor, 500);
  governor.children = [makeEl('gov-grid')];
  FakeMutationObserver.all.forEach((o) => o.callback());
  assert.deepEqual(captured, [7, 7], 'a finished drag takes no pointer');
});

test('a re-render keeps the scroll position inside the section', () => {
  const governor = makeSection('governor', { classes: 'governor', children: [] });
  page({ sections: [governor] });
  const render = () => {
    const body = makeEl('dash-card-body');
    body.scrollTop = 0;
    governor.children = [makeEl('dash-card', [body])];
    FakeMutationObserver.all.forEach((o) => o.callback());
    return body;
  };
  const first = render();
  first.scrollTop = 250;
  governor.listeners.scroll({ target: first });
  // A list nested in the section scrolls on its own and must not count.
  governor.listeners.scroll({ target: Object.assign(makeEl('list'), { scrollTop: 30 }) });
  assert.equal(render().scrollTop, 250, 'the reader keeps their place when the renderer replaces the scroll box');
  const third = render();
  assert.equal(third.scrollTop, 250);
  third.scrollTop = 0;
  governor.listeners.scroll({ target: third });
  assert.equal(render().scrollTop, 0, 'a reader back at the top stays there');
});

test('a section with a static body is never marked loading and gets no observer', () => {
  const p = page();
  assert.equal(p.section.getAttribute('data-section-loading'), null);
  assert.equal(FakeMutationObserver.all.length, 0);
});

test('re-running init after a re-render does not duplicate bars or rewrite storage', () => {
  const p = page();
  p.ctx.initSectionResize();
  p.ctx.initSectionResize();
  assert.equal(p.section.children.filter((c) => c.classList.contains('section-resize')).length, 1);
  assert.deepEqual(p.store, {});
});
