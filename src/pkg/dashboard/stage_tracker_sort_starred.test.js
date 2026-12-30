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
    STAGE_TRACKER_TERMINAL: 110,
    stageTrackerItemKey: it => it.repo + '/' + it.kind + '#' + it.number,
    stageTrackerNormalizeFilter: f => f,
    stageTrackerAdoptOrphanPRs: items => items, stageTrackerLinkedPROpen: () => true,
    stageTrackerLinkedSorted: it => (it.linked_prs || []).filter(lp => !lp.drawn_under || lp.drawn_under === it.number), stageTrackerLinkedPRItem: (it, lp) => Object.assign({ kind: 'pr', repo: it.repo }, lp),
    stageTrackerLinkedRiding: it => (it.linked_prs || []).find(lp => lp.drawn_under && lp.drawn_under !== it.number) || null,
  }, globals));
  for (const name of ['stageTrackerTrain', 'stageTrackerRowTrain', 'stageTrackerTrainKey', 'stageTrackerTrainOrder', 'stageTrackerTrainContiguous', 'stageTrackerOrdinal', 'stageTrackerSharedPRParent', 'stageTrackerSharedPRGroups', 'stageTrackerSharedPRRebind', 'stageTrackerSharedPRContiguous']) vm.runInContext(fn('tracker-words-core', name), ctx);
  for (const name of ['hamNotesKey', 'hamStarKey', 'stageTrackerItemStarred', 'hamStarsAdopt', 'hamStarToggle', 'stageTrackerIsReviewNote', 'stageTrackerIsStandingMeta', 'stageTrackerRowSet', 'stageTrackerPage']) vm.runInContext(fn('tracker-filter', name), ctx);
  for (const name of ['save-retry', 'tracker-row-simple', 'tracker-preparation', 'tracker-sort-progress', 'tracker-sort-starred', 'tracker-star-show', 'tracker-pr-group']) vm.runInContext(source(name), ctx);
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
  for (const star of [20, 30, 50]) assert.equal(groups([star]), '20,30,40 | 10 | 60', '#' + star);
  assert.equal(groups([60, 30]), '20,30,40 | 60 | 10');
  assert.equal(groups([40]), '20,30,40 | 10 | 60', 'an issue on hold lifts its group too');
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
  const app = load({ _hamStars: new Set(), _hamStarsPending: Promise.resolve(), _hamStarsWanted: new Map(), _hamStarsSaved: [], _hamStarsFailed: new Map(), fetch: () => new Promise(r => { answer = r; }) });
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
  assert.match(fs.readFileSync(path.join(__dirname, 'static-src/html/tracker.html'), 'utf8'), /id="activity-monitor-sort"[^>]*title="Rows you starred come first in every order\."/);
});

// The whole tracker as the page loads it, for the sorts the harness above does
// not carry (hivecommons/hive#28425).
function tracker() {
  const quiet = { addEventListener() {}, querySelector: () => null, querySelectorAll: () => [], getElementById: () => null };
  const ctx = vm.createContext(Object.assign({
    console, Date, Map, Set, JSON, URLSearchParams, setTimeout: () => 1, clearTimeout() {}, setInterval: () => 1, queueMicrotask() {}, document: quiet, navigator: {},
    localStorage: { getItem: () => null, setItem() {} }, location: { hash: '', search: '' }, matchMedia: () => ({ matches: false, addEventListener() {} }),
    esc: String, escapeHtml: String, fmtUSD: String, fmtUSDWhole: String,
  }, quiet));
  ctx.window = ctx;
  const parts = fs.readFileSync(path.join(__dirname, 'static-src/manifest.txt'), 'utf8').split('\n').filter(l => l === 'js/agent-now.js' || /^js\/tracker-.*\.js$/.test(l));
  for (const part of parts) vm.runInContext(fs.readFileSync(path.join(__dirname, 'static-src', part), 'utf8'), ctx, { filename: part });
  return ctx;
}
const HELD_PR = { hold: true, labels: ['ready-for-review'], modifiers: ['held'], simple: { stage: 'CI', needs_decision: false, marker: 'hold' } };

