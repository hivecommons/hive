// Throughput flow diagram (hivecommons/hive#28087) — page tests for the
// lazily-loaded chart asset. The asset is self-contained, so the harness
// loads static/throughput-flow.js alone with a stub window and drives its
// pure render helpers; no browser is needed for the numbers, only for the
// pixels (src/scripts/dashboard-mobile-shots.mjs covers those).
// Run: node --test src/pkg/dashboard/throughput_flow.test.js
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const source = fs.readFileSync(path.join(__dirname, 'static', 'throughput-flow.js'), 'utf8');
const html = fs.readFileSync(path.join(__dirname, 'static', 'index.html'), 'utf8');

// The loader stub the main page carries, and the card container, must be
// part of the first page — everything else about the chart waits for the
// section to come into view.
test('the page carries the flow card container and the lazy loader, not the chart', () => {
  assert.ok(html.includes('id="throughput-flow-card"'));
  assert.ok(html.includes("'/throughput-flow.js'"));
  assert.ok(html.includes("'/throughput-flow.css'"));
  assert.ok(html.includes('function throughputFlowMaybeLoad'));
  assert.ok(html.includes('window.getPRThroughputRepo'));
  // The drawing code itself must not ride along on the first page.
  assert.ok(!html.includes('tpfSankeySvg'));
  assert.ok(!html.includes('exportThroughputFlowPNG'));
});

function loadAsset() {
  const window = {};
  new Function('window', 'document', 'localStorage', 'fetch', 'getComputedStyle', source)(window, {}, {}, () => {}, () => '');
  return window;
}

// One DTO shaped like GET /api/throughput-flow, covering every band.
function fixtureDTO() {
  const band = (key, label, count) => ({ key, label, count });
  return {
    generated_at: '2026-12-29T12:00:00Z',
    hours: 168,
    window_start: '2026-12-22T12:00:00Z',
    cohort: 9,
    coverage: { complete: true, since: '2026-11-19T12:00:00Z', note: 'The issue record covers the whole window.' },
    outcome: {
      sources: [band('human', 'opened by people', 3), band('agent', 'opened by agents', 5), band('bot', 'opened by other automation', 1), band('unknown', 'source unrecorded', 0)],
      outcomes: [band('merged', 'merged — a fix landed', 2), band('closed', 'closed without a merge', 1), band('open', 'still open', 6)],
      edges: [
        { from: 'human', to: 'merged', count: 1 }, { from: 'human', to: 'closed', count: 1 }, { from: 'human', to: 'open', count: 1 },
        { from: 'agent', to: 'merged', count: 1 }, { from: 'agent', to: 'open', count: 4 },
        { from: 'bot', to: 'open', count: 1 },
      ],
    },
    stage: {
      stages: [
        band('open', 'Open', 1), band('claimed', 'Claimed', 1), band('pr', 'PR in progress', 1), band('ci', 'CI', 1),
        band('review', 'Review', 1), band('merge_queue', 'Merge queue', 1), band('merged', 'Merged', 2), band('closed', 'Closed', 1),
      ],
      fates: [
        band('waiting_person', 'waiting on a person', 1), band('held', 'held', 1), band('moving', 'moving', 3),
        band('off_board', 'not on the board', 1), band('merged', 'merged', 2), band('closed', 'closed without merging', 1),
      ],
      edges: [
        { from: 'open', to: 'off_board', count: 1 }, { from: 'claimed', to: 'moving', count: 1 },
        { from: 'pr', to: 'held', count: 1 }, { from: 'ci', to: 'moving', count: 1 },
        { from: 'review', to: 'waiting_person', count: 1 }, { from: 'merge_queue', to: 'moving', count: 1 },
        { from: 'merged', to: 'merged', count: 2 }, { from: 'closed', to: 'closed', count: 1 },
      ],
    },
  };
}

const sumBands = bands => bands.reduce((a, b) => a + (Number(b.count) || 0), 0);

test('both views keep left total = middle = the sum of the right-hand bands', () => {
  const window = loadAsset();
  const dto = fixtureDTO();
  for (const view of ['outcome', 'stage']) {
    window.setThroughputFlowView(view);
    // The invariant, on the view model the SVG is drawn from: every
    // column of the diagram sums to the cohort.
    const d = window.throughputFlowViewData(dto, view);
    assert.equal(sumBands(d.left), dto.cohort, `${view}: left column sums to the cohort`);
    assert.equal(sumBands(d.middle), dto.cohort, `${view}: middle column sums to the cohort`);
    assert.equal(sumBands(d.right), dto.cohort, `${view}: right-hand bands sum to the cohort`);
    const card = window.throughputFlowCardHtml(dto);
    assert.ok(card.includes('class="tpf-svg"'), `${view}: the diagram is an SVG`);
    assert.ok(card.includes('class="tpf-bars-svg"'), `${view}: the ranked bar fallback is rendered`);
    assert.ok(card.includes('Show data'), `${view}: the table is rendered`);
    // The cohort total is printed on its band: "issues opened · 9" when
    // the total is the middle column, label and count beside it when it
    // opens the stage view.
    assert.ok(card.includes('issues opened'), `${view}: the total band is labelled`);
    assert.ok(/(?:· |>)9<\/text>/.test(card), `${view}: the cohort total is printed`);
  }
});

