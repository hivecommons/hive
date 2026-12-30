// Head-to-head (eval) tile gating (#28741): the Governor panel's eval box
// renders, and requests its results, only while evaluation mode is switched
// on (features.contribute_eval_enabled, mirrored from
// hub.contribute_eval_enabled). With the switch off — the default — no eval
// task is ever handed out, so the box could only be empty; it must not be
// there and nothing may be fetched.
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const html = fs.readFileSync(path.join(__dirname, 'static', 'index.html'), 'utf8');

function pick(re, what) {
  const m = html.match(re);
  assert.ok(m, what + ' not found in index.html');
  return m[0];
}

const src = [
  'let window = { _lastStatus: null };',
  'let govEvalH2HLoading = false, govEvalH2HData = null;',
  'let fetched = [];',
  'const renderGovernorFromLastStatus = () => {};',
  'const escapeHtml = s => String(s).replace(/[&<>"\']/g, c => ({"&":"&amp;","<":"&lt;",">":"&gt;",\'"\':"&quot;","\'":"&#39;"}[c]));',
  'const fetch = url => { fetched.push(String(url)); return Promise.resolve({ ok: true, json: () => Promise.resolve({ rows: [] }) }); };',
  pick(/    function governorEvalHeadToHeadEnabled\(data\) \{[\s\S]*?\n    \}\n/, 'the eval gate helper'),
  pick(/    async function loadGovernorEvalHeadToHead\(force\) \{[\s\S]*?\n    \}\n/, 'the eval loader'),
  pick(/    function renderGovernorEvalHeadToHeadTile\(\) \{[\s\S]*?\n    \}\n/, 'the eval tile'),
].join('\n');
const lifted = new Function(src + '; return { enabled: governorEvalHeadToHeadEnabled, load: loadGovernorEvalHeadToHead, tile: renderGovernorEvalHeadToHeadTile, setStatus: s => { window._lastStatus = s; }, fetched: () => fetched, setData: d => { govEvalH2HData = d; } };')();

test('the tile is gone and nothing is fetched while evaluation mode is off', async () => {
  lifted.setStatus({ features: { contribute_eval_enabled: false } });
  assert.strictEqual(lifted.enabled({ features: { contribute_eval_enabled: false } }), false);
  assert.strictEqual(lifted.tile(), '', 'the tile rendered while evaluation mode is off');
  await lifted.load(false);
  await lifted.load(true);
  assert.deepEqual(lifted.fetched(), [], 'the results endpoint was requested while evaluation mode is off');
});

test('a status frame without the flag behaves as off', () => {
  lifted.setStatus({});
  assert.strictEqual(lifted.enabled(undefined), false);
  assert.strictEqual(lifted.tile(), '', 'the tile rendered without a feature flag');
});

test('the tile renders and the results are requested while evaluation mode is on', async () => {
  lifted.setStatus({ features: { contribute_eval_enabled: true } });
  assert.strictEqual(lifted.enabled({ features: { contribute_eval_enabled: true } }), true);
  const loading = lifted.tile();
  assert.match(loading, /Head-to-head \(eval\)/);
  assert.match(loading, /Loading evaluation results/);
  await lifted.load(false);
  assert.deepEqual(lifted.fetched(), ['/api/contribute/eval-head-to-head?window=30d']);
  // The flag on the render's own status frame wins over a stale global.
  lifted.setStatus({ features: { contribute_eval_enabled: false } });
  assert.strictEqual(lifted.enabled({ features: { contribute_eval_enabled: true } }), true);
});
