// Copilot agents get a per-model reasoning-effort picker built from the levels
// the Copilot SDK catalog advertises for the selected model, and the Copilot
// `auto` sentinel reads as "Copilot Fusion (Auto)" everywhere it is shown.
// Fusion (Auto) never gets a per-model effort picker: its effort is not a
// model setting (hivecommons/hive#23087).
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const src = fs.readFileSync(path.join(__dirname, 'static-src', 'js', 'backends-tokens.js'), 'utf8');

function slice(startMarker, endMarker) {
  const start = src.indexOf(startMarker);
  const end = src.indexOf(endMarker, start);
  assert.ok(start >= 0 && end > start, `block ${JSON.stringify(startMarker)} not found in backends-tokens.js`);
  return src.slice(start, end);
}

const esc = s => String(s);

function loadPicker() {
  const block = slice('    const BACKEND_REASONING_EFFORTS = {', '\n    // Backends whose model list is a single fixed option');
  return new Function('esc', block +
    '\nreturn { MODEL_REASONING_EFFORTS, MODEL_DEFAULT_REASONING_EFFORTS, reasoningEffortsForAgent, effortSelectHtml };')(esc);
}

function loadLabels() {
  const block = slice('    const COPILOT_AUTO_LABEL =', '\n    const COPILOT_CLI_MODELS = [');
  const fallback = slice('    const COPILOT_CLI_MODELS = [', '\n    const GEMINI_CLI_MODELS');
  return new Function(block + fallback + '\nreturn { COPILOT_AUTO_LABEL, modelDisplayName, COPILOT_CLI_MODELS };')();
}

test('a Copilot concrete model that advertises effort levels gets a picker with exactly those levels', () => {
  const p = loadPicker();
  p.MODEL_REASONING_EFFORTS.copilot = { 'claude-sonnet-5.5': ['low', 'medium', 'high'] };
  p.MODEL_DEFAULT_REASONING_EFFORTS.copilot = { 'claude-sonnet-5.5': 'medium' };
  const a = { name: 'scanner', cli: 'copilot', model: 'claude-sonnet-5.5', reasoningEffort: 'high' };
  assert.deepStrictEqual(p.reasoningEffortsForAgent(a), ['low', 'medium', 'high']);
  const html = p.effortSelectHtml(a);
  assert.ok(html.includes('data-change-action="switchEffort"'), html);
  assert.ok(html.includes('<option value="high" disabled>high</option>'), html);
  // Claude Code's ladder is not copied onto Copilot models.
  assert.ok(!html.includes('value="xhigh"'), html);
  assert.ok(!html.includes('value="max"'), html);
  // The "default" choice names the model's advertised default and stays
  // selectable to clear the configured effort.
  assert.ok(html.includes('<option value="default">default (model: medium)</option>'), html);
});

test('an unset Copilot effort keeps "default" disabled (already the default)', () => {
  const p = loadPicker();
  p.MODEL_REASONING_EFFORTS.copilot = { 'gpt-5.6-sol': ['low', 'medium', 'high', 'xhigh'] };
  const html = p.effortSelectHtml({ name: 'arch', cli: 'copilot', model: 'gpt-5.6-sol' });
  assert.ok(html.includes('<option value="default" disabled>default</option>'), html);
  assert.ok(html.includes('<option value="xhigh">xhigh</option>'), html);
});

test('a Copilot model without advertised effort levels gets no picker', () => {
  const p = loadPicker();
  p.MODEL_REASONING_EFFORTS.copilot = { 'claude-sonnet-5.5': ['low', 'medium', 'high'] };
  const a = { name: 'plain', cli: 'copilot', model: 'mai-code-1-flash-picker' };
  assert.deepStrictEqual(p.reasoningEffortsForAgent(a), []);
  assert.strictEqual(p.effortSelectHtml(a), '');
});

test('Copilot Fusion (Auto) gets no per-model effort picker', () => {
  const p = loadPicker();
  p.MODEL_REASONING_EFFORTS.copilot = { 'claude-sonnet-5.5': ['low', 'medium', 'high'] };
  const a = { name: 'auto-agent', cli: 'copilot', model: 'auto' };
  assert.deepStrictEqual(p.reasoningEffortsForAgent(a), []);
  assert.strictEqual(p.effortSelectHtml(a), '');
});

test('the Copilot auto sentinel is labelled Copilot Fusion (Auto) without naming a tier', () => {
  const l = loadLabels();
  assert.strictEqual(l.COPILOT_AUTO_LABEL, 'Copilot Fusion (Auto)');
  assert.strictEqual(l.modelDisplayName('copilot', 'auto'), 'Copilot Fusion (Auto)');
  assert.ok(!/standard|high|max/i.test(l.COPILOT_AUTO_LABEL));
  // Other backends' auto, and concrete Copilot ids, are untouched.
  assert.strictEqual(l.modelDisplayName('gemini', 'auto'), 'auto');
  assert.strictEqual(l.modelDisplayName('copilot', 'claude-sonnet-5.5'), 'claude-sonnet-5.5');
  // The fallback list keeps the stored id `auto` and shows the new label.
  const auto = l.COPILOT_CLI_MODELS.find(m => m.value === 'auto');
  assert.deepStrictEqual(auto, { value: 'auto', label: 'Copilot Fusion (Auto)' });
});

test('fetchBackendsConfig records Copilot per-model efforts and defaults and labels live auto', async () => {
  const labels = loadLabels();
  const block = slice('    const CLI_MODEL_CACHE_TTL_MS = 30000;', '\n    // reconcileModelsAfterDiscovery auto-heals');
  const MODEL_REASONING_EFFORTS = {};
  const MODEL_DEFAULT_REASONING_EFFORTS = {};
  const BACKEND_MODELS = {};
  const body = [{
    id: 'copilot', models: ['auto', 'claude-sonnet-5.5'], fallback: false,
    reasoning_efforts: { 'claude-sonnet-5.5': ['low', 'medium', 'high'] },
    default_reasoning_efforts: { 'claude-sonnet-5.5': 'medium' },
  }];
  const factory = new Function(
    'fetch', 'setTimeout', 'clearTimeout', 'document', 'window', 'console', 'CLI_BACKENDS', 'BACKEND_MODELS',
    'MODEL_REASONING_EFFORTS', 'reconcileModelsAfterDiscovery', 'renderConfigTab',
    'MODEL_DEFAULT_REASONING_EFFORTS', 'modelDisplayName',
    'let CONFIG_BACKEND_OPTIONS = [];\n' + block + '\nreturn { fetchBackendsConfig };',
  );
  const quiet = { warn: () => {}, log: () => {}, error: () => {} };
  const api = factory(async () => ({ json: async () => body }), () => 0, () => {},
    { getElementById: () => null, querySelectorAll: () => [] }, { _lastAgents: [] }, quiet,
    ['copilot'], BACKEND_MODELS, MODEL_REASONING_EFFORTS, () => {}, () => {},
    MODEL_DEFAULT_REASONING_EFFORTS, labels.modelDisplayName);
  await api.fetchBackendsConfig(true);
  assert.deepStrictEqual(MODEL_REASONING_EFFORTS.copilot, { 'claude-sonnet-5.5': ['low', 'medium', 'high'] });
  assert.deepStrictEqual(MODEL_DEFAULT_REASONING_EFFORTS.copilot, { 'claude-sonnet-5.5': 'medium' });
  const auto = BACKEND_MODELS.copilot.find(m => m.value === 'auto');
  assert.strictEqual(auto.label, 'Copilot Fusion (Auto)');
});