test('the table carries the same numbers as the diagram, and its rows sum to the cohort', () => {
  const window = loadAsset();
  const dto = fixtureDTO();
  window.setThroughputFlowView('outcome');
  const table = window.throughputFlowTableHtml(dto);
  // Row totals: each source row's Total cell equals its band count.
  assert.ok(table.includes('opened by people'));
  assert.ok(table.includes('merged — a fix landed'));
  const rows = table.match(/<tr><th scope="row">[^<]+<\/th>(.*?)<\/tr>/g) || [];
  const bodyRows = rows.filter(r => !r.includes('>Total<'));
  assert.equal(bodyRows.length, 4, 'one row per source band');
  for (const row of bodyRows) {
    const cells = [...row.matchAll(/<td>(\d+)<\/td>/g)].map(m => Number(m[1]));
    const total = cells[cells.length - 1];
    assert.equal(cells.slice(0, -1).reduce((a, b) => a + b, 0), total, 'row cells sum to the row total');
  }
  // The grand-total row ends with the cohort.
  const totalRow = rows.find(r => r.includes('>Total<'));
  assert.ok(totalRow, 'totals row rendered');
  const grandCells = [...totalRow.matchAll(/<td>(\d+)<\/td>/g)].map(m => Number(m[1]));
  assert.equal(grandCells[grandCells.length - 1], dto.cohort, 'the totals row ends with the cohort');
});

test('the stage view crosses stages against fates; the outcome view sources against outcomes', () => {
  const window = loadAsset();
  const dto = fixtureDTO();
  window.setThroughputFlowView('stage');
  assert.ok(window.throughputFlowTableHtml(dto).includes('>Stage</th>'));
  window.setThroughputFlowView('outcome');
  assert.ok(window.throughputFlowTableHtml(dto).includes('>Source</th>'));
});

test('an empty cohort says so instead of drawing zero bands', () => {
  const window = loadAsset();
  const dto = fixtureDTO();
  dto.cohort = 0;
  const card = window.throughputFlowCardHtml(dto);
  assert.ok(card.includes('No issues were opened in this window.'));
  assert.ok(!card.includes('class="tpf-svg"'));
});

test('a partial record is said, not drawn as complete', () => {
  const window = loadAsset();
  const dto = fixtureDTO();
  dto.coverage = { complete: false, since: '2026-12-26T12:00:00Z', note: 'The issue record covers back to 2026-12-26 12:00 UTC; the window starts before that, so items opened earlier in the window may be missing.' };
  const card = window.throughputFlowCardHtml(dto);
  assert.ok(card.includes('tpf-coverage-partial'));
  assert.ok(card.includes('may be missing'));
});

test('the window pills and view toggle are wired to the shared action dispatcher', () => {
  const window = loadAsset();
  const dto = fixtureDTO();
  const card = window.throughputFlowCardHtml(dto);
  assert.ok(card.includes('data-action="setThroughputFlowHours" data-arg0="168"'));
  assert.ok(card.includes('data-action="setThroughputFlowView" data-arg0="stage"'));
  assert.ok(card.includes('data-action="exportThroughputFlowPNG"'));
  // setThroughputFlowView re-renders from the last DTO without a refetch.
  window.setThroughputFlowView('stage');
  assert.ok(window.throughputFlowCardHtml(dto).includes('>Stage</th>'));
});

test('the exported image carries counts and category names only', () => {
  const window = loadAsset();
  const dto = fixtureDTO();
  window.setThroughputFlowView('outcome');
  const svg = window.throughputFlowExportSvg(dto, 'outcome');
  assert.ok(svg.startsWith('<svg xmlns="http://www.w3.org/2000/svg"'));
  // Category names and counts are in…
  assert.ok(svg.includes('opened by people'));
  assert.ok(svg.includes('merged — a fix landed'));
  assert.ok(svg.includes('>3<'));
  // …and nothing else is: no links, no window, no coverage text.
  assert.ok(!svg.includes('http://github'));
  assert.ok(!svg.includes('window'));
  assert.ok(!svg.includes('record'));
  assert.ok(!svg.includes('issues opened in'));
});

test('the diagram and the bars agree with the DTO bands', () => {
  const window = loadAsset();
  const dto = fixtureDTO();
  window.setThroughputFlowView('outcome');
  const bars = window.throughputFlowBarsSvg(dto, 'outcome');
  // Ranked: the largest outcome (still open, 6) leads.
  const first = bars.match(/<text class="tpf-band-label"[^>]*>([^<]+)</);
  assert.ok(first, 'bar labels rendered');
  assert.equal(first[1], 'still open');
  assert.equal(sumBands(dto.outcome.outcomes), dto.cohort);
  assert.equal(sumBands(dto.stage.fates), dto.cohort);
  assert.equal(sumBands(dto.stage.stages), dto.cohort);
  assert.equal(sumBands(dto.outcome.sources), dto.cohort);
});
