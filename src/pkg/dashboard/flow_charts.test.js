// The flow charts under "Where the work went" (hivecommons/hive#28355):
// static/flow-charts.js draws any chart of the shape GET /api/flow-charts has.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const fc = require('./static/flow-charts.js');
const { flowChartsFixture, minutesFixture, modelsFixture, returnsFixture } = require('./testdata/flow-charts-fixture.cjs');

const WIDTH = 1100, NARROW = 400;
const bands = svg => [...svg.matchAll(/data-flow-node="([^"]+)".*?<rect x="[\d.]+" y="([\d.]+)" width="8" height="([\d.]+)"/g)].map(m => ({ id: m[1], y: Number(m[2]), h: Number(m[3]) }));
const sum = list => list.reduce((a, b) => a + b, 0);

for (const chart of flowChartsFixture().charts) test('every column adds up to the total, and bands never overlap: ' + chart.id, () => {
  const m = fc.measure(chart, ''), drawn = bands(fc.chartSvg(chart, WIDTH, ''));
  chart.columns.forEach((name, c) => {
    const col = drawn.filter(b => b.id.startsWith(c + ':'));
    assert.ok(col.length > 1, name);
    assert.ok(Math.abs(sum(col.map(b => m.size[b.id])) - m.total) < 0.01);
    assert.ok(Math.abs(sum(col.map(b => b.h)) - fc.CHART_PX) < 1, name);
    col.sort((a, b) => a.y - b.y).forEach((b, i) => { if (i) assert.ok(b.y >= col[i - 1].y + col[i - 1].h); });
  });
  // What enters a band leaves it.
  for (const id of Object.keys(m.size).filter(x => { const c = Number(x.split(':')[0]); return c > 0 && c < chart.columns.length - 1; })) {
    assert.equal(sum(m.links.filter(l => l.to === id).map(l => l.value)), m.size[id]);
    assert.equal(sum(m.links.filter(l => l.from === id).map(l => l.value)), m.size[id]);
  }
});

