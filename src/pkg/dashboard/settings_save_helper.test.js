// Settings save helper (config-save.js, hivecommons/hive#27678): the footer
// Save reads the settings back and names what was not stored instead of
// trusting 2xx answers.
// Run: node --test src/pkg/dashboard/*.test.js
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const src = fs.readFileSync(path.join(__dirname, 'static-src', 'js', 'config-save.js'), 'utf8');

const SECTION_HEADERS = 'X-Hive-Settings-Unapplied';

// makePage loads the helper into a context with the few page globals it
// uses. There is no document: labels fall back to "section: key".
const makePage = (opts = {}) => {
  const toasts = [];
  const rendered = [];
  const page = {
    console,
    Response,
    Promise,
    setTimeout: () => 1,
    clearTimeout: () => {},
    isFinite,
    JSON,
    Object,
    Array,
    String,
    _configModalOpen: true,
    _configState: { type: 'governor', agent: null, tab: 'Features', data: {}, dirty: {} },
    showToast: (msg, type) => toasts.push({ msg, type }),
    renderConfigTab: tab => rendered.push(tab),
    syncRepoSaveGuard: () => {},
    loadConfigData: async () => true,
    fetch: opts.fetch || (async () => ({ ok: false, status: 500 })),
  };
  page.globalThis = page;
  vm.createContext(page);
  vm.runInContext(src, page);
  return { page, toasts, rendered };
};

const jsonRes = (body, status = 200, headers = {}) => ({
  ok: status >= 200 && status < 300,
  status,
  headers: { get: name => headers[name] || null },
  json: async () => body,
  clone() { return this; },
});

test('a value that moved, a value the server normalised and an unreadable one are not flagged', () => {
  const { page } = makePage();
  assert.strictEqual(page.settingsUnmoved(true, false, true), false, 'a switch that moved');
  assert.strictEqual(page.settingsUnmoved(true, false, false), true, 'a switch that stayed');
  assert.strictEqual(page.settingsUnmoved(false, true, true), true, 'a switch turned off that stayed on');
  assert.strictEqual(page.settingsUnmoved(true, true, true), false, 'a switch that was already there');
  assert.strictEqual(page.settingsUnmoved(5, 3, 3), true, 'a number that stayed');
  assert.strictEqual(page.settingsUnmoved('5', 3, 3), true, 'a number typed in a text box that stayed');
  assert.strictEqual(page.settingsUnmoved(5, 3, 5), false, 'a number that moved');
  assert.strictEqual(page.settingsUnmoved(3, 180, 180), false, 'the same number in another unit (minutes sent, seconds held) is not a change');
  assert.strictEqual(page.settingsUnmoved('3m', '3m0s', '3m0s'), false, 'the same duration written another way is not a change');
  assert.strictEqual(page.settingsUnmoved('5m', '3m0s', '3m0s'), true, 'a duration that stayed');
  assert.strictEqual(page.settingsUnmoved('5m', '3m0s', '5m0s'), false, 'a duration that moved');
  assert.strictEqual(page.settingsUnmoved('  Alpha ', 'alpha', 'alpha'), false, 'text that differs only by case and spaces is not a change');
  assert.strictEqual(page.settingsUnmoved('beta', 'alpha', 'alpha'), true, 'text that stayed');
  assert.strictEqual(page.settingsUnmoved('', 'alpha', 'alpha'), true, 'text cleared that stayed');
  assert.strictEqual(page.settingsUnmoved('beta', 'alpha', 'Beta'), false, 'text the server normalised still moved');
  assert.strictEqual(page.settingsUnmoved(['b', 'a'], ['a', 'b'], ['a', 'b']), false, 'a list in another order is not a change');
  assert.strictEqual(page.settingsUnmoved(['a', 'c'], ['a', 'b'], ['a', 'b']), true, 'a list that stayed');
  assert.strictEqual(page.settingsUnmoved(['a', 'c', ''], ['a', 'b'], ['c', 'a']), false, 'a list that moved, compared without order or empty entries');
  assert.strictEqual(page.settingsUnmoved('new-secret', '••••••', '••••••'), false, 'a masked secret is never judged');
  assert.strictEqual(page.settingsUnmoved({ api_key: 'x', enabled: true }, { api_key: 'old', enabled: false }, { api_key: 'old', enabled: true }), false, 'a secret-named key is never judged');
  assert.strictEqual(page.settingsUnmoved(true, undefined, undefined), false, 'a key the read does not carry');
  assert.strictEqual(page.settingsUnmoved({ enabled: false }, { enabled: true, x: 1 }, { enabled: true, x: 1 }), true, 'a nested switch that stayed');
  assert.strictEqual(page.settingsUnmoved({ enabled: false }, { enabled: true }, { enabled: false }), false, 'a nested switch that moved');
});

