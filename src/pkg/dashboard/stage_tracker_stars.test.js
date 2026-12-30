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
  constLine('STAGE_TRACKER_PAGE_SIZES'), constLine('STAGE_TRACKER_DEFAULT_PAGE_SIZE'), constLine('STAGE_TRACKER_LABEL_CHIP_LIMIT'),
  constLine('STAGE_TRACKER_MS_PER_HOUR'), constLine('STAGE_TRACKER_AGE_MS'), constLine('STAGE_TRACKER_LABEL_FAMILIES'), constLine('STAGE_TRACKER_SORTS'), constLine('STAGE_TRACKER_ACTED_FILTERS'),
  constLine('STAGE_TRACKER_NEEDS_HUMAN_STAGES'), constLine('STAGE_TRACKER_NEEDS_HUMAN_AUTHOR_STAGES'), constLine('STAGE_TRACKER_NEEDS_HUMAN_MODS'),
  fnSrc('stageTrackerDefaultFilter'), fnSrc('stageTrackerNormalizeFilter'), fnSrc('stageTrackerLabelFamily'), fnSrc('stageTrackerIsStandingMeta'),
  fnSrc('hamNotesKey'), fnSrc('hamStarKey'), fnSrc('stageTrackerItemStarred'),
  fnSrc('stageTrackerFilterActive'), fnSrc('stageTrackerStarredChipHtml'),
  constLine('STAGE_TRACKER_SIMPLE_MARKERS'), constLine('STAGE_TRACKER_SIMPLE_DECISION_WORD'), constLine('STAGE_TRACKER_SIMPLE_DATE_CHARS'),
  html.match(/const STAGE_TRACKER_SIMPLE_COLUMNS = \[[\s\S]*?\];/)[0],
  fnSrc('stageTrackerSimpleState'), fnSrc('stageTrackerSimpleSubject'), fnSrc('stageTrackerSimpleAge'),
  fnSrc('stageTrackerMatches'), fnSrc('stageTrackerIsReviewNote'), fnSrc('stageTrackerVisible'),fnSrc('stageTrackerRowStage'), fnSrc('stageTrackerLabelsOn'), fnSrc('stageTrackerRowSet'),
  pick('label facet helpers begin', 'label facet helpers end'),
  pick('label facet model begin', 'label facet model end'),
].join('\n');
const h = new Function(src + '\nconst esc = s => String(s); return { hamStarKey, stageTrackerNormalizeFilter, stageTrackerFilterActive, stageTrackerLabelFacets, stageTrackerStarredChipHtml };')();
const rows = [1, 2, 3, 4].map(number => ({ repo: 'a/b', number }));

test('star key is lowercase repo#number', () => {
  assert.strictEqual(h.hamStarKey({ repo: 'Owner/Repo', number: 7 }), 'owner/repo#7');
});

test('starred filter counts as active and normalizes', () => {
  assert.strictEqual(h.stageTrackerFilterActive(h.stageTrackerNormalizeFilter({ starred: 1 })), true);
  assert.strictEqual(h.stageTrackerNormalizeFilter({}).starred, false);
});

test('starred facet counts rows: a starred PR counts on the issue row it is drawn on', () => {
  const items = [{ ...rows[0], kind: 'issue' }, { ...rows[1], kind: 'pr', nested_under: 1 }];
  const facets = h.stageTrackerLabelFacets(items, {}, 0, new Set(['a/b#1', 'a/b#2']));
  assert.strictEqual(facets.starred.count, 1);
});

test('starred chip hides at zero unless on', () => {
  assert.strictEqual(h.stageTrackerStarredChipHtml({ count: 0, on: false }), '');
  assert.match(h.stageTrackerStarredChipHtml({ count: 0, on: true }), /aria-pressed="true"/);
  const chip = h.stageTrackerStarredChipHtml({ count: 2, on: false });
  assert.match(chip, /★ Starred/);
  assert.match(chip, />2</);
});

