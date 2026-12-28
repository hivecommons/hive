// "PRs by model" renders column names (MERGED / 1ST PASS / PR RUNS / FAIL /
// NO SHIP) once, in a sticky header row carrying the ? tooltips, and plain
// numbers per row. Before this test the chip-stat eyebrow pattern repeated
// the five labels above every row's values. The narrow breakpoint restores
// labels via CSS attr(data-label), which is not visible text here. Also
// pins: unattributed ("unknown" model) rows sort last and are never ranked.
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
  'const window = {}; const localStorage = { getItem: () => null, setItem: () => {} };',
  'let govPRModelsSort = "effectiveness"; let govPRModelsColumnSort = { key: "", dir: "desc" }; let govPRModelsWindow = "7d"; let govPRModelsData = null; let govPRModelsRankOrder = "raw"; let govPRModelsFailures = "model"; let govPRModelsEffortSource = "measured";',
  // Rank order and evidence helpers (#22314).
  pick(/function governorPRModelsDataCurrent\(data\) \{[\s\S]*?\n    \}\n/, 'governorPRModelsDataCurrent'),
  pick(/function governorPRModelEvidenceText\(eff\) \{[\s\S]*?\n    \}\n/, 'governorPRModelEvidenceText'),
  'const escapeHtml = s => String(s).replace(/[&<>"\']/g, c => ({"&":"&amp;","<":"&lt;",">":"&gt;",\'"\':"&quot;","\'":"&#39;"}[c]));',
  'const dashboardSectionHelpMark = () => "";',
  'const isSectionCollapsed = () => false;',
  'const formatFixTime = () => "";',
  'const fmtUSD = n => n == null ? "—" : "$" + Number(n).toFixed(2);',
  pick(/function governorPRModelHiveCostTip\(b, data\) \{[\s\S]*?\n    \}\n/, 'governorPRModelHiveCostTip'),
  pick(/function governorPRModelsHiveCostNote\(data\) \{[\s\S]*?\n    \}\n/, 'governorPRModelsHiveCostNote'),
  pick(/function governorPRModelUnattributed\(b\) \{[\s\S]*?\n    \}\n/, 'governorPRModelUnattributed'),
  pick(/function governorPRModelSliceDetail\(b\) \{[\s\S]*?\n    \}\n/, 'governorPRModelSliceDetail'),
  pick(/const GOV_PR_MODEL_COLUMNS = \[[\s\S]*?\n    \];\n/, 'GOV_PR_MODEL_COLUMNS'),
  pick(/function governorPRModelSampledPct\(rate, samples\) \{[\s\S]*?\n    \}\n/, 'governorPRModelSampledPct'),
  pick(/function governorPRModelSampledMinutes\(minutes, samples\) \{[\s\S]*?\n    \}\n/, 'governorPRModelSampledMinutes'),
  pick(/function governorPRModelFmtTokens\(n\) \{[\s\S]*?\n    \}\n/, 'governorPRModelFmtTokens'),
  pick(/function governorPRModelUsageTokens\(split\) \{[\s\S]*?\n    \}\n/, 'governorPRModelUsageTokens'),
  pick(/function governorPRModelUsageCost\(split\) \{[\s\S]*?\n    \}\n/, 'governorPRModelUsageCost'),
  pick(/function governorPRModelTokensPerPR\(eff\) \{[\s\S]*?\n    \}\n/, 'governorPRModelTokensPerPR'),
  // Sortable column headers: each label is a sort button beside its ? mark.
  pick(/function governorPRModelSortLabel\(key\) \{[\s\S]*?\n    \}\n/, 'governorPRModelSortLabel'),
  pick(/function governorPRModelColumnValue\(b, key\) \{[\s\S]*?\n    \}\n/, 'governorPRModelColumnValue'),
  pick(/function governorPRModelColumnCompare\(a, b, key, dir\) \{[\s\S]*?\n    \}\n/, 'governorPRModelColumnCompare'),
  pick(/function governorPRModelSortHeadHtml\(key, help, cls\) \{[\s\S]*?\n    \}\n/, 'governorPRModelSortHeadHtml'),
  pick(/function governorPRModelRows\(data\) \{[\s\S]*?\n    \}\n/, 'governorPRModelRows'),
  // Split by effort (#21605).
  'let govPRModelsSplitEffort = false;',
  pick(/function governorPRModelsSplitEffortButton\(\) \{[\s\S]*?\n    \}\n/, 'governorPRModelsSplitEffortButton'),
  pick(/function governorPRModelEffortRows\(buckets\) \{[\s\S]*?\n    \}\n/, 'governorPRModelEffortRows'),
  // Per-model PR list (#18722): rows render a PRs toggle and, when open, the list.
  'let govPRModelPRsOpen = ""; const govPRModelPRsCache = {}; const loadGovernorPRModelPRs = () => {};',
  pick(/function normalizeGovernorPRModelsWindowName\(windowName\) \{[\s\S]*?\n    \}\n/, 'normalizeGovernorPRModelsWindowName'),
  pick(/function governorPRModelPRsKey\(windowName, model\) \{[\s\S]*?\n    \}\n/, 'governorPRModelPRsKey'),
  pick(/function governorPRModelPRsToggleHtml\(model\) \{[\s\S]*?\n    \}\n/, 'governorPRModelPRsToggleHtml'),
  pick(/function governorPRModelPRListHtml\(model\) \{[\s\S]*?\n    \}\n/, 'governorPRModelPRListHtml'),
  'let govPRModelReworkSort = { key: "", dir: "desc" };',
  // These tests read the detailed table, behind Detailed analysis (#22628).
  'let govPRModelsDetailed = true; const governorPRModelsSummaryCounts = () => ""; const governorPRModelsSummaryCurrent = () => null; const governorPRModelsSummaryHtml = () => "", governorPRModelsSourceHtml = () => "", governorPRModelsSourceQuery = () => "";',
  pick(/const GOV_PR_REWORK_COLUMNS = \[[\s\S]*?(?=\n    function renderGovernorPRModelsTile\()/, 'rework table'),
  // Minimum sample and grouping (#22320).
  pick(/    \/\/ PRs by model: minimum sample and grouping \(#22320\)[\s\S]*?function governorPRModelsSampleNoteHtml\(data\) \{[\s\S]*?\n    \}\n/, 'minimum sample controls'),
  pick(/function renderGovernorPRModelsTile\(\) \{[\s\S]*?\n    \}\n\n    function renderGovernor\(/, 'renderGovernorPRModelsTile').replace(/\n\n    function renderGovernor\($/, ''),
].join('\n');
const lifted = new Function(src + '; return { render: data => { govPRModelsData = data; return renderGovernorPRModelsTile(); }, rows: governorPRModelRows, columns: GOV_PR_MODEL_COLUMNS, split: on => { govPRModelsSplitEffort = on; } };')();

const bucket = (model, backend, prs, merged, eff) => ({
  model, backend, backends: backend.split(', '), prs, merged, open: 0, closed_unmerged: prs - merged,
  rework: { first_pass_merge_rate: eff.first_pass_merge_rate || 0 },
  effectiveness: { eligible: !!eff.rank, merged_prs: merged, ...eff },
  sources: [{ model, backend, prs, merged }],
});

const data = {
  window: '7d', total: 60, min_merged_prs: 5,
  buckets: [
    bucket('unknown', 'codex', 20, 12, { unattributed: true, first_pass_merge_rate: 0.62 }),
    bucket('gpt-6-astra', 'codex', 6, 5, { rank: 3, score: 0.22, first_pass_merged: 5, first_pass_merge_rate: 1, failure_rate: 0.51, nothing_to_ship_rate: 0.21 }),
    bucket('claude-opus-5.5', 'claude, copilot', 22, 22, { rank: 1, score: 0.78, first_pass_merged: 21, first_pass_merge_rate: 0.95 }),
    bucket('claude-fable-5.1', 'copilot', 12, 12, { rank: 2, score: 0.6, first_pass_merged: 8, first_pass_merge_rate: 0.65 }),
  ],
};

test('column labels appear exactly once, in a header row with tooltips', () => {
  const out = lifted.render(data);
  const header = out.match(/<div class="gov-pr-model-row gov-pr-model-head"[\s\S]*?<\/div>\s*<\/div>\s*<\/div>/);
  assert.ok(header, 'sticky header row rendered');
  for (const [, label, help] of lifted.columns) {
    const re = new RegExp('>' + label.replace(/[.*+?^${}()|[\]\\]/g, '\\$&') + '</button><span class="gov-pr-model-help"', 'g');
    assert.strictEqual((out.match(re) || []).length, 1, `${label} rendered once as header text`);
    assert.ok(header[0].includes(`title="${help.replace(/&/g, '&amp;').replace(/"/g, '&quot;').replace(/</g, '&lt;').replace(/>/g, '&gt;')}"`) || header[0].includes(help.slice(0, 40)), `${label} tooltip lives in the header`);
  }
  // Ratchet: no per-row eyebrow <span>label</span> inside metric cells.
  const eyebrows = out.match(/<div class="gov-pr-model-metric"[^>]*><span>[^<]+<\/span>/g) || [];
  assert.deepStrictEqual(eyebrows, [], 'metric cells carry plain values, no repeated labels');
  // Each data row carries the label only as data-label (for the narrow breakpoint).
  const perRow = (out.match(/data-label="1st pass"/g) || []).length;
  assert.strictEqual(perRow, data.buckets.length, 'data-label present on every data row');
});

test('unattributed rows are listed last, muted, never ranked', () => {
  const rows = lifted.rows(data);
  assert.strictEqual(rows[rows.length - 1].model, 'unknown');
  assert.strictEqual(rows[0].model, 'claude-opus-5.5');
  const out = lifted.render(data);
  const idxUnknown = out.indexOf('gov-pr-model-row unattributed');
  const idxAstra = out.indexOf('gpt-6-astra');
  assert.ok(idxUnknown > idxAstra, 'unattributed row rendered after ranked rows');
  assert.ok(out.includes('class="gov-pr-model-rank unattributed"'), 'unattributed chip instead of a rank');
  assert.ok(!/#\d+<\/span>unknown/.test(out), 'unknown never gets a rank number');
});

test('raw model ids and backends surface in the row tooltip and chips', () => {
  const out = lifted.render(data);
  assert.ok(out.includes('Raw model ids folded into this row:'), 'tooltip lists raw ids');
  assert.strictEqual((out.match(/<span class="gov-pr-model-backend">claude<\/span>/g) || []).length, 1);
  assert.ok(out.includes('<span class="gov-pr-model-backend">copilot</span>'), 'each backend a chip');
  assert.ok(out.includes('Wilson lower bound'), 'tooltip states the rank formula');
});

test('hive review cost surfaces in the row tooltip and a coverage note (#18717)', () => {
  const withCost = {
    ...data,
    hive_cost_coverage: { ready: true, window_hours: 336, unattributed_usd: 4, backend_unsupported_usd: null, disclaimer: 'Not a bill.' },
    buckets: data.buckets.map((b, i) => ({ ...b, hive_cost: i === 0 ? { usd: null, launches: 0, prs_with_cost: 0, usd_per_merged_pr: null } : { usd: 6, launches: 3, prs_with_cost: 2, usd_per_merged_pr: 1.5 } })),
  };
  const out = lifted.render(withCost);
  assert.ok(out.includes('Hive review cost: $6.00 est. over 2 PRs with launch records, 3 launches · $1.50 per merged PR'), 'cost in the row tooltip');
  assert.ok(out.includes('Hive review cost: — est.'), 'null cost renders as a dash');
  assert.ok(out.includes('class="gov-pr-model-sub gov-pr-model-sub-spaced gov-pr-models-hive-cost"'), 'coverage note rendered');
  assert.ok(!lifted.render(data).includes('Hive review cost'), 'nothing without hive_cost_coverage');
});

test('per-repository and weekly lines surface in the row tooltip when present (#18716)', () => {
  const withSlices = {
    ...data,
    buckets: data.buckets.map(b => b.model === 'claude-opus-5.5' ? {
      ...b,
      repos: [{ repo: 'org/alpha', prs: 22, merged: 22, first_pass_merge_rate: 0.95, avg_fix_attempts: 0.1 }],
      weeks: [{ week_start: '2026-11-09', prs: 22, merged: 22, first_pass_merge_rate: 0.95, avg_fix_attempts: 0.1 }],
    } : b),
  };
  const out = lifted.render(withSlices);
  assert.ok(out.includes('By repository:'), 'tooltip lists repositories');
  assert.ok(out.includes('org/alpha: 22 PRs (22 merged, first-pass 95%, avg fix 0.1)'), 'repo line rendered');
  assert.ok(out.includes('2026-11-09: 22 PRs (22 merged, first-pass 95%, avg fix 0.1)'), 'weekly line rendered');
  assert.strictEqual((out.match(/By repository:/g) || []).length, 2, 'only the bucket with repos gets the block (title + aria-label)');
  assert.ok(!lifted.render(data).includes('By repository:'), 'no slice block for buckets without repos/weeks');
});

test('split by effort renders one ranked row per (model, effort) with its own numbers (#21605)', () => {
  const effortEff = (rank, merged, firstPass, runs) => ({ rank, eligible: !!rank, merged_prs: merged, first_pass_merged: firstPass, first_pass_merge_rate: merged ? firstPass / merged : 0, runs, failure_rate: 0.25, verified_pr_run_rate: 0.5, nothing_to_ship_rate: 0.25 });
  const split = {
    window: '7d', total: 32, min_merged_prs: 5, min_runs: 3,
    buckets: [{
      ...bucket('claude-opus-5.5', 'claude', 32, 30, { rank: 1, score: 0.8, first_pass_merged: 27, first_pass_merge_rate: 0.9 }),
      efforts: [
        { effort: 'high', prs: 20, merged: 20, open: 0, closed_unmerged: 0, sample_prs: 20, first_pass_merged: 19, first_pass_merge_rate: 0.95, effectiveness: effortEff(1, 20, 19, 8) },
        { effort: 'medium', prs: 10, merged: 9, open: 0, closed_unmerged: 1, sample_prs: 9, first_pass_merged: 6, first_pass_merge_rate: 6 / 9, effectiveness: effortEff(2, 9, 6, 4) },
        { effort: 'unknown', prs: 2, merged: 1, open: 1, closed_unmerged: 0, sample_prs: 1, first_pass_merged: 1, first_pass_merge_rate: 1, effectiveness: effortEff(0, 1, 1, 0) },
      ],
    }],
  };
  try {
    lifted.split(true);
    const rows = lifted.rows(split);
    assert.deepStrictEqual(rows.map(r => r.effort), ['high', 'medium', 'unknown'], 'one row per effort, ranked first');
    const out = lifted.render(split);
    assert.strictEqual((out.match(/data-label="1st pass"/g) || []).length, 3, 'three data rows');
    assert.match(out, /<span class="gov-pr-model-rank">#1<\/span><b>claude-opus-5.5<\/b> <b[^>]*>\(high\)<\/b>/, 'high ranked #1 with bold effort');
    assert.match(out, /<span class="gov-pr-model-rank">#2<\/span><b>claude-opus-5.5<\/b> <b[^>]*>\(medium\)<\/b>/, 'medium ranked #2');
    assert.match(out, /<b[^>]*>\(unknown\)<\/b>/, 'absent effort shows as unknown');
    assert.ok(out.includes('<div class="gov-pr-model-metric" data-label="Merged">20</div><div class="gov-pr-model-metric" data-label="1st pass">95%</div>'), 'high row shows its own merged and first-pass');
    assert.ok(out.includes('<div class="gov-pr-model-metric" data-label="Merged">9</div><div class="gov-pr-model-metric" data-label="1st pass">67%</div>'), 'medium row shows its own merged and first-pass');
    assert.ok(out.includes('data-label="Runs">8</div>') && out.includes('data-label="Runs">\u2014</div>'), 'run count per row, dash when none');
    assert.ok(out.includes('rank requires 5 merged and 3 runs'), 'subtitle names the run minimum');
    assert.ok(out.includes('data-action="setGovernorPRModelsSplitEffort"') && out.includes('aria-pressed="true"'), 'split toggle rendered and pressed');
    assert.ok(!out.includes('data-action="toggleGovernorPRModelPRs"'), 'split rows carry no per-model PR list toggle');
  } finally {
    lifted.split(false);
  }
  assert.strictEqual(lifted.rows(split).length, 1, 'split off: one row per model');
});

// Minimum sample and grouping (#22320): the controls render in the tile, the
// runs-basis fallback is spelled out, and the hidden-row count names the
// threshold and basis the server applied.
test('minimum sample controls, fallback note and hidden-row count', () => {
  const out = lifted.render({ ...data, min_sample: 50, sample_basis: 'merged_prs', sample_fallback: true, hidden_rows: 4 });
  assert.ok(out.includes('data-change-action="setGovernorPRModelsMinSample"'), 'minimum sample selector rendered');
  for (const n of [5, 25, 50, 100, 200]) assert.ok(out.includes(`<option value="${n}"`), `preset ${n} offered`);
  assert.ok(out.includes('<option value="custom"'), 'custom value offered');
  assert.ok(out.includes('<option value="50" selected>'), 'server-applied threshold is the selected preset');
  assert.ok(out.includes('data-action="setGovernorPRModelsSampleBasis" data-arg0="runs"'), 'runs basis toggle rendered');
  assert.ok(out.includes('data-action="setGovernorPRModelsGroupBy" data-arg0="model_effort_config"'), 'split toggle rendered');
  assert.ok(out.includes('No runs means unmeasured, not ineffective.'), 'fallback to merged PRs is spelled out');
  assert.ok(out.includes('4 combinations hidden below 50 merged PRs'), 'hidden-row count names the applied threshold');
  assert.ok(out.includes('rank requires 50 merged'), 'subtitle uses the applied threshold');

  const plain = lifted.render(data);
  assert.ok(!plain.includes('gov-pr-models-sample-note'), 'no note without a fallback or hidden rows');
  assert.ok(plain.includes('<option value="5" selected>'), 'older servers: the selector shows min_merged_prs');
});
