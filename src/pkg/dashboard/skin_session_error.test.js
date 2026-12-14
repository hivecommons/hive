// The skins quick switcher and an expired session: a rejected fetch (the
// browser's own "Load failed" / "Failed to fetch") must reach the dashboard's
// shared session funnel and offer Sign in, never echo the raw rejection text;
// a genuine 4xx keeps the server's error text; a normal pick still applies.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const read = (f) => fs.readFileSync(path.join(__dirname, 'static-src/js', f), 'utf8');

const PAYLOAD = {
  device: 'desktop',
  selection: { id: 'hive/basic-view', source: 'person' },
  effective: { id: 'hive/basic-view', name: 'Basic view', css: ':root{--x:1}' },
  skins: [{ id: 'hive/basic-view', name: 'Basic view', version: '1.0.0' }],
};

function makeElement(id) {
  return {
    id,
    innerHTML: '',
    textContent: '',
    _attrs: {},
    style: {},
    hasAttribute(name) { return Object.prototype.hasOwnProperty.call(this._attrs, name); },
    setAttribute(name, value) { this._attrs[name] = String(value); },
    removeAttribute(name) { delete this._attrs[name]; },
    getAttribute(name) { return this._attrs[name] === undefined ? null : this._attrs[name]; },
    querySelectorAll() { return []; },
    contains() { return false; },
    appendChild() {},
    addEventListener() {},
  };
}

function loadRuntime(overrides) {
  const elements = { 'oc-skin-menu': makeElement('oc-skin-menu'), 'oc-skin-btn': makeElement('oc-skin-btn') };
  const docElement = makeElement('html');
  const toasts = [];
  const reported = [];
  let fetchCalls = [];
  let fetchImpl = () => Promise.reject(new TypeError('fetchImpl not set'));

  const defaults = {
    URL,
    CustomEvent: class CustomEvent {
      constructor(type, opts) { this.type = type; this.detail = opts && opts.detail; }
    },
    window: { innerWidth: 1280, location: { href: 'https://hive.example/dashboard', reload() {} } },
    document: {
      readyState: 'loading',
      addEventListener() {},
      dispatchEvent() {},
      getElementById: (id) => elements[id] || null,
      createElement: () => makeElement('created'),
      documentElement: docElement,
      head: { appendChild() {} },
    },
    navigator: {},
    history: { replaceState() {} },
    localStorage: {
      _s: {},
      getItem(k) { return Object.prototype.hasOwnProperty.call(this._s, k) ? this._s[k] : null; },
      setItem(k, v) { this._s[k] = String(v); },
      removeItem(k) { delete this._s[k]; },
      key(i) { return Object.keys(this._s)[i] || null; },
      get length() { return Object.keys(this._s).length; },
    },
    showToast(message, kind) { toasts.push({ message: String(message), kind: kind || 'info' }); },
    reportFetchFailure: async (context, err) => {
      reported.push({ context, err });
      return true;
    },
    fetch: (url, opts) => {
      fetchCalls.push({ url: String(url), opts: opts || {} });
      return fetchImpl(url, opts);
    },
  };
  const ctx = vm.createContext(Object.assign(defaults, overrides || {}));
  vm.runInContext(
    read('skins.js') +
      '\nthis.choose = window.hiveSkinChooseSkin; this.chooseFromMenu = window.hiveSkinChoose;' +
      ' this.refresh = window.hiveSkinRefresh; this.state = window.hiveSkinState;' +
      ' this.renderMenu = window.hiveSkinRenderMenu; this.signIn = window.hiveSkinSignIn;',
    ctx
  );
  return {
    ctx, elements, docElement, toasts, reported,
    // The vm exposes the same state object the dashboard reads.
    state: ctx.state,
    calls: () => fetchCalls,
    setFetch(fn) { fetchImpl = fn; },
  };
}

function jsonResponse(status, body) {
  return { ok: status >= 200 && status < 300, status, json: () => Promise.resolve(body) };
}

test('a rejected fetch reaches the session funnel and never echoes "Load failed"', async () => {
  const rt = loadRuntime();
  rt.setFetch(() => Promise.reject(new TypeError('Load failed')));

  await assert.rejects(rt.ctx.choose('hive/basic-view', 'person'), (err) => {
    assert.equal(err.reported, true, 'the failure is marked reported so callers do not toast it twice');
    assert.equal(err.message, 'Your session expired - sign in again');
    assert.doesNotMatch(err.message, /Load failed/);
    return true;
  });

  assert.equal(rt.reported.length, 1, 'exactly one report through the shared funnel');
  assert.equal(rt.reported[0].context, 'Could not change the skin');
  assert.ok(rt.reported[0].err instanceof TypeError);
  assert.equal(rt.state.sessionExpired, true);
  assert.equal(rt.toasts.length, 0, 'no raw toast beside the funnel');
});