test('the stored value is found under the section name the page reads it from', () => {
  const { page } = makePage();
  const data = { auto_merge: { dependency_bot_adopt_enabled: true }, features: { planMatchEnabled: false }, enabled: true };
  assert.strictEqual(page.settingsStoredValue(data, 'auto-merge', 'dependency_bot_adopt_enabled'), true);
  assert.strictEqual(page.settingsStoredValue(data, 'features', 'planMatchEnabled'), false);
  assert.strictEqual(page.settingsStoredValue(data, 'general', 'enabled'), undefined, 'a top-level key of the same name is another setting');
});

test('a save whose value is stored verifies', async () => {
  const fresh = { auto_merge: { dependency_bot_adopt_enabled: true }, settings_write: { writable: true, read_only: [] } };
  const { page, toasts } = makePage({ fetch: async () => jsonRes(fresh) });
  page.settingsNoteLoaded('governor', { auto_merge: { dependency_bot_adopt_enabled: false } });
  page.settingsSaveBegin();
  const ok = await page.settingsVerifySaved({ 'auto-merge': { dependency_bot_adopt_enabled: true } });
  assert.strictEqual(ok, true);
  assert.deepStrictEqual(toasts, []);
});

test('a 2xx save whose value did not move is named as not saved and the form shows the stored value', async () => {
  const fresh = { auto_merge: { dependency_bot_adopt_enabled: false }, settings_write: { writable: true, read_only: [] } };
  const { page, toasts, rendered } = makePage({ fetch: async () => jsonRes(fresh) });
  page.settingsNoteLoaded('governor', { auto_merge: { dependency_bot_adopt_enabled: false } });
  page._configState.dirty = { 'auto-merge': { dependency_bot_adopt_enabled: true } };
  page.settingsSaveBegin();
  const ok = await page.settingsVerifySaved(page._configState.dirty);
  assert.strictEqual(ok, false);
  assert.strictEqual(toasts.length, 1);
  assert.strictEqual(toasts[0].type, 'error');
  assert.match(toasts[0].msg, /^Not saved: auto-merge: dependency_bot_adopt_enabled\./);
  assert.strictEqual(page._configState.data.auto_merge.dependency_bot_adopt_enabled, false, 'the form data is what the server holds');
  assert.deepStrictEqual(JSON.parse(JSON.stringify(page._configState.dirty)), {}, 'the pending edit is dropped');
  assert.deepStrictEqual(rendered, ['Features'], 'the tab is drawn again');
});

test('a field the server reports as unapplied is named as not saved', async () => {
  const fresh = { auto_merge: {}, settings_write: { writable: true, read_only: [] } };
  const calls = [];
  const { page, toasts } = makePage({
    fetch: async (url, opts) => {
      calls.push([url, (opts || {}).method || 'GET']);
      if ((opts || {}).method === 'PUT') return jsonRes({}, 200, { [SECTION_HEADERS]: 'dependency_bot_adopt' });
      return jsonRes(fresh);
    },
  });
  page.settingsNoteLoaded('governor', { auto_merge: {} });
  page.settingsSaveBegin();
  const res = await page.settingsSaveFetch('auto-merge')('/api/config/auto-merge', { method: 'PUT', body: '{}' });
  assert.strictEqual(res.ok, true, 'the response is handed back untouched');
  const ok = await page.settingsVerifySaved({ 'auto-merge': { dependency_bot_adopt: true } });
  assert.strictEqual(ok, false);
  assert.match(toasts[0].msg, /^Not a setting the hive knows: auto-merge: dependency_bot_adopt\./);
  assert.strictEqual(toasts[0].type, 'error');
});

