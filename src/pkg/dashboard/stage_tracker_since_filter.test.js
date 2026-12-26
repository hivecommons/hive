// Hive activity monitor "Since" filter (hivecommons/hive): the filter used to
// silently read stage_since (time in the CURRENT stage) while the control read
// as "opened since", so old work that had just moved vanished and the same
// item dropped in and out as the stage label was rewritten. The control now
// names its basis: bare windows read the item's age (created_at, the default),
// `stage-` windows read time in the current stage (stage_since). A row with no
// readable timestamp for the chosen basis is excluded.
// The functions are lifted straight out of index.html so this runs against the
// shipped source.
// Run: node --test src/pkg/dashboard/stage_tracker_since_filter.test.js
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const html = fs.readFileSync(path.join(__dirname, 'static', 'index.html'), 'utf8');
const constLine = name => {
  const m = html.match(new RegExp('^\\s*const ' + name + ' = .*$', 'm'));
  assert.ok(m, name + ' not found');
  return m[0];
};
const fnSrc = name => {
  const start = html.indexOf('function ' + name + '(');
  assert.ok(start >= 0, name + ' not found');
  let depth = 0;
  for (let i = html.indexOf('{', start); i < html.length; i++) {
    if (html[i] === '{') depth++;
    else if (html[i] === '}' && --depth === 0) return html.slice(start, i + 1);
  }
  throw new Error('unbalanced ' + name);
};
const src = [
  constLine('STAGE_TRACKER_MS_PER_HOUR'), constLine('STAGE_TRACKER_AGE_MS'),
  constLine('STAGE_TRACKER_PAGE_SIZES'), constLine('STAGE_TRACKER_DEFAULT_PAGE_SIZE'),
  constLine('STAGE_TRACKER_SORTS'), constLine('STAGE_TRACKER_ACTED_FILTERS'),
  fnSrc('stageTrackerDefaultFilter'), fnSrc('stageTrackerNormalizeFilter'),
  fnSrc('stageTrackerWaitSince'), fnSrc('stageTrackerAgeMs'), fnSrc('stageTrackerMatches'),
  constLine('STAGE_TRACKER_SIMPLE_MARKERS'), constLine('STAGE_TRACKER_SIMPLE_DECISION_WORD'), constLine('STAGE_TRACKER_SIMPLE_DATE_CHARS'),
  html.match(/const STAGE_TRACKER_SIMPLE_COLUMNS = \[[\s\S]*?\];/)[0],
  fnSrc('stageTrackerSimpleState'), fnSrc('stageTrackerSimpleSubject'), fnSrc('stageTrackerSimpleAge'),
  fnSrc('stageTrackerRowStage'), fnSrc('stageTrackerLabelsOn'), fnSrc('stageTrackerRowSet'),
  fnSrc('stageTrackerIsReviewNote'), fnSrc('stageTrackerIsStandingMeta'),
  fnSrc('stageTrackerVisible'), fnSrc('stageTrackerCountsText'),
  fnSrc('stageTrackerRowBreakdown'),
].join('\n');
const api = new Function(src + '\nreturn { STAGE_TRACKER_AGE_MS, STAGE_TRACKER_MS_PER_HOUR, stageTrackerDefaultFilter, stageTrackerNormalizeFilter, stageTrackerAgeMs, stageTrackerVisible, stageTrackerCountsText };')();
const F = over => Object.assign(api.stageTrackerDefaultFilter(), over);

