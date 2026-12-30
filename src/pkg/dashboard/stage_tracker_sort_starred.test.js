// Starred rows first in the Activity Monitor, on the shipped code.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const source = name => fs.readFileSync(path.join(__dirname, 'static-src/js', name + '.js'), 'utf8');
const fn = (file, name) => {
  const found = source(file).match(new RegExp('(?:async )?function ' + name + '\\([^\\n]*\\) \\{[^\\n]*\\}\\s*(?:\\n|$)')) || source(file).match(new RegExp('function ' + name + '\\([^\\n]*\\) \\{[\\s\\S]*?\\n    \\}'));
  assert.ok(found, name);
  return found[0];
};
const REPO = 'acme/api';

function load(globals) {
  const ctx = vm.createContext(Object.assign({
    Date, Map, Set, JSON, console,
    localStorage: { getItem: () => null, setItem() {} }, document: { querySelectorAll: () => [], getElementById: () => null },
    STAGE_TRACKER_TERMINAL: 110, STAGE_TRACKER_GROUP_KEY_PREFIX: 'group:',
    stageTrackerItemKey: it => it.repo + '/' + it.kind + '#' + it.number,
    stageTrackerNormalizeFilter: f => f,
    stageTrackerAdoptOrphanPRs: items => items, stageTrackerLinkedPROpen: () => true,
    stageTrackerLinkedSorted: it => (it.linked_prs || []).filter(lp => !lp.drawn_under || lp.drawn_under === it.number), stageTrackerLinkedPRItem: (it, lp) => Object.assign({ kind: 'pr', repo: it.repo }, lp),
    stageTrackerLinkedRiding: it => (it.linked_prs || []).find(lp => lp.drawn_under && lp.drawn_under !== it.number) || null,
  }, globals));
  for (const name of ['stageTrackerTrain', 'stageTrackerRowTrain', 'stageTrackerTrainKey', 'stageTrackerTrainOrder', 'stageTrackerTrainContiguous', 'stageTrackerOrdinal', 'stageTrackerSharedPRParent', 'stageTrackerSharedPRGroups', 'stageTrackerSharedPRRebind', 'stageTrackerSharedPRContiguous']) vm.runInContext(fn('tracker-words-core', name), ctx);
  for (const name of ['hamNotesKey', 'hamStarKey', 'stageTrackerItemStarred', 'hamStarsAdopt', 'hamStarToggle', 'stageTrackerIsReviewNote', 'stageTrackerIsStandingMeta', 'stageTrackerRowSet', 'stageTrackerPage']) vm.runInContext(fn('tracker-filter', name), ctx);
  for (const name of ['save-retry', 'tracker-row-simple', 'tracker-preparation', 'tracker-sort-progress', 'tracker-sort-starred', 'tracker-pr-group', 'tracker-workflows']) vm.runInContext(source(name), ctx);
  return ctx;
}
const row = (kind, number, stage, day, extra) => Object.assign({ kind, repo: REPO, number, head: 'h' + number, base_ref: 'v6', created_at: `2026-12-${day}T00:00:00Z`, simple: { stage, needs_decision: false } }, extra);
const pr = (...a) => row('pr', ...a), issue = (...a) => row('issue', ...a);
const key = n => REPO + '#' + n;
// The passes renderStageTracker makes over the visible rows, in its order.
function list(app, items, stars, { sort = 'furthest', dir = 'desc', data = {} } = {}) {
  const d = Object.assign({ items }, data);
  const rows = app.stageTrackerRowSet(items, 'all').map(r => r.item);
  const sorted = sort === 'progress' ? app.stageTrackerProgressSort(rows, d, dir, []) : app.stageTrackerTrainContiguous(app.stageTrackerSimpleSort(rows, items, dir));
  const prepared = app.stageTrackerPreparationOrderRows(d, sorted, []);
  return app.stageTrackerSharedPRContiguous(app.stageTrackerStarredFirst(prepared, d, 'all', [], new Set(stars.map(key))), []);
}
const numbers = rows => rows.map(it => it.number).join();

