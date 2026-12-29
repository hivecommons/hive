// The Throughput section's "Where the work went" chart
// (hivecommons/hive#28087): static/work-flow.js draws what /api/work-flow
// counted, at any width, and the picture it exports names no item or person.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const wf = require('./static/work-flow.js');
const { workFlowFixture } = require('../../scripts/fixtures/dashboard-work-flow.cjs');

const WIDTH = 1100;
const bandsOf = svg => [...svg.matchAll(/<g class="wtw-band" data-wtw-band="([^"]+)" data-wtw-count="(\d+)".*?data-wtw-h="([\d.]+)"/g)]
  .map(m => ({ id: m[1], count: Number(m[2]), height: Number(m[3]) }));
const sum = (list, key) => list.reduce((n, x) => n + x[key], 0);

test('one band per source and outcome that has issues, each as high as its share', () => {
  const dto = workFlowFixture();
  const bands = bandsOf(wf.chartSvg(dto, wf.VIEW_FLOW, WIDTH));
  const sources = bands.filter(b => b.id.startsWith('source ')), outcomes = bands.filter(b => b.id.startsWith('outcome '));
  assert.equal(sources.length, dto.sources.length);
  assert.equal(outcomes.length, dto.outcomes.filter(o => o.count).length);
  assert.ok(dto.outcomes.some(o => !o.count), 'the fixture has an empty outcome, which draws nothing');
  assert.equal(sum(sources, 'count'), dto.total);
  assert.equal(sum(outcomes, 'count'), dto.total);
  for (const b of bands) assert.ok(Math.abs(b.height - b.count / dto.total * wf.TRUNK_PX) < 0.01, b.id + ' is ' + b.height);
});

test('by stage: what waits and what closed at each step, and the total adds up', () => {
  const dto = workFlowFixture();
  const bands = bandsOf(wf.chartSvg(dto, wf.VIEW_STAGES, WIDTH));
  const stops = dto.stages.slice(0, -1).flatMap(s => [s.waiting, s.closed]).filter(Boolean);
  assert.deepEqual(bands.map(b => b.count), stops);
  assert.equal(sum(bands, 'count') + dto.stages.at(-1).entered, dto.total);
  for (const b of bands) assert.ok(Math.abs(b.height - b.count / dto.total * wf.TRUNK_PX) < 0.01, b.id + ' is ' + b.height);
  assert.match(wf.summary(dto, wf.VIEW_STAGES), /^Most stops at Open: 13 issues/);
});

test('names never overlap: every label in a column keeps its own line', () => {
  const dto = workFlowFixture();
  dto.sources = Array.from({ length: 14 }, (_, i) => ({ key: 'r' + i, label: 'Role ' + i, definition: 'x', count: i ? 1 : dto.total - 13 }));
  const svg = wf.chartSvg(dto, wf.VIEW_FLOW, WIDTH);
  const ys = [...svg.matchAll(/<text x="[\d.]+" y="([\d.]+)" text-anchor="end"/g)].map(m => Number(m[1])).sort((a, b) => a - b);
  assert.equal(ys.length, 14);
  ys.slice(1).forEach((y, i) => assert.ok(y - ys[i] >= 16, 'labels at ' + ys[i] + ' and ' + y));
});

test('a narrow card gets bars with the same numbers, largest first', () => {
  const dto = workFlowFixture();
  const counts = html => [...html.matchAll(/data-wtw-band="([^"]+)" data-wtw-count="(\d+)"/g)].map(m => [m[1], Number(m[2])]);
  for (const view of [wf.VIEW_FLOW, wf.VIEW_STAGES]) {
    const wide = counts(wf.chartSvg(dto, view, WIDTH)), narrow = counts(wf.barsHtml(dto, view)).filter(([id]) => !id.endsWith(' entered'));
    assert.deepEqual(new Map(narrow.sort()), new Map(wide.sort()));
  }
  const outcomes = counts(wf.barsHtml(dto, wf.VIEW_FLOW)).filter(([id]) => id.startsWith('outcome ')).map(([, n]) => n);
  assert.deepEqual(outcomes, [...outcomes].sort((a, b) => b - a));
  assert.ok(!wf.barsHtml(dto, wf.VIEW_FLOW).includes('wtw-ribbon'));
});

test('the table has every number, the empty bands too', () => {
  const dto = workFlowFixture();
  const rows = [...wf.tableHtml(dto, wf.VIEW_FLOW).matchAll(/<tr><th scope="row">([^<]+)<\/th><td>(\d+)<\/td>/g)];
  assert.equal(rows.length, dto.sources.length + 1 + dto.outcomes.length);
  assert.equal([...wf.tableHtml(dto, wf.VIEW_STAGES).matchAll(/<th scope="row">/g)].length, dto.stages.length);
});

