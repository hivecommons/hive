// Skin layout sync (RFC #22969 S-17): hiveSkinApplyLayout fetches the
// compiled snapshot and hands it to the dashboard apply, re-applies only
// when the skin or its digest changes, never applies an identity snapshot
// (a look-only skin must not reset a viewer's arrangement), and always
// carries the widget chart preferences and the lock_layout policy.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const read = (f) => fs.readFileSync(path.join(__dirname, 'static-src/js', f), 'utf8');

const TEMPLATE = ['overview-section', 'governor', 'runs-section', 'pr-throughput-section', 'repos-section', 'faq-section'];

function layoutPayload(snapshot, extra) {
  return Object.assign({
    skin: { id: 'clubanderson/honey-amp', name: 'Honey Amp', version: '1.2.0', digest: 'sha256:' + 'a'.repeat(64) },
    surface: 'spoke', ff: 'base', lock_layout: false, snapshot,
  }, extra || {});
}
const identitySnapshot = () => ({ v: 1, layout: { v: 1, main: TEMPLATE.slice() }, collapsed: {}, hidden: {} });
const arrangingSnapshot = () => ({
  v: 1,
  layout: { v: 1, main: ['overview-section', 'faq-section', 'governor', 'runs-section', 'pr-throughput-section', 'repos-section'] },
  collapsed: { 'faq-section': true }, hidden: {},
  spans: { 'pr-throughput-section': 'half' }, regions: { aside: ['repos-section'] },
  widgets: { 'throughput.trend': { chart: 'bars' } },
});

function loadEngine(overrides) {
  const applied = [];
  const marked = [];
  const locked = [];
  let prefs = null;
  const state = {
    window: {},
    document: {
      head: { appendChild: () => {} },
      getElementById: () => null,
      createElement: () => ({ setAttribute: () => {}, getAttribute: () => null }),
      addEventListener: () => {},
    },
    localStorage: {
      _s: {},
      getItem(k) { return Object.prototype.hasOwnProperty.call(this._s, k) ? this._s[k] : null; },
      setItem(k, v) { this._s[k] = String(v); },
      removeItem(k) { delete this._s[k]; },
      key(i) { return Object.keys(this._s)[i] || null; },
      get length() { return Object.keys(this._s).length; },
    },
    fetch: () => Promise.resolve({ ok: true, json: () => Promise.resolve(layoutPayload(identitySnapshot())) }),
    // Dashboard-side stubs the layout sync hands off to.
    DASHBOARD_LAYOUT_TEMPLATE: { main: TEMPLATE },
    dashboardApplySnapshotState: (snap) => { applied.push(snap); },
    dashboardMarkAppliedLayout: (kind, name, id, snap) => { marked.push({ kind, name, id, snap }); },
    dashboardSetLayoutLocked: (v) => { locked.push(v); },
    hiveSkinWidgetPrefs: (p) => { if (arguments.length > 0 && p !== undefined) prefs = p; return prefs || {}; },
  };
  const ctx = vm.createContext(Object.assign(state, overrides || {}));
  // skin-engine reaches widget prefs through window.*; expose the stub there.
  state.window.hiveSkinWidgetPrefs = state.hiveSkinWidgetPrefs;
  state.window.DASHBOARD_LAYOUT_TEMPLATE = state.DASHBOARD_LAYOUT_TEMPLATE;
  vm.runInContext(read('skin-engine.js') + '\nthis.applyLayout = window.hiveSkinApplyLayout; this.select = window.hiveSkinSelect;', ctx);
  ctx.applied = applied;
  ctx.marked = marked;
  ctx.locked = locked;
  return ctx;
}

test('an identity snapshot is never applied, but prefs and lock still land', async () => {
  const ctx = loadEngine();
  await ctx.applyLayout('clubanderson/honey-amp');
  assert.equal(ctx.applied.length, 0, 'a look-only skin must not touch the arrangement');
  assert.equal(ctx.marked.length, 0);
  // The lock policy and (empty) widget prefs still sync.
  assert.deepEqual(ctx.locked, [false]);
});

test('an arranging snapshot applies once and marks the skin as the applied layout', async () => {
  const snap = arrangingSnapshot();
  const ctx = loadEngine({ fetch: () => Promise.resolve({ ok: true, json: () => Promise.resolve(layoutPayload(snap)) }) });
  await ctx.applyLayout('clubanderson/honey-amp');
  assert.equal(ctx.applied.length, 1, 'the compiled snapshot must reach dashboardApplySnapshotState');
  assert.equal(ctx.marked.length, 1);
  assert.equal(ctx.marked[0].kind, 'skin');
  assert.equal(ctx.marked[0].name, 'Honey Amp');
  assert.equal(ctx.marked[0].snap.layout.main[1], 'faq-section');

  // Same skin, same digest: no re-apply, so the viewer's tweaks survive.
  await ctx.applyLayout('clubanderson/honey-amp');
  assert.equal(ctx.applied.length, 1);

  // A new digest (the skin updated) re-applies.
  const ctx2 = loadEngine({ fetch: () => Promise.resolve({ ok: true, json: () => Promise.resolve(layoutPayload(snap, { skin: { id: 'clubanderson/honey-amp', name: 'Honey Amp', version: '1.3.0', digest: 'sha256:' + 'b'.repeat(64) } })) }) });
  await ctx2.applyLayout('clubanderson/honey-amp');
  assert.equal(ctx2.applied.length, 1);
  await ctx2.applyLayout('clubanderson/honey-amp');
  assert.equal(ctx2.applied.length, 1);
});

test('lock_layout and widget chart prefs come through on every sync', async () => {
  const snap = arrangingSnapshot();
  const ctx = loadEngine({ fetch: () => Promise.resolve({ ok: true, json: () => Promise.resolve(layoutPayload(snap, { lock_layout: true })) }) });
  await ctx.applyLayout('clubanderson/honey-amp');
  assert.deepEqual(ctx.locked, [true]);
  const prefs = ctx.hiveSkinWidgetPrefs();
  assert.equal(prefs['throughput.trend'].chart, 'bars');
});

test('a failed layout fetch never breaks the page', async () => {
  const ctx = loadEngine({ fetch: () => Promise.reject(new Error('offline')) });
  const ok = await ctx.applyLayout('clubanderson/honey-amp');
  assert.equal(ok, false);
  assert.equal(ctx.applied.length, 0);
});

test('hiveSkinSelect applies the layout after the stylesheet', async () => {
  const snap = arrangingSnapshot();
  const ctx = loadEngine({ fetch: () => Promise.resolve({ ok: true, json: () => Promise.resolve(layoutPayload(snap)) }) });
  ctx.select('clubanderson/honey-amp');
  await new Promise((r) => setTimeout(r, 0));
  assert.equal(ctx.applied.length, 1, 'selecting a skin applies its arrangement');
});