test('starred rows lead in every order and direction, each part in the chosen order; a starred hold is lifted too', () => {
  const app = load();
  const held = issue(5, 'Review', '01');
  held.simple.marker = 'hold';
  const items = [issue(1, 'Merge queue', '01'), issue(2, 'Open', '20'), issue(3, 'CI', '10'), issue(4, 'Review', '05'), held];
  const stars = [2, 3, 5];
  assert.equal(numbers(list(app, items, stars)), '3,2,5,1,4');
  assert.equal(numbers(list(app, items, stars, { dir: 'asc' })), '2,3,5,4,1');
  assert.equal(numbers(list(app, items, stars, { sort: 'progress' })), '3,2,5,1,4');
  assert.equal(numbers(list(app, items, stars, { sort: 'progress', dir: 'asc' })), '2,3,5,4,1');
  assert.equal(numbers(list(app, items, [])), '1,4,3,2,5');
});

test('only the viewer\'s stars lift a row, not the other priority reasons', () => {
  const app = load();
  const items = [issue(1, 'Open', '01'), issue(2, 'Open', '02', { priority_reasons: ['high_priority_label', 'end_user', 'starred'] }), issue(3, 'Open', '03')];
  assert.equal(numbers(list(app, items, [3])), '3,1,2');
});

test('a train with a starred member moves as a whole, front first', () => {
  const app = load();
  const seat = position => ({ merge_train: { id: 't', state: 'queued-behind', position, size: 2, front: 2 } });
  const lane = [pr(1, 'Merge queue', '01'), pr(3, 'Merge queue', '03', seat(2)), pr(2, 'Merge queue', '09', seat(1)), pr(4, 'Merge queue', '02')];
  const ticket = number => ({ number, state: 'current', head_sha: 'h' + number });
  const refresh = [pr(1, 'Merge queue', '01'), pr(3, 'Merge queue', '03'), pr(2, 'CI', '09'), pr(4, 'Merge queue', '02')];
  const data = { base_preparation: [{ repo: REPO, base_ref: 'v6', state: 'observed', waiting: [ticket(2), ticket(3)] }] };
  for (const sort of ['furthest', 'progress']) {
    assert.equal(numbers(list(app, lane, [3], { sort })), '2,3,1,4', sort);
    assert.equal(numbers(list(app, refresh, [3], { sort, data })), '2,3,1,4', sort + ' base refresh');
  }
});

test('issues that share a pull request move together, whichever of them or the pull request is starred', () => {
  const app = load();
  // Starred #30 rides the PR drawn under #20: it used to be pulled back down
  // under its unstarred primary.
  const items = [issue(10, 'Open', '01'), issue(20, 'CI', '08', { linked_prs: [{ number: 50 }] }), issue(30, 'CI', '09', { linked_prs: [{ number: 50, drawn_under: 20 }] }), pr(50, 'CI', '10', { nested_under: 20 })];
  for (const star of [20, 30, 50]) assert.equal(numbers(list(app, items, [star])), '20,30,10', '#' + star);
});

test('one starred issue lifts its whole pull request group, and the group keeps its own order', () => {
  const app = load();
  const fixed = (number, day, simple) => issue(number, 'CI', day, { simple: Object.assign({ stage: 'CI', needs_decision: false, pr: 50 }, simple), linked_prs: [{ number: 50, drawn_under: 20 }] });
  const items = [issue(10, 'Open', '01'), fixed(20, '08'), fixed(30, '09'), fixed(40, '10', { marker: 'hold' }), pr(50, 'CI', '10', { nested_under: 20 }), issue(60, 'Open', '02')];
  // #20, which the pull request is drawn under, may be filtered away.
  const groups = (stars, shown) => {
    const { rows, units } = app.stageTrackerPRGroupFold(shown || items.filter(it => it.kind === 'issue'), app.stageTrackerPRGroups(items));
    return app.stageTrackerPRGroupStarredFirst(rows, units, { items }, 'all', [], new Set(stars.map(key))).map(it => numbers(app.stageTrackerPRGroupMembers(it, units))).join(' | ');
  };
  // #40 is on hold: a starred hold lifts its group like any other (#28425).
  for (const star of [20, 30, 40, 50]) assert.equal(groups([star]), '20,30,40 | 10 | 60', '#' + star);
  assert.equal(groups([60, 30]), '20,30,40 | 60 | 10');
  assert.equal(groups([30], [items[0], items[2], items[3]]), '30,40 | 10');
});

