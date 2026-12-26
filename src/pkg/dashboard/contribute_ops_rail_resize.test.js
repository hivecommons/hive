'use strict';

// On wide screens the Live Activity log is resized by dragging its left edge.
// The width is kept in hive.ops.rail-width, at least 300px and at most half the window.
const { test } = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const source = fs.readFileSync(path.join(__dirname, 'contribute_landing.go'), 'utf8');
const KEY = 'hive.ops.rail-width';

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

function page(innerWidth, saved) {
  const store = {};
  if (saved !== undefined) store[KEY] = saved;
  const props = {}, classes = new Set(), on = {}, attrs = {};
  const ctx = {
    OPS_RAIL_WIDTH_KEY: KEY,
    OPS_RAIL_WIDTH_MIN: 300,
    OPS_RAIL_WIDTH_STEP: 20,
    opsRailDrag: null,
    window: { innerWidth },
    localStorage: { getItem: k => (k in store ? store[k] : null), setItem: (k, v) => { store[k] = String(v); }, removeItem: k => { delete store[k]; } },
  };
  const rail = {
    style: { setProperty: (k, v) => { props[k] = v; }, removeProperty: k => { delete props[k]; } },
    classList: { add: c => classes.add(c), remove: c => classes.delete(c) },
    getBoundingClientRect: () => ({ width: parseInt(props['--ops-rail-w'], 10) || 420 }),
  };
  const handle = {
    addEventListener: (type, fn) => { on[type] = fn; },
    setAttribute: (k, v) => { attrs[k] = v; },
    setPointerCapture: () => {},
    focus: () => {},
  };
  ctx.document = { getElementById: id => ({ 'ops-rail': rail, 'ops-rail-resize': handle })[id] || null };
  vm.runInNewContext(['opsRailWidthMax', 'opsRailWidthDefault', 'opsRailWidthRead', 'opsRailWidthWrite', 'opsRailWidthClamp', 'opsRailWidthApply', 'opsRailWidthReset', 'initOpsRailResize'].map(extract).join('\n'), ctx);
  ctx.initOpsRailResize();
  const fire = (type, ev) => on[type](Object.assign({ button: 0, pointerId: 1, preventDefault: () => {} }, ev));
  return { ctx, store, props, classes, attrs, fire, width: () => props['--ops-rail-w'] };
}

test('with nothing saved the stylesheet default is used and nothing is written', () => {
  const p = page(1920);
  assert.equal(p.width(), undefined);
  assert.equal(p.attrs['aria-valuenow'], '420');
  assert.deepEqual(p.store, {});
});

test('a saved width is applied on load', () => {
  assert.equal(page(1920, '640').width(), '640px');
});

test('a broken or too small saved width is ignored', () => {
  assert.equal(page(1920, 'abc').width(), undefined);
  assert.equal(page(1920, '12').width(), undefined);
});

test('dragging the edge left widens the log and saves the width on release', () => {
  const p = page(1920);
  p.fire('pointerdown', { clientX: 1000 });
  assert.ok(p.classes.has('resizing'));
  p.fire('pointermove', { clientX: 850 });
  assert.equal(p.width(), '570px');
  assert.equal(p.store[KEY], undefined);
  p.fire('pointerup', { clientX: 850 });
  assert.equal(p.store[KEY], '570');
  assert.ok(!p.classes.has('resizing'));
});

test('a drag stops at 300px and at half the window', () => {
  const p = page(1920);
  p.fire('pointerdown', { clientX: 1000 });
  p.fire('pointermove', { clientX: 0 });
  assert.equal(p.width(), '960px');
  p.fire('pointermove', { clientX: 1900 });
  assert.equal(p.width(), '300px');
});

test('a click without a move saves nothing', () => {
  const p = page(1920);
  p.fire('pointerdown', { clientX: 1000 });
  p.fire('pointerup', { clientX: 1000 });
  assert.deepEqual(p.store, {});
});

test('a cancelled drag goes back to the saved width', () => {
  const p = page(1920, '640');
  p.fire('pointerdown', { clientX: 1000 });
  p.fire('pointermove', { clientX: 900 });
  p.fire('pointercancel', {});
  assert.equal(p.width(), '640px');
  assert.equal(p.store[KEY], '640');
});

test('double-click removes the saved width', () => {
  const p = page(1920, '640');
  p.fire('dblclick', {});
  assert.equal(p.width(), undefined);
  assert.deepEqual(p.store, {});
});

test('the arrow keys change the width by 20px and save it', () => {
  const p = page(1920);
  p.fire('keydown', { key: 'ArrowLeft' });
  assert.equal(p.store[KEY], '440');
  p.fire('keydown', { key: 'ArrowRight' });
  p.fire('keydown', { key: 'ArrowRight' });
  assert.equal(p.width(), '400px');
  assert.equal(p.attrs['aria-valuenow'], '400');
});

test('loading in a small window keeps the saved width for the next large one', () => {
  const p = page(1100, '900');
  assert.equal(p.store[KEY], '900');
  assert.equal(p.attrs['aria-valuenow'], '550');
});
