// An Activity monitor tab that is open while the hive restarts recovers by
// itself (hivecommons/hive#28040). It used to keep rows the server had dropped:
// a payload that could not be drawn was recorded as shown, every later read was
// a 304, and the header said "updated 2s ago · stale".
//
// This runs the whole generated main script against a stub page, a clock the
// test moves and a server the test controls. Only the last step of the drawing
// (stageTrackerReconcile, which writes the rows into the page) is replaced, by
// one that remembers which rows it was given.
// Run: node --test src/pkg/dashboard/stage_tracker_open_tab_recovers.test.js
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const html = fs.readFileSync(path.join(__dirname, 'static', 'index.html'), 'utf8');
const MARKER = '<script>\n    // Wrap fetch to inject auth token';
const from = html.indexOf(MARKER) + '<script>'.length;
const bundle = new vm.Script(html.slice(from, html.indexOf('</script>', from)), { filename: 'dashboard-main.js' });

const START = Date.parse('2026-12-29T12:00:00Z');
const STAGES = [[0, 'Open'], [10, 'Actionable'], [20, 'Claimed'], [30, 'PR in progress'], [50, 'Review'], [100, 'Merge queue'], [110, 'Merged']]
  .map(([number, short]) => ({ number, slug: short.toLowerCase().replace(/ /g, '-'), short, label: 'stage/' + number }));
const pr = (number, extra) => Object.assign({
  kind: 'pr', repo: 'acme/api', number, title: 'Change ' + number, url: 'https://github.com/acme/api/pull/' + number,
  author: 'dev', stage: 100, stage_slug: 'merge-queue', stage_since: '2026-12-29T11:00:00Z', created_at: '2026-12-29T10:00:00Z', modifiers: [], linked_prs: [],
}, extra);
// A row the page cannot draw: the server never sends a null here, and any
// other surprise in one row ends the same way.
const broken = number => pr(number, { linked_prs: [null] });
const settle = async () => { for (let i = 0; i < 6; i++) await new Promise(resolve => setImmediate(resolve)); };

function element() {
  const attrs = {}, classes = new Set();
  const el = {
    style: { setProperty() {}, removeProperty() {}, getPropertyValue: () => '' }, dataset: {}, children: [], hidden: false,
    classList: { add: c => classes.add(c), remove: c => classes.delete(c), toggle() {}, contains: c => classes.has(c) },
    innerHTML: '', textContent: '', value: '', options: [], offsetHeight: 0,
    setAttribute(k, v) { attrs[k] = String(v); }, getAttribute: k => (k in attrs ? attrs[k] : null), hasAttribute: k => k in attrs, removeAttribute(k) { delete attrs[k]; },
    querySelector: () => null, querySelectorAll: () => [], closest: () => null, matches: () => false, contains: () => false,
    getBoundingClientRect: () => ({ left: 0, top: 0, width: 0, height: 0, right: 0, bottom: 0 }), getClientRects: () => [],
    animate: () => ({ finished: Promise.resolve(), cancel() {}, addEventListener() {} }), cloneNode: () => element(),
  };
  for (const name of ['addEventListener', 'removeEventListener', 'dispatchEvent', 'append', 'prepend', 'before', 'after', 'remove', 'replaceChildren', 'replaceWith', 'insertBefore', 'replaceChild', 'removeChild', 'insertAdjacentHTML', 'focus', 'blur', 'click', 'scrollTo']) el[name] = () => {};
  el.appendChild = child => child;
  return el;
}

