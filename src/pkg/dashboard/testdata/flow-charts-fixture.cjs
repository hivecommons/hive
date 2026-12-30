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

const RECORD = 'The hive\'s record of every stage change.';
const STAGES = [['claimed', 'Claimed', 'source'], ['writing', 'Pull request being written', 'source'], ['fixing', 'Being fixed', 'waiting'], ['ci', 'CI, or waiting for a review', 'source'], ['reviewed', 'Reviewed', 'source'], ['person', 'Needs a person', 'waiting'], ['merge', 'Merge queue', 'good']];
const stage = (id, column) => { const s = STAGES.find(x => x[0] === id); return node(s[0], column, s[1], s[2]); };
const NEXT = [node('on', 1, 'Went on', 'good'), node('left', 1, 'Merged or closed', 'good'), node('back', 1, 'Came back', 'waiting'), node('still', 1, 'Still there', 'other')];

function stageTimeFixture() {
  const hours = { claimed: [96, 0, 14, 6], writing: [40, 4, 0, 8], fixing: [118.5, 9, 0, 31], ci: [231, 12, 104, 42.5], reviewed: [22, 3, 6, 0], person: [61, 14, 8, 77], merge: [0, 88, 19, 5] };
  return {
    id: 'stage-time', title: 'Where the time goes', unit: 'hour', units: 'hours', columns: ['Stage', 'What came next'], nodes: STAGES.map(s => stage(s[0], 0)).concat(NEXT),
    paths: Object.entries(hours).flatMap(([id, list]) => list.map((value, i) => ({ nodes: [`0:${id}`, NEXT[i].id], value }))).filter(p => p.value),
    headline: 'Most time went to "CI, or waiting for a review": 390 of 1019 hours, 38%. 214 stays, half of them shorter than 1 h.',
    caption: 'Every hour that a claimed issue or an open pull request spent at a stage between 22 Dec 2026 and 29 Dec 2026 (UTC), added up. Time an issue waits before somebody claims it is not here, and neither is an item that had not moved for 31 days before.', source: RECORD, coverage: [{ known: 268, total: 301, of: 'issues and pull requests', what: 'have their whole path on record' }], as_of: '2026-12-29T12:00:00Z',
  };
}
function returnsFixture() {
  const ways = [['ci', 'fixing', 44, 15, 6], ['reviewed', 'fixing', 12, 3, 1], ['reviewed', 'ci', 6, 2, 0], ['person', 'fixing', 5, 0, 0], ['merge', 'ci', 11, 8, 9], ['merge', 'fixing', 7, 2, 1]];
  const times = [node('first', 2, 'First time', 'other'), node('second', 2, 'Second time', 'other'), node('more', 2, 'Third time or later', 'lost')];
  return {
    id: 'returns', title: 'What came back', unit: 'return', units: 'returns', columns: ['Came back from', 'To', 'For the pull request'],
    nodes: ['ci', 'reviewed', 'person', 'merge'].map(id => stage(id, 0)).concat(['fixing', 'ci'].map(id => stage(id, 1)), times),
    paths: ways.flatMap(([from, to, ...n]) => n.map((value, i) => ({ nodes: [`0:${from}`, `1:${to}`, times[i].id], value }))).filter(p => p.value),
    headline: '85 of 236 pull requests came back at least once, 36%. Most often from "CI, or waiting for a review" to "Being fixed": 65 of 132 returns.',
    caption: 'Every move of a pull request to an earlier stage or into a fix between 22 Dec 2026 and 29 Dec 2026 (UTC). One pull request can come back several times. One that had not moved for 31 days before is not here.', source: RECORD, as_of: '2026-12-29T12:00:00Z',
    coverage: [{ known: 201, total: 236, of: 'pull requests', what: 'have their whole path on record' }],
    notes: ['Every stage change is kept since 24 Dec 2026, 08:00 UTC. From before that the hive has only the last 8 of each item that was still in the pipeline then, so the numbers are too low.'],
  };
}

const FAR = ['Open', 'Claimed', 'PR in progress', 'CI', 'Review', 'Merge queue'].map((label, i) => node(`stage-${i}`, 1, label, 'source'));
const BEFORE = [node('gave-up', 2, 'A worker gave up first', 'lost'), node('taken', 2, 'The hive took it over', 'waiting'), node('neither', 2, 'Neither', 'other')];
const WHY = [node('not-planned', 3, 'Not planned', 'lost'), node('duplicate', 3, 'Duplicate', 'lost'), node('replaced', 3, 'Replaced by something else', 'other'), node('unknown', 3, 'No reason on record', 'other')];
function exitsFixture() {
  const rows = [['issue', 0, 2, 0, 21], ['issue', 0, 2, 1, 26], ['issue', 1, 0, 0, 7], ['issue', 2, 0, 2, 4], ['issue', 2, 2, 2, 5], ['pr', 2, 0, 3, 5], ['pr', 3, 2, 2, 12], ['pr', 3, 1, 2, 6], ['pr', 4, 2, 3, 9], ['pr', 4, 1, 1, 2], ['pr', 5, 2, 1, 3]];
  const total = rows.reduce((n, r) => n + r[4], 0), closed = 412, known = rows.filter(r => r[3] !== 3).reduce((n, r) => n + r[4], 0), gave = rows.filter(r => r[2] === 0).reduce((n, r) => n + r[4], 0);
  return {
    id: 'exits', title: 'How work ended without a merge', unit: 'item', units: 'items', columns: ['What', 'Got as far as', 'Before that', 'Why it ended'],
    nodes: [node('issue', 0, 'Issues', 'source'), node('pr', 0, 'Pull requests', 'source'), ...FAR, ...BEFORE, ...WHY],
    paths: rows.map(([kind, far, before, why, value]) => ({ nodes: [`0:${kind}`, FAR[far].id, BEFORE[before].id, WHY[why].id], value })),
    headline: `${total} of ${closed} issues and pull requests that closed ended without a merge, ${Math.round(total / closed * 100)}%. Most often: duplicate, 31. A worker had given up on ${gave} of them.`,
    caption: 'Issues and pull requests that closed between 22 Dec 2026 and 29 Dec 2026 (UTC) without a merge, each counted once. An issue closed as done without a pull request is not here.',
    source: 'GitHub\'s reason for each closed issue, the labels and links of pull requests, and the hive\'s records of worker runs and stage changes.', as_of: '2026-12-29T12:00:00Z',
    coverage: [{ known, total, what: 'have a reason on record' }],
  };
}

