// Synthetic GET /api/work-flow and /api/work-flow/items answers for the "Where
// the work went" chart (hivecommons/hive#28087): tests and screenshots only.
// They are counted from made-up issues, so any selection adds up.
'use strict';

const AS_OF = Date.parse('2026-12-29T12:00:00Z');
const HOUR = 3600000, DAY = 24 * HOUR;
const REPOS = ['example-org/app', 'example-org/docs', 'example-org/site'];
const SOURCES = [
  ['role:guide', 'Guide', 14], ['role:quality', 'Quality', 12], ['role:operations', 'Operations', 9], ['maintainers', 'Maintainers', 9],
  ['role:strategist', 'Strategist', 7], ['hive:selfreport', 'Hive self-reports', 5], ['role:telemetry', 'Telemetry', 4], ['outside', 'Outside contributors', 4],
];
// key, label, group, how many a week, stage
const OUTCOMES = [
  ['merged', 'Merged', 'good', 31, 6], ['closed-done', 'Closed as done, no merge on record', 'other', 3, 0], ['in-flight', 'Still in flight', 'other', 10, 2],
  ['in-review', 'Held in review', 'waiting', 5, 4], ['red-ci', 'Stuck on red CI', 'waiting', 4, 3], ['waiting-security', 'Needs a person: security', 'waiting', 1, 4],
  ['waiting-untrusted-author', 'Needs a person: untrusted author', 'waiting', 1, 5], ['waiting-person', 'Needs a person: other', 'waiting', 2, 0],
  ['superseded', 'Superseded', 'lost', 0, 0], ['closed-duplicate', 'Closed as duplicate', 'lost', 4, 0], ['closed-not-planned', 'Closed as not planned', 'lost', 3, 1],
];
const STAGES = ['Open', 'Claimed', 'PR in progress', 'CI', 'Review', 'Merge queue', 'Merged'];
const OPEN = new Set(['in-flight', 'in-review', 'red-ci', 'waiting-security', 'waiting-untrusted-author', 'waiting-person']);
const WEEK = 64, WEEKS = 9;

const cycle = (rows, at) => rows.flatMap(r => Array(r[at]).fill(r));
const sources = cycle(SOURCES, 2), outcomes = cycle(OUTCOMES, 3);
// One made-up issue every 2.6 hours, mixed with a stride so that every source
// meets every outcome.
const ISSUES = Array.from({ length: WEEK * WEEKS }, (_, i) => {
  const s = sources[(i * 27) % WEEK], o = outcomes[(i * 11) % WEEK], opened = AS_OF - Math.round((i % WEEK + 0.5) * 7 * DAY / WEEK) - Math.floor(i / WEEK) * 7 * DAY;
  const merged = o[0] === 'merged';
  return { repo: REPOS[i % 7 < 4 ? 0 : i % 7 < 6 ? 1 : 2], number: 2000 - i, title: `Example title ${2000 - i}`, source: s, outcome: o, stage: o[4], opened,
    closed: OPEN.has(o[0]) ? 0 : Math.min(AS_OF - 1, opened + (merged ? 3 + i % 9 : 20) * HOUR) };
});

const median = list => { const s = [...list].sort((a, b) => a - b), m = s.length >> 1; return s.length ? (s.length % 2 ? s[m] : (s[m - 1] + s[m]) / 2) : undefined; };
const example = it => ({ repo: it.repo, number: it.number, title: it.title, url: `https://github.com/${it.repo}/issues/${it.number}` });

function select(q) {
  const from = q.from ? Date.parse(q.from) : AS_OF - (q.hours || 24) * HOUR, to = q.from ? Date.parse(q.to) + DAY : AS_OF;
  const inRepos = it => !q.repos || !q.repos.length || q.repos.includes(it.repo);
  return { from, to, items: ISSUES.filter(it => it.opened >= from && it.opened < to && inRepos(it)), before: ISSUES.filter(it => it.opened >= from - (to - from) && it.opened < from && inRepos(it)) };
}
function stagesOf(items) {
  return STAGES.map((label, i) => {
    const here = items.filter(it => it.stage === i && it.outcome[0] !== 'merged'), waiting = here.filter(it => !it.closed), closed = here.filter(it => it.closed);
    return { label, entered: items.filter(it => it.stage >= i).length, waiting: waiting.length, closed: closed.length, waiting_examples: waiting.slice(0, 5).map(example), closed_examples: closed.slice(0, 5).map(example) };
  });
}

function workFlowFixture(q = { hours: 168 }) {
  const { from, to, items, before } = select(q), iso = ms => new Date(ms).toISOString();
  const band = (row, list, was) => ({ key: row[0], label: row[1], definition: `${row[1]}: what it counts.`, count: list.length, examples: list.slice(0, 5).map(example),
    median_h: median(list.map(it => ((it.closed || AS_OF) - it.opened) / HOUR)), ...(q.compare && was ? { previous: was.length } : {}) });
  const flows = {}, source_stages = {};
  for (const it of items) { const f = flows[it.source[0]] = flows[it.source[0]] || {}; f[it.outcome[0]] = (f[it.outcome[0]] || 0) + 1; }
  for (const key of Object.keys(flows)) source_stages[key] = stagesOf(items.filter(it => it.source[0] === key));
  const early = q.record && Date.parse(q.record) > from;
  return {
    hours: q.from ? 0 : q.hours || 24, custom: !!q.from, windows: [24, 168, 720], repos: q.repos || [], watched: REPOS, ready: true, complete: !early, notes: q.notes || [],
    asked_from: iso(from), asked_to: iso(to), from: early ? q.record : iso(from), to: iso(Math.min(to, AS_OF)), as_of: iso(AS_OF), total: items.length,
    sources: SOURCES.map(s => band(s, items.filter(it => it.source === s), before.filter(it => it.source === s))).filter(b => b.count).sort((a, b) => b.count - a.count),
    outcomes: OUTCOMES.map(o => ({ ...band(o, items.filter(it => it.outcome === o), OPEN.has(o[0]) ? null : before.filter((it, i) => it.outcome === o && i % 4)), group: o[2] })),
    stages: stagesOf(items), flows, source_stages,
    ...(q.compare ? { previous: { from: iso(from - (to - from)), to: iso(from), known: true, outcomes: true, total: before.length, open: before.length - before.filter((it, i) => it.closed && i % 4).length } } : {}),
  };
}
function workFlowItemsFixture(q, band, source) {
  const [kind, a, b] = band.split(':'), key = band.slice(kind.length + 1);
  const items = select(q).items.filter(it => (!source || it.source[0] === source) &&
    (kind === 'all' || (kind === 'source' ? it.source[0] === key : kind === 'outcome' ? it.outcome[0] === key : it.stage === Number(a) && it.outcome[0] !== 'merged' && !it.closed === (b === 'waiting'))));
  return { total: items.length, items: items.slice(0, 200).map(it => ({ ...example(it), opened_at: new Date(it.opened).toISOString(), ...(it.closed ? { closed_at: new Date(it.closed).toISOString() } : {}), source: it.source[1], outcome: it.outcome[1], stage: STAGES[it.stage] })) };
}

module.exports = { workFlowFixture, workFlowItemsFixture };