const now = Date.parse('2026-12-21T12:00:00Z');
const ago = ms => new Date(now - ms).toISOString();
const H = api.STAGE_TRACKER_MS_PER_HOUR;
const D = 24 * H;
const items = [
  // #1 opened long ago, but entered its current stage 10m ago.
  { kind: 'issue', repo: 'a/b', number: 1, title: 'Old login bug', stage: 10, created_at: ago(3 * D), stage_since: ago(10 * 60 * 1000), author: 'alice', author_kind: 'human', labels: [], modifiers: [] },
  // #2 opened 10m ago, but has sat in its current stage for 3 days.
  { kind: 'issue', repo: 'a/b', number: 2, title: 'Fresh scanner', stage: 10, created_at: ago(10 * 60 * 1000), stage_since: ago(3 * D), author: 'bob', author_kind: 'clanker', labels: [], modifiers: [] },
  // #3 no timestamps at all.
  { kind: 'issue', repo: 'a/b', number: 3, title: 'No timestamp', stage: 10, author: 'carol', author_kind: 'human', labels: [], modifiers: [] },
  // #4 no stage yet: item age is known, stage age is not.
  { kind: 'pr', repo: 'a/b', number: 4, title: 'Docs sweep', stage: 50, created_at: ago(45 * 60 * 1000), author: 'dave', author_kind: 'human', labels: [], modifiers: [] },
  // #5 old on both clocks, in a stage whose dwell is a day.
  { kind: 'pr', repo: 'a/c', number: 5, title: 'Long running', stage: 50, created_at: ago(8 * D), stage_since: ago(8 * D), author: 'erin', author_kind: 'hive', labels: [], modifiers: [] },
  // #6 inside a day on both clocks.
  { kind: 'issue', repo: 'a/b', number: 6, title: 'Slow triage', stage: 10, created_at: ago(20 * H), stage_since: ago(20 * H), author: 'frank', author_kind: 'human', labels: [], modifiers: [] },
  // #7 stalled: stale regardless of either clock.
  { kind: 'issue', repo: 'a/b', number: 7, title: 'Stalled work', stage: 10, created_at: ago(2 * H), stage_since: ago(2 * H), author: 'gina', author_kind: 'human', labels: [], modifiers: ['stalled'] },
];
const ctx = { nowMs: now, stages: [{ number: 10, dwell_seconds: 7 * 86400 }, { number: 50, dwell_seconds: 86400 }] };
const nums = over => api.stageTrackerVisible(items, F(over), ctx).map(it => it.number);

test('the Since thresholds are named millisecond constants', () => {
  assert.strictEqual(api.STAGE_TRACKER_AGE_MS['1h'], 60 * 60 * 1000);
  assert.strictEqual(api.STAGE_TRACKER_AGE_MS['1d'], 24 * 60 * 60 * 1000);
  assert.strictEqual(api.STAGE_TRACKER_AGE_MS['1w'], 7 * 24 * 60 * 60 * 1000);
  assert.strictEqual(api.STAGE_TRACKER_AGE_MS['stage-1h'], 60 * 60 * 1000);
  assert.strictEqual(api.STAGE_TRACKER_AGE_MS['stage-1d'], 24 * 60 * 60 * 1000);
});

test('the bare window reads the item age (created_at), the default basis', () => {
  assert.deepStrictEqual(nums({ age: '1h' }), [1, 5, 6, 7], '#1 opened 3d ago even though it moved 10m ago');
  assert.deepStrictEqual(nums({ age: '1d' }), [1, 5], '#6 opened 20h ago and #7 2h ago');
  assert.deepStrictEqual(nums({ age: '1w' }), [5], '#5 opened 8d ago');
});

test('a stage- window reads time in the current stage (stage_since)', () => {
  assert.deepStrictEqual(nums({ age: 'stage-1h' }), [2, 5, 6, 7], '#1 entered its stage 10m ago');
  assert.deepStrictEqual(nums({ age: 'stage-1d' }), [2, 5], '#6 is only 20h into its stage');
});

test('the two bases disagree on the same items, which was the bug', () => {
  assert.ok(nums({ age: '1h' }).includes(1), 'old item that just moved is visible on the item-age basis');
  assert.ok(!nums({ age: 'stage-1h' }).includes(1), 'and hidden on the in-stage basis');
  assert.ok(!nums({ age: '1h' }).includes(2), 'fresh item long in stage is hidden on the item-age basis');
  assert.ok(nums({ age: 'stage-1h' }).includes(2), 'and visible on the in-stage basis');
});

