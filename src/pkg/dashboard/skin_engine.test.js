// Skin engine boot link (RFC #22969 S-06): the resolve order, the per-device
// pick persistence and the invalid-ref fallback, exercised without a browser
// the same way account_identity.test.js loads its subject.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const read = (f) => fs.readFileSync(path.join(__dirname, 'static-src/js', f), 'utf8');

// The engine runs in a vm realm, so its objects carry that realm's
// Object.prototype and deepStrictEqual (which compares prototypes) can never
// match a same-looking object from this realm. Compare the JSON instead; the
// engine builds its result objects with a fixed key order.
const sameJson = (a, b) => assert.equal(JSON.stringify(a), JSON.stringify(b));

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
  // The engine attaches its API to window (it runs inside the dashboard's
  // shared script scope), so reach it through window, not bare identifiers.
  vm.runInContext(read('skin-engine.js') + '\nthis.resolve = window.hiveSkinResolve; this.select = window.hiveSkinSelect; this.selected = window.hiveSkinSelected; this.apply = window.hiveSkinApply; this.reset = window.hiveSkinReset; this.current = window.hiveSkinCurrent; this.unapply = window.hiveSkinUnapply; this.validRef = window.hiveSkinValidRef;', ctx);
  ctx.elements = elements;
  return ctx;
}

test('resolve order: safe mode, try-on, stored pick, default', () => {
  const ctx = loadEngine();
  const resolve = ctx.resolve;

  // ?skin=off wins over everything and never persists.
  sameJson(resolve({ param: 'off', stored: 'hive/nord' }), { ref: 'off', safe: true, persist: false });
  // ?skin=<ref> is a try-on for the tab.
  sameJson(resolve({ param: 'hive/nord', stored: 'hive/cyberpunk' }), { ref: 'hive/nord', safe: false, persist: false });
  // The stored per-device pick applies when viewer choice is on.
  sameJson(resolve({ param: '', stored: 'hive/nord' }), { ref: 'hive/nord', safe: false, persist: true });
  sameJson(resolve({ param: '', stored: 'clubanderson/honey-amp@1.2.0' }), { ref: 'clubanderson/honey-amp@1.2.0', safe: false, persist: true });
  // No param and no pick: the server-rendered default, nothing to do.
  sameJson(resolve({ param: '', stored: '' }), { ref: '', safe: false, persist: false });
  // viewer_choice off locks everyone to the hive default.
  sameJson(resolve({ param: '', stored: 'hive/nord', viewerChoice: false }), { ref: '', safe: false, persist: false });
  // A shared surface (kiosk/display) never applies one person's pick.
  sameJson(resolve({ param: '', stored: 'hive/nord', sharedSurface: true }), { ref: '', safe: false, persist: false });
  // An invalid stored ref falls back to the default rather than 404ing CSS.
  sameJson(resolve({ param: '', stored: '../../etc/passwd' }), { ref: '', safe: false, persist: false });
  sameJson(resolve({ param: '', stored: 'not a ref' }), { ref: '', safe: false, persist: false });
  // A bare theme id (the ?theme= alias) is a valid ref.
  sameJson(resolve({ param: '', stored: 'nord' }), { ref: 'nord', safe: false, persist: true });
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

test('the loaded skin sheet drops the stale pre-paint sheet', () => {
  const ctx = loadEngine();
  let dropped = 0;
  ctx.window.hiveSkinDropBootStyle = () => { dropped++; };
  assert.equal(ctx.apply('hive/nord'), true);
  const link = ctx.elements['hive-skin-css'];
  // Until the new sheet parses, the cached sheet is the only paint; dropping
  // it earlier would flash the default look.
  assert.equal(dropped, 0, 'the pre-paint sheet survives until the new one loads');
  link.onload();
  assert.equal(dropped, 1, 'the applied sheet replaces the pre-paint sheet');
});

test('unapply drops the skin link but keeps the stored pick (S-10 dismiss)', () => {
  const ctx = loadEngine();
  const theme = { attrs: {}, disabled: false, setAttribute(k, v) { this.attrs[k] = v; }, getAttribute(k) { return this.attrs[k]; } };
  ctx.elements['hive-theme-css'] = theme;
  ctx.window._lastStatus = { hiveId: 'hive-abc123' };
  ctx.select('hive/nord');
  assert.ok(ctx.elements['hive-skin-css'], 'skin link created');

  // A dismissed try-on (or any runtime hand-back) removes the link and
  // restores the theme link, but the pick survives for the next boot.
  ctx.unapply();
  assert.equal(ctx.elements['hive-skin-css'], undefined, 'skin link removed');
  assert.equal(theme.disabled, false, 'theme link restored');
  assert.equal(ctx.selected(), 'hive/nord', 'the stored pick survives unapply');

  // reset still clears the pick, unlike unapply.
  ctx.apply('hive/nord');
  ctx.reset();
  assert.equal(ctx.selected(), '');
});

test('validRef is shared with the try-on bar and gallery', () => {
  const ctx = loadEngine();
  assert.equal(ctx.validRef('hive/nord'), true);
  assert.equal(ctx.validRef('clubanderson/honey-amp@1.2.0'), true);
  assert.equal(ctx.validRef('nord'), true);
  assert.equal(ctx.validRef('off'), true, 'safe mode is a valid param the caller excludes itself');
  assert.equal(ctx.validRef(''), false);
  assert.equal(ctx.validRef('../../etc/passwd'), false);
  assert.equal(ctx.validRef('not a ref'), false);
});
