// Paging the Activity Monitor must keep the monitor where the reader is. The
// pager they clicked is rebuilt with the rows, and a shorter page pulls
// everything after it up: anchored to the document instead of the pager, the
// reader lands on the sections BELOW the monitor and the monitor appears to
// jump off screen. hamFilter('page', …) therefore captures the clicked pager's
// viewport offset before the render and re-applies it after.
//
// The functions live inside the concatenated dashboard script, so this suite
// extracts them and drives a minimal fake DOM. Every assertion fails on the
// pre-fix source (no capture, no restore).
const test = require('node:test');
const assert = require('node:assert/strict');
const fs = require('node:fs');
const path = require('node:path');
const vm = require('node:vm');

const SRC = process.env.HIVE_STATIC_SRC || path.join(__dirname, 'static-src/js');
const read = (f) => fs.readFileSync(path.join(SRC, f), 'utf8');

function extract(src, name) {
  const start = src.indexOf('function ' + name + '(');
  assert.ok(start >= 0, 'function ' + name + ' not found');
  let depth = 0;
  for (let i = src.indexOf('{', start); i < src.length; i++) {
    if (src[i] === '{') depth++;
    else if (src[i] === '}') {
      depth--;
      if (depth === 0) return src.slice(start, i + 1);
    }
  }
  throw new Error('unbalanced braces extracting ' + name);
}

// The pager and its bar, as the real markup has them: <div class="ham-meta">
// holding the <nav class="ham-pager"> that carries the Prev / Next buttons.
function makePager(top) {
  const pager = {
    _top: top,
    getBoundingClientRect() { return { top: this._top, height: 19, bottom: this._top + 19 }; },
    moveTo(top) { this._top = top; },
  };
  const host = {
    isConnected: true,
    querySelector(sel) { return sel === '.ham-pager' ? pager : null; },
  };
  const button = {
    textContent: 'Next ›',
    closest(sel) { return sel === '.ham-meta' ? host : null; },
  };
  return { host, pager, button };
}

function harness(opts) {
  const { host, pager, button } = makePager(opts.top == null ? 1049 : opts.top);
  const scrollCalls = [];
  const renders = [];
  const globals = {
    window: { scrollY: 10260, scrollBy(x, y) { scrollCalls.push([x, y]); } },
    _stageTrackerFilter: { page: 1, labels: [] },
    STAGE_TRACKER_DEFAULT_PAGE_SIZE: 50,
    stageTrackerNormalizeFilter: (f) => f,
    stageTrackerSaveFilter() {},
    // The render redraws the pager at its new offset, which is what the
    // restore measures against.
    renderStageTracker() { renders.push(pager._top); if (opts.afterRenderTop != null) pager.moveTo(opts.afterRenderTop); },
  };
  const ctx = vm.createContext(globals);
  const src = read('tracker-filter-state.js');
  const threshold = /const STAGE_TRACKER_PAGER_ANCHOR_MIN_PX = \d+;/.exec(src);
  assert.ok(threshold, 'pager anchor threshold is a named constant');
  const names = ['stageTrackerPagerAnchor', 'stageTrackerPagerRestore', 'hamFilter'];
  vm.runInContext(
    threshold[0] + '\n' +
      names.map((n) => extract(src, n)).join('\n') +
      '\nthis.fns = {' + names.map((n) => n + ': ' + n).join(', ') + '};',
    ctx
  );
  return { ctx, fns: ctx.fns, host, pager, button, scrollCalls, renders };
}

test('a shorter page scrolls back by the pager delta so the monitor holds still', () => {
  // Page 1 ends its foot pager at y=1049; page 2 is 912px shorter, so the same
  // pager lands at 137 after the render. The reader must stay on it.
  const h = harness({ top: 1049, afterRenderTop: 137 });
  h.fns.hamFilter.call(h.button, 'page', 'next');
  assert.deepEqual(h.renders, [1049], 'the page re-rendered once');
  assert.deepEqual(h.scrollCalls, [[0, -912]], 'scroll up by the pager delta, not to the top');
});

test('a taller page scrolls forward by the same delta', () => {
  const h = harness({ top: 800, afterRenderTop: 1100 });
  h.fns.hamFilter.call(h.button, 'page', 'next');
  assert.deepEqual(h.scrollCalls, [[0, 300]]);
});

test('a pager that did not move is left alone', () => {
  const h = harness({ top: 543, afterRenderTop: 543 });
  h.fns.hamFilter.call(h.button, 'page', 'prev');
  assert.deepEqual(h.scrollCalls, [], 'no correction inside the sub-pixel threshold');
});

test('filters keep the plain render and never move the page', () => {
  // Changing a filter lands the reader at the top of the new list on purpose;
  // only paging anchors on the pager it was clicked from.
  const h = harness({ top: 1049, afterRenderTop: 0 });
  h.fns.hamFilter.call(h.button, 'repo', 'acme/api');
  assert.equal(h.renders.length, 1, 'the filter still re-rendered');
  assert.deepEqual(h.scrollCalls, [], 'no scroll correction for a filter change');
});

test('a programmatic page change has no pager element and stays quiet', () => {
  const h = harness({ top: 1049, afterRenderTop: 137 });
  h.fns.hamFilter.call({}, 'page', 'next');
  assert.deepEqual(h.scrollCalls, [], 'a non-element receiver is ignored');
});

test('a pager that left the page (one page now) is not restored', () => {
  const h = harness({ top: 1049 });
  const anchor = h.fns.stageTrackerPagerAnchor(h.button);
  assert.ok(anchor, 'anchor captured before the render');
  h.host.querySelector = () => null;
  h.fns.stageTrackerPagerRestore(anchor);
  assert.deepEqual(h.scrollCalls, []);
});

test('hamFilter wires the pager anchor around the render', () => {
  const src = extract(read('tracker-filter-state.js'), 'hamFilter');
  assert.match(src, /key === 'page' \? stageTrackerPagerAnchor\(this\)/, 'capture only for a page change');
  assert.match(src, /renderStageTracker\(\);\s*\n\s*if \(pagerAnchor\) stageTrackerPagerRestore\(pagerAnchor\);/, 'restore right after the render');
});
