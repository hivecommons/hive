// Skin engine boot link (RFC #22969 S-06): the resolve order, the per-device
// pick persistence and the invalid-ref fallback, exercised without a browser
// the same way account_identity.test.js loads its subject.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const read = (f) => fs.readFileSync(path.join(__dirname, 'static-src/js', f), 'utf8');

function loadEngine(globals) {
  const elements = {};
  const mk = (id) => {
    const el = {
      id: id, attrs: {}, disabled: false, removed: false,
      setAttribute(k, v) { this.attrs[k] = v; },
      getAttribute(k) { return this.attrs[k]; },
      remove() { this.removed = true; delete elements[this.id]; },
    };
    return el;
  };
  const defaults = {
    window: {},
    document: {
      head: { appendChild: (el) => { elements[el.id] = el; } },
      getElementById: (id) => elements[id] || null,
      createElement: () => mk('hive-skin-css'),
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
    fetch: () => Promise.resolve({ ok: false, json: () => Promise.resolve(null) }),
  };
  const ctx = vm.createContext(Object.assign(defaults, globals || {}));
  vm.runInContext(read('skin-engine.js') + '\nthis.resolve = hiveSkinResolve; this.select = hiveSkinSelect; this.selected = hiveSkinSelected; this.apply = hiveSkinApply; this.reset = hiveSkinReset;', ctx);
  ctx.elements = elements;
  return ctx;
}

test('resolve order: safe mode, try-on, stored pick, default', () => {
  const ctx = loadEngine();
  const resolve = ctx.resolve;

  // ?skin=off wins over everything and never persists.
  assert.deepEqual(resolve({ param: 'off', stored: 'hive/nord' }), { ref: 'off', safe: true, persist: false });
  // ?skin=<ref> is a try-on for the tab.
  assert.deepEqual(resolve({ param: 'hive/nord', stored: 'hive/cyberpunk' }), { ref: 'hive/nord', safe: false, persist: false });
  // The stored per-device pick applies when viewer choice is on.
  assert.deepEqual(resolve({ param: '', stored: 'hive/nord' }), { ref: 'hive/nord', safe: false, persist: true });
  assert.deepEqual(resolve({ param: '', stored: 'clubanderson/honey-amp@1.2.0' }), { ref: 'clubanderson/honey-amp@1.2.0', safe: false, persist: true });
  // No param and no pick: the server-rendered default, nothing to do.
  assert.deepEqual(resolve({ param: '', stored: '' }), { ref: '', safe: false, persist: false });
  // viewer_choice off locks everyone to the hive default.
  assert.deepEqual(resolve({ param: '', stored: 'hive/nord', viewerChoice: false }), { ref: '', safe: false, persist: false });
  // A shared surface (kiosk/display) never applies one person's pick.
  assert.deepEqual(resolve({ param: '', stored: 'hive/nord', sharedSurface: true }), { ref: '', safe: false, persist: false });
  // An invalid stored ref falls back to the default rather than 404ing CSS.
  assert.deepEqual(resolve({ param: '', stored: '../../etc/passwd' }), { ref: '', safe: false, persist: false });
  assert.deepEqual(resolve({ param: '', stored: 'not a ref' }), { ref: '', safe: false, persist: false });
  // A bare theme id (the ?theme= alias) is a valid ref.
  assert.deepEqual(resolve({ param: '', stored: 'nord' }), { ref: 'nord', safe: false, persist: true });
});

test('pick persists per hive id and clears per device', () => {
  const ctx = loadEngine();
  ctx.window._lastStatus = { hiveId: 'hive-abc123' };
  assert.equal(ctx.select('hive/nord'), true);
  assert.equal(ctx.selected(), 'hive/nord');
  assert.equal(ctx.localStorage.getItem('hive.skin.selected.hive-abc123'), 'hive/nord');

  // The boot prefix scan finds the pick before the status stream names the hive.
  const boot = loadEngine();
  boot.localStorage.setItem('hive.skin.selected.hive-abc123', 'hive/nord');
  assert.equal(boot.selected(), 'hive/nord');

  ctx.reset();
  assert.equal(ctx.selected(), '');
  assert.equal(ctx.localStorage.getItem('hive.skin.selected.hive-abc123'), null);
});

test('select refuses malformed refs, empty resets', () => {
  const ctx = loadEngine();
  ctx.window._lastStatus = { hiveId: 'hive-abc123' };
  assert.equal(ctx.select('hive/nord'), true);
  assert.equal(ctx.select('<script>'), false);
  assert.equal(ctx.selected(), 'hive/nord', 'a refused ref keeps the previous pick');
  assert.equal(ctx.select(''), true);
  assert.equal(ctx.selected(), '');
});

test('apply builds the skin link and falls back on error', () => {
  const ctx = loadEngine();
  const theme = { attrs: {}, disabled: false, setAttribute(k, v) { this.attrs[k] = v; }, getAttribute(k) { return this.attrs[k]; } };
  ctx.elements['hive-theme-css'] = theme;
  assert.equal(ctx.apply('hive/nord'), true);
  const link = ctx.elements['hive-skin-css'];
  assert.ok(link, 'skin link created');
  assert.equal(link.attrs.href, '/api/skin.css?skin=hive%2Fnord&surface=spoke');
  assert.equal(theme.disabled, true, 'the theme link steps aside for the skin link');

  // Swapping to the same look is a no-op; a different look rewrites the href.
  assert.equal(ctx.apply('hive/nord'), true);
  assert.equal(ctx.apply('hive/cyberpunk'), true);
  assert.equal(link.attrs.href, '/api/skin.css?skin=hive%2Fcyberpunk&surface=spoke');

  // A skin that fails to load restores the default and clears the pick.
  ctx.window._lastStatus = { hiveId: 'hive-abc123' };
  ctx.select('hive/nord');
  link.onerror();
  assert.equal(link.removed, true, 'failed skin link removed');
  assert.equal(theme.disabled, false, 'theme link restored');
  assert.equal(ctx.selected(), '');

  // Malformed refs are refused outright.
  assert.equal(ctx.apply('bad ref'), false);
});
