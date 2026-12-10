// Phone compact filter bar (#22814): the chips scroll sideways once they
// outrun the bar, and tracker-filter-state.js flags the edges that hide
// chips (data-overflow-start / -end) so tracker.css fades them. Runs the
// shipped helpers against a fake strip.
const test = require('node:test');
const assert = require('node:assert');
const fs = require('node:fs');
const path = require('node:path');

const src = fs.readFileSync(path.join(__dirname, 'static-src/js/tracker-filter-state.js'), 'utf8');
const start = src.indexOf('const STAGE_TRACKER_COMPACT_EDGE_EPS');
const end = src.indexOf('stageTrackerWireCompactEdges(document.querySelector(');
assert.ok(start >= 0 && end > start, 'compact edge helpers present in tracker-filter-state.js');
const helpers = src.slice(start, end);

function load() {
  const listeners = {};
  const observed = [];
  const resized = [];
  function ResizeObserver(fn) { resized.push(fn); this.observe = el => observed.push(el); }
  const api = new Function('ResizeObserver', helpers + '\nreturn { stageTrackerCompactEdges, stageTrackerWireCompactEdges };')(ResizeObserver);
  const strip = {
    dataset: {}, scrollWidth: 400, clientWidth: 200, scrollLeft: 0, children: [{}, {}, {}],
    addEventListener(type, fn) { listeners[type] = fn; },
  };
  return { api, strip, listeners, observed, resize: () => resized.forEach(fn => fn()) };
}

test('flags only the edges that hide chips, as the strip scrolls', () => {
  const { api, strip, listeners } = load();
  api.stageTrackerWireCompactEdges(strip);
  assert.deepStrictEqual([strip.dataset.overflowStart, strip.dataset.overflowEnd], ['false', 'true'], 'at the start: more to the right');
  strip.scrollLeft = 100;
  listeners.scroll();
  assert.deepStrictEqual([strip.dataset.overflowStart, strip.dataset.overflowEnd], ['true', 'true'], 'in the middle: both edges');
  strip.scrollLeft = 200;
  listeners.scroll();
  assert.deepStrictEqual([strip.dataset.overflowStart, strip.dataset.overflowEnd], ['true', 'false'], 'at the end: more to the left');
});

test('a strip whose chips fit flags neither edge, and a size change re-measures', () => {
  const { api, strip, resize } = load();
  strip.scrollWidth = 200;
  api.stageTrackerWireCompactEdges(strip);
  assert.deepStrictEqual([strip.dataset.overflowStart, strip.dataset.overflowEnd], ['false', 'false']);
  strip.scrollWidth = 260; // a count appeared on a chip
  resize();
  assert.strictEqual(strip.dataset.overflowEnd, 'true');
});

test('sub-pixel rounding at either end is not an overflow', () => {
  const { api } = load();
  assert.deepStrictEqual(api.stageTrackerCompactEdges({ scrollLeft: 1.5, clientWidth: 200, scrollWidth: 201.5 }), { start: false, end: false });
});

test('wires listeners once, watches the strip and each chip, and tolerates no strip', () => {
  const { api, strip, observed } = load();
  api.stageTrackerWireCompactEdges(strip);
  api.stageTrackerWireCompactEdges(strip);
  assert.strictEqual(observed.length, 1 + strip.children.length, 'one ResizeObserver over the strip and its chips, wired once');
  assert.doesNotThrow(() => api.stageTrackerWireCompactEdges(null));
});
