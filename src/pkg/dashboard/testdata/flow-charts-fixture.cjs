// Synthetic GET /api/flow-charts answers (hivecommons/hive#28355): tests and
// screenshots only. Names and numbers are made up.
'use strict';

const node = (id, column, label, tone, definition) => ({ id: `${column}:${id}`, column, label, tone, definition: definition || `${label}: what it counts.` });
const MODEL_NODES = [
  node('scanner', 0, 'Scanner', 'source'), node('worker', 0, 'Workers, role not named', 'source'), node('quality', 0, 'Quality', 'source'), node('guide', 0, 'Guide', 'source'), node('outside', 0, 'People, outside the queue', 'source'),
  node('a', 1, 'example-large-2', 'source'), node('b', 1, 'example-medium-3', 'source'), node('c', 1, 'example-open-1.5', 'source'), node('unknown', 1, 'Model not known', 'other'),
  node('none', 2, 'No rework', 'good'), node('some', 2, 'Reworked', 'waiting'), node('unknown', 2, 'Rework not measured', 'other'),
  node('merged', 3, 'Merged', 'good'), node('open', 3, 'Still open', 'waiting'), node('replaced', 3, 'Replaced by another', 'other'), node('reverted', 3, 'Merged, then reverted', 'lost'), node('closed', 3, 'Closed without a merge', 'lost'),
];
// who, model, how many, how many of those per ten were merged first time
const WORK = [['scanner', 'a', 60, 7], ['scanner', 'b', 40, 5], ['scanner', 'c', 30, 4], ['worker', 'c', 44, 6], ['worker', 'unknown', 12, 5], ['quality', 'a', 16, 8], ['guide', 'b', 14, 7], ['outside', 'unknown', 52, 6]];

function modelsFixture() {
  const paths = WORK.flatMap(([who, model, n, first]) => {
    const none = Math.round(n * first / 10), some = Math.floor(n * 0.2), rest = n - none - some;
    const open = Math.min(rest, 1), replaced = Math.min(rest - open, 2), closed = rest - open - replaced;
    return [['none', 'merged', none], ['some', 'merged', some - 1], ['some', 'reverted', 1], ['unknown', 'open', open], ['none', 'replaced', replaced], ['some', 'closed', closed]]
      .filter(p => p[2] > 0).map(([rework, now, value]) => ({ nodes: [`0:${who}`, `1:${model}`, `2:${rework}`, `3:${now}`], value }));
  });
  const sum = has => paths.filter(p => has(p.nodes)).reduce((n, p) => n + p.value, 0), total = sum(() => true), merged = sum(n => n[3] === '3:merged');
  return {
    id: 'models', title: 'Which model did the work, and what became of it', unit: 'pull request', units: 'pull requests', columns: ['Who', 'Model', 'Rework', 'Now'], nodes: MODEL_NODES, paths,
    headline: `${merged} of ${total} pull requests have merged, ${Math.round(merged / total * 100)}%. ${sum(n => n[3] === '3:merged' && n[2] === '2:none')} of them needed no rework.`,
    caption: 'Pull requests opened between 22 Dec 2026 and 29 Dec 2026 (UTC) by the hive\'s agents, by workers and by registered contributors, each counted once.',
    source: 'The hive\'s own record of who wrote each pull request, which falls back to the signature in its text, and of its reviews and commits.',
    coverage: [{ known: sum(n => n[1] !== '1:unknown'), total, what: 'have a known model' }, { known: sum(n => !['0:worker', '0:outside'].includes(n[0])), total, what: 'name an agent role' }],
    as_of: '2026-12-29T12:00:00Z',
  };
}

module.exports = { flowChartsFixture: () => ({ charts: [modelsFixture()] }), modelsFixture };