function openTab(kept) {
  let now = START, reloads = 0;
  const timers = new Map(), els = new Map(), logged = [], reads = [], streams = [];
  let timerId = 0;
  // status: what every request gets; hang: requests never answer.
  const server = { status: 200, hang: false, items: [], build: 'aaaaaaa1' };
  class Clock extends Date {
    constructor(...args) { if (args.length) super(...args); else super(now); }
    static now() { return now; }
  }
  const document = {
    readyState: 'complete', hidden: false, visibilityState: 'visible', documentElement: element(), body: element(), head: element(), activeElement: null,
    getElementById(id) { if (!els.has(id)) els.set(id, element()); return els.get(id); },
    querySelector: () => null, querySelectorAll: () => [], createElement: element, createElementNS: element, createTextNode: () => ({}), createDocumentFragment: element,
    addEventListener() {}, removeEventListener() {}, dispatchEvent() {}, hasFocus: () => true,
  };
  const reply = (status, body, headers) => ({
    ok: status >= 200 && status < 300, status, headers: { get: k => (headers || {})[k] || null },
    text: async () => JSON.stringify(body), json: async () => { if (status !== 200) throw new Error('not JSON'); return body; },
  });
  function fetch(url, opts) {
    const signal = opts && opts.signal;
    if (url === '/api/stage-tracker') reads.push(now - START);
    if (server.hang) return new Promise((resolve, reject) => { if (signal) signal.addEventListener('abort', () => reject(new Error('aborted'))); });
    if (server.status !== 200) return Promise.resolve(reply(server.status, 'restarting'));
    if (url === '/api/version') return Promise.resolve(reply(200, { hash: server.build }));
    if (url !== '/api/stage-tracker') return new Promise(() => {});
    const etag = JSON.stringify(server.items), at = new Clock().toISOString();
    const headers = { ETag: etag, 'X-Hive-Stage-Tracker-Generated-At': at, 'X-Hive-Stage-Tracker-Source': 'stale' };
    if (opts && opts.headers && opts.headers['If-None-Match'] === etag) return Promise.resolve(reply(304, '', headers));
    return Promise.resolve(reply(200, { generated_at: at, source: 'stale', cache_ttl_s: 120, stages: STAGES, items: server.items }, headers));
  }
  const setTimer = (fn, ms, every) => { timers.set(++timerId, { fn, at: now + (Number(ms) || 0), every }); return timerId; };
  const storage = () => { const m = new Map(); return { getItem: k => (m.has(k) ? m.get(k) : null), setItem: (k, v) => { m.set(k, String(v)); }, removeItem: k => { m.delete(k); } }; };
  const window = {
    document, location: { href: 'https://hive.example/', hash: '', search: '', pathname: '/', origin: 'https://hive.example', reload() { reloads++; } },
    navigator: { userAgent: 'node', language: 'en', languages: ['en'], onLine: true }, innerWidth: 1400, innerHeight: 900,
    addEventListener() {}, removeEventListener() {}, dispatchEvent() {}, matchMedia: () => ({ matches: false, addEventListener() {}, removeEventListener() {} }),
    fetch, getComputedStyle: () => ({ getPropertyValue: () => '' }), requestAnimationFrame: () => 0, cancelAnimationFrame() {}, requestIdleCallback: fn => setTimer(fn, 0),
    scrollTo() {}, scrollY: 0, setTimeout: (fn, ms) => setTimer(fn, ms), clearTimeout: id => timers.delete(id),
    setInterval: (fn, ms) => setTimer(fn, ms, ms), clearInterval: id => timers.delete(id),
  };
  window.window = window.self = window;
  window.__hiveSkinBoot = { layouts: { desktop: { order: [], hide: [], collapse: [], spans: {}, regions: {}, widgets: {} } }, active: 'default' };
  const noop = class { observe() {} unobserve() {} disconnect() {} postMessage() {} close() {} send() {} addEventListener() {} };
  const ctx = vm.createContext({
    window, document, localStorage: storage(), sessionStorage: kept || storage(), history: { replaceState() {}, pushState() {}, state: null }, performance: { now: () => now },
    console: { log() {}, info() {}, debug() {}, warn() {}, error(...a) { logged.push(a.map(x => (x && x.message) || String(x)).join(' ')); } },
    queueMicrotask, EventTarget, Event, CustomEvent, URL, URLSearchParams, AbortController, AbortSignal, TextEncoder, TextDecoder, Blob, FormData, structuredClone, Response, Headers,
    crypto: globalThis.crypto, atob, btoa, Date: Clock, CSS: { escape: String },
    EventSource: class { constructor() { this.on = {}; streams.push(this); } addEventListener(type, fn) { (this.on[type] ||= []).push(fn); } close() { this.closed = true; } },
    WebSocket: noop, MutationObserver: noop, ResizeObserver: noop, IntersectionObserver: noop, BroadcastChannel: noop, Notification: noop,
    ...Object.fromEntries(['navigator', 'location', 'matchMedia', 'getComputedStyle', 'requestAnimationFrame', 'cancelAnimationFrame', 'requestIdleCallback', 'setTimeout', 'clearTimeout', 'setInterval', 'clearInterval', 'fetch', 'scrollTo'].map(k => [k, window[k]])),
  });
  bundle.runInContext(ctx, { timeout: 20000 });
  // The page's own timers and streams are left out: each test starts what it
  // needs, so nothing else moves the board.
  timers.clear();
  const run = code => vm.runInContext(code, ctx);
  let rows = [], drawable = true;
  ctx.stageTrackerReconcile = (el, list) => {
    if (!drawable) throw new Error('the list cannot be drawn');
    rows = Array.from(list, r => r.key).filter(k => k.includes('#'));
    return { kept: 0, replaced: 0, entered: 0, exited: 0, deferred: 0 };
  };
  ctx.stageTrackerAnimateMoves = ctx.stageTrackerRenderLabelDialog = () => {};
  return {
    ctx, server, logged, reads, streams, run, els,
    rows: () => rows.map(k => Number(k.split('#')[1])).sort((a, b) => a - b),
    drawable: on => { drawable = on; },
    reloads: () => reloads,
    read: async () => { run('fetchStageTracker()'); await settle(); },
    // What the header says now, tags aside.
    says: () => run('stageTrackerUpdatedHtml(_stageTracker, Date.now(), _stageTrackerPollError, _stageTrackerPollErrorSince)').replace(/<[^>]+>/g, ''),
    // Move the clock, running every timer that falls due on the way.
    async pass(ms) {
      const end = now + ms;
      for (;;) {
        const due = [...timers].filter(([, t]) => t.at <= end).sort((a, b) => a[1].at - b[1].at)[0];
        if (!due) break;
        const [id, t] = due;
        now = Math.max(now, t.at);
        if (t.every) t.at = now + t.every; else timers.delete(id);
        t.fn();
        await settle();
      }
      now = end;
    },
  };
}

