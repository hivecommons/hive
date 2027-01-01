'use strict';

// While the hive boots or restarts, /api/role and /api/gh-user-auth/status
// answer "signed out" for a session that is fine, because the allowlist has
// not loaded yet. The banner must then say the hive is restarting, with no
// sign-in button, and check again later; the sign-in prompt shows only when
// the hive is up and the session really is signed out (#29446). Functions are
// extracted from the generated dashboard page.
const { test } = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const indexHtml = fs.readFileSync(path.join(__dirname, '..', '..', 'src', 'pkg', 'dashboard', 'static', 'index.html'), 'utf8');

function extractFunction(name) {
  const start = indexHtml.indexOf('function ' + name + '(');
  assert.notEqual(start, -1, `${name} function exists`);
  const brace = indexHtml.indexOf('{', start);
  let depth = 0;
  for (let i = brace; i < indexHtml.length; i++) {
    const ch = indexHtml[i];
    if (ch === '{') depth++;
    if (ch === '}') depth--;
    if (depth === 0) return (indexHtml.slice(start - 6, start) === 'async ' ? 'async ' : '') + indexHtml.slice(start, i + 1);
  }
  throw new Error(`unterminated ${name}`);
}

const NAMES = [
  'checkGHAuth', 'hiveIsRestarting', 'hiveShowReconnecting', 'hiveClearReconnecting',
  'hiveFetchRoleOnce', 'hiveRoleSettled', 'hiveApplyRoleData', 'hiveRetryRole', 'hiveAuthResolved',
];

function el() {
  const classes = new Set();
  return {
    style: { display: 'none' },
    dataset: {},
    textContent: '',
    attrs: {},
    classList: {
      add: (c) => classes.add(c),
      remove: (c) => classes.delete(c),
      contains: (c) => classes.has(c),
    },
    setAttribute(k, v) { this.attrs[k] = v; },
    removeAttribute(k) { delete this.attrs[k]; },
  };
}

function json(status, body) {
  return { ok: status >= 200 && status < 300, status, json: async () => body };
}

// routes maps a path to a response (or a function returning one, or an Error
// to throw).
function makeSandbox(routes) {
  const banner = el();
  const msg = el();
  msg.textContent = 'GitHub login required for advisory posting';
  const btn = el();
  btn.style.display = '';
  const timers = [];
  const calls = [];
  const sb = {
    window: { _hiveRoleListeners: [] },
    document: { getElementById: (id) => ({ 'gh-auth-banner': banner, 'gh-auth-msg': msg, 'gh-auth-btn': btn })[id] || null },
    fetch: async (url) => {
      calls.push(url);
      let r = routes[url];
      if (typeof r === 'function') r = r();
      if (r instanceof Error) throw r;
      if (!r) throw new Error('unrouted ' + url);
      return r;
    },
    // Same banner effect as the real showGHAuthState, which first leaves the
    // restarting state.
    showGHAuthState: (loggedIn) => {
      sb.hiveClearReconnecting();
      sb.shown = loggedIn ? 'signed-in' : 'signed-out';
      banner.style.display = loggedIn ? 'none' : 'flex';
    },
    ghAvatarURL: (u) => 'https://github.com/' + u + '.png',
    setTimeout: (fn, ms) => { timers.push({ fn, ms }); return timers.length; },
    clearTimeout: () => {},
    console, Math, Number, Array, Error, Promise, String,
    HIVE_ROLE_FETCH_ATTEMPTS: 1,
    HIVE_ROLE_RETRY_BASE_MS: 500,
    HIVE_ROLE_SERVER_ERROR_STATUS: 500,
    HIVE_READY_PATH: '/api/readyz',
    HIVE_NOT_READY_STATUS: 503,
    HIVE_READY_NON_BOOT_REASONS: ['crux runtime unavailable'],
    HIVE_RECONNECT_BASE_MS: 2000,
    HIVE_RECONNECT_MAX_MS: 30000,
    HIVE_RECONNECTING_MSG: 'Hive is restarting. Reconnecting…',
    hiveReconnectDelayMs: 0,
    hiveReconnectTimer: null,
  };
  vm.createContext(sb);
  vm.runInContext(NAMES.map(extractFunction).join('\n'), sb);
  return { sb, banner, msg, btn, timers, calls };
}

const booting = json(503, { status: 'not_ready', reasons: ['boot not complete; hive is not serving yet'] });