test('a refused value keeps the edit; a save that did not land does not', async () => {
  const { page } = makePage({ fetch: async () => jsonRes({ ok: false, error: 'min_head_age must be a positive duration' }, 400) });
  page.settingsSaveBegin();
  await page.settingsSaveFetch('auto-merge')('/api/config/auto-merge', { method: 'PUT', body: '{}' });
  assert.strictEqual(page._settingsSave.report.keepEdits, true);

  const landed = makePage({ fetch: async () => jsonRes({ ok: false, code: 'settings_not_saved', error: 'Not saved' }, 500) });
  landed.page.settingsSaveBegin();
  await landed.page.settingsSaveFetch('auto-merge')('/api/config/auto-merge', { method: 'PUT', body: '{}' });
  assert.strictEqual(landed.page._settingsSave.report.keepEdits, false);
});

test('a saved setting that needs a restart says so', () => {
  const { page, toasts } = makePage();
  page.settingsNoteRestartRequired({ features: { rossoctlEnabled: true, planMatchEnabled: true } });
  assert.strictEqual(toasts.length, 1);
  assert.match(toasts[0].msg, /^Saved, takes effect after restart: features: rossoctlEnabled\.$/);
  page.settingsNoteRestartRequired({ features: { planMatchEnabled: true } });
  assert.strictEqual(toasts.length, 1, 'a setting that applies at once gets no restart note');
});

// ── every other settings write on the page goes through the same path ──

const ownSaveServer = (state, opts = {}) => async (url, init) => {
  const method = (init && init.method) || 'GET';
  if (method === 'GET') {
    if (opts.noGet) return jsonRes({}, 404);
    return jsonRes(JSON.parse(JSON.stringify(state.held)));
  }
  state.writes.push([method, url, init.body]);
  if (opts.refuse) return jsonRes(opts.refuse.body, opts.refuse.status);
  if (!opts.ignore) Object.assign(state.held, JSON.parse(init.body));
  return jsonRes({ ok: true }, 200, opts.headers || {});
};

test('what counts as a settings write', () => {
  const { page } = makePage();
  const t = (url, method) => page.settingsWriteTarget(url, { method });
  assert.ok(t('/api/config/governor/trajectory', 'PUT'));
  assert.ok(t('/api/config/agent/scanner/channels?via=chat', 'PUT'));
  assert.ok(t('/api/hive-id', 'PUT'));
  assert.ok(t('/api/workflows/my-flow', 'DELETE'));
  assert.ok(t('/api/task-workflows/settings', 'POST'));
  assert.ok(t('/api/meetings/settings', 'POST'));
  assert.strictEqual(t('/api/config/governor', 'GET'), null);
  assert.strictEqual(t('/api/workflows/compile', 'POST'), null);
  assert.strictEqual(t('/api/agents/scanner/kick', 'POST'), null);
  assert.strictEqual(t('/api/status', 'POST'), null);
});

test('a section with its own Save: a stored value comes back as the hive answered', async () => {
  const state = { held: { enabled: false, window: '3m0s' }, writes: [] };
  const { page, toasts } = makePage({ fetch: ownSaveServer(state) });
  const res = await page.fetch('/api/config/governor/trajectory', { method: 'PUT', body: JSON.stringify({ enabled: true, window: '5m' }) });
  assert.strictEqual(res.ok, true);
  assert.deepStrictEqual(toasts, []);
  assert.strictEqual(state.writes.length, 1);
});

test('a write in which nothing took is handed back as not changed, so no success message can run', async () => {
  const state = { held: { enabled: false, window: '3m0s' }, writes: [] };
  const { page, toasts } = makePage({ fetch: ownSaveServer(state, { ignore: true }) });
  const res = await page.fetch('/api/config/governor/trajectory', { method: 'PUT', body: JSON.stringify({ enabled: true }) });
  assert.strictEqual(res.ok, false);
  assert.strictEqual(res.status, 409);
  const body = await res.json();
  assert.strictEqual(body.code, 'settings_not_changed');
  assert.deepStrictEqual(body.not_saved, ['enabled']);
  assert.strictEqual(body.error, 'Not saved: enabled.');
  assert.strictEqual(toasts.length, 1);
  assert.strictEqual(toasts[0].type, 'error');
});

