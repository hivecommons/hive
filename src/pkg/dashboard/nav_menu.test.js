// The left menu names the view it shows, keeps an entry whose request failed
// or is late, and shows the account's own view level in every browser
// (hivecommons/hive#28959).
// Run: node --test src/pkg/dashboard/nav_menu.test.js
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const { createDocument } = require('./testdata/mini_dom.js');

const html = fs.readFileSync(path.join(__dirname, 'static', 'index.html'), 'utf8');
const src = f => fs.readFileSync(path.join(__dirname, 'static-src', f), 'utf8');
const js = f => src('js/' + f);
const between = (s, from, to) => {
  const a = s.indexOf(from), b = s.indexOf(to, a);
  assert.ok(a >= 0 && b > a, from + ' not found');
  return s.slice(a, b);
};
const markup = '<div id="page">' + between(html, '<nav id="oc-sidebar"', '</nav>') + '</nav></div>';
const settle = async () => { for (let i = 0; i < 40; i++) await Promise.resolve(); };
const SECTIONS = ['overview-section', 'governor', 'runs-section', 'inbox-section', 'sessions-section', 'customers-section'];
const FEW = ['overview-section', 'governor', 'sessions-section'];
const LAYERS = { sections: SECTIONS, layers: ['beginner', 'intermediate', 'advanced'].map(tier => ({ level: 6, tier, visibleSections: tier === 'beginner' ? FEW : SECTIONS })) };

// The hive: one saved view level per account, and requests that can fail.
function hive(tier) { return { tier: tier || '', account: true, fail: {}, puts: [] }; }
// A browser with a page of that hive open. store is what it keeps.
function browser(server, store = {}) {
  const { document } = createDocument(markup, 'http://hive.test/');
  const timers = [], toasts = [], heard = {};
  document.addEventListener = (t, f) => { (heard[t] = heard[t] || []).push(f); };
  const window = {
    localStorage: { getItem: k => (k in store ? store[k] : null), setItem: (k, v) => { store[k] = String(v); }, removeItem: k => { delete store[k]; } },
    _lastStatus: null,
  };
  const fetch = async (url, opts) => {
    if (server.fail[url]) return { ok: false, status: 503, json: async () => { throw new Error('not JSON'); } };
    const ok = body => ({ ok: true, status: 200, json: async () => body });
    if (url === '/api/experience/layers') return ok(LAYERS);
    if (url === '/api/experience/tier') {
      if (opts && opts.method === 'PUT') { server.tier = JSON.parse(opts.body).tier; server.puts.push(server.tier); }
      return ok({ account: server.account, tier: server.account ? server.tier : '' });
    }
    throw new Error('unexpected request ' + url);
  };
  const env = {
    window, document, localStorage: window.localStorage, fetch, console, toasts,
    setTimeout: (fn, ms) => timers.push({ fn, ms }), clearTimeout: id => { if (timers[id - 1]) timers[id - 1].fn = null; },
    showToast: (text, kind) => toasts.push([kind, text]), CustomEvent: class {},
  };
  const api = new Function(...Object.keys(env), `
    ${js('dashboard-prefs.js')}\n${js('nav-menu-boot.js')}\n${js('save-retry.js')}\nHIVE_SAVE_RETRY_MS = [];
    function esc(s) { return String(s); } function hiveRetryRole() {}
    ${js('experience.js')}\n${js('nav-menu.js')}
    return { navMenuAnswered, navMenuRequestFailed, navMenuShowAll, navMenuRetry, navMenuWaitsFor, hiveApplyExperienceLayer, hiveExperiencePersistedTier, hiveExperienceStartTier, hiveExperienceSetTierFromControl, renderViewLevelSetting };
  `)(...Object.values(env));
  const nav = id => document.querySelector('.oc-nav-item[data-section="' + id + '"]');
  const held = () => { const el = document.getElementById('nav-menu-held'); return el ? el.textContent : ''; };
  return {
    api, store, toasts, timers, held,
    start: async () => { (heard.DOMContentLoaded || []).forEach(f => f()); await settle(); },
    back: async () => { (heard.visibilitychange || []).forEach(f => f()); await settle(); },
    status: async () => { window._lastStatus = { hiveId: 'h', acmmLevel: 6 }; api.hiveApplyExperienceLayer(window._lastStatus); await settle(); },
    role: () => { window._hiveRole = 'owner'; window._hiveRoleListeners.forEach(f => f()); },
    feature: (source, id) => { nav(id).hidden = false; api.navMenuAnswered(source); },
    shown: () => SECTIONS.filter(id => !nav(id).hidden && !nav(id).classList.contains('xp-nav-hidden')),
    line: () => document.getElementById('oc-nav-view-text').textContent,
    button: () => { const b = document.getElementById('oc-nav-view-action'); return b.hidden ? null : [b.textContent, b.getAttribute('data-action')]; },
  };
}
async function open(server, store) {
  const b = browser(server, store);
  await b.start(); await b.status(); b.role();
  b.feature('sessions', 'sessions-section'); b.feature('customers', 'customers-section');
  await settle();
  return b;
}

