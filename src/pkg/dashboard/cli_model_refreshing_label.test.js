// The agent model picker must not call a just-restarted hive's catalog
// "refresh failing" while its first discovery probe is still running, and it
// must re-ask until that probe answers. A real refresh failure keeps the
// "refresh failing" label.
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const src = fs.readFileSync(path.join(__dirname, 'static-src', 'js', 'backends-tokens.js'), 'utf8');
const start = src.indexOf('    const CLI_MODEL_CACHE_TTL_MS = 30000;');
const endMarker = '\n    // reconcileModelsAfterDiscovery auto-heals';
const end = src.indexOf(endMarker);
assert.ok(start >= 0 && end > start, 'fetchBackendsConfig block not found in backends-tokens.js');
const block = src.slice(start, end);

// load builds a fresh copy of the block with stubbed globals and a fake
// timer queue, and returns the pieces a test inspects.
function load(responses) {
  const env = {
    BACKEND_MODELS: {},
    MODEL_REASONING_EFFORTS: {},
    timers: [],
    cleared: [],
    fetches: 0,
  };
  const fakeFetch = async () => {
    const body = responses[Math.min(env.fetches, responses.length - 1)];
    env.fetches++;
    return { json: async () => body };
  };
  const fakeSetTimeout = (fn, ms) => { env.timers.push({ fn, ms }); return env.timers.length; };
  const fakeClearTimeout = id => { env.cleared.push(id); };
  const doc = { getElementById: () => null, querySelectorAll: () => [] };
  const factory = new Function(
    'fetch', 'setTimeout', 'clearTimeout', 'document', 'window', 'console', 'CLI_BACKENDS', 'BACKEND_MODELS',
    'MODEL_REASONING_EFFORTS', 'reconcileModelsAfterDiscovery', 'renderConfigTab',
    'MODEL_DEFAULT_REASONING_EFFORTS', 'modelDisplayName',
    'let CONFIG_BACKEND_OPTIONS = [];\n' + block +
    '\nreturn { fetchBackendsConfig, notices: BACKEND_MODEL_NOTICES };',
  );
  const quiet = { warn: () => {}, log: () => {}, error: () => {} };
  const api = factory(fakeFetch, fakeSetTimeout, fakeClearTimeout, doc, { _lastAgents: [] }, quiet,
    ['claude', 'copilot'], env.BACKEND_MODELS, env.MODEL_REASONING_EFFORTS, () => {}, () => {}, {}, (backend, model) => model);
  env.fetchBackendsConfig = api.fetchBackendsConfig;
  env.notices = api.notices;
  env.label = id => (env.BACKEND_MODELS[id] || [])[0] && env.BACKEND_MODELS[id][0].label;
  return env;
}

// flush lets a timer-fired fetchBackendsConfig (not awaited by its timer)
// settle: the stubbed fetch resolves in microtasks, all done before this.
const flush = () => new Promise(resolve => setImmediate(resolve));

const twelveMinutesAgo = () => new Date(Date.now() - 12 * 60 * 1000).toISOString();

// What the server sends just after a restart: the persisted catalog, stale,
// refreshing, and no discovery failure block.
const bootReplay = () => ({ id: 'claude', models: ['claude-opus-5-5'], fallback: false, degraded: false, stale: true, stale_at: twelveMinutesAgo(), refreshing: true });
const live = () => ({ id: 'claude', models: ['claude-opus-5-5'], fallback: false, degraded: false, stale: false, refreshing: false });

test('a boot replay reads "refreshing", never "refresh failing"', async () => {
  const env = load([[bootReplay()]]);
  await env.fetchBackendsConfig(true);
  const label = env.label('claude');
  assert.ok(label.includes('(cached CLI catalog, 12m ago, refreshing)'), label);
  assert.ok(!label.includes('refresh failing'), label);
  const notice = env.notices.claude;
  assert.ok(notice && /just started/.test(notice.detail), JSON.stringify(notice));
  assert.ok(!/fail/.test(notice.label + notice.detail), JSON.stringify(notice));
});

test('the static boot list reads "(refreshing)", not "discovery failed"', async () => {
  const env = load([[{ id: 'copilot', models: ['gpt-5.4'], fallback: true, degraded: false, stale: false, refreshing: true }]]);
  await env.fetchBackendsConfig(true);
  const label = env.label('copilot');
  assert.ok(label.endsWith(' (refreshing)'), label);
  assert.ok(!/fail|unverified/.test(label), label);
});

test('while refreshing the page re-asks, and the label clears when the probe answers', async () => {
  const env = load([[bootReplay()], [live()]]);
  await env.fetchBackendsConfig(true);
  assert.strictEqual(env.timers.length, 1, 'one recheck scheduled');
  assert.ok(env.timers[0].ms > 0 && env.timers[0].ms <= 10000, `recheck delay ${env.timers[0].ms}ms`);
  env.timers[0].fn();
  await flush();
  assert.strictEqual(env.fetches, 2, 'the recheck fetched again');
  assert.strictEqual(env.label('claude'), 'claude-opus-5-5');
  assert.strictEqual(env.notices.claude, undefined);
  assert.strictEqual(env.timers.length, 1, 'no further recheck once nothing is refreshing');
});

test('rechecks back off, outlast the slowest probe, and are bounded', async () => {
  const env = load([[bootReplay()]]);
  await env.fetchBackendsConfig(true);
  for (let i = 0; i < 20 && i < env.timers.length; i++) {
    env.timers[i].fn();
    await flush();
  }
  const delays = env.timers.map(t => t.ms);
  const total = delays.reduce((a, b) => a + b, 0);
  assert.ok(env.timers.length >= 2 && env.timers.length <= 10, `rechecks scheduled: ${env.timers.length}`);
  // The Copilot SDK helper alone may take 20s, about 23s with the HTTP
  // fallback; the rechecks must clearly outlast that, but not poll forever.
  assert.ok(total >= 45000 && total <= 120000, `recheck window ${total}ms (${delays.join(', ')})`);
  for (let i = 1; i < delays.length; i++) assert.ok(delays[i] >= delays[i - 1], `delays must not shrink: ${delays.join(', ')}`);
});

test('a pending recheck is cancelled once nothing is refreshing', async () => {
  const env = load([[bootReplay()], [live()]]);
  await env.fetchBackendsConfig(true);
  assert.strictEqual(env.timers.length, 1);
  // A dropdown focus answers before the timer fires: the probe is done.
  await env.fetchBackendsConfig(true);
  assert.deepStrictEqual(env.cleared, [1], 'the pending timer is cleared');
});

test('a real refresh failure keeps "refresh failing"', async () => {
  const env = load([[{
    id: 'claude', models: ['claude-opus-5-5'], fallback: false, degraded: false, stale: true, stale_at: twelveMinutesAgo(), refreshing: false,
    discovery: { ok: false, error: 'serving the CLI catalog discovered at 2026-10-14 12:00Z; the refresh failed: sdk helper timed out', fallback: false, degraded: false, stale: true },
  }]]);
  await env.fetchBackendsConfig(true);
  const label = env.label('claude');
  assert.ok(label.includes('refresh failing'), label);
  assert.ok(!label.includes('refreshing)'), label);
  assert.ok(env.notices.claude.detail.includes('the refresh failed'), env.notices.claude.detail);
  assert.strictEqual(env.timers.length, 0, 'a failure is not polled');
});