test('a number the hive silently drops is named as not changed, with the value it still holds', async () => {
  // The continuous-cooldown bug: the handler answers 200 and ignores the field.
  const state = { held: { continuousCooldown: 60 }, writes: [] };
  const { page, toasts } = makePage({ fetch: ownSaveServer(state, { ignore: true }) });
  const res = await page.fetch('/api/config/governor/trajectory', { method: 'PUT', body: JSON.stringify({ continuousCooldown: '61' }) });
  assert.strictEqual(res.status, 409);
  assert.strictEqual((await res.json()).error, 'Not changed: continuousCooldown, the hive still holds 60.');
  assert.strictEqual(toasts.length, 1);
});

test('a write that was partly stored keeps the hive\'s answer: no failure is invented, and one message says what was saved and what was not', async () => {
  // The hive stores "enabled" and drops "limit" (clamped back) and does not know "enabeld".
  const state = { held: { enabled: false, limit: 100 }, writes: [] };
  const { page, toasts } = makePage({
    fetch: async (url, init) => {
      if (!init || !init.method || init.method === 'GET') return jsonRes(JSON.parse(JSON.stringify(state.held)));
      state.held.enabled = JSON.parse(init.body).enabled;
      return jsonRes({ status: 'updated' }, 200, { [SECTION_HEADERS]: 'enabeld' });
    },
  });
  const res = await page.fetch('/api/config/governor/trajectory', { method: 'PUT', body: JSON.stringify({ enabled: true, limit: 500, enabeld: true }) });
  assert.strictEqual(res.ok, true, 'the save was stored: the caller gets the hive\'s own answer');
  assert.strictEqual(res.status, 200);
  assert.deepStrictEqual(await res.json(), { status: 'updated' });
  assert.strictEqual(toasts.length, 1);
  assert.strictEqual(toasts[0].type, 'warning');
  assert.strictEqual(toasts[0].msg, 'Saved: enabled. Not changed: limit, the hive still holds 100. Not a setting the hive knows: enabeld.');
});

test('a write whose only field the hive does not know is handed back as not changed', async () => {
  const state = { held: { enabled: false }, writes: [] };
  const { page, toasts } = makePage({ fetch: ownSaveServer(state, { headers: { [SECTION_HEADERS]: 'enabeld' } }) });
  const res = await page.fetch('/api/config/governor/trajectory', { method: 'PUT', body: JSON.stringify({ enabeld: true }) });
  assert.strictEqual(res.status, 409);
  const body = await res.json();
  assert.strictEqual(body.code, 'settings_not_changed');
  assert.strictEqual(body.error, 'Not a setting the hive knows: enabeld.');
  assert.strictEqual(toasts.length, 1);
});

test('an agent section is read back from the agent read', async () => {
  const held = { channels: { slack: false } };
  const calls = [];
  const { page } = makePage({
    fetch: async (url, init) => {
      calls.push(((init && init.method) || 'GET') + ' ' + url);
      if (!init || !init.method || init.method === 'GET') return url === '/api/config/agent/scanner' ? jsonRes(JSON.parse(JSON.stringify(held))) : jsonRes({}, 404);
      return jsonRes({ ok: true });
    },
  });
  const res = await page.fetch('/api/config/agent/scanner/channels', { method: 'PUT', body: JSON.stringify({ slack: true }) });
  assert.strictEqual(res.status, 409, 'the handler changed nothing');
  assert.deepStrictEqual(calls, ['GET /api/config/agent/scanner', 'PUT /api/config/agent/scanner/channels', 'GET /api/config/agent/scanner']);
});

