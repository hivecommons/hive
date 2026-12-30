// The Activity Monitor's "Most progressed first" order, on the shipped code.
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const source = name => fs.readFileSync(path.join(__dirname, 'static-src/js', name + '.js'), 'utf8');
const sources = fs.readdirSync(path.join(__dirname, 'static-src/js')).filter(f => f.startsWith('tracker-')).map(f => f.slice(0, -3));
const fn = (file, name) => {
  const found = source(file).match(new RegExp('function ' + name + '\\([^\\n]*\\) \\{[^\\n]*\\}\\s*(?:\\n|$)')) || source(file).match(new RegExp('function ' + name + '\\([^\\n]*\\) \\{[\\s\\S]*?\\n    \\}'));
  assert.ok(found, name);
  return found[0];
};
const constant = (file, name) => {
  const found = source(file).match(new RegExp('(?:const|var) ' + name + ' = [^\\n]+'));
  assert.ok(found, name);
  return found[0].replace(/^const/, 'var');
};
const REPO = 'acme/api';

function load(stored = {}) {
  const ctx = vm.createContext({
    Date, Map, Set, JSON, URL, console, renders: 0,
    localStorage: { getItem: k => (k in stored ? stored[k] : null), setItem: (k, v) => { stored[k] = String(v); } },
    window: { location: { href: 'http://hive.test/' } }, document: { querySelectorAll: () => [], getElementById: () => null },
    STAGE_TRACKER_TERMINAL: 110,
    stageTrackerItemKey: it => it.repo + '/' + it.kind + '#' + it.number,
    stageTrackerAdoptOrphanPRs: items => items, stageTrackerLinkedPROpen: () => true,
    stageTrackerLinkedSorted: it => it.linked_prs || [], stageTrackerLinkedPRItem: (it, lp) => Object.assign({ kind: 'pr', repo: it.repo }, lp),
  });
  for (const name of ['stageTrackerTrain', 'stageTrackerRowTrain', 'stageTrackerTrainKey', 'stageTrackerOrdinal']) vm.runInContext(fn('tracker-words-core', name), ctx);
  for (const name of ['tracker-row-simple', 'tracker-preparation', 'tracker-sort-progress']) vm.runInContext(source(name), ctx);
  for (const name of ['STAGE_TRACKER_SORTS', 'STAGE_TRACKER_AGE_MS', 'STAGE_TRACKER_MS_PER_HOUR', 'STAGE_TRACKER_ACTED_FILTERS', 'STAGE_TRACKER_PAGE_SIZES', 'STAGE_TRACKER_DEFAULT_PAGE_SIZE', 'STAGE_TRACKER_FILTER_KEY']) {
    const file = sources.find(f => new RegExp('(?:const|var) ' + name + ' = ').test(source(f)));
    assert.ok(file, name);
    if (name === 'STAGE_TRACKER_AGE_MS') vm.runInContext('var STAGE_TRACKER_AGE_MS = {};', ctx); else vm.runInContext(constant(file, name), ctx);
  }
  vm.runInContext(fn('tracker-words-stage', 'stageTrackerDefaultFilter') + '\nvar _stageTrackerFilter = stageTrackerDefaultFilter();', ctx);
  for (const name of ['stageTrackerNormalizeFilter', 'stageTrackerPage']) vm.runInContext(fn('tracker-filter', name), ctx);
  vm.runInContext('var _stageTrackerUrlView = null;', ctx);
  for (const name of ['stageTrackerUrlView', 'stageTrackerLoadFilter', 'stageTrackerSaveFilter', 'hamFilter']) vm.runInContext(fn('tracker-filter-state', name), ctx);
  ctx.renderStageTracker = () => { ctx.renders++; };
  return ctx;
}
const row = (number, stage, day, extra) => Object.assign({ kind: 'pr', repo: REPO, number, head: 'h' + number, base_ref: 'v6', created_at: `2026-12-${day}T00:00:00Z`, simple: { stage, needs_decision: false } }, extra);
const order = (app, items, dir, data) => app.stageTrackerProgressSort(items, Object.assign({ items }, data), dir || 'desc', []).map(it => it.number).join();

test('latest stage first, oldest first in a stage, held rows last; the arrow flips the stages', () => {
  const app = load();
  const held = row(8, 'Merge queue', '01');
  held.simple.marker = 'hold';
  const items = [row(1, 'Open', '10'), row(2, 'Actionable', '10'), row(3, 'Claimed', '10'), row(4, 'PR in progress', '10'), row(5, 'CI', '10'), row(6, 'Review', '12'),
    held, row(7, 'Merge queue', '10'), row(9, 'Review', '11'), row(10, 'Review', '11')];
  assert.equal(order(app, items), '7,9,10,6,5,4,3,2,1,8');
  assert.equal(order(app, items, 'asc'), '1,2,3,4,5,9,10,6,7,8');
  assert.equal(items[0].number, 1, 'the payload is not reordered');
  // A row from a server without a resolved state reads as Open.
  assert.equal(order(app, [Object.assign(row(11, 'Open', '01'), { simple: undefined }), items[1]]), '2,11');
});

