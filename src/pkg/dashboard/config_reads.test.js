// Settings and dialog load times: the dialog is drawn before its data is
// there, one tab's reads start together, no read is made twice, and settings
// shown from the last open cannot be edited until the hive has answered.
// Runs the shipped functions against a tiny fake DOM and a fetch the test
// answers by hand. Run: node --test src/pkg/dashboard/config_reads.test.js
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const source = name => fs.readFileSync(path.join(__dirname, 'static-src/js', name + '.js'), 'utf8');
const fn = (file, name) => {
  const found = source(file).match(new RegExp('    (?:async )?function ' + name + '\\([^\\n]*\\) \\{[\\s\\S]*?\\n    \\}\\n'));
  assert.ok(found, name);
  return found[0];
};
const tick = async () => { for (let i = 0; i < 12; i++) await Promise.resolve(); await new Promise(r => setImmediate(r)); };

function element() {
  const el = { hidden: false, textContent: '', dataset: {}, children: [], scrollTop: 0, scrollIntoView() {}, remove() {}, classes: new Set(['hidden']) };
  el.classList = { add: c => el.classes.add(c), remove: c => el.classes.delete(c), contains: c => el.classes.has(c), toggle() {} };
  let html = '';
  Object.defineProperty(el, 'innerHTML', { get: () => html, set: v => { html = v; el.children = v ? [{ inert: false }] : []; } });
  return el;
}