test('a write that cannot be read back, a refused write and an action are left to the hive\'s answer', async () => {
  const state = { held: {}, writes: [] };
  const { page, toasts } = makePage({ fetch: ownSaveServer(state, { noGet: true, ignore: true }) });
  const res = await page.fetch('/api/config/skills/my-skill', { method: 'PUT', body: JSON.stringify({ body: 'text' }) });
  assert.strictEqual(res.ok, true);

  const refused = makePage({ fetch: ownSaveServer({ held: { a: 1 }, writes: [] }, { refuse: { status: 400, body: { ok: false, error: 'a must be positive' } } }) });
  const r2 = await refused.page.fetch('/api/config/governor/trajectory', { method: 'PUT', body: JSON.stringify({ a: -1 }) });
  assert.strictEqual(r2.status, 400);
  assert.deepStrictEqual(refused.toasts, [], 'the caller shows the hive\'s own reason');

  const action = { held: { ok: false }, writes: [] };
  const acted = makePage({ fetch: ownSaveServer(action, { ignore: true }) });
  const r3 = await acted.page.fetch('/api/config/governor/litellm/test', { method: 'POST', body: JSON.stringify({ ok: true }) });
  assert.strictEqual(r3.ok, true);
  assert.deepStrictEqual(toasts, []);
});

// ── hivecommons/hive#28292: a save made while the hive changes over ──

const RESTARTING = { ok: false, code: 'hive_restarting', error: 'The hive is restarting. Changes cannot be saved right now.' };
const WAITING = 'Saving when the hive is back. Keep this page open.';

// swapPage is a page whose hive answers writes from `answers`, then stores
// them. A wait takes no real time; `clock` is what the page reads as now.
const swapPage = (answers, held = { a: 1 }) => {
  const state = { held, writes: [] };
  const store = ownSaveServer(state);
  const made = makePage({ fetch: async (url, init) => {
    if (((init && init.method) || 'GET') === 'GET' || !answers.length) return store(url, init);
    const answer = answers.length === 1 && answers.forever ? answers[0] : answers.shift();
    state.writes.push(['refused', url]);
    if (answer instanceof Error) throw answer;
    return jsonRes(answer.body, answer.status, answer.headers || {});
  } });
  const clock = { now: 0 };
  made.page.Date = { now: () => clock.now };
  made.page.setTimeout = (fn, ms) => { clock.now += ms || 0; setImmediate(fn); return 1; };
  made.waits = [];
  made.page.syncRepoSaveGuard = () => made.waits.push(made.page.settingsSaveWaiting());
  return Object.assign(made, { state });
};
const putSidebar = (page, opts) => page.fetch('/api/config/sidebar', Object.assign({ method: 'PUT', body: JSON.stringify({ a: 2 }) }, opts));

test('a save the hive cannot take during the swap is sent again and confirmed', async () => {
  const p = swapPage([
    { status: 424, body: RESTARTING, headers: { 'X-Hive-Status': '503' } },
    { status: 503, body: { ok: false, error: 'hive unavailable' } },
    new TypeError('Failed to fetch'),
  ]);
  const res = await putSidebar(p.page);
  assert.strictEqual(res.ok, true);
  assert.strictEqual(p.state.held.a, 2, 'the hive holds the change');
  assert.deepStrictEqual(p.toasts, [
    { msg: WAITING, type: 'info' },
    { msg: 'The hive is back and the change was saved.', type: 'success' },
  ]);
  assert.deepStrictEqual(p.waits, [true, false], 'Save is off while it waits, and the page does not reload');
});

test('a hive that does not come back: the save is reported as not saved, once', async () => {
  const answers = [{ status: 424, body: RESTARTING }];
  answers.forever = true;
  const p = swapPage(answers);
  const res = await putSidebar(p.page);
  await new Promise(r => setImmediate(r));
  assert.strictEqual(res.ok, false);
  assert.strictEqual(p.state.held.a, 1);
  assert.deepStrictEqual(p.toasts, [
    { msg: WAITING, type: 'info' },
    { msg: 'Not saved: The hive did not come back in time. Save the change again.', type: 'error' },
  ]);
  assert.strictEqual(p.page.settingsSaveWaiting(), false);
});

