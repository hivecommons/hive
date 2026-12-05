'use strict';

const { test } = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');

const indexHtml = fs.readFileSync(path.join(__dirname, '..', '..', 'src', 'pkg', 'dashboard', 'static', 'index.html'), 'utf8');

test('Governor PRs by model renders effectiveness controls and columns', () => {
  for (const expected of [
    "govPRModelsSort = 'effectiveness'",
    'setGovernorPRModelsSort',
    'governorPRModelRows(data)',
    'data-action="setGovernorPRModelsSort"',
    'PR runs',
    'No ship',
    'nothing-to-ship',
    'rank requires',
  ]) {
    assert.match(indexHtml, new RegExp(expected.replace(/[.*+?^${}()|[\]\\]/g, '\\$&')));
  }
});

test('Governor PRs by model shows unmeasured run columns as a dash and discloses coverage (#18713)', () => {
  for (const expected of [
    "const measured = Number(eff.runs || 0) > 0;",
    "measured ? pct(v) : '—'",
    'pr_runs: runPct(eff.verified_pr_run_rate)',
    'fail: runPct(eff.failure_rate)',
    'no_ship: runPct(eff.nothing_to_ship_rate)',
    'no runs recorded, not a measured 0%',
    'cov.closed_prs_partial',
    'cov.runs_partial',
    'first_pass_merge_rate_ci',
  ]) {
    assert.ok(indexHtml.includes(expected), `index.html missing ${expected}`);
  }
});

// Extracts `function name(` / `async function name(` from index.html by brace matching.
function extractFunction(name) {
  const re = new RegExp(`(?:async )?function ${name}\\(`);
  const m = re.exec(indexHtml);
  assert.ok(m, `index.html does not define ${name}()`);
  const open = indexHtml.indexOf('{', m.index + m[0].length);
  let depth = 0;
  for (let i = open; i < indexHtml.length; i++) {
    if (indexHtml[i] === '{') depth++;
    else if (indexHtml[i] === '}' && --depth === 0) return indexHtml.slice(m.index, i + 1);
  }
  assert.fail(`unbalanced braces in ${name}()`);
}

