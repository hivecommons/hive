// A reader inside a section that has no keyed rows (throughput, repos,
// overview) keeps their place when content above them in the SAME section
// changes height (hivecommons/hive#27030). The section's top edge cannot see
// that change, and native scroll anchoring loses its anchor node when the
// section is redrawn with innerHTML, so the scroll anchor also remembers the
// block under the top of the viewport by selector, index and fingerprint.
// The helpers and restoreScrollAnchor are lifted out of index.html.
// Run: node --test src/pkg/dashboard/scroll_anchor_block.test.js
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const html = fs.readFileSync(path.join(__dirname, 'static', 'index.html'), 'utf8');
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

// A section of blocks { tag, cls, text, h }; rects follow from the order, the
// heights, the section's document offset and the scroll position.
function makeSection(blocks, scrollY) {
  const page = { blocks, scrollY, above: 2000, scrolls: [] };
  const topOf = i => page.above + page.blocks.slice(0, i).reduce((a, b) => a + b.h, 0) - page.scrollY;
  const node = i => ({ tagName: page.blocks[i].tag.toUpperCase(), textContent: page.blocks[i].text, getClientRects: () => [1], getBoundingClientRect: () => ({ top: topOf(i), height: page.blocks[i].h }) });
  const section = {
    isConnected: true,
    getClientRects: () => [1],
    getBoundingClientRect: () => ({ top: page.above - page.scrollY }),
    querySelectorAll: sel => page.blocks.map((b, i) => [b, i]).filter(([b]) => sel === b.tag + '.' + b.cls).map(([, i]) => node(i)),
    querySelector: () => null,
  };
  const window = { get scrollY() { return page.scrollY; }, scrollBy: (x, y) => { page.scrolls.push(y); page.scrollY += y; }, scrollTo: (x, y) => { page.scrollTo = y; } };
  const api = new Function('window', `${fnSrc('dashboardBlockPrint')}\n${fnSrc('dashboardBlockResolve')}\n${fnSrc('dashboardBlockFind')}\n${fnSrc('restoreScrollAnchor')}\n${fnSrc('_ssDrift')}
    return { print: dashboardBlockPrint, resolve: dashboardBlockResolve, find: dashboardBlockFind, restore: restoreScrollAnchor, drift: _ssDrift };`)(window);
  page.section = section; page.api = api; page.topOf = topOf;
  // what captureScrollAnchor would have stored for block i
  page.anchorFor = i => ({ el: section, top: section.getBoundingClientRect().top, scrollY: page.scrollY, cardKey: '', cardTop: 0, rowKey: '', rowTop: 0,
    block: { sel: page.blocks[i].tag + '.' + page.blocks[i].cls, idx: page.blocks.slice(0, i).filter(b => b.tag === page.blocks[i].tag && b.cls === page.blocks[i].cls).length, print: api.print(page.blocks[i].tag, page.blocks[i].text), top: topOf(i) } });
  return page;
}
const tables = () => [
  { tag: 'div', cls: 'prt-head', text: 'Evidence · last 24h', h: 40 },
  { tag: 'table', cls: 'ev-table', text: 'Reopen rate 3 of 41', h: 300 },
  { tag: 'table', cls: 'ev-table', text: 'Review rounds 2 median', h: 300 },
  { tag: 'table', cls: 'ev-table', text: 'Merge time 17h p50', h: 300 },
];

test('a fingerprint ignores the numbers a refresh changes', () => {
  const p = makeSection(tables(), 0);
  assert.strictEqual(p.api.print('TABLE', ' Reopen rate   3 of 41 '), p.api.print('table', 'Reopen rate 12 of 9'));
  assert.notStrictEqual(p.api.print('table', 'Reopen rate 3 of 41'), p.api.print('table', 'Review rounds 2 median'));
});

test('the remembered block is found at its index, by its words when the index moved, and not at all when ambiguous', () => {
  const p = makeSection(tables(), 0);
  assert.strictEqual(p.api.resolve(['a', 'b', 'c'], 1, 'b'), 1);
  assert.strictEqual(p.api.resolve(['new', 'a', 'b', 'c'], 1, 'b'), 2, 'a block was inserted before it');
  assert.strictEqual(p.api.resolve(['a', 'b', 'b'], 0, 'b'), -1, 'two blocks say the same and neither is at the index');
  assert.strictEqual(p.api.resolve(['a', 'c'], 1, 'b'), -1, 'the block is gone');
  assert.strictEqual(p.api.resolve(['b', 'b'], 1, 'b'), 1, 'same index wins over ambiguity');
});

test('content above the reader in the same section grows: the block they were reading is put back', () => {
  const p = makeSection(tables(), 2000 + 400); // reading the second table
  const anchor = p.anchorFor(2);
  const before = p.topOf(2);
  p.blocks[1].h += 9.4; // the card above gained a line; the section's own top did not move
  p.blocks[1].text = 'Reopen rate 4 of 42';
  assert.ok(Math.abs(p.api.drift(anchor) - 9.4) < 1e-6, 'the stabilizer measures the block, not the section top');
  p.api.restore(anchor);
  assert.ok(Math.abs(p.topOf(2) - before) < 1e-9);
  assert.strictEqual(p.scrolls.length, 1);
});

test('a block inserted above shifts the index: the block is still found by what it says', () => {
  const p = makeSection(tables(), 2000 + 400);
  const anchor = p.anchorFor(2);
  const before = p.topOf(2);
  p.blocks.splice(1, 0, { tag: 'table', cls: 'ev-table', text: 'New panel', h: 120 });
  p.api.restore(anchor);
  assert.ok(Math.abs(p.topOf(3) - before) < 1e-9);
});

test('the block cannot be told apart: the section anchor is used as before', () => {
  const p = makeSection(tables(), 2000 + 400);
  const anchor = p.anchorFor(2);
  p.blocks[2].text = 'Something else entirely';
  p.above += 30; // the whole section moved down
  p.api.restore(anchor);
  assert.deepStrictEqual(p.scrolls, [30]);
});

test('the capture asks for a block only where no card or row anchors the reader', () => {
  assert.ok(html.includes("if (anchor.el && anchor.top < 0 && !anchor.cardKey && !anchor.rowKey && typeof dashboardBlockAnchor === 'function') anchor.block = dashboardBlockAnchor(anchor.el);"), 'captureScrollAnchor no longer records a block anchor');
});
