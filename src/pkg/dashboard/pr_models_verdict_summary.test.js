// PRs by model verdict summary (#22628): the card's default view groups
// model + setup rows as Good / Mixed / Poor / Not enough data, shows each
// row's plain-words reason, renders only the columns the server lists, and
// opens the detailed analysis on a row click.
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
  'const window = { location: { search: "" } };',
  'let govPRModelsWindow = "7d";',
  'const escapeHtml = s => String(s).replace(/[&<>"\']/g, c => ({"&":"&amp;","<":"&lt;",">":"&gt;",\'"\':"&quot;","\'":"&#39;"}[c]));',
  'const formatFixTime = m => m + "m";',
  'const govPRModelsData = null, govPRModelsColumnSort = {}, govPRModelsFailures = "model", govPRModelsSort = "effectiveness", govPRModelsEffortSource = "all", govPRModelsRankOrder = "raw";',
  'const governorPRModelsDataCurrent = () => false, isSectionCollapsed = () => false;',
  'const governorPRModelsSplitEffortButton = () => "", governorPRModelsAppliedSample = () => ({}), governorPRModelsHiveCostNote = () => "", dashboardSectionHelpMark = () => "", settingHelpMark = (page, anchor) => `[mark ${page}#${anchor}]`, DASHBOARD_HELP_CLICK_LINE = "";',
  pick(/    \/\/ PRs by model verdict summary \(#22628\)[\s\S]*?function governorPRModelsSummaryCounts\(\) \{[\s\S]*?\n    \}\n/, 'verdict summary'),
  pick(/    function renderGovernorPRModelsTile\(\) \{[\s\S]*?\n    \}\n/, 'PRs by model card'),
].join('\n');
const lifted = new Function(src + '; return { set: d => { govPRModelsSummaryData = d; }, html: governorPRModelsSummaryHtml, card: renderGovernorPRModelsTile, counts: governorPRModelsSummaryCounts, detailed: () => govPRModelsDetailed, columns: GOV_PR_MODEL_SUMMARY_COLUMNS, escapeHtml };')();

const summary = {
  window: '7d', view: 'summary', baseline: 0.151, baseline_first_pass: 0.68, baseline_interval: [0.12, 0.18], min_merged_prs: 5, total: 20,
  columns: ['merged_prs', 'merge_rate', 'first_pass_rate'],
  counts: { good: 1, mixed: 0, poor: 1, not_enough_data: 1 },
  rows: [
    { model: 'opus', setup: 'prewalk + advisor', verdict: 'good', reason: 'Merged 69% of its PRs, 63% on the first try', merged_prs: 12, merge_rate: 0.69, first_pass_rate: 0.63 },
    { model: 'luna', setup: 'solo', verdict: 'poor', reason: 'Merged 27% of its PRs; 48% of runs shipped nothing', merged_prs: 6, merge_rate: 0.27, first_pass_rate: 0.2 },
    { model: 'tiny', setup: 'advisor', verdict: 'not_enough_data', reason: 'Only 2 merged PRs so far; needs 5 to be judged', merged_prs: 2, merge_rate: 1, first_pass_rate: 1 },
  ],
};

test('summary is the default view and groups rows best first', () => {
  assert.strictEqual(lifted.detailed(), false);
  lifted.set(summary);
  const out = lifted.html();
  const good = out.indexOf('Good · 1');
  const poor = out.indexOf('Poor · 1');
  const insufficient = out.indexOf('Not enough data · 1');
  assert.ok(good >= 0 && poor > good && insufficient > poor, 'groups out of order');
  assert.ok(!out.includes('Mixed ·'), 'empty group rendered');
  assert.match(out, /Merged 27% of its PRs; 48% of runs shipped nothing/);
  assert.match(out, /prewalk \+ advisor/);
  assert.match(out, /data-action="openGovernorPRModelDetail" data-arg0="opus"/);
  assert.strictEqual(lifted.counts(), '1 good · 1 poor · 1 not enough data');
});

test('the PRs by model header shows the pooled baseline with a short tooltip and a help mark', () => {
  const rule = 'Compare with this hive’s baseline for the row’s repos.';
  lifted.set({ ...summary, baseline_scope: 'repo', rule });
  const out = lifted.card();
  const [header, body] = out.split('<div class="section-body');
  assert.match(header, /PRS BY MODEL/);
  assert.ok(header.includes('>Baseline: first pass 68% · effectiveness 0.151 (comparisons per repo)</span>[mark model-rankings#the-baseline-line]'));
  assert.ok(!header.includes(lifted.escapeHtml(rule)), 'the full verdict rule is not a tooltip');
  assert.match(body, /gov-pr-verdict-group/);
  assert.doesNotMatch(body, /Baseline:/);
});

test('the header says the pooled baseline is unavailable with a zero lower bound', () => {
  lifted.set({ ...summary, baseline_interval: [0, 0.18] });
  const [header] = lifted.card().split('<div class="section-body');
  assert.match(header, /Baseline: unavailable/);
  assert.doesNotMatch(header, /effectiveness 0|first pass 68%/);
});

function assertColumnHelp(columns, labels) {
  lifted.set({ ...summary, columns });
  const out = lifted.html();
  const [header] = out.split('<div class="gov-pr-verdict-group');
  assert.doesNotMatch(header, /aria-hidden="true"/);
  const headings = [...header.matchAll(/<div role="group" aria-label="([^"]+)" tabindex="0" title="([^"]+)">([^<]+)<\/div>/g)];
  assert.deepStrictEqual(headings.map(m => m[3]), labels);

  const expectedHelp = columns.map(c => lifted.columns[c].help);
  assert.ok(expectedHelp.every(help => help.trim()), 'empty column help');
  const escapedHelp = expectedHelp.map(lifted.escapeHtml);
  assert.deepStrictEqual(headings.map(m => m[1]), labels);
  assert.deepStrictEqual(headings.map(m => m[2]), escapedHelp);

  const cells = [...out.matchAll(/<div data-label="([^"]+)"[^>]* title="([^"]+)">/g)];
  assert.deepStrictEqual(cells.map(m => m[1]), summary.rows.flatMap(() => labels));
  cells.forEach((cell, i) => assert.ok(cell[2].endsWith(escapedHelp[i % labels.length])));
}

test('all metric headers and cells show the column help', () => {
  assertColumnHelp(
    ['first_pass_rate', 'merged_prs', 'merge_rate', 'time_to_merge', 'cost_per_merged_pr'],
    ['First pass', 'Merged PRs', 'Merge rate', 'Time to merge', 'Cost / merged PR'],
  );
});

test('only server-listed columns and their help render, in server order', () => {
  assertColumnHelp(['time_to_merge', 'merged_prs'], ['Time to merge', 'Merged PRs']);
});

test('a summary for another window is not shown', () => {
  lifted.set({ ...summary, window: '30d' });
  assert.match(lifted.html(), /Loading verdicts/);
});

test('effort is bold beside the model, with default provenance and explicit unknowns', () => {
  lifted.set({ ...summary, rows: [
    { ...summary.rows[0], effort: 'medium', effort_label: 'medium · default', inferred_runs: 1 },
    { ...summary.rows[1], effort: 'default', effort_label: 'default (unverified)' },
    { ...summary.rows[2], model: '<tiny>', effort: '<high>' },
    { ...summary.rows[2], model: 'missing' },
  ] });
  const out = lifted.html();
  assert.match(out, /<b>opus \(medium · default\)<\/b>/);
  assert.match(out, /<b>luna \(default \(unverified\)\)<\/b>/);
  assert.match(out, /<b>&lt;tiny&gt; \(&lt;high&gt;\)<\/b>/);
  assert.match(out, /<b>missing \(unknown\)<\/b>/);
});

// #22804: two run configurations of one model and setup (different backends,
// or different executor efforts) used to share the visible label
// "model setup". Each row now shows its run configuration, so both rows read
// differently without hovering. Same fixture as
// TestContributeOperationsEffectiveVerdictsDistinguishConfigurations.
test('rows with the same model and setup show their distinct configurations', () => {
  const rows = [
    { model: 'claude-sonnet-5.5', heading: 'claude-sonnet-5.5 (default (unverified)) · copilot', effort: 'default', effort_label: 'default (unverified)', setup: 'legacy / unknown', config_id: 'legacy-aaaa', configuration: 'legacy | copilot | executor: claude-sonnet-5.5 | prewalk: unknown | advisor: unknown', verdict: 'mixed', reason: 'r1', merged_prs: 6 },
    { model: 'claude-sonnet-5.5', heading: 'claude-sonnet-5.5 (unknown) · claude', effort: 'unknown', effort_label: 'unknown', model_spellings: ['claude-sonnet-5-5', 'claude-sonnet-5.5'], setup: 'legacy / unknown', config_id: 'legacy-bbbb', configuration: 'legacy | claude | executor: claude-sonnet-5.5 | prewalk: unknown | advisor: unknown', verdict: 'mixed', reason: 'r2', merged_prs: 6 },
    { model: 'claude-opus-5.5', heading: 'claude-opus-5.5 (unknown) · omp', effort: 'unknown', effort_label: 'unknown', setup: 'unknown', config_id: 'rc1-cccc', configuration: 'omp | executor: claude-opus-5.5 | prewalk: off | advisor: unknown', verdict: 'mixed', reason: 'r3', merged_prs: 6 },
    { model: 'claude-opus-5.5', heading: 'claude-opus-5.5 (medium · default) · omp', effort: 'medium', effort_label: 'medium · default', inferred_runs: 1, setup: 'unknown', config_id: 'rc1-dddd', configuration: 'omp | executor: claude-opus-5.5 (medium) | prewalk: off | advisor: unknown', verdict: 'mixed', reason: 'r4', merged_prs: 6 },
    { model: 'tiny', setup: 'unknown', verdict: 'not_enough_data', reason: 'r5', merged_prs: 1 },
  ];
  lifted.set({ ...summary, columns: ['merged_prs'], counts: { mixed: 4, not_enough_data: 1 }, rows });
  const out = lifted.html();
  const visible = [...out.matchAll(/<div class="gov-pr-model-sub gov-pr-verdict-config">([^<]*)<\/div>/g)].map(m => m[1]);
  assert.deepStrictEqual(visible, [
    'legacy | copilot | executor: claude-sonnet-5.5 | prewalk: unknown | advisor: unknown',
    'legacy | claude | executor: claude-sonnet-5.5 | prewalk: unknown | advisor: unknown',
    'omp | executor: claude-opus-5.5 | prewalk: off | advisor: unknown',
    'omp | executor: claude-opus-5.5 (medium) | prewalk: off | advisor: unknown',
    'configuration unknown',
  ]);
  assert.match(out, /Mixed · 4/);
  // #23154/#23109: the heading carries the effort label and CLI, and the
  // merged spellings stay in the tooltip rather than splitting the row.
  assert.match(out, /<b>claude-sonnet-5\.5 \(unknown\) · claude<\/b>/);
  assert.match(out, /<b>claude-opus-5\.5 \(medium · default\) · omp<\/b>/);
  assert.match(out, /<b>tiny \(unknown\)<\/b>/);
  assert.match(out, /seen as: claude-sonnet-5-5, claude-sonnet-5\.5/);
});

test('contributor comparison lists each contributor\'s models side by side (#24043)', () => {
  lifted.set({ ...summary, baseline_scope: 'repo', contributor_comparison: [
    { contributor: 'contributor 1', prs: 36, models: [
      { model: 'opus', merged_prs: 30, decided_prs: 30, merge_rate: 1, first_pass_rate: 0.97 },
      { model: 'luna', merged_prs: 6, decided_prs: 6, merge_rate: 1, first_pass_rate: 0.33 },
    ] },
  ] });
  const out = lifted.html();
  assert.match(out, /Same contributor, different models · 1/);
  assert.match(out, /<b>contributor 1<\/b> \(36 PRs\) — opus: 97% first pass, merged 30 of 30 · luna: 33% first pass, merged 6 of 6/);
  lifted.set(summary);
  assert.ok(!lifted.html().includes('Same contributor'), 'comparison rendered without data');
});

// #24297: one row per model; its harnesses, efforts and setups are listed
// under the row, unranked, and a single-setup row shows no breakdown.
test('a model row lists its setups unranked under it', () => {
  lifted.set({ ...summary, rows: [
    { ...summary.rows[0], model: 'claude-opus-5.5', heading: 'claude-opus-5.5', setup: '3 setups', breakdown: [
      { heading: 'claude-opus-5.5 (unknown) · claude', setup: 'unknown', prs: 196, merged_prs: 150, decided_prs: 180, merge_rate: 150 / 180 },
      { heading: 'claude-opus-5.5 (medium) · omp', setup: 'roles not reported', prs: 31, merged_prs: 20, decided_prs: 25, merge_rate: 0.8 },
      { heading: '<b>x</b>', setup: 'solo', prs: 1, merged_prs: 0, decided_prs: 0 },
    ] },
    { ...summary.rows[1], breakdown: [{ heading: 'luna · copilot', setup: 'solo', prs: 9 }] },
  ] });
  const out = lifted.html();
  assert.match(out, /Setups · 3/);
  assert.match(out, /claude-opus-5\.5 \(unknown\) · claude · unknown — 196 PRs, merged 150 of 180 \(83%\)/);
  assert.match(out, /&lt;b&gt;x&lt;\/b&gt; · solo — 1 PRs, merged 0 of 0 \(—\)/);
  assert.ok(!out.includes('luna · copilot'), 'single-setup row rendered a breakdown');
  assert.strictEqual((out.match(/<details class="gov-pr-verdict-breakdown"[^>]*>/g) || []).length, 1);
});

function metricCells(model) {
  const row = lifted.html().split(`data-arg0="${model}"`)[1]?.split('</button>')[0] || '';
  return [...row.matchAll(/<div data-label="([^"]+)"([^>]*)>(.*?)<\/div>/g)];
}

test('low samples mute rate and time figures with a readable explanation', () => {
  const metrics = { first_pass_rate: 1, merge_rate: 1, median_time_to_merge_minutes: 40 };
  lifted.set({
    ...summary,
    min_merged_prs: 10,
    columns: [...summary.columns, 'time_to_merge', 'cost_per_merged_pr'],
    rows: [
      { ...metrics, model: 'small', verdict: 'not_enough_data', merged_prs: 5 },
      { ...metrics, model: 'minimum', verdict: 'mixed', merged_prs: 10 },
    ],
  });

  const lowSampleTip = 'Only 5 merged PRs. These numbers move a lot until 10.';
  const low = metricCells('small');
  const muted = low.filter(m => m[2].includes('gov-pr-verdict-low-sample'));
  assert.deepStrictEqual(muted.map(m => m[1]), ['First pass', 'Merge rate', 'Time to merge']);
  muted.forEach(m => assert.ok(m[2].includes(`title="${lowSampleTip} `)));
  assert.ok(lifted.html().includes(`class="gov-pr-verdict-sr-only">${lowSampleTip}</span>`));

  const normal = metricCells('minimum');
  assert.ok(normal.every(m => !m[2].includes('gov-pr-verdict-low-sample')));
  assert.deepStrictEqual(normal.filter(m => m[2].includes('gov-pr-verdict-secondary')).map(m => m[1]), ['Merge rate', 'Time to merge']);
  assert.strictEqual(low.find(m => m[1] === 'Cost / merged PR')[3], '—');
});

test('First pass describes each row’s own range in its tooltip and accessible text', () => {
  const rows = [
    { model: 'above', first_pass_rate: 0.8, baseline_first_pass_interval: [0.628, 0.713] },
    { model: 'below', first_pass_rate: 0.63, baseline_first_pass_interval: [0.656, 0.744] },
    { model: 'within', first_pass_rate: 0.67, baseline_first_pass_interval: [0.628, 0.713] },
    { model: 'upper-bound', first_pass_rate: 0.713, baseline_first_pass_interval: [0.628, 0.713] },
    { model: 'missing', first_pass_rate: 0.6 },
    { model: 'no-rate', first_pass_rate: null, baseline_first_pass_interval: [0.7, 0.9] },
  ].map(r => ({ verdict: 'mixed', merged_prs: 20, ...r }));
  lifted.set({
    ...summary,
    baseline_interval: [0, 0], baseline_first_pass_interval: [0.8, 1],
    rows,
  });
  const firstPass = model => metricCells(model).find(m => m[1] === 'First pass');
  const comparisons = [
    ['above', '80%', '63–71%', 'above', '↑'],
    ['below', '63%', '66–74%', 'below', '↓'],
    ['within', '67%', '63–71%', 'within', ''],
    ['upper-bound', '71%', '63–71%', 'within', ''],
  ];
  for (const [model, value, range, direction, arrow] of comparisons) {
    const [, , attrs, inner] = firstPass(model);
    const comparison = `This row’s repos: ${range}, so ${direction} the first-pass baseline.`;
    assert.ok(attrs.includes(`${value} first pass. ${comparison}`), model);
    assert.ok(inner.startsWith(value), model);
    assert.ok(inner.includes(`class="gov-pr-verdict-sr-only"> ${comparison}</span>`), model);
    assert.strictEqual(inner.match(/class="gov-pr-verdict-marker" aria-hidden="true">([↑↓])<\/span>/)?.[1] || '', arrow, model);
  }
  for (const [model, value] of [['missing', '60%'], ['no-rate', '—']]) {
    const [, , attrs, inner] = firstPass(model);
    assert.doesNotMatch(attrs, /baseline/i);
    assert.strictEqual(inner, value);
  }
});

test('First pass leads the rendered numeric columns when present', () => {
  lifted.set({ ...summary, columns: ['merge_rate', 'merged_prs', 'first_pass_rate'] });
  const [header] = lifted.html().split('<div class="gov-pr-verdict-group');
  assert.match(header, /First pass[\s\S]*Merge rate[\s\S]*Merged PRs/);
  assert.deepStrictEqual(metricCells('opus').map(m => m[1]), ['First pass', 'Merge rate', 'Merged PRs']);
});

test('each row says why it got its verdict, before the numbers summary, in its tooltip and accessible text (#24950)', () => {
  const whys = [
    ['good', { code: 'good', text: 'Clearly better than this hive\'s baseline for its repos: even its lowest likely score beats the baseline\'s lowest.', data: 'lowest likely score 0.52 above baseline lowest 0.41 for its repos · 5 contributors · 40 merged PRs' }],
    ['mixed', { code: 'mixed_overlap', text: 'Not clearly better or worse than the baseline yet: its likely range overlaps the baseline\'s. More PRs narrow the range.', data: 'score 0.24–0.71 vs baseline 0.41–0.69 for its repos · 52 merged PRs' }],
    ['mixed', { code: 'mixed_concentrated', would_be_good: true, text: 'Cannot be Good: most of its PRs come from one person, so this mostly measures that person. Its numbers alone would be Good.', data: '82% of PRs from 1 of 2 contributors · lowest likely score 0.52 above baseline lowest 0.41 for its repos · 52 merged PRs' }],
    ['poor', { code: 'poor', text: 'Clearly worse than this hive\'s baseline for its repos: even its highest likely score is below the baseline\'s lowest.', data: 'highest likely score 0.35 below baseline lowest 0.41 for its repos · 30 merged PRs' }],
    ['not_enough_data', { code: 'not_enough_data', text: 'Not judged yet: 4 merged PRs of the 10 needed.', data: '4 of 10 merged PRs' }],
    ['mixed', { code: 'baseline_unavailable', text: 'Not judged against a baseline: the hive\'s baseline is unavailable this window.', data: 'score 0.00–0.31 · baseline low bound 0 for this hive · 12 merged PRs' }],
  ];
  const rows = whys.map(([verdict, why], i) => ({ model: `m${i}`, setup: 'solo', verdict, reason: `numbers of m${i}`, merged_prs: 12, verdict_why: why }));
  lifted.set({ ...summary, rows });
  const out = lifted.html();
  whys.forEach(([verdict, why], i) => {
    const button = out.match(new RegExp(`<button[^>]*data-arg0="m${i}" title="([^"]*)">([\\s\\S]*?)</button>`));
    assert.ok(button, `row m${i}`);
    const label = { good: 'Good', mixed: 'Mixed', poor: 'Poor', not_enough_data: 'Not enough data' }[verdict];
    assert.ok(button[1].includes(lifted.escapeHtml(`\n${why.text}\n${why.data}\n${label}: numbers of m${i}`)), `${why.code} tooltip: ${button[1]}`);
    assert.ok(button[2].includes(`<div class="gov-pr-model-sub gov-pr-verdict-reason"><span class="gov-pr-verdict-sr-only">${lifted.escapeHtml(`${why.text} ${why.data}`)} </span>numbers of m${i}</div>`), `${why.code} accessible text`);
  });
});

test('a row without verdict_why keeps the old tooltip', () => {
  lifted.set(summary);
  const out = lifted.html();
  assert.match(out, /title="opus \(unknown\) · prewalk \+ advisor\n\nGood: Merged 69% of its PRs/);
  assert.doesNotMatch(out, /gov-pr-verdict-reason"><span/);
});