test('the bare window reads the age the row shows: the PR\'s first commit, also on its issue\'s row', () => {
  const pr = { kind: 'pr', repo: 'a/b', number: 21, created_at: ago(2 * H), first_commit_at: ago(3 * D), nested_under: 20 };
  const issue = { kind: 'issue', repo: 'a/b', number: 20, created_at: ago(9 * D), simple: { stage: 'CI', pr: 21 } };
  const shown = over => api.stageTrackerVisible([issue, pr], F(over), Object.assign({ items: [issue, pr] }, ctx)).map(it => it.number);
  assert.deepStrictEqual(shown({ age: '1d', kind: 'pr' }), [21], 'opened 2h ago, first commit 3 days ago');
  assert.deepStrictEqual(shown({ age: '1d' }), [20]);
  assert.deepStrictEqual(shown({ age: '1w' }), [], 'the row shows 3 days, not the issue\'s 9');
});

test('missing timestamps are excluded on the basis that lacks them', () => {
  assert.strictEqual(nums({ age: '1h' }).indexOf(3), -1, '#3 has no created_at');
  assert.strictEqual(nums({ age: 'stage-1h' }).indexOf(3), -1, '#3 has no stage_since either');
  assert.strictEqual(nums({ age: 'stage-1h' }).indexOf(4), -1, '#4 has no stage_since');
  assert.deepStrictEqual(nums({}), [1, 2, 3, 4, 5, 6, 7], 'Any age keeps them all');
});

test('Past the stage dwell is unchanged', () => {
  assert.deepStrictEqual(nums({ age: 'stale' }), [5, 7], '#5 is past its stage dwell and #7 is stalled');
});

test('an "Opened in the last" window keeps what was opened inside it', () => {
  assert.deepStrictEqual(nums({ age: 'new-1h' }), [2, 4], '#2 opened 10m ago and #4 45m ago');
  assert.deepStrictEqual(nums({ age: 'new-1d' }), [2, 4, 6, 7], '#6 opened 20h ago and #7 2h ago');
  assert.deepStrictEqual(nums({ age: 'new-1w' }), [1, 2, 4, 6, 7], '#5 opened 8d ago and #3 has no created_at');
  const pr = { kind: 'pr', repo: 'a/b', number: 21, created_at: ago(2 * H), first_commit_at: ago(3 * D), nested_under: 20 };
  const issue = { kind: 'issue', repo: 'a/b', number: 20, created_at: ago(9 * D), simple: { stage: 'CI', pr: 21 } };
  const shown = over => api.stageTrackerVisible([issue, pr], F(over), Object.assign({ items: [issue, pr] }, ctx)).map(it => it.number);
  assert.deepStrictEqual(shown({ age: 'new-1d' }), [20], 'a pull request opened 2h ago brings its old issue\'s row in');
  assert.deepStrictEqual(shown({ age: 'new-1h' }), []);
});

test('Since composes with kind, repo, search and author filters', () => {
  assert.deepStrictEqual(nums({ age: '1h', kind: 'pr' }), [5], 'kind applies with the window');
  assert.deepStrictEqual(nums({ age: '1h', repo: 'a/b' }), [1, 6, 7]);
  assert.deepStrictEqual(nums({ age: '1h', q: 'log' }), [1], 'search matches the title');
  assert.deepStrictEqual(nums({ age: '1h', author: 'human' }), [1, 6, 7]);
  assert.deepStrictEqual(nums({ age: 'stage-1h', kind: 'issue' }), [2, 6, 7], 'an item must pass every filter');
});

test('a Since choice says what it filtered out, like every other filter', () => {
  const rows = api.stageTrackerVisible(items, F({ age: '1h' }), ctx);
  const counts = api.stageTrackerCountsText({ total: rows.length, from: 1, to: rows.length }, items.length, 0, { issues: 5, prs: 2 });
  assert.strictEqual(rows.length, 4);
  assert.strictEqual(counts.badge, items.length, 'the badge is every row, whatever the filters say');
  assert.strictEqual(counts.showing, 'showing 1–4 of 4 (3 filtered out)');
});
