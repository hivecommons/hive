// The mini usage gauges can be dragged and collapsed, and a data refresh
// changes neither (hivecommons/hive#28602). The real sources run against a
// small stand-in DOM whose storage outlives each load.
// Run: node --test src/pkg/dashboard/usage_mini_place.test.js
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const SRC = ['dashboard-prefs', 'usage-mini-place', 'usage-mini']
  .map(name => fs.readFileSync(path.join(__dirname, 'static-src', 'js', name + '.js'), 'utf8')).join('\n');

const KEY = 'hive.dashboard.usageMini';
const NAVBAR = 60, EDGE = 4, W = 130, H = 50, GUTTER = 16, GAP = 6;

function emitter() {
  const on = [];
  return {
    addEventListener(type, fn, opts) { on.push({ type, fn, capture: opts === true }); },
    removeEventListener(type, fn) { const i = on.findIndex(l => l.type === type && l.fn === fn); if (i >= 0) on.splice(i, 1); },
    fire(type, event, capture) { on.filter(l => l.type === type && (capture === undefined || l.capture === capture)).forEach(l => l.fn(event)); },
  };
}

function element(id) {
  const classes = new Set(), props = {}, attrs = {};
  const el = Object.assign(emitter(), {
    id, dataset: {}, hidden: false, children: [], props, attrs,
    classList: { add: c => classes.add(c), contains: c => classes.has(c), toggle: (c, on) => { if (on) classes.add(c); else classes.delete(c); } },
    style: { setProperty: (k, v) => { props[k] = v; }, removeProperty: k => { delete props[k]; } },
    setAttribute: (k, v) => { attrs[k] = v; }, getAttribute: k => attrs[k],
    appendChild: c => { el.children.push(c); return c; },
    replaceChildren: (...c) => { el.children = c; },
    contains: c => c === el || el.children.some(k => k.contains && k.contains(c)),
    querySelector: () => null,
  });
  return el;
}

// One load of the dashboard in a browser with the given storage and window.
// The page ships only the empty #usage-mini host: the mount in
// usage-mini-place.js builds the handle, the gauges container and the toggle,
// which a browser finds back by the ids the mount assigned them.
function load(store, view = { w: 1200, h: 800 }) {
  const ids = {};
  ['usage-mini', 'oc-topbar'].forEach(id => { ids[id] = element(id); });
  const built = [];
  const host = ids['usage-mini'];
  Object.defineProperty(host, 'offsetWidth', { get: () => W });
  Object.defineProperty(host, 'offsetHeight', { get: () => H });
  host.getBoundingClientRect = () => {
    const placed = host.classList.contains('usage-mini--placed');
    const left = placed ? parseInt(host.props['--usage-mini-x'], 10) : view.w - GUTTER - W;
    const top = placed ? parseInt(host.props['--usage-mini-y'], 10) : NAVBAR + GAP;
    return { left, top, width: W, height: H, right: left + W, bottom: top + H };
  };
  host.captured = [];
  host.setPointerCapture = id => host.captured.push(id);
  ids['oc-topbar'].getBoundingClientRect = () => ({ bottom: NAVBAR });
  const timers = [];
  const win = Object.assign(emitter(), {
    localStorage: { getItem: k => (k in store ? store[k] : null), setItem: (k, v) => { store[k] = String(v); }, removeItem: k => { delete store[k]; } },
  });
  const page = { left: 25 };
  const env = {
    window: win, setTimeout: fn => timers.push(fn),
    document: {
      documentElement: { get clientWidth() { return view.w; }, get clientHeight() { return view.h; } },
      activeElement: null,
      getElementById: id => ids[id] || built.find(el => el.id === id) || null, querySelector: () => null,
      createElement: () => { const el = element(''); built.push(el); return el; },
      createElementNS: () => { const el = element(''); built.push(el); return el; },
      createTextNode: text => ({ text }),
    },
    subscriptionGaugeOwner: () => true, subscriptionGaugeOverviewEnabled: () => true,
    subscriptionGaugeCurrentModel: () => ({ shown: true, rows: [
      { state: 'reading', provider: 'claude', name: 'Claude', dials: [{ shortName: '', label: 'weekly', pctLeft: page.left }] },
      { state: 'reading', provider: 'copilot', name: 'Copilot', dials: [{ id: 'premium_interactions', label: 'premium', pctLeft: 80 }] },
    ] }),
  };
  vm.runInNewContext(SRC, env);
  const refresh = () => env.renderUsageMini();
  refresh();
  const pointer = (x, y, buttons = 1) => ({ pointerId: 1, isPrimary: true, button: 0, buttons, clientX: x, clientY: y, currentTarget: host });
  // A click goes through the host's capture listener first; true when it gets through.
  const click = (el, detail = 1) => {
    let stopped = false;
    const event = { detail, preventDefault() {}, stopPropagation() { stopped = true; } };
    host.fire('click', event, true);
    if (!stopped && el) el.fire('click', event, false);
    return !stopped;
  };
  const byId = id => built.find(el => el.id === id);
  return {
    host, store, view, page, refresh, click, handle: byId('usage-mini-handle'), toggle: byId('usage-mini-toggle'), gauges: byId('usage-mini-gauges'),
    down: (x, y) => host.fire('pointerdown', pointer(x, y)),
    move: (x, y, buttons) => win.fire('pointermove', pointer(x, y, buttons)),
    up: (x, y) => win.fire('pointerup', pointer(x, y, 0)),
    resize: () => win.fire('resize', {}),
    flush: () => timers.splice(0).forEach(fn => fn()),
    at: () => { const r = host.getBoundingClientRect(); return [r.left, r.top]; },
    has: c => host.classList.contains('usage-mini--' + c),
  };
}
function drag(p, dx, dy) {
  const [x, y] = p.at();
  p.down(x + 20, y + 20);
  p.move(x + 20 + dx, y + 20 + dy);
  p.up(x + 20 + dx, y + 20 + dy);
}

