const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

// hivecommons/hive#29294: a degraded native lane must be visible as
// "degraded, failed over to standby clankers" (or the honest
// not-configured sentence) instead of silently parking its items. The tile
// reads window._lastStatus.laneHealth, the status payload's lane-health
// rows, and renders the server's own detail sentence (LaneHealthRow.detail)
// plus the lane name — one sentence source, so the board cannot drift from
// the documented API contract. Renders nothing when no lane is degraded.
const html = fs.readFileSync(path.join(__dirname, 'static', 'index.html'), 'utf8');
const m = html.match(/    function laneHealthFactsHtml\(variant\) \{[\s\S]*?\n    \}\n/);
assert.ok(m, 'laneHealthFactsHtml not found in the shipped index.html');
const src = m[0];

function renderTile(status, variant) {
  const esc = s => String(s ?? '').replace(/[&<>"']/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
  const formatDashboardDateTime = () => '22:02';
  const window = { _lastStatus: status };
  const fn = new Function('window', 'esc', 'formatDashboardDateTime', src + '; return laneHealthFactsHtml;')(window, esc, formatDashboardDateTime);
  return fn(variant);
}

test('a healthy hive renders no lane-health tile', () => {
  assert.strictEqual(renderTile({ laneHealth: [{ lane: 'reviewer', state: 'healthy' }] }), '');
  assert.strictEqual(renderTile({}), '');
  assert.strictEqual(renderTile(null), '');
});

test('a degraded lane without the failover switch says so honestly', () => {
  const out = renderTile({ laneHealth: [
    { lane: 'reviewer', state: 'healthy' },
    { lane: 'adjudicator', state: 'degraded', reason: 'provider-headroom', since: '2026-12-31T22:02:00Z', failover: false,
      detail: 'degraded (provider-headroom) since 22:02 UTC; standby failover is not configured for this lane' },
  ] });
  assert.match(out, /adjudicator degraded \(provider-headroom\) since 22:02 UTC; standby failover is not configured for this lane/);
  assert.doesNotMatch(out, /reviewer/);
});

test('a degraded lane opted into failover says it failed over to clankers', () => {
  const out = renderTile({ laneHealth: [
    { lane: 'reviewer', state: 'degraded', reason: 'provider-budget', since: '2026-12-31T22:02:00Z', failover: true,
      detail: 'degraded (provider-budget) since 22:02 UTC; its queued work is offered to standby clankers' },
  ] }, 'stat');
  assert.match(out, /reviewer degraded \(provider-budget\) since 22:02 UTC; its queued work is offered to standby clankers/);
  assert.match(out, /id="gov-lane-health-tile"/);
});

test('the strip variant renders the gm-alert metric, not the stat', () => {
  const out = renderTile({ laneHealth: [
    { lane: 'reviewer', state: 'degraded', reason: 'provider-budget', failover: true,
      detail: 'degraded (provider-budget) since 22:02 UTC; its queued work is offered to standby clankers' },
  ] });
  assert.match(out, /<div class="gov-metric gm-alert"/);
  assert.doesNotMatch(out, /gov-stat/);
});

test('a degraded row with no detail falls back to the lane name, never a blank tile', () => {
  const out = renderTile({ laneHealth: [
    { lane: 'reviewer', state: 'degraded', reason: 'provider-budget', failover: true },
  ] });
  assert.match(out, /reviewer degraded/);
});

test('a healthy parity lane shows its native/clanker in-flight split without gm-alert', () => {
  const out = renderTile({ laneHealth: [
    { lane: 'quality', state: 'healthy', parity: true, native_in_flight: 2, standby_in_flight: 1,
      detail: 'parity (2 native, 1 clanker in-flight)' },
  ] }, 'stat');
  assert.match(out, /quality parity \(2 native, 1 clanker in-flight\)/);
  assert.match(out, /id="gov-lane-health-tile"/);
  assert.doesNotMatch(out, /gm-alert/);
});

test('a healthy parity row with no detail falls back to its split counts', () => {
  const out = renderTile({ laneHealth: [
    { lane: 'reviewer', state: 'healthy', parity: true, native_in_flight: 1, standby_in_flight: 3 },
  ] });
  assert.match(out, /reviewer parity \(1 native, 3 clanker in-flight\)/);
});
