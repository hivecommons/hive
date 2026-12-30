// The Activity Monitor keeps the page the viewer is on across a refresh
// (hivecommons/hive#27000). A row action forces a fresh read by clearing the
// etag and the payload signature; the fetch took "both empty" for the first
// load of the tab and reloaded the saved filter, which starts at page 1, so
// releasing a hold on page 2 threw the viewer back to page 1. The fetch, the
// two forced refreshes, the filter load and the pager are lifted out of
// index.html so this runs against the shipped source.
// Run: node --test src/pkg/dashboard/stage_tracker_page_stays.test.js
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const html = fs.readFileSync(path.join(__dirname, 'static', 'index.html'), 'utf8');
const pick = (begin, end) => {
  const m = html.match(new RegExp('// ' + begin + '\\n([\\s\\S]*?)// ' + end));
  assert.ok(m, begin + ' not found');
  return m[1];
};
const constLine = name => {
  const m = html.match(new RegExp('^\\s*const ' + name + ' = .*$', 'm'));
  assert.ok(m, name + ' not found');
  return m[0];
};
const varLine = name => {
  const m = html.match(new RegExp('^\\s*var ' + name + ' = .*$', 'm'));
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
// The lines of renderStageTracker that write a clamped page back to the
// filter, as shipped: the stand-in render below runs it over the real pager.
const CLAMP = ["const clamped = !tv && page.page !== f.page;", "if (typeof stageTrackerPageKeep === 'function') stageTrackerPageKeep(clamped ? f : null, nowMs);", 'if (clamped) f.page = page.page;'].join('\n      ');
// ...and the line before it that asks for the page the viewer had.
const KEPT = 'f.page = stageTrackerPageKept(f, nowMs);';
assert.ok(html.includes(KEPT), 'renderStageTracker no longer asks for the kept page with: ' + KEPT);
assert.ok(html.includes(CLAMP), 'renderStageTracker no longer clamps the page with: ' + CLAMP);

const src = [
  constLine('STAGE_TRACKER_FILTER_KEY'), constLine('STAGE_TRACKER_PAGE_SIZES'), constLine('STAGE_TRACKER_DEFAULT_PAGE_SIZE'),
  constLine('STAGE_TRACKER_MS_PER_HOUR'), constLine('STAGE_TRACKER_AGE_MS'), constLine('STAGE_TRACKER_SORTS'), constLine('STAGE_TRACKER_ACTED_FILTERS'),
  constLine('STAGE_TRACKER_CACHE_KEY'),
  'const STAGE_TRACKER_CLOCK_MS = 1000;',
  fnSrc('stageTrackerDefaultFilter'), fnSrc('stageTrackerNormalizeFilter'),
  pick('tracker url view helpers begin', 'tracker url view helpers end'),
  'var _stageTrackerFilter = stageTrackerDefaultFilter();',
  'var _stageTrackerUrlView;',
  'var _stageTracker = null; var _stageTrackerSig = ""; var _stageTrackerEtag = ""; var _hamNotesLoaded = true;',
  'var shown = null; var loads = 0; var urlFilters = 0;',
  varLine('_stageTrackerFilterLoaded'),
  fnSrc('stageTrackerUrlView'), fnSrc('stageTrackerSaveFilter'), fnSrc('stageTrackerPage'),
  fnSrc('stageTrackerLoadFilter').replace('{', '{ loads++;'),
  fnSrc('stageTrackerCacheSave'),
  varLine('_stageTrackerReadSeq'), varLine('_stageTrackerReadDone'), constLine('STAGE_TRACKER_READ_TIMEOUT_MS'), varLine('_stageTrackerHeldSince'),
  'function stageTrackerOlderAnswer() { return false; }',
  'function stageTrackerDraw(d) { renderStageTracker(d); } function stageTrackerDrawn() {}',
  'function stageTrackerLoadGrouping() {} function stageTrackerSoundInit() {}',
  'function stageTrackerApplyUrlFilter() { urlFilters++; }',
  'function stageTrackerPollOk() {} function stageTrackerPollFailed(why) { throw new Error("poll failed: " + why); } function stageTrackerTickClock() {}',
  'function dashboardSetInterval() {} function render() {}',
  constLine('STAGE_TRACKER_PAGE_KEEP_MS'), 'let _stageTrackerPageGone = { page: 0 }; var _stageTrackerGroup = "";',
  'const clock = { now: 1, readerAt: -1 }; const performance = { now: () => clock.now }; function sectionReaderScrolledAt() { return clock.readerAt; }',
  fnSrc('stageTrackerViewSignature'), fnSrc('stageTrackerPageList'), fnSrc('stageTrackerPageKeep'), fnSrc('stageTrackerPageKept'),
  // Stands in for renderStageTracker: the shipped pager over the payload's
  // rows, then the shipped clamp line.
  'function renderStageTracker(d) { if (d) _stageTracker = d; const f = _stageTrackerFilter; const tv = false; const nowMs = clock.now; ' + KEPT + ' const page = stageTrackerPage(_stageTracker.items, f); ' + CLAMP + ' shown = page; }',
  'async ' + fnSrc('fetchStageTracker'),
  fnSrc('stageTrackerAfterActions'), fnSrc('stageTrackerGateRefresh'),
  'function stageTrackerPagerAnchor() { return null; }',
  constLine('STAGE_TRACKER_VIEW_KEY'), constLine('STAGE_TRACKER_VIEW_SIMPLE'), constLine('STAGE_TRACKER_VIEW_DETAILED'), 'var _stageTrackerViewSig = "";',
  fnSrc('hamFilter'), fnSrc('hamView'), fnSrc('hamYourTurnFilter'),
  `return { hamView, hamYourTurnFilter, fetchStageTracker, stageTrackerAfterActions, stageTrackerGateRefresh, size: STAGE_TRACKER_DEFAULT_PAGE_SIZE,
    clock, KEEP_MS: STAGE_TRACKER_PAGE_KEEP_MS, filter: () => _stageTrackerFilter, shown: () => shown, loads: () => loads, urlFilters: () => urlFilters,
    goToPage: n => hamFilter('page', n) };`, // what every pager click runs
].join('\n');

const FILTER_KEY = new Function(constLine('STAGE_TRACKER_FILTER_KEY') + '\nreturn STAGE_TRACKER_FILTER_KEY;')();

// A tab whose /api/stage-tracker answers with whatever `server.items` holds.
function load(saved) {
  const store = saved ? { [FILTER_KEY]: JSON.stringify(saved) } : {};
  const server = { items: [], n: 0 };
  const storage = { getItem: k => (k in store ? store[k] : null), setItem(k, v) { store[k] = String(v); } };
  const fetch = async url => {
    if (url !== '/api/stage-tracker') return { ok: true, status: 200, json: async () => ({}) };
    const etag = 'etag-' + (++server.n);
    return { ok: true, status: 200, headers: { get: h => (h === 'ETag' ? etag : '') }, text: async () => JSON.stringify({ items: server.items, n: server.n }) };
  };
  const window = { location: { href: 'https://hive.example/' } };
  const api = new Function('window', 'localStorage', 'sessionStorage', 'fetch', 'URL', src)(window, storage, storage, fetch, URL);
  return { api, server };
}
const rows = n => Array.from({ length: n }, (_, i) => ({ repo: 'o/r', number: i + 1 }));
const numbers = page => page.rows.map(r => r.number);
// stageTrackerAfterActions and stageTrackerGateRefresh do not return the
// fetch they start; its stubbed replies all settle within one macrotask.
const settled = () => new Promise(resolve => setImmediate(resolve));

test('acting on a row on page 2 keeps page 2 when the refresh moves that row to page 1', async () => {
  const { api, server } = load();
  const size = api.size;
  server.items = rows(size * 2 + 5);
  await api.fetchStageTracker();
  assert.strictEqual(api.shown().page, 1, 'a fresh tab opens on page 1');
  api.goToPage(2);
  const acted = api.shown().rows[2];
  assert.ok(numbers(api.shown()).includes(acted.number));

  // The released row sorts to the top of the list, on page 1.
  server.items = [acted].concat(server.items.filter(r => r.number !== acted.number));
  api.stageTrackerAfterActions();
  await settled();

  assert.strictEqual(api.filter().page, 2, 'the filter still names page 2');
  assert.strictEqual(api.shown().page, 2, 'the table still draws page 2');
  assert.strictEqual(api.shown().from, size + 1);
  assert.ok(!numbers(api.shown()).includes(acted.number), 'the table does not follow the acted row to its new page');
  assert.strictEqual(api.loads(), 1, 'the saved filter is loaded once per tab, not once per forced refresh');
  assert.strictEqual(api.urlFilters(), 1, 'the one-time URL filter is applied once per tab');
});

test('a refresh after a stale gate verb keeps the page too', async () => {
  const { api, server } = load();
  server.items = rows(api.size * 3);
  await api.fetchStageTracker();
  api.goToPage(3);
  server.items = server.items.slice().reverse();
  api.stageTrackerGateRefresh();
  await settled();
  assert.strictEqual(api.filter().page, 3);
  assert.strictEqual(api.shown().page, 3);
  assert.strictEqual(api.loads(), 1);
});

test('the periodic poll keeps the page when the payload changes', async () => {
  const { api, server } = load();
  server.items = rows(api.size * 2 + 1);
  await api.fetchStageTracker();
  api.goToPage(2);
  server.items = server.items.concat(rows(3).map(r => ({ repo: 'o/other', number: r.number })));
  await api.fetchStageTracker();
  assert.strictEqual(api.filter().page, 2);
  assert.strictEqual(api.shown().page, 2);
});

test('a page that no longer exists after the refresh clamps to the last page, not to page 1', async () => {
  const { api, server } = load();
  const size = api.size;
  server.items = rows(size * 2 + 5);
  await api.fetchStageTracker();
  api.goToPage(3);
  assert.strictEqual(api.shown().page, 3);

  // The action took rows off the board: three pages are now two.
  server.items = rows(size * 2 - 1);
  api.stageTrackerAfterActions();
  await settled();

  assert.strictEqual(api.shown().pages, 2);
  assert.strictEqual(api.shown().page, 2, 'page 3 of 2 shows the last page');
  assert.strictEqual(api.filter().page, 2, 'and the filter follows, so the next refresh stays there');
});

test('the first fetch of a tab still loads the saved filter and opens on page 1', async () => {
  const { api, server } = load({ kind: 'pr', page: 4 });
  server.items = rows(api.size * 5);
  await api.fetchStageTracker();
  assert.strictEqual(api.filter().kind, 'pr', 'the saved filter is loaded');
  assert.strictEqual(api.filter().page, 1, 'a reload starts at page 1');
  assert.strictEqual(api.loads(), 1);
});

test('one short answer does not put a viewer on page 2 back on page 1', async () => {
  const after = async (change, count) => {
    const { api, server } = load();
    server.items = rows(api.size * 2);
    await api.fetchStageTracker();
    api.goToPage(2);
    server.items = rows(count);
    await api.fetchStageTracker();
    assert.strictEqual(api.shown().page, 1, 'there is one page to show');
    change(api);
    server.items = rows(api.size * 2);
    await api.fetchStageTracker();
    return api.shown().page;
  };
  assert.strictEqual(await after(() => {}, 5), 2, 'the rows are back, and so is the page');
  assert.strictEqual(await after(() => {}, 0), 2, 'the same after an empty answer');
  assert.strictEqual(await after(api => { api.clock.now = 50; api.clock.readerAt = 40; }, 5), 1, 'not once the viewer has scrolled on page 1');
  assert.strictEqual(await after(api => { api.filter().kind = 'pr'; }, 5), 1, 'not in another view of the list');
  assert.strictEqual(await after(api => { api.clock.now += api.KEEP_MS + 1; }, 5), 1, 'not a long time later');
});

// A viewer on page 3 of 3 whose hive restarts; each count is one answer, read twice.
async function onPage3(...counts) {
  const { api, server } = load();
  const answer = async pages => {
    server.items = rows(Math.ceil(api.size * pages));
    await api.fetchStageTracker();
    await api.fetchStageTracker();
    return api.shown().page;
  };
  await answer(3);
  api.goToPage(3);
  assert.strictEqual(api.shown().page, 3);
  for (const pages of counts) assert.strictEqual(await answer(pages), pages, 'the last page there is');
  return { api, answer };
}

test('a list that comes back in steps ends on the page the viewer was on', async () => {
  const { answer } = await onPage3(1, 2);
  assert.strictEqual(await answer(3), 3, 'one page, two pages, all three: page 3 again');
});

test('a pager click while the list is short is honoured', async () => {
  const { api, answer } = await onPage3(2);
  api.goToPage('prev');
  assert.strictEqual(api.shown().page, 1, 'Prev from page 2 goes to page 1');
  assert.strictEqual(await answer(2), 1, 'the next refresh leaves it there');
  assert.strictEqual(await answer(3), 1, 'and so does the whole list coming back');
});

test('switching between Simple and Detailed while the list is short stays on page 1', async () => {
  for (const view of ['detailed', 'simple']) {
    const { api, answer } = await onPage3(1);
    api.hamView(view);
    assert.strictEqual(await answer(3), 1, view + ': the viewer asked for the list from its start');
  }
});

test('pressing the chosen Your turn count again while the list is short stays on page 1', async () => {
  const { api, answer } = await onPage3();
  api.hamYourTurnFilter('all');
  api.goToPage(3);
  assert.strictEqual(await answer(1), 1);
  api.hamYourTurnFilter('all');
  assert.strictEqual(await answer(3), 1);
});
