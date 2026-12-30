// The "All agents" clanker rows must be current with what the clankers are
// doing, and must say so when they are not (hivecommons/hive#26140): the
// section polls the live roster on its own, prints "updated Ns ago", and when
// no news has come for too long it says once how old the rows are. It never
// dims them: the page being out of date is not the workers being idle.
//
// Executes the shipped functions from the generated dashboard bundle against
// a tiny fake DOM; no browser or Go process is started.
const { test } = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const html = fs.readFileSync(path.join(__dirname, 'static', 'index.html'), 'utf8');

// The dashboard's preference helper as shipped (js/dashboard-prefs.js), over
// the given storage: the agent tree keeps its folds through it.
const PREFS_SRC = fs.readFileSync(path.join(__dirname, 'static-src', 'js', 'dashboard-prefs.js'), 'utf8');
function prefsOn(storage) {
  return new Function('window', PREFS_SRC + '\nreturn hivePrefs;')({ localStorage: storage, sessionStorage: storage });
}

function extractFunction(text, name) {
  let start = text.indexOf('async function ' + name + '(');
  if (start === -1) start = text.indexOf('function ' + name + '(');
  assert.notEqual(start, -1, `${name} function exists`);
  const brace = text.indexOf('{', text.indexOf(')', start));
  let depth = 0;
  for (let i = brace; i < text.length; i++) {
    const ch = text[i];
    if (ch === '{') depth++;
    if (ch === '}') depth--;
    if (depth === 0) return text.slice(start, i + 1);
  }
  throw new Error(`unterminated ${name}`);
}

function extractConst(text, name) {
  const m = new RegExp('const ' + name + ' = [^;]*;').exec(text);
  assert.ok(m, `${name} constant exists`);
  return m[0];
}

// The "All agents" tree helpers (#27652) the shipped ocUpdateSidebarAgents
// builds its sections with: one marked block of constants and functions.
function agentTreeHelpers(text) {
  const m = text.match(/\/\/ agent tree helpers begin\n([\s\S]*?)\/\/ agent tree helpers end/);
  assert.ok(m, 'agent tree helpers not found');
  return m[1];
}