test('booting hive with a signed-out answer shows the restarting state, not sign-in', async () => {
  const t = makeSandbox({
    '/api/role': json(200, { role: 'owner', user: '' }),
    '/api/gh-user-auth/status': json(200, { logged_in: false }),
    '/api/readyz': booting,
  });
  await t.sb.checkGHAuth();
  assert.equal(t.sb.shown, undefined, 'sign-in state not painted');
  assert.equal(t.banner.style.display, 'flex');
  assert.ok(t.banner.classList.contains('gh-auth-reconnecting'));
  assert.equal(t.msg.textContent, 'Hive is restarting. Reconnecting…');
  assert.equal(t.btn.style.display, 'none', 'no sign-in button while restarting');
  assert.equal(t.timers.at(-1).ms, 2000, 'rechecks after the first backoff step');
});

test('a 503 from the status endpoint while booting also shows restarting', async () => {
  const t = makeSandbox({
    '/api/role': json(503, { error: 'unavailable' }),
    '/api/gh-user-auth/status': json(503, { error: 'unavailable' }),
    '/api/readyz': new Error('connection refused'),
  });
  await t.sb.checkGHAuth();
  assert.equal(t.sb.shown, undefined);
  assert.ok(t.banner.classList.contains('gh-auth-reconnecting'));
});

test('backoff doubles and caps at 30 s', async () => {
  const t = makeSandbox({
    '/api/role': json(200, { role: 'owner', user: '' }),
    '/api/gh-user-auth/status': json(200, { logged_in: false }),
    '/api/readyz': booting,
  });
  const seen = [];
  for (let i = 0; i < 6; i++) { await t.sb.checkGHAuth(); seen.push(t.timers.at(-1).ms); }
  assert.deepEqual(seen, [2000, 4000, 8000, 16000, 30000, 30000]);
});

test('once the hive is up the session is restored and the banner returns to sign-in text', async () => {
  let up = false;
  const t = makeSandbox({
    '/api/role': () => json(200, { role: 'owner', user: up ? 'octo' : '' }),
    '/api/gh-user-auth/status': json(200, { logged_in: false }),
    '/api/readyz': () => (up ? json(200, { status: 'ready' }) : booting),
  });
  await t.sb.checkGHAuth();
  assert.ok(t.banner.classList.contains('gh-auth-reconnecting'));
  up = true;
  await t.sb.checkGHAuth();
  assert.equal(t.sb.shown, 'signed-in');
  assert.equal(t.banner.style.display, 'none');
  assert.ok(!t.banner.classList.contains('gh-auth-reconnecting'));
  assert.equal(t.msg.textContent, 'GitHub login required for advisory posting');
  assert.equal(t.btn.style.display, '');
});

test('a ready hive with no session still shows sign-in', async () => {
  const t = makeSandbox({
    '/api/role': json(200, { role: 'owner', user: '' }),
    '/api/gh-user-auth/status': json(200, { logged_in: false }),
    '/api/readyz': json(200, { status: 'ready' }),
  });
  await t.sb.checkGHAuth();
  assert.equal(t.sb.shown, 'signed-out');
  assert.equal(t.banner.style.display, 'flex');
  assert.ok(!t.banner.classList.contains('gh-auth-reconnecting'));
});

test('a sidecar outage alone is not a restart: sign-in still shows', async () => {
  const t = makeSandbox({
    '/api/role': json(200, { role: 'owner', user: '' }),
    '/api/gh-user-auth/status': json(200, { logged_in: false }),
    '/api/readyz': json(503, { status: 'not_ready', reasons: ['crux runtime unavailable'] }),
  });
  await t.sb.checkGHAuth();
  assert.equal(t.sb.shown, 'signed-out');
});

test('a host without /api/readyz (404) keeps the old sign-in behaviour', async () => {
  const t = makeSandbox({
    '/api/role': json(200, { role: 'owner', user: '' }),
    '/api/gh-user-auth/status': json(200, { logged_in: false }),
    '/api/readyz': json(404, {}),
  });
  await t.sb.checkGHAuth();
  assert.equal(t.sb.shown, 'signed-out');
});

test('a signed-in session is never probed for readiness', async () => {
  const t = makeSandbox({
    '/api/role': json(200, { role: 'owner', user: 'octo' }),
    '/api/readyz': booting,
  });
  await t.sb.checkGHAuth();
  assert.equal(t.sb.shown, 'signed-in');
  assert.ok(!t.calls.includes('/api/readyz'));
});