test('Opening a model row requests model=… and lists its PRs with GitHub links (#18722)', async () => {
  const vm = require('node:vm');
  const fetchURLs = [];
  const sandbox = {
    fetchURLs,
    renders: 0,
    escapeHtml: s => String(s).replace(/&/g, '&amp;').replace(/</g, '&lt;').replace(/>/g, '&gt;').replace(/"/g, '&quot;'),
    fetch: async url => {
      fetchURLs.push(url);
      return {
        ok: true,
        json: async () => ({
          prs: [
            { repo: 'org/a', number: 2, title: 'reworked <b>', url: 'https://github.com/org/a/pull/2', outcome: 'merged', review_rounds: 2, fix_attempts: 1, agent: 'fixer', backend: 'pi' },
            { repo: 'org/b', number: 4, url: 'https://github.com/org/b/pull/4', outcome: 'closed_unmerged', review_rounds: 1, fix_attempts: 2, first_pass: false },
          ],
          prs_truncated: true,
        }),
      };
    },
  };
  sandbox.window = sandbox;
  vm.createContext(sandbox);
  const src = [
    "let govPRModelsWindow = '30d';",
    "let govPRModelPRsOpen = '';",
    'const govPRModelPRsCache = {};',
    'const govPRModelPRsLoading = {};',
    'function renderGovernorFromLastStatus() { renders++; }',
    ...['normalizeGovernorPRModelsWindowName', 'governorPRModelPRsKey', 'loadGovernorPRModelPRs', 'toggleGovernorPRModelPRs', 'governorPRModelPRsToggleHtml', 'governorPRModelPRListHtml'].map(extractFunction),
    'this.api = { toggleGovernorPRModelPRs, governorPRModelPRsToggleHtml, governorPRModelPRListHtml, state: () => govPRModelPRsOpen };',
  ].join('\n');
  vm.runInContext(src, sandbox);
  const api = sandbox.api;

  assert.match(api.governorPRModelPRsToggleHtml('claude-opus-5.5'), /data-action="toggleGovernorPRModelPRs" data-arg0="claude-opus-5\.5"/);
  assert.match(api.governorPRModelPRsToggleHtml('claude-opus-5.5'), /aria-expanded="false"/);
  assert.equal(api.governorPRModelPRListHtml('claude-opus-5.5'), '', 'a closed row renders no list');

  await api.toggleGovernorPRModelPRs('claude-opus-5.5');
  assert.deepEqual(fetchURLs, ['/api/governor/pr-models?window=30d&model=claude-opus-5.5']);
  assert.equal(api.state(), 'claude-opus-5.5');
  assert.match(api.governorPRModelPRsToggleHtml('claude-opus-5.5'), /aria-expanded="true"/);
  const html = api.governorPRModelPRListHtml('claude-opus-5.5');
  assert.match(html, /<a href="https:\/\/github\.com\/org\/a\/pull\/2" target="_blank" rel="noopener">org\/a#2<\/a>/);
  assert.match(html, /<a href="https:\/\/github\.com\/org\/b\/pull\/4" target="_blank" rel="noopener">org\/b#4<\/a>/);
  assert.match(html, /reworked &lt;b&gt;/, 'titles are escaped');
  assert.match(html, /closed-unmerged/);
  assert.match(html, /Showing the first 2 PRs/, 'a truncated list says so');
  assert.equal(api.governorPRModelPRListHtml('gpt-6.1-sol'), '', 'other rows stay closed');

  // Reopening the same model in the same window uses the cache.
  await api.toggleGovernorPRModelPRs('claude-opus-5.5');
  assert.equal(api.state(), '');
  await api.toggleGovernorPRModelPRs('claude-opus-5.5');
  assert.equal(fetchURLs.length, 1, 'cached per window and model');
});

test('Governor PRs by model tooltip lists per-backend rework and the effort split (#18715)', () => {
  for (const expected of [
    'const sliceRework = s =>',
    'first pass ${s.first_pass_merged || 0}/${s.sample_prs || 0}',
    '${s.closed_unmerged || 0} closed-unmerged',
    'avg fix attempts ${(s.avg_fix_attempts || 0).toFixed(1)}',
    "${src.backend || 'unknown'}: ${sliceRework(src)}",
    "(b.efforts || []).map(e => `effort ${e.effort || 'unknown'}: ${sliceRework(e)}`)",
    "'\\n\\nBy effort:\\n' + effortBreakdown",
  ]) {
    assert.ok(indexHtml.includes(expected), `index.html missing ${expected}`);
  }
});

test('Governor PRs by model tooltip lists repos and weekly trend when present (#18716)', () => {
  const vm = require('node:vm');
  const ctx = {};
  vm.createContext(ctx);
  vm.runInContext(extractFunction('governorPRModelSliceDetail') + '\nthis.detail = governorPRModelSliceDetail;', ctx);
  const detail = ctx.detail;

  const text = detail({
    repos: [
      { repo: 'org/alpha', prs: 3, merged: 2, first_pass_merge_rate: 0.5, avg_fix_attempts: 0.5 },
      { repo: 'org/beta', prs: 1, merged: 0 },
    ],
    weeks: [
      { week_start: '2026-09-14', prs: 1, merged: 1, first_pass_merge_rate: 1, avg_fix_attempts: 0 },
      { week_start: '2026-09-21', prs: 2, merged: 2, first_pass_merge_rate: 0.5, avg_fix_attempts: 0.5 },
    ],
  });
  assert.match(text, /^By repository:\n/);
  assert.ok(text.includes('org/alpha: 3 PRs (2 merged, first-pass 50%, avg fix 0.5)'), text);
  assert.ok(text.includes('org/beta: 1 PRs (0 merged)'), text);
  assert.ok(text.includes('Weekly trend'), text);
  assert.ok(text.indexOf('2026-09-14: 1 PRs (1 merged, first-pass 100%, avg fix 0.0)') < text.indexOf('2026-09-21: 2 PRs'), text);

  // 7d buckets carry repos but no weeks.
  const sevenDay = detail({ repos: [{ repo: 'org/alpha', prs: 1, merged: 1, first_pass_merge_rate: 1 }] });
  assert.ok(sevenDay.includes('By repository:'), sevenDay);
  assert.ok(!sevenDay.includes('Weekly trend'), sevenDay);

  // Buckets without either (older servers) add nothing to the tooltip.
  assert.equal(detail({}), '');
  assert.equal(detail({ repos: [], weeks: [] }), '');

  assert.ok(indexHtml.includes("${sliceDetail ? '\\n\\n' + sliceDetail : ''}"), 'tooltip appends the slice detail');
});

function reworkHarness(stored = {}) {
  const vm = require('node:vm');
  const columns = /const GOV_PR_REWORK_COLUMNS = \[[\s\S]*?\n    \];/.exec(indexHtml);
  assert.ok(columns, 'index.html does not define GOV_PR_REWORK_COLUMNS');
  const sandbox = {
    escapeHtml: s => String(s),
    formatFixTime: m => (m > 0 ? `${m}m` : '—'),
    renderGovernorFromLastStatus: () => {},
    localStorage: { getItem: k => stored[k] ?? null, setItem: (k, v) => { stored[k] = v; } },
  };
  sandbox.window = sandbox;
  vm.createContext(sandbox);
  vm.runInContext([
    columns[0],
    'let govPRModelsSplitEffort = false;',
    ...['loadGovernorPRModelReworkSort', 'setGovernorPRModelReworkSort', 'governorPRModelReworkValues', 'governorPRModelReworkUnranked', 'governorPRModelReworkRows', 'governorPRModelReworkHeadHtml', 'governorPRModelReworkTableHtml', 'governorPRModelEffortRows', 'governorPRModelUnattributed'].map(extractFunction),
    'let govPRModelReworkSort = loadGovernorPRModelReworkSort();',
    'this.api = { sort: setGovernorPRModelReworkSort, rows: governorPRModelReworkRows, table: governorPRModelReworkTableHtml, split: on => { govPRModelsSplitEffort = on; } };',
  ].join('\n'), sandbox);
  return sandbox.api;
}

const reworkBucket = (model, sample, avg, worst) => ({
  model,
  backend: 'claude',
  rework: { sample_prs: sample, avg_fix_attempts: avg, worst_fix_attempts: worst, median_time_to_merge_minutes: sample ? 10 : 0 },
});
const reworkData = {
  buckets: [
    reworkBucket('b-mid', 4, 0.5, 1),
    reworkBucket('z-empty', 0, 0, 0),
    reworkBucket('a-high', 3, 2, 4),
    reworkBucket('c-mid-worse', 5, 0.5, 3),
    reworkBucket('d-low', 2, 0.1, 1),
  ],
};
const order = api => Array.from(api.rows(reworkData), b => b.model);

test('PRs by model rework table sorts by fix attempts and reverses, sample 0 last (#21608)', () => {
  const stored = {};
  const api = reworkHarness(stored);
  assert.deepEqual(order(api), ['b-mid', 'z-empty', 'a-high', 'c-mid-worse', 'd-low'], 'server order until a header is clicked');
  api.sort('fix_attempts');
  assert.deepEqual(order(api), ['a-high', 'c-mid-worse', 'b-mid', 'd-low', 'z-empty']);
  api.sort('fix_attempts');
  assert.deepEqual(order(api), ['d-low', 'b-mid', 'c-mid-worse', 'a-high', 'z-empty']);
  api.sort('model');
  assert.deepEqual(order(api), ['a-high', 'b-mid', 'c-mid-worse', 'd-low', 'z-empty']);
  api.sort('model');
  assert.deepEqual(order(api), ['d-low', 'c-mid-worse', 'b-mid', 'a-high', 'z-empty']);
  assert.deepEqual(order(reworkHarness(stored)), order(api), 'the choice is remembered');
});

test('PRs by model rework table headers are buttons and sample 0 shows a dash (#21608)', () => {
  const api = reworkHarness();
  const html = api.table(reworkData);
  for (const key of ['model', 'first_pass', 'review_rounds', 'fix_attempts', 'follow_up_commits', 'median_merge', 'sample']) {
    assert.ok(html.includes(`data-action="setGovernorPRModelReworkSort" data-arg0="${key}"`), key);
  }
  assert.match(html, /keeps its own sort/);
  const empty = /<tr>\s*<td>z-empty[\s\S]*?<\/tr>/.exec(html)[0];
  assert.equal((empty.match(/<td>—<\/td>/g) || []).length, 5, empty);
  assert.ok(!empty.includes('0%'), empty);
  assert.match(empty, /<td>0<\/td>/, 'sample still reads 0');
});

test('Split by effort gives each (model, effort) pair its own row, rank and numbers, remembered per viewer (#21605)', () => {
  const vm = require('node:vm');
  const stored = {};
  const ctx = {
    renders: 0,
    localStorage: { getItem: k => (k in stored ? stored[k] : null), setItem: (k, v) => { stored[k] = String(v); } },
  };
  ctx.window = ctx;
  vm.createContext(ctx);
  vm.runInContext([
    "let govPRModelsSort = 'effectiveness';",
    'function renderGovernorFromLastStatus() { renders++; }',
    'let govPRModelsSplitEffort = loadGovernorPRModelsSplitEffort();',
    ...['loadGovernorPRModelsSplitEffort', 'setGovernorPRModelsSplitEffort', 'governorPRModelEffortRows', 'governorPRModelUnattributed', 'governorPRModelRows'].map(extractFunction),
    'this.api = { toggle: setGovernorPRModelsSplitEffort, rows: governorPRModelRows, on: () => govPRModelsSplitEffort };',
  ].join('\n'), ctx);
  const api = ctx.api;
  const data = {
    buckets: [{
      model: 'claude-opus-5.5', backend: 'claude', prs: 40, merged: 36, effectiveness: { rank: 1 },
      efforts: [
        { effort: 'medium', prs: 29, merged: 26, sample_prs: 26, first_pass_merged: 25, first_pass_merge_rate: 25 / 26, effectiveness: { rank: 2, merged_prs: 26 } },
        { effort: 'high', prs: 11, merged: 10, sample_prs: 10, first_pass_merged: 10, first_pass_merge_rate: 1, effectiveness: { rank: 1, merged_prs: 10 } },
      ],
    }],
  };

  assert.equal(api.on(), false, 'off by default');
  assert.equal(api.rows(data).length, 1, 'one row per model while off');

  api.toggle();
  assert.equal(api.on(), true);
  assert.equal(stored['hive-gov-pr-models-split-effort'], '1', 'choice is remembered');
  assert.equal(ctx.renders, 1, 'toggling re-renders the card');
  const rows = api.rows(data);
  assert.equal(rows.length, 2, 'two efforts render two rows');
  assert.deepEqual(rows.map(r => r.effort), ['high', 'medium'], 'rows ordered by their own rank');
  assert.equal(rows[0].merged, 10);
  assert.equal(rows[0].rework.first_pass_merge_rate, 1);
  assert.equal(rows[1].merged, 26);
  assert.equal(rows[1].rework.first_pass_merged, 25);

  api.toggle();
  assert.equal(stored['hive-gov-pr-models-split-effort'], '0');
});

test('PRs by model rework table follows split by effort and the minimum sample rule of the model rows (#21616)', () => {
  const api = reworkHarness();
  const eff = (rank, extra = {}) => ({ rank, eligible: !!rank, ...extra });
  const data = {
    min_merged_prs: 5,
    min_runs: 3,
    buckets: [
      {
        model: 'claude-opus-5.5', backend: 'claude', effectiveness: eff(1),
        rework: { sample_prs: 13, avg_fix_attempts: 0.5, worst_fix_attempts: 3 },
        efforts: [
          { effort: 'high', prs: 10, merged: 10, sample_prs: 10, avg_fix_attempts: 0.2, effectiveness: eff(1),
            rework: { sample_prs: 10, avg_fix_attempts: 0.2, worst_fix_attempts: 1, avg_follow_up_commits: 0.4, median_time_to_merge_minutes: 30 } },
          { effort: 'medium', prs: 3, merged: 3, sample_prs: 3, avg_fix_attempts: 1.5, effectiveness: eff(0),
            rework: { sample_prs: 3, avg_fix_attempts: 1.5, worst_fix_attempts: 3, median_time_to_merge_minutes: 90 } },
          { effort: 'unknown', prs: 1, merged: 0, sample_prs: 0, effectiveness: eff(0) },
        ],
      },
      { model: 'gpt-6.1-terra', backend: 'omp', effectiveness: eff(0), rework: { sample_prs: 4, avg_fix_attempts: 2, worst_fix_attempts: 4 } },
      { model: 'minimax-m3.1', backend: 'pi', effectiveness: eff(2), rework: { sample_prs: 9, avg_fix_attempts: 1, worst_fix_attempts: 2 } },
    ],
  };
  const keys = () => Array.from(api.rows(data), r => `${r.model}${r.effort ? '@' + r.effort : ''}`);

  // Split off: one row per model; the unranked gpt row sorts after ranked rows
  // although its fix attempts are the highest.
  api.sort('fix_attempts');
  assert.deepEqual(keys(), ['minimax-m3.1', 'claude-opus-5.5', 'gpt-6.1-terra']);
  api.sort('fix_attempts');
  assert.deepEqual(keys(), ['claude-opus-5.5', 'minimax-m3.1', 'gpt-6.1-terra'], 'unranked rows stay after ranked rows in either direction');

  // Split on: the same toggle as the model rows gives one row per (model, effort).
  api.split(true);
  try {
    assert.deepEqual(keys(), ['claude-opus-5.5@high', 'minimax-m3.1', 'claude-opus-5.5@medium', 'gpt-6.1-terra', 'claude-opus-5.5@unknown']);
    const high = api.rows(data).find(r => r.effort === 'high');
    assert.equal(high.rework.worst_fix_attempts, 1, 'effort row uses its own worst value');
    assert.equal(high.rework.median_time_to_merge_minutes, 30, 'effort row uses its own median merge');

    const html = api.table(data);
    assert.match(html, /Rework by model and effort/);
    assert.match(html, /keeps its own sort/);
    assert.match(html, /fewer than 5 merged PRs or 3 runs/);
    const row = name => new RegExp(`<tr[^>]*>\\s*<td>claude-opus-5\\.5<span class="gov-pr-model-effort"[^>]*>${name}</span>[\\s\\S]*?</tr>`).exec(html)?.[0] || '';
    const highRow = row('high'), mediumRow = row('medium');
    assert.ok(highRow.startsWith('<tr>'), highRow);
    assert.ok(!highRow.includes('low sample'), 'ranked pair is not marked');
    assert.match(highRow, /<td>0\.2 \/ 1<\/td>/, 'fix attempts average / worst for the pair');
    assert.match(highRow, /<td>30m<\/td>/, 'median merge for the pair');
    assert.ok(mediumRow.startsWith('<tr class="gov-pr-model-rework-unranked">'), mediumRow);
    assert.match(mediumRow, />low sample<\/span>/, 'pair under the minimum is marked');
    assert.match(mediumRow, /<td>1\.5 \/ 3<\/td>/);
  } finally {
    api.split(false);
  }
});