function peopleFixture() {
  const stood = [...['Open', 'Claimed', 'CI', 'Review', 'Merge queue'].map((label, i) => node(`stage-${i}`, 0, label, 'source')), node('person', 0, 'Needs a person', 'waiting'), node('unknown', 0, 'Stage not on record', 'other')];
  const did = [node('merged', 1, 'Merged it', 'good'), node('approved', 1, 'Approved it', 'good'), node('safe', 1, 'Cleared a security alert', 'good'), node('directed', 1, 'Gave a direction', 'source'), node('hive', 1, 'Let the hive decide', 'source'), node('moved', 1, 'Handed the work over', 'waiting'), node('held', 1, 'Held or released it', 'waiting'), node('closed', 1, 'Closed it', 'lost')];
  const now = [node('merged', 2, 'Merged', 'good'), node('open', 2, 'Still open', 'waiting'), node('closed', 2, 'Closed, no merge on record', 'lost')];
  const rows = [[4, 0, 0, 38], [3, 0, 0, 12], [6, 0, 0, 9], [5, 1, 0, 17], [5, 1, 1, 5], [5, 2, 0, 4], [5, 3, 0, 9], [5, 3, 1, 6], [0, 3, 1, 4], [5, 4, 0, 21], [5, 4, 1, 8], [0, 4, 2, 7], [1, 5, 0, 6], [2, 5, 0, 5], [0, 6, 1, 5], [3, 6, 0, 3], [0, 7, 2, 6], [5, 7, 2, 4]];
  const total = rows.reduce((n, r) => n + r[3], 0);
  return {
    id: 'people', title: 'When a person had to step in', unit: 'action', units: 'actions', columns: ['Where it stood', 'What the person did', 'Where it is now'], nodes: [...stood, ...did, ...now],
    paths: rows.map(([a, b, c, value]) => ({ nodes: [stood[a].id, did[b].id, now[c].id], value })),
    headline: `People stepped in ${total} times, on 143 issues and pull requests. Most often they merged it: 59.`,
    caption: 'Every action of a person on an issue or pull request between 22 Dec 2026 and 29 Dec 2026 (UTC), from this dashboard or by merging on GitHub. Reviews and comments on GitHub are not here. The hive does not keep what it had asked, so a security question and a simple choice cannot be told apart.',
    source: 'The dashboard\'s record of actions, and the hive\'s list of merged pull requests.', as_of: '2026-12-29T12:00:00Z', coverage: [{ known: total - 9, total, what: 'have the stage on record' }],
  };
}

// As Buzzsaw's GET /v1/measure becomes it (flow_chart_ci.go).
function minutesFixture() {
  const jobs = [['Tests', 'go test (example shards)', 2140, 610], ['Tests', 'race', 820, 205], ['Tests', 'node test', 190, 22], ['Images', 'build (linux/amd64)', 960, 340], ['Images', 'build (linux/arm64)', 1310, 0], ['Lint', 'lint', 240, 18], ['Lint', 'a job with a name that is much too long to draw', 60, 0], ['Security', 'code scan', 410, 96]];
  const names = [...new Set(jobs.map(j => j[0]))], total = jobs.reduce((n, j) => n + j[2] + j[3], 0), lost = jobs.reduce((n, j) => n + j[3], 0);
  return {
    id: 'buzzsaw-ci-minutes', fixed: true, title: 'Where the CI minutes go', unit: 'minute', units: 'minutes', columns: ['Workflow', 'Job', 'What came of it'],
    nodes: [...names.map(n => node(n, 0, n, 'source')), ...jobs.map(j => node(`${j[0]}/${j[1]}`, 1, j[1], 'source')), node('done', 2, 'Ran to the end', 'good'), node('cancelled', 2, 'Cancelled', 'lost')],
    paths: jobs.flatMap(([w, j, done, cancelled]) => [[done, 'done'], [cancelled, 'cancelled']].filter(p => p[0]).map(([value, end]) => ({ nodes: [`0:${w}`, `1:${w}/${j}`, `2:${end}`], value }))),
    headline: `${total} CI minutes in 24 hours, of which ${lost} went to jobs that were cancelled, ${Math.round(lost / total * 100)}%.`,
    caption: 'Runner minutes of CI jobs on the pull requests of example-org/app (branch main) between 28 Dec 2026, 12:00 and 29 Dec 2026, 12:00 (UTC).', source: 'Buzzsaw\'s measurement of the workflow runs on GitHub.', as_of: '2026-12-29T12:00:00Z',
    notes: ['12 of 940 runs are estimated: Buzzsaw timed each of them as one job, because reading all jobs would have cost too many GitHub requests.'],
  };
}

module.exports = { flowChartsFixture: () => ({ charts: [modelsFixture(), stageTimeFixture(), returnsFixture(), exitsFixture(), peopleFixture(), minutesFixture()] }), minutesFixture, peopleFixture, exitsFixture, modelsFixture, stageTimeFixture, returnsFixture };
