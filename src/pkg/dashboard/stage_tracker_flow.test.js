// Produced, Moving, Merged and Net in the Activity monitor's title bar
// (hivecommons/hive#28085, #28331): the shipped renderers, the header they sit in,
// and the stylesheet's narrow-width steps.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const read = f => fs.readFileSync(path.join(__dirname, 'static-src', f), 'utf8');
const esc = v => String(v == null ? '' : v).replace(/[&<>"']/g, ch => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[ch]));
const plain = v => JSON.parse(JSON.stringify(v));

function load(el) {
  const sparks = [];
  const ctx = { esc, sparks, document: { getElementById: id => (id === 'activity-monitor-flow' ? el || null : null) },
    renderSparkline: (_, series, opts) => { sparks.push({ series, opts }); return '<span class="sparkline"></span>'; } };
  vm.createContext(ctx);
  vm.runInContext(read('js/tracker-health.js') + '\n' + read('js/tracker-flow.js'), ctx);
  return ctx;
}
const payload = over => Object.assign({
  health: { moving: 48 },
  flow: { window_minutes: 60, produced: 12, merged: 9, produced_series: [1, 2, 3, 4, 5, 6, 12], moving_series: [40, 44], sustained_hours: 3 },
  merged: { velocity_series: [3, 4, 9] },
}, over);
const words = html => html.replace(/<[^>]*>/g, ' ').replace(/\s+/g, ' ').trim();

test('four gauges, Net last: word, number, line', () => {
  const ctx = load();
  const html = ctx.stageTrackerFlowHtml(payload());
  assert.equal(words(html), 'Produced 12 Moving 48 Merged 9 Net +3/h ▲');
  assert.deepEqual(plain(ctx.sparks.map(s => s.series)), [[1, 2, 3, 4, 5, 6, 12], [40, 44, 48], [3, 4, 9], [2, 2, 3]]);
  assert.equal((html.match(/class="sparkline"/g) || []).length, 4);
});

test('Moving is the number the health line prints', () => {
  const ctx = load(), d = payload({ health: { moving: 31 } });
  assert.match(ctx.stageTrackerHealthHtml(d.health, ''), />Moving 31</);
  assert.match(words(ctx.stageTrackerFlowHtml(d)), /Moving 31 /);
});

test('the hover says what is counted, the window and the last values, and is the screen-reader text', () => {
  const ctx = load();
  const [produced, moving, merged, net] = ctx.stageTrackerFlowGauges(payload()).map(ctx.stageTrackerFlowTip);
  assert.equal(produced, 'Produced: 12 issues opened in the last hour in the watched repositories, open or closed since.\nPer hour, newest last: 2, 3, 4, 5, 6, 12.');
  assert.equal(moving, 'Moving: 48 rows moving right now, the same number as Moving in the health line.\nSamples, newest last: 40, 44, 48.');
  assert.equal(merged, 'Merged: 9 pull requests merged in the last hour in the watched repositories, by anyone.\nPer hour, newest last: 3, 4, 9.');
  assert.equal(net, 'Net: +3/h (filling), produced minus merged per hour; positive means the board is filling, negative means it is draining.\nProduced 12 and merged 9 in the last hour.\nPer hour, newest last: 2, 2, 3.');
  const html = ctx.stageTrackerFlowHtml(payload());
  for (const tip of [produced, moving, merged, net]) assert.ok(html.includes(`<span role="img" aria-label="${esc(tip)}" title="${esc(tip)}">`), tip);
  const half = payload();
  half.flow.window_minutes = 30;
  assert.match(ctx.stageTrackerFlowTip(ctx.stageTrackerFlowGauges(half)[0]), /opened in the last 30 minutes/);
});

test('a count the hive does not know is a dash, never 0', () => {
  const html = load().stageTrackerFlowHtml({});
  assert.equal(words(html), 'Produced – Moving – Merged – Net –');
  assert.match(html, /Moving: not known yet/);
  assert.equal(words(load().stageTrackerFlowHtml(payload({ flow: { produced: 0, merged: 0 }, health: { moving: 0 } }))), 'Produced 0 Moving 0 Merged 0 Net 0/h ▬');
});

test('one attention dot, in the health line\'s own state class, on the gauge that is off', () => {
  const ctx = load();
  const at = attention => { const d = payload(); d.flow.attention = attention; return ctx.stageTrackerFlowHtml(d); };
  const mark = '<span class="ham-health__part--attention">●</span>';
  assert.ok(!at('').includes(mark));
  assert.equal(words(at('produced-ahead')), '● Produced 12 Moving 48 Merged 9 Net +3/h ▲');
  assert.match(at('produced-ahead'), /Needs attention: for 3 hours in a row far more issues were opened than pull requests merged\./);
  assert.equal(words(at('merges-stalled')), 'Produced 12 Moving 48 ● Merged 9 Net +3/h ▲');
  assert.match(at('merges-stalled'), /Needs attention: many rows are moving and almost nothing merged in the last hour\./);
  assert.match(read('css/tracker.css'), /\.ham-health__part--attention \{ color: var\(--status-attention\)/);
});

test('Net is produced minus merged per hour, signed, with its direction', () => {
  const ctx = load();
  const net = (produced, merged, window_minutes = 60) => {
    const g = ctx.stageTrackerFlowGauges({ flow: { window_minutes, produced, merged } })[3];
    return [g.value, g.mark, g.what.match(/\((\w+)\)/)[1]];
  };
  const flat = vm.runInContext('STAGE_TRACKER_FLOW_NET_FLAT_PER_HOUR', ctx);
  assert.deepEqual(net(26, 22), ['+4/h', '▲', 'filling']);
  assert.deepEqual(net(26, 37), ['-11/h', '▼', 'draining']);
  assert.deepEqual(net(5, 5), ['0/h', '▬', 'flat']);
  assert.deepEqual(net(5 + flat, 5), ['+' + flat + '/h', '▬', 'flat']);
  assert.deepEqual(net(5, 5 + flat), ['-' + flat + '/h', '▬', 'flat']);
  assert.equal(net(6 + flat, 5)[2], 'filling');
  assert.equal(net(5, 6 + flat)[2], 'draining');
  assert.deepEqual(net(20, 8, 120), ['+6/h', '▲', 'filling'], 'a two-hour window is still a rate per hour');
  assert.deepEqual(net(8, 20, 30), ['-24/h', '▼', 'draining']);
});

test('Net is unknown when either count is, and its line keeps zero in scale', () => {
  const ctx = load();
  for (const flow of [{ produced: 4 }, { merged: 4 }]) {
    const g = ctx.stageTrackerFlowGauges({ flow })[3];
    assert.deepEqual([g.value, g.mark, g.from, g.series.length], [null, '', '', 0]);
    assert.match(ctx.stageTrackerFlowTip(g), /^Net: not known yet produced minus merged per hour;/);
  }
  ctx.stageTrackerFlowHtml(payload({ flow: { produced: 1, merged: 9, produced_series: [2, 1, 1] } }));
  const line = ctx.sparks[ctx.sparks.length - 1];
  assert.deepEqual(plain(line.series), [-1, -3, -8]);
  assert.deepEqual([line.opts.min, line.opts.max, line.opts.color], [-8, 0, 'var(--muted)']);
});

// The real card header, built open and collapsed.
function header(collapsed) {
  const src = read('js/sections.js');
  const cut = (from, to) => { const i = src.indexOf(from); assert.ok(i >= 0, from); return src.slice(i, src.indexOf(to, i)); };
  const ctx = { esc, textOrDash: v => v, dashboardSectionHelpMark: () => '<a class="section-help-mark"></a>', visualSectionSummary: () => '' };
  vm.createContext(ctx);
  vm.runInContext(cut('    const STAGE_TRACKER_HEADER_TOOLS_HTML', '    // The monitor\'s own item count') +
    cut('    const STAGE_TRACKER_HEADER_FLOW_HTML', '    // Display controls') +
    cut('    function sectionCardHeader(', '    function sectionHeaderKey(') +
    'var toolsHtml = STAGE_TRACKER_HEADER_TOOLS_HTML, flowHtml = STAGE_TRACKER_HEADER_FLOW_HTML;', ctx);
  assert.match(src, /'activity-monitor-section': \{[^\n]*badgeHtml: STAGE_TRACKER_HEADER_FLOW_HTML \}/);
  return ctx.sectionCardShell({ id: 'activity-monitor-section', title: 'Hive activity monitor', settingsHtml: ctx.toolsHtml, badgeHtml: ctx.flowHtml, collapsed }, 'BODY');
}

test('the gauges sit in the title bar after the buttons, the same open and collapsed', () => {
  const slot = '<span class="dash-card-badges"><span id="activity-monitor-flow" class="ham-flow" role="group" aria-label="Produced, moving, merged and net"></span></span>';
  for (const collapsed of [false, true]) {
    const html = header(collapsed);
    assert.ok(html.includes(slot), 'collapsed=' + collapsed);
    assert.ok(html.indexOf(slot) > html.indexOf('id="activity-monitor-header-more"'), 'to the right of the buttons');
    assert.ok(html.indexOf(slot) < html.indexOf('BODY'), 'in the header, not in the body that folds');
  }
  assert.doesNotMatch(read('css/sections-collapse.css'), /\.dash-card\.collapsed \.dash-card-badges/);
});

test('every payload fills the bar, and an unchanged one leaves it alone', () => {
  let writes = 0, html = '';
  const el = { get innerHTML() { return html; }, set innerHTML(v) { writes++; html = v; } };
  const ctx = load(el);
  ctx.stageTrackerRenderFlow(payload());
  ctx.stageTrackerRenderFlow(payload());
  assert.equal(writes, 1);
  assert.equal(words(html), 'Produced 12 Moving 48 Merged 9 Net +3/h ▲');
  assert.match(read('js/tracker-filter-render.js'), /stageTrackerRenderFlow\(d\);/);
});

test('a narrow section drops the lines, then the words, and keeps the numbers', () => {
  const css = read('css/tracker.css');
  const at = selector => { const m = css.match(new RegExp('@container hive-section \\(max-width: (\\d+)rem\\) \\{ ' + selector + ' \\{ display: none; \\} \\}')); assert.ok(m, selector); return Number(m[1]); };
  const line = at('\\.ham-flow \\.sparkline'), word = at('\\.ham-flow__word'), summary = at('#activity-monitor-section \\.dash-card-summary');
  assert.ok(line > word && word > summary, [line, word, summary].join(' > '));
  assert.match(css, /\.dash-card-badges:has\(> \.ham-flow\) \{ flex: none; \}/);
});
