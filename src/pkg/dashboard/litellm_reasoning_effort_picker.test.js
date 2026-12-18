// A LiteLLM agent gets the reasoning-effort picker when its selected model
// advertises reasoning_effort, with the levels the gateway sent; models
// without support keep the old UI (no picker) (hivecommons/hive#21416).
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
  return new Function('esc', block + '\nreturn { MODEL_REASONING_EFFORTS, reasoningEffortsForAgent, effortSelectHtml };')(esc);
}

test('litellm model that advertises effort levels gets a picker with those levels', () => {
  const p = loadPicker();
  p.MODEL_REASONING_EFFORTS.litellm = { 'gpt-6.2-sol': ['low', 'medium', 'high'] };
  const a = { name: 'deep', cli: 'litellm', model: 'gpt-6.2-sol', reasoningEffort: 'high' };
  assert.deepStrictEqual(p.reasoningEffortsForAgent(a), ['low', 'medium', 'high']);
  const html = p.effortSelectHtml(a);
  assert.ok(html.includes('data-change-action="switchEffort"'), html);
  assert.ok(html.includes('<option value="default">default</option>'), html);
  assert.ok(html.includes('<option value="high" disabled>high</option>'), html);
});

test('provider-prefixed litellm model ids still match the advertised entry', () => {
  const p = loadPicker();
  p.MODEL_REASONING_EFFORTS.litellm = { 'openai/gpt-6.2-sol': ['low', 'high'] };
  assert.deepStrictEqual(p.reasoningEffortsForAgent({ cli: 'litellm', model: 'gpt-6.2-sol' }), ['low', 'high']);
});

test('litellm model without reasoning support keeps the current UI (no picker)', () => {
  const p = loadPicker();
  p.MODEL_REASONING_EFFORTS.litellm = { 'gpt-6.2-sol': ['low', 'medium', 'high'] };
  const a = { name: 'plain', cli: 'litellm', model: 'plain-model' };
  assert.deepStrictEqual(p.reasoningEffortsForAgent(a), []);
  assert.strictEqual(p.effortSelectHtml(a), '');
});

test('fetchBackendsConfig records the litellm entry\'s per-model effort levels', async () => {
  const block = slice('    const CLI_MODEL_CACHE_TTL_MS = 30000;', '\n    // reconcileModelsAfterDiscovery auto-heals');
  const MODEL_REASONING_EFFORTS = {};
  const body = [
    { id: 'claude', models: ['claude-opus-5-5'], fallback: false },
    { id: 'litellm', models: ['gpt-6.2-sol'], inference: true, reasoning_efforts: { 'gpt-6.2-sol': ['low', 'medium', 'high'] } },
  ];
  const factory = new Function(
    'fetch', 'setTimeout', 'clearTimeout', 'document', 'window', 'console', 'CLI_BACKENDS', 'BACKEND_MODELS',
    'MODEL_REASONING_EFFORTS', 'reconcileModelsAfterDiscovery', 'renderConfigTab',
    'MODEL_DEFAULT_REASONING_EFFORTS', 'modelDisplayName',
    'let CONFIG_BACKEND_OPTIONS = [];\n' + block + '\nreturn { fetchBackendsConfig };',
  );
  const quiet = { warn: () => {}, log: () => {}, error: () => {} };
  const api = factory(async () => ({ json: async () => body }), () => 0, () => {},
    { getElementById: () => null, querySelectorAll: () => [] }, { _lastAgents: [] }, quiet,
    ['claude'], {}, MODEL_REASONING_EFFORTS, () => {}, () => {}, {}, (backend, model) => model);
  await api.fetchBackendsConfig(true);
  assert.deepStrictEqual(MODEL_REASONING_EFFORTS.litellm, { 'gpt-6.2-sol': ['low', 'medium', 'high'] });
});
