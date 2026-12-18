// Widget registry (RFC #22969 S-13): registration validation, the chart
// kind resolution a migrated chart consults, and the dispatch contract —
// no override, the legacy render; a disallowed or default-equal override,
// the legacy render; an allowed override, hiveChart.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const read = (f) => fs.readFileSync(path.join(__dirname, 'static-src/js', f), 'utf8');

function loadRegistry(globals) {
  const ctx = vm.createContext(Object.assign({ window: {} }, globals || {}));
  vm.runInContext(read('charts.js') + '\n' + read('widgets.js') +
    '\nthis.register = window.hiveRegisterWidget; this.widget = window.hiveWidget;' +
    '\nthis.widgets = window.hiveWidgets; this.pick = window.hiveWidgetChartPick;' +
    '\nthis.skin = window.hiveChartSkin; this.prefs = window.hiveSkinWidgetPrefs;', ctx);
  return ctx;
}

test('the first widgets register with their sections and chart kinds', () => {
  const ctx = loadRegistry();
  const ids = ctx.widgets();
  for (const id of ['overview.kpis', 'throughput.trend', 'throughput.metric-sparks', 'cost.trend',
    'cost.mini', 'budget.history', 'budget.window', 'subscription.gauge', 'history.sparklines',
    'tokens.by-backend', 'compliance.trend', 'evidence.sentinel', 'watchdog.activity',
    'agents.cards', 'tracker.rows', 'people.graph']) {
    assert.ok(ids.includes(id), id + ' missing from the registry');
  }
  const trend = ctx.widget('throughput.trend');
  assert.equal(trend.section, 'pr-throughput-section');
  assert.equal(trend.defaultChart, 'area');
  // Registry objects come from the vm realm; compare the JSON (the same
  // approach skin_engine.test.js takes) instead of deepEqual.
  assert.equal(JSON.stringify(trend.charts), JSON.stringify(['area', 'line', 'bars', 'step', 'sparkline', 'stacked-bar']));
});

test('registration rejects incomplete or inconsistent definitions', () => {
  const ctx = loadRegistry();
  assert.equal(ctx.register({}), false);
  assert.equal(ctx.register({ id: 'x' }), false);
  assert.equal(ctx.register({ id: 'x.y', section: 's' }), true);
  // A default chart the widget does not allow is refused.
  assert.equal(ctx.register({ id: 'a.b', section: 's', charts: ['line'], defaultChart: 'bars' }), false);
});

test('chart kind resolution: default, disallowed and missing prefs fall back', () => {
  const ctx = loadRegistry();
  // No prefs at all: the legacy render (empty pick).
  assert.equal(ctx.pick('throughput.trend'), '');
  ctx.prefs({});
  assert.equal(ctx.pick('throughput.trend'), '');
  // An allowed, non-default kind wins.
  ctx.prefs({ 'throughput.trend': { chart: 'bars' } });
  assert.equal(ctx.pick('throughput.trend'), 'bars');
  // A kind this widget cannot show falls back to the legacy render.
  ctx.prefs({ 'throughput.trend': { chart: 'donut' } });
  assert.equal(ctx.pick('throughput.trend'), '');
  // Asking for the widget's own default kind keeps the legacy render: the
  // default is the hand-tuned chart, not hiveChart's generic one.
  ctx.prefs({ 'throughput.trend': { chart: 'area' } });
  assert.equal(ctx.pick('throughput.trend'), '');
  // An unknown widget has nothing to pick.
  ctx.prefs({ 'no.such-widget': { chart: 'line' } });
  assert.equal(ctx.pick('no.such-widget'), '');
  // A widget with no charts never picks.
  ctx.prefs({ 'tracker.rows': { chart: 'line' } });
  assert.equal(ctx.pick('tracker.rows'), '');
});

test('hiveChartSkin dispatches only on an allowed override', () => {
  const ctx = loadRegistry();
  const data = { values: [1, 2, 3] };
  // No override: empty string, the caller renders its own chart.
  assert.equal(ctx.skin('watchdog.activity', data, {}), '');
  // Disallowed kind: empty string.
  ctx.prefs({ 'watchdog.activity': { chart: 'treemap' } });
  assert.equal(ctx.skin('watchdog.activity', data, {}), '');
  // Allowed override: hiveChart markup for that kind.
  ctx.prefs({ 'watchdog.activity': { chart: 'bars' } });
  const html = ctx.skin('watchdog.activity', data, {});
  assert.ok(html.includes('hc-bars'), 'the override must render the bars kind');
  assert.ok(html.includes('data-hc-widget="watchdog.activity"'), 'the chart must name its widget');
});