test('a footer Save that ran out keeps the edits, and its next section does not wait again', async () => {
  const answers = [{ status: 424, body: RESTARTING }];
  answers.forever = true;
  const p = swapPage(answers);
  p.page.settingsSaveBegin();
  await p.page.settingsSaveFetch('hub')('/api/config/governor/hub', { method: 'PUT', body: '{}' });
  const sent = p.state.writes.length;
  await p.page.settingsSaveFetch('labels')('/api/config/governor/labels', { method: 'PUT', body: '{}' });
  assert.strictEqual(p.state.writes.length, sent + 1);
  p.page._configState.dirty = { hub: { url: 'x' } };
  await p.page.settingsSaveFailed();
  assert.deepStrictEqual(p.page._configState.dirty, { hub: { url: 'x' } });
});

test('closing Settings ends the wait of its Save and says it was not saved', async () => {
  const answers = [{ status: 424, body: RESTARTING }];
  answers.forever = true;
  const p = swapPage(answers);
  p.page.settingsSaveBegin();
  const saving = p.page.settingsSaveFetch('hub')('/api/config/governor/hub', { method: 'PUT', body: '{}' });
  while (!p.page.settingsSaveWaiting()) await new Promise(r => setImmediate(r));
  p.page.settingsStopFooterWait();
  assert.strictEqual((await saving).ok, false);
  assert.strictEqual(p.toasts.at(-1).msg, 'Not saved: Settings was closed before the hive was back.');
});

test('what is not sent again: a write that may have arrived and must not run twice, and the hive\'s own answers', async () => {
  const gateway = { status: 503, body: { ok: false, error: 'hive unavailable' } };
  const post = swapPage([gateway]);
  assert.strictEqual((await putSidebar(post.page, { method: 'POST' })).status, 503);
  assert.strictEqual(post.state.writes.length, 1);
  const refused = swapPage([{ status: 424, body: RESTARTING }]);
  assert.strictEqual((await putSidebar(refused.page, { method: 'POST' })).ok, true, 'a refusal changed nothing, so any write is safe');
  const own = swapPage([{ status: 424, body: { ok: false, error: 'config unavailable' }, headers: { 'X-Hive-Status': '503' } }]);
  assert.strictEqual((await putSidebar(own.page)).status, 424);
  assert.deepStrictEqual(own.toasts, []);
});

test('two writes to one path run in turn, so a quick second click is not read as a lost save', async () => {
  const state = { held: { enabled: false }, writes: [] };
  const { page, toasts } = makePage({ fetch: ownSaveServer(state) });
  const put = v => page.fetch('/api/config/governor/attribution', { method: 'PUT', body: JSON.stringify({ enabled: v }) });
  const [a, b] = await Promise.all([put(true), put(false)]);
  assert.strictEqual(a.ok, true);
  assert.strictEqual(b.ok, true);
  assert.deepStrictEqual(toasts, []);
  assert.strictEqual(state.held.enabled, false);
});

test('routes that run something are not settings writes', () => {
  const { page } = makePage();
  const t = (url, method) => page.settingsWriteTarget(url, { method });
  for (const url of [
    '/api/workflows/dispatch', '/api/workflows/ingest', '/api/workflows/ingest/cluster', '/api/workflows/import',
    '/api/workflows/yaml', '/api/workflows/my-flow/3/simulate',
    '/api/task-workflows/nightly/runs', '/api/task-workflows/nightly/runs/r1/cancel', '/api/task-workflows/nightly/runs/r1/rerun',
    '/api/task-workflows/nightly/runs/r1/resume', '/api/task-workflows/nightly/runs/r1/steps/build/approve',
    '/api/task-workflows/hooks/nightly/runs', '/api/task-workflows/hooks/nightly/runs/r1/steps/build/complete',
  ]) assert.strictEqual(t(url, 'POST'), null, url);
  assert.ok(t('/api/workflows/dispatch/retry', 'PUT'), 'the hand-off retry values are a setting');
  assert.ok(t('/api/workflows/dispatch/profiles', 'PUT'));
  assert.ok(t('/api/task-workflows/nightly', 'PUT'));
});

