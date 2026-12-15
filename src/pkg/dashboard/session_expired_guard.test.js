// The session-expiry failure mode of the hosted dashboard: when the hive
// session cookie lapses, the forward-auth gate answers every /api call with
// a 302 to the login host. Under redirect:'manual' that arrives as an
// `opaqueredirect` response (and under the old redirect:'follow' it rejected
// as a CORS TypeError); either way the dashboard shell rendered while every
// panel stayed data-dead, with about 40 per-fetch errors per load and no
// visible "session expired" state.
//
// These tests pin the fix: core.js detects the redirect once and emits ONE
// 'hive:session-expired' event (further guarded calls are answered locally),
// and js/session-expired.js stops the polling intervals and shows a single
// sign-in affordance whose hop is rate-limited. Genuine API errors and
// network rejections keep their per-fetch behavior.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const read = (f) => fs.readFileSync(path.join(__dirname, 'static-src/js', f), 'utf8');

// makeElement builds a DOM stub whose id assignments are visible to
// document.getElementById, so the module's "already shown" check works.
function makeElement(tag, byId) {
  const el = {
    tagName: tag,
    children: [],
    handlers: {},
    attrs: {},
    parentNode: null,
    className: '',
    textContent: '',
    type: '',
    _id: '',
    set id(v) { this._id = v; if (v && byId) byId[v] = this; },
    get id() { return this._id; },
    setAttribute(name, value) { this.attrs[name] = String(value); },
    getAttribute(name) { return this.attrs[name] === undefined ? null : this.attrs[name]; },
    appendChild(child) { this.children.push(child); child.parentNode = this; return child; },
    addEventListener(type, fn) { (this.handlers[type] = this.handlers[type] || []).push(fn); },
    removeEventListener() {},
    remove() { if (this.parentNode) this.parentNode.children = this.parentNode.children.filter((c) => c !== this); this.parentNode = null; },
    click() { (this.handlers.click || []).forEach((fn) => fn({ stopPropagation() {} })); },
  };
  return el;
}

function loadRuntime(overrides) {
  const byId = {};
  const container = makeElement('div', byId);
  byId['toast-container'] = container;
  const body = makeElement('body', byId);
  const clearedTimers = [];
  const reloads = [];
  const prompts = [];

  let fetchCalls = [];
  let fetchImpl = () => Promise.reject(new TypeError('fetchImpl not set'));

  const localStorage = {
    _s: {},
    getItem(k) { return Object.prototype.hasOwnProperty.call(this._s, k) ? this._s[k] : null; },
    setItem(k, v) { this._s[k] = String(v); },
    removeItem(k) { delete this._s[k]; },
  };

  const location = {
    href: 'https://hive.example/dashboard',
    origin: 'https://hive.example',
    pathname: '/dashboard',
    search: '',
    reload() { reloads.push(Date.now()); },
  };

  // A real EventTarget so core.js's dispatchEvent reaches the module's
  // addEventListener without any test-side wiring.
  const win = new EventTarget();
  win.location = location;
  win.fetch = (url, opts) => { fetchCalls.push({ url: String(url), opts: opts || {} }); return fetchImpl(url, opts); };

  const document = {
    getElementById: (id) => byId[id] || null,
    createElement: (tag) => makeElement(tag, byId),
    body,
  };

  const defaults = {
    window: win,
    document,
    localStorage,
    URL,
    URLSearchParams,
    Response,
    Headers,
    EventTarget,
    CustomEvent,
    Date,
    console,
    clearInterval: (timer) => clearedTimers.push(timer),
    hivePrompt: (o) => { prompts.push(o); return Promise.resolve(''); },
  };
  const ctx = vm.createContext(Object.assign(defaults, overrides || {}));
  vm.runInContext(
    read('core.js') + '\n' + read('session-expired.js') +
      '\nthis.fetch = window.fetch; this.hiveSessionExpired = window.hiveSessionExpired;',
    ctx
  );
  return {
    ctx,
    win,
    byId,
    container,
    body,
    clearedTimers,
    reloads,
    prompts,
    localStorage,
    calls: () => fetchCalls,
    setFetch(fn) { fetchImpl = fn; },
    seedPollers() {
      win.__dashboardIntervals = {
        inbox: { key: 'inbox', fn() {}, ms: 60000, timer: 4242 },
        'sessions-poll': { key: 'sessions-poll', fn() {}, ms: 5000, timer: 991 },
      };
    },
  };
}

// The observable form the gate's 302-to-login takes under redirect:'manual'.
const opaqueRedirect = () => Promise.resolve({ type: 'opaqueredirect' });

test('an expired session produces exactly one session-expired signal, stops polling and shows one sign-in affordance', async () => {
  const rt = loadRuntime();
  rt.setFetch(opaqueRedirect);
  rt.seedPollers();
  let events = 0;
  rt.win.addEventListener('hive:session-expired', () => { events += 1; });

  // Every one of the boot fetches sees the gate's redirect.
  const results = await Promise.all([
    rt.ctx.fetch('/api/inbox'),
    rt.ctx.fetch('/api/customers'),
    rt.ctx.fetch('/api/knowledge/stats'),
    rt.ctx.fetch('/api/review-queue'),
  ]);
  for (const res of results) {
    assert.equal(res.status, 401, 'the gate redirect is handed to callers as the readable 401');
    const body = await res.json();
    assert.equal(body.error, 'session_expired');
  }

  assert.equal(events, 1, 'exactly ONE session-expired event, not one per failed fetch');
  assert.deepEqual(rt.clearedTimers.slice().sort((a, b) => a - b), [991, 4242], 'the polling intervals are stopped');
  assert.deepEqual(Object.keys(rt.win.__dashboardIntervals), [], 'the interval registry is emptied');

  const banner = rt.byId['hive-session-expired-banner'];
  assert.ok(banner, 'the sign-in affordance appears');
  assert.equal(banner.parentNode, rt.container, 'the affordance is shown in the toast container');
  assert.equal(banner.className, 'toast error');
  assert.match(banner.textContent, /session expired/i);
  const button = banner.children.find((c) => c.id === 'hive-session-expired-sign-in');
  assert.ok(button, 'the affordance carries a Sign in button');

  // A second wave of polling must not re-trigger anything.
  await rt.ctx.fetch('/api/inbox');
  assert.equal(events, 1, 'the session-expired signal is never repeated');
});

