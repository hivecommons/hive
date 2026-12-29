'use strict';

// On wide screens the left Operations column is resized by dragging its right edge.
// The width is kept in hive.ops.left-width. The middle column keeps 360px, or half
// of the room on tight windows.
const { test } = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const source = fs.readFileSync(path.join(__dirname, 'contribute_landing.go'), 'utf8');
const KEY = 'hive.ops.left-width';
const GAP = 24;

function extract(name) {
  const start = source.indexOf('function ' + name + '(');
  assert.ok(start >= 0, name + ' not found in contribute_landing.go');
  let depth = 0;
  for (let i = source.indexOf('{', start); i < source.length; i++) {
    if (source[i] === '{') depth++;
    else if (source[i] === '}' && --depth === 0) return source.slice(start, i + 1);
  }
  throw new Error(name + ' is not closed');
}

// room is the width shared by the left and middle columns. The left column is
// drawn as the stylesheet does: 340px, or the chosen width up to the cap.
function page(room, saved) {
  const store = { 'hive.ops.rail-width': '640' };
  if (saved !== undefined) store[KEY] = saved;
  const props = {}, gridClasses = new Set(), classes = new Set(), on = {}, attrs = {}, observers = [];
  const state = { room };
  const drawn = () => {
    if (!gridClasses.has('ops-left-sized')) return 340;
    return Math.min(parseInt(props['--ops-left-w'], 10), Math.max(state.room / 2 - GAP, state.room - GAP - 360));
  };
  const grid = {
    get clientWidth() { return state.room; },
    style: { setProperty: (k, v) => { props[k] = v; }, removeProperty: k => { delete props[k]; } },
    classList: { toggle: (c, want) => { if (want) gridClasses.add(c); else gridClasses.delete(c); } },
  };
  const handle = {
    classList: { add: c => classes.add(c), remove: c => classes.delete(c) },
    addEventListener: (type, fn) => { on[type] = fn; },
    setAttribute: (k, v) => { attrs[k] = v; },
    setPointerCapture: () => {},
    focus: () => {},
  };
  const column = { getBoundingClientRect: () => ({ width: drawn() }) };
  const ctx = {
    OPS_LEFT_WIDTH_KEY: KEY,
    OPS_LEFT_WIDTH_MIN: 280,
    OPS_LEFT_WIDTH_STEP: 20,
    OPS_LEFT_MIDDLE_MIN: 360,
    OPS_LAYOUT_KEY: 'hive.ops.layout',
    OPS_RAIL_SLOT_KEY: 'hive.ops.rail-slot',
    opsLeftDrag: null,
    opsApplyLayout: () => {},
    opsLayoutNormalize: () => ({}),
    opsRailPlace: () => {},
    opsRailWidthReset: () => {},
    opsLayoutAnnounce: () => {},
    window: {
      getComputedStyle: () => ({ columnGap: GAP + 'px' }),
      ResizeObserver: class { constructor(fn) { this.fn = fn; } observe() { observers.push(this.fn); } },
    },
    localStorage: { getItem: k => (k in store ? store[k] : null), setItem: (k, v) => { store[k] = String(v); }, removeItem: k => { delete store[k]; } },
    document: { getElementById: id => ({ 'ops-grid': grid, 'ops-left-resize': handle, 'ops-left-column': column })[id] || null },
  };
  vm.runInNewContext(['opsLeftWidthMax', 'opsLeftWidthNow', 'opsLeftWidthRead', 'opsLeftWidthWrite', 'opsLeftWidthNext', 'opsLeftWidthAria', 'opsLeftWidthApply', 'opsLeftWidthReset', 'initOpsLeftResize', 'opsResetLayout'].map(extract).join('\n'), ctx);
  ctx.initOpsLeftResize();
  const fire = (type, ev) => on[type](Object.assign({ button: 0, pointerId: 1, preventDefault: () => {} }, ev));
  const setRoom = w => { state.room = w; observers.forEach(fn => fn()); };
  return { ctx, store, classes, attrs, fire, setRoom, drawn, sized: () => gridClasses.has('ops-left-sized'), width: () => props['--ops-left-w'] };
}

test('with nothing saved the stylesheet default is used and nothing is written', () => {
  const p = page(1300);
  assert.equal(p.width(), undefined);
  assert.equal(p.sized(), false);
  assert.equal(p.attrs['aria-valuenow'], '340');
  assert.equal(p.store[KEY], undefined);
});

test('a saved width is applied on load, a broken or too small one is ignored', () => {
  assert.equal(page(1300, '640').drawn(), 640);
  assert.equal(page(1300, 'abc').sized(), false);
  assert.equal(page(1300, '12').sized(), false);
});

