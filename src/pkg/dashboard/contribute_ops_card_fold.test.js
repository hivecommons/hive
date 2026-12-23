'use strict';

// Every Operations card without its own data-ops-section toggle gets a fold
// button; folded card ids persist in hive.ops.folded.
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
  constructor(tag, attrs, text) {
    this.tagName = tag.toUpperCase(); this.attrs = Object.assign({}, attrs); this.children = []; this.parentElement = null; this.textContent = text || ''; this.listeners = {};
    const el = this;
    this.classList = {
      contains: c => el.cls().includes(c),
      toggle: (c, on) => { const s = new Set(el.cls()); if (on === undefined) on = !s.has(c); if (on) s.add(c); else s.delete(c); el.attrs.class = [...s].join(' '); return on; },
    };
  }
  cls() { return (this.attrs.class || '').split(/\s+/).filter(Boolean); }
  set className(v) { this.attrs.class = v; }
  get className() { return this.attrs.class || ''; }
  getAttribute(k) { return k in this.attrs ? this.attrs[k] : null; }
  setAttribute(k, v) { this.attrs[k] = String(v); }
  hasAttribute(k) { return k in this.attrs; }
  appendChild(c) { c.parentElement = this; this.children.push(c); return c; }
  addEventListener(ev, fn) { (this.listeners[ev] = this.listeners[ev] || []).push(fn); }
  click() { (this.listeners.click || []).forEach(fn => fn()); }
  matches(simple) {
    if (simple.startsWith('.')) return this.cls().includes(simple.slice(1));
    if (simple.startsWith('[')) return this.hasAttribute(simple.slice(1, -1));
    return this.tagName === simple.toUpperCase();
  }
  descendants() { const out = []; for (const c of this.children) out.push(c, ...c.descendants()); return out; }
  querySelectorAll(sel) {
    const out = [];
    for (const part of sel.split(',').map(s => s.trim())) {
      const m = /^:scope > (\S+)$/.exec(part);
      if (m) { out.push(...this.children.filter(c => c.matches(m[1]))); continue; }
      const [a, b] = part.split(/\s+/);
      const first = this.descendants().filter(d => d.matches(a));
      if (b === undefined) out.push(...first);
      else first.forEach(d => out.push(...d.descendants().filter(x => x.matches(b))));
    }
    return out;
  }
  querySelector(sel) { return this.querySelectorAll(sel)[0] || null; }
}

function card(id, headKids) {
  const c = new El('div', { class: 'ops-card', 'data-ops-card': id });
  const head = c.appendChild(new El('div', { class: 'ops-card-head' }));
  headKids.forEach(k => head.appendChild(k));
  c.appendChild(new El('div', { class: 'body' }));
  return c;
}

function page(stored) {
  const work = card('work', [new El('button', { class: 'ops-grip', 'data-ops-grip': '' }), new El('h3', {}, 'Fleet work'), new El('span', { class: 'ops-card-count' })]);
  const pipeline = card('pipeline', [new El('h3', {}, 'Pipeline & policy')]);
  const models = card('models', [new El('button', { class: 'ops-card-collapse-toggle', 'data-ops-section': 'effective-models-card' }), new El('span', { class: 'ops-card-title' }, 'Most effective models')]);
  const cards = [work, pipeline, models];
  const store = {};
  if (stored !== undefined) store['hive.ops.folded'] = stored;
  const ctx = {
    OPS_FOLD_KEY: 'hive.ops.folded',
    opsCardFoldingInit: false,
    localStorage: { getItem: k => (k in store ? store[k] : null), setItem: (k, v) => { store[k] = String(v); }, removeItem: k => { delete store[k]; } },
    document: {
      createElement: tag => new El(tag, {}),
      querySelectorAll: sel => { assert.equal(sel, '.ops-card[data-ops-card]'); return cards; },
    },
  };
  vm.runInNewContext(['opsLayoutCardName', 'opsFoldRead', 'opsFoldWrite', 'opsFoldApply', 'opsFoldToggle', 'initOpsCardFolding'].map(extract).join('\n'), ctx);
  return { ctx, work, pipeline, models, store };
}
const foldBtn = c => c.querySelector('.ops-fold');

test('every card without its own toggle gets exactly one fold button', () => {
  const p = page();
  p.ctx.initOpsCardFolding();
  assert.equal(p.work.querySelectorAll('.ops-fold').length, 1);
  assert.equal(p.pipeline.querySelectorAll('.ops-fold').length, 1);
  assert.equal(p.models.querySelectorAll('.ops-fold').length, 0);
  assert.equal(foldBtn(p.work).getAttribute('aria-expanded'), 'true');
  assert.equal(foldBtn(p.work).getAttribute('aria-label'), 'Collapse Fleet work card');
});

test('clicking folds the card and remembers it', () => {
  const p = page();
  p.ctx.initOpsCardFolding();
  foldBtn(p.work).click();
  assert.equal(p.work.classList.contains('ops-card-folded'), true);
  assert.deepEqual(JSON.parse(p.store['hive.ops.folded']), ['work']);
  assert.equal(foldBtn(p.work).getAttribute('aria-expanded'), 'false');
  assert.equal(foldBtn(p.work).getAttribute('aria-label'), 'Expand Fleet work card');
  assert.equal(foldBtn(p.work).querySelector('.section-chevron').classList.contains('collapsed'), true);
});

test('clicking again unfolds the card and clears the key', () => {
  const p = page();
  p.ctx.initOpsCardFolding();
  foldBtn(p.work).click();
  foldBtn(p.work).click();
  assert.equal(p.work.classList.contains('ops-card-folded'), false);
  assert.equal('hive.ops.folded' in p.store, false);
});

test('a saved fold is applied on load', () => {
  const p = page('["pipeline"]');
  p.ctx.initOpsCardFolding();
  assert.equal(p.pipeline.classList.contains('ops-card-folded'), true);
  assert.equal(p.work.classList.contains('ops-card-folded'), false);
  assert.equal(foldBtn(p.pipeline).getAttribute('aria-expanded'), 'false');
});

test('bad stored JSON folds nothing', () => {
  const p = page('{');
  p.ctx.initOpsCardFolding();
  assert.equal(p.work.classList.contains('ops-card-folded'), false);
  assert.equal(p.pipeline.classList.contains('ops-card-folded'), false);
});

test('init runs only once', () => {
  const p = page();
  p.ctx.initOpsCardFolding();
  p.ctx.initOpsCardFolding();
  assert.equal(p.work.querySelectorAll('.ops-fold').length, 1);
});
