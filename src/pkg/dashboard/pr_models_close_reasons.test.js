// "PRs by model" row tooltip splits closed-unmerged PRs by why they were
// closed (hivecommons/hive#18719): superseded, duplicate, other. A server
// that predates closed_unmerged_reasons, or a row with nothing closed,
// keeps the old line unchanged.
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
const lifted = new Function(src + '; return { render: data => { govPRModelsData = data; return renderGovernorPRModelsTile(); } };')();

const bucket = (model, closed, reasons) => ({
  model, backend: 'claude', backends: ['claude'], prs: 10, merged: 10 - closed, open: 0, closed_unmerged: closed,
  ...(reasons ? { closed_unmerged_reasons: reasons } : {}),
  rework: {}, effectiveness: {}, sources: [],
});

const render = b => lifted.render({ window: '7d', total: b.prs, min_merged_prs: 5, buckets: [b] });

test('row tooltip splits closed-unmerged PRs by close reason', () => {
  const out = render(bucket('claude-opus-5.5', 6, { superseded: 3, duplicate: 1, other: 2 }));
  assert.ok(out.includes('6 closed-unmerged (3 superseded · 1 duplicate · 2 other)'), 'split rendered after the closed-unmerged count');
});

test('no split when the server predates the field or nothing was closed', () => {
  const old = render(bucket('claude-opus-5.5', 2, null));
  assert.ok(old.includes('2 closed-unmerged\n'), 'old line kept');
  assert.ok(!old.includes('superseded'), 'no split without the field');
  const none = render(bucket('claude-opus-5.5', 0, { superseded: 0, duplicate: 0, other: 0 }));
  assert.ok(!none.includes('superseded'), 'no split when nothing was closed');
});

// #24969: PRs a replacement carried forward are "moved", not closed, so
// they are listed after the closed split even when nothing was closed.
test('row tooltip lists moved PRs apart from closed ones', () => {
  const out = render(bucket('claude-opus-5.5', 1, { superseded: 0, duplicate: 0, other: 1, moved: 2 }));
  assert.ok(out.includes('1 closed-unmerged (0 superseded · 0 duplicate · 1 other) · 2 moved into a replacement PR'), 'moved listed after the split');
  const none = render(bucket('claude-opus-5.5', 0, { superseded: 0, duplicate: 0, other: 0, moved: 1 }));
  assert.ok(none.includes('0 closed-unmerged · 1 moved into a replacement PR'), 'moved listed with nothing closed');
});