test('with nothing saved the block is open in its default corner', () => {
  const p = load({});
  assert.equal(p.has('placed'), false);
  assert.equal(p.has('collapsed'), false);
  assert.equal(p.gauges.children.length, 2);
  assert.equal(p.host.hidden, false);
});

test('the mount builds the handle, the gauges container and the tab', () => {
  const p = load({});
  assert.deepEqual(p.host.children.map(c => c.id), ['usage-mini-handle', 'usage-mini-gauges', 'usage-mini-toggle']);
  assert.equal(p.handle.className, 'usage-mini__handle');
  assert.equal(p.handle.type, 'button');
  assert.equal(p.handle.title, 'Drag to move, or use the arrow keys. Double-click or press Enter to put it back in the corner.');
  assert.equal(p.handle.attrs['aria-label'], 'Move plan usage. Arrow keys move it, Enter puts it back in the corner.');
  assert.equal(p.gauges.className, 'usage-mini__gauges');
  assert.equal(p.toggle.type, 'button');
  assert.equal(p.toggle.attrs['aria-expanded'], 'true');
  assert.equal(p.toggle.attrs['aria-controls'], 'usage-mini-gauges');
  assert.equal(p.toggle.attrs['aria-label'], 'Collapse plan usage into a tab on the right edge');
});

test('a drag moves the block and the next load restores it', () => {
  const store = {};
  const p = load(store);
  const [x, y] = p.at();
  drag(p, -300, 200);
  assert.deepEqual(p.at(), [x - 300, y + 200]);
  assert.deepEqual(load(store).at(), [x - 300, y + 200]);
});

test('a press that hardly moves is a click and moves nothing', () => {
  const p = load({});
  const start = p.at();
  p.down(1100, 80); p.move(1103, 82); p.up(1103, 82);
  assert.deepEqual(p.at(), start);
  assert.equal(p.click(null), true, 'the gauge gets its click');
  assert.deepEqual(p.host.captured, [], 'no capture, which would retarget the click');
  assert.deepEqual(p.store, {});
});

test('the click that ends a drag is dropped, the next one is not', () => {
  const p = load({});
  drag(p, -50, 50);
  assert.equal(p.click(null), false);
  assert.equal(p.click(null), true);
  drag(p, -50, 50);
  assert.equal(p.click(null, 0), true, 'a keyboard click always counts');
});

test('the block stays inside the window and below the navbar', () => {
  const p = load({});
  drag(p, -5000, -5000);
  assert.deepEqual(p.at(), [EDGE, NAVBAR + EDGE]);
  drag(p, 5000, 5000);
  assert.deepEqual(p.at(), [1200 - EDGE - W, 800 - EDGE - H]);
});