test('the account sees the same menu in every browser', async () => {
  const server = hive();
  const one = await open(server), two = await open(server);
  assert.deepEqual(one.shown(), FEW);
  one.api.hiveExperienceSetTierFromControl('advanced');
  await settle();
  assert.equal(server.tier, 'advanced', 'the choice is kept on the hive');
  await two.back();
  assert.deepEqual(two.shown(), SECTIONS, 'a page already open elsewhere follows when it is looked at again');
  assert.deepEqual((await open(server)).shown(), SECTIONS, 'and so does a browser that never stored anything');
  const stale = await open(server, { 'hive.experience.tier.h': 'beginner' });
  assert.deepEqual(stale.shown(), SECTIONS, 'an old copy in a browser does not win');
  assert.equal(stale.store['hive.experience.tier.h'], 'advanced', 'it is corrected');
});
test('a choice made before the hive kept them is taken over once, and only a choice', async () => {
  const server = hive();
  await open(server);
  await open(server, { 'hive.experience.tier.h': 'beginner' });
  assert.deepEqual(server.puts, [], 'Beginner is where a browser starts, not a choice');
  const b = await open(server, { 'hive.experience.tier.h': 'intermediate' });
  assert.deepEqual(server.puts, ['intermediate']);
  assert.deepEqual(b.shown(), SECTIONS);
});
test('the first-run pass never changes the view the account chose', async () => {
  const server = hive('advanced');
  const b = await open(server);
  b.api.hiveExperienceStartTier('beginner', { hiveId: 'h', acmmLevel: 6 });
  await settle();
  assert.deepEqual(b.shown(), SECTIONS);
  assert.deepEqual(server.puts, []);
});
test('a choice the hive could not keep is said, stays here, and is saved later', async () => {
  const server = hive();
  const b = await open(server);
  server.fail['/api/experience/tier'] = true;
  b.api.hiveExperienceSetTierFromControl('advanced');
  await settle();
  assert.deepEqual(b.shown(), SECTIONS);
  assert.ok(b.toasts.some(([kind, text]) => kind === 'error' && /kept in this browser only/.test(text)));
  const store = Object.assign({}, b.store);
  server.fail = {};
  await b.back();
  assert.equal(server.tier, 'advanced', 'saved when the page is looked at again');
  server.tier = '';
  await open(server, store);
  assert.equal(server.tier, 'advanced', 'or on the next load');
});
test('without sign-in the choice stays in the browser and nothing is sent', async () => {
  const server = hive(); server.account = false;
  const b = await open(server);
  b.api.hiveExperienceSetTierFromControl('advanced');
  await settle();
  assert.deepEqual(server.puts, []);
  assert.deepEqual((await open(server, b.store)).shown(), SECTIONS);
});

test('the menu names its view, counts what the view hides, and shows all of it', async () => {
  const b = await open(hive());
  assert.equal(b.line(), 'Beginner view: 3 sections hidden.');
  assert.deepEqual(b.button(), ['Show all', 'navMenuShowAll']);
  b.api.navMenuShowAll();
  await settle();
  assert.deepEqual(b.shown(), SECTIONS);
  assert.equal(b.line(), 'Full console view');
  assert.equal(b.button(), null);
});
test('an entry that is away for another reason is not counted', async () => {
  const b = browser(hive());
  await b.start(); await b.status();
  assert.equal(b.line(), 'Beginner view: 2 sections hidden.', 'Customers is switched off here');
});
test('Settings names the same choice', async () => {
  const b = await open(hive('intermediate'));
  const s = b.api.renderViewLevelSetting();
  assert.match(s, /<h3>Menu view<\/h3>/);
  assert.match(s, /kept with your account/);
  assert.match(s, /<option value="intermediate" selected>/);
  assert.match(js('config-tabs.js'), /\+ renderViewLevelSetting\(\)/);
});

