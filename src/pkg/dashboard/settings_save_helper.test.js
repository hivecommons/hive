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

test('a refusal because the hive is restarting turns Save off with the reason', async () => {
  const body = { ok: false, code: 'hive_restarting', error: 'The hive is restarting. Changes cannot be saved right now.' };
  const { page } = makePage({ fetch: async () => jsonRes(body, 503) });
  page.settingsNoteLoaded('governor', { settings_write: { writable: true, read_only: [] } });
  assert.strictEqual(page.settingsWriteBlockedMessage(), '');
  page.settingsSaveBegin();
  const res = await page.settingsSaveFetch('auto-merge')('/api/config/auto-merge', { method: 'PUT', body: '{}' });
  assert.strictEqual(res.status, 503);
  assert.strictEqual(page.settingsWriteBlockedMessage(), 'The hive is restarting. Changes cannot be saved right now.');
});

test('the settings read says when saves are blocked, and a later read clears it', () => {
  const { page } = makePage();
  page.settingsNoteLoaded('governor', { settings_write: { writable: false, code: 'hive_restarting', message: 'The hive is restarting. Changes cannot be saved right now.' } });
  assert.strictEqual(page.settingsWriteBlockedMessage(), 'The hive is restarting. Changes cannot be saved right now.');
  page.settingsNoteLoaded('governor', { settings_write: { writable: true, read_only: [] } });
  assert.strictEqual(page.settingsWriteBlockedMessage(), '');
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

test('a refusal because the hive is restarting is never silent and raises the banner', async () => {
  const body = { ok: false, code: 'hive_restarting', error: 'The hive is restarting. Changes cannot be saved right now.' };
  const { page, toasts } = makePage({ fetch: ownSaveServer({ held: { a: 1 }, writes: [] }, { refuse: { status: 503, body } }) });
  const res = await page.fetch('/api/config/sidebar', { method: 'PUT', body: JSON.stringify({ a: 2 }) });
  assert.strictEqual(res.status, 503);
  assert.strictEqual(toasts.length, 1);
  assert.strictEqual(toasts[0].msg, body.error);
  assert.strictEqual(page.settingsWriteBlockedMessage(), body.error);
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

test('an agent dialog read leaves a restart block up; the governor read lifts it', () => {
  const { page } = makePage();
  page.settingsApplyWriteStatus({ writable: false, code: 'hive_restarting', message: 'The hive is restarting. Changes cannot be saved right now.' });
  page.settingsNoteLoaded('agent', { general: {} });
  assert.notStrictEqual(page.settingsWriteBlockedMessage(), '', 'an agent read says nothing about the hive being able to save');
  page.settingsNoteLoaded('governor', { settings_write: { writable: true, read_only: [] } });
  assert.strictEqual(page.settingsWriteBlockedMessage(), '');
});

// ── hivecommons/hive#27780: what the messages say, and what stays on screen ──

test('a label remembered from another tab names the setting, not its raw key', () => {
  const { page } = makePage();
  page._settingsSave.labels['governor\u0000maxKicks'] = 'Max kicks per cycle';
  page._settingsSave.labels['*\u0000litellmDefaultModel'] = 'Default model';
  assert.strictEqual(page.settingsLabel('governor', 'maxKicks'), 'Max kicks per cycle');
  assert.strictEqual(page.settingsLabel('*', 'litellmDefaultModel'), 'Default model');
  assert.strictEqual(page.settingsLabel('governor', 'neverRendered'), 'governor: neverRendered');
});

test('the success message says what was saved', () => {
  const { page } = makePage();
  page._settingsSave.labels['governor\u0000maxKicks'] = 'Max kicks per cycle';
  const msg = page.settingsSavedMessage({ governor: { maxKicks: 12 }, general: { hiveId: 'oke' } });
  assert.strictEqual(msg, 'Configuration saved: Max kicks per cycle, general: hiveId.');
  assert.strictEqual(page.settingsSavedMessage({}), 'Configuration saved');
  const many = { governor: {} };
  for (let i = 0; i < 8; i++) many.governor['k' + i] = i;
  assert.match(page.settingsSavedMessage(many), /^Configuration saved: governor: k0, governor: k1, governor: k2, governor: k3, governor: k4 and 3 more\.$/);
});

test('a successful save takes down the failure messages an earlier save left', () => {
  const { page, toasts } = makePage();
  const removed = [];
  const live = [];
  page.showToast = (msg, type) => { const el = { msg, type, parentNode: {} }; live.push(el); return el; };
  page.dismissToast = el => removed.push(el);
  page.settingsSaveToast('Not saved: Max kicks per cycle. the save failed', 'error');
  page.settingsSaveToast('Not changed: the hive still holds 10.', 'warning');
  assert.strictEqual(live.length, 2);
  // A toast already gone on its own is simply dropped from the record.
  live[1].parentNode = null;
  page.settingsClearSaveErrors();
  assert.deepStrictEqual(removed, [live[0]], 'the still-shown failure toast is taken down');
  assert.strictEqual(page._settingsSave.saveToasts.length, 0);
});
