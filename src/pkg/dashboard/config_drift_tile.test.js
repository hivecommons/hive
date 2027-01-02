const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

// hivecommons/hive#29523: a live setting that diverges from the persisted
// config files must be visible on the Governor board, not only in the health
// summary. The tile reads window._lastStatus.config.drift (the status
// payload's config block, configdrift.Drift rows) and renders the server's
// own field/live/persisted/layer facts — one sentence source, so the board
// cannot drift from the documented API contract. Renders nothing when the
// live config matches the files and they are readable; an unreadable
// persisted config renders a plain tile saying so, never a clean one.
const html = fs.readFileSync(path.join(__dirname, 'static', 'index.html'), 'utf8');
const m = html.match(/    function configDriftFactsHtml\(variant\) \{[\s\S]*?\n    \}\n/);
assert.ok(m, 'configDriftFactsHtml not found in the shipped index.html');
const src = m[0];

function renderTile(status, variant) {
  const esc = s => String(s ?? '').replace(/[&<>"']/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
  const formatDashboardDateTime = () => '22:02';
  const window = { _lastStatus: status };
  const fn = new Function('window', 'esc', 'formatDashboardDateTime', src + '; return configDriftFactsHtml;')(window, esc, formatDashboardDateTime);
  return fn(variant);
}

test('a hive whose live config matches the files renders no tile', () => {
  assert.strictEqual(renderTile({ config: { drift: [] } }), '');
  assert.strictEqual(renderTile({ config: {} }), '');
  assert.strictEqual(renderTile({}), '');
  assert.strictEqual(renderTile(null), '');
});

test('a drifted field renders its live/persisted values and the layer that carries them', () => {
  const out = renderTile({ config: { drift: [
    { field: 'review.reviewers.autoscale.max', live: '1', persisted: '5', layer: 'dashboard-overlay', path: '/data/hive.yaml.dashboard' },
  ] } }, 'stat');
  assert.match(out, /review\.reviewers\.autoscale\.max live 1, persisted 5 \(dashboard-overlay\)/);
  assert.match(out, /id="gov-config-drift-tile"/);
  assert.match(out, /gm-alert/);
});

test('a field no persisted layer carries says so instead of an empty bracket', () => {
  const out = renderTile({ config: { drift: [
    { field: 'max_agent_replicas', live: '9', persisted: '', layer: '', path: '' },
  ] } });
  assert.match(out, /max_agent_replicas live 9, persisted \(unset\) \(no persisted layer carries the key\)/);
});

test('an unset live value renders as (unset), never a blank', () => {
  const out = renderTile({ config: { drift: [
    { field: 'scanner.autoscale.max', live: '', persisted: '3', layer: 'persisted-config' },
  ] } });
  assert.match(out, /scanner\.autoscale\.max live \(unset\), persisted 3 \(persisted-config\)/);
});

test('an unreadable persisted config renders a plain tile, never a clean one', () => {
  const out = renderTile({ config: { drift_unknown: 'reading persisted config /data/hive.yaml.runtime: no such file' } }, 'stat');
  assert.match(out, /reading persisted config \/data\/hive\.yaml\.runtime: no such file/);
  assert.match(out, /id="gov-config-drift-tile"/);
  assert.doesNotMatch(out, /gm-alert/);
});

test('the strip variant renders the gm-alert metric, not the stat', () => {
  const out = renderTile({ config: { drift: [
    { field: 'review.reviewers.autoscale.max', live: '1', persisted: '5', layer: 'dashboard-overlay' },
  ] } });
  assert.match(out, /<div class="gov-metric gm-alert"/);
  assert.doesNotMatch(out, /gov-stat/);
});

test('drift and unknown together render both, with the alert styling', () => {
  const out = renderTile({ config: {
    drift: [{ field: 'scanner.autoscale.max', live: '4', persisted: '2', layer: 'dashboard-overlay' }],
    drift_unknown: 'reading persisted config: gone',
  } }, 'stat');
  assert.match(out, /gm-alert/);
  assert.match(out, /scanner\.autoscale\.max live 4, persisted 2/);
  assert.match(out, /reading persisted config: gone/);
});