test('a failed request says so and is made again until it is answered, without a reload', async () => {
  const server = hive('advanced');
  server.fail = { '/api/experience/tier': true, '/api/experience/layers': true };
  const b = browser(server);
  await b.start(); await b.status();
  assert.ok(b.shown().includes('runs-section') && b.shown().includes('inbox-section'), 'nothing is dropped');
  assert.equal(b.line(), 'Part of the menu could not be loaded.');
  assert.deepEqual(b.button(), ['Retry', 'navMenuRetry']);
  await b.api.navMenuRetry(); await settle();
  assert.equal(b.line(), 'Part of the menu could not be loaded.');
  const next = b.timers.filter(t => t.fn && t.ms >= 3000).pop();
  assert.ok(next, 'it tries again by itself');
  server.fail = {};
  next.fn(); await settle();
  assert.equal(b.line(), 'Full console view');
});
test('an entry whose own request failed stays as it was at the last visit', async () => {
  const server = hive('advanced');
  const { store } = await open(server);
  const b = browser(server, store);
  assert.match(b.held(), /data-section="sessions-section"\]\{display:flex !important;\}/);
  await b.start(); await b.status(); b.role();
  b.api.navMenuRequestFailed('sessions', () => {});
  assert.match(b.held(), /data-section="sessions-section"\]\{display:flex/, 'still there');
  assert.equal(b.api.navMenuWaitsFor('sessions-section'), true);
  b.api.navMenuAnswered('sessions');
  assert.doesNotMatch(b.held(), /sessions-section/, 'an answer that it is off takes it away');
});
test('a failed first sessions request is not read as "switched off"', () => {
  const load = between(js('sessions.js'), 'async function loadSessions()', 'const SESSIONS_FOCUS_HASH');
  assert.match(load, /navMenuRequestFailed\('sessions', loadSessions\);\s*return;/);
  assert.doesNotMatch(load, /enabled: false/);
});
test('late answers do not move the menu: it starts as it ended', async () => {
  const server = hive();
  const { store } = await open(server);
  const b = browser(server, store);
  // Before any answer: what the view hid is held away, what was there is held in place.
  for (const id of ['runs-section', 'inbox-section', 'customers-section']) assert.match(b.held(), new RegExp('data-section="' + id + '"\\][^{]*\\{display:none'));
  assert.match(b.held(), /data-section="sessions-section"\]\{display:flex/);
  await b.start(); await b.status(); b.role();
  b.feature('sessions', 'sessions-section'); b.feature('customers', 'customers-section');
  assert.equal(b.held(), '', 'from then on each entry speaks for itself');
});
test('a first visit draws the menu once the answers are in, and never waits for long', async () => {
  const b = browser(hive());
  assert.match(b.held(), /visibility:hidden/);
  b.timers.find(t => t.ms === 4000).fn();
  assert.equal(b.held(), '');
  const c = await open(hive());
  assert.equal(c.held(), '');
  assert.match(src('css/sidebar.css'), /\.oc-nav-view \{ min-height: /, 'the line has its room from the start');
});

test('the left edge of an entry does not depend on its arrow', () => {
  const xp = src('css/experience.css'), side = src('css/sidebar.css');
  // The arrow a view does not offer is invisible but keeps its box.
  assert.match(xp, /html \.oc-nav-row > \.oc-nav-disclosure\.xp-control-hidden,\s*html\.xp-tier-beginner \.oc-nav-row > \.oc-nav-disclosure \{\s*display: inline-flex !important;\s*visibility: hidden;/);
  // icon = row padding + arrow (sp-7 + sp-4, minus the sp-4 it reaches in) + gap,
  // which has to be the padding, grip and gap of an entry without an arrow.
  assert.match(side, /\.oc-nav-row:has\(> \.oc-nav-disclosure\) \{ gap: var\(--oc-nav-item-gap\); padding-left: calc\(var\(--oc-nav-item-pad-x\) \+ var\(--oc-nav-grip-w\) - var\(--sp-7\)\); \}/);
  assert.match(side, /\.oc-nav-disclosure \{\s*flex: none; width: calc\(var\(--sp-7\) \+ var\(--sp-4\)\)/);
  assert.match(side, /margin-right: calc\(-1 \* var\(--sp-4\)\)/);
});
