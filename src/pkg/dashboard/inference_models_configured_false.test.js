// A KNOWN inference backend with no registered endpoint answers 200 with
// configured:false instead of the 404 the browser logged as a console error on
// every dashboard load of an unconfigured hive (litellm/openrouter/watsonx).
// The SPA must read that answer exactly like the old 404: not a discovery
// result, never cached as one (#2778: caching an empty list as live discovery
// made the Model Gateways redirect get skipped).
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const src = fs.readFileSync(path.join(__dirname, 'static-src/js/backends-tokens.js'), 'utf8');
const start = src.indexOf('    async function fetchInferenceModels(backend, force) {');
const endMarker = '\n    async function refreshBackendDiscovery(force) {';
const end = src.indexOf(endMarker);
assert.ok(start >= 0 && end > start, 'fetchInferenceModels block not found in backends-tokens.js');
const block = src.slice(start, end);

function load(response) {
  const state = {
    INFERENCE_MODELS: { watsonx: [{ value: 'ibm/granite-3', label: 'granite-3' }] },
    cache: {},
    reconciles: 0,
  };
  const fakeFetch = async () => ({
    ok: true,
    json: async () => response,
  });
  const factory = new Function(
    'fetch', 'INFERENCE_MODELS', '_inferenceModelCache', 'reconcileModelsAfterDiscovery', 'modelInfoIndex',
    'let INFERENCE_MODEL_CACHE_TTL_MS = 30000;\n' + block +
    '\nreturn { fetchInferenceModels, INFERENCE_MODELS, cache: _inferenceModelCache };',
  );
  const api = factory(fakeFetch, state.INFERENCE_MODELS, state.cache, () => { state.reconciles++; }, () => ({}));
  return { api, state };
}

test('configured:false is not a discovery result and is never cached as one', async () => {
  const { api, state } = load({ backend: 'watsonx', models: [], configured: false });
  const models = await api.fetchInferenceModels('watsonx', true);
  // The PRIOR list is served, exactly like the pre-fix 404 path.
  assert.deepEqual(models, [{ value: 'ibm/granite-3', label: 'granite-3' }]);
  // Nothing was cached: a later TTL-hit must not read the empty answer as a
  // live discovery (the #2778 regression).
  assert.equal(Object.keys(state.cache).length, 0, 'configured:false must not populate the model cache');
  assert.equal(state.reconciles, 0, 'configured:false must not trigger model reconciliation');
});

test('a real discovery answer is still cached and reconciled', async () => {
  const { api, state } = load({ backend: 'watsonx', models: ['ibm/granite-3'], fallback: false });
  const models = await api.fetchInferenceModels('watsonx', true);
  assert.deepEqual(models.map(m => m.value), ['ibm/granite-3']);
  assert.ok(state.cache.watsonx, 'a live discovery must populate the cache');
  assert.equal(state.reconciles, 1, 'a live discovery must reconcile agent selections');
});
