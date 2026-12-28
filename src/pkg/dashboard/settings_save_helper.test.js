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
  assert.strictEqual(page.settingsUnmoved(5, 180, 180), false, 'a number is never judged: it may be read back in another unit');
  assert.strictEqual(page.settingsUnmoved('3m', '3m0s', '3m0s'), false, 'text is never judged: the server normalises it');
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
  assert.match(toasts[0].msg, /^Not saved: auto-merge: dependency_bot_adopt\./);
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
