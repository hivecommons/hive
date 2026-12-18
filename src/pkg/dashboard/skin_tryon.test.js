// ?skin= try-on bar (RFC #22969 S-10, issue #23020): the URL helpers and the
// bar markup js/skins.js renders, exercised without a browser the same way
// skin_engine.test.js loads its subject.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const read = (f) => fs.readFileSync(path.join(__dirname, 'static-src/js', f), 'utf8');

// The same ref shape the engine enforces; stubbed onto window so the helpers
// under test take the same second opinion they take in the browser.
const ENGINE_REF_SHAPE = /^[A-Za-z0-9-]{1,39}(\/[A-Za-z0-9-]{2,48}(@[0-9A-Za-z.+~-]+)?)?$/;

function loadRuntime(globals) {
  const elements = {};
  const defaults = {
    URL,
    window: { hiveSkinValidRef: (ref) => ENGINE_REF_SHAPE.test(String(ref || '')) },
    document: {
      readyState: 'loading',
      addEventListener: () => {},
      getElementById: (id) => elements[id] || null,
      createElement: () => ({ id: '', className: '', attrs: {}, setAttribute(k, v) { this.attrs[k] = v; }, appendChild: () => {}, }),
      documentElement: { setAttribute: () => {}, removeAttribute: () => {} },
    },
    navigator: {},
    history: { replaceState: () => {} },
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
  vm.runInContext(read('skins.js') + '\nthis.paramFor = window.hiveSkinTryOnParamFor; this.refFor = window.hiveSkinTryOnRefFor; this.barHTML = window.hiveSkinTryOnBarHTML; this.strip = window.hiveSkinStripTryOnParam; this.state = window.hiveSkinState;', ctx);
  ctx.elements = elements;
  return ctx;
}

test('try-on param: extraction, safe mode and invalid refs', () => {
  const ctx = loadRuntime();
  assert.equal(ctx.paramFor('https://hive.example/?skin=hive%2Fnord'), 'hive/nord');
  assert.equal(ctx.paramFor('https://hive.example/?skin=clubanderson%2Fhoney-amp%401.2.0'), 'clubanderson/honey-amp@1.2.0');
  assert.equal(ctx.paramFor('https://hive.example/'), '');

  // Safe mode has its own affordance: never a try-on bar.
  assert.equal(ctx.refFor('https://hive.example/?skin=off'), '');
  assert.equal(ctx.refFor('https://hive.example/'), '');
  // A ref the engine would refuse never raises the bar.
  assert.equal(ctx.refFor('https://hive.example/?skin=..%2Fetc%2Fpasswd'), '');
  assert.equal(ctx.refFor('https://hive.example/?skin=not+a+ref'), '');
  assert.equal(ctx.refFor('https://hive.example/?skin=hive%2Fnord'), 'hive/nord');
});

test('try-on bar markup: copy, apply, dismiss; viewer_choice drops Apply', () => {
  const ctx = loadRuntime();
  // Nothing renders without a try-on.
  assert.equal(ctx.barHTML('', '', true), '');
  assert.equal(ctx.barHTML('off', '', true), '');

  const html = ctx.barHTML('hive/nord', 'Nord', true);
  assert.match(html, /Trying on/);
  assert.match(html, /<strong>Nord<\/strong>/);
  assert.match(html, /data-action="hiveSkinTryOnCopy"/);
  assert.match(html, /Copy skin link/);
  assert.match(html, /data-action="hiveSkinTryOnApply"/);
  assert.match(html, /data-action="hiveSkinTryOnDismiss"/);
  assert.match(html, /nothing saved/);

  // A hive with viewer_choice off keeps Copy and Dismiss (sharing and leaving
  // a preview change nothing stored) but offers no Apply the server refuses.
  const pinned = ctx.barHTML('hive/nord', 'Nord', false);
  assert.doesNotMatch(pinned, /hiveSkinTryOnApply/);
  assert.match(pinned, /hiveSkinTryOnCopy/);
  assert.match(pinned, /hiveSkinTryOnDismiss/);

  // Without a catalogue name the raw ref stands in.
  assert.match(ctx.barHTML('hive/nord', '', true), /<strong>hive\/nord<\/strong>/);
});

test('stripping the param keeps every other query field and the hash', () => {
  const ctx = loadRuntime();
  assert.equal(ctx.strip('https://hive.example/?skin=hive%2Fnord&view=tracker'), '/?view=tracker');
  assert.equal(ctx.strip('https://hive.example/?view=tracker&skin=off#agents'), '/?view=tracker#agents');
  assert.equal(ctx.strip('https://hive.example/?view=tracker'), '/?view=tracker');
  assert.equal(ctx.strip('https://hive.example/'), '/');
});