test('row tools render without browser globals and use the same canonical star key', () => {
  const rowTools = new Function('window', '_hamStars', '_hamStarsError', [
    fnSrc('stageTrackerRefOf'), fnSrc('stageTrackerRowToolsHtml'),
    'const esc = s => String(s); return stageTrackerRowToolsHtml;',
  ].join('\n'));
  const item = { repo: 'Owner/Repo', number: 7 };
  const signedOut = rowTools(undefined, undefined)(item);
  assert.match(signedOut, /class="ham-sel"/);
  assert.doesNotMatch(signedOut, /class="ham-star"/);
  const signedIn = rowTools({ _hiveUser: 'viewer' }, new Set([h.hamStarKey(item)]))(item);
  assert.match(signedIn, /data-ham-star-key="owner\/repo#7" aria-pressed="true"/);
  // A star that could not be saved says so on the row itself (#28425).
  assert.doesNotMatch(signedIn, /ham-star-err/);
  const errored = rowTools({ _hiveUser: 'viewer' }, new Set(), { 'owner/repo#7': 'refused' })(item);
  assert.match(errored, /class="ham-star-err"[^>]*title="Star not saved: refused"/);
  assert.match(errored, />star not saved<\/span>/);
});

const STAR_STATE = 'var _hamStars = new Set(); var _hamStarsPending = Promise.resolve(); var _hamStarsWanted = new Map(); var _hamStarsSaved = []; var _hamStarsError = {};';
const SAVE_RETRY = fs.readFileSync(path.join(__dirname, 'static-src/js/save-retry.js'), 'utf8') + '\nHIVE_SAVE_RETRY_MS = [0, 0];';

// A page whose star saves are answered by `reply(call)`: a status, or null for
// a connection that drops.
function starPage(reply) {
  const calls = [];
  const saved = new Set();
  const toasts = [];
  const noted = [];
  let cleared = 0;
  const fetch = async (url, opts) => {
    const { key, starred } = JSON.parse(opts.body);
    calls.push([key, starred]);
    const status = reply(calls.length);
    if (status === null) throw new TypeError('Failed to fetch');
    if (status !== 200) return { ok: false, status, json: async () => ({ error: 'refused' }) };
    if (starred) saved.add(key); else saved.delete(key);
    return { ok: true, status, json: async () => ({ stars: [...saved] }) };
  };
  const page = new Function('renderStageTracker', 'fetch', 'showToast', 'hamStarMovedNote', 'hamStarMovedClear', [
    STAR_STATE, SAVE_RETRY, fnSrc('hamStarsAdopt'), fnSrc('hamStarToggle'),
    'return { toggle: hamStarToggle, pending: () => _hamStarsPending, stars: () => [..._hamStars], errors: () => _hamStarsError };',
  ].join('\n'))(() => {}, fetch, (message, kind) => toasts.push([kind, message]),
    (key, on) => noted.push([key, on]), () => { cleared++; });
  return { calls, toasts, noted, cleared: () => cleared, stars: page.stars, errors: page.errors, pending: page.pending, click: key => page.toggle(null, { closest: () => ({ getAttribute: () => key }) }) };
}

test('a star clicked while the hive is starting is saved without an error', async () => {
  const p = starPage(call => [503, null][call - 1] === undefined ? 200 : [503, null][call - 1]);
  p.click('a/b#1');
  assert.deepStrictEqual(p.stars(), ['a/b#1'], 'it shows at once');
  p.click('a/b#2');
  assert.deepStrictEqual(p.stars(), ['a/b#1', 'a/b#2'], 'so does the next one, while the first is retried');
  await p.pending();
  assert.deepStrictEqual(p.stars(), ['a/b#1', 'a/b#2']);
  assert.deepStrictEqual(p.calls.map(c => c[0]), ['a/b#1', 'a/b#1', 'a/b#1', 'a/b#2']);
  assert.deepStrictEqual(p.toasts, []);
});