test('a merge train stays one block, front first, at its most progressed member', () => {
  const app = load();
  const seat = (position, id = 't') => ({ merge_train: { id, state: 'queued-behind', position, size: 3, front: 1 } });
  const items = [row(20, 'Review', '01'), row(1, 'CI', '20', seat(1)), row(2, 'Merge queue', '05', seat(3)), row(3, 'Merge queue', '10', seat(2)), row(30, 'Open', '01'), row(40, 'Merge queue', '01')];
  assert.equal(order(app, items), '1,3,2,40,20,30');
  assert.equal(order(app, items, 'asc'), '30,20,1,3,2,40');
  // On hold it leaves the block for the end of the list.
  items[3].simple.marker = 'hold';
  assert.equal(order(app, items), '1,2,40,20,30,3');
});

test('a base-refresh train is a block too, in ticket order, and the later passes keep it', () => {
  const app = load();
  const issue = { kind: 'issue', repo: REPO, number: 50, created_at: '2026-11-01T00:00:00Z', simple: { stage: 'Merge queue', needs_decision: false, pr: 51 }, linked_prs: [row(51, 'Merge queue', '15')] };
  const items = [row(60, 'Review', '01'), row(52, 'CI', '20'), issue, row(53, 'Merge queue', '03'), row(61, 'Merge queue', '02')];
  const ticket = number => ({ number, state: 'current', head_sha: 'h' + number });
  const data = { items, base_preparation: [{ repo: REPO, base_ref: 'v6', state: 'observed', owner: { number: 9, state: 'inactive' }, waiting: [ticket(52), ticket(51), ticket(53)] }] };
  for (const [dir, want] of [['desc', '52,50,53,61,60'], ['asc', '60,52,50,53,61']]) {
    const sorted = app.stageTrackerProgressSort(items, data, dir, []);
    assert.equal(sorted.map(it => it.number).join(), want, dir);
    assert.equal(app.stageTrackerPreparationOrderRows(data, sorted, []).map(it => it.number).join(), want, dir + ' after the train pass');
  }
});

test('the choice is kept in this browser, and pages cut the sorted list', () => {
  const stored = {};
  const app = load(stored);
  assert.equal(app.stageTrackerNormalizeFilter(null).sort, 'furthest', 'oldest first stays the default');
  app.hamFilter('sort', 'progress');
  app.hamFilter('dir', 'toggle');
  const again = load(stored);
  again.stageTrackerLoadFilter();
  const f = vm.runInContext('_stageTrackerFilter', again);
  assert.deepEqual([f.sort, f.dir], ['progress', 'asc']);
  const items = Array.from({ length: 30 }, (_, i) => row(i + 1, i === 29 ? 'Merge queue' : 'Open', '10'));
  const sorted = again.stageTrackerProgressSort(items, { items }, 'desc', []);
  assert.equal(again.stageTrackerPage(sorted, Object.assign({}, f, { size: 25 })).rows[0].number, 30);
  // The one Sort menu offers it, and the render hands it to this sort.
  assert.match(fs.readFileSync(path.join(__dirname, 'static-src/html/tracker.html'), 'utf8'), /id="activity-monitor-sort"[^\n]*<option value="progress">Most progressed first<\/option>/);
  assert.match(source('tracker-filter-render'), /f\.sort === 'progress' \? stageTrackerProgressSort\(visible, d, f\.dir, stages\)/);
});

test('the broadcast view (?kiosk=1) lists a mixed board from the merge queue down to Open', () => {
  const app = load();
  app.URLSearchParams = URLSearchParams;
  app.window.location.href = 'http://hive.test/?kiosk=1';
  app.window.hiveKioskMode = () => true;
  vm.runInContext(source('tracker-filter-state').match(/\/\/ tracker url view helpers begin\n([\s\S]*?)\/\/ tracker kiosk order helpers end/)[1], app);
  app.stageTrackerLoadFilter();
  const f = vm.runInContext('_stageTrackerFilter', app);
  assert.equal(f.sort, 'progress');
  const items = [row(1, 'Open', '01'), row(2, 'Review', '05'), row(3, 'Claimed', '02'), row(4, 'Merge queue', '09'), row(5, 'Actionable', '01'), row(6, 'CI', '08'), row(7, 'PR in progress', '03')];
  assert.equal(order(app, items, f.dir), '4,2,6,7,3,5,1');
});