test('the footer Save: text or a number that did not move is not called saved', async () => {
  // The hive drops the field (or brings it back to what it held): either
  // way the setting did not change, and "Configuration saved" would lie.
  const fresh = { hub: { enabled: true, url: 'https://example.test', limit: 100 }, settings_write: { writable: true, read_only: [] } };
  const { page, toasts, rendered } = makePage({ fetch: async () => jsonRes(fresh) });
  page.settingsNoteLoaded('governor', { hub: { enabled: false, url: 'https://example.test', limit: 100 } });
  page._configState.dirty = { hub: { enabled: true, limit: 500 } };
  page.settingsSaveBegin();
  assert.strictEqual(await page.settingsVerifySaved(page._configState.dirty), false, 'the success message must not run');
  assert.strictEqual(toasts.length, 1);
  assert.strictEqual(toasts[0].type, 'warning');
  assert.strictEqual(toasts[0].msg, 'Not changed: hub: limit, the hive still holds 100. Everything else was saved. The form now shows what the hive holds.');
  assert.deepStrictEqual(rendered, ['Features'], 'the form is drawn again from what the hive holds');
});

test('the footer Save: a switch that stayed and a number that stayed are both named', async () => {
  const fresh = { hub: { enabled: false, limit: 100 }, settings_write: { writable: true, read_only: [] } };
  const { page, toasts } = makePage({ fetch: async () => jsonRes(fresh) });
  page.settingsNoteLoaded('governor', { hub: { enabled: false, limit: 100 } });
  page.settingsSaveBegin();
  assert.strictEqual(await page.settingsVerifySaved({ hub: { enabled: true, limit: 500 } }), false);
  assert.strictEqual(toasts[0].type, 'error');
  assert.strictEqual(toasts[0].msg, 'Not saved: hub: enabled. Not changed: hub: limit, the hive still holds 100. The form now shows what the hive holds.');
});

// ── hivecommons/hive#27780: messages, stale problem toasts, a dialog that did not load ──

const SEARCH_HITS = [
  { tab: 'Thresholds', section: 'Thresholds', label: 'Delivery SLA targets', key: 'sla.targets', text: 'delivery sla targets sla.targets.start_to_pr_h sla.targets.pr_to_merge_h sla.targets.open_to_merge_h hours' },
  { tab: 'General', section: 'Governor', label: 'Eval loop pacing', key: 'governor.eval_interval_max_s', text: 'eval interval governor.eval_interval_s governor.webhook_wake_debounce_s' },
  { tab: 'Labels', section: 'Labels', label: 'Auto-merge queue label', key: 'governor.labels.automerge', text: 'auto merge queue label governor.labels.automerge' },
];

// toastPage is a page with a toast container: each entry is a toast on
// screen, and dismissing one takes it off.
const toastPage = (shown, opts = {}) => {
  const made = makePage(opts);
  const onScreen = shown.map(([text, type]) => ({ textContent: text, type }));
  made.page.document = {
    getElementById: () => null,
    querySelector: () => null,
    querySelectorAll: sel => (sel.indexOf('#toast-container') === 0 ? onScreen.filter(t => t.type === 'error' || t.type === 'warning') : []),
  };
  made.page.dismissToast = (el, msg, type, force) => { if (force) onScreen.splice(onScreen.indexOf(el), 1); };
  made.left = () => onScreen.map(t => t.textContent);
  return made;
};

test('a write from a dialog whose settings did not load never leaves the page', async () => {
  const state = { held: { enabled: false }, writes: [] };
  const { page, toasts } = makePage({ fetch: ownSaveServer(state) });
  page._configState.loadError = 'error';
  const res = await page.fetch('/api/config/governor/attribution', { method: 'PUT', body: JSON.stringify({ enabled: true }) });
  assert.strictEqual(res.ok, false);
  assert.strictEqual((await res.json()).code, 'settings_not_loaded');
  assert.deepStrictEqual(state.writes, [], 'nothing was sent to the hive');
  assert.strictEqual(toasts.length, 1);
  assert.match(toasts[0].msg, /^Not saved: The settings did not load/);

  // Once a read works the same write goes through.
  page._configState.loadError = null;
  const again = await page.fetch('/api/config/governor/attribution', { method: 'PUT', body: JSON.stringify({ enabled: true }) });
  assert.strictEqual(again.ok, true);
  assert.strictEqual(state.writes.length, 1);
});