test('stars the hive never saved go back, a refused one without a retry', async () => {
  const down = starPage(() => 503);
  down.click('a/b#1');
  down.click('a/b#1');
  down.click('a/b#1');
  await down.pending();
  assert.deepStrictEqual(down.stars(), []);
  assert.match(down.toasts[0][1], /did not answer/);
  const refused = starPage(() => 400);
  refused.click('a/b#1');
  await refused.pending();
  assert.strictEqual(refused.calls.length, 1);
  assert.deepStrictEqual(refused.toasts, [['error', 'Could not save star: refused']]);
  assert.deepStrictEqual(refused.stars(), []);
});

test('star queue keeps working after a render or toast throws', async () => {
  let renders = 0;
  let writes = 0;
  const errors = [];
  const render = () => {
    renders++;
    if (renders === 1 || renders === 3) throw new Error('render failed');
  };
  const fetch = async (url, opts) => {
    writes++;
    const { key, starred } = JSON.parse(opts.body);
    return { ok: true, json: async () => ({ stars: starred ? [key] : [] }) };
  };
  const toggle = new Function('renderStageTracker', 'fetch', 'showToast', 'console', [
    STAR_STATE, SAVE_RETRY,
    fnSrc('hamStarsAdopt'), fnSrc('hamStarToggle'),
    'return { toggle: hamStarToggle, pending: () => _hamStarsPending, stars: () => [..._hamStars] };',
  ].join('\n'))(render, fetch, () => { throw new Error('toast failed'); }, { error: (...args) => errors.push(args) });
  const key = 'a/b#1';
  const button = { closest: () => ({ getAttribute: () => key }) };
  toggle.toggle(null, button);
  await toggle.pending();
  assert.deepStrictEqual(toggle.stars(), [], 'failed optimistic render rolls back');
  toggle.toggle(null, button);
  await toggle.pending();
  assert.deepStrictEqual(toggle.stars(), [key], 'successful save survives a failed final render');
  toggle.toggle(null, button);
  await toggle.pending();
  assert.deepStrictEqual(toggle.stars(), []);
  assert.strictEqual(writes, 2, 'subsequent toggles reached the server');
  assert.strictEqual(errors.length, 2);
});

test('a star that cannot be saved says so on the row, and the moved-row note goes', async () => {
  const refused = starPage(() => 400);
  refused.click('a/b#1');
  await refused.pending();
  assert.deepStrictEqual(refused.errors(), { 'a/b#1': 'refused' }, 'the row\'s own message names the refusal');
  assert.strictEqual(refused.cleared(), 1, 'the note about where the row moved goes: it moved back');
  assert.deepStrictEqual(refused.noted, [['a/b#1', true]], 'the click still asked for a note');
  // A later try that succeeds clears the row's message.
  const again = starPage(call => (call === 1 ? 400 : 200));
  again.click('a/b#1');
  await again.pending();
  assert.deepStrictEqual(again.errors(), { 'a/b#1': 'refused' });
  again.click('a/b#1');
  await again.pending();
  assert.deepStrictEqual(again.errors(), {}, 'a successful save clears it');
});

test('the note says where a starred row went and offers to go to it', () => {
  const note = new Function('esc', fnSrc('stageTrackerStarMovedHtml') + '\nreturn stageTrackerStarMovedHtml;')(s => String(s));
  assert.strictEqual(note(null), '');
  const moved = note({ key: 'a/b#1', on: true, page: 3 });
  assert.ok(moved.includes('★ Starred a/b#1 — it moved out of view, to page 3.'), moved);
  assert.match(moved, /data-action="hamStarGoTo"/);
  assert.ok(note({ key: 'a/b#1', on: true, page: null }).includes('★ Starred a/b#1 — it moved out of view.'));
  assert.ok(note({ key: 'a/b#1', on: false, page: null }).includes('☆ Unstarred a/b#1'));
});