test('pages cut the list after the stars are applied', () => {
  const app = load();
  const items = Array.from({ length: 30 }, (_, i) => issue(i + 1, 'Open', String(i + 1).padStart(2, '0')));
  const page = n => numbers(app.stageTrackerPage(list(app, items, [30]), { size: 25, page: n }).rows);
  assert.ok(page(1).startsWith('30,1,2,'));
  assert.equal(page(2), '25,26,27,28,29');
});

test('a click moves the row before the server answers', async () => {
  const seen = [];
  let answer;
  const app = load({ _hamStars: new Set(), _hamStarsPending: Promise.resolve(), _hamStarsWanted: new Map(), _hamStarsSaved: [], _hamStarsError: {}, fetch: () => new Promise(r => { answer = r; }) });
  const items = [issue(1, 'Open', '01'), issue(2, 'Open', '02')];
  app.renderStageTracker = () => seen.push(numbers(app.stageTrackerStarredFirst(items, { items }, 'all', [], app._hamStars)));
  const button = { closest: () => ({ getAttribute: () => key(2) }) };
  app.hamStarToggle(null, button);
  await new Promise(r => setImmediate(r));
  assert.deepEqual(seen, ['2,1']);
  answer({ ok: true, json: async () => ({ stars: [key(2)] }) });
  await app._hamStarsPending;
  assert.deepEqual(seen, ['2,1', '2,1']);
});

test('the list is drawn from this order, filtered or grouped, and the Sort menu says so', () => {
  const render = source('tracker-filter-render');
  assert.match(render, /const pinStars = typeof stageTrackerStarredFirst === 'function' && !\(typeof stageTrackerDisplayTv/);
  assert.match(render, /stageTrackerStarredFirst\(prepared, d, f\.kind, stages, _hamStars\)/);
  assert.match(fs.readFileSync(path.join(__dirname, 'static-src/html/tracker.html'), 'utf8'), /id="activity-monitor-sort"[^>]*title="Rows you starred come first in every order, held or not\./);
});

test('the keys the stars lift name every row that moved, held rows included', () => {
  const app = load();
  const held = issue(5, 'Review', '01');
  held.simple.marker = 'hold';
  const items = [issue(1, 'Merge queue', '01'), issue(2, 'Open', '20'), issue(3, 'CI', '10'), issue(4, 'Review', '05'), held];
  const keys = stars => app.stageTrackerStarredKeys(items, { items }, 'all', [], new Set(stars.map(key)));
  assert.equal(keys([]).size, 0, 'no stars lift nothing');
  assert.deepEqual([...keys([2])].sort(), [app.stageTrackerItemKey(issue(2, 'Open', '20'))]);
  // #5 is on hold and still lifts (#28425).
  assert.deepEqual([...keys([5])].sort(), [app.stageTrackerItemKey(held)]);
  assert.equal(keys([2, 3, 5]).size, 3);
});

test('the workflow-model split keeps starred rows ahead across models', () => {
  const app = load();
  const mk = (repo, number) => ({ kind: 'issue', repo, number, head: 'h' + number, base_ref: 'v6', created_at: '2026-12-01T00:00:00Z', simple: { stage: 'Open', needs_decision: false } });
  const ctx = { workflows: { repos: { 'acme/api': { name: 'm1', version: '1', columns: [{ id: 'open', label: 'Open', states: ['open'], numbers: [] }] }, 'acme/other': { name: 'm2', version: '1', columns: [{ id: 'open', label: 'Open', states: ['open'], numbers: [] }] } } } };
  const rows = [mk('acme/api', 1), mk('acme/other', 2), mk('acme/api', 3), mk('acme/other', 4)];
  // No stars: the stable first-seen partition, unchanged.
  assert.deepEqual(app.stageTrackerWorkflowRuns(rows, ctx).map(r => r.rows.map(x => x.number)), [[1, 3], [2, 4]]);
  // A starred row in the second model leads the page across models (#28425):
  // the lifted rows are partitioned first, each part in first-seen order.
  const lift = new Set([app.stageTrackerItemKey(mk('acme/other', 2))]);
  const split = app.stageTrackerWorkflowRuns(rows, Object.assign({}, ctx, { starredLift: lift }));
  assert.deepEqual(split.map(r => r.rows.map(x => x.number)), [[2], [1, 3], [4]]);
  assert.deepEqual(split.map(r => r.key), ['m2@1', 'm1@1', 'm2@1'], 'a model with both kinds draws one run for each part');
});