test('dragging the edge right widens the column and saves the width on release', () => {
  const p = page(1300);
  p.fire('pointerdown', { clientX: 400 });
  assert.ok(p.classes.has('resizing'));
  p.fire('pointermove', { clientX: 550 });
  assert.equal(p.drawn(), 490);
  assert.equal(p.store[KEY], undefined);
  p.fire('pointerup', { clientX: 550 });
  assert.equal(p.store[KEY], '490');
  assert.equal(p.attrs['aria-valuenow'], '490');
  assert.ok(!p.classes.has('resizing'));
  assert.equal(p.store['hive.ops.rail-width'], '640');
});

test('a drag stops at 280px and leaves the middle column 360px', () => {
  const p = page(1300);
  p.fire('pointerdown', { clientX: 400 });
  p.fire('pointermove', { clientX: 3000 });
  assert.equal(p.drawn(), 1300 - GAP - 360);
  p.fire('pointermove', { clientX: 0 });
  assert.equal(p.drawn(), 280);
});

test('a click without a move saves nothing', () => {
  const p = page(1300);
  p.fire('pointerdown', { clientX: 400 });
  p.fire('pointerup', { clientX: 400 });
  assert.equal(p.store[KEY], undefined);
  assert.equal(p.sized(), false);
});

test('Escape and a cancelled pointer both go back to the width before the drag', () => {
  for (const cancel of [p => p.fire('keydown', { key: 'Escape' }), p => p.fire('pointercancel', {})]) {
    const p = page(1300, '640');
    p.fire('pointerdown', { clientX: 700 });
    p.fire('pointermove', { clientX: 600 });
    assert.equal(p.drawn(), 540);
    cancel(p);
    p.fire('pointermove', { clientX: 500 });
    p.fire('pointerup', { clientX: 500 });
    assert.equal(p.drawn(), 640);
    assert.equal(p.store[KEY], '640');
  }
});

test('double-click and Reset layout both restore the default width', () => {
  for (const reset of [p => p.fire('dblclick', {}), p => p.ctx.opsResetLayout()]) {
    const p = page(1300, '640');
    reset(p);
    assert.equal(p.sized(), false);
    assert.equal(p.drawn(), 340);
    assert.equal(p.store[KEY], undefined);
  }
});

test('the arrow keys change the width by 20px and save it', () => {
  const p = page(1300);
  p.fire('keydown', { key: 'ArrowRight' });
  assert.equal(p.store[KEY], '360');
  p.fire('keydown', { key: 'ArrowLeft' });
  p.fire('keydown', { key: 'ArrowLeft' });
  assert.equal(p.drawn(), 320);
  assert.equal(p.attrs['aria-valuenow'], '320');
});

test('a saved width is capped in a small window and comes back in a large one', () => {
  const p = page(1300, '900');
  p.setRoom(800);
  assert.equal(p.attrs['aria-valuenow'], '416');
  // Asking for more than fits must not replace the saved width with the cap.
  p.fire('keydown', { key: 'ArrowRight' });
  p.fire('pointerdown', { clientX: 400 });
  p.fire('pointermove', { clientX: 500 });
  p.fire('pointerup', { clientX: 500 });
  assert.equal(p.store[KEY], '900');
  p.setRoom(1300);
  assert.equal(p.attrs['aria-valuenow'], '900');
});

test('dragging wider where there is no room does not shrink the default column', () => {
  const p = page(600);
  p.fire('pointerdown', { clientX: 400 });
  p.fire('pointermove', { clientX: 500 });
  p.fire('pointerup', { clientX: 500 });
  assert.equal(p.drawn(), 340);
  assert.equal(p.store[KEY], undefined);
});

test('a drag that returns to where it started changes and saves nothing', () => {
  // Default 340px above the cap, a saved width drawn at the cap, and plenty of room.
  for (const [room, saved] of [[600, undefined], [800, '900'], [1300, undefined], [1300, '640']]) {
    const p = page(room, saved);
    const before = p.drawn();
    p.fire('pointerdown', { clientX: 400 });
    p.fire('pointermove', { clientX: 380 });
    assert.ok(p.drawn() < before);
    p.fire('pointermove', { clientX: 400 });
    assert.equal(p.drawn(), before);
    p.fire('pointerup', { clientX: 400 });
    assert.equal(p.drawn(), before);
    assert.equal(p.store[KEY], saved);
  }
});

test('a width chosen where the cap is below 280px is saved as 280px and still read back', () => {
  const p = page(500);
  p.fire('keydown', { key: 'ArrowLeft' });
  assert.equal(p.drawn(), 500 / 2 - GAP);
  assert.equal(p.store[KEY], '280');
  assert.equal(page(500, p.store[KEY]).drawn(), 500 / 2 - GAP);
});