test('the picker catch block does not re-toast a reported session failure', async () => {
  const rt = loadRuntime();
  rt.setFetch(() => Promise.reject(new TypeError('Load failed')));
  await rt.ctx.chooseFromMenu({ getAttribute: () => 'hive/basic-view' });
  assert.equal(rt.reported.length, 1);
  assert.deepEqual(rt.toasts, [], 'the funnel owns the message');
});

test('a non-session rejection still avoids the browser text', async () => {
  const rt = loadRuntime({ reportFetchFailure: async () => false });
  rt.setFetch(() => Promise.reject(new TypeError('Load failed')));
  await assert.rejects(rt.ctx.choose('', 'person'), (err) => {
    assert.match(err.message, /could not reach this hive/);
    assert.doesNotMatch(err.message, /Load failed/);
    assert.equal(err.reported, true);
    return true;
  });
});

test('a genuine 4xx keeps the server error text and skips the session funnel', async () => {
  const rt = loadRuntime();
  rt.setFetch(() => Promise.resolve(jsonResponse(400, { error: 'skin document is invalid' })));

  await assert.rejects(rt.ctx.choose('hive/basic-view', 'person'), (err) => {
    assert.equal(err.message, 'skin document is invalid');
    assert.notEqual(err.reported, true);
    return true;
  });
  assert.equal(rt.reported.length, 0, 'a 400 is not a session failure');

  await rt.ctx.chooseFromMenu({ getAttribute: () => 'hive/basic-view' });
  assert.deepEqual(rt.toasts.map((t) => t.message), ['skin document is invalid']);
});

test('a guarded 401 session_expired is routed to the funnel, not toasted as a code', async () => {
  const rt = loadRuntime();
  rt.setFetch(() => Promise.resolve(jsonResponse(401, { error: 'session_expired', sign_in: '/' })));

  await assert.rejects(rt.ctx.choose('hive/basic-view', 'person'), (err) => {
    assert.equal(err.message, 'Your session expired - sign in again');
    assert.equal(err.reported, true);
    return true;
  });
  assert.equal(rt.reported.length, 1);
  assert.match(String(rt.reported[0].err.message), /^HTTP 401/);
  assert.equal(rt.state.sessionExpired, true);
});

test('a successful pick applies the skin payload', async () => {
  const rt = loadRuntime();
  rt.setFetch((url, opts) => {
    if ((opts.method || 'GET') === 'PUT') {
      assert.equal(url, '/api/skins/selection');
      return Promise.resolve(jsonResponse(200, { ok: true }));
    }
    return Promise.resolve(jsonResponse(200, PAYLOAD));
  });

  await rt.ctx.choose('hive/basic-view', 'person');
  assert.equal(rt.calls().length, 2, 'PUT then the catalogue refresh');
  assert.equal(rt.calls()[1].url.indexOf('/api/skins?device='), 0);
  assert.equal(rt.docElement.getAttribute('data-skin-active'), 'on');
  assert.equal(rt.docElement.getAttribute('data-skin-id'), 'hive/basic-view');
  assert.equal(rt.ctx.state.sessionExpired, false);
  assert.deepEqual(rt.toasts, [{ message: 'Skin applied', kind: 'success' }]);
});

test('an expired catalogue renders a Sign in row instead of a raw error', async () => {
  const rt = loadRuntime();
  rt.setFetch(() => Promise.resolve(jsonResponse(401, { error: 'session_expired', sign_in: '/' })));

  await rt.ctx.refresh();
  const html = rt.elements['oc-skin-menu'].innerHTML;
  assert.match(html, /data-action="hiveSkinSignIn"/);
  assert.match(html, /Your session expired - sign in again/);
  assert.doesNotMatch(html, /session_expired/);
  assert.doesNotMatch(html, /No skins saved yet/);
});

test('an unreachable catalogue shows a readable row, never the browser text', async () => {
  const rt = loadRuntime();
  rt.setFetch(() => Promise.reject(new TypeError('Load failed')));

  await rt.ctx.refresh();
  const html = rt.elements['oc-skin-menu'].innerHTML;
  assert.match(html, /Could not load skins - could not reach this hive/);
  assert.doesNotMatch(html, /Load failed/);
  assert.doesNotMatch(html, /No skins saved yet/);
});

test('the sign-in action delegates to the shared recovery', async () => {
  let called = 0;
  const rt = loadRuntime({ signInAgain: () => { called += 1; } });
  rt.ctx.signIn();
  assert.equal(called, 1);
});