test('following a band counts only what passes through it, in every column', () => {
  const chart = modelsFixture(), id = '1:a', m = fc.measure(chart, id);
  assert.equal(m.followed, m.size[id]);
  chart.columns.forEach((_, c) => assert.equal(sum(Object.keys(m.part).filter(k => k.startsWith(c + ':')).map(k => m.part[k])), m.followed));
  const svg = fc.chartSvg(chart, WIDTH, id);
  assert.match(svg, /class="wtw-trace"/);
  assert.match(svg, /wtw-dim" data-flow-node="0:outside"/);
  const detail = fc.detailHtml(chart, id, true);
  assert.match(detail, /example-large-2<\/b> · 76 pull requests · 28%/);
  assert.match(detail, /Now: Merged \d+ \(\d+%\)/);
  assert.match(detail, /data-flow-let-go/);
  assert.match(fc.detailHtml(chart, '', false), /Point at a band/);
});

test('the card says what it counts, from where, and how much of it is known', () => {
  const chart = modelsFixture(), html = fc.cardHtml(chart, { width: WIDTH, through: '', open: false, narrow: false });
  assert.match(fc.coverageText(chart), /^204 of 268 pull requests have a known model, 76%\. \d+ of 268 pull requests name an agent role, \d+%\.$/);
  assert.ok(html.includes('have a known model'));
  assert.ok(html.includes('Source: '));
  assert.ok(html.includes('Model not known'), 'what is not known is drawn, not hidden');
  // Only the colours of the chart above it.
  const tokens = new Set([...html.matchAll(/var\((--[a-z-]+)\)/g)].map(m => m[1]));
  for (const t of tokens) assert.ok(['--status-ok', '--status-attention', '--status-error', '--status-neutral', '--status-info', '--text', '--text-muted'].includes(t), t);
  assert.doesNotMatch(html, /#[0-9a-f]{3,6}\b/i);
});

test('a narrow card has bars with the same numbers, and the table has every path', () => {
  const chart = modelsFixture(), html = fc.cardHtml(chart, { width: NARROW, through: '', open: true, narrow: true });
  assert.doesNotMatch(html, /wtw-svg/);
  assert.match(html, /wtw-bar-name">Scanner<\/span><span class="wtw-bar-n"><b>130<\/b>/);
  assert.equal(fc.tableHtml(chart).split('<tr>').length - 2, chart.paths.length);
});

test('nothing it is given is markup, and an empty chart is its sentence', () => {
  const evil = '<img src=x onerror=1>';
  const chart = { id: 'x', title: evil, unit: evil, units: evil, headline: evil, caption: evil, source: evil, notes: [evil], columns: [evil, evil], coverage: [{ known: 1, total: 2, what: evil }],
    nodes: [{ id: '0:"a', column: 0, label: evil, tone: 'source', definition: evil }, { id: '1:b', column: 1, label: evil, tone: 'good' }], paths: [{ nodes: ['0:"a', '1:b'], value: 2 }] };
  for (const narrow of [true, false]) assert.doesNotMatch(fc.cardHtml(chart, { width: WIDTH, through: '0:"a', narrow }), /<img/);
  const empty = fc.cardHtml({ ...chart, title: 'T', headline: 'No pull requests on record for this time.', nodes: [], paths: [] }, { width: WIDTH });
  assert.match(empty, /No pull requests on record/);
  assert.doesNotMatch(empty, /<svg|<table/);
});

test('the last answer stands in for its own selection, and only while it is recent', () => {
  const dto = { charts: [modelsFixture()] }, now = 1e12, text = JSON.stringify({ at: now - 1000, ask: 'hours=24', dto });
  assert.deepEqual(fc.kept(text, now, 'hours=24'), dto);
  assert.equal(fc.kept(text, now, 'hours=168'), null);
  assert.equal(fc.kept(text, now + 8 * 86400000, 'hours=24'), null);
  assert.equal(fc.kept('not json', now, ''), null);
  assert.equal(fc.kept(null, now, ''), null);
});

test('the script is fetched by the chart above it: the first page names neither', () => {
  assert.ok(!fs.readFileSync(path.join(__dirname, 'static/index.html'), 'utf8').includes('flow-charts'));
  assert.match(fs.readFileSync(path.join(__dirname, 'static/work-flow.js'), 'utf8'), /'\/flow-charts\.js'/);
});

test('coverage can count something other than the chart does', () => {
  assert.equal(fc.coverageText(returnsFixture()), '201 of 236 pull requests have their whole path on record, 85%.');
});

test('a chart from another tool says that the filters do not reach it, and long names are cut in the drawing only', () => {
  const chart = minutesFixture(), html = fc.cardHtml(chart, { width: WIDTH, through: '', narrow: false }), long = chart.nodes.find(n => n.label.length > 40);
  assert.match(html, /The filters above do not change this chart\./);
  assert.doesNotMatch(fc.cardHtml(modelsFixture(), { width: WIDTH, through: '' }), /filters above/);
  assert.match(html, /a job with a name that is muc\u2026/);
  assert.ok(fc.detailHtml(chart, long.id, false).includes(long.label));
});

test('every band is easy to hit: at least a name high, and its area meets its neighbour\'s (hivecommons/hive#28767)', () => {
  for (const chart of flowChartsFixture().charts) for (const through of ['', chart.nodes[0].id]) {
    const hits = [...fc.chartSvg(chart, WIDTH, through).matchAll(/data-flow-node="(\d+):.*?class="wtw-hit" data-wtw-hit="([\d.]+)" x="[\d.]+" y="([\d.-]+)"/g)].map(m => ({ column: m[1], h: Number(m[2]), y: Number(m[3]) }));
    assert.ok(hits.length > 3);
    hits.forEach((hit, i) => {
      assert.ok(hit.h >= 20, chart.id);
      const last = hits[i - 1];
      if (last && last.column === hit.column) assert.ok(Math.abs(last.y + last.h - hit.y) < 0.02, chart.id + ' band ' + i);
    });
  }
});