test('a smaller window pulls the block in, a bigger one lets it back', () => {
  const store = {};
  const p = load(store);
  drag(p, 5000, 5000);
  const far = p.at();
  p.view.w = 700; p.view.h = 400; p.resize();
  assert.deepEqual(p.at(), [700 - EDGE - W, 400 - EDGE - H]);
  p.view.w = 1200; p.view.h = 800; p.resize();
  assert.deepEqual(p.at(), far);
  assert.deepEqual(load(store, { w: 700, h: 400 }).at(), [700 - EDGE - W, 400 - EDGE - H], 'clamped on load too');
});

test('collapsing is remembered and expanding returns to the saved place', () => {
  const store = {};
  let p = load(store);
  drag(p, -300, 200);
  const moved = p.at();
  p.click(null);
  p.click(p.toggle);
  assert.equal(p.has('collapsed'), true);
  assert.equal(p.has('placed'), false, 'the tab is on the right edge');
  assert.equal(p.toggle.attrs['aria-expanded'], 'false');
  p = load(store);
  assert.equal(p.has('collapsed'), true);
  assert.equal(p.toggle.attrs['aria-expanded'], 'false');
  assert.match(p.toggle.attrs['aria-label'], /Show plan usage \(Claude 25% remaining\)/);
  assert.equal(p.host.dataset.status, 'warn');
  p.click(p.toggle, 0);
  assert.equal(p.has('collapsed'), false);
  assert.equal(p.toggle.attrs['aria-expanded'], 'true');
  assert.deepEqual(p.at(), moved);
});

test('a refresh keeps the position, the collapsed state and the controls', () => {
  const p = load({});
  drag(p, -300, 200);
  const moved = p.at();
  p.page.left = 5; p.refresh();
  assert.deepEqual(p.at(), moved);
  assert.equal(p.host.children.includes(p.toggle), true);
  assert.equal(p.gauges.children[0].dataset.status, 'error', 'the refresh was drawn');
  p.click(null); p.click(p.toggle); p.refresh();
  assert.equal(p.has('collapsed'), true);
  assert.equal(p.host.dataset.status, 'error');
});

test('a refresh during a drag waits for the release', () => {
  const p = load({});
  const [x, y] = p.at();
  p.down(x + 20, y + 20); p.move(x - 80, y + 120);
  const gauge = p.gauges.children[0];
  p.page.left = 5; p.refresh();
  assert.equal(p.gauges.children[0], gauge, 'the pressed gauge is still there');
  p.move(x - 180, y + 220);
  assert.deepEqual(p.at(), [x - 200, y + 200]);
  p.up(x - 180, y + 220); p.flush();
  assert.notEqual(p.gauges.children[0], gauge);
  assert.equal(p.gauges.children[0].dataset.status, 'error');
  assert.deepEqual(p.at(), [x - 200, y + 200]);
});

test('a release the page did not see ends the drag', () => {
  const p = load({});
  const [x, y] = p.at();
  p.down(x, y); p.move(x - 100, y + 100); p.move(x - 300, y + 300, 0);
  assert.deepEqual(p.at(), [x - 100, y + 100]);
  assert.equal(p.has('dragging'), false);
});

test('double-click or Enter on the handle goes back to the corner', () => {
  for (const detail of [2, 0]) {
    const store = {};
    const p = load(store);
    drag(p, -300, 200);
    p.click(null);
    p.click(p.handle, 1);
    assert.equal(p.has('placed'), true, 'one click does nothing');
    p.click(p.handle, detail);
    assert.equal(p.has('placed'), false);
    assert.equal(load(store).has('placed'), false);
  }
});

test('arrow keys on the handle move the block', () => {
  const store = {};
  const p = load(store);
  const [x, y] = p.at();
  const key = k => p.handle.fire('keydown', { key: k, preventDefault() {}, stopPropagation() {} });
  key('ArrowLeft'); key('ArrowDown'); key('Enter');
  assert.deepEqual(p.at(), [x - 16, y + 16]);
  assert.deepEqual(load(store).at(), [x - 16, y + 16]);
});

test('unreadable or foreign saved values fall back to the corner', () => {
  for (const bad of ['{', '"x"', '{"v":99,"collapsed":true}', '{"v":1,"x":"a","y":3}']) {
    const p = load({ [KEY]: bad });
    assert.equal(p.has('placed'), false, bad);
    assert.equal(p.has('collapsed'), false, bad);
  }
});
