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
  const rowTools = new Function('window', '_hamStars', [
    fnSrc('stageTrackerRefOf'), fnSrc('stageTrackerRowToolsHtml'),
    'const esc = s => String(s); return stageTrackerRowToolsHtml;',
  ].join('\n'));
  const item = { repo: 'Owner/Repo', number: 7 };
  const signedOut = rowTools(undefined, undefined)(item);
  assert.match(signedOut, /class="ham-sel"/);
  assert.doesNotMatch(signedOut, /class="ham-star"/);
  const signedIn = rowTools({ _hiveUser: 'viewer' }, new Set([h.hamStarKey(item)]))(item);
  assert.match(signedIn, /data-ham-star-key="owner\/repo#7" aria-pressed="true"/);
});

const STAR_STATE = 'var _hamStars = new Set(); var _hamStarsLoaded = true; var _hamStarsPending = Promise.resolve(); var _hamStarsWanted = new Map(); var _hamStarsSaved = []; var _hamStarsFailed = new Map();';
const SAVE_RETRY = fs.readFileSync(path.join(__dirname, 'static-src/js/save-retry.js'), 'utf8') + '\nHIVE_SAVE_RETRY_MS = [0, 0];';

// A page whose star saves are answered by `reply(call)`: a status, null for a
// connection that drops, or 'lost' for a save that arrives and whose answer does
// not. `refresh` is one refresh of the page.
function starPage(reply) {
  const calls = [];
  const saved = new Set();
  const toasts = [];
  let reads = 0;
  const fetch = async (url, opts) => {
    if (!opts || !opts.method) { reads++; return { ok: true, status: 200, json: async () => ({ stars: [...saved] }) }; }
    const { key, starred } = JSON.parse(opts.body);
    calls.push([key, starred]);
    const status = reply(calls.length);
    if (status === null) throw new TypeError('Failed to fetch');
    if (status === 'lost') { if (starred) saved.add(key); else saved.delete(key); throw new TypeError('Failed to fetch'); }
    if (status !== 200) return { ok: false, status, json: async () => ({ error: 'refused' }) };
    if (starred) saved.add(key); else saved.delete(key);
    return { ok: true, status, json: async () => ({ stars: [...saved] }) };
  };
  const page = new Function('renderStageTracker', 'fetch', 'showToast', 'window', [
    STAR_STATE, SAVE_RETRY, fnSrc('hamStarsAdopt'), fnSrc('hamStarsLoad'), fnSrc('hamStarToggle'),
    'return { toggle: hamStarToggle, load: hamStarsLoad, pending: () => _hamStarsPending, stars: () => [..._hamStars], failed: () => [..._hamStarsFailed] };',
  ].join('\n'))(() => {}, fetch, (message, kind) => toasts.push([kind, message]), { _hiveUser: 'viewer' });
  const refresh = () => { page.load(); return page.pending(); };
  return { refresh, reads: () => reads, calls, toasts, failed: page.failed, stars: page.stars, pending: page.pending, click: key => page.toggle(null, { closest: () => ({ getAttribute: () => key }) }) };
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
  assert.deepStrictEqual(refused.toasts, [['error', 'Could not save the star on a/b#1: refused']]);
  assert.deepStrictEqual(refused.stars(), []);
  assert.deepStrictEqual(refused.failed(), [['a/b#1', 'refused']], 'the row can say so');
  const once = starPage(call => (call === 1 ? 400 : 200));
  once.click('a/b#1');
  await once.pending();
  once.click('a/b#1');
  assert.deepStrictEqual(once.failed(), [], 'trying again takes the mark off');
  await once.pending();
  assert.deepStrictEqual(once.stars(), ['a/b#1']);
  const off = starPage(call => (call === 2 ? 400 : 200));
  off.click('a/b#1');
  await off.pending();
  off.click('a/b#1');
  await off.pending();
  assert.deepStrictEqual(off.stars(), ['a/b#1'], 'a star that could not be taken off is still there');
  assert.deepStrictEqual(off.failed(), [], 'and is not marked as not saved');
  assert.deepStrictEqual(off.toasts, [['error', 'Could not take the star off a/b#1: refused']]);
});

test('a save that reached the hive although it looked failed loses its mark at the next refresh', async () => {
  const p = starPage(() => 'lost');
  p.click('a/b#1');
  await p.pending();
  assert.strictEqual(p.failed().length, 1);
  assert.deepStrictEqual(p.stars(), []);
  await p.refresh();
  assert.deepStrictEqual(p.failed(), [], 'the hive has the star');
  assert.deepStrictEqual(p.stars(), ['a/b#1']);
  await p.refresh();
  assert.strictEqual(p.reads(), 1, 'with no mark left the stars are not read again');
});

test('pressing the mark never removes a star the hive has', async () => {
  // The three tries of the first save arrive, their answers do not.
  const again = starPage(call => (call <= 3 ? 'lost' : 200));
  again.click('a/b#1');
  await again.pending();
  again.click('a/b#1');
  await again.pending();
  assert.deepStrictEqual(again.calls.at(-1), ['a/b#1', true], 'it asks for the star again');
  assert.deepStrictEqual(again.stars(), ['a/b#1']);
  // Another save brings the hive's list before any refresh does.
  const other = starPage(call => (call <= 3 ? 'lost' : 200));
  other.click('a/b#1');
  await other.pending();
  other.click('a/b#2');
  await other.pending();
  assert.deepStrictEqual(other.stars(), ['a/b#1', 'a/b#2']);
  assert.deepStrictEqual(other.failed(), [], 'a starred row carries no mark');
});

test('a star the hive does not have keeps its mark, and a removal that arrived shows', async () => {
  const p = starPage(() => 400);
  p.click('a/b#1');
  await p.pending();
  await p.refresh();
  await p.refresh();
  assert.deepStrictEqual(p.failed(), [['a/b#1', 'refused']]);
  assert.strictEqual(p.reads(), 2, 'it is asked at every refresh while the mark stands');
  const off = starPage(call => (call === 1 ? 200 : 'lost'));
  off.click('a/b#1');
  await off.pending();
  off.click('a/b#1');
  await off.pending();
  assert.deepStrictEqual(off.stars(), ['a/b#1']);
  await off.refresh();
  assert.deepStrictEqual(off.stars(), []);
});

test('a row whose star was not saved says so, with the reason', () => {
  const rowTools = new Function('window', '_hamStars', '_hamStarsFailed', [
    fnSrc('stageTrackerRefOf'), fnSrc('stageTrackerRowToolsHtml'),
    'const esc = s => String(s); return stageTrackerRowToolsHtml;',
  ].join('\n'))({ _hiveUser: 'viewer' }, new Set(), new Map([['a/b#7', 'the hive did not answer.']]));
  const html = rowTools({ repo: 'a/b', number: 7 });
  assert.match(html, /data-ham-star-failed="1" aria-pressed="false" aria-label="Star not saved on a\/b#7: the hive did not answer\. Press to try again\."/);
  assert.match(html, />⚠<\/button>/);
  assert.doesNotMatch(rowTools({ repo: 'a/b', number: 8 }), /not saved|⚠/);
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
