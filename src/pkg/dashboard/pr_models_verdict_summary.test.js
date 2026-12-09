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
  pick(/    \/\/ PRs by model verdict summary \(#22628\)[\s\S]*?function governorPRModelsSummaryCounts\(\) \{[\s\S]*?\n    \}\n/, 'verdict summary'),
].join('\n');
const lifted = new Function(src + '; return { set: d => { govPRModelsSummaryData = d; }, html: governorPRModelsSummaryHtml, counts: governorPRModelsSummaryCounts, detailed: () => govPRModelsDetailed };')();

const summary = {
  window: '7d', view: 'summary', baseline: 0.42, baseline_first_pass: 0.6, min_merged_prs: 5, total: 20,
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

test('columns with no data in the window are hidden', () => {
  lifted.set(summary);
  const out = lifted.html();
  assert.match(out, /Merge rate/);
  assert.ok(!out.includes('Time to merge'), 'time to merge column shown without data');
  assert.ok(!out.includes('Cost / merged PR'), 'cost column shown without data');
});

test('a summary for another window is not shown', () => {
  lifted.set({ ...summary, window: '30d' });
  assert.match(lifted.html(), /Loading verdicts/);
});
