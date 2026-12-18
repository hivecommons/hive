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
  constLine('STAGE_TRACKER_AGE_MS'), constLine('STAGE_TRACKER_LABEL_FAMILIES'), constLine('STAGE_TRACKER_SORTS'), constLine('STAGE_TRACKER_ACTED_FILTERS'),
  constLine('STAGE_TRACKER_NEEDS_HUMAN_STAGES'), constLine('STAGE_TRACKER_NEEDS_HUMAN_AUTHOR_STAGES'), constLine('STAGE_TRACKER_NEEDS_HUMAN_MODS'),
  fnSrc('stageTrackerDefaultFilter'), fnSrc('stageTrackerNormalizeFilter'), fnSrc('stageTrackerLabelFamily'), fnSrc('stageTrackerIsStandingMeta'),
  fnSrc('hamNotesKey'), fnSrc('hamStarKey'), fnSrc('stageTrackerItemStarred'), fnSrc('stageTrackerPinStarred'),
  fnSrc('stageTrackerFilterActive'), fnSrc('stageTrackerStarredChipHtml'),
  pick('label facet helpers begin', 'label facet helpers end'),
  pick('label facet model begin', 'label facet model end'),
].join('\n');
const h = new Function(src + '\nconst esc = s => String(s); return { hamStarKey, stageTrackerPinStarred, stageTrackerNormalizeFilter, stageTrackerFilterActive, stageTrackerLabelFacets, stageTrackerStarredChipHtml };')();
const rows = [1, 2, 3, 4].map(number => ({ repo: 'a/b', number }));

test('pin keeps starred rows first in their own order', () => {
  const pinned = h.stageTrackerPinStarred(rows, new Set(['a/b#3', 'a/b#1']));
  assert.deepStrictEqual(pinned.map(row => row.number), [1, 3, 2, 4]);
});

test('pin with no stars returns the same array', () => {
  assert.strictEqual(h.stageTrackerPinStarred(rows, new Set()), rows);
});

test('star key is lowercase repo#number', () => {
  assert.strictEqual(h.hamStarKey({ repo: 'Owner/Repo', number: 7 }), 'owner/repo#7');
});

test('starred filter counts as active and normalizes', () => {
  assert.strictEqual(h.stageTrackerFilterActive(h.stageTrackerNormalizeFilter({ starred: 1 })), true);
  assert.strictEqual(h.stageTrackerNormalizeFilter({}).starred, false);
});

test('starred facet counts top-level starred items only', () => {
  const items = [rows[0], { ...rows[1], nested_under: 1 }];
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