test('a starred pull request on hold with no linked issue leads in every sort, direction and view', () => {
  const app = tracker();
  const at = (it, stage) => Object.assign(it, { stage, stage_since: it.created_at });
  const items = [at(issue(1, 'Open', '01'), 10), at(issue(2, 'CI', '12'), 50), at(pr(3, 'Merge queue', '05'), 80), at(pr(9, 'CI', '20', HELD_PR), 50), at(issue(4, 'Open', '09'), 10), at(pr(5, 'Review', '02', HELD_PR), 50)];
  const sorts = vm.runInContext('STAGE_TRACKER_SORTS', app);
  assert.ok(sorts.length >= 7);
  for (const sort of sorts) for (const dir of ['desc', 'asc']) for (const kind of ['all', 'pr']) {
    const f = app.stageTrackerNormalizeFilter({ sort, dir, kind, col: sort === 'column' ? '10' : '' });
    assert.equal(f.sort, sort);
    const rows = app.stageTrackerRowSet(items, kind).map(r => r.item);
    const orders = { detailed: sort === 'progress' ? app.stageTrackerProgressSort(rows, { items }, dir, []) : app.stageTrackerSort(rows, [], f, {}) };
    if (sort === 'furthest') orders.simple = app.stageTrackerSimpleSort(rows, items, dir);
    for (const [view, sorted] of Object.entries(orders)) {
      const name = [sort, dir, kind, view].join(' ');
      const got = app.stageTrackerStarredFirst(sorted, { items }, kind, [], new Set([key(9)]));
      assert.equal(got[0].number, 9, name);
      assert.equal(numbers(got.slice(1)), numbers(sorted.filter(it => it.number !== 9)), name + ': the rest keep the chosen order');
      const two = app.stageTrackerStarredFirst(sorted, { items }, kind, [], new Set([key(9), key(3)]));
      assert.equal(numbers(two.slice(0, 2)), numbers(sorted.filter(it => it.number === 9 || it.number === 3)), name + ': so do the starred ones');
    }
  }
});

test('a workflow model\'s section never puts an unstarred row above a starred one', () => {
  const app = tracker();
  app.stageTrackerWorkflowOf = (ctx, repo) => (repo === 'o/bound' ? { name: 'm', version: 1 } : null);
  app.stageTrackerWorkflowKey = wf => (wf ? 'm@1' : '');
  app.stageTrackerColumnsHeaderHtml = () => '';
  const at = (number, repo) => ({ kind: 'issue', repo, number });
  const rows = [at(1, 'o/plain'), at(2, 'o/bound'), at(3, 'o/plain'), at(4, 'o/bound')];
  const runs = app.stageTrackerWorkflowRuns(rows, {}, new Set(rows.slice(0, 2)));
  assert.equal(runs.map(r => numbers(r.rows)).join(' | '), '1 | 2,4 | 3');
  assert.equal(app.stageTrackerWorkflowRuns(rows, {}).map(r => numbers(r.rows)).join(' | '), '1,3 | 2,4', 'nothing starred: as before');
});

test('a workflow model with starred and other rows heads two sections, each under its own key', () => {
  const app = tracker();
  app.stageTrackerWorkflowOf = (ctx, repo) => ({ name: repo });
  app.stageTrackerWorkflowKey = wf => wf.name;
  app.stageTrackerColumnsHeaderHtml = () => '';
  const at = (number, repo) => ({ kind: 'issue', repo, number });
  const rows = [at(1, 'o/a'), at(2, 'o/b'), at(3, 'o/c'), at(4, 'o/b')];
  const runs = app.stageTrackerWorkflowRuns(rows, {}, new Set(rows.slice(0, 3)));
  assert.equal(runs.map(r => numbers(r.rows)).join(' | '), '1 | 2 | 3 | 4');
  const heads = app.stageTrackerWorkflowRunHeaderRows(rows.map(it => ({ key: app.stageTrackerItemKey(it) })), runs, []).map(r => r.key).filter(k => k.includes('workflow:'));
  assert.deepEqual(heads.map(k => k.split('workflow:')[1]), ['o/b', 'o/c', 'o/b:rest']);
});