test('after the latch further guarded api calls are answered locally and login machinery stays live', async () => {
  const rt = loadRuntime();
  rt.setFetch(opaqueRedirect);

  await rt.ctx.fetch('/api/inbox');
  const networkCallsAfterExpiry = rt.calls().length;

  await rt.ctx.fetch('/api/inbox');
  await rt.ctx.fetch('/api/stage-tracker');
  assert.equal(rt.calls().length, networkCallsAfterExpiry, 'pollers no longer reach the network');

  const res = await rt.ctx.fetch('/api/gh-user-auth/status');
  assert.equal(rt.calls().length, networkCallsAfterExpiry + 1, 'the login machinery still reaches the network');
  assert.equal(res.status, 401, 'a gate redirect on a recovery path still reads as the synthetic 401');
});

test('the sign-in affordance navigates once and is rate-limited so a failed hop cannot loop', async () => {
  const rt = loadRuntime();
  rt.setFetch(opaqueRedirect);
  await rt.ctx.fetch('/api/inbox');

  const button = rt.byId['hive-session-expired-sign-in'];
  assert.ok(button);
  button.click();
  assert.equal(rt.reloads.length, 1, 'sign-in is a full-page navigation (the browser can follow the gate 302)');
  assert.ok(rt.localStorage.getItem('hive.session.hop.at'), 'the hop is recorded for rate limiting');

  // A bounce-back within the window (failed SSO handoff) must not hop again.
  button.click();
  assert.equal(rt.reloads.length, 1, 'the hop is rate-limited');

  // After the window passes, a deliberate retry is allowed.
  const stored = Number(rt.localStorage.getItem('hive.session.hop.at'));
  rt.localStorage.setItem('hive.session.hop.at', String(stored - 20000));
  button.click();
  assert.equal(rt.reloads.length, 2);
});

test('a CORS TypeError is not a session-expired signal', async () => {
  const rt = loadRuntime();
  rt.setFetch(() => Promise.reject(new TypeError('Load failed')));
  rt.seedPollers();
  let events = 0;
  rt.win.addEventListener('hive:session-expired', () => { events += 1; });

  await assert.rejects(rt.ctx.fetch('/api/inbox'), TypeError);
  assert.equal(events, 0, 'a network rejection is never treated as proof the session expired');
  assert.deepEqual(rt.clearedTimers, [], 'polling is not stopped on a network rejection');
  assert.equal(rt.byId['hive-session-expired-banner'], undefined, 'no sign-in affordance appears');
});

test('genuine api errors still surface per-fetch and never latch the session state', async () => {
  const rt = loadRuntime();
  const answers = [
    { ok: false, status: 500, statusText: 'Internal Server Error' },
    { ok: false, status: 404, statusText: 'Not Found' },
    { ok: false, status: 400, statusText: 'Bad Request' },
  ];
  rt.setFetch(() => Promise.resolve(answers.shift()));
  rt.seedPollers();
  let events = 0;
  rt.win.addEventListener('hive:session-expired', () => { events += 1; });

  const statuses = [];
  for (const path of ['/api/inbox', '/api/customers', '/api/knowledge/stats']) {
    const res = await rt.ctx.fetch(path);
    statuses.push(res.status);
  }
  assert.deepEqual(statuses, [500, 404, 400], 'non-auth errors pass through with their own status');
  assert.equal(rt.calls().length, 3, 'every call still reaches the network');
  assert.equal(events, 0, 'no session-expired event');
  assert.deepEqual(rt.clearedTimers, [], 'polling continues');
  assert.equal(rt.byId['hive-session-expired-banner'], undefined, 'no sign-in affordance');
});

test('a stored dashboard token is not dropped when the gate expires the session', async () => {
  const rt = loadRuntime();
  rt.localStorage.setItem('hive-token', 'tok-123');
  rt.setFetch(opaqueRedirect);

  const res = await rt.ctx.fetch('/api/inbox', { method: 'POST' });
  assert.equal(res.status, 401);
  assert.equal(rt.localStorage.getItem('hive-token'), 'tok-123', 'a gate expiry is not a token rejection; the stored token survives');
  assert.deepEqual(rt.prompts, [], 'no re-prompt for the dashboard token');
});

test('unguarded requests pass through untouched', async () => {
  const rt = loadRuntime();
  rt.setFetch(() => Promise.resolve({ ok: true, status: 200 }));

  await rt.ctx.fetch('https://other.example/api/x', { method: 'GET' });
  const call = rt.calls()[0];
  assert.equal(call.url, 'https://other.example/api/x');
  assert.equal(call.opts.redirect, undefined, 'cross-origin requests keep the caller opts; no redirect mode is forced');
});
