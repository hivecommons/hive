'use strict';

// On narrow screens the Live Activity rail moves like an Operations card and
// remembers its slot in hive.ops.rail-slot; wide screens keep it in #ops-shell.
const { test } = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const source = fs.readFileSync(path.join(__dirname, 'contribute_landing.go'), 'utf8');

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

class El {
  constructor(attrs) { this.attrs = Object.assign({}, attrs); this.children = []; this.parentElement = null; this.id = this.attrs.id || ''; }
  getAttribute(k) { return k in this.attrs ? this.attrs[k] : null; }
  hasAttribute(k) { return k in this.attrs; }
  get firstElementChild() { return this.children[0] || null; }
  get previousElementSibling() { const p = this.parentElement; if (!p) return null; const i = p.children.indexOf(this); return i > 0 ? p.children[i - 1] : null; }
  get nextElementSibling() { const p = this.parentElement; if (!p) return null; return p.children[p.children.indexOf(this) + 1] || null; }
  detach() { const p = this.parentElement; if (p) { p.children.splice(p.children.indexOf(this), 1); this.parentElement = null; } }
  appendChild(c) { c.detach(); c.parentElement = this; this.children.push(c); return c; }
  insertBefore(c, ref) { if (ref === c) return c; if (!ref) return this.appendChild(c); c.detach(); c.parentElement = this; this.children.splice(this.children.indexOf(ref), 0, c); return c; }
  insertAdjacentElement(where, c) { assert.equal(where, 'afterend'); const next = this.nextElementSibling; if (next) this.parentElement.insertBefore(c, next); else this.parentElement.appendChild(c); return c; }
}

function page(narrow, slot) {
  const shell = new El({ id: 'ops-shell' });
  const main = new El({});
  const regions = { left: new El({ 'data-ops-region': 'left' }), main: new El({ 'data-ops-region': 'main' }), wide: new El({ 'data-ops-region': 'wide' }) };
  for (const id of ['clankers', 'pipeline']) regions.left.appendChild(new El({ 'data-ops-card': id }));
  for (const id of ['mine', 'work', 'triage']) regions.main.appendChild(new El({ 'data-ops-card': id }));
  main.appendChild(regions.left); main.appendChild(regions.main); main.appendChild(regions.wide);
  const rail = new El({ id: 'ops-rail', 'data-ops-card': 'log' });
  shell.appendChild(main); shell.appendChild(rail);
  const all = [shell, rail, ...regions.left.children, ...regions.main.children];
  const store = {};
  if (slot) store['hive.ops.rail-slot'] = JSON.stringify(slot);
  const ctx = {
    OPS_LAYOUT_REGIONS: ['left', 'main', 'wide'],
    OPS_RAIL_SLOT_KEY: 'hive.ops.rail-slot',
    window: { matchMedia: () => ({ matches: narrow }) },
    localStorage: { getItem: k => (k in store ? store[k] : null), setItem: (k, v) => { store[k] = String(v); }, removeItem: k => { delete store[k]; } },
    document: {
      getElementById: id => all.find(e => e.id === id) || null,
      querySelector: sel => {
        let m = /^\[data-ops-region="([^"]+)"\]$/.exec(sel);
        if (m) return regions[m[1]] || null;
        m = /^\[data-ops-card="([^"]+)"\]$/.exec(sel);
        if (m) return all.find(e => e.getAttribute('data-ops-card') === m[1]) || null;
        throw new Error('unexpected selector ' + sel);
      },
    },
  };
  vm.runInNewContext(['opsRegionEl', 'opsCardEl', 'opsRailNarrow', 'opsRailSlotNow', 'opsRailReadSlot', 'opsRailWriteSlot', 'opsRailPlace'].map(extract).join('\n'), ctx);
  return { ctx, shell, rail, regions, store };
}
const ids = region => region.children.map(c => c.getAttribute('data-ops-card'));

test('a wide screen keeps the rail in the shell even with a saved slot', () => {
  const p = page(false, { region: 'main', after: 'mine' });
  p.ctx.opsRailPlace();
  assert.equal(p.rail.parentElement, p.shell);
  assert.equal(p.ctx.opsRailSlotNow(), null);
});

test('a narrow screen with no saved slot puts the rail at the end of the wide region', () => {
  const p = page(true);
  p.ctx.opsRailPlace();
  assert.deepEqual(ids(p.regions.wide), ['log']);
});

test('a narrow screen restores the saved slot after its card', () => {
  const p = page(true, { region: 'main', after: 'mine' });
  p.ctx.opsRailPlace();
  assert.deepEqual(ids(p.regions.main), ['mine', 'log', 'work', 'triage']);
});

test('after:null puts the rail first in its region', () => {
  const p = page(true, { region: 'left', after: null });
  p.ctx.opsRailPlace();
  assert.deepEqual(ids(p.regions.left), ['log', 'clankers', 'pipeline']);
});

test('a missing after card puts the rail at the end of its region', () => {
  const p = page(true, { region: 'main', after: 'gone' });
  p.ctx.opsRailPlace();
  assert.deepEqual(ids(p.regions.main), ['mine', 'work', 'triage', 'log']);
});

test('an unknown saved region falls back to the default slot', () => {
  const p = page(true, { region: 'nowhere', after: null });
  p.ctx.opsRailPlace();
  assert.deepEqual(ids(p.regions.wide), ['log']);
});

test('writing the slot records where the rail now is', () => {
  const p = page(true);
  p.ctx.opsRailPlace();
  p.regions.main.insertBefore(p.rail, p.regions.main.children[1]);
  p.ctx.opsRailWriteSlot();
  assert.deepEqual(JSON.parse(p.store['hive.ops.rail-slot']), { region: 'main', after: 'mine' });
});

test('widening the screen returns the rail to the end of the shell', () => {
  const p = page(true, { region: 'main', after: 'mine' });
  p.ctx.opsRailPlace();
  assert.equal(p.rail.parentElement, p.regions.main);
  p.ctx.window.matchMedia = () => ({ matches: false });
  p.ctx.opsRailPlace();
  assert.equal(p.rail.parentElement, p.shell);
  assert.equal(p.shell.children[p.shell.children.length - 1], p.rail);
});
