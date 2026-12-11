// hiveChart (RFC #22969 S-12): the twelve chart kinds, the accessibility
// contract (role="img" + aria-label + a "Show data" table) and the unknown
// kind fallback, exercised without a browser the way skin_engine.test.js
// loads its subject.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const read = (f) => fs.readFileSync(path.join(__dirname, 'static-src/js', f), 'utf8');

function loadCharts(globals) {
  const ctx = vm.createContext(Object.assign({ window: {} }, globals || {}));
  vm.runInContext(read('charts.js') + '\nthis.chart = window.hiveChart; this.kinds = window.hiveChartKinds;', ctx);
  return ctx;
}

const SERIES = { values: [3, 5, 4, 8, 6, 9, 7], times: [1700000000000, 1700008600000, 1700017200000, 1700025800000, 1700034400000, 1700043000000, 1700051600000] };
const SLICES = { slices: [
  { label: 'governor', value: 12 }, { label: 'architect', value: 9 }, { label: 'quality', value: 7 },
  { label: 'scanner', value: 5 }, { label: 'outreach', value: 4 }, { label: 'sec-check', value: 3 },
  { label: 'redteam', value: 2 }, { label: 'telemetry', value: 1 },
] };

test('the twelve kinds are exposed and each renders accessible markup', () => {
  const ctx = loadCharts();
  // The chart runs in a vm realm, so its arrays carry that realm's Array
  // prototype and deepEqual (which compares prototypes) can never match;
  // compare the JSON instead (same approach as skin_engine.test.js).
  assert.equal(JSON.stringify(ctx.kinds), JSON.stringify(['sparkline', 'line', 'area', 'bars', 'step', 'stacked-bar', 'bar', 'donut', 'treemap', 'arc', 'number', 'heat-strip', 'table']));
  const data = {
    sparkline: SERIES, line: SERIES, area: SERIES, bars: SERIES, step: SERIES, 'heat-strip': SERIES,
    'stacked-bar': { series: [{ name: 'hive', values: [1, 2, 3] }, { name: 'human', values: [2, 1, 2] }] },
    bar: SLICES, donut: SLICES, treemap: SLICES,
    arc: { value: 62, max: 100, label: 'budget used', unit: '%' },
    number: { value: 42, label: 'open PRs' },
    table: SLICES,
  };
  for (const kind of ctx.kinds) {
    const html = ctx.chart(kind, data[kind], {});
    assert.ok(html, kind + ' rendered empty');
    assert.ok(html.includes('hc-' + kind), kind + ' missing its hc class');
    // Every kind carries an accessible summary and a Show data table, so
    // the numbers are reachable without the picture.
    assert.ok(/aria-label="[^"]+"/.test(html), kind + ' missing an aria-label');
    assert.ok(html.includes('hc-data'), kind + ' missing the Show data table');
    assert.ok(html.includes('<summary>Show data</summary>'), kind + ' table is not a details/summary');
  }
  // The table kind renders the data table alone, with no picture.
  const table = ctx.chart('table', SERIES, { ariaLabel: 'history' });
  assert.ok(table.includes('hc-data') || table.includes('<table>'), 'the table kind must render a table');
  assert.ok(!table.includes('<svg'), 'the table kind must not draw a picture');
  // The SVG kinds carry role="img" on the svg itself.
  for (const kind of ['sparkline', 'line', 'area', 'bars', 'step', 'stacked-bar', 'bar', 'donut', 'treemap', 'arc']) {
    assert.ok(ctx.chart(kind, data[kind], {}).includes('role="img"'), kind + ' svg is not role=img');
  }
});

test('an unknown kind renders nothing so the caller falls back', () => {
  const ctx = loadCharts();
  assert.equal(ctx.chart('no-such-kind', SERIES, {}), '');
  assert.equal(ctx.chart(undefined, SERIES, {}), '');
});

test('empty data renders nothing', () => {
  const ctx = loadCharts();
  assert.equal(ctx.chart('line', { values: [] }, {}), '');
  assert.equal(ctx.chart('donut', { slices: [] }, {}), '');
  assert.equal(ctx.chart('number', {}, {}).length > 0, true); // a number always renders
});

test('donut folds past six slices into Other', () => {
  const ctx = loadCharts();
  const html = ctx.chart('donut', SLICES, {});
  assert.ok(html.includes('<td>Other</td>'), 'the seventh and later slices must fold into Other in the data table');
  assert.ok(!html.includes('<td>telemetry</td>'), 'the seventh and later slices must not draw');
  const six = { slices: SLICES.slices.slice(0, 6) };
  assert.ok(!ctx.chart('donut', six, {}).includes('<td>Other</td>'), 'six slices stay unfolded');
});

test('series charts summarize range and latest in the aria label', () => {
  const ctx = loadCharts();
  const html = ctx.chart('sparkline', SERIES, {});
  assert.ok(/range 3 to 9/.test(html), 'aria label must carry the range');
  assert.ok(/latest 7/.test(html), 'aria label must carry the latest value');
});

test('labels are escaped in attributes and text', () => {
  const ctx = loadCharts();
  const html = ctx.chart('bar', { slices: [{ label: '<script>alert(1)</script>', value: 3 }] }, {});
  assert.ok(!html.includes('<script>'), 'raw markup must not survive into the chart');
  assert.ok(html.includes('&lt;script&gt;'), 'label must be escaped');
});

test('heat-strip shades each cell by its value', () => {
  const ctx = loadCharts();
  const html = ctx.chart('heat-strip', { values: [0, 5, 10] }, {});
  const opacities = [...html.matchAll(/fill-opacity="([\d.]+)"/g)].map((m) => Number(m[1]));
  assert.equal(opacities.length, 3);
  assert.ok(opacities[0] < opacities[1] && opacities[1] < opacities[2], 'cells must shade up with the value');
});