test('a row that leaves the screen on its way up is announced, one that stays is not', () => {
  const told = [];
  const row = { getBoundingClientRect: () => ({ top: row.at, bottom: row.at + 40 }) };
  const app = load({
    STAGE_TRACKER_GROUP_DEFAULT: 'none', _stageTrackerGroup: 'none',
    hamViewPinView: () => ({ top: 0, bottom: 500 }), hamViewPinOrigin: () => 0, showToast: (msg, type, opts) => told.push([msg, opts.actionLabel]),
    document: { querySelectorAll: () => (row.at === null ? [] : [{ getAttribute: () => key(9), closest: () => row }]) },
  });
  row.at = 100;
  app.hamStarTellMoved(key(9));
  assert.equal(told.length, 0);
  for (row.at of [-900, null]) app.hamStarTellMoved(key(9));
  assert.deepEqual(told, [[key(9) + ' moved to the top.', 'Show'], [key(9) + ' moved to the top.', 'Show']]);
  for (const group of ['repo', 'contributor']) {
    app._stageTrackerGroup = group;
    app.hamStarTellMoved(key(9));
    assert.deepEqual(told.at(-1), [key(9) + ' moved to the top of its group.', 'Show'], group);
  }
});

// A list of `pages` pages with the starred row on page `on` (0: on none). Like
// the page's own, every page change puts a new filter object in place, and a
// list that is not on screen draws nothing.
function showPage({ pages, on, at = 1, away = false, opens = true }) {
  const seen = { turned: [], told: [], shown: 0 };
  let drawn = at;
  const row = { scrollIntoView: () => { seen.shown++; } };
  const button = { getAttribute: () => key(9), closest: () => row, focus() {} };
  const app = load({
    _stageTracker: { items: Array.from({ length: pages * 25 }) }, _stageTrackerFilter: { page: at },
    oneSectionAway: () => away, ocNavigate: () => { away = !opens; },
    hamFilter: (name, page) => {
      seen.turned.push(page);
      app._stageTrackerFilter = { page: away ? page : Math.min(page, pages) };
      if (!away) drawn = app._stageTrackerFilter.page;
    },
    hamViewPinFree() {}, showToast: msg => seen.told.push(msg),
    document: { querySelectorAll: () => (!away && drawn === on ? [button] : []) },
  });
  app.hamStarShow(key(9));
  return Object.assign(seen, { page: app._stageTrackerFilter.page });
}

test('Show finds the row on any page, also after the reader opened another section', () => {
  for (const at of [1, 2, 4]) {
    const got = showPage({ pages: 4, on: 3, at });
    assert.equal(got.shown, 1, 'from page ' + at);
    assert.equal(got.page, 3);
    assert.deepEqual(got.turned, [1, 2, 3]);
  }
  assert.deepEqual(showPage({ pages: 4, on: 2, at: 2 }).turned, [], 'no page is turned when the row is drawn');
  const back = showPage({ pages: 4, on: 1, at: 2, away: true });
  assert.equal(back.shown, 1);
  assert.equal(back.page, 1);
});

test('Show always ends: a row that is not listed puts the page back and says so', () => {
  const got = showPage({ pages: 3, on: 0, at: 2 });
  assert.deepEqual(got.turned, [1, 2, 3, 4, 2]);
  assert.equal(got.page, 2);
  assert.deepEqual(got.told, [key(9) + ' is not in the list shown now.']);
  const hidden = showPage({ pages: 3, on: 1, at: 2, away: true, opens: false });
  assert.deepEqual(hidden.turned, [], 'a list that cannot be opened is left alone');
  assert.equal(hidden.page, 2);
});