test('a refusal names the setting by its label, not by its config key', async () => {
  const refusal = { ok: false, error: 'sla.targets.open_to_merge_h must be between 1 and 8760' };
  const { page } = makePage({ fetch: ownSaveServer({ held: {}, writes: [] }, { refuse: { status: 400, body: refusal } }) });
  page.SETTINGS_SEARCH_STATIC_HITS = SEARCH_HITS;
  const res = await page.fetch('/api/config/governor/sla', { method: 'PUT', body: JSON.stringify({ targets: { open_to_merge_h: 0 } }) });
  assert.strictEqual(res.status, 400);
  assert.strictEqual((await res.json()).error, 'Delivery SLA targets (open to merge h) must be between 1 and 8760');

  assert.strictEqual(page.settingsPlainMessage('eval_interval_s must be between 5 and 3600'), 'Eval loop pacing (eval interval s) must be between 5 and 3600');
  assert.strictEqual(page.settingsPlainMessage('governor.labels.automerge is not a label'), 'Auto-merge queue label is not a label');
  assert.strictEqual(page.settingsPlainMessage('The hive is restarting, e.g. after an upgrade. some_other_key stays.'), 'The hive is restarting, e.g. after an upgrade. some_other_key stays.');
});

test('the success message names what was saved', () => {
  const { page, toasts } = makePage();
  page.SETTINGS_SEARCH_STATIC_HITS = SEARCH_HITS;
  page.settingsAnnounceSaved({ sla: { targets: { open_to_merge_h: 48 } } });
  assert.deepStrictEqual(toasts, [{ msg: 'Configuration saved: Delivery SLA targets.', type: 'success' }]);
  assert.strictEqual(page.settingsSavedMessage({ general: { a: 1, b: 2, c: 3, d: 4, e: 5, f: 6 } }),
    'Configuration saved: general: a, general: b, general: c, general: d and 2 more.');
  assert.strictEqual(page.settingsSavedMessage({ template: 'text' }), 'Configuration saved');
});

test('a settings read that works takes down the failed-to-load messages and leaves a not-saved one', () => {
  const { page, left } = toastPage([
    ['Failed to load config: HTTP 500', 'error'],
    ['Not saved: Webhook wake debounce. The save failed.', 'error'],
    ['Agent restarted', 'success'],
    ['Session expired', 'error'],
  ]);
  page.settingsNoteLoaded('governor', { settings_write: { writable: true, read_only: [] } });
  assert.deepStrictEqual(left(), ['Not saved: Webhook wake debounce. The save failed.', 'Agent restarted', 'Session expired']);
});

test('a save that was stored takes down the earlier load and not-saved messages', async () => {
  const shown = [
    ['Failed to load config: HTTP 500', 'error'],
    ['Not saved: Webhook wake debounce. The save failed.', 'error'],
    ['Not changed: Sort order, the hive still holds 10.', 'warning'],
    ['Session expired', 'error'],
  ];
  const footer = toastPage(shown);
  footer.page.settingsAnnounceSaved({ general: { sortOrder: 11 } });
  assert.deepStrictEqual(footer.left(), ['Session expired']);

  // The same for a section with its own Save.
  const state = { held: { enabled: false }, writes: [] };
  const own = toastPage(shown, { fetch: ownSaveServer(state) });
  const res = await own.page.fetch('/api/config/governor/attribution', { method: 'PUT', body: JSON.stringify({ enabled: true }) });
  assert.strictEqual(res.ok, true);
  assert.deepStrictEqual(own.left(), ['Session expired']);

  // A save that did not take leaves them up.
  const stuck = toastPage(shown, { fetch: ownSaveServer({ held: { enabled: false }, writes: [] }, { ignore: true }) });
  await stuck.page.fetch('/api/config/governor/attribution', { method: 'PUT', body: JSON.stringify({ enabled: true }) });
  assert.strictEqual(stuck.left().length, shown.length);
});