// The page: fetches are recorded with the tick they were made on and stay
// open until the test answers them.
function page(role = 'owner') {
  const els = {};
  const byId = id => (id === 'config-checking' || id === 'config-chat-proposal-banner' ? null : (els[id] ||= element()));
  const listeners = {};
  const requests = [];
  const timers = [];
  const send = (url, opts) => new Promise((resolve, reject) => {
    const req = {
      url, method: (opts && opts.method) || 'GET', headers: (opts && opts.headers) || null,
      reply: (body, status = 200) => resolve(new Response(JSON.stringify(body), { status })),
      fail: reject,
    };
    requests.push(req);
  });
  const ctx = {
    console, Response, Promise, Map, Set, Array, JSON, Object, Date, Math, String, AbortController, Error,
    timers, setTimeout: f => timers.push(f), clearTimeout() { timers.length = 0; }, encodeURIComponent, decodeURIComponent, location: { hash: '' },
    history: { replaceState() {} },
    document: {
      getElementById: byId,
      querySelector: sel => byId(sel),
      querySelectorAll: () => [],
      createElement: () => { const el = element(); el.style = {}; el.setAttribute = () => {}; return el; },
      addEventListener: (type, f) => { (listeners[type] ||= []).push(f); },
    },
    drawn: [],
    viewerIsOwner: () => role === 'owner',
    hiveRememberModalOpen() {}, setupSettingsSearchControls() {}, configRailBind() {}, showToast() {},
    settingsAnnotateRows() {}, renderGateRegressionBanner: () => '', syncRepoSaveGuard() {},
    settingsSearchPrefill() {}, settingsSearchOpenKey: () => true,
    renderAgentTab: tab => 'agent ' + tab,
    reportFetchFailure: async () => false,
  };
  ctx.window = ctx;
  ctx.fetch = send;
  // A tab's own loaders do nothing here: the reads are what is tested.
  const renderTab = fn('config-tabs', 'renderConfigTab');
  for (const [, name] of renderTab.matchAll(/\b((?:load|fetch|init|refresh|gov|prn|renderPublic)\w+)\(/g)) ctx[name] ||= () => {};
  vm.createContext(ctx);
  vm.runInContext(`
    let _configModalOpen = false, _configState = {}, _configLoadSeq = 0, _configLoadAbort = null;
    const CONFIG_LOAD_TIMEOUT_MS = 12000, AGENT_PROMPTS_TAB = 'Prior Prompts';
    const _configTabMemory = {}, GOVERNOR_CONFIG_TABS = ['General', 'Meeting attendee', 'Repos'], AGENT_CONFIG_TABS = ['General'], AGENT_CREATE_TABS = ['Import'];
    let _settingsSearch = { active: false, index: null };
    function renderGovernorTab(tab) { drawn.push(tab + ' ' + JSON.stringify(_configState.data)); return 'tab ' + tab; }
    function renderConfigLoadError() { document.getElementById('config-body').innerHTML = 'load error'; }
  ` + source('config-reads') + fn('config-dialog', 'openConfigDialog') + fn('config-dialog', 'closeConfigDialog') +
    fn('config-dialog', 'switchConfigTab') + fn('config-dialog', 'loadConfigData') +
    renderTab, ctx);
  const run = code => vm.runInContext(code, ctx);
  const settingsButton = { dataset: { action: 'openConfigDialog', arg0: 'governor' } };
  const hover = () => listeners.pointerover.forEach(f => f({ target: { closest: () => settingsButton } }));
  const open = tab => run(`openConfigDialog('governor', null, ${JSON.stringify(tab || null)})`);
  const urls = () => requests.map(r => r.url);
  const pending = url => requests.filter(r => r.url === url).at(-1);
  return { ctx, run, open, hover, urls, pending, requests, body: byId('config-body'), overlay: byId('config-overlay'), timers,
    // The note is what the footer was given; it says nothing before its delay.
    noteAfterDelay: () => { let given = null; byId('#config-overlay .config-footer').prepend = n => { given = n; }; timers.splice(0).forEach(f => f()); return given && given.textContent; } };
}

const CONFIG = '/api/config/governor';

test('the dialog is on screen before its data arrives, and asks once', async () => {
  const p = page();
  p.open();
  assert.equal(p.overlay.classes.has('hidden'), false);
  assert.match(p.body.innerHTML, /Loading/);
  await tick();
  assert.deepEqual(p.urls(), [CONFIG]);
  p.pending(CONFIG).reply({ general: { a: 1 } });
  await tick();
  assert.match(p.body.innerHTML, /tab General/);
  assert.equal(p.body.children[0].inert, false);
});

test('all reads of a tab start together, with the settings themselves', async () => {
  const p = page();
  p.open('Meeting attendee');
  await tick();
  // Nothing has been answered yet, so none of these waited for another.
  assert.deepEqual(p.urls().sort(), [CONFIG, '/api/meetings/calendar-emails', '/api/meetings/model', '/api/meetings/persona'].sort());
});

test('a loader joins the read on its way and the kept answer: no read is made twice', async () => {
  const p = page();
  p.run("configWarmTab('Repos')");
  const url = '/api/config/reference-repos';
  const first = p.run(`fetch('${url}').then(r => r.json())`);
  const second = p.run(`fetch('${url}').then(r => r.json())`);
  await tick();
  assert.equal(p.urls().filter(u => u === url).length, 1);
  p.pending(url).reply({ n: 1 });
  assert.equal((await first).n, 1);
  assert.equal((await second).n, 1);
  assert.equal((await p.run(`fetch('${url}').then(r => r.json())`)).n, 1);
  assert.equal(p.urls().filter(u => u === url).length, 1);
});

test('a read with its own headers does not join a header-less warmed read', async () => {
  const p = page();
  p.run("configWarmTab('Hub')");
  const url = '/api/contributors';
  // The model-exceptions loader sends its Authorization; the warm sent none.
  const authed = p.run(`fetch('${url}', { headers: { Authorization: 'Bearer t' } }).then(r => r.status)`);
  await tick();
  const reads = p.requests.filter(r => r.url === url);
  assert.equal(reads.length, 2, 'the loader sends its own read, it does not join the warm');
  assert.equal(reads[0].headers, null);
  assert.equal(reads[1].headers.Authorization, 'Bearer t');
  reads[0].reply({}, 401); // on a token-secured spoke the header-less warm is refused
  reads[1].reply({ contributors: [] });
  assert.equal(await authed, 200);
});

test('a write to the hive drops what was kept; a heartbeat or a preview does not', async () => {
  const p = page();
  const url = '/api/config/channels';
  const read = () => p.run(`fetch('${url}')`);
  read(); await tick(); p.pending(url).reply({}); await tick();
  p.run("fetch('/api/presence', { method: 'POST' })"); p.pending('/api/presence').reply({}); await tick();
  p.run("fetch('/api/skins/preview', { method: 'POST' })"); p.pending('/api/skins/preview').reply({}); await tick();
  read(); await tick();
  assert.equal(p.urls().filter(u => u === url).length, 1);
  p.run("fetch('/api/config/channels', { method: 'PUT' })"); p.pending(url).reply({}); await tick();
  read(); await tick();
  assert.equal(p.requests.filter(r => r.url === url && r.method === 'GET').length, 2);
});

test('a refusal is not kept, and only listed reads are shared', async () => {
  const p = page();
  const url = '/api/config/variables', listed = '/api/config/skills';
  p.run(`fetch('${listed}')`); await tick(); p.pending(listed).reply({}, 503); await tick();
  p.run(`fetch('${listed}')`); await tick();
  assert.equal(p.urls().filter(u => u === listed).length, 2);
  p.run(`fetch('${url}'); fetch('${url}')`); await tick();
  assert.equal(p.urls().filter(u => u === url).length, 2);
});

test('a viewer who is not an owner starts no extra reads', async () => {
  const p = page('read');
  p.open('Repos');
  await tick();
  assert.deepEqual(p.urls(), [CONFIG]);
});

test('the second open draws the last settings at once, locked until the hive answers', async () => {
  const p = page();
  p.open(); await tick(); p.pending(CONFIG).reply({ v: 1 }); await tick();
  p.run('closeConfigDialog()');
  p.ctx.drawn.length = 0;
  p.open();
  assert.deepEqual(p.ctx.drawn, ['General {"v":1}']);
  assert.equal(p.body.children[0].inert, true);
  assert.match(p.noteAfterDelay(), /^Checking for newer settings/);
  await tick();
  p.pending(CONFIG).reply({ v: 1 });
  await tick();
  assert.equal(p.body.children[0].inert, false);
  assert.equal(p.noteAfterDelay(), null);
  assert.equal(p.ctx.drawn.length, 1, 'the same settings are not drawn again');
});

test('settings that changed meanwhile are drawn again at the same place', async () => {
  const p = page();
  p.open(); await tick(); p.pending(CONFIG).reply({ v: 1 }); await tick();
  p.run('closeConfigDialog()');
  p.open(); await tick();
  p.body.scrollTop = 240;
  p.pending(CONFIG).reply({ v: 2 });
  await tick();
  assert.deepEqual(p.ctx.drawn.at(-1), 'General {"v":2}');
  assert.equal(p.body.scrollTop, 240);
  assert.equal(p.body.children[0].inert, false);
});

test('settings that cannot be confirmed are not left on screen', async () => {
  const p = page();
  p.open(); await tick(); p.pending(CONFIG).reply({ v: 1 }); await tick();
  p.run('closeConfigDialog()');
  p.open(); await tick();
  p.pending(CONFIG).reply({}, 500);
  await tick();
  assert.equal(p.body.innerHTML, 'load error');
});

test('a write forgets the last settings: the next open does not show the old value', async () => {
  const p = page();
  p.open(); await tick(); p.pending(CONFIG).reply({ v: 1 }); await tick();
  p.run('closeConfigDialog()');
  p.run("fetch('/api/config/governor', { method: 'PUT' })"); p.pending(CONFIG).reply({}); await tick();
  p.open();
  assert.match(p.body.innerHTML, /Loading/);
});

test('reaching the Settings button starts the read, and opening does not repeat it', async () => {
  const p = page();
  p.hover(); p.hover();
  p.open(); await tick();
  assert.deepEqual(p.urls(), [CONFIG]);
  p.pending(CONFIG).reply({ v: 1 });
  await tick();
  assert.match(p.body.innerHTML, /tab General/);
  const q = page();
  q.hover(); await tick(); q.pending(CONFIG).reply({ v: 1 }); await tick();
  q.open();
  assert.deepEqual(q.ctx.drawn, ['General {"v":1}']);
  await tick();
  assert.deepEqual(q.urls(), [CONFIG]);
  assert.equal(q.body.children[0].inert, false);
});

test('the load timeout during a pointer-started read is an error, not data', async () => {
  const p = page();
  p.hover(); // the read the pointer started is on its way, unanswered
  p.open(); // the open joins it
  await tick();
  assert.deepEqual(p.urls(), [CONFIG]);
  for (const fire of p.timers.splice(0)) fire(); // the 12-second load timeout fires
  await tick();
  // The ended wait rejects, so the catch runs: the #7417 timeout message is
  // drawn, and the abort is never mistaken for loaded settings.
  assert.equal(p.run('_configState.loadError'), 'error');
  assert.match(p.run('_configState.loadErrorDetail'), /timed out/);
  assert.match(p.body.innerHTML, /load error/);
  assert.equal(p.run('[..._configKnown.keys()].length'), 0); // no '{}' kept as settings
});

test('a dialog closed mid-wait draws no error and keeps nothing', async () => {
  const p = page();
  p.hover();
  p.open(); // waiting on the read the pointer started
  await tick();
  p.run('closeConfigDialog()'); // ends the wait the open joined
  await tick();
  assert.ok(!p.run('_configState.loadError'));
  assert.doesNotMatch(p.body.innerHTML, /load error/);
  assert.equal(p.run('[..._configKnown.keys()].length'), 0);
});

test('the feedback dialog reads the version once', () => {
  const body = fn('feedback', 'collectFeedbackDiagnostics');
  assert.equal(body.match(/fetch\('\/api\/version'\)/g).length, 1);
  assert.match(body, /if \(!_feedbackVersionRead\)/);
});
