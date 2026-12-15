// Scroll anchoring inside a tall section (#mobile-jitter): when the reader is
// deep in the Activity Monitor, the section's own top edge is far above the
// viewport, so a section-level anchor cannot see rows inserted or removed
// above them. Native scroll anchoring corrects the shift and the section
// anchor then reverses it, moving the reader up and down on every refresh.
// The anchor must follow the first visible keyed tracker row so both the
// render-time restore and the ResizeObserver stabilizer keep that row fixed.
//
// The functions live inside the concatenated dashboard script, so this suite
// extracts them and runs them against a minimal fake DOM. Every assertion
// fails on the pre-fix source (no rowKey capture / no row drift).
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

function loadFns(file, names, globals) {
  const src = read(file);
  const ctx = vm.createContext(Object.assign({}, globals));
  vm.runInContext(
    names.map((n) => extract(src, n)).join('\n') +
      '\nthis.fns = {' + names.map((n) => n + ': ' + n).join(', ') + '};',
    ctx
  );
  return { ctx, fns: ctx.fns };
}

function rect(top, height) {
  return { top, height, bottom: top + height, left: 0, right: 0, width: 100 };
}

function makeRow(key, top, height) {
  const r = { top, height: height || 100 };
  return {
    _key: key,
    _rect: rect(r.top, r.height),
    isConnected: true,
    getAttribute(name) { return name === 'data-ham-key' ? this._key : null; },
    getClientRects() { return [this._rect]; },
    getBoundingClientRect() { return this._rect; },
    querySelectorAll() { return []; },
    querySelector() { return null; },
    moveTo(top) { this._rect = rect(top, r.height); },
  };
}

function makeSection(rows, top) {
  const section = {
    id: 'activity-monitor-section',
    mutable: rect(top, 100000),
    isConnected: true,
    getClientRects() { return [this.mutable]; },
    getBoundingClientRect() { return this.mutable; },
    querySelectorAll(sel) {
      if (sel === '.agent-card[data-agent]') return [];
      if (sel === '.ham-row[data-ham-key]') return rows;
      return [];
    },
    querySelector(sel) {
      let m = /\.ham-row\[data-ham-key="(.*)"\]/.exec(sel);
      if (m) return rows.find((r) => r._key === m[1]) || null;
      m = /\.agent-card\[data-agent="(.*)"\]/.exec(sel);
      if (m) return null;
      return null;
    },
  };
  return section;
}

function harness(rows, sectionTop) {
  const section = makeSection(rows, sectionTop);
  const scrollCalls = [];
  const globals = {
    document: {
      querySelectorAll(sel) {
        if (sel === '[data-dashboard-section]') return [section];
        return [];
      },
    },
    window: {
      scrollY: 5000,
      scrollBy(x, y) { scrollCalls.push([x, y]); },
    },
    CSS: { escape: (s) => String(s) },
    performance: { now: () => 0 },
  };
  return { section, scrollCalls, globals };
}

test('captureScrollAnchor anchors on the first visible tracker row in a tall section', () => {
  const rows = [makeRow('repo/a/issue#1', -50), makeRow('repo/a/issue#2', 60)];
  const { section, globals } = harness(rows, -3000);
  const { fns } = loadFns('refresh.js', ['captureScrollAnchor'], globals);
  const anchor = fns.captureScrollAnchor();
  assert.equal(anchor.el, section, 'topmost section is the anchor owner');
  assert.equal(anchor.top, -3000);
  assert.equal(anchor.rowKey, 'repo/a/issue#1', 'first row still in view');
  assert.equal(anchor.rowTop, -50, 'row viewport offset recorded');
});

test('restoreScrollAnchor re-applies the tracker row offset after rows above change', () => {
  const rows = [makeRow('repo/a/issue#1', -50), makeRow('repo/a/issue#2', 60)];
  const { globals, scrollCalls } = harness(rows, -3000);
  const { fns } = loadFns('refresh.js', ['captureScrollAnchor', 'restoreScrollAnchor'], globals);
  const anchor = fns.captureScrollAnchor();
  // 200px of content was inserted above the reader: the row moved down 200.
  rows[0].moveTo(150);
  fns.restoreScrollAnchor(anchor);
  assert.deepEqual(scrollCalls, [[0, 200]], 'scroll back by the row delta');
});

test('_ssDrift tracks the tracker row, not the section top edge', () => {
  const rows = [makeRow('repo/a/issue#1', -50), makeRow('repo/a/issue#2', 60)];
  const { section, globals } = harness(rows, -3000);
  const { fns } = loadFns('scroll-stabilizer.js', ['_ssDrift'], globals);
  const anchor = { el: section, top: -3000, rowKey: 'repo/a/issue#1', rowTop: -50, cardKey: '', cardTop: 0 };
  rows[0].moveTo(150);
  assert.equal(fns._ssDrift(anchor), 200, 'row drifted 200px down');
  anchor.rowTop = 150;
  assert.equal(fns._ssDrift(anchor), 0, 'settled when the row is back');
});

test('a section with no keyed rows keeps the section-level anchor and restore', () => {
  const rows = [];
  const { section, globals, scrollCalls } = harness(rows, -500);
  const { fns } = loadFns('refresh.js', ['captureScrollAnchor', 'restoreScrollAnchor'], globals);
  const anchor = fns.captureScrollAnchor();
  assert.equal(anchor.rowKey, '');
  assert.equal(anchor.el, section);
  // Section top moved down 80px (content above the section grew).
  section.mutable = rect(-420, 100000);
  fns.restoreScrollAnchor(anchor);
  assert.deepEqual(scrollCalls, [[0, 80]], 'desktop section anchoring preserved');
});

test('a viewport resize storm cannot drive a stale correction', () => {
  const src = read('scroll-stabilizer.js');
  assert.match(src, /SCROLL_STABILIZER_RESIZE_QUIET_MS/, 'resize quiet window defined');
  const correct = extract(src, '_ssCorrect');
  assert.match(correct, /_ssResizeQuietUntil/, '_ssCorrect honours the quiet window');
  const resize = src.slice(src.indexOf("addEventListener('resize'"));
  assert.match(resize.slice(0, 600), /_ssResizeQuietUntil\s*=/, 'resize handler arms the quiet window');
});