test('the exported picture holds counts and category names only', () => {
  const dto = workFlowFixture();
  dto.repo = 'secret-org/secret-repo';
  for (const view of [wf.VIEW_FLOW, wf.VIEW_STAGES]) {
    const svg = wf.exportSvg(dto, view, name => ({ good: '#0a0' }[name] || '#123456'), 'Inter, "Segoe UI"');
    assert.ok(svg.startsWith('<svg xmlns="http://www.w3.org/2000/svg"'));
    for (const secret of ['secret', 'Example title', 'example-org', 'github.com', 'href', 'data-wf', '<a ', '<script', 'var(--', 'https:']) {
      assert.ok(!svg.includes(secret), view + ' export contains ' + secret);
    }
    // The namespace is the only address in it, and every word is one of ours.
    assert.equal(svg.split('://').length, 2);
    assert.ok(svg.includes('Issues opened in the last 7 days'));
  }
  assert.ok(wf.exportSvg(dto, wf.VIEW_FLOW, () => '#000', '').includes('Outside contributors'));
});

test('a window the records do not cover says so, on the card and the picture', () => {
  const dto = workFlowFixture();
  assert.equal(wf.coverage(dto), '');
  dto.complete = false;
  dto.from = '2026-12-26T12:00:00Z';
  assert.match(wf.coverage(dto), /covers only the last 3 of these 7 days/);
  dto.notes = ['One repository has no issue record yet and is not counted.'];
  assert.ok(wf.exportSvg(dto, wf.VIEW_FLOW, () => '#000', '').includes(dto.notes[0]));
  assert.ok(wf.exportSvg(dto, wf.VIEW_FLOW, () => '#000', '').includes('covers only the last 3 of these 7 days'));
});

test('a band says what it counts and links its examples, and nothing it is given is markup', () => {
  const dto = workFlowFixture();
  const merged = dto.outcomes[0];
  merged.examples = [
    { repo: 'example-org/app', number: 7, url: 'https://github.com/example-org/app/issues/7', title: '<img src=x>' },
    { repo: 'example-org/app', number: 8, url: 'javascript:alert(1)' },
  ];
  const html = wf.detailHtml(dto, 'outcome merged', true);
  assert.ok(html.includes(merged.definition) && html.includes('href="https://github.com/example-org/app/issues/7"') && html.includes('app#8'));
  assert.ok(!html.includes('<img') && !html.includes('javascript:'));
  assert.match(wf.detailHtml(dto, '', false), /Point at a band/);
  assert.equal(wf.findBand(dto, 'outcome superseded'), null);
  assert.equal(wf.findBand(dto, 'stage 0 waiting').count, dto.stages[0].waiting);
});

test('shares never round a real band to nothing or a part to the whole', () => {
  assert.equal(wf.share(1, 1000), '<1%');
  assert.equal(wf.share(999, 1000), '>99%');
  assert.equal(wf.share(5, 5), '100%');
  assert.equal(wf.share(0, 0), '0%');
});

test('the page carries the loader only: no drawing code and no styles', () => {
  const page = fs.readFileSync(path.join(__dirname, 'static', 'index.html'), 'utf8');
  assert.ok(page.includes("const WORK_FLOW_SCRIPT = '/work-flow.js'"));
  assert.ok(!page.includes('.wtw-ribbon') && !page.includes('data-wtw-') && !page.includes('/api/work-flow'));
});

test('the script is fetched once, when its place in the section comes on screen', () => {
  const src = fs.readFileSync(path.join(__dirname, 'static-src', 'js', 'throughput.js'), 'utf8');
  const code = src.slice(src.indexOf('    const WORK_FLOW_SCRIPT'), src.indexOf('    async function fetchPRThroughput()'));
  const added = [], cards = [];
  let see, disconnected = 0;
  const element = tag => ({ tag, addEventListener(type, fn) { this['on' + type] = fn; } });
  const next = { parentNode: { insertBefore: el => cards.push(el) } };
  const document = { createElement: element, head: { appendChild: el => added.push(el) },
    getElementById: id => id === 'work-flow-card' ? cards[0] || null : next };
  class IntersectionObserver { constructor(fn) { see = fn; } observe() {} disconnect() { disconnected++; } }
  const window = {}, calls = [];
  const sync = new Function('document', 'window', 'IntersectionObserver', 'prtRepo', code + '\nreturn syncWorkFlow;')(document, window, IntersectionObserver, 'o/r');
  sync(); sync();
  assert.equal(cards.length, 1);
  see([{ isIntersecting: false }]);
  assert.equal(added.length, 0, 'nothing is fetched while the section is folded or off screen');
  see([{ isIntersecting: true }]);
  assert.deepEqual(added.map(el => el.href || el.src), ['/work-flow.css', '/work-flow.js']);
  assert.equal(disconnected, 1);
  window.HiveWorkFlow = { mount: r => calls.push('mount ' + r), update: r => calls.push('update ' + r) };
  added[1].onload();
  sync();
  assert.deepEqual(calls, ['mount o/r', 'update o/r']);
  assert.equal(added.length, 2);
});