test('a row that left the screen gets a note; one still in sight does not', () => {
  const el = { hidden: true, html: '' };
  let node = { getBoundingClientRect: () => ({ height: 40, top: 100, bottom: 140 }) };
  const note = new Function('document', 'window', 'setIfChanged', '_stageTrackerRowPage', fnSrc('hamStarMovedNote') + '\nreturn hamStarMovedNote;')(
    { querySelector: () => node, getElementById: () => el },
    { innerHeight: 800 },
    (e, html) => { e.html = html; },
    new Map([['a/b#9', 4]])
  );
  note('a/b#1', true);
  assert.strictEqual(el.hidden, true, 'a row still on screen says nothing');
  node = { getBoundingClientRect: () => ({ height: 40, top: -200, bottom: -160 }) };
  note('a/b#1', true);
  assert.strictEqual(el.hidden, false);
  assert.ok(el.html.includes('★ Starred a/b#1 — it moved out of view.'), 'no page named: it left the viewport, not the page');
  node = null;
  note('a/b#9', false);
  assert.ok(el.html.includes('☆ Unstarred a/b#9 — it moved out of view, to page 4.'));
  node = null;
  note('a/b#40', true);
  assert.ok(el.html.includes('a/b#9'), 'a row drawn nowhere this render knows says nothing');
});

test('the note\'s "Go to it" pages to the row and scrolls it into view', () => {
  const went = [];
  const pages = [];
  let cleared = 0;
  const row = { scrollIntoView: opts => went.push(opts) };
  const go = new Function('document', 'hamFilter', 'hamViewPinDrop', 'hamStarMovedClear', '_hamStarMoved', '_stageTrackerFilter', fnSrc('hamStarGoTo') + '\nreturn hamStarGoTo;')(
    { querySelector: () => row },
    (k, v) => pages.push([k, v]),
    () => {},
    () => { cleared++; },
    { key: 'a/b#1', on: true, page: 3 },
    { page: 1 }
  );
  go();
  assert.deepStrictEqual(pages, [['page', 3]], 'it pages to where the row landed');
  assert.deepStrictEqual(went, [{ block: 'center' }], 'then the row itself is brought into view');
  assert.strictEqual(cleared, 1);
  // Already on the row's page: just scroll, no page change.
  const go2 = new Function('document', 'hamFilter', 'hamViewPinDrop', 'hamStarMovedClear', '_hamStarMoved', '_stageTrackerFilter', fnSrc('hamStarGoTo') + '\nreturn hamStarGoTo;')(
    { querySelector: () => row },
    (k, v) => pages.push([k, v]),
    () => {},
    () => { cleared++; },
    { key: 'a/b#1', on: true, page: null },
    { page: 1 }
  );
  go2();
  assert.deepStrictEqual(pages, [['page', 3]], 'no page change when the row is on this page');
  assert.strictEqual(went.length, 2);
});

test('a row the star moved names the page it landed on', () => {
  const unitPages = new Function(fnSrc('stageTrackerUnitPages') + '\nreturn stageTrackerUnitPages;')();
  const pageOf = new Function('hamStarKey', 'stageTrackerUnitPages', fnSrc('stageTrackerRowPageMap') + '\nreturn stageTrackerRowPageMap;')(h.hamStarKey, unitPages);
  const row = (repo, number) => ({ repo, number });
  // A plain list, 25 rows a page.
  const rows = Array.from({ length: 60 }, (_, i) => row('a/b', i + 1));
  const plain = pageOf(rows, null, null, null, 25);
  assert.strictEqual(plain.get('a/b#1'), 1);
  assert.strictEqual(plain.get('a/b#25'), 1);
  assert.strictEqual(plain.get('a/b#26'), 2);
  assert.strictEqual(plain.get('a/b#60'), 3);
  // A folded entry stands for its members: they share its page.
  const folded = pageOf([row('a/b', 1), row('a/b', 2)], null, () => 2, it => [it, row('a/b', it.number + 100)], 3);
  assert.strictEqual(folded.get('a/b#1'), 1);
  assert.strictEqual(folded.get('a/b#101'), 1);
  assert.strictEqual(folded.get('a/b#2'), 2);
  assert.strictEqual(folded.get('a/b#102'), 2);
  // A grouped list: a collapsed group's rows are not paged.
  const groups = [{ rows: [row('a/b', 1)], collapsed: false }, { rows: [row('a/b', 2)], collapsed: true }];
  const grouped = pageOf([], groups, null, null, 25);
  assert.ok(grouped.has('a/b#1') && !grouped.has('a/b#2'));
});