function esc(s) {
  return String(s == null ? '' : s).replace(/[&<>"']/g, c => (
    { '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]
  ));
}

const CONSTS = [
  'CLANKER_ROSTER_URL', 'CLANKER_ROSTER_POLL_MS', 'CLANKER_ROSTER_TIMEOUT_MS',
  'CLANKER_ROSTER_STALE_AFTER_MS', 'CLANKER_ROSTER_TICK_MS', 'CLANKER_ROSTER_HTTP_NOT_FOUND',
  'CLANKER_ROSTER_HEAD_CHARS', '_clankerRoster',
];
const FUNCS = [
  'clankerRosterAgents', 'clankerRosterNoteSuccess', 'clankerRosterNoteFailure', 'clankerRosterNowMs',
  'clankerRosterAge', 'clankerRosterFreshness', 'clankerRosterNotePushed', 'ocPollClankerRoster',
  'ocTickClankerRosterFreshness', 'ocStartClankerRosterPoll', '_clankerItemMetaHTML', '_clankerInstanceMetaHTML',
  '_clankerGroupKey', '_clankerSinceMs', '_clankerRowGroups', '_clankerItemsText', '_sidebarClankerAgents',
  'clankerRosterTaskAgents', '_sidebarClankerTaskAgents',
  '_sidebarUnregisteredClankerRoles', '_clankerPersistKey', '_clankerDomKey', '_clankerSafeURL',
  '_clankerActiveItemURL', '_clankerActiveItemHTML', '_clankerInstanceHTML', '_sidebarDoctors',
  // The shipped ocUpdateSidebarAgents also renders the governor's cadence
  // markers (#26195) and the drain-mode markers (#26131) on the same clanker
  // rows this roster feeds, so its helpers ride along exactly as
  // sidebar_clanker_group.test.js extracts them; without them the render
  // path dies on a ReferenceError long before the roster's own behaviour.
  'agentDrainPaused', 'drainPauseReason', 'drainPauseUntilText', 'drainPauseLabel', 'drainPauseMarkerHTML',
  'roleCadenceFor', 'roleCadenceTimeText', 'roleCadenceState', 'roleCadenceLabel', 'roleCadenceTip',
  'roleCadenceMarkerHTML', '_sidebarRoleCadences',
  '_clankerRowStateWord', '_clankerGroupStateText', '_clankerGroupStateHTML', 'roleLastTurnText', 'roleLastTurnHTML', 'roleLastTurnItems', 'roleLastTurnItemsHTML', '_clankerTurnFocus', 'clankerRosterCadences',
  'ocUpdateSidebarAgents',
];

// A page: the shipped roster and sidebar functions in one context, with a
// clock and a fetch the test controls. Every clanker group is expanded so the
// instance rows are in the markup.
function page(options) {
  options = options || {};
  const els = {};
  const el = id => (els[id] || (els[id] = {
    id, innerHTML: '', textContent: '', dataset: {},
    classList: { add() {}, remove() {}, toggle() {}, contains() { return false; } },
    querySelectorAll() { return []; },
  }));
  const clock = { now: options.now || Date.parse('2026-12-22T13:00:00Z') };
  const intervals = {};
  const listeners = {};
  const fetches = [];
  const collapsed = new Proxy({}, { get: () => false, has: () => true, ownKeys: () => [], getOwnPropertyDescriptor: () => undefined });
  const ctx = {
    window: { _lastAgents: [], _lastDoctors: [] },
    document: {
      visibilityState: 'visible',
      getElementById: id => el(id),
      addEventListener(name, fn) { listeners[name] = fn; },
    },
    localStorage: { getItem() { return null; }, setItem() {} },
    hivePrefs: prefsOn({ getItem() { return null; }, setItem() {} }),
    esc,
    escapeHtml: esc,
    safeJsonParse: () => collapsed,
    allOpen: collapsed,
    // The drain and cadence markers format their deadline through the
    // dashboard's own formatter; a fixed stand-in keeps the test independent
    // of the runner's time zone (same stand-in as sidebar_clanker_group.test.js).
    formatDashboardDateTime: (d, opts, iso) => 'HH:MM<' + iso + '>',
    isNaN,
    _sidebarAgents: () => [],
    _sidebarBuildGroups: () => [{ name: null, agents: [] }],
    agentQueueEffectRenderChips() {},
    agentQueueEffectApplyFilter() {},
    _sidebarAttachDragHandlers() {},
    ocRefreshDrainState() {},
    navGroupsRefresh() {},
    ocUpdateSidebarDoctors() {},
    avatarImg: () => '<img class="oc-avatar">',
    ghAvatarURL: login => 'https://avatars.example/' + login,
    dashboardSetInterval(key, fn, ms) { intervals[key] = { fn, ms }; },
    setTimeout, clearTimeout, AbortController,
    fetch(url, init) {
      fetches.push({ url, init });
      return options.fetch ? options.fetch(url, init) : Promise.reject(new Error('no fetch stubbed'));
    },
    Date: class extends Date {
      constructor(...args) { if (args.length) { super(...args); } else { super(clock.now); } }
      static now() { return clock.now; }
    },
  };
  ctx.window.document = ctx.document;
  vm.runInNewContext(['let _drainRowsDrained = false;'].concat(
    CONSTS.map(n => extractConst(html, n)),
    FUNCS.map(n => extractFunction(html, n)),
    agentTreeHelpers(html),
    // Every heading of the tree open, whatever its default: the later
    // declaration replaces the shipped reader for this page only.
    'function agentTreeFoldsRead() { return allOpen; }',
    'const OC_NAV_AVATAR_PX = 18;',
    'this.api = { state: _clankerRoster, poll: ocPollClankerRoster, tick: ocTickClankerRosterFreshness, start: ocStartClankerRosterPoll,' +
    ' freshness: clankerRosterFreshness, notePushed: clankerRosterNotePushed, age: clankerRosterAge, nowMs: clankerRosterNowMs,' +
    ' render: ocUpdateSidebarAgents, noteSuccess: clankerRosterNoteSuccess, noteFailure: clankerRosterNoteFailure,' +
    ' consts: { poll: CLANKER_ROSTER_POLL_MS, timeout: CLANKER_ROSTER_TIMEOUT_MS, staleAfter: CLANKER_ROSTER_STALE_AFTER_MS, tick: CLANKER_ROSTER_TICK_MS, url: CLANKER_ROSTER_URL } };',
  ).join('\n'), ctx);
  return {
    api: ctx.api, win: ctx.window, doc: ctx.document, clock, intervals, listeners, fetches,
    body: () => el('oc-agent-tree').innerHTML,
    count: () => el('oc-agent-tree-count').textContent,
    freshnessEl: () => el('oc-clanker-freshness'),
  };
}

const ok = body => Promise.resolve({ ok: true, status: 200, json: () => Promise.resolve(body) });
const status = code => Promise.resolve({ ok: false, status: code, json: () => Promise.resolve({}) });

function worker(instance, extra) {
  return Object.assign({
    login: 'alice', role: 'reviewer', transport: 'external', instance, admitted: false,
    since: '2026-12-22T12:00:00Z', state: 'idle',
  }, extra || {});
}

function roster(agents, generatedAt) {
  return { ok: true, generated_at: generatedAt || '2026-12-22T13:00:00Z', count: agents.length, agents };
}

function groupCount(body) {
  const m = /data-clanker-count="(\d+)"/.exec(body);
  return m ? Number(m[1]) : 1;
}

function instanceRows(body) {
  return body.match(/<div class="oc-clanker-instance"[\s\S]*?<\/div>/g) || [];
}

test('the freshness line counts up while fresh and says how old the news is once stale', () => {
  const { freshness, consts, age } = page().api;
  const base = 1000000;
  const at = (state, ms) => freshness(state, base + ms, consts.staleAfter);

  assert.equal(at({ receivedAtMs: 0, failedAtMs: 0 }, 0).show, false, 'before the first poll the roster is not the source and says nothing');
  assert.equal(at({ receivedAtMs: base, failedAtMs: base + 1, unsupported: true }, 0).show, false, 'a hub without the route shows no roster freshness');

  const fresh = at({ receivedAtMs: base, failedAtMs: 0 }, 3400);
  assert.deepEqual([fresh.show, fresh.stale, fresh.failed, fresh.text], [true, false, false, 'updated 3s ago']);
  assert.equal(at({ receivedAtMs: base, failedAtMs: 0 }, consts.staleAfter).stale, false, 'exactly at the threshold is not yet stale');

  // One failed poll says nothing about the workers: the rows are as fresh as
  // the last news, whichever way the poll went.
  const failed = at({ receivedAtMs: base, failedAtMs: base + 5000 }, 5001);
  assert.deepEqual([failed.failed, failed.stale, failed.text], [true, false, 'updated 5s ago']);

  const old = at({ receivedAtMs: base, failedAtMs: base + 5000 }, 3 * 60 * 1000);
  assert.deepEqual([old.stale, old.text], [true, 'ClankeR status last updated 3m ago; the rows show that moment']);

  const never = at({ receivedAtMs: 0, failedAtMs: base }, 100);
  assert.equal(never.stale, true);
  assert.match(never.text, /last status update/);

  assert.deepEqual([0, 59000, 60000, 3599000, 3600000, 3900000, -5000].map(age), ['0s', '59s', '1m', '59m', '1h', '1h 5m', '0s']);
  assert.ok(consts.staleAfter >= consts.timeout + consts.poll, 'one slow answer that still arrives never marks the rows old');
});

test('a roster answer replaces the status rows, and the header count equals the rows under it', async () => {
  const live = [worker('worker-1'), worker('worker-2')];
  const p = page({ fetch: () => ok(roster(live)) });
  // What the status channels last delivered: 36 instances, most long gone.
  p.win._lastClankerAgents = Array.from({ length: 36 }, (_, i) => worker('worker-old-' + i));
  p.api.render();
  assert.equal(groupCount(p.body()), 36, 'before the first roster answer the status rows are drawn');
  assert.doesNotMatch(p.body(), /oc-clanker-freshness/, 'and no roster freshness is claimed for them');

  await p.api.poll();
  assert.equal(p.fetches[0].url, '/api/clankers/roster');
  assert.equal(p.fetches[0].init.cache, 'no-store');
  assert.equal(groupCount(p.body()), 2, 'the group header counts the live rows');
  assert.equal(instanceRows(p.body()).length, 2, 'and exactly that many instance rows are listed');
  assert.equal(p.count(), '(2)');
  assert.doesNotMatch(p.body(), /worker-old-/);
  assert.match(p.body(), /<div class="oc-clanker-freshness" id="oc-clanker-freshness" role="status"[^>]*>updated 0s ago<\/div>/);
  assert.doesNotMatch(p.body(), /oc-clanker-stale/);

  // A later status frame must not bring the old rows back.
  p.win._lastClankerAgents = Array.from({ length: 36 }, (_, i) => worker('worker-old-' + i));
  p.api.render();
  assert.equal(groupCount(p.body()), 2);

  // The roster saying "none" clears the rows; it is not a reason to fall back.
  const empty = page({ fetch: () => ok(roster([])) });
  empty.win._lastClankerAgents = [worker('worker-gone')];
  await empty.api.poll();
  assert.doesNotMatch(empty.body(), /worker-gone/);
  assert.equal(empty.count(), '(0)');
});

test('failing polls never dim the rows; old news is told once, and the workers\' ages stand still', async () => {
  const alive = () => worker('worker-1', { lastSeen: '2026-12-22T12:59:55Z' });
  let answer = () => ok(roster([alive(), worker('worker-2')]));
  const p = page({ fetch: () => answer() });
  await p.api.poll();
  const goodAt = p.clock.now;

  p.clock.now += 5000;
  answer = () => status(503);
  await p.api.poll();
  assert.equal(instanceRows(p.body()).length, 2, 'the last rows stay on screen');
  assert.ok(p.body().includes('>updated 5s ago</div>'), 'one failed poll changes nothing');
  assert.doesNotMatch(p.body(), /oc-clanker-freshness-stale/);

  // A request that throws (network down, timed out) is the same failure.
  p.clock.now = goodAt + 3 * 60 * 1000;
  answer = () => Promise.reject(new Error('network down'));
  await p.api.poll();
  const want = 'ClankeR status last updated 3m ago; the rows show that moment';
  assert.equal(p.body().split('>' + want + '</div>').length, 2, 'said once: ' + p.body());
  assert.match(p.body(), /class="oc-clanker-freshness oc-clanker-freshness-stale" id="oc-clanker-freshness" role="status"/);
  assert.ok(p.body().includes('network down'), 'the hover names why the poll failed');
  assert.doesNotMatch(p.body(), /oc-clanker-stale/, 'no row is dimmed');
  assert.doesNotMatch(p.body(), /seen 3m ago/, 'the page\'s silence is not the worker\'s');

  // The next good answer is fresh again, with the rows it carries.
  answer = () => ok(roster([worker('worker-2')], '2026-12-22T13:03:00Z'));
  await p.api.poll();
  assert.ok(p.body().includes('>updated 0s ago</div>'));
  assert.equal(instanceRows(p.body()).length, 1);
});

test('rows the hive pushes keep the panel current while polls do not answer', async () => {
  const p = page({ fetch: () => ok(Object.assign(roster([worker('worker-1')]), { task_agents: [] })) });
  p.api.notePushed(p.api.state, { clankerAgents: [worker('worker-early')] }, p.clock.now);
  assert.equal(p.api.state.agents, null, 'a frame does not make the roster the source before it has answered');
  await p.api.poll();

  p.clock.now += 3 * 60 * 1000;
  p.api.notePushed(p.api.state, { clankerAgents: [worker('worker-2', { lastSeen: '2026-12-22T13:02:50Z' })], clankerTaskAgents: [] }, p.clock.now);
  p.api.render();
  assert.match(p.body(), /worker-2/);
  assert.doesNotMatch(p.body(), /worker-1/);
  assert.ok(p.body().includes('>updated 0s ago</div>'));
  assert.ok(p.body().includes('>seen 10s ago</span>'), 'ages are on the hub\'s clock: ' + p.body());

  // Go leaves an empty list out of the frame: that is nobody, not no news.
  p.api.notePushed(p.api.state, {}, p.clock.now);
  assert.equal(p.api.state.agents.length + p.api.state.taskAgents.length, 0);
  p.api.notePushed(p.api.state, null, p.clock.now + 1);
  assert.equal(p.api.state.receivedAtMs, p.clock.now, 'a frame with no payload is no news');
});

test('rows go stale on the clock alone when no poll answers', async () => {
  const p = page({ fetch: () => ok(roster([worker('worker-1')])) });
  await p.api.poll();
  const goodAt = p.clock.now;
  const line = p.freshnessEl();

  // The ticker keeps the age counting without a repaint.
  p.clock.now += 4000;
  line.textContent = 'updated 0s ago';
  const before = p.body();
  p.api.tick();
  assert.equal(line.textContent, 'updated 4s ago');
  assert.equal(p.body(), before, 'a tick inside the fresh window repaints nothing');

  p.clock.now = goodAt + p.api.consts.staleAfter + 2000;
  p.api.tick();
  assert.ok(p.body().includes('>ClankeR status last updated 32s ago; the rows show that moment</div>'), p.body());
  assert.match(p.body(), /worker-1/);
});

test('a hub without the roster route leaves the status rows in charge', async () => {
  const p = page({ fetch: () => status(404) });
  p.win._lastClankerAgents = [worker('worker-status')];
  await p.api.poll();
  assert.match(p.body(), /worker-status/);
  assert.doesNotMatch(p.body(), /oc-clanker-freshness|oc-clanker-stale/, 'no roster freshness is claimed for status rows');
  await p.api.poll();
  assert.equal(p.fetches.length, 1, 'the poll stops asking a hub that has no such route');
});

test('the poll starts at once, repeats on its interval, and skips a hidden tab', async () => {
  const p = page({ fetch: () => ok(roster([worker('worker-1')])) });
  p.api.start();
  assert.equal(p.fetches.length, 1, 'the first poll does not wait for the interval');
  assert.equal(p.intervals['clanker-roster-poll'].ms, p.api.consts.poll);
  assert.equal(p.intervals['clanker-roster-freshness'].ms, p.api.consts.tick);
  await new Promise(resolve => setImmediate(resolve));

  p.doc.visibilityState = 'hidden';
  p.intervals['clanker-roster-poll'].fn();
  assert.equal(p.fetches.length, 1, 'a hidden tab does not poll');
  p.doc.visibilityState = 'visible';
  p.listeners.visibilitychange();
  assert.equal(p.fetches.length, 2, 'and asks again the moment it is shown');
});

test('an instance row shows its state, the item with its head, since when, last seen and the claim', async () => {
  const agents = [
    worker('worker-busy', {
      state: 'reviewing', lastSeen: '2026-12-22T12:59:48Z',
      items: [{
        repo: 'acme/widgets', number: 42, kind: 'review', state: 'working', headSha: '0a1b2c3d4e5f', source: 'ledger',
        since: '2026-12-22T12:56:00Z', claimState: 'live', claimHolder: 'alice#pod-worker-busy', claimExpiresAt: '2026-12-22T13:01:30Z',
      }],
    }),
    worker('worker-claiming', { state: 'claiming', lastSeen: '2026-12-22T12:59:55Z' }),
    worker('worker-flagged', {
      state: 'reviewing', lastSeen: '2026-12-22T12:58:00Z',
      mismatch: 'the heartbeat reports acme/widgets#7, but this instance holds no live claim on it (lapsed or released)',
      items: [{ repo: 'acme/widgets', number: 7, kind: 'review', state: 'working', claimState: 'none', since: '2026-12-22T12:30:00Z' }],
    }),
    worker('worker-taken', {
      state: 'reviewing',
      items: [{ repo: 'acme/widgets', number: 9, kind: 'review', state: 'working', claimState: 'none', claimHolder: 'bob#elsewhere' }],
    }),
    worker('worker-plain', { state: '', items: [{ repo: 'acme/widgets', number: 1, kind: 'task', state: 'working' }] }),
  ];
  // The tab's clock is five minutes off the hub's: ages are still the hub's.
  const p = page({ now: Date.parse('2026-12-22T13:05:00Z'), fetch: () => ok(roster(agents, '2026-12-22T13:00:00Z')) });
  await p.api.poll();
  const rowsByInstance = {};
  instanceRows(p.body()).forEach(row => { rowsByInstance[/oc-clanker-instance-id" title="([^" ]+)/.exec(row)[1]] = row; });

  const busy = rowsByInstance['worker-busy'];
  assert.ok(busy.includes('data-clanker-state="reviewing"'), busy);
  assert.ok(busy.includes('<span class="oc-clanker-item-ref">acme/widgets#42</span>'), busy);
  assert.ok(busy.includes('<span class="oc-clanker-item-state">reviewing</span>'), 'the row prints the hub\'s state, not the heartbeat\'s "working": ' + busy);
  assert.ok(busy.includes('>@0a1b2c3</span>'), 'head, shortened: ' + busy);
  assert.ok(busy.includes('title="head 0a1b2c3d4e5f"'), busy);
  assert.ok(busy.includes('>for 4m</span>'), 'how long it has held the item: ' + busy);
  assert.ok(busy.includes('>claim 1m left</span>'), 'claim expiry: ' + busy);
  assert.ok(busy.includes('claim held by alice#pod-worker-busy, expires 2026-12-22T13:01:30Z'), busy);
  assert.ok(busy.includes('>seen 12s ago</span>'), 'last heard from: ' + busy);
  assert.ok(!busy.includes('oc-clanker-mismatch'), busy);

  const claiming = rowsByInstance['worker-claiming'];
  assert.ok(claiming.includes('<span class="oc-clanker-idle">claiming</span>'), 'a worker mid-claim is not shown idle: ' + claiming);
  assert.ok(claiming.includes('>seen 5s ago</span>'), claiming);

  const flagged = rowsByInstance['worker-flagged'];
  assert.ok(flagged.includes('<span class="oc-clanker-mismatch"'), flagged);
  assert.ok(flagged.includes('holds no live claim on it (lapsed or released)'), 'the hub\'s sentence rides the hover: ' + flagged);
  assert.ok(flagged.includes('oc-clanker-item-unclaimed'), flagged);
  assert.ok(flagged.includes('>no live claim</span>'), flagged);
  assert.ok(flagged.includes('>for 30m</span>'), flagged);
  assert.ok(flagged.includes('>seen 2m ago</span>'), flagged);

  const taken = rowsByInstance['worker-taken'];
  assert.ok(taken.includes('>claimed by another</span>'), taken);
  assert.ok(taken.includes('the claim ledger says bob#elsewhere holds this item'), taken);

  // A row from a hub that sends none of the new fields is unchanged.
  const plain = rowsByInstance['worker-plain'];
  assert.ok(plain.includes('<span class="oc-clanker-item-state">working</span>'), plain);
  assert.doesNotMatch(plain, /oc-clanker-item-head|oc-clanker-item-since|oc-clanker-item-claim|oc-clanker-seen|oc-clanker-mismatch|data-clanker-state/);
});

test('a row and its hover come from one answer: a newer status alone changes neither', async () => {
  const turn = (id, status) => ({ role: 'reviewer', mode: 'busy', cadence: '1h', enforced: true, last_turn: { turn_id: id, started_at: '2026-12-22T12:59:00Z', status } });
  const producing = worker('run-1', { state: 'producing', items: [{ kind: 'turn', state: 'producing', source: 'turn', since: '2026-12-22T12:59:00Z' }] });
  let answer = () => ok(Object.assign(roster([producing]), { role_cadences: [turn('t1', 'running')] }));
  const p = page({ fetch: () => answer() });
  await p.api.poll();
  assert.match(p.body(), />producing · 1m</);
  assert.match(p.body(), /Last turn: started [^\n]*running/);

  // The status payload is ahead of the roster: the turn is over there.
  p.win._lastClankerRoleCadences = [turn('t1', 'ok')];
  p.api.render();
  assert.match(p.body(), />producing · 1m</);
  assert.match(p.body(), /Last turn: started [^\n]*running/, 'the hover does not run ahead of its row');

  // A pushed frame brings both, and a poll answer built before it brings neither back.
  p.clock.now += 10000;
  p.api.notePushed(p.api.state, { clankerAgents: [worker('worker-1')], clankerRoleCadences: [turn('t1', 'ok')] }, p.clock.now);
  answer = () => ok(Object.assign(roster([producing], '2026-12-22T13:00:05Z'), { role_cadences: [turn('t1', 'running')] }));
  await p.api.poll();
  assert.doesNotMatch(p.body(), /producing/);
  assert.match(p.body(), /Last turn: started [^\n]*, ok/);

  // An older hive sends no role list with its roster: the status one is used.
  const old = page({ fetch: () => ok(roster([worker('worker-1')])) });
  old.win._lastClankerRoleCadences = [turn('t2', 'ok')];
  await old.api.poll();
  assert.match(old.body(), /Last turn: started [^\n]*, ok/);
});