test('a row the server no longer lists leaves the page', async () => {
  const tab = openTab();
  tab.server.items = [pr(1), pr(2), pr(3)];
  await tab.read();
  assert.deepEqual(tab.rows(), [1, 2, 3]);
  tab.server.items = [pr(1), pr(3)];
  await tab.read();
  assert.deepEqual(tab.rows(), [1, 3]);
  assert.deepEqual(tab.logged, []);
});

test('one row that cannot be drawn is drawn plain, is logged, and the others follow the server', async () => {
  const tab = openTab();
  tab.server.items = [pr(1), pr(2), pr(3)];
  await tab.read();
  tab.server.items = [pr(1), broken(3)];
  await tab.read();
  assert.deepEqual(tab.rows(), [1, 3], 'the dropped row is gone and the malformed one is still listed');
  assert.match(tab.logged.join('\n'), /plain row for acme\/api#3/);
  assert.equal(tab.says(), 'updated 0s ago');
  await tab.pass(60000);
  await tab.read();
  assert.deepEqual(tab.rows(), [1, 3], 'an unchanged answer keeps it so');
});

test('a payload that could not be drawn is not "updated", and is drawn as soon as it can be', async () => {
  const tab = openTab();
  tab.server.items = [pr(1), pr(2)];
  await tab.read();
  await tab.pass(90000);
  tab.drawable(false);
  tab.server.items = [pr(1)];
  await tab.read();
  assert.equal(tab.says(), 'not updating: retrying · data from 1m ago');
  await tab.pass(2000);
  assert.match(tab.says(), /^not updating: retrying/, 'a 304 does not turn rows that were never drawn into fresh ones');
  tab.drawable(true);
  await tab.pass(15000);
  assert.deepEqual(tab.rows(), [1]);
  assert.match(tab.says(), /^updated \d+s ago$/);
});

test('when the board cannot be drawn, rows the server dropped leave all the same', async () => {
  const tab = openTab();
  tab.server.items = [pr(1), pr(2)];
  await tab.read();
  const row = key => { const el = element(); el.setAttribute('data-ham-key', key); el.remove = () => { el.gone = true; }; return el; };
  const drawn = ['acme/api/pr#1', 'acme/api/pr#2', 'acme/api/pr#7', 'group:acme/api'].map(row);
  tab.els.get('activity-monitor-panel').querySelectorAll = () => drawn;
  tab.drawable(false);
  tab.server.items = [{ ...pr(1), linked_prs: [{ number: 7, stage: 50 }] }];
  await tab.read();
  assert.deepEqual(drawn.map(el => !!el.gone), [false, true, false, false]);
});

test('the hive is away for a minute: the page asks less and less often, and has the new board seconds after it answers', async () => {
  const tab = openTab();
  tab.server.items = [pr(1), pr(2)];
  await tab.read();
  tab.server.status = 503;
  await tab.read();
  const asked = tab.reads.length;
  await tab.pass(60000);
  assert.equal(tab.says(), 'not updating: retrying · data from 1m ago');
  assert.deepEqual(tab.reads.slice(asked), [2000, 6000, 14000, 29000, 44000, 59000]);
  tab.server.status = 200;
  tab.server.items = [pr(2)];
  await tab.pass(15000);
  assert.deepEqual(tab.rows(), [2]);
  assert.match(tab.says(), /^updated \d+s ago$/);
  const recovered = tab.reads.length;
  await tab.pass(60000);
  assert.equal(tab.reads.length, recovered, 'the retries stop once a read succeeds');
});

test('a signed-out page says so and does not ask again and again', async () => {
  const tab = openTab();
  tab.server.items = [pr(1)];
  await tab.read();
  tab.server.status = 401;
  await tab.read();
  const asked = tab.reads.length;
  await tab.pass(60000);
  assert.equal(tab.reads.length, asked);
  assert.match(tab.says(), /^not updating: sign in again/);
});

test('a read a restart left hanging is given up, and its late failure does not undo a newer answer', async () => {
  const tab = openTab();
  tab.server.items = [pr(1), pr(2)];
  await tab.read();
  tab.server.hang = true;
  await tab.read();
  tab.server.hang = false;
  tab.server.items = [pr(2)];
  await tab.pass(1000);
  await tab.read();
  await tab.pass(46000);
  assert.match(tab.says(), /^updated \d+s ago$/);
  tab.server.hang = true;
  await tab.read();
  await tab.pass(46000);
  assert.match(tab.says(), /^not updating: retrying/, 'a read without an answer ends');
  tab.server.hang = false;
  await tab.pass(3000);
  assert.deepEqual(tab.rows(), [2]);
  assert.match(tab.says(), /^updated \d+s ago$/);
});

test('when the event stream comes back the board is read at once, and a new build reloads the page', async () => {
  const tab = openTab();
  tab.server.items = [pr(1), pr(2)];
  await tab.read();
  tab.run('startVersionCheck(); connect();');
  await settle();
  const frame = () => { tab.streams.at(-1).onopen(); return settle(); };
  await frame();
  assert.equal(tab.reads.length, 1, 'the first connection is not a recovery');

  const restart = async build => {
    tab.server.status = 503;
    tab.streams.at(-1).onerror();
    await tab.pass(60000);
    tab.server.status = 200;
    tab.server.build = build;
    await tab.pass(1);
    await frame();
  };
  tab.server.items = [pr(2)];
  await restart('aaaaaaa1');
  assert.deepEqual(tab.rows(), [2], 'no poll and no retry was waited for');
  assert.equal(tab.reloads(), 0, 'the same build: the page stays');
  await restart('bbbbbbb2');
  assert.equal(tab.reloads(), 1, 'another build: the page reloads itself');
});

test('the header makes one statement: never an age beside "stale"', async () => {
  const tab = openTab();
  tab.server.items = [pr(1)];
  await tab.read();
  await tab.pass(2000);
  assert.equal(tab.run('_stageTracker.source'), 'stale', 'the server is rebuilding');
  assert.equal(tab.says(), 'updated 2s ago');
  const phone = () => tab.run('stageTrackerFreshLineHtml(_stageTracker, Date.now())').replace(/<[^>]+>/g, '');
  assert.equal(phone(), '● updated 2s ago');
  tab.server.status = 500;
  await tab.read();
  assert.equal(tab.says(), 'not updating: retrying · data from 2s ago');
  assert.equal(phone(), tab.says(), 'the phone line says the same');
});

// ---- a reload, a filter, two pods (hivecommons/hive#28040) ----
const KEPT = 'hive.tracker.payload';
const shelf = (items, ageMs, full) => {
  const m = new Map([[KEPT, JSON.stringify({ generated_at: new Date(START - ageMs).toISOString(), cache_ttl_s: 120, stages: STAGES, items })]]);
  return { m, getItem: k => (m.has(k) ? m.get(k) : null), setItem(k, v) { if (full && k === KEPT) throw new Error('quota'); m.set(k, String(v)); }, removeItem: k => { m.delete(k); } };
};
const issue = (number, prNumber) => pr(number, { kind: 'issue', linked_prs: [{ number: prNumber, stage: 100, state: 'open', title: 'Fix', url: 'https://github.com/acme/api/pull/' + prNumber }] });

test('after a reload the rows the tab kept give way to the first answer', async () => {
  const tab = openTab(shelf([pr(1), pr(2)], 20000));
  tab.run('renderStageTracker()');
  assert.deepEqual(tab.rows(), [1, 2]);
  tab.server.items = [pr(1)];
  await tab.read();
  assert.deepEqual(tab.rows(), [1]);
});

test('a board kept longer than five minutes is not drawn after a reload', () => {
  const tab = openTab(shelf([pr(1), pr(2)], 9 * 60000));
  tab.run('renderStageTracker()');
  assert.deepEqual(tab.rows(), []);
});

test('an answer too large to keep does not leave an older one behind for the next reload', async () => {
  const kept = shelf([pr(1), pr(2)], 20000, true);
  const tab = openTab(kept);
  tab.server.items = [pr(1)];
  await tab.read();
  assert.equal(kept.m.has(KEPT), false);
});

test('a short list from a starting hive is held back for a minute, not for the whole warm-up', async () => {
  const tab = openTab();
  tab.server.items = [1, 2, 3, 4, 5].map(n => pr(n));
  await tab.read();
  tab.ctx.hiveWarmingUp = () => true;
  tab.server.items = [pr(1)];
  await tab.read();
  assert.equal(tab.rows().length, 5);
  assert.match(tab.says(), /^not updating: retrying/);
  await tab.pass(80000);
  assert.deepEqual(tab.rows(), [1]);
});

test('a filter, a star or a checked row does not keep a row the server dropped', async () => {
  const moving = { health_group: 'moving', simple: { stage: 'Merge queue', outcome: { state: 'moving' } } };
  for (const filter of ["{ health: 'moving' }", '{ starred: true }', '{}']) {
    const tab = openTab();
    tab.server.items = [pr(1, moving), pr(2, moving)];
    await tab.read();
    tab.run("_hamStars = new Set(['acme/api#1', 'acme/api#2']); _stageTrackerSel.add('acme/api/pr#2')");
    tab.run('_stageTrackerFilter = Object.assign(stageTrackerDefaultFilter(), ' + filter + '); renderStageTracker()');
    assert.deepEqual(tab.rows(), [1, 2], filter);
    tab.server.items = [pr(1, moving)];
    await tab.read();
    assert.deepEqual(tab.rows(), [1], filter);
  }
});

test('an older board from another pod does not bring a merged row back', async () => {
  const tab = openTab();
  tab.server.items = [issue(1, 11), issue(2, 12)];
  await tab.read();
  tab.run("_stageTrackerMergeState['acme/api/pr#12'] = true");
  await tab.pass(1000);
  tab.server.items = [issue(1, 11), Object.assign(issue(2, 12), { caption: 'as another pod has it' })];
  await tab.read();
  assert.deepEqual(tab.rows(), [1], 'its only pull request is merged, so it is in no live stage');
});

test('an answer built before the one on screen is not drawn, unless it keeps coming', async () => {
  const tab = openTab();
  tab.server.items = [pr(1)];
  await tab.read();
  tab.run('_stageTracker.generated_at = new Date(Date.now() + 5000).toISOString()');
  tab.server.items = [pr(1), pr(2)];
  await tab.read();
  assert.deepEqual(tab.rows(), [1]);
  await tab.pass(1000);
  await tab.read();
  await tab.read();
  await tab.read();
  assert.deepEqual(tab.rows(), [1, 2]);
});

// ---- the upgrade animation and the one reload (hivecommons/hive#28278, #28294) ----
test('the upgrade animation in the top bar runs while the page reconnects, and nothing else does', async () => {
  const tab = openTab();
  const el = tab.ctx.document.getElementById('oc-navbar-upgrade');
  el.hidden = true;
  const fail = async () => { tab.streams.at(-1).onerror(); await tab.pass(3000); };
  tab.run('connect()');
  tab.streams.at(-1).onopen();
  await fail();
  assert.equal(el.hidden, true, 'one lost stream is not a restart yet');
  await fail();
  await fail();
  assert.equal(el.hidden, false);
  assert.match(el.innerHTML, /oc-version-hive[\s\S]*Restarting hive…[\s\S]*reconnecting/);
  assert.match(el.title, /attempt 2 — jump to Version details$/);
  assert.equal(tab.els.has('hive-reconnect'), false);
  tab.streams.at(-1).onopen();
  assert.equal(el.hidden, true);
});

test('an announced upgrade keeps its own words while the page reconnects', () => {
  const tab = openTab();
  const el = tab.ctx.document.getElementById('oc-navbar-upgrade');
  tab.run("window._lastVersionContext = { upgradeProgress: { source: 'roll', phase: 'announced', target: 'bbbbbbb2', startedAt: Date.now() } }; versionNoteReconnecting(3)");
  assert.match(el.innerHTML, /Upgrading hive…[\s\S]*→ bbbbbbb/);
  assert.match(el.title, /attempt 3/);
  tab.run('versionNoteReconnecting(0)');
  assert.equal(el.hidden, false, 'when it ends is not decided here');
  assert.doesNotMatch(el.title, /attempt/);
});

test('the picture in the page for a script that did not load is the one the script draws', () => {
  const drawn = openTab().run("versionNavbarUpgradeHTML({ source: 'roll', phase: 'restarting' }, {})");
  assert.ok(html.includes(' hidden>' + drawn + '</button>'), 'html/topbar.html differs from versionNavbarUpgradeHTML');
});

test('a new build reloads the page once, and only onto the new script', async () => {
  const tab = openTab();
  const script = tab.els.get('hive-dashboard-main-script') || element();
  tab.els.set('hive-dashboard-main-script', script);
  script.src = 'https://hive.example/assets/dashboard-main.old.js';
  const served = [null, null, 'old', 'new', 'new'];
  tab.ctx.window.hiveServedScript = async () => { const b = served.shift(); if (!b) throw new Error('503'); return '/assets/dashboard-main.' + b + '.js'; };
  tab.run('reloadForNewVersion(); reloadForNewVersion();');
  await settle();
  await tab.pass(10000);
  assert.equal(tab.reloads(), 0, 'nobody answers, then the old pod does');
  await tab.pass(5000);
  assert.equal(tab.reloads(), 1);
  await tab.pass(120000);
  assert.equal(tab.reloads(), 1);
});

test('after the reload a hive that is still starting does not leave the board blank', async () => {
  const tab = openTab(shelf([pr(1), pr(2)], 60000));
  tab.ctx.fetch = async () => ({ ok: true, status: 200, headers: { get: () => null }, text: async () => '{"status":"initializing"}' });
  await tab.read();
  assert.deepEqual(tab.rows(), [1, 2], 'the kept board');
  assert.equal(tab.says(), 'not updating: retrying · data from 1m ago');
});
